package service

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
)

// AgentRunSummary 用户级 SSE 推送的运行中/刚结束会话摘要，对齐 web/src/api/ai.ts#AgentRunSummary。
type AgentRunSummary struct {
	SessionID       string `json:"session_id"`
	TurnID          string `json:"turn_id"`
	Title           string `json:"title"`
	Status          string `json:"status,omitempty"` // running | waiting_confirm | paused | done | error
	StartedAt       string `json:"started_at"`
	UpdatedAt       string `json:"updated_at,omitempty"`
	PendingConfirms int    `json:"pending_confirms"`
	SubagentCount   int    `json:"subagent_count,omitempty"`
	Kind            string `json:"kind,omitempty"`
	ProviderID      string `json:"provider_id,omitempty"`
	ModelID         string `json:"model_id,omitempty"`
	OwnerUserID     string `json:"owner_user_id,omitempty"`
	Cluster         string `json:"cluster,omitempty"`
}

// TurnCostReconciledUsage 对账完成事件中的 Token 分项，对齐 web/src/api/ai.ts#ChatUsage。
type TurnCostReconciledUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

// TurnCostReconciledEvent 迟到步级用量对账完成事件，供前端按 session_id + turn_id 刷新最终费用。
type TurnCostReconciledEvent struct {
	CostVersion      int                      `json:"cost_version"`
	SessionID        string                   `json:"session_id"`
	TurnID           string                   `json:"turn_id"`
	OwnerUserID      string                   `json:"owner_user_id,omitempty"`
	Kind             string                   `json:"kind,omitempty"`
	Cluster          string                   `json:"cluster,omitempty"`
	InputTokens      int64                    `json:"input_tokens,omitempty"`
	OutputTokens     int64                    `json:"output_tokens,omitempty"`
	TotalCostUSD     float64                  `json:"total_cost_usd"`
	CostUSD          float64                  `json:"cost_usd"`
	CostStatus       string                   `json:"cost_status,omitempty"`
	CostIncomplete   bool                     `json:"cost_incomplete"`
	UnpricedSteps    int                      `json:"unpriced_steps,omitempty"`
	WriteFailedSteps int                      `json:"write_failed_steps,omitempty"`
	CostsByCurrency  map[string]float64       `json:"costs_by_currency,omitempty"`
	Usage            *TurnCostReconciledUsage `json:"usage,omitempty"`
}

// AgentMemorySavedEvent 个人记忆保存/提议通知事件（严格仅推送给本人）。
type AgentMemorySavedEvent struct {
	SessionID string                      `json:"session_id"`
	TurnID    string                      `json:"turn_id"`
	Items     []store.TurnMemorySavedItem `json:"items"`
}

// AgentPromptSuggestionEvent 回合后智能输入建议事件（严格仅推送给本人）。
type AgentPromptSuggestionEvent struct {
	SessionID  string `json:"session_id"`
	TurnID     string `json:"turn_id"`
	Suggestion string `json:"suggestion"`
}

// AgentUserEvent 推送给订阅端的单条 SSE 载荷。
type AgentUserEvent struct {
	Type               string                        `json:"type"`
	TS                 int64                         `json:"ts"`
	Runs               []AgentRunSummary             `json:"runs,omitempty"`
	Run                *AgentRunSummary              `json:"run,omitempty"`
	QuotaAlert         any                           `json:"quota_alert,omitempty"`
	TurnCostReconciled *TurnCostReconciledEvent      `json:"turn_cost_reconciled,omitempty"`
	MemorySaved        *AgentMemorySavedEvent        `json:"memory_saved,omitempty"`
	PromptSuggestion   *AgentPromptSuggestionEvent   `json:"prompt_suggestion,omitempty"`
}

type agentUserEventWire struct {
	Event              string                        `json:"event"`
	TS                 int64                         `json:"ts"`
	TargetUserID       string                        `json:"target_user_id,omitempty"`
	Run                *AgentRunSummary              `json:"run,omitempty"`
	QuotaAlert         any                           `json:"quota_alert,omitempty"`
	TurnCostReconciled *TurnCostReconciledEvent      `json:"turn_cost_reconciled,omitempty"`
	MemorySaved        *AgentMemorySavedEvent        `json:"memory_saved,omitempty"`
	PromptSuggestion   *AgentPromptSuggestionEvent   `json:"prompt_suggestion,omitempty"`
}

type userEventSubscriber struct {
	principal *store.Principal
	ch        chan AgentUserEvent
}

// AgentUserEventsHub 维护用户级全局运行事件流（GET /api/agent/events），支持单机直推与 HA Redis Pub/Sub 跨副本广播。
type AgentUserEventsHub struct {
	agent      *AgentService
	redisStore *store.RedisStore

	mu                sync.RWMutex
	activeRuns        map[string]AgentRunSummary
	subscribers       map[uint64]*userEventSubscriber
	nextSubID         uint64
	subscriberStarted bool
}

// NewAgentUserEventsHub 创建全局运行事件 Hub。
func NewAgentUserEventsHub(agent *AgentService, redisStore *store.RedisStore) *AgentUserEventsHub {
	return &AgentUserEventsHub{
		agent:       agent,
		redisStore:  redisStore,
		activeRuns:  make(map[string]AgentRunSummary),
		subscribers: make(map[uint64]*userEventSubscriber),
	}
}

// StartSubscriber 启动 HA Redis Pub/Sub 跨副本订阅循环，断线后按指数退避重连，随 ctx 退出。
func (h *AgentUserEventsHub) StartSubscriber(ctx context.Context) {
	if h == nil {
		return
	}
	if h.activeRedis() == nil {
		return
	}
	pattern := store.RedisChannelAgentUserEvents("*")
	go func() {
		backoff := time.Second
		for {
			rc := h.activeRedis()
			if rc == nil || ctx.Err() != nil {
				return
			}
			pubsub := rc.PSubscribe(ctx, pattern)
			h.mu.Lock()
			h.subscriberStarted = true
			h.mu.Unlock()
			ch := pubsub.Channel()
			disconnected := false
			for !disconnected {
				select {
				case <-ctx.Done():
					h.mu.Lock()
					h.subscriberStarted = false
					h.mu.Unlock()
					_ = pubsub.Close()
					return
				case msg, ok := <-ch:
					if !ok {
						disconnected = true
						break
					}
					backoff = time.Second
					var wire agentUserEventWire
					if err := json.Unmarshal([]byte(msg.Payload), &wire); err != nil {
						continue
					}
					h.applyAndFanoutLocal(wire)
				}
			}
			h.mu.Lock()
			h.subscriberStarted = false
			h.mu.Unlock()
			_ = pubsub.Close()
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}()
}

func (h *AgentUserEventsHub) activeRedis() redis.UniversalClient {
	if h.redisStore != nil && h.redisStore.Client() != nil {
		return h.redisStore.Client()
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
		return rt.Redis.Client()
	}
	return nil
}

// Subscribe 注册一个前端订阅者，返回当前已过滤的运行快照与取消订阅函数。
func (h *AgentUserEventsHub) Subscribe(p *store.Principal) ([]AgentRunSummary, <-chan AgentUserEvent, func()) {
	if h == nil {
		ch := make(chan AgentUserEvent)
		close(ch)
		return nil, ch, func() {}
	}
	sub := &userEventSubscriber{
		principal: p,
		ch:        make(chan AgentUserEvent, 32),
	}
	h.mu.Lock()
	h.nextSubID++
	id := h.nextSubID
	h.subscribers[id] = sub
	h.mu.Unlock()

	snap := h.SnapshotForPrincipal(p)
	cancel := func() {
		h.mu.Lock()
		if cur, ok := h.subscribers[id]; ok {
			delete(h.subscribers, id)
			close(cur.ch)
		}
		h.mu.Unlock()
	}
	return snap, sub.ch, cancel
}

// SnapshotForPrincipal 返回当前调用者按严格归属/授权可见的活动运行列表。
func (h *AgentUserEventsHub) SnapshotForPrincipal(p *store.Principal) []AgentRunSummary {
	if h == nil {
		return nil
	}
	merged := make(map[string]AgentRunSummary)
	if h.agent != nil && h.agent.Broker != nil {
		for _, rt := range h.agent.Broker.Running() {
			summary := AgentRunSummary{
				SessionID:       rt.SessionID,
				TurnID:          rt.TurnID,
				Title:           rt.Title,
				Status:          "running",
				StartedAt:       rt.StartedAt,
				UpdatedAt:       time.Now().Format(time.RFC3339),
				PendingConfirms: rt.PendingConfirms,
				OwnerUserID:     rt.OwnerUserID,
				Kind:            rt.Kind,
				Cluster:         rt.SourceCluster,
			}
			if rt.PendingConfirms > 0 {
				summary.Status = "waiting_confirm"
			}
			if h.agent.Sessions != nil {
				if sess := h.agent.Sessions.Get(rt.SessionID); sess != nil {
					summary.Kind = sess.Kind
					summary.OwnerUserID = sess.OwnerUserID
					summary.ProviderID = sess.ProviderID
					summary.ModelID = sess.ModelID
					summary.Cluster = sess.SourceCluster
				}
			}
			merged[summary.SessionID] = summary
		}
	}

	now := time.Now()
	const staleRunMaxAge = 30 * time.Minute
	h.mu.Lock()
	for sid, run := range h.activeRuns {
		refTime := strings.TrimSpace(run.UpdatedAt)
		if refTime == "" {
			refTime = strings.TrimSpace(run.StartedAt)
		}
		if refTime != "" {
			if parsed, err := time.Parse(time.RFC3339, refTime); err == nil && now.Sub(parsed) > staleRunMaxAge {
				delete(h.activeRuns, sid)
				continue
			}
		}
		if _, exists := merged[sid]; !exists {
			merged[sid] = run
		}
	}
	h.mu.Unlock()

	out := make([]AgentRunSummary, 0, len(merged))
	for _, run := range merged {
		if canPrincipalSeeRun(p, &run) {
			out = append(out, run)
		}
	}
	return out
}

// PublishRunEvent 发布运行生命周期事件（run_started / run_updated / run_done）。
func (h *AgentUserEventsHub) PublishRunEvent(ctx context.Context, eventType string, run AgentRunSummary) {
	if h == nil || strings.TrimSpace(run.SessionID) == "" {
		return
	}
	if run.UpdatedAt == "" {
		run.UpdatedAt = time.Now().Format(time.RFC3339)
	}
	wire := agentUserEventWire{
		Event: eventType,
		TS:    time.Now().UnixMilli(),
		Run:   &run,
	}
	if !IsSystemSessionKind(run.Kind) {
		wire.TargetUserID = strings.TrimSpace(run.OwnerUserID)
	} else {
		wire.TargetUserID = "system"
	}
	h.publishWire(ctx, wire)
}

// PublishQuotaAlert 向目标用户推送配额告警事件（quota_alert）。
func (h *AgentUserEventsHub) PublishQuotaAlert(ctx context.Context, userID string, alert any) {
	if h == nil || strings.TrimSpace(userID) == "" {
		return
	}
	wire := agentUserEventWire{
		Event:        "quota_alert",
		TS:           time.Now().UnixMilli(),
		TargetUserID: strings.TrimSpace(userID),
		QuotaAlert:   alert,
	}
	h.publishWire(ctx, wire)
}

// PublishMemorySaved 严格仅向目标用户本人推送记忆保存/提议通知（严禁广播给超管或其他用户）。
func (h *AgentUserEventsHub) PublishMemorySaved(ctx context.Context, userID string, ev AgentMemorySavedEvent) {
	uid := strings.TrimSpace(userID)
	if h == nil || uid == "" || len(ev.Items) == 0 {
		return
	}
	wire := agentUserEventWire{
		Event:        "memory_saved",
		TS:           time.Now().UnixMilli(),
		TargetUserID: uid,
		MemorySaved:  &ev,
	}
	h.publishWire(ctx, wire)
}

// PublishPromptSuggestion 严格仅向目标用户本人推送回合后智能输入建议（严禁广播给超管或其他用户）。
func (h *AgentUserEventsHub) PublishPromptSuggestion(ctx context.Context, userID string, ev AgentPromptSuggestionEvent) {
	uid := strings.TrimSpace(userID)
	if h == nil || uid == "" || strings.TrimSpace(ev.SessionID) == "" || strings.TrimSpace(ev.TurnID) == "" || strings.TrimSpace(ev.Suggestion) == "" {
		return
	}
	wire := agentUserEventWire{
		Event:            "prompt_suggestion",
		TS:               time.Now().UnixMilli(),
		TargetUserID:     uid,
		PromptSuggestion: &ev,
	}
	h.publishWire(ctx, wire)
}

// PublishTurnCostReconciled 推送迟到步级费用对账完成事件（turn_cost_reconciled）。
func (h *AgentUserEventsHub) PublishTurnCostReconciled(ctx context.Context, ev TurnCostReconciledEvent) {
	if h == nil || strings.TrimSpace(ev.SessionID) == "" || strings.TrimSpace(ev.TurnID) == "" {
		return
	}
	wire := agentUserEventWire{
		Event:              "turn_cost_reconciled",
		TS:                 time.Now().UnixMilli(),
		TurnCostReconciled: &ev,
	}
	if !IsSystemSessionKind(ev.Kind) {
		wire.TargetUserID = strings.TrimSpace(ev.OwnerUserID)
	} else {
		wire.TargetUserID = "system"
	}
	h.publishWire(ctx, wire)
}

func (h *AgentUserEventsHub) publishWire(ctx context.Context, wire agentUserEventWire) {
	if rc := h.activeRedis(); rc != nil {
		if raw, err := json.Marshal(wire); err == nil {
			chName := store.RedisChannelAgentUserEvents(wire.TargetUserID)
			pubCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			pubErr := rc.Publish(pubCtx, chName, string(raw)).Err()
			cancel()
			if pubErr == nil {
				h.mu.RLock()
				started := h.subscriberStarted
				h.mu.RUnlock()
				if started {
					// Redis Pub/Sub 已订阅时会回环触发 applyAndFanoutLocal；先更新 activeRuns 保证立即可见
					h.updateActiveRuns(wire)
					return
				}
			}
		}
	}
	h.applyAndFanoutLocal(wire)
}

func (h *AgentUserEventsHub) updateActiveRuns(wire agentUserEventWire) {
	if wire.Run == nil {
		return
	}
	sid := strings.TrimSpace(wire.Run.SessionID)
	if sid == "" {
		return
	}
	incomingTurn := strings.TrimSpace(wire.Run.TurnID)
	isDone := wire.Event == "run_done" || wire.Event == "run_finished" || wire.Run.Status == "done" || wire.Run.Status == "error"
	h.mu.Lock()
	defer h.mu.Unlock()
	cur, exists := h.activeRuns[sid]
	curTurn := strings.TrimSpace(cur.TurnID)
	if isDone {
		if exists && curTurn != "" && incomingTurn != curTurn {
			return
		}
		delete(h.activeRuns, sid)
		return
	}
	if exists && curTurn != "" {
		switch wire.Event {
		case "run_started":
			if incomingTurn == "" {
				return
			}
		case "run_updated":
			if incomingTurn != curTurn {
				return
			}
		default:
			if incomingTurn != curTurn {
				return
			}
		}
	}
	h.activeRuns[sid] = *wire.Run
}

func (h *AgentUserEventsHub) applyAndFanoutLocal(wire agentUserEventWire) {
	h.updateActiveRuns(wire)

	ev := AgentUserEvent{
		Type:               wire.Event,
		TS:                 wire.TS,
		Run:                wire.Run,
		QuotaAlert:         wire.QuotaAlert,
		TurnCostReconciled: wire.TurnCostReconciled,
		MemorySaved:        wire.MemorySaved,
		PromptSuggestion:   wire.PromptSuggestion,
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, sub := range h.subscribers {
		if !canPrincipalSeeUserEvent(sub.principal, wire) {
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			// 慢消费者不阻塞事件中心
		}
	}
}

func canPrincipalSeeUserEvent(p *store.Principal, wire agentUserEventWire) bool {
	if wire.Run != nil {
		return canPrincipalSeeRun(p, wire.Run)
	}
	if wire.Event == "quota_alert" || wire.Event == "memory_saved" || wire.Event == "prompt_suggestion" {
		if p == nil {
			return false
		}
		target := strings.TrimSpace(wire.TargetUserID)
		return target != "" && strings.TrimSpace(p.User.ID) == target
	}
	if wire.Event == "turn_cost_reconciled" && wire.TurnCostReconciled != nil {
		sess := &AgentSession{
			ID:            wire.TurnCostReconciled.SessionID,
			OwnerUserID:   wire.TurnCostReconciled.OwnerUserID,
			Kind:          wire.TurnCostReconciled.Kind,
			SourceCluster: wire.TurnCostReconciled.Cluster,
		}
		return CanPrincipalReadSession(sess, p)
	}
	return false
}

func canPrincipalSeeRun(p *store.Principal, run *AgentRunSummary) bool {
	if run == nil {
		return false
	}
	sess := &AgentSession{
		ID:            run.SessionID,
		OwnerUserID:   run.OwnerUserID,
		Kind:          run.Kind,
		SourceCluster: run.Cluster,
	}
	return CanPrincipalReadSession(sess, p)
}
