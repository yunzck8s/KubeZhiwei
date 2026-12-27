package controller

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

func registerAgentMemoryInboxRoutes(r *gin.Engine) {
	r.POST("/api/agent/experiences/:id/reference", Agent.RecordExperienceReference)
	r.GET("/api/agent/memories/dream/preference", Agent.PersonalDreamPreference)
	r.PUT("/api/agent/memories/dream/preference", Agent.PersonalDreamPreference)
	r.POST("/api/agent/memories/dream/run", Agent.RunMemoryDream)
	r.GET("/api/agent/memories/dream/runs", Agent.ListMemoryDreamRuns)
}

func resolveSelfUserID(ctx *gin.Context) (string, bool) {
	uid := strings.TrimSpace(principalUserID(ctx))
	if uid == "" {
		RespondForbidden(ctx, "缺少当前用户身份，禁止访问个人记忆收件箱")
		return "", false
	}
	return uid, true
}

// ListPersonalMemoryInbox 查询本人个人记忆收件箱：GET /api/agent/memories/inbox
// 严格 self-only（即使具备 agent.settings.manage 的管理员也禁止查看他人收件箱）。
func (a *agentCtl) ListPersonalMemoryInbox(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.MemoryInbox == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "MemoryInbox 服务未初始化", "data": nil})
		return
	}
	uid, ok := resolveSelfUserID(ctx)
	if !ok {
		return
	}
	limit := 50
	if raw := strings.TrimSpace(ctx.Query("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	items, err := service.Agent.MemoryInbox.ListItems(ctx.Request.Context(), uid, ctx.Query("status"), limit)
	if err != nil {
		logger.Warn("读取个人记忆收件箱失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "读取个人记忆收件箱失败，请稍后重试", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取个人记忆收件箱成功", "data": items})
}

// DecidePersonalMemoryInbox 本人审批收件箱提案：POST /api/agent/memories/inbox/:id/decision
// body: {"decision":"accept"|"reject","expected_revision":1}；版本冲突返回 409，仅 accept 晋升至 agent_personal_memories。
func (a *agentCtl) DecidePersonalMemoryInbox(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.MemoryInbox == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "MemoryInbox 服务未初始化", "data": nil})
		return
	}
	uid, ok := resolveSelfUserID(ctx)
	if !ok {
		return
	}
	id := strings.TrimSpace(ctx.Param("id"))
	var req struct {
		Decision         string `json:"decision"`
		ExpectedRevision int64  `json:"expected_revision"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	inboxItem, promoted, err := service.Agent.MemoryInbox.DecideItem(ctx.Request.Context(), uid, id, req.Decision, req.ExpectedRevision)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			ctx.JSON(http.StatusNotFound, gin.H{"msg": "收件箱条目不存在", "data": nil})
		case errors.Is(err, store.ErrConflict):
			ctx.JSON(http.StatusConflict, gin.H{"msg": "收件箱条目版本或状态已变化，请刷新后重试", "data": nil})
		case errors.Is(err, store.ErrValidation):
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "审批参数无效: " + err.Error(), "data": nil})
		default:
			logger.Warn("审批个人记忆收件箱失败: " + err.Error())
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "审批失败，请稍后重试", "data": nil})
		}
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "审批已完成",
		"data": gin.H{
			"inbox_item":      inboxItem,
			"personal_memory": promoted,
		},
	})
}

// RecordExperienceReference 幂等记录排障经验显式引用事件：POST /api/agent/experiences/:id/reference
func (a *agentCtl) RecordExperienceReference(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.MemoryV2 == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "MemoryV2 服务未初始化", "data": nil})
		return
	}
	uid, ok := resolveSelfUserID(ctx)
	if !ok {
		return
	}
	expID := strings.TrimSpace(ctx.Param("id"))
	exp, err := service.Agent.MemoryV2.GetExperience(ctx.Request.Context(), expID)
	if err != nil || exp == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "排障经验不存在", "data": nil})
		return
	}
	if exp.Status != store.ExperienceStatusPublished && !isAgentPlatformAdmin(ctx) && exp.AuthorUserID != uid {
		RespondForbidden(ctx, "仅允许引用已发布或本人的排障经验")
		return
	}
	// 允许省略请求体。格式错误时不能使用部分解码的字段计数或续期。
	decoder := json.NewDecoder(ctx.Request.Body)
	var fields map[string]json.RawMessage
	err = decoder.Decode(&fields)
	if !errors.Is(err, io.EOF) && (err != nil || fields == nil || decoder.Decode(new(any)) != io.EOF) {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "引用参数无效", "data": nil})
		return
	}
	var sessionID, turnID, evType string
	for key, target := range map[string]*string{"session_id": &sessionID, "turn_id": &turnID, "event_type": &evType} {
		if raw, present := fields[key]; present && (string(raw) == "null" || json.Unmarshal(raw, target) != nil) {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "引用参数无效", "data": nil})
			return
		}
	}
	evType = strings.TrimSpace(evType)
	if evType == "" {
		evType = store.MemoryRefEventExplicit
	}
	switch evType {
	case store.MemoryRefEventExplicit, store.MemoryRefEventDetailRead, store.MemoryRefEventCite, store.MemoryRefEventAdopt, store.MemoryRefEventIrrelevant:
	default:
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "无效的 event_type", "data": nil})
		return
	}
	var revision int64
	if raw, ok := fields["expected_revision"]; ok && (json.Unmarshal(raw, &revision) != nil || revision < 1) {
		memoryFailure(ctx, store.ErrValidation)
		return
	}
	sessionID, turnID = strings.TrimSpace(sessionID), strings.TrimSpace(turnID)
	if len(turnID) > 128 || len(sessionID) > 64 {
		memoryFailure(ctx, store.ErrValidation)
		return
	}
	visibility := service.CurrentExperienceVisibility(ctx.Request.Context(), uid, false, middle.GetPrincipal(ctx))
	if !visibility.Allows(exp.ClusterScope, exp.NamespaceScope) {
		memoryFailure(ctx, store.ErrNotFound)
		return
	}
	if sessionID != "" {
		if turnID == "" {
			memoryFailure(ctx, store.ErrValidation)
			return
		}
		if _, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, sessionID); !ok {
			return
		}
		policy, e := service.Agent.MemoryInbox.SessionPolicy(ctx.Request.Context(), uid, sessionID, nil, 0)
		if e != nil || policy.Disabled {
			memoryFailure(ctx, store.ErrConflict)
			return
		}
		records, e := service.Agent.GetSessionTurnMemoryRecalls(ctx.Request.Context(), sessionID)
		if e != nil {
			memoryFailure(ctx, e)
			return
		}
		current := records[turnID]
		found := false
		if current != nil && current.UserID == uid {
			for _, r := range current.Recalls {
				if r.Layer == "experience" && r.ID == exp.ID {
					if revision != 0 && revision != r.Revision {
						memoryFailure(ctx, store.ErrConflict)
						return
					}
					revision = r.Revision
					found = true
					break
				}
			}
		}
		if !found {
			memoryFailure(ctx, store.ErrNotFound)
			return
		}
	}
	var renewed bool
	recorded, err := service.Agent.MemoryV2.RecordExperienceReference(ctx.Request.Context(), store.ExperienceReferenceEvent{
		ExperienceID: exp.ID, Revision: revision, Renewed: &renewed,
		UserID:    uid,
		SessionID: sessionID,
		TurnID:    turnID,
		EventType: evType,
	})
	if err != nil {
		respondExperienceMutationError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "引用事件已记录", "data": gin.H{"experience_id": exp.ID, "recorded": recorded, "renewed": renewed}})
}

// QuarantineExperience 隔离排障经验（仅管理员）：POST /api/agent/experiences/:id/quarantine
func (a *agentCtl) QuarantineExperience(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.settings.manage") || !a.available(ctx) {
		return
	}
	if service.Agent.MemoryV2 == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "MemoryV2 服务未初始化", "data": nil})
		return
	}
	var req struct {
		ExpectedRevision int64  `json:"expected_revision"`
		Reason           string `json:"reason"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if req.ExpectedRevision < 1 {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "expected_revision 必须为正整数", "data": nil})
		return
	}
	id := strings.TrimSpace(ctx.Param("id"))
	saved, err := service.Agent.MemoryV2.QuarantineExperience(ctx.Request.Context(), id, req.ExpectedRevision, req.Reason)
	if err != nil {
		respondExperienceMutationError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "排障经验已隔离", "data": saved})
}

// PersonalDreamPreference 读取或设置当前用户的个人记忆与整理偏好。
func (a *agentCtl) PersonalDreamPreference(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	uid, ok := resolveSelfUserID(ctx)
	if !ok {
		return
	}
	inbox := service.Agent.MemoryInbox
	if inbox == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "MemoryInbox 服务未初始化", "data": nil})
		return
	}
	var prefs store.PersonalMemoryPreferences
	var err error
	if ctx.Request.Method == http.MethodPut {
		var rawMap map[string]json.RawMessage
		if err := ctx.ShouldBindJSON(&rawMap); err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "偏好参数必须为有效 JSON 对象", "data": nil})
			return
		}
		parseBoolField := func(key string) (*bool, bool) {
			raw, exists := rawMap[key]
			if !exists {
				return nil, true
			}
			var val bool
			trimmed := strings.TrimSpace(string(raw))
			if trimmed == "null" || json.Unmarshal(raw, &val) != nil {
				return nil, false
			}
			return &val, true
		}
		dreamPtr, ok1 := parseBoolField("dream_enabled")
		autoPtr, ok2 := parseBoolField("memory_auto_write")
		extractPtr, ok3 := parseBoolField("post_turn_extract_enabled")
		auto, ok4 := parseBoolField("auto_memory_enabled")
		hygiene, ok5 := parseBoolField("hygiene_enabled")
		var expected int64
		if auto != nil || hygiene != nil {
			if json.Unmarshal(rawMap["expected_revision"], &expected) != nil || expected < 1 || dreamPtr != nil || autoPtr != nil || extractPtr != nil {
				ctx.JSON(400, gin.H{"msg": "需要当前偏好版本，不能混用旧开关"})
				return
			}
		}
		if dreamPtr != nil && *dreamPtr || autoPtr != nil && *autoPtr || extractPtr != nil && *extractPtr {
			ctx.JSON(400, gin.H{"msg": "旧开关只能关闭，请使用新版记忆偏好并提供版本", "data": nil})
			return
		}
		if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "偏好字段必须为布尔值", "data": nil})
			return
		}
		if auto == nil && hygiene == nil && dreamPtr == nil && autoPtr == nil && extractPtr == nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "至少需要提供一个偏好字段", "data": nil})
			return
		}
		prefs, err = inbox.PatchUserMemoryPreferences(ctx.Request.Context(), uid, store.PersonalMemoryPreferencesPatch{
			ExpectedRevision: expected, AutoMemoryEnabled: auto, HygieneEnabled: hygiene, DreamEnabled: dreamPtr, MemoryAutoWrite: autoPtr, PostTurnExtractEnabled: extractPtr,
		})
	} else {
		prefs, err = inbox.GetUserMemoryPreferences(ctx.Request.Context(), uid)
	}
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			memoryFailure(ctx, err)
			return
		}
		logger.Warn("访问个人记忆整理设置失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "访问个人记忆整理设置失败", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "个人记忆整理设置", "data": prefs})
}

// RunMemoryDream 手动触发记忆梦境整理：POST /api/agent/memories/dream/run
// scope="system" 需 agent.settings.manage；scope="personal" 需 agent.chat 且仅限本人。
func (a *agentCtl) RunMemoryDream(ctx *gin.Context) {
	if !a.available(ctx) {
		return
	}
	if service.Agent.DreamWorker == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "DreamWorker 服务未初始化", "data": nil})
		return
	}
	var req struct {
		Scope     string          `json:"scope"`
		SessionID json.RawMessage `json:"session_id"`
		Force     bool            `json:"force"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if req.SessionID != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "整理只处理已保存的自动笔记，不接受 session_id", "data": nil})
		return
	}
	switch scope {
	case store.DreamScopeSystem:
		if !RequirePlatformPerm(ctx, "agent.settings.manage") {
			return
		}
		run, err := service.Agent.DreamWorker.RunSystem(ctx.Request.Context())
		if err != nil {
			logger.Warn("触发系统梦境整理失败: " + err.Error())
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "系统梦境整理失败", "data": nil})
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"msg": "系统梦境整理已完成", "data": run})
	case store.DreamScopePersonal:
		if !RequireAgentChatPerm(ctx) {
			return
		}
		uid, ok := resolveSelfUserID(ctx)
		if !ok {
			return
		}
		run, err := service.Agent.DreamWorker.RunPersonalWithOptions(ctx.Request.Context(), uid, "", req.Force)
		if err != nil {
			if errors.Is(err, store.ErrValidation) || errors.Is(err, store.ErrConflict) {
				memoryFailure(ctx, err)
				return
			}
			logger.Warn("触发个人梦境整理失败: " + err.Error())
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "个人梦境整理失败", "data": nil})
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"msg": "个人梦境整理已完成", "data": run})
	default:
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "scope 必须为 system 或 personal", "data": nil})
	}
}

// ListMemoryDreamRuns 查询梦境整理执行历史：GET /api/agent/memories/dream/runs?scope=system|personal
func (a *agentCtl) ListMemoryDreamRuns(ctx *gin.Context) {
	if !a.available(ctx) {
		return
	}
	if service.Agent.MemoryInbox == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "MemoryInbox 服务未初始化", "data": nil})
		return
	}
	scope := strings.ToLower(strings.TrimSpace(ctx.Query("scope")))
	if scope == "" {
		if isAgentPlatformAdmin(ctx) {
			scope = store.DreamScopeSystem
		} else {
			scope = store.DreamScopePersonal
		}
	}
	limit := 30
	if raw := strings.TrimSpace(ctx.Query("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	var uid string
	switch scope {
	case store.DreamScopeSystem:
		if !RequirePlatformPerm(ctx, "agent.settings.manage") {
			return
		}
	case store.DreamScopePersonal:
		if !RequireAgentChatPerm(ctx) {
			return
		}
		var ok bool
		uid, ok = resolveSelfUserID(ctx)
		if !ok {
			return
		}
	default:
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "scope 必须为 system 或 personal", "data": nil})
		return
	}
	runs, err := service.Agent.MemoryInbox.ListDreamRuns(ctx.Request.Context(), scope, uid, limit)
	if err != nil {
		logger.Warn("读取梦境整理运行历史失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "读取运行历史失败，请稍后重试", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取梦境整理历史成功", "data": runs})
}
