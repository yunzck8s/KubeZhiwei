package controller

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

// ===== AI agent 对话 BFF（SSE）与会话管理接口 =====

// Chat 对话：POST /api/agent/chat
// body: {"session_id?","message","provider_id?","model_id?","effort?","context?":{cluster,namespace,alert}}
// 响应：SSE 事件流（turn_start/resolved/init/message_delta/tool_call_start/tool_call_result/done/error）
//
// 回合本身跑在 service.Turns 的 detached goroutine 里，本 handler 只是它的 tail：
// 浏览器断开 = 退订，回合继续跑；真要停必须调 POST /api/agent/chat/stop。
func (a *agentCtl) Chat(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	req := new(service.AgentChatRequest)
	if err := ctx.ShouldBindJSON(req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if strings.TrimSpace(req.Kind) != "" {
		RespondForbidden(ctx, "禁止通过公共对话接口指定系统会话类型")
		return
	}
	if !ValidateAgentChatPermissionMode(ctx, req.PermissionMode) {
		return
	}
	sess, ok := RequireAgentSessionChat(ctx, service.Agent.Sessions, req.SessionID)
	if !ok {
		return
	}
	// H1: 在分配 owner、预留配额、启动回合或调用 sidecar 之前拦截只读存量 UUID / 非法绑定。
	if aerr := service.ValidateSessionSendAllowed(sess); aerr != nil {
		code, msg, _ := service.IsChatAdmissionError(aerr)
		a.sseTail(ctx, nil, &sseError{Code: code, Message: msg})
		return
	}
	if sess != nil && sess.ForkedFromSessionID != "" && sess.SdkSessionID == "" {
		req.SkipForkParentContext = !canReadForkParent(ctx, sess)
	}
	rawCluster := ""
	if req.Context != nil {
		rawCluster = service.StripDefaultClusterAlias(req.Context.Cluster)
	}
	if rawCluster == "" {
		rawCluster = service.StripDefaultClusterAlias(ctx.Query("cluster"))
	}
	if rawCluster == "" && sess != nil {
		rawCluster = service.StripDefaultClusterAlias(sess.SourceCluster)
	}
	sessCluster := ""
	if sess != nil {
		sessCluster = strings.TrimSpace(sess.SourceCluster)
	}
	if p := middle.GetPrincipal(ctx); p != nil {
		targetCluster, cerr := service.ResolveAuthoritativeTurnCluster(nil, p, rawCluster, sessCluster)
		if cerr != nil {
			RespondForbidden(ctx, cerr.Error())
			return
		}
		req.OwnerUserID = strings.TrimSpace(p.User.ID)
		req.SourceCluster = targetCluster
		req.ExecutionScope = service.BuildAgentExecutionScope(p, targetCluster)
	} else {
		targetCluster, _ := service.ResolveAuthoritativeTurnCluster(nil, nil, rawCluster, sessCluster)
		req.SourceCluster = targetCluster
	}
	if !a.enforceChatRequestScopeV2(ctx, req) {
		return
	}
	if req.SessionID != "" && !service.IsSystemSession(sess) {
		AssignAgentSessionOwnerFromCtx(ctx, service.Agent.Sessions, req.SessionID)
	}
	turn, err := service.Turns.Start(req, req.Message)
	if err != nil {
		// 同会话已有回合在跑：走 SSE error 而不是 HTTP 状态码，前端的错误卡片能直接承接
		msg := "无法启动会话回合，请稍后重试"
		if strings.Contains(err.Error(), "已有回合") {
			msg = "该会话已有回合正在运行，请先等待或停止它"
		} else {
			logger.Warn("Chat 启动回合失败 session=" + req.SessionID + ": " + err.Error())
		}
		a.sseTail(ctx, nil, &sseError{Code: "turn_in_progress", Message: msg})
		return
	}
	if !service.IsSystemSession(sess) {
		EnsureAgentTurnOwnerFromCtx(ctx, turn, service.Agent.Sessions)
	}
	a.sseTail(ctx, turn, nil)
}

// AttachChat 重接一个正在运行的回合：GET /api/agent/chat/attach?session_id=s-xxx
// 从回合起点全量重放（切页面回来 / F5 / 换标签页时客户端手上没有任何状态，只有全量重放普适正确），
// 随后转为实时跟随。无活动回合返回 404，前端据此回落到冷加载会话历史。
func (a *agentCtl) AttachChat(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	sessionID := ctx.Query("session_id")
	if sessionID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "session_id 不能为空", "data": nil})
		return
	}
	sess, ok := RequireAgentSessionChat(ctx, service.Agent.Sessions, sessionID)
	if !ok {
		return
	}
	turn, _, attachErr := a.AttachOrTakeoverTurn(ctx, sessionID, "", false)
	if attachErr != nil && !errors.Is(attachErr, store.ErrNotFound) {
		writeReliabilityError(ctx, attachErr, "重连回合失败")
		return
	}
	if turn == nil {
		if sess == nil {
			ctx.JSON(http.StatusNotFound, gin.H{"msg": "会话不存在: " + sessionID, "data": nil})
			return
		}
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "该会话没有可重接的回合", "data": nil})
		return
	}
	a.sseTail(ctx, turn, nil)
}

// StopChat 停止一个正在运行的回合：POST /api/agent/chat/stop  body: {"session_id"}
// 通知 sidecar 终止会话（DELETE /session/:id → abortSession → q.close()）。
// 这是**唯一**的停止入口——断开 SSE 只是退订。
func (a *agentCtl) StopChat(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	req := new(struct {
		SessionID string `json:"session_id"`
		TurnID    string `json:"turn_id"`
	})
	if err := ctx.ShouldBindJSON(req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if req.SessionID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "session_id 不能为空", "data": nil})
		return
	}
	turnID := strings.TrimSpace(req.TurnID)
	if turnID == "" {
		turnID = strings.TrimSpace(ctx.Query("turn_id"))
	}
	sess, ok := RequireAgentSessionChat(ctx, service.Agent.Sessions, req.SessionID)
	if !ok {
		return
	}
	// H1: 在调用 sidecar 之前拦截只读存量 UUID / 非法绑定，REST 接口返回 409 JSON（而非 SSE）。
	if aerr := service.ValidateSessionSendAllowed(sess); aerr != nil {
		code, msg, _ := service.IsChatAdmissionError(aerr)
		ctx.JSON(http.StatusConflict, gin.H{"error": code, "msg": msg, "data": nil})
		return
	}
	if sess == nil && (service.Turns == nil || service.Turns.Get(req.SessionID) == nil) {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "会话或活动回合不存在: " + req.SessionID, "data": nil})
		return
	}
	if turnID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "turn_id_required", "msg": "turn_id 不能为空", "data": nil})
		return
	}
	if err := service.Turns.StopTurn(req.SessionID, turnID); err != nil {
		if status, code, ok := service.ConfirmErrorHTTPStatus(err); ok {
			ctx.JSON(status, gin.H{"error": code, "msg": err.Error(), "data": nil})
			return
		}
		logger.Warn("StopChat 停止回合失败 session=" + req.SessionID + " turn=" + turnID + ": " + err.Error())
		ctx.JSON(http.StatusBadGateway, gin.H{"msg": "停止回合失败，请稍后重试", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已停止", "data": nil})
}

// ListRunningTurns 正在运行的回合：GET /api/agent/chat/running
// 三处共用：顶部「AI 智能」待确认徽标、进页认领运行中会话、历史抽屉的运行中标记。
func (a *agentCtl) ListRunningTurns(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取运行中回合成功", "data": FilterRunningTurnsForCtx(ctx, service.Turns.Running(), service.Agent.Sessions)})
}

// sseError 在建立 SSE 之后才发现的错误（如同会话已有回合），以事件形式送达
type sseError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// sseTail 把一个回合（或一条错误）以 SSE 吐给客户端；客户端断开即返回（只退订，不停回合）
func (a *agentCtl) sseTail(ctx *gin.Context, turn *service.LiveTurn, fail *sseError) {
	flusher, ok := ctx.Writer.(http.Flusher)
	if !ok {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "当前环境不支持 SSE", "data": nil})
		return
	}
	ctx.Writer.Header().Set("Content-Type", "text/event-stream")
	ctx.Writer.Header().Set("Cache-Control", "no-cache")
	ctx.Writer.Header().Set("Connection", "keep-alive")
	// 关掉反向代理缓冲，保证 SSE 实时性
	ctx.Writer.Header().Set("X-Accel-Buffering", "no")
	if turn != nil {
		if tid := strings.TrimSpace(turn.TurnID()); tid != "" {
			ctx.Writer.Header().Set("X-Kubea-Turn-Id", tid)
		}
	}
	ctx.Writer.WriteHeader(http.StatusOK)
	// id 行携带事件真实发生时刻（epoch 毫秒）——SSE 标准字段，前端手写解析器取它当计时锚点。
	// 不塞进 data：那是 sidecar 原样透传的负载，逐个事件重新编组只为加一个字段不值当。
	viewer := principalUserID(ctx)
	var toolFilter service.MemoryToolEventFilter
	write := func(event string, data json.RawMessage, ts int64) {
		if !toolFilter.Allow(event, data) {
			return
		}
		if event == "resolved" || event == "memory_recalled" || event == "memory_saved" || event == "experience_proposed" {
			data = service.Agent.MemoryEventForSubscriber(ctx.Request.Context(), turn, viewer, event, data, middle.GetPrincipal(ctx))
			if len(data) == 0 {
				return
			}
		}
		if ts > 0 {
			fmt.Fprintf(ctx.Writer, "id: %d\n", ts)
		}
		fmt.Fprintf(ctx.Writer, "event: %s\ndata: %s\n\n", event, data)
		flusher.Flush()
	}
	fmt.Fprint(ctx.Writer, ": connected\n\n")
	flusher.Flush()

	if fail != nil {
		errData, _ := json.Marshal(fail)
		write("error", errData, time.Now().UnixMilli())
		return
	}

	backlog, ch, unsub := turn.Subscribe()
	defer unsub()
	service.Agent.RefreshMemoryReplay(ctx.Request.Context(), viewer, backlog, middle.GetPrincipal(ctx))
	for _, ev := range backlog {
		write(ev.Event, ev.Data, ev.TS)
	}
	if ch == nil {
		// 已结束的超限回放可能没有终态帧。单纯 EOF 会让客户端反复订阅同一份残缺缓冲。
		if ctx.Request.Method == http.MethodGet && turn.Done() && missingReplayTerminal(backlog) {
			errData, _ := json.Marshal(sseError{Code: "no_live_turn", Message: "回放不完整，请读取会话历史。"})
			write("error", errData, time.Now().UnixMilli())
		}
		return // 回合已结束，backlog 就是全部
	}
	done := ctx.Request.Context().Done()
	streamStop := service.StreamShutdownChan()
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return // 回合结束或本订阅被清理
			}
			write(ev.Event, ev.Data, ev.TS)
		case <-done:
			return // 客户端断开：仅退订，回合在 broker 里继续跑
		case <-streamStop:
			return // 进程进入优雅停机：立即退订释放 HTTP 连接，不阻断后台回合
		}
	}
}

func missingReplayTerminal(backlog []service.TurnEvent) bool {
	overflow := false
	for _, ev := range backlog {
		switch ev.Event {
		case "buffer_overflow":
			overflow = true
		case "done", "error", "stopped", "max_turns_paused", "quota_exhausted":
			return false
		}
	}
	return overflow
}

// ConfirmTool 工具确认回执：POST /api/agent/chat/confirm
// body: {"session_id","tool_use_id","decision":"allow|allow_always|deny","reason?","answers?"}
// 转发给 sidecar 放行/拒绝挂起的写工具调用或提交 AskUserQuestion 答案
func (a *agentCtl) ConfirmTool(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	req := new(struct {
		SessionID string            `json:"session_id"`
		TurnID    string            `json:"turn_id"`
		ToolUseID string            `json:"tool_use_id"`
		Decision  string            `json:"decision"`
		Reason    string            `json:"reason"`
		Answers   map[string]string `json:"answers"`
	})
	if err := ctx.ShouldBindJSON(req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if req.SessionID == "" || req.ToolUseID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "session_id 和 tool_use_id 不能为空", "data": nil})
		return
	}
	sess, ok := RequireAgentSessionChat(ctx, service.Agent.Sessions, req.SessionID)
	if !ok {
		return
	}
	// H1: 在校验与中继之前拦截只读存量 UUID / 非法绑定，REST 接口返回 409 JSON（而非 SSE）。
	if aerr := service.ValidateSessionSendAllowed(sess); aerr != nil {
		code, msg, _ := service.IsChatAdmissionError(aerr)
		ctx.JSON(http.StatusConflict, gin.H{"error": code, "msg": msg, "data": nil})
		return
	}
	if sess == nil && (service.Turns == nil || service.Turns.Get(req.SessionID) == nil) {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "会话或活动回合不存在: " + req.SessionID, "data": nil})
		return
	}
	turnID := strings.TrimSpace(req.TurnID)
	if turnID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "turn_id_required", "msg": "turn_id 不能为空", "data": nil})
		return
	}
	switch req.Decision {
	case "allow", "allow_always", "deny":
	default:
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "decision 必须是 allow/allow_always/deny", "data": nil})
		return
	}
	actorUserID := ""
	if p := middle.GetPrincipal(ctx); p != nil {
		actorUserID = strings.TrimSpace(p.User.ID)
	}
	if err := service.Agent.ConfirmToolWithAnswersForActor(ctx.Request.Context(), actorUserID, req.SessionID, turnID, req.ToolUseID, req.Decision, req.Reason, req.Answers); err != nil {
		if status, code, ok := service.ConfirmErrorHTTPStatus(err); ok {
			ctx.JSON(status, gin.H{"error": code, "msg": err.Error(), "data": nil})
			return
		}
		logger.Warn("ConfirmTool 提交确认失败 session=" + req.SessionID + " turn=" + turnID + ": " + err.Error())
		ctx.JSON(http.StatusBadGateway, gin.H{"msg": "提交工具确认失败，请稍后重试", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "确认已提交", "data": nil})
}

// SteerChat 向正在运行的回合发送插话纠偏（steer）或排队追问（follow_up）：POST /api/agent/chat/steer
// body: {"session_id","message","mode":"steer|follow_up"}
func (a *agentCtl) SteerChat(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	req := new(struct {
		SessionID    string `json:"session_id"`
		TurnID       string `json:"turn_id"`
		TargetTaskID string `json:"target_task_id"`
		Message      string `json:"message"`
		Mode         string `json:"mode"`
	})
	if err := ctx.ShouldBindJSON(req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if strings.TrimSpace(req.SessionID) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "session_id 不能为空", "data": nil})
		return
	}
	sess, ok := RequireAgentSessionChat(ctx, service.Agent.Sessions, req.SessionID)
	if !ok {
		return
	}
	// H1: 在中继之前拦截只读存量 UUID / 非法绑定，REST 接口返回 409 JSON（而非 SSE）。
	if aerr := service.ValidateSessionSendAllowed(sess); aerr != nil {
		code, msg, _ := service.IsChatAdmissionError(aerr)
		ctx.JSON(http.StatusConflict, gin.H{"error": code, "msg": msg, "data": nil})
		return
	}
	if sess == nil && (service.Turns == nil || service.Turns.Get(req.SessionID) == nil) {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "会话或活动回合不存在: " + req.SessionID, "data": nil})
		return
	}
	turnID := strings.TrimSpace(req.TurnID)
	if turnID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "turn_id_required", "msg": "turn_id 不能为空", "data": nil})
		return
	}
	steerCtx := service.WithTargetTaskID(service.WithTargetTurnID(ctx.Request.Context(), turnID), req.TargetTaskID)
	err := service.Agent.SteerChat(steerCtx, middle.GetPrincipal(ctx), req.SessionID, req.Message, req.Mode)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrValidation):
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		case errors.Is(err, store.ErrNotFound):
			ctx.JSON(http.StatusNotFound, gin.H{"msg": "会话或活动回合不存在: " + req.SessionID, "data": nil})
		case service.IsForbiddenError(err):
			RespondForbidden(ctx, "无权操作该会话")
		default:
			if status, code, ok := service.ConfirmErrorHTTPStatus(err); ok {
				ctx.JSON(status, gin.H{"error": code, "msg": err.Error(), "data": nil})
				return
			}
			if status, code, ok := service.SidecarStatusCode(err); ok {
				if status == http.StatusConflict {
					if code == "" {
						code = "harness_unsupported"
					}
					ctx.JSON(http.StatusConflict, gin.H{"error": code, "msg": err.Error(), "data": nil})
					return
				}
				if status == http.StatusNotFound {
					ctx.JSON(http.StatusNotFound, gin.H{"msg": err.Error(), "data": nil})
					return
				}
			}
			logger.Warn("SteerChat 转发失败 session=" + req.SessionID + " turn=" + turnID + ": " + err.Error())
			ctx.JSON(http.StatusBadGateway, gin.H{"msg": "发送插话指令失败，请稍后重试", "data": nil})
		}
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已提交", "data": gin.H{
		"session_id": strings.TrimSpace(req.SessionID),
		"mode":       strings.TrimSpace(req.Mode),
	}})
}

// CreateSession 预建空会话：POST /api/agent/sessions
// 存在的唯一理由是附件上传——上传接口按 session 定位工作目录，而首轮对话的会话是 Chat() 里
// 现建的，此时前端手上还没有 id。让前端在挑选第一个附件时先拿到会话（含 workspace），
// 随后的 /api/agent/chat 带上该 id 复用即可。标题留空，由首轮消息补写。
func (a *agentCtl) CreateSession(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.Sessions == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "session store 未初始化", "data": nil})
		return
	}
	ownerID := ""
	if p := middle.GetPrincipal(ctx); p != nil {
		ownerID = strings.TrimSpace(p.User.ID)
	}
	sess := service.Agent.Sessions.CreateWithOwner(ownerID, "", "", "", "", "", "")
	if sess != nil {
		AssignAgentSessionOwnerFromCtx(ctx, service.Agent.Sessions, sess.ID)
		if latest := service.Agent.Sessions.Get(sess.ID); latest != nil {
			sess = latest
		}
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "会话已创建", "data": sess})
}

// ListSessions 会话列表：GET /api/agent/sessions?limit=&before=&before_id=
func (a *agentCtl) ListSessions(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.Sessions == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "session store 未初始化", "data": nil})
		return
	}
	limit := 200
	if rawLimit := strings.TrimSpace(ctx.Query("limit")); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "limit 参数无效", "data": nil})
			return
		}
		if v > 0 {
			if v > 500 {
				v = 500
			}
			limit = v
		}
	}
	var beforePtr *time.Time
	beforeID := strings.TrimSpace(ctx.Query("before_id"))
	if rawBefore := strings.TrimSpace(ctx.Query("before")); rawBefore != "" {
		var parsed time.Time
		var err error
		if strings.HasPrefix(rawBefore, agentSessionOpaqueCursorPrefix) {
			parsed, beforeID, err = decodeAgentSessionCursor(ctx, rawBefore)
		} else {
			parsed, err = time.Parse(time.RFC3339Nano, rawBefore)
		}
		if err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "before 游标无效", "data": nil})
			return
		}
		u := parsed.UTC()
		beforePtr = &u
	}
	filter := store.SessionListFilter{
		IncludeSystemKinds: true,
		Before:             beforePtr,
		BeforeID:           beforeID,
		Limit:              limit,
	}
	if p := middle.GetPrincipal(ctx); p != nil {
		filter.EnforceRBACScope = true
		filter.OwnerUserID = strings.TrimSpace(p.User.ID)
		if p.IsSuperAdmin || p.Breakglass {
			filter.AllowScheduleSessions = true
			filter.AllowAllInvestigate = true
			filter.IncludeEmptyInvestigate = true
		} else {
			filter.AllowScheduleSessions = p.HasPlatformPerm("agent.schedule.read") || p.HasPlatformPerm("agent.schedule.write")
			allInv, invClusters, invEmpty := service.PrincipalAllowedClustersForPerm(p, "alert.read")
			filter.AllowAllInvestigate = allInv
			filter.AllowedInvestigateClusters = invClusters
			filter.IncludeEmptyInvestigate = invEmpty
		}
	}
	// 若存在未完成标题总结的存量人工会话，懒触发后台单协程补齐（非阻塞，HA 模式受 Valkey 30s 节流）
	service.Agent.TriggerTitleBackfill(false)
	items, hasMore, nextBefore, err := listVisibleAgentSessions(ctx, filter)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "获取会话列表失败", "data": nil})
		return
	}
	var nextID string
	if hasMore && len(items) > 0 {
		nextBefore, nextID = agentSessionListCursor(items[len(items)-1])
	}
	hasNext := hasMore && nextBefore != ""
	ctx.Header("X-Has-More", strconv.FormatBool(hasNext))
	if hasNext {
		ctx.Header("X-Next-Before", nextBefore)
		if nextID != "" {
			ctx.Header("X-Next-Before-Id", nextID)
		}
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取会话列表成功", "data": items})
}

const maxAgentSessionCandidatePages = 4

func listVisibleAgentSessions(ctx *gin.Context, filter store.SessionListFilter) ([]*service.AgentSession, bool, string, error) {
	return listVisibleAgentSessionsWithBudget(ctx, filter, 5*time.Second)
}

func listVisibleAgentSessionsWithBudget(ctx *gin.Context, filter store.SessionListFilter, budget time.Duration) ([]*service.AgentSession, bool, string, error) {
	requestCtx := ctx.Request.Context()
	queryCtx, cancel := context.WithTimeout(requestCtx, budget)
	defer cancel()
	for attempt := range maxAgentSessionCandidatePages {
		candidates, hasMore, err := service.Agent.Sessions.ListPageContext(queryCtx, filter)
		if err != nil {
			if attempt > 0 && queryCtx.Err() == context.DeadlineExceeded && requestCtx.Err() == nil &&
				(errors.Is(err, context.DeadlineExceeded) || errors.Is(err, store.ErrLockTimeout)) {
				break
			}
			return nil, false, "", err
		}
		visible := FilterAgentSessionsForCtx(ctx, candidates)
		if len(visible) > 0 {
			return visible, hasMore, "", nil
		}
		if !hasMore || len(candidates) == 0 {
			return []*service.AgentSession{}, false, "", nil
		}
		// The rejected anchor stays inside the query or an authenticated encrypted cursor.
		key, id := agentSessionListCursor(candidates[len(candidates)-1])
		before, err := time.Parse(time.RFC3339Nano, key)
		if err != nil || before.IsZero() || id == "" || id != strings.TrimSpace(id) {
			return []*service.AgentSession{}, false, "", nil
		}
		if filter.Before != nil && !filter.Before.IsZero() {
			if before.After(*filter.Before) || (before.Equal(*filter.Before) && (filter.BeforeID == "" || id <= filter.BeforeID)) {
				return []*service.AgentSession{}, false, "", nil
			}
		}
		filter.Before, filter.BeforeID = &before, id
	}
	nextBefore, err := encodeAgentSessionCursor(ctx, *filter.Before, filter.BeforeID)
	return []*service.AgentSession{}, true, nextBefore, err
}

func agentSessionListCursor(session *service.AgentSession) (string, string) {
	if session == nil {
		return "", ""
	}
	if !session.UpdatedAtTime.IsZero() {
		return session.UpdatedAtTime.UTC().Format(time.RFC3339Nano), session.ID
	}
	if session.UpdatedAtSortKey != "" {
		return session.UpdatedAtSortKey, session.ID
	}
	return session.UpdatedAt, session.ID
}

// GetSession 会话详情（元数据 + 消息历史）：GET /api/agent/session/detail?id=s-xxx
func (a *agentCtl) GetSession(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	id := ctx.Query("id")
	sess := service.Agent.Sessions.Get(id)
	if sess == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "会话不存在: " + id, "data": nil})
		return
	}
	if _, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, id); !ok {
		return
	}
	principal := middle.GetPrincipal(ctx)
	policy, perr := service.Agent.MemoryInbox.SessionPolicy(ctx.Request.Context(), principalUserID(ctx), id, nil, 0)
	if perr != nil {
		policy.Disabled = true
	}
	messages, err := service.Agent.SessionMessagesAuthorized(ctx.Request.Context(), id, service.SessionMessagesAuth{
		Principal: principal,
	})
	hasActiveFirstTurn := service.Turns != nil && service.Turns.IsActiveInitialBindingTurn(sess.ID)
	if err != nil {
		var herr *service.SessionHistoryError
		if errors.As(err, &herr) && herr != nil && herr.Code == "history_not_found" && hasActiveFirstTurn {
			ctx.JSON(http.StatusOK, gin.H{"msg": "获取会话成功", "data": gin.H{
				"session":  sess,
				"messages": json.RawMessage(`[]`), "memory_disabled": policy.Disabled, "policy_revision": policy.Revision,
				"status": "ok",
			}})
			return
		}
		// 历史不可读不阻塞元数据返回，但必须显式透传 status / history_error / truncated / messages_truncated，禁止静默返回空数组
		histErrMsg := "history_read_failed: 读取会话历史失败，请稍后重试"
		respData := gin.H{
			"session":       sess,
			"messages":      json.RawMessage(`[]`),
			"history_error": histErrMsg,
		}
		if herr != nil {
			histErrMsg = herr.Code + ": " + herr.Message
			respData["history_error"] = histErrMsg
			if herr.Code == "history_not_found" {
				respData["status"] = "not_found"
			} else if herr.Code == "history_forbidden" {
				respData["status"] = "forbidden"
			}
			if herr.Truncated {
				respData["truncated"] = true
				respData["messages_truncated"] = true
			}
		} else {
			logger.Warn("GetSession 读取会话历史失败 session=" + id + ": " + err.Error())
		}
		ctx.JSON(http.StatusOK, gin.H{"msg": "获取会话成功（消息历史不可读: " + histErrMsg + "）", "data": respData})
		return
	}
	isBound := strings.TrimSpace(sess.SdkSessionID) != ""
	msgArr, historyErr, truncated, histStatus, corruptLines := service.ExtractSessionMessagesDetails(messages, isBound, hasActiveFirstTurn)
	if string(msgArr) == "[]" && historyErr == "" && sess.ForkedFromSessionID != "" && sess.SdkSessionID == "" && canReadForkParent(ctx, sess) {
		parent := service.Agent.Sessions.Get(sess.ForkedFromSessionID)
		parentBound := parent != nil && strings.TrimSpace(parent.SdkSessionID) != ""
		parentRaw, perr := service.Agent.SessionMessagesAuthorized(ctx.Request.Context(), sess.ForkedFromSessionID, service.SessionMessagesAuth{
			Principal:       principal,
			InternalPurpose: "fork_parent_context",
		})
		if perr != nil {
			var herr *service.SessionHistoryError
			if errors.As(perr, &herr) && herr != nil {
				historyErr = herr.Code + ": " + herr.Message
				if herr.Code == "history_not_found" {
					histStatus = "not_found"
				} else if herr.Code == "history_forbidden" {
					histStatus = "forbidden"
				}
				if herr.Truncated {
					truncated = true
				}
			} else {
				logger.Warn("GetSession 读取父会话历史失败 session=" + id + " parent=" + sess.ForkedFromSessionID + ": " + perr.Error())
				historyErr = "history_read_failed: 读取会话历史失败，请稍后重试"
			}
		} else {
			msgArr, historyErr, truncated, histStatus, corruptLines = service.ExtractSessionMessagesDetails(parentRaw, parentBound, false)
		}
	}
	respData := gin.H{
		"session":  sess,
		"messages": msgArr, "memory_disabled": policy.Disabled, "policy_revision": policy.Revision,
	}
	if histStatus != "" {
		respData["status"] = histStatus
	}
	if historyErr != "" {
		respData["history_error"] = historyErr
	}
	if truncated {
		respData["truncated"] = true
		respData["messages_truncated"] = true
	}
	if corruptLines > 0 {
		respData["corrupt_lines"] = corruptLines
	}
	if costs, err := service.Agent.Quota.SessionTurnCosts(ctx.Request.Context(), id); err != nil {
		logger.Warn("读取回合费用失败 session=" + id + ": " + err.Error())
		respData["turn_costs_unavailable"] = true
	} else if len(costs) != 0 {
		respData["turn_costs"] = costs
	}
	if recalls, rerr := service.Agent.GetSessionTurnMemoryRecallsForUser(ctx.Request.Context(), id, principalUserID(ctx), middle.GetPrincipal(ctx)); !policy.Disabled && rerr == nil && len(recalls) > 0 {
		respData["turn_memory_recalls"] = recalls
	}
	if sugg := service.Agent.GetPromptSuggestionForUser(ctx.Request.Context(), id, principalUserID(ctx)); sugg != nil {
		respData["prompt_suggestion"] = sugg
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取会话成功", "data": respData})
}

func canReadForkParent(ctx *gin.Context, fork *service.AgentSession) bool {
	parent := service.Agent.Sessions.Get(fork.ForkedFromSessionID)
	return parent != nil && service.IsSystemSession(parent) && service.CanPrincipalReadSession(parent, middle.GetPrincipal(ctx))
}

// DeleteSession 删除会话：DELETE /api/agent/sessions?id=s-xxx
func (a *agentCtl) DeleteSession(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	id := ctx.Query("id")
	if _, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, id); !ok {
		return
	}
	service.Agent.Sessions.Delete(id)
	ctx.JSON(http.StatusOK, gin.H{"msg": "会话已删除", "data": nil})
}

// RenameSession 手动重命名会话：PUT /api/agent/sessions/title  body: {"id","title"}
func (a *agentCtl) RenameSession(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.Sessions == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "session store 未初始化", "data": nil})
		return
	}
	req := new(struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	})
	if err := ctx.ShouldBindJSON(req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if req.ID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "id 不能为空", "data": nil})
		return
	}
	if _, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, req.ID); !ok {
		return
	}
	sess, err := service.Agent.Sessions.Rename(req.ID, req.Title)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "重命名成功", "data": sess})
}

// SummarizeSessionTitles 触发存量会话标题智能总结：POST /api/agent/sessions/summarize
func (a *agentCtl) SummarizeSessionTitles(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if p := middle.GetPrincipal(ctx); p != nil && !p.IsSuperAdmin && !p.Breakglass {
		RespondForbidden(ctx, "仅超级管理员可触发全量会话标题智能总结")
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.Sessions == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "session store 未初始化", "data": nil})
		return
	}
	queued := service.Agent.TriggerTitleBackfill(true)
	ctx.JSON(http.StatusOK, gin.H{"msg": "已触发会话标题智能总结", "data": gin.H{"queued": queued}})
}

// ListAudit 审计查询：GET /api/agent/audit?session_id=&tool_name=&decision=&actor=&page=&page_size=
// decision 支持 allow/allow_always/deny/timeout 精确匹配，confirm=全部确认决策，exec=全部执行记录
func (a *agentCtl) ListAudit(ctx *gin.Context) {
	if !RequirePlatformAnyPerm(ctx, "platform.audit.read", "agent.settings.manage") {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.Audit == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "审计存储未初始化", "data": nil})
		return
	}
	page, _ := strconv.Atoi(ctx.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(ctx.DefaultQuery("page_size", "50"))
	total, items := service.Agent.Audit.ListWithFilter(buildAgentAuditFilter(ctx, page, pageSize))
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取审计记录成功", "data": gin.H{
		"total": total,
		"items": items,
	}})
}

// InternalAudit sidecar → Go 的工具调用审计回调：POST /api/agent/internal/audit
// 校验 sidecar 共享 token + X-Kubea-MCP-Scope（强制服务端归因覆盖，绝不采信请求体身份）
func (a *agentCtl) InternalAudit(ctx *gin.Context) {
	a.handleInternalAudit(ctx)
}

const maxInternalSessionEntriesBodyBytes = 4 << 20

var internalSessionIDPattern = regexp.MustCompile(`^(?:pi:)?[A-Za-z0-9][A-Za-z0-9._-]{0,123}$`)

func validateInternalSdkSessionID(raw string) (string, bool) {
	sid := strings.TrimSpace(raw)
	if sid == "" || len(sid) > 128 || strings.Contains(sid, "..") {
		return "", false
	}
	if !internalSessionIDPattern.MatchString(sid) {
		return "", false
	}
	return sid, true
}

func (a *agentCtl) authorizeInternalSidecar(ctx *gin.Context) bool {
	if service.Agent == nil || !service.Agent.Enabled() {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "AI agent 功能未启用", "data": nil})
		return false
	}
	got := strings.TrimSpace(strings.TrimPrefix(ctx.GetHeader("Authorization"), "Bearer "))
	if token := strings.TrimSpace(service.Agent.SidecarToken()); token != "" {
		if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			ctx.JSON(http.StatusUnauthorized, gin.H{"msg": "unauthorized", "data": nil})
			return false
		}
		return true
	}
	if !service.IsLoopbackRemoteAddr(ctx.Request.RemoteAddr) {
		adminTok := strings.TrimSpace(config.AdminToken)
		if adminTok == "" || got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(adminTok)) != 1 {
			ctx.JSON(http.StatusUnauthorized, gin.H{"msg": "unauthorized", "data": nil})
			return false
		}
	}
	return true
}

// InternalListSessionEntries sidecar → Go 读取会话条目：GET /api/agent/internal/sessions/:sdkSessionID/entries?user_id=
func (a *agentCtl) InternalListSessionEntries(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	sid, ok := validateInternalSdkSessionID(ctx.Param("sdkSessionID"))
	if !ok {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "非法 sdkSessionID", "data": nil})
		return
	}
	userID, ok := a.resolveInternalSessionEntriesUserID(ctx, ctx.Query("user_id"))
	if !ok {
		return
	}
	entries, err := service.Agent.ListSessionEntries(ctx.Request.Context(), sid, userID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrSessionEntryOwnerMismatch):
			RespondForbidden(ctx, "会话条目归属用户不匹配")
		case errors.Is(err, store.ErrValidation):
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		default:
			logger.Error("读取会话条目失败 (session=" + sid + "): " + err.Error())
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "读取会话条目失败", "data": nil})
		}
		return
	}
	data := gin.H{"entries": entries}
	if repo, ok := service.Agent.SessionEntries.(interface {
		BranchBySDKSession(context.Context, string, string) (*store.AgentSessionBranchState, error)
	}); ok {
		head, err := repo.BranchBySDKSession(ctx.Request.Context(), sid, userID)
		if err != nil {
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "读取会话分支失败", "data": nil})
			return
		}
		if head != nil {
			data["active_leaf_entry_id"] = head.ActiveLeafEntryID
			data["branched"] = head.Branched
			data["branch_revision"] = head.BranchRevision
		}
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": data})
}

// InternalAppendSessionEntries sidecar → Go 幂等追加会话条目：POST /api/agent/internal/sessions/:sdkSessionID/entries
func (a *agentCtl) InternalAppendSessionEntries(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	sid, ok := validateInternalSdkSessionID(ctx.Param("sdkSessionID"))
	if !ok {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "非法 sdkSessionID", "data": nil})
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, maxInternalSessionEntriesBodyBytes)
	rawBody, err := io.ReadAll(ctx.Request.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "请求体超过 4 MiB 限制", "data": nil})
			return
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "读取请求体失败: " + err.Error(), "data": nil})
		return
	}
	req := new(struct {
		UserID  string                    `json:"user_id"`
		Entries []store.AgentSessionEntry `json:"entries"`
	})
	if err := json.Unmarshal(rawBody, req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	userID := strings.TrimSpace(req.UserID)
	if userID == "" {
		userID = strings.TrimSpace(ctx.Query("user_id"))
	}
	userID, ok = a.resolveInternalSessionEntriesUserID(ctx, userID)
	if !ok {
		return
	}
	if err := service.Agent.AppendSessionEntries(ctx.Request.Context(), sid, userID, req.Entries); err != nil {
		switch {
		case errors.Is(err, store.ErrBranchConflict):
			ctx.JSON(http.StatusConflict, gin.H{"msg": "会话分支已变化，请刷新历史", "data": nil})
		case errors.Is(err, store.ErrSessionEntryOwnerMismatch):
			RespondForbidden(ctx, "会话条目归属用户不匹配")
		case errors.Is(err, store.ErrValidation):
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		default:
			logger.Error("写入会话条目失败 (session=" + sid + "): " + err.Error())
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "写入会话条目失败", "data": nil})
		}
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": gin.H{"count": len(req.Entries)}})
}
