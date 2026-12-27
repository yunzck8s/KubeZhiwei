package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

const (
	// AgentSteerModeSteer 运行中插话纠偏模式
	AgentSteerModeSteer = "steer"
	// AgentSteerModeFollowUp 运行中排队追问模式
	AgentSteerModeFollowUp = "follow_up"
	// maxAgentSteerMessageBytes 单条纠偏/排队消息上限（32 KiB）
	maxAgentSteerMessageBytes = 32 * 1024
)

var errForbidden = errors.New("forbidden")

// IsForbiddenError 判断错误是否为权限拒绝错误。
func IsForbiddenError(err error) bool {
	return errors.Is(err, errForbidden)
}

func (s *AgentService) observeSidecarURLContext(ctx context.Context, sessionID, turnID string) context.Context {
	return WithSidecarURLObserver(ctx, func(scURL string) {
		validated, verr := ValidateSidecarTargetURL(scURL, s.cfg.SidecarURL)
		if verr != nil {
			logger.Warn("忽略响应头中非法 X-Kubea-Sidecar-Url: " + verr.Error())
			return
		}
		if Turns != nil {
			Turns.SetOwnerSidecar(sessionID, turnID, validated, "")
		}
	})
}

func (s *AgentService) handleInitEvent(sess *AgentSession, turnID string, data json.RawMessage) string {
	id, ok, _ := s.handleInitEventStrict(sess, turnID, data, nil)
	if !ok {
		return ""
	}
	return id
}

func (s *AgentService) handleInitEventStrict(sess *AgentSession, turnID string, data json.RawMessage, currentTurnSdkID *string) (acceptedID string, valid bool, rejectReason string) {
	return s.handleInitEventStrictForTurn(sess, turnID, data, currentTurnSdkID, false)
}

func (s *AgentService) handleInitEventStrictForTurn(sess *AgentSession, turnID string, data json.RawMessage, currentTurnSdkID *string, isShellMode bool) (acceptedID string, valid bool, rejectReason string) {
	var init struct {
		SdkSessionID string `json:"sdk_session_id"`
		SidecarURL   string `json:"sidecar_url"`
		SidecarPod   string `json:"sidecar_pod"`
	}
	if json.Unmarshal(data, &init) != nil {
		return "", false, "invalid_init_payload"
	}
	incomingID := strings.TrimSpace(init.SdkSessionID)
	if incomingID == "" {
		if !isShellMode {
			logger.Warn(fmt.Sprintf("拒绝非 Shell 会话 %s 的空 init sdk_session_id", sess.ID))
			return "", false, ErrCodeInvalidSessionBinding
		}
	} else {
		if isShellMode && incomingID != strings.TrimSpace(sess.SdkSessionID) {
			return "", false, ErrCodeInvalidSessionBinding
		}
		if currentTurnSdkID != nil && *currentTurnSdkID != "" && *currentTurnSdkID != incomingID {
			logger.Warn(fmt.Sprintf("H1/H3 guard: 拒绝会话 %s 同回合冲突二次 init (%s -> %s)", sess.ID, *currentTurnSdkID, incomingID))
			return "", false, ErrCodeInvalidSessionBinding
		}
		if !shouldAcceptSdkSessionID(sess.SdkSessionID, incomingID) {
			logger.Warn(fmt.Sprintf("H1/H3 guard: 拒绝将已有会话 %s (%s) 覆盖为 %s", sess.ID, sess.SdkSessionID, incomingID))
			return "", false, ErrCodeInvalidSessionBinding
		}
		acceptedID = incomingID
	}
	scURL := strings.TrimSpace(init.SidecarURL)
	scPod := strings.TrimSpace(init.SidecarPod)
	if scURL != "" {
		if validated, verr := ValidateSidecarTargetURL(scURL, s.cfg.SidecarURL); verr == nil {
			scURL = validated
		} else {
			logger.Warn("忽略 init 事件中非法 sidecar_url: " + verr.Error())
			scURL = ""
		}
	}
	if (scURL != "" || scPod != "") && Turns != nil {
		Turns.SetOwnerSidecar(sess.ID, turnID, scURL, scPod)
	}
	return acceptedID, true, ""
}

// RelayConfirm 把工具确认通过 Pub/Sub 转发到持有该回合的副本执行（要求显式 turn_id）
func (b *agentTurnBroker) RelayConfirm(ctx context.Context, ownerPod, sessionID, toolUseID, decision, reason string, answers map[string]string) error {
	turnID := targetTurnIDFromContext(ctx)
	if turnID == "" {
		return newTurnIDRequiredErr("确认中继必须提供有效的 turn_id")
	}
	return b.RelayConfirmForTurn(ctx, ownerPod, sessionID, turnID, toolUseID, decision, reason, answers)
}

// RelayConfirmForTurn 携带显式 turn_id 与操作者身份转发工具确认，防止过期确认命中新回合。
func (b *agentTurnBroker) RelayConfirmForTurn(ctx context.Context, ownerPod, sessionID, turnID, toolUseID, decision, reason string, answers map[string]string) error {
	tid := strings.TrimSpace(turnID)
	if tid == "" {
		return newTurnIDRequiredErr("确认中继必须提供有效的 turn_id")
	}
	return b.relayCtrlCommand(ctx, ownerPod, redisCtrlCommand{
		Kind:        "confirm_tool",
		SessionID:   sessionID,
		TurnID:      tid,
		ActorUserID: targetActorUserIDFromContext(ctx),
		ToolUseID:   toolUseID,
		Decision:    decision,
		Reason:      reason,
		Answers:     answers,
	})
}

// A new binding must belong to Pi. Existing bindings cannot change in place.
func shouldAcceptSdkSessionID(existing, incoming string) bool {
	ex, in := strings.TrimSpace(existing), strings.TrimSpace(incoming)
	return isValidPiSessionID(in) && (ex == "" || ex == in)
}

// SteerChat 向正在运行的回合提交插话纠偏（steer）或排队追问（follow_up）指令。
// 校验会话归属 RBAC、mode 枚举与消息大小；跨副本时经 Valkey turn_ctrl:<owner_pod> 中继并透传 409/404。
func (s *AgentService) SteerChat(ctx context.Context, actor *store.Principal, sessionID, message, mode string) error {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return fmt.Errorf("%w: session_id 不能为空", store.ErrValidation)
	}
	cleanMode := strings.TrimSpace(mode)
	if cleanMode != AgentSteerModeSteer && cleanMode != AgentSteerModeFollowUp {
		return fmt.Errorf("%w: mode 必须是 steer 或 follow_up", store.ErrValidation)
	}
	if strings.TrimSpace(message) == "" {
		return fmt.Errorf("%w: message 不能为空", store.ErrValidation)
	}
	if len(message) > maxAgentSteerMessageBytes {
		return fmt.Errorf("%w: message 超过最大长度限制 (%d 字节)", store.ErrValidation, maxAgentSteerMessageBytes)
	}
	if rawTaskID := targetTaskIDFromContext(ctx); rawTaskID != "" {
		if _, ok := ValidateSubagentTaskID(rawTaskID); !ok {
			return fmt.Errorf("%w: target_task_id 格式无效", store.ErrValidation)
		}
	}
	sess := s.Sessions.Get(sid)
	var liveTurn *LiveTurn
	if Turns != nil {
		liveTurn = Turns.Get(sid)
	}
	if sess == nil && liveTurn == nil {
		return store.ErrNotFound
	}
	if actor != nil && sess != nil && !CanPrincipalChatOnSession(sess, actor) {
		return fmt.Errorf("%w: 无权操作该会话", errForbidden)
	}
	if Turns != nil {
		turnID := targetTurnIDFromContext(ctx)
		if turnID == "" {
			return newTurnIDRequiredErr("插话请求必须提供有效的 turn_id")
		}
		uid, _ := principalUserAndActor(actor)
		ctx = WithTargetActorUserID(ctx, uid)
		if err := Turns.verifySteerActor(sid, turnID, uid); err != nil {
			return err
		}
		if ownerPod := Turns.OwnerPod(sid); ownerPod != "" && ownerPod != currentPodName() {
			return Turns.RelaySteerForTurn(ctx, ownerPod, sid, turnID, message, cleanMode)
		}
		ctx = WithTargetTurnID(ctx, turnID)
	}
	return s.steerTurnLocal(ctx, sid, message, cleanMode)
}

func (s *AgentService) steerTurnLocal(ctx context.Context, sessionID, message, mode string) error {
	expectedTurnID := targetTurnIDFromContext(ctx)
	if expectedTurnID == "" {
		return newTurnIDRequiredErr("插话请求必须提供有效的 turn_id")
	}
	if Turns != nil {
		if err := Turns.verifySteerActor(sessionID, expectedTurnID, targetActorUserIDFromContext(ctx)); err != nil {
			return err
		}
		t := Turns.Get(sessionID)
		if t == nil || t.Done() || t.TurnID() == "" {
			return newConfirmErr(http.StatusConflict, "turn_mismatch", "当前会话没有活跃回合")
		}
		if t.TurnID() != expectedTurnID {
			return newConfirmErr(http.StatusConflict, "turn_mismatch", "插话请求对应的回合已过期")
		}
	}
	targetURL := ""
	fromOwner := false
	if Turns != nil {
		targetURL = Turns.OwnerSidecarURLForTurn(sessionID, expectedTurnID)
		fromOwner = targetURL != ""
	}
	resolvedURL, err := ValidateSidecarTargetURL(targetURL, s.cfg.SidecarURL)
	if err != nil {
		if fromOwner {
			return newConfirmErr(http.StatusServiceUnavailable, "owner_invalid", "无法确认执行实例，已拒绝控制请求")
		}
		if err != nil {
			return err
		}
	}
	reqCtx, cancel := context.WithTimeout(WithTargetTurnID(ctx, expectedTurnID), turnCtrlRelayTimeout)
	defer cancel()
	runner := s.targetedSidecarRunner()
	_, serr := runner.SteerTurnAt(reqCtx, sessionID, resolvedURL, message, mode)
	if serr != nil {
		if IsSidecarUnreachableError(serr) && fromOwner && Turns != nil {
			logger.Warn(fmt.Sprintf("SteerChat 目标 sidecar 不可达 url=%s session=%s turn=%s: %v", resolvedURL, sessionID, expectedTurnID, serr))
			return newConfirmErr(http.StatusBadGateway, "sidecar_unreachable", "无法连接 AI 执行服务，请稍后重试")
		}
		// 保留 *SidecarHTTPError 以便上层精确透传 409 harness_unsupported / 404
		return serr
	}
	return nil
}

func (s *AgentService) resolveOwnerSidecarTarget(sessionID string) (targetURL, turnID string, fromOwner bool) {
	if Turns == nil {
		return "", "", false
	}
	targetURL = Turns.OwnerSidecarURL(sessionID)
	if t := Turns.Get(sessionID); t != nil {
		turnID = t.TurnID()
	}
	return targetURL, turnID, targetURL != ""
}

func (s *AgentService) targetedSidecarRunner() TargetedSidecarRunner {
	sidecarURL := ""
	sidecarTok := ""
	if s != nil && s.cfg != nil {
		sidecarURL = strings.TrimRight(strings.TrimSpace(s.cfg.SidecarURL), "/")
		sidecarTok = strings.TrimSpace(s.cfg.SidecarToken)
	}
	if s != nil && s.Runner != nil {
		if cr, ok := s.Runner.(*ClaudeSidecarRunner); ok {
			cr.SetEndpoint(sidecarURL, sidecarTok)
			return cr
		}
		if tr, ok := s.Runner.(TargetedSidecarRunner); ok {
			return tr
		}
	}
	return NewClaudeSidecarRunner(sidecarURL, sidecarTok)
}

// RelaySteer 把运行中纠偏/排队指令通过 Pub/Sub 转发到持有该回合的副本执行（要求显式 turn_id）。
func (b *agentTurnBroker) RelaySteer(ctx context.Context, ownerPod, sessionID, message, mode string) error {
	turnID := targetTurnIDFromContext(ctx)
	if turnID == "" {
		return newTurnIDRequiredErr("插话中继必须提供有效的 turn_id")
	}
	return b.RelaySteerForTurn(ctx, ownerPod, sessionID, turnID, message, mode)
}

// RelaySteerForTurn 携带显式 turn_id 中继 steer/follow_up 指令。
func (b *agentTurnBroker) RelaySteerForTurn(ctx context.Context, ownerPod, sessionID, turnID, message, mode string) error {
	tid := strings.TrimSpace(turnID)
	if tid == "" {
		return newTurnIDRequiredErr("插话中继必须提供有效的 turn_id")
	}
	return b.relayCtrlCommand(ctx, ownerPod, redisCtrlCommand{
		Kind:         "steer_turn",
		ActorUserID:  targetActorUserIDFromContext(ctx),
		SessionID:    sessionID,
		TurnID:       tid,
		TargetTaskID: targetTaskIDFromContext(ctx),
		Message:      message,
		Mode:         mode,
	})
}

// SetOwnerSidecar 记录持有活跃回合的 Sidecar 副本直连地址与 Pod 标识，并同步镜像到 Valkey turn meta。
func (b *agentTurnBroker) SetOwnerSidecar(sessionID, turnID, sidecarURL, sidecarPod string) {
	if b == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	scURL := strings.TrimRight(strings.TrimSpace(sidecarURL), "/")
	scPod := strings.TrimSpace(sidecarPod)
	if sid == "" || (scURL == "" && scPod == "") {
		return
	}
	b.mu.Lock()
	local := b.turns[sid]
	b.mu.Unlock()
	if local != nil {
		local.mu.Lock()
		if !local.isInactiveLocked() && (turnID == "" || local.turnID == turnID) {
			changed := false
			if scURL != "" && local.ownerSidecarURL != scURL {
				local.ownerSidecarURL = scURL
				local.pinnedSidecarURL = scURL
				changed = true
			} else if scURL != "" && local.pinnedSidecarURL == "" {
				local.pinnedSidecarURL = scURL
			}
			if scPod != "" && local.ownerSidecarPod != scPod {
				local.ownerSidecarPod = scPod
				changed = true
			}
			if changed {
				meta := local.buildRedisMetaLocked(local.nextRedisSeq)
				local.mu.Unlock()
				local.mirrorMetaOnlyToRedis(sid, meta)
				return
			}
		}
		local.mu.Unlock()
		return
	}
	if meta := b.loadRemoteTurnMeta(sid); meta != nil && !meta.Done && (turnID == "" || meta.TurnID == turnID) {
		if scURL != "" {
			meta.OwnerSidecarURL = scURL
		}
		if scPod != "" {
			meta.OwnerSidecarPod = scPod
		}
		b.saveRemoteTurnMeta(sid, *meta)
	}
}

// OwnerSidecarURL 返回会话当前活跃回合所在的 Sidecar 副本直连地址（未知或已结束返回空）。
func (b *agentTurnBroker) OwnerSidecarURL(sessionID string) string {
	if b == nil || strings.TrimSpace(sessionID) == "" {
		return ""
	}
	sid := strings.TrimSpace(sessionID)
	b.mu.Lock()
	local := b.turns[sid]
	b.mu.Unlock()
	var inactiveLocalTID string
	if local != nil {
		local.mu.Lock()
		running := !local.isInactiveLocked()
		scURL := local.ownerSidecarURL
		inactiveLocalTID = strings.TrimSpace(local.turnID)
		local.mu.Unlock()
		if running {
			if b.verifyLocalActiveInRedis(context.Background(), sid, inactiveLocalTID) {
				return scURL
			}
			inactiveLocalTID = ""
		}
	}
	if meta, ok := b.loadActiveRemoteTurnMeta(sid, ""); ok {
		if inactiveLocalTID != "" && meta.TurnID == inactiveLocalTID {
			return ""
		}
		return strings.TrimRight(strings.TrimSpace(meta.OwnerSidecarURL), "/")
	}
	return ""
}

// clearOwnerSidecarLease 在目标 sidecar 副本失联时安全清理过期 owner_sidecar_* 租约。
// releaseTurn=true 时同步释放 Valkey 活跃回合锁并将元信息标记为已停止，避免会话永久挂起。
func (b *agentTurnBroker) clearOwnerSidecarLease(sessionID, turnID string, releaseTurn bool) {
	if b == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	b.mu.Lock()
	local := b.turns[sid]
	b.mu.Unlock()
	var activeTurnID string
	localHandled := false
	if local != nil {
		local.mu.Lock()
		if turnID == "" || local.turnID == turnID {
			localHandled = true
			activeTurnID = local.turnID
			alreadyLost := local.leaseLost.Load()
			local.ownerSidecarURL = ""
			local.ownerSidecarPod = ""
			var subsToClose []chan TurnEvent
			if releaseTurn && !local.done {
				local.stopped = true
				local.done = true
				local.endedAt = time.Now()
				for id, ch := range local.subs {
					subsToClose = append(subsToClose, ch)
					delete(local.subs, id)
				}
			}
			meta := local.buildRedisMetaLocked(local.nextRedisSeq)
			if releaseTurn {
				meta.Stopped = true
				meta.Done = true
				meta.EndedAtNs = local.endedAt.UnixNano()
			}
			local.mu.Unlock()
			for _, ch := range subsToClose {
				close(ch)
			}
			if releaseTurn {
				local.stopLeaseRenewer()
				b.mu.Lock()
				if b.turns[sid] == local {
					delete(b.turns, sid)
				}
				b.mu.Unlock()
			}
			if !alreadyLost {
				local.mirrorMetaOnlyToRedis(sid, meta)
			}
		} else {
			local.mu.Unlock()
		}
	}
	if !localHandled {
		if meta := b.loadRemoteTurnMeta(sid); meta != nil && (turnID == "" || meta.TurnID == turnID) {
			activeTurnID = meta.TurnID
			meta.OwnerSidecarURL = ""
			meta.OwnerSidecarPod = ""
			if releaseTurn && !meta.Done {
				meta.Stopped = true
				meta.Done = true
				meta.EndedAtNs = time.Now().UnixNano()
			}
			b.saveRemoteTurnMeta(sid, *meta)
		}
	}
	if releaseTurn {
		if activeTurnID == "" {
			activeTurnID = strings.TrimSpace(turnID)
		}
		if activeTurnID != "" {
			b.releaseRemoteTurnActive(sid, activeTurnID)
		}
	}
}

func (b *agentTurnBroker) saveRemoteTurnMeta(sessionID string, meta redisTurnMeta) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(meta.TurnID) == "" {
		return
	}
	metaRaw, legacy, err := marshalTurnMeta(meta)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
	defer cancel()
	keys := []string{store.RedisKeyAgentTurnActive(sessionID), meta.redisKey()}
	if !meta.legacyV3 {
		keys = append(keys, store.RedisKeyAgentTurnMetaV3(sessionID))
	}
	if res, err := turnMetaUpdateIfOwnedScript.Run(ctx, rt.Redis.Client(), keys, meta.TurnID, metaRaw, turnRetain.Milliseconds(), legacy).Int64(); err != nil {
		logger.Warn("更新 Redis turn meta owner_sidecar 失败: " + err.Error())
	} else if res == 0 {
		logger.Warn("忽略过期回合的 owner_sidecar 元数据写入 session=" + sessionID + " turn=" + meta.TurnID)
	}
}

func (t *LiveTurn) mirrorMetaOnlyToRedis(sid string, meta redisTurnMeta) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || strings.TrimSpace(sid) == "" || strings.TrimSpace(meta.TurnID) == "" {
		return
	}
	t.redisMu.Lock()
	metaRaw, legacy, err := marshalTurnMeta(meta)
	if err != nil {
		t.redisMu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
	res, rerr := turnMetaUpdateIfOwnedScript.Run(ctx, rt.Redis.Client(), []string{
		store.RedisKeyAgentTurnActive(sid), store.RedisKeyAgentTurnMeta(sid), store.RedisKeyAgentTurnMetaV3(sid),
	}, meta.TurnID, metaRaw, turnRetain.Milliseconds(), legacy).Int64()
	t.redisMu.Unlock()
	cancel()
	if rerr != nil {
		logger.Warn("镜像 owner_sidecar 到 Redis turn meta 失败: " + rerr.Error())
	} else if res == 0 {
		t.triggerLeaseLost()
	}
}
