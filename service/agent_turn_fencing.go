package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

// ErrTurnIDRequired 表示请求缺少权威 turn_id（HTTP 400 / code: turn_id_required）。
var ErrTurnIDRequired = errors.New("turn_id is required")

func newTurnIDRequiredErr(msg string) *ConfirmValidationError {
	if strings.TrimSpace(msg) == "" {
		msg = "turn_id 不能为空"
	}
	return &ConfirmValidationError{
		Status: http.StatusBadRequest,
		Code:   "turn_id_required",
		Msg:    msg,
		Err:    ErrTurnIDRequired,
	}
}

const (
	runningTurnMemberSep   = "|"
	stopTimeoutRetryWindow = 2 * time.Second
)

func runningTurnMember(sessionID, turnID string) string {
	return strings.TrimSpace(sessionID) + runningTurnMemberSep + strings.TrimSpace(turnID)
}

func parseRunningTurnMember(member string) (sessionID, turnID string, ok bool) {
	m := strings.TrimSpace(member)
	sep := strings.LastIndexByte(m, '|')
	if sep <= 0 || sep >= len(m)-1 {
		return "", "", false
	}
	sid := strings.TrimSpace(m[:sep])
	tid := strings.TrimSpace(m[sep+1:])
	if sid == "" || tid == "" {
		return "", "", false
	}
	return sid, tid, true
}

func addRunningTurnIndex(ctx context.Context, rs *store.RedisStore, sid, tid string) error {
	if rs == nil || strings.TrimSpace(sid) == "" {
		return nil
	}
	var err error
	if strings.TrimSpace(tid) != "" {
		err = rs.Client().SAdd(ctx, store.RedisKeyAgentRunningTurnsV2(), runningTurnMember(sid, tid)).Err()
	}
	// Best-effort R0 兼容写入 legacy running 集合（与 v2 共享 {turns} 槽位标签）
	_ = rs.Client().SAdd(ctx, store.RedisKeyAgentRunningTurns(), sid).Err()
	return err
}

func removeRunningTurnIndex(ctx context.Context, rs *store.RedisStore, sid, tid string) error {
	if rs == nil || strings.TrimSpace(sid) == "" {
		return nil
	}
	var err error
	if strings.TrimSpace(tid) != "" {
		err = rs.Client().SRem(ctx, store.RedisKeyAgentRunningTurnsV2(), runningTurnMember(sid, tid)).Err()
	}
	// 仅在 activeKey 已为空或仍指向本回合时移除 legacy sid，避免 Turn A 误删 Turn B
	curActive, getErr := rs.Client().Get(ctx, store.RedisKeyAgentTurnActive(sid)).Result()
	if errors.Is(getErr, redis.Nil) || (getErr == nil && (curActive == "" || (strings.TrimSpace(tid) != "" && curActive == tid))) {
		_ = rs.Client().SRem(ctx, store.RedisKeyAgentRunningTurns(), sid).Err()
	}
	return err
}

// isInactiveLocked 判断本地回合是否已失效（调用方需持有 t.mu）。
func (t *LiveTurn) isInactiveLocked() bool {
	if t == nil {
		return true
	}
	return t.done || t.stopped || t.stopping || t.leaseLost.Load()
}

// triggerLeaseLost 幂等标记失租、取消本回合 ctx 并按固定 Sidecar URL 精确中止上游回合。
func (t *LiveTurn) triggerLeaseLost() {
	if t == nil {
		return
	}
	t.leaseLost.Store(true)
	t.onLeaseLostOnce.Do(func() {
		t.mu.Lock()
		sid := t.sessionID
		tid := t.turnID
		cancelFn := t.cancelTurnFn
		pinnedURL := firstNonEmptyTrimmed(t.pinnedSidecarURL, t.ownerSidecarURL)
		t.mu.Unlock()
		logger.Warn(fmt.Sprintf("HA 回合租约丢失，中止执行并通知 Sidecar session=%s turn=%s", sid, tid))
		if cancelFn != nil {
			cancelFn()
		}
		if t.broker != nil && sid != "" && tid != "" {
			if t.broker.stopUpstreamTurnAt != nil {
				_ = t.broker.stopUpstreamTurnAt(sid, tid, pinnedURL)
			} else if t.broker.stopUpstreamTurn != nil {
				_ = t.broker.stopUpstreamTurn(sid, tid)
			} else if t.broker.stopUpstream != nil {
				_ = t.broker.stopUpstream(sid)
			}
		}
	})
}

// SetTurnDefaultCluster 为指定活跃回合固化默认目标集群（并镜像至 Valkey turn meta）。
func (b *agentTurnBroker) SetTurnDefaultCluster(sessionID, turnID, cluster string) {
	if b == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	cl := strings.TrimSpace(cluster)
	if sid == "" || tid == "" || cl == "" {
		return
	}
	b.mu.Lock()
	local := b.turns[sid]
	b.mu.Unlock()
	if local != nil {
		local.mu.Lock()
		if !local.isInactiveLocked() && local.turnID == tid && local.defaultCluster != cl {
			local.defaultCluster = cl
			meta := local.buildRedisMetaLocked(local.nextRedisSeq)
			local.mu.Unlock()
			local.mirrorMetaOnlyToRedis(sid, meta)
			return
		}
		local.mu.Unlock()
		return
	}
	if meta := b.loadRemoteTurnMeta(sid); meta != nil && !meta.Done && !meta.Stopped && meta.TurnID == tid && meta.DefaultCluster != cl {
		meta.DefaultCluster = cl
		b.saveRemoteTurnMeta(sid, *meta)
	}
}

// ActiveTurnID 返回会话当前活跃回合 ID（排除已完成/停止/停止中/失租回合，HA 下经权威 activeKey+meta 核验）。
func (b *agentTurnBroker) ActiveTurnID(sessionID string) string {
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
		inactive := local.isInactiveLocked()
		tid := strings.TrimSpace(local.turnID)
		local.mu.Unlock()
		if !inactive && tid != "" {
			if b.verifyLocalActiveInRedis(context.Background(), sid, tid) {
				return tid
			}
			if rmeta, ok := b.loadActiveRemoteTurnMeta(sid, ""); ok && rmeta.TurnID != tid {
				return strings.TrimSpace(rmeta.TurnID)
			}
			return ""
		}
		inactiveLocalTID = tid
	}
	if rmeta, ok := b.loadActiveRemoteTurnMeta(sid, ""); ok {
		if inactiveLocalTID != "" && rmeta.TurnID == inactiveLocalTID {
			return ""
		}
		return strings.TrimSpace(rmeta.TurnID)
	}
	return ""
}

// IsActiveInitialBindingTurn 判断会话当前是否处于由空 sdk_session_id 发起的活跃首绑回合（HA 下经权威 activeKey+meta 核验）。
func (b *agentTurnBroker) IsActiveInitialBindingTurn(sessionID string) bool {
	if b == nil || strings.TrimSpace(sessionID) == "" {
		return false
	}
	sid := strings.TrimSpace(sessionID)
	b.mu.Lock()
	local := b.turns[sid]
	b.mu.Unlock()
	var inactiveLocalTID string
	if local != nil {
		local.mu.Lock()
		inactive := local.isInactiveLocked()
		tid := strings.TrimSpace(local.turnID)
		isInit := local.isInitialBindingTurn
		local.mu.Unlock()
		if !inactive && tid != "" {
			if b.verifyLocalActiveInRedis(context.Background(), sid, tid) {
				return isInit
			}
			if rmeta, ok := b.loadActiveRemoteTurnMeta(sid, ""); ok && rmeta.TurnID != tid {
				return rmeta.IsInitialBindingTurn
			}
			return false
		}
		inactiveLocalTID = tid
	}
	if rmeta, ok := b.loadActiveRemoteTurnMeta(sid, ""); ok {
		if inactiveLocalTID != "" && rmeta.TurnID == inactiveLocalTID {
			return false
		}
		return rmeta.IsInitialBindingTurn
	}
	return false
}

// VerifyActiveTurnOwnership 校验当前会话与回合仍为活跃且拥有权威租约（HA 下核验 activeKey+meta 原子一致）。
func (b *agentTurnBroker) VerifyActiveTurnOwnership(ctx context.Context, sessionID, turnID string) error {
	if b == nil {
		return newConfirmErr(http.StatusServiceUnavailable, "turn_broker_unavailable", "回合代理未初始化")
	}
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if sid == "" || tid == "" {
		return newTurnIDRequiredErr("session_id 与 turn_id 不能为空")
	}
	b.mu.Lock()
	local := b.turns[sid]
	b.mu.Unlock()
	if local != nil {
		local.mu.Lock()
		inactive := local.isInactiveLocked()
		localTID := strings.TrimSpace(local.turnID)
		local.mu.Unlock()
		if localTID == tid && inactive {
			return newConfirmErr(http.StatusConflict, "turn_inactive", "当前回合已结束、停止或失租")
		}
		if localTID != "" && localTID != tid && !inactive && !b.hasRemoteAuthority() {
			return newConfirmErr(http.StatusConflict, "turn_mismatch", "当前回合与活跃回合不匹配")
		}
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		_, active, ok, err := b.loadActiveRemoteTurnMetaChecked(ctx, sid, tid)
		if err != nil {
			return newConfirmErr(http.StatusServiceUnavailable, "turn_lease_check_failed", "回合租约校验暂不可用，请稍后重试")
		}
		if !ok || active != tid {
			return newConfirmErr(http.StatusConflict, "turn_lease_lost", "当前回合租约已失效或被新回合取代")
		}
		return nil
	}
	if local == nil {
		return newConfirmErr(http.StatusConflict, "turn_not_found", "未找到对应的活跃回合")
	}
	local.mu.Lock()
	defer local.mu.Unlock()
	if local.isInactiveLocked() || strings.TrimSpace(local.turnID) != tid {
		return newConfirmErr(http.StatusConflict, "turn_inactive", "当前回合已结束、停止或失租")
	}
	return nil
}

func (b *agentTurnBroker) loadActiveRemoteTurnMeta(sessionID, expectedTurnID string) (*redisTurnMeta, bool) {
	meta, _, ok, _ := b.loadActiveRemoteTurnMetaChecked(context.Background(), sessionID, expectedTurnID)
	return meta, ok
}

func (b *agentTurnBroker) loadActiveRemoteTurnMetaChecked(ctx context.Context, sessionID, expectedTurnID string) (*redisTurnMeta, string, bool, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || strings.TrimSpace(sessionID) == "" {
		return nil, "", false, nil
	}
	sid := strings.TrimSpace(sessionID)
	expTurn := strings.TrimSpace(expectedTurnID)
	if ctx == nil {
		ctx = context.Background()
	}
	rctx, cancel := context.WithTimeout(ctx, turnRedisOpTimeout)
	defer cancel()
	res, err := turnActiveMetaLookupScript.Run(
		rctx,
		rt.Redis.Client(),
		[]string{store.RedisKeyAgentTurnActive(sid), store.RedisKeyAgentTurnMeta(sid), store.RedisKeyAgentTurnStopping(sid), store.RedisKeyAgentTurnMetaV3(sid)},
		expTurn,
	).Result()
	if err != nil {
		logger.Warn("原子读取 Redis turn active+meta 失败: " + err.Error())
		return nil, "", false, err
	}
	arr, ok := res.([]any)
	if !ok || len(arr) < 2 {
		return nil, "", false, nil
	}
	active, _ := arr[0].(string)
	metaRaw, _ := arr[1].(string)
	active = strings.TrimSpace(active)
	if active == "" {
		return nil, "", false, nil
	}
	if expTurn != "" && active != expTurn {
		return nil, active, false, nil
	}
	if metaRaw == "stopping" {
		return nil, active, false, errString("回合正在停止")
	}
	if len(arr) != 3 {
		return nil, active, false, nil
	}
	meta := selectTurnMeta(sid, active, arr[1], arr[2])
	if meta == nil || meta.Done || meta.Stopped {
		return nil, active, false, nil
	}
	return meta, active, true, nil
}

func (b *agentTurnBroker) verifyLocalActiveInRedis(ctx context.Context, sessionID, localTurnID string) bool {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return true
	}
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(localTurnID)
	if sid == "" || tid == "" {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rctx, cancel := context.WithTimeout(ctx, turnRedisOpTimeout)
	defer cancel()
	curActive, err := rt.Redis.Client().Get(rctx, store.RedisKeyAgentTurnActive(sid)).Result()
	if err != nil {
		return false
	}
	return strings.TrimSpace(curActive) == tid
}

func resolveTurnActorUserID(req *AgentChatRequest) string {
	if req == nil {
		return ""
	}
	if uid := strings.TrimSpace(req.OwnerUserID); uid != "" {
		return uid
	}
	if req.ExecutionScope != nil {
		return strings.TrimSpace(req.ExecutionScope.UserID)
	}
	return ""
}

func detectInitialBindingTurn(sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return true
	}
	if Agent == nil || Agent.Sessions == nil {
		return false
	}
	sess := Agent.Sessions.Get(sid)
	return sess != nil && strings.TrimSpace(sess.SdkSessionID) == ""
}

// StripDefaultClusterAlias 归一化显式集群名，并将未注册为真实集群的 "default" 占位符视为空。
func StripDefaultClusterAlias(raw string) string {
	cl := normalizeExplicitCluster(raw)
	if cl == "" {
		return ""
	}
	if strings.EqualFold(cl, "default") && !isRegisteredMCPCluster(cl) {
		return ""
	}
	return cl
}

func computeInitDefaultCluster(req *AgentChatRequest) string {
	var reqCtxCluster, reqSrcCluster, sessCluster string
	var scope *AgentExecutionScope
	if req != nil {
		scope = req.ExecutionScope
		if req.Context != nil {
			reqCtxCluster = req.Context.Cluster
		}
		reqSrcCluster = req.SourceCluster
		if req.SessionID != "" && Agent != nil && Agent.Sessions != nil {
			if sess := Agent.Sessions.Get(req.SessionID); sess != nil {
				sessCluster = strings.TrimSpace(sess.SourceCluster)
			}
		}
	}
	if scope != nil {
		if target := StripDefaultClusterAlias(scope.TargetCluster); target != "" {
			return target
		}
	}
	cl, err := ResolveAuthoritativeTurnCluster(scope, nil, firstNonEmptyTrimmed(StripDefaultClusterAlias(reqCtxCluster), StripDefaultClusterAlias(reqSrcCluster)), sessCluster)
	if err != nil || cl == "" {
		return ""
	}
	return cl
}

func (b *agentTurnBroker) fallbackStopTurn(sessionID, expTurn, ownerSidecarURL string) error {
	if strings.TrimSpace(ownerSidecarURL) == "" {
		return newConfirmErr(http.StatusServiceUnavailable, "owner_unknown", "无法确认执行实例，保留回合租约")
	}
	release, err := fenceStoppingTurn(sessionID, expTurn)
	if err != nil {
		return err
	}
	var stopErr error
	switch {
	case b.stopUpstreamTurnAt != nil:
		stopErr = b.stopUpstreamTurnAt(sessionID, expTurn, ownerSidecarURL)
	case b.stopUpstreamTurn != nil:
		stopErr = b.stopUpstreamTurn(sessionID, expTurn)
	case b.stopUpstream != nil:
		stopErr = b.stopUpstream(sessionID)
	default:
		release()
		return newConfirmErr(http.StatusServiceUnavailable, "stop_handler_unavailable", "上游停止处理器未注册")
	}
	if stopErr != nil {
		if status, code, ok := ConfirmErrorHTTPStatus(stopErr); ok && status == http.StatusNotFound && !strings.Contains(strings.ToLower(code), "mismatch") {
			b.clearOwnerSidecarLease(sessionID, expTurn, true)
		} else {
			release()
		}
	}
	return stopErr
}

// StartUnattendedTurn 在 broker 中登记无人值守回合（支持实时 pending 追踪、自动拒绝校验、租约续期与结束清理）。
func (b *agentTurnBroker) StartUnattendedTurn(req *AgentChatRequest, cancelRun context.CancelFunc) (*LiveTurn, string, func(), error) {
	if b == nil || req == nil {
		return nil, "", func() {}, nil
	}
	b.ensureCtrlSubscriber()
	turnID := firstNonEmptyTrimmed(req.TurnID, uuid.NewString())
	now := time.Now()
	cleanTitle := cleanRunningTurnTitle(req.Message, req.Kind)
	ownerUserID, kind, sourceCluster := resolveTurnMetaAttributes(req)
	actorUserID := resolveTurnActorUserID(req)
	t := &LiveTurn{
		sessionID:            req.SessionID,
		turnID:               turnID,
		title:                cleanTitle,
		ownerUserID:          ownerUserID,
		actorUserID:          actorUserID,
		unattended:           true,
		kind:                 kind,
		sourceCluster:        sourceCluster,
		defaultCluster:       computeInitDefaultCluster(req),
		isInitialBindingTurn: detectInitialBindingTurn(req.SessionID),
		startedAt:            now,
		subs:                 map[int]chan TurnEvent{},
		pending:              map[string]string{},
		pendingMeta:          map[string]PendingConfirmMeta{},
		broker:               b,
		ownerPod:             currentPodName(),
		leaseStopCh:          make(chan struct{}),
	}
	claimedRemote := false
	if req.SessionID != "" {
		ok, claimErr := b.tryClaimRemoteTurnStart(t)
		if claimErr != nil {
			return nil, "", func() {}, claimErr
		}
		if !ok {
			return nil, "", func() {}, fmt.Errorf("该会话已有回合正在运行，请先等待或停止它")
		}
		claimedRemote = true
	}
	key := req.SessionID
	if key == "" {
		key = fmt.Sprintf("pending-%d-%s", t.startedAt.UnixNano(), turnID[:8])
	}
	b.mu.Lock()
	if req.SessionID != "" {
		if prev := b.turns[req.SessionID]; prev != nil && !prev.Done() && !prev.LeaseLost() {
			b.mu.Unlock()
			if claimedRemote {
				b.releaseRemoteTurnActive(req.SessionID, turnID)
			}
			return nil, "", func() {}, fmt.Errorf("该会话已有回合正在运行，请先等待或停止它")
		}
	}
	b.turns[key] = t
	b.mu.Unlock()
	req.TurnID = turnID
	start, _ := json.Marshal(map[string]any{"turn_id": turnID, "message": req.Message, "started_at": now.Format(time.RFC3339)})
	t.publish("turn_start", start)
	t.startLeaseRenewer(cancelRun)
	return t, key, func() { t.finish() }, nil
}

// OwnerSidecarURLForTurn 返回指定回合绑定的固定 Sidecar URL（即使该回合已失租或正在停止，也不回退到其他回合）。
func (b *agentTurnBroker) OwnerSidecarURLForTurn(sessionID, turnID string) string {
	if b == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnID) == "" {
		return ""
	}
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	b.mu.Lock()
	local := b.turns[sid]
	b.mu.Unlock()
	if local != nil {
		local.mu.Lock()
		if local.turnID == tid {
			pinned := firstNonEmptyTrimmed(local.pinnedSidecarURL, local.ownerSidecarURL)
			local.mu.Unlock()
			return strings.TrimRight(strings.TrimSpace(pinned), "/")
		}
		local.mu.Unlock()
	}
	if meta := b.loadRemoteTurnMeta(sid); meta != nil && meta.TurnID == tid {
		return strings.TrimRight(strings.TrimSpace(meta.OwnerSidecarURL), "/")
	}
	return ""
}

// TurnBoundCluster 返回指定回合已固化的授权目标集群（不回退会话 SourceCluster）。
func (b *agentTurnBroker) TurnBoundCluster(sessionID, turnID string) string {
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if b == nil || sid == "" {
		return ""
	}
	b.mu.Lock()
	local := b.turns[sid]
	b.mu.Unlock()
	if local != nil {
		local.mu.Lock()
		if tid == "" || local.turnID == tid {
			cl := firstNonEmptyTrimmed(local.defaultCluster, local.sourceCluster)
			local.mu.Unlock()
			if norm := StripDefaultClusterAlias(cl); norm != "" {
				return norm
			}
		} else {
			local.mu.Unlock()
		}
	}
	if meta, ok := b.loadActiveRemoteTurnMeta(sid, tid); ok {
		if cl := firstNonEmptyTrimmed(meta.DefaultCluster, meta.SourceCluster); cl != "" {
			return StripDefaultClusterAlias(cl)
		}
	}
	return ""
}

func turnAllowsCluster(cl string, isSuper bool, allowed []string, defaultCl, sourceCl string) (bool, string) {
	if isSuper {
		return true, ""
	}
	if len(allowed) > 0 {
		for _, a := range allowed {
			if a == "*" || SameRBACCluster(a, cl) {
				return true, ""
			}
		}
		return false, strings.Join(allowed, ",")
	}
	bound := firstNonEmptyTrimmed(StripDefaultClusterAlias(defaultCl), StripDefaultClusterAlias(sourceCl))
	if bound == "" || !SameRBACCluster(bound, cl) {
		return false, bound
	}
	return true, ""
}

// CheckTurnClusterAllowed 校验指定集群是否在活跃回合的授权作用域内（superadmin 或通配符 "*" 放行；受限回合严格拒绝跨集群）。
func (b *agentTurnBroker) CheckTurnClusterAllowed(sessionID, turnID, cluster string) (bool, string) {
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	cl := StripDefaultClusterAlias(cluster)
	if b == nil || sid == "" || tid == "" || cl == "" {
		return false, ""
	}
	b.mu.Lock()
	local := b.turns[sid]
	b.mu.Unlock()
	if local != nil {
		local.mu.Lock()
		if !b.hasRemoteAuthority() && !local.isInactiveLocked() && local.turnID == tid {
			isSuper := local.isSuperAdmin
			allowed := append([]string(nil), local.allowedClusters...)
			defCl := local.defaultCluster
			srcCl := local.sourceCluster
			local.mu.Unlock()
			return turnAllowsCluster(cl, isSuper, allowed, defCl, srcCl)
		}
		local.mu.Unlock()
	}
	if meta, ok := b.loadActiveRemoteTurnMeta(sid, tid); ok {
		return turnAllowsCluster(cl, meta.IsSuperAdmin, meta.AllowedClusters, meta.DefaultCluster, meta.SourceCluster)
	}
	return false, ""
}

// resolveTurnDefaultCluster 解析活跃回合的默认目标集群（优先 defaultCluster / sourceCluster，回落会话 SourceCluster）。
func (b *agentTurnBroker) resolveTurnDefaultCluster(sessionID, turnID string) string {
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if b != nil && sid != "" {
		b.mu.Lock()
		local := b.turns[sid]
		b.mu.Unlock()
		if local != nil {
			local.mu.Lock()
			if tid == "" || local.turnID == tid {
				cl := firstNonEmptyTrimmed(local.defaultCluster, local.sourceCluster)
				local.mu.Unlock()
				if cl != "" {
					return normalizeExplicitCluster(cl)
				}
			} else {
				local.mu.Unlock()
			}
		}
		if meta, ok := b.loadActiveRemoteTurnMeta(sid, tid); ok {
			if cl := firstNonEmptyTrimmed(meta.DefaultCluster, meta.SourceCluster); cl != "" {
				return normalizeExplicitCluster(cl)
			}
		}
	}
	if sid != "" && Agent != nil && Agent.Sessions != nil {
		if sess := Agent.Sessions.Get(sid); sess != nil {
			return normalizeExplicitCluster(sess.SourceCluster)
		}
	}
	return ""
}

func isNetTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// IsSidecarStopConfirmedGone 判断中止请求错误是否为可确认目标 Sidecar 执行已终止。
// 任何 dial/DNS/ECONNREFUSED/unreachable/timeout 网络错误均不得视为已确认终止，必须保留租约与地址等待重试或确认。
func IsSidecarStopConfirmedGone(_ error) bool {
	return false
}

func isSidecarStopRetryableNetErr(err error) bool {
	if err == nil {
		return false
	}
	var he *SidecarHTTPError
	if errors.As(err, &he) {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if isNetTimeoutErr(err) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "connection refused") ||
		strings.Contains(low, "actively refused") ||
		strings.Contains(low, "no route to host") ||
		strings.Contains(low, "network is unreachable") ||
		strings.Contains(low, "eof") ||
		strings.Contains(low, "reset by peer")
}

// stopSidecarSessionTurnAt 按显式 turnID 与固定 Sidecar URL 精确中止目标回合（网络/超时保留租约并有界重试，仅 200/404/409 视为上游已确认）。
func (s *AgentService) stopSidecarSessionTurnAt(sessionID, turnID, pinnedURL string) error {
	cleanTurnID := strings.TrimSpace(turnID)
	if cleanTurnID == "" {
		return newTurnIDRequiredErr("stopSidecarSessionTurn 缺少权威 turn_id")
	}
	targetURL := strings.TrimRight(strings.TrimSpace(pinnedURL), "/")
	fromOwner := targetURL != ""
	resolvedURL, err := ValidateSidecarTargetURL(targetURL, s.cfg.SidecarURL)
	if err != nil {
		if fromOwner {
			return newConfirmErr(http.StatusServiceUnavailable, "owner_invalid", "无法确认执行实例，保留回合租约")
		}
		if err != nil {
			return fmt.Errorf("未配置 agent.sidecar_url（Node sidecar 地址）")
		}
	}

	runner := s.targetedSidecarRunner()
	callOnce := func(timeout time.Duration) (int, error) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		return runner.AbortTurnAt(ctx, sessionID, resolvedURL, cleanTurnID)
	}

	status, abortErr := callOnce(10 * time.Second)
	if abortErr != nil && isSidecarStopRetryableNetErr(abortErr) {
		// 网络/超时未确认终止：保留租约与地址，短超时有界重试一次
		status, abortErr = callOnce(stopTimeoutRetryWindow)
	}
	if status == http.StatusConflict {
		if abortErr != nil {
			if _, code, ok := SidecarStatusCode(abortErr); ok {
				return newConfirmErr(http.StatusConflict, firstNonEmptyTrimmed(code, "turn_mismatch"), abortErr.Error())
			}
			return newConfirmErr(http.StatusConflict, "turn_mismatch", abortErr.Error())
		}
		return newConfirmErr(http.StatusConflict, "turn_mismatch", fmt.Sprintf("会话 %s 的目标回合 %s 与上游不匹配", sessionID, cleanTurnID))
	}
	if status == http.StatusNotFound {
		_, code, _ := SidecarStatusCode(abortErr)
		lc := strings.ToLower(code)
		if strings.Contains(lc, "mismatch") || strings.Contains(lc, "conflict") {
			return newConfirmErr(http.StatusConflict, "turn_mismatch", fmt.Sprintf("会话 %s 的目标回合 %s 与上游不匹配", sessionID, cleanTurnID))
		}
		if abortErr != nil {
			return newConfirmErr(http.StatusNotFound, firstNonEmptyTrimmed(code, "turn_not_found"), abortErr.Error())
		}
		return newConfirmErr(http.StatusNotFound, "turn_not_found", fmt.Sprintf("sidecar 上未找到会话 %s 的活动回合", sessionID))
	}
	if abortErr != nil {
		logger.Warn(fmt.Sprintf("stopSidecarSessionTurnAt 调用 sidecar 失败 url=%s session=%s turn=%s: %v", resolvedURL, sessionID, cleanTurnID, abortErr))
		if isNetTimeoutErr(abortErr) {
			return newConfirmErr(http.StatusGatewayTimeout, "sidecar_stop_timeout", "停止回合超时，请稍后重试")
		}
		if isSidecarStopRetryableNetErr(abortErr) {
			return newConfirmErr(http.StatusServiceUnavailable, "sidecar_stop_unreachable", "无法连接 AI 执行服务，请稍后重试")
		}
		return newConfirmErr(http.StatusBadGateway, "sidecar_stop_failed", "停止 AI 执行服务回合失败，请稍后重试")
	}
	return nil
}

// computePendingUpdate 在副本上计算 pending/pendingMeta 变更，以便先完成 fenced Redis 镜像后再提交本地状态。
func computePendingUpdate(
	curPending map[string]string,
	curMeta map[string]PendingConfirmMeta,
	event string,
	data jsonRawOrBytes,
	defaultCluster string,
	sessionID, turnID, title, kind, ownerUserID, sourceCluster string,
	startedAt time.Time,
) (nextPending map[string]string, nextMeta map[string]PendingConfirmMeta, changed bool, summary AgentRunSummary) {
	return computePendingUpdateRaw(curPending, curMeta, event, data, defaultCluster, sessionID, turnID, title, kind, ownerUserID, sourceCluster, startedAt)
}

type jsonRawOrBytes = []byte

func applyPendingDelta(
	pending map[string]string,
	pendingMeta map[string]PendingConfirmMeta,
	event string,
	data []byte,
	defaultCluster string,
) (changed bool) {
	toolUseID, pm, ok := parsePendingToolEvent(event, data)
	if !ok {
		return false
	}
	switch event {
	case "tool_confirm_request":
		if IsSecretOOBTool(pm.ToolName) {
			cl := strings.TrimSpace(pm.Cluster)
			if cl == "" || (strings.EqualFold(cl, "default") && !isRegisteredMCPCluster(cl)) {
				if def := normalizeExplicitCluster(defaultCluster); def != "" {
					pm.Cluster = def
				}
			} else {
				pm.Cluster = normalizeExplicitCluster(cl)
			}
		}
		existing, exists := pending[toolUseID]
		prevMeta := pendingMeta[toolUseID]
		if !exists || (existing == "" && pm.ToolName != "") ||
			(prevMeta.Cluster == "" && pm.Cluster != "") ||
			(prevMeta.Namespace == "" && pm.Namespace != "") ||
			(prevMeta.SecretName == "" && pm.SecretName != "") {
			if pm.ToolName == "" {
				pm.ToolName = existing
			}
			if pm.Cluster == "" {
				pm.Cluster = prevMeta.Cluster
			}
			if pm.Namespace == "" {
				pm.Namespace = prevMeta.Namespace
			}
			if pm.SecretName == "" {
				pm.SecretName = prevMeta.SecretName
			}
			pending[toolUseID] = pm.ToolName
			pendingMeta[toolUseID] = pm
			return true
		}
	case "tool_confirm_resolved", "tool_permission_denied":
		_, inPending := pending[toolUseID]
		_, inMeta := pendingMeta[toolUseID]
		if inPending || inMeta {
			delete(pending, toolUseID)
			delete(pendingMeta, toolUseID)
			return true
		}
	}
	return false
}

func computePendingUpdateRaw(
	curPending map[string]string,
	curMeta map[string]PendingConfirmMeta,
	event string,
	data []byte,
	defaultCluster string,
	sessionID, turnID, title, kind, ownerUserID, sourceCluster string,
	startedAt time.Time,
) (map[string]string, map[string]PendingConfirmMeta, bool, AgentRunSummary) {
	if event != "tool_confirm_request" && event != "tool_confirm_resolved" && event != "tool_permission_denied" {
		return curPending, curMeta, false, AgentRunSummary{}
	}
	np := clonePendingToolNames(curPending)
	if np == nil {
		np = map[string]string{}
	}
	nm := clonePendingToolMeta(curMeta)
	if nm == nil {
		nm = map[string]PendingConfirmMeta{}
	}
	if !applyPendingDelta(np, nm, event, data, defaultCluster) {
		return curPending, curMeta, false, AgentRunSummary{}
	}
	status := "running"
	if len(np) > 0 {
		status = "waiting_confirm"
	}
	return np, nm, true, AgentRunSummary{
		SessionID:       sessionID,
		TurnID:          turnID,
		Title:           title,
		Status:          status,
		StartedAt:       startedAt.Format(time.RFC3339),
		UpdatedAt:       time.Now().Format(time.RFC3339),
		PendingConfirms: len(np),
		Kind:            kind,
		OwnerUserID:     ownerUserID,
		Cluster:         sourceCluster,
	}
}

func (b *agentTurnBroker) localActiveTurnID(sessionID string) string {
	b.mu.Lock()
	local := b.turns[sessionID]
	b.mu.Unlock()
	if local == nil {
		return ""
	}
	local.mu.Lock()
	defer local.mu.Unlock()
	if local.isInactiveLocked() {
		return ""
	}
	return strings.TrimSpace(local.turnID)
}

func listRemoteRunningTurnsV2(b *agentTurnBroker, seenLocal map[string]bool) []RunningTurn {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
	defer cancel()

	v2Key := store.RedisKeyAgentRunningTurnsV2()
	legacyKey := store.RedisKeyAgentRunningTurns()
	v2Members, v2Err := rt.Redis.Client().SMembers(ctx, v2Key).Result()
	legacyMembers, legacyErr := rt.Redis.Client().SMembers(ctx, legacyKey).Result()
	if v2Err != nil && legacyErr != nil {
		return nil
	}

	type cachedState struct {
		meta   *redisTurnMeta
		active string
		ok     bool
		err    error
	}
	checked := make(map[string]cachedState, len(v2Members)+len(legacyMembers))
	loadState := func(sid string) cachedState {
		if st, exists := checked[sid]; exists {
			return st
		}
		meta, active, ok, err := b.loadActiveRemoteTurnMetaChecked(ctx, sid, "")
		st := cachedState{meta: meta, active: active, ok: ok, err: err}
		checked[sid] = st
		return st
	}

	var (
		staleV2     = make([]any, 0)
		staleLegacy = make([]any, 0)
		out         = make([]RunningTurn, 0, len(v2Members)+len(legacyMembers))
	)
	for _, raw := range v2Members {
		sid, tid, ok := parseRunningTurnMember(raw)
		if !ok {
			staleV2 = append(staleV2, raw)
			continue
		}
		if seenLocal[sid] {
			localTID := b.localActiveTurnID(sid)
			if localTID == tid {
				continue
			}
			// 绝不仅凭本地回合 ID 不同就误删 sid|tid；必须以权威 Redis activeKey+meta 为准
			st := loadState(sid)
			if st.err != nil {
				continue
			}
			if st.active == "" || st.active != tid {
				staleV2 = append(staleV2, raw)
				continue
			}
			if st.ok && st.meta != nil {
				b.mu.Lock()
				staleLocal := b.turns[sid]
				b.mu.Unlock()
				if staleLocal != nil && staleLocal.TurnID() == localTID {
					go staleLocal.triggerLeaseLost()
				}
			}
			continue
		}
		st := loadState(sid)
		if st.err != nil {
			continue
		}
		if st.active == "" || st.active != tid || !st.ok || st.meta == nil {
			staleV2 = append(staleV2, raw)
			continue
		}
		appendRunningTurnFromMeta(*st.meta, seenLocal, &out)
	}
	for _, sid := range legacyMembers {
		clean := strings.TrimSpace(sid)
		if clean == "" {
			staleLegacy = append(staleLegacy, sid)
			continue
		}
		if seenLocal[clean] {
			continue
		}
		st := loadState(clean)
		if st.err != nil {
			continue
		}
		if !st.ok || st.meta == nil {
			staleLegacy = append(staleLegacy, sid)
			continue
		}
		appendRunningTurnFromMeta(*st.meta, seenLocal, &out)
	}
	if len(staleV2) > 0 {
		_ = rt.Redis.Client().SRem(ctx, v2Key, staleV2...).Err()
	}
	if len(staleLegacy) > 0 {
		_ = rt.Redis.Client().SRem(ctx, legacyKey, staleLegacy...).Err()
	}
	return out
}

func jsonUnmarshalTurnMeta(raw string, out *redisTurnMeta) error {
	return json.Unmarshal([]byte(raw), out)
}
