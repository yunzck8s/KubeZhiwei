package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

// ===== 回合代理（turn broker）：让一轮对话脱离发起它的 HTTP 请求活着 =====
//
// 回合在独立 goroutine 运行，HTTP 断开仅退订，停止必须显式调用 StopTurn。
//
// 缓冲同时是**回放**源：客户端（切页面回来 / F5 / 换标签页）一律**全量重放**，
// 因为刷新之后它手上什么状态都没有，只有全量重放是普适正确的。
//
// 注意缓冲与实时流是两套编号：缓冲里的文本增量合了帧（几万条折成几条），实时扇出仍是逐 token。
// 两者对不上号，所以不提供「从第 N 条续传」——重接一律全量重放。Seq 只用于缓冲内部切片。

const (
	// turnBufferMaxBytes 单回合回放缓冲上限。文本 delta 会合帧，正常一轮只有几十 KB，
	// 到不了这个量级；超了就停止追加并打标记，让客户端知道回放不完整（而不是悄悄给半截）
	turnBufferMaxBytes = 4 << 20
	// turnRetain 回合结束后缓冲保留时长。冷加载历史（sidecar transcript）拿不到思考内容，
	// 也拿不到 done 的耗时/token/成本，留一会儿让刚回来的客户端拿到完整的一轮
	turnRetain = 10 * time.Minute
	// turnSubBuffer 每个订阅者的 channel 缓冲。跟不上的订阅者直接踢掉（它重连即可全量重放），
	// 绝不阻塞回合本身
	turnSubBuffer = 256
)

// TurnEvent 缓冲/扇出的单个 SSE 事件。Seq 是缓冲内下标（实时扇出的事件不参与编号，恒为 -1）
type TurnEvent struct {
	Seq   int
	Event string
	Data  json.RawMessage
	// TS 事件真实发生时刻（epoch 毫秒）。前端的「已耗时」计时器拿它当锚点：
	// 客户端内存里的挂载时刻在切页面/刷新后就没了，只有服务端知道这一步到底跑了多久。
	// 没有它，切走 5 分钟回来会显示「· 0s」——恰恰在你最想知道它是不是卡住的时候撒谎。
	TS int64
}

// RunningTurn 活动回合摘要（供顶部徽标 / 进页认领 / 历史抽屉三处共用）
type RunningTurn struct {
	SessionID       string `json:"session_id"`
	TurnID          string `json:"turn_id,omitempty"`
	Title           string `json:"title"`
	StartedAt       string `json:"started_at"`
	PendingConfirms int    `json:"pending_confirms"`
	OwnerUserID     string `json:"-"`
	Kind            string `json:"-"`
	SourceCluster   string `json:"-"`
}

// LiveTurn 一个会话上正在跑（或刚跑完、尚在保留期）的回合。
// 导出是因为 controller 的 SSE tail 直接持有它做订阅
type LiveTurn struct {
	mu            sync.Mutex
	sessionID     string
	turnID        string
	title         string
	ownerUserID   string
	actorUserID   string
	kind          string
	sourceCluster string
	startedAt     time.Time

	events   []TurnEvent
	bytes    int
	overflow bool

	subs    map[int]chan TurnEvent
	nextSub int

	// pending 挂起中的工具确认 tool_use_id -> tool_name：confirm_request 加、confirm_resolved/permission_denied 减
	pending     map[string]string
	pendingMeta map[string]PendingConfirmMeta

	// leaseStopCh / leaseLost 控制 HA 回合租约条件续租与失租中止
	leaseStopCh          chan struct{}
	leaseStopOnce        sync.Once
	leaseLost            atomic.Bool
	onLeaseLostOnce      sync.Once
	cancelTurnFn         context.CancelFunc
	leaseRenewInterval   time.Duration
	defaultCluster       string
	allowedClusters      []string
	isSuperAdmin         bool
	isInitialBindingTurn bool
	unattended           bool
	secretWrites         map[string]bool

	// stopped 仅在上游确认终止后置 true；stopping 在上游终止请求在途期间抑制 AbortError 冒泡
	stopping        bool
	stoppingDone    chan struct{}
	stopped         bool
	done            bool
	finishingMirror bool
	endedAt         time.Time

	// HA 跨副本 Redis 状态与订阅中继字段
	broker           *agentTurnBroker
	remote           bool
	ownerPod         string
	ownerSidecarURL  string
	pinnedSidecarURL string
	ownerSidecarPod  string
	publishMu        sync.Mutex
	mirrorMu         sync.Mutex
	nextRedisSeq     int
	replaySeq        int
	replayTerminal   bool
	redisMu          sync.Mutex
	redisBytes       int
	redisOverflow    bool
}

// agentTurnBroker 会话 → 活动回合
type agentTurnBroker struct {
	mu    sync.Mutex
	turns map[string]*LiveTurn
	// chat 实际执行一轮对话的函数，默认指向 AgentService.Chat（测试可替换）
	chat func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error
	// stopUpstream 通知 sidecar 终止会话，默认走 DELETE /session/:id（测试可替换）
	stopUpstream func(sessionID string) error
	// stopUpstreamTurn 可选扩展：携带 turnID 精确中止目标回合（优先于 stopUpstream）
	stopUpstreamTurn func(sessionID, turnID string) error
	// stopUpstreamTurnAt 可选扩展：携带 turnID 与固定 Sidecar URL 精确中止目标回合
	stopUpstreamTurnAt func(sessionID, turnID, targetURL string) error
	// confirmRemote 跨副本转发工具确认到底层 sidecar（InitAgentService 装配）
	confirmRemote func(ctx context.Context, sessionID, toolUseID, decision, reason string, answers map[string]string) error
	// steerRemote 跨副本转发 run-time steer / follow_up 到底层 sidecar（InitAgentService 装配）
	steerRemote func(ctx context.Context, sessionID, message, mode string) error
	// userEvents 用户级全局运行事件推送中心
	userEvents *AgentUserEventsHub

	closeCh     chan struct{}
	closeOnce   sync.Once
	wg          sync.WaitGroup
	ctrlMu      sync.Mutex
	ctrlRunning bool
	ctrlPod     string
	ctrlRedis   *store.RedisStore
	ctrlCancel  context.CancelFunc

	legacyMu            sync.Mutex
	legacyBootAt        time.Time
	legacyCompatUntil   time.Time
	legacyLeaseOwner    string
	legacyLeaseRedis    *store.RedisStore
	legacyScanState     store.RedisScanState
	legacyBatchKeys     []string
	legacyBatchPassDone bool
	legacyScanCount     int64
	legacyScanMaxSteps  int
}

// Turns 全局回合代理（InitAgentService 里装配）
var Turns *agentTurnBroker

// newAgentTurnBroker 构造回合代理并启动过期缓冲清扫
func newAgentTurnBroker(
	chat func(context.Context, *AgentChatRequest, func(string, json.RawMessage)) error,
	stopUpstream func(string) error,
) *agentTurnBroker {
	b := &agentTurnBroker{
		turns:              map[string]*LiveTurn{},
		chat:               chat,
		stopUpstream:       stopUpstream,
		closeCh:            make(chan struct{}),
		legacyBootAt:       time.Now(),
		legacyScanCount:    200,
		legacyScanMaxSteps: 10,
	}
	b.wg.Add(1)
	go b.reap()
	b.ensureCtrlSubscriber()
	b.startLegacyTurnBackfill()
	return b
}

// Close 优雅关闭回合代理（停止过期清理 ticker 与跨副本控制订阅协程，等待后台扇出安全收尾）
func (b *agentTurnBroker) Close() {
	if b == nil {
		return
	}
	b.closeOnce.Do(func() {
		if b.closeCh != nil {
			close(b.closeCh)
		}
		b.stopCtrlSubscriber()
		b.wg.Wait()
	})
}

// reap 清扫超过保留期的已结束回合（使用可停止 ticker，防止 goroutine 泄漏）
func (b *agentTurnBroker) reap() {
	defer b.wg.Done()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-b.closeCh:
			return
		case now := <-ticker.C:
			b.mu.Lock()
			for id, t := range b.turns {
				t.mu.Lock()
				expired := t.done && now.Sub(t.endedAt) > turnRetain
				t.mu.Unlock()
				if expired {
					delete(b.turns, id)
				}
			}
			b.mu.Unlock()
		}
	}
}

// Start 起一轮对话。回合跑在脱离请求的 goroutine 里，调用方随后用 Subscribe 消费。
// 同会话已有未结束的回合时返回错误（前端据此提示，而不是并发跑两轮）。
func (b *agentTurnBroker) Start(req *AgentChatRequest, title string) (*LiveTurn, error) {
	b.ensureCtrlSubscriber()
	b.mu.Lock()
	if prev := b.turns[req.SessionID]; prev != nil && !prev.Done() && !prev.LeaseLost() {
		b.mu.Unlock()
		return nil, fmt.Errorf("该会话已有回合正在运行，请先等待或停止它")
	}
	b.mu.Unlock()

	turnID := uuid.NewString()
	now := time.Now()
	cleanTitle := cleanRunningTurnTitle(title, req.Kind)
	ownerPod := currentPodName()
	ownerUserID, kind, sourceCluster := resolveTurnMetaAttributes(req)
	actorUserID := resolveTurnActorUserID(req)
	initDefaultCluster := computeInitDefaultCluster(req)
	var initAllowedClusters []string
	var initIsSuper bool
	if req.ExecutionScope != nil {
		initIsSuper = req.ExecutionScope.IsSuperAdmin
		if len(req.ExecutionScope.AllowedClusters) > 0 {
			initAllowedClusters = append([]string(nil), req.ExecutionScope.AllowedClusters...)
		}
	}
	t := &LiveTurn{
		sessionID:            req.SessionID,
		turnID:               turnID,
		title:                cleanTitle,
		ownerUserID:          ownerUserID,
		actorUserID:          actorUserID,
		kind:                 kind,
		sourceCluster:        sourceCluster,
		defaultCluster:       initDefaultCluster,
		allowedClusters:      initAllowedClusters,
		isSuperAdmin:         initIsSuper,
		isInitialBindingTurn: detectInitialBindingTurn(req.SessionID),
		startedAt:            now,
		subs:                 map[int]chan TurnEvent{},
		pending:              map[string]string{},
		pendingMeta:          map[string]PendingConfirmMeta{},
		broker:               b,
		ownerPod:             ownerPod,
		leaseStopCh:          make(chan struct{}),
	}

	claimedRemote := false
	if req.SessionID != "" {
		ok, claimErr := b.tryClaimRemoteTurnStart(t)
		if claimErr != nil {
			return nil, claimErr
		}
		if !ok {
			return nil, fmt.Errorf("该会话已有回合正在运行，请先等待或停止它")
		}
		claimedRemote = true
	}

	b.mu.Lock()
	if prev := b.turns[req.SessionID]; prev != nil && !prev.Done() && !prev.LeaseLost() {
		b.mu.Unlock()
		if claimedRemote {
			b.releaseRemoteTurnActive(req.SessionID, turnID)
		}
		return nil, fmt.Errorf("该会话已有回合正在运行，请先等待或停止它")
	}
	// session_id 为空 = 新会话，先用占位键登记，拿到真实 id 后（resolved 事件）改挂
	key := req.SessionID
	if key == "" {
		key = fmt.Sprintf("pending-%d-%s", t.startedAt.UnixNano(), turnID[:8])
	}
	b.turns[key] = t
	b.mu.Unlock()

	req.TurnID = turnID
	req.EmitLive = func(event string, data json.RawMessage) {
		t.publish(event, data)
	}

	// seq 0 恒为 turn_start：回放时靠它重建用户气泡与 assistant 气泡并下发权威 turn_id
	start, _ := json.Marshal(map[string]any{
		"turn_id":    turnID,
		"message":    req.Message,
		"started_at": t.startedAt.Format(time.RFC3339),
	})
	t.publish("turn_start", start)
	if b.userEvents != nil && req.SessionID != "" {
		b.userEvents.PublishRunEvent(context.Background(), "run_started", AgentRunSummary{
			SessionID:       key,
			TurnID:          turnID,
			Title:           cleanTitle,
			Status:          "running",
			StartedAt:       now.Format(time.RFC3339),
			PendingConfirms: 0,
			Kind:            kind,
			ProviderID:      req.ProviderID,
			ModelID:         req.ModelID,
			OwnerUserID:     ownerUserID,
			Cluster:         sourceCluster,
		})
	}

	turnCtx, cancelTurn := context.WithCancel(context.Background())
	t.startLeaseRenewer(cancelTurn)
	go func() {
		defer cancelTurn()
		defer t.finish()
		// 脱离请求 ctx：客户端断开不再传导到 sidecar，回合继续跑；但 HA 租约丢失时会通过 turnCtx 取消
		err := b.chat(turnCtx, req, func(event string, data json.RawMessage) {
			// 新会话拿到真实 id 后改挂键位，后续 attach/stop 才找得到
			if event == "resolved" && req.SessionID == "" {
				var r struct {
					SessionID string `json:"session_id"`
				}
				if json.Unmarshal(data, &r) == nil && r.SessionID != "" {
					b.rekey(key, r.SessionID, t)
				}
			}
			if event == "title_updated" {
				var u struct {
					Title string `json:"title"`
				}
				if json.Unmarshal(data, &u) == nil && u.Title != "" {
					t.mu.Lock()
					t.title = u.Title
					t.mu.Unlock()
				}
			}
			t.publish(event, data)
		})
		if err != nil && !t.leaseLost.Load() {
			errData, _ := json.Marshal(map[string]string{"code": "bff_error", "message": err.Error()})
			t.publish("error", errData)
		}
	}()
	return t, nil
}

// rekey 把占位键换成真实会话 id
func (b *agentTurnBroker) rekey(oldKey, sessionID string, t *LiveTurn) {
	b.mu.Lock()
	if b.turns[oldKey] == t {
		delete(b.turns, oldKey)
	}
	t.mu.Lock()
	t.sessionID = sessionID
	t.mu.Unlock()
	b.turns[sessionID] = t
	b.mu.Unlock()
	if !t.mirrorRekeySnapshot(sessionID) {
		t.triggerLeaseLost()
		return
	}
	if b.userEvents != nil {
		t.mu.Lock()
		summary := AgentRunSummary{
			SessionID:       sessionID,
			TurnID:          t.turnID,
			Title:           t.title,
			Status:          "running",
			StartedAt:       t.startedAt.Format(time.RFC3339),
			PendingConfirms: len(t.pending),
			Kind:            t.kind,
			OwnerUserID:     t.ownerUserID,
			Cluster:         t.sourceCluster,
		}
		t.mu.Unlock()
		b.userEvents.PublishRunEvent(context.Background(), "run_started", summary)
	}
}

// Get 先核对 HA 活跃回合，再回读终态缓冲。
func (b *agentTurnBroker) Get(sessionID string) *LiveTurn {
	b.ensureCtrlSubscriber()
	b.mu.Lock()
	local := b.turns[sessionID]
	b.mu.Unlock()
	if !b.hasRemoteAuthority() {
		return local
	}
	meta, live := b.loadActiveRemoteTurnMeta(sessionID, "")
	if live && local != nil && local.TurnID() == meta.TurnID {
		return local
	}
	if !live {
		if local != nil && local.Done() {
			return local
		}
		meta = b.loadRemoteTurnMeta(sessionID)
		if meta == nil || !meta.Done {
			return nil
		}
	}
	if meta != nil {
		if live && local != nil && !local.Done() {
			go local.triggerLeaseLost()
		}
		if local == nil || (meta.TurnID != "" && meta.TurnID != local.TurnID()) {
			return b.remoteSnapshot(meta)
		}
	}
	return local
}

// PublishEvent 向指定且仍在运行的回合发送自定义事件。
func (b *agentTurnBroker) PublishEvent(ctx context.Context, sessionID, turnID, event string, data json.RawMessage) {
	if b == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnID) == "" || strings.TrimSpace(event) == "" {
		return
	}
	if b.publishLocalEvent(sessionID, turnID, event, data) {
		return
	}
	if meta := b.loadRemoteTurnMeta(sessionID); meta != nil && meta.TurnID == turnID && !meta.Done && !meta.Stopped && strings.TrimSpace(meta.OwnerPod) != "" {
		_ = b.relayPublishEvent(ctx, meta.OwnerPod, sessionID, turnID, event, data)
	}
}

func (b *agentTurnBroker) publishLocalEvent(sessionID, turnID, event string, data json.RawMessage) bool {
	b.mu.Lock()
	local := b.turns[sessionID]
	b.mu.Unlock()
	return local != nil && local.publishForTurn(turnID, event, data)
}

// Running 全部正在跑的回合摘要（聚合本副本与 Redis 中其他副本的活跃回合）
func (b *agentTurnBroker) Running() []RunningTurn {
	b.ensureCtrlSubscriber()
	b.mu.Lock()
	turns := make([]*LiveTurn, 0, len(b.turns))
	for _, t := range b.turns {
		turns = append(turns, t)
	}
	b.mu.Unlock()

	out := []RunningTurn{}
	seen := make(map[string]bool, len(turns))
	for _, t := range turns {
		t.mu.Lock()
		if b.hasRemoteAuthority() && !t.isInactiveLocked() && t.sessionID != "" {
			sid, tid := t.sessionID, t.turnID
			t.mu.Unlock()
			if m, ok := b.loadActiveRemoteTurnMeta(sid, ""); ok {
				if m.TurnID != tid {
					go t.triggerLeaseLost()
				}
				appendRunningTurnFromMeta(*m, seen, &out)
			}
			continue
		}
		if !t.isInactiveLocked() && t.sessionID != "" {
			seen[t.sessionID] = true
			out = append(out, RunningTurn{
				SessionID:       t.sessionID,
				TurnID:          t.turnID,
				Title:           t.title,
				StartedAt:       t.startedAt.Format(time.RFC3339),
				PendingConfirms: len(t.pending),
				OwnerUserID:     t.ownerUserID,
				Kind:            t.kind,
				SourceCluster:   t.sourceCluster,
			})
		}
		t.mu.Unlock()
	}
	for _, remote := range b.listRemoteRunningTurns(seen) {
		out = append(out, remote)
	}
	return out
}

// Stop 已禁用无回合 ID 停止；请使用 StopTurn(sessionID, expectedTurnID)。
func (b *agentTurnBroker) Stop(_ string) error {
	return newTurnIDRequiredErr("停止回合必须提供有效的 turn_id")
}

// StopTurn 按必填 expectedTurnID 精确停止目标回合；若当前活跃回合与 expectedTurnID 不匹配则返回 409 turn_mismatch，避免误杀新回合。
func (b *agentTurnBroker) StopTurn(sessionID, expectedTurnID string) error {
	expTurn := strings.TrimSpace(expectedTurnID)
	if expTurn == "" {
		return newTurnIDRequiredErr("停止回合必须提供有效的 turn_id")
	}
	b.ensureCtrlSubscriber()
	localErr := b.stopLocal(sessionID, expTurn)
	if localErr == nil {
		return nil
	}
	b.mu.Lock()
	local := b.turns[sessionID]
	b.mu.Unlock()
	meta, _ := b.loadActiveRemoteTurnMeta(sessionID, "")
	if meta == nil {
		return localErr
	}
	if local != nil && (meta.TurnID == "" || meta.TurnID == local.TurnID()) {
		return localErr
	}
	if meta.Done {
		return fmt.Errorf("会话 %s 的回合已结束", sessionID)
	}
	if meta.TurnID != "" && meta.TurnID != expTurn {
		return newConfirmErr(http.StatusConflict, "turn_mismatch", fmt.Sprintf("会话 %s 的目标回合 %s 与当前运行回合不匹配", sessionID, expTurn))
	}
	if meta.OwnerPod != "" && meta.OwnerPod != currentPodName() {
		err := b.relayCtrlCommand(context.Background(), meta.OwnerPod, redisCtrlCommand{
			Kind:      "stop_turn",
			SessionID: sessionID,
			TurnID:    expTurn,
		})
		if err == nil {
			return nil
		}
		if _, _, isBizErr := ConfirmErrorHTTPStatus(err); isBizErr {
			return err
		}
	}
	return b.fallbackStopTurn(sessionID, expTurn, meta.OwnerSidecarURL)
}

func (b *agentTurnBroker) stopLocal(sessionID, expectedTurnID string) error {
	expTurn := strings.TrimSpace(expectedTurnID)
	if expTurn == "" {
		return newTurnIDRequiredErr("停止回合必须提供有效的 turn_id")
	}
	b.mu.Lock()
	t := b.turns[sessionID]
	b.mu.Unlock()
	if t == nil {
		return fmt.Errorf("会话 %s 没有正在运行的回合", sessionID)
	}
	t.mu.Lock()
	if t.turnID == "" || t.turnID != expTurn {
		t.mu.Unlock()
		return newConfirmErr(http.StatusConflict, "turn_mismatch", fmt.Sprintf("会话 %s 的目标回合 %s 不在本副本运行", sessionID, expTurn))
	}
	activeTurnID := t.turnID
	if t.done {
		t.mu.Unlock()
		return fmt.Errorf("会话 %s 的回合已结束", sessionID)
	}
	if t.leaseLost.Load() {
		t.mu.Unlock()
		return newConfirmErr(http.StatusConflict, "turn_mismatch", fmt.Sprintf("会话 %s 的目标回合 %s 已失租", sessionID, expTurn))
	}
	if t.stopping {
		t.mu.Unlock()
		return newConfirmErr(http.StatusConflict, "stop_in_progress", fmt.Sprintf("会话 %s 的回合正在停止中", sessionID))
	}
	t.stopping = true
	pinnedURL := firstNonEmptyTrimmed(t.pinnedSidecarURL, t.ownerSidecarURL)
	stopDoneCh := make(chan struct{})
	t.stoppingDone = stopDoneCh
	t.mu.Unlock()

	defer func() {
		t.mu.Lock()
		t.stopping = false
		if t.stoppingDone == stopDoneCh {
			t.stoppingDone = nil
		}
		t.mu.Unlock()
		close(stopDoneCh)
	}()

	release, err := fenceStoppingTurn(sessionID, activeTurnID)
	if err != nil {
		return err
	}
	var stopErr error
	if b.stopUpstreamTurnAt != nil {
		stopErr = b.stopUpstreamTurnAt(sessionID, activeTurnID, pinnedURL)
	} else if b.stopUpstreamTurn != nil {
		stopErr = b.stopUpstreamTurn(sessionID, activeTurnID)
	} else {
		stopErr = b.stopUpstream(sessionID)
	}
	if stopErr != nil {
		release()
		return stopErr
	}

	t.mu.Lock()
	t.stopped = true
	t.mu.Unlock()
	payload, _ := json.Marshal(map[string]string{"reason": "user_stop", "turn_id": activeTurnID})
	t.publish("stopped", payload)
	return nil
}

// ===== LiveTurn =====

// publish 追加事件到回放缓冲并扇出给全部订阅者。
// 文本 delta 合帧：连续的、同 parent_id 的 message_delta / thinking_delta 并进上一条，
// 把几万个 token 级事件折成几条——回放缓冲因此不会爆，实时扇出仍是逐条。
func (t *LiveTurn) publish(event string, data json.RawMessage) {
	t.publishForTurn("", event, data)
}

func (t *LiveTurn) publishForTurn(expectedTurnID, event string, data json.RawMessage) bool {
	return t.publishWithCursor(expectedTurnID, event, data, sidecarEventCursor(data))
}

func (t *LiveTurn) publishWithCursor(expectedTurnID, event string, data json.RawMessage, cursor int) bool {
	if t.remote || t.leaseLost.Load() {
		return false
	}
	t.publishMu.Lock()
	defer t.publishMu.Unlock()
	if t.leaseLost.Load() {
		return false
	}
	sessFallbackCluster := ""
	if event == "tool_confirm_request" && t.broker != nil {
		t.mu.Lock()
		needFallback := strings.TrimSpace(t.defaultCluster) == "" && strings.TrimSpace(t.sourceCluster) == ""
		sidForLookup := t.sessionID
		t.mu.Unlock()
		if needFallback && sidForLookup != "" && Agent != nil && Agent.Sessions != nil {
			if sess := Agent.Sessions.Get(sidForLookup); sess != nil {
				sessFallbackCluster = strings.TrimSpace(sess.SourceCluster)
			}
		}
	}
	confirmExtraMeta := t.captureConfirmPendingMetaUnlocked(event, data)
	t.mu.Lock()
	// 用户停止或停止请求在途期间上游抛的中断错误不再外发（见 stopped / stopping 字段注释）
	if t.done || t.leaseLost.Load() || ((t.stopped || t.stopping) && (expectedTurnID != "" || event == "error")) ||
		(expectedTurnID != "" && t.turnID != expectedTurnID) {
		t.mu.Unlock()
		return false
	}
	now := time.Now().UnixMilli()
	sid := t.sessionID
	tid := t.turnID
	seq := t.nextRedisSeq
	effDefCluster := firstNonEmptyTrimmed(t.defaultCluster, t.sourceCluster, sessFallbackCluster)
	nextPending, nextMeta, pendingChanged, runUpdate := computePendingUpdate(
		t.pending, t.pendingMeta, event, data, effDefCluster,
		t.sessionID, t.turnID, t.title, t.kind, t.ownerUserID, t.sourceCluster, t.startedAt,
	)
	pendingChanged = applyConfirmPendingMeta(nextMeta, event, data, confirmExtraMeta) || pendingChanged
	meta := t.buildRedisMetaLocked(seq + 1)
	if cursor > meta.ReplaySeq {
		meta.ReplaySeq, meta.ReplayTerminal = cursor, terminalReplayEvent(event)
	}
	if pendingChanged {
		pList := make([]string, 0, len(nextPending))
		for id := range nextPending {
			pList = append(pList, id)
		}
		meta.PendingTools = pList
		meta.PendingToolNames = clonePendingToolNames(nextPending)
		meta.PendingToolMeta = clonePendingToolMeta(nextMeta)
	}
	t.mu.Unlock()

	if sid != "" {
		if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
			t.mirrorMu.Lock()
			accepted, lost, merr := t.mirrorFencedEventToRedisDetailed(redisTurnPubEvent{
				TurnID: tid, Seq: seq, Event: event, Data: data, TS: now,
			}, meta)
			t.mirrorMu.Unlock()
			if lost {
				t.triggerLeaseLost()
				return false
			}
			if merr != nil {
				logger.Warn("镜像回合事件到 Redis 失败 session=" + sid + " turn=" + tid + ": " + merr.Error())
				return false
			}
			if !accepted {
				return false
			}
		}
	}

	t.mu.Lock()
	if t.done || t.leaseLost.Load() || (expectedTurnID != "" && t.turnID != expectedTurnID) {
		t.mu.Unlock()
		return false
	}
	if pendingChanged {
		t.pending = nextPending
		t.pendingMeta = nextMeta
	}
	if merged := t.mergeDelta(event, data); !merged {
		if t.bytes+len(data) > turnBufferMaxBytes {
			if !t.overflow {
				t.overflow = true
				marker, _ := json.Marshal(map[string]string{"reason": "buffer_limit"})
				t.appendLocked(TurnEvent{Seq: len(t.events), Event: "buffer_overflow", Data: marker, TS: now})
			}
		} else {
			t.appendLocked(TurnEvent{Seq: len(t.events), Event: event, Data: data, TS: now})
		}
	}
	// 实时扇出用的是原始事件（未合帧），订阅者拿到的是逐 token 增量；Seq 不适用
	ev := TurnEvent{Seq: -1, Event: event, Data: data, TS: now}
	for id, ch := range t.subs {
		select {
		case ch <- ev:
		default:
			// 跟不上的订阅者踢掉：它重连会全量重放，绝不能反压回合本身
			close(ch)
			delete(t.subs, id)
		}
	}
	t.nextRedisSeq++
	t.replaySeq, t.replayTerminal = meta.ReplaySeq, meta.ReplayTerminal
	t.mu.Unlock()

	if pendingChanged && t.broker != nil && t.broker.userEvents != nil && runUpdate.SessionID != "" {
		t.broker.userEvents.PublishRunEvent(context.Background(), "run_updated", runUpdate)
	}
	return true
}

func (t *LiveTurn) appendLocked(ev TurnEvent) {
	t.events = append(t.events, ev)
	t.bytes += len(ev.Data)
}

// deltaParent 取文本增量事件的 parent_id（子代理文本挂在父工具卡上，不能跨父合并）
func deltaParent(data json.RawMessage) (string, string, bool) {
	var d struct {
		Text     string `json:"text"`
		ParentID string `json:"parent_id"`
	}
	if json.Unmarshal(data, &d) != nil {
		return "", "", false
	}
	return d.Text, d.ParentID, true
}

// mergeDelta 尝试把本条文本增量并进缓冲里的上一条；成功返回 true
func (t *LiveTurn) mergeDelta(event string, data json.RawMessage) bool {
	if event == "tool_input_delta" {
		if len(t.events) > 0 && !t.overflow && t.events[len(t.events)-1].Event == "tool_input_delta" {
			last := &t.events[len(t.events)-1]
			var curD, lastD struct {
				ToolUseID string `json:"tool_use_id"`
			}
			if json.Unmarshal(data, &curD) == nil && json.Unmarshal(last.Data, &lastD) == nil && curD.ToolUseID == lastD.ToolUseID {
				t.bytes += len(data) - len(last.Data)
				last.Data = data
				return true
			}
		}
		return false
	}
	if event != "message_delta" && event != "thinking_delta" {
		return false
	}
	if len(t.events) == 0 || t.overflow {
		return false
	}
	last := &t.events[len(t.events)-1]
	if last.Event != event {
		return false
	}
	// 合帧保留**首个** token 的时刻：这一段文本是从那时开始产出的
	text, parent, ok := deltaParent(data)
	if !ok {
		return false
	}
	lastText, lastParent, ok := deltaParent(last.Data)
	if !ok || lastParent != parent {
		return false
	}
	merged := map[string]any{"text": lastText + text}
	if parent != "" {
		merged["parent_id"] = parent
	}
	buf, err := json.Marshal(merged)
	if err != nil {
		return false
	}
	t.bytes += len(buf) - len(last.Data)
	last.Data = buf
	return true
}

// trackPending 维护挂起确认计数（供「N 项等你确认」徽标），并在计数变化时返回最新运行摘要。
func (t *LiveTurn) trackPending(event string, data json.RawMessage) (bool, AgentRunSummary) {
	if t.pendingMeta == nil {
		t.pendingMeta = map[string]PendingConfirmMeta{}
	}
	if !applyPendingDelta(t.pending, t.pendingMeta, event, data, firstNonEmptyTrimmed(t.defaultCluster, t.sourceCluster)) {
		return false, AgentRunSummary{}
	}
	status := "running"
	if len(t.pending) > 0 {
		status = "waiting_confirm"
	}
	return true, AgentRunSummary{
		SessionID:       t.sessionID,
		TurnID:          t.turnID,
		Title:           t.title,
		Status:          status,
		StartedAt:       t.startedAt.Format(time.RFC3339),
		UpdatedAt:       time.Now().Format(time.RFC3339),
		PendingConfirms: len(t.pending),
		Kind:            t.kind,
		OwnerUserID:     t.ownerUserID,
		Cluster:         t.sourceCluster,
	}
}

// finish 标记回合结束：等待在途停止事件落盘、清空挂起确认、关闭全部订阅 channel（订阅者据此收尾）
func (t *LiveTurn) finish() {
	t.mu.Lock()
	stopWait := t.stoppingDone
	t.mu.Unlock()
	if stopWait != nil {
		<-stopWait
	}
	t.publishMu.Lock()
	defer t.publishMu.Unlock()
	t.mu.Lock()
	t.done = true
	t.finishingMirror = true
	t.endedAt = time.Now()
	t.pending = map[string]string{}
	t.pendingMeta = map[string]PendingConfirmMeta{}
	summary := AgentRunSummary{
		SessionID:       t.sessionID,
		TurnID:          t.turnID,
		Title:           t.title,
		Status:          "done",
		StartedAt:       t.startedAt.Format(time.RFC3339),
		UpdatedAt:       t.endedAt.Format(time.RFC3339),
		PendingConfirms: 0,
		Kind:            t.kind,
		OwnerUserID:     t.ownerUserID,
		Cluster:         t.sourceCluster,
	}
	t.mu.Unlock()
	accepted := t.finishMirrorAndClose()
	if accepted && !t.LeaseLost() && t.broker != nil && t.broker.userEvents != nil && summary.SessionID != "" {
		t.broker.userEvents.PublishRunEvent(context.Background(), "run_done", summary)
	}
}

// Subscribe 订阅回合：本地回合在同一把锁内返回全量 backlog 并注册 channel；跨副本回合走 Redis 回放+Pub/Sub 尾部。
func (t *LiveTurn) Subscribe() (backlog []TurnEvent, ch <-chan TurnEvent, unsub func()) {
	if t.remote && t.broker != nil {
		return t.broker.subscribeRemote(t.sessionID, t.turnID)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	backlog = append(backlog, t.events...)
	if t.done && !t.finishingMirror {
		return backlog, nil, func() {}
	}
	id := t.nextSub
	t.nextSub++
	c := make(chan TurnEvent, turnSubBuffer)
	t.subs[id] = c
	return backlog, c, func() {
		t.mu.Lock()
		if cur, ok := t.subs[id]; ok && cur == c {
			close(c)
			delete(t.subs, id)
		}
		t.mu.Unlock()
	}
}

// TurnID 返回该回合的唯一轮次 ID
func (t *LiveTurn) TurnID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.turnID
}

// OwnerSidecarURL 返回持有该回合的 Sidecar 副本直连地址。
func (t *LiveTurn) OwnerSidecarURL() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ownerSidecarURL
}

// OwnerSidecarPod 返回持有该回合的 Sidecar Pod 标识。
func (t *LiveTurn) OwnerSidecarPod() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ownerSidecarPod
}

// OwnershipSnapshot 返回回合的只读归属元信息（owner_user_id, kind, source_cluster）。
func (t *LiveTurn) OwnershipSnapshot() (ownerUserID, kind, sourceCluster string) {
	if t == nil {
		return "", "", ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ownerUserID, t.kind, t.sourceCluster
}

// Done 回合是否已结束
func (t *LiveTurn) Done() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.done && !t.finishingMirror
}

// stopSidecarSession 已禁用无回合 ID 中止；必须调用 stopSidecarSessionTurn(sessionID, turnID)。
func (s *AgentService) stopSidecarSession(_ string) error {
	return newTurnIDRequiredErr("stopSidecarSession 缺少权威 turn_id")
}

// stopSidecarSessionTurn 按显式 turnID 精确中止目标 sidecar 副本上的指定回合（DELETE /session/:id?turn_id=...）。
func (s *AgentService) stopSidecarSessionTurn(sessionID, turnID string) error {
	cleanTurnID := strings.TrimSpace(turnID)
	if cleanTurnID == "" {
		return newTurnIDRequiredErr("stopSidecarSessionTurn 缺少权威 turn_id")
	}
	pinnedURL := ""
	if Turns != nil {
		pinnedURL = Turns.OwnerSidecarURLForTurn(sessionID, cleanTurnID)
	}
	return s.stopSidecarSessionTurnAt(sessionID, cleanTurnID, pinnedURL)
}

func resolveTurnMetaAttributes(req *AgentChatRequest) (ownerUserID, kind, sourceCluster string) {
	if req == nil {
		return "", "", ""
	}
	ownerUserID = strings.TrimSpace(req.OwnerUserID)
	kind = strings.TrimSpace(req.Kind)
	sourceCluster = strings.TrimSpace(req.SourceCluster)
	if sourceCluster == "" && req.Context != nil {
		sourceCluster = strings.TrimSpace(req.Context.Cluster)
	}
	if req.SessionID != "" && kind == "" && Agent != nil && Agent.Sessions != nil {
		if sess := Agent.Sessions.Get(req.SessionID); sess != nil {
			if k := strings.TrimSpace(sess.Kind); k != "" {
				kind = k
			}
			if owner := strings.TrimSpace(sess.OwnerUserID); owner != "" {
				ownerUserID = owner
			}
			if sourceCluster == "" {
				if cl := strings.TrimSpace(sess.SourceCluster); cl != "" {
					sourceCluster = cl
				}
			}
		}
	}
	return ownerUserID, kind, sourceCluster
}

func cleanRunningTurnTitle(raw, kind string) string {
	cleaned, _ := CleanInitialTitle(raw, kind)
	if cleaned != "" {
		return cleaned
	}
	return raw
}
