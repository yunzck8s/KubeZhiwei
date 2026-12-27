package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
	"go.opentelemetry.io/otel/trace"
)

// The fenced interrupt has already been persisted and published to Valkey.
// Mirror it locally without publishing a second copy to remote subscribers.
func (t *LiveTurn) finishInterrupted(data json.RawMessage, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return
	}
	t.done, t.stopped, t.endedAt = true, true, now
	ev := TurnEvent{Seq: len(t.events), Event: "error", Data: data, TS: now.UnixMilli()}
	t.appendLocked(ev)
	for id, ch := range t.subs {
		select {
		case ch <- ev:
		default: // A slow subscriber will get the terminal frame on reattach.
		}
		close(ch)
		delete(t.subs, id)
	}
}

// 交互回合脱离 HTTP 请求运行。没有上游 span 时以 turn_id 关联 BFF 与 Sidecar。
func newTurnTraceparent(ctx context.Context, turnID string) string {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		return fmt.Sprintf("00-%s-%s-%02x", sc.TraceID(), sc.SpanID(), byte(sc.TraceFlags()))
	}
	id := sha256.Sum256([]byte("kubea.chat/" + turnID))
	return fmt.Sprintf("00-%x-%x-01", id[:16], id[16:24])
}

// 接管后原属主退出只清理自己的进程缓存，保留新属主仍在使用的路由。
func (r *AgentLLMRouter) unregisterOwnedTurn(token, sid, tid string, gen int64) {
	if gen > 0 && getLocalTurnLeaseGen(sid, tid) != gen {
		r.mu.Lock()
		delete(r.routes, token)
		r.mu.Unlock()
		return
	}
	r.UnregisterTurn(token)
}

// MGET 在同一哈希槽内核对活跃回合、代次及停止栅栏，Valkey 异常时禁止降级为本地缓存。
func verifyActiveStepLease(ctx context.Context, rs *store.RedisStore, sid, tid string, generation int64) error {
	opCtx, cancel := context.WithTimeout(ctx, turnRedisOpTimeout)
	defer cancel()
	vals, err := rs.Client().MGet(opCtx, store.RedisKeyAgentTurnActive(sid), store.RedisKeyAgentTurnLeaseGen(sid), store.RedisKeyAgentTurnStopping(sid)).Result()
	if err != nil {
		return newConfirmErr(503, "lease_unavailable", "暂时无法校验回合租约")
	}
	if generation <= 0 || len(vals) != 3 || vals[0] != tid || vals[1] != strconv.FormatInt(generation, 10) || vals[2] == tid {
		return store.ErrStaleLeaseGeneration
	}
	return nil
}

func sidecarEventCursor(data json.RawMessage) int {
	if !bytes.Contains(data, []byte(`"_kubea_replay_seq"`)) {
		return 0
	}
	var frame struct {
		Seq int `json:"_kubea_replay_seq"`
	}
	_ = json.Unmarshal(data, &frame)
	return frame.Seq
}

func terminalReplayEvent(event string) bool {
	switch event {
	case "done", "error", "stopped", "max_turns_paused":
		return true
	}
	return false
}

// HA 模式下 Sidecar 必须先提交终态与历史，再将完成帧暴露给新属主。
func (s *AgentTurnTakeoverService) hasCommittedFinal(ctx context.Context, sid, tid string) bool {
	if s.repo == nil {
		return true
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	steps, err := s.repo.ListTurnSteps(checkCtx, sid, tid)
	if err != nil {
		return false
	}
	for _, step := range steps {
		if step.Status == store.AgentTurnStepStatusFinal {
			return true
		}
	}
	return false
}

// RecoverOnAttach 仅在两个续租周期均未观察到刷新时接管。抢占脚本再次核对 TTL 和原始快照。
func (s *AgentTurnTakeoverService) RecoverOnAttach(ctx context.Context, sid string) {
	if b := s.activeBroker(); b != nil && b.hasRemoteAuthority() {
		s.recoverExpiredOwner(ctx, b, b.loadRemoteTurnMeta(sid))
	}
}

func (s *AgentTurnTakeoverService) recoverExpiredOwner(ctx context.Context, b *agentTurnBroker, meta *redisTurnMeta) {
	if meta == nil || meta.legacyV3 || meta.Done || meta.Stopped || meta.LeaseGeneration <= 0 || meta.OwnerSidecarURL == "" || b != s.activeBroker() {
		return
	}
	rs := s.activeRedis()
	if rs == nil {
		return
	}
	const threshold = turnActiveTTL - 2*defaultTurnLeaseRenewInterval
	opCtx, cancel := context.WithTimeout(ctx, turnRedisOpTimeout)
	ttl, err := rs.Client().PTTL(opCtx, store.RedisKeyAgentTurnActive(meta.SessionID)).Result()
	cancel()
	if err != nil || ttl <= 0 || ttl > threshold || b.localActiveTurnID(meta.SessionID) == meta.TurnID {
		return
	}
	_, err = s.TakeoverTurn(ctx, TurnTakeoverRequest{
		SessionID: meta.SessionID, TurnID: meta.TurnID, ownerTTLThreshold: threshold,
	})
	if err != nil && !errors.Is(err, store.ErrStaleLeaseGeneration) {
		logger.Warn("重连接管未完成 session=" + meta.SessionID + " turn=" + meta.TurnID)
	}
}

func (s *AgentTurnTakeoverService) startReplayFollower(t *LiveTurn, meta *redisTurnMeta, base string) {
	ctx, cancel := context.WithCancel(context.Background())
	t.startLeaseRenewer(cancel)
	b := t.broker
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer cancel()
		defer t.stopLeaseRenewer()
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-b.closeCh:
				return
			case <-ctx.Done():
				return
			case <-t.leaseStopCh:
				return
			case <-ticker.C:
			}
			if t.LeaseLost() || t.Done() {
				return
			}
			t.mu.Lock()
			stopped := t.stopped
			state := t.buildRedisMetaLocked(t.nextRedisSeq)
			t.mu.Unlock()
			if stopped || state.ReplayTerminal {
				t.finish()
				return
			}
			if state.LeaseGeneration != meta.LeaseGeneration {
				t.triggerGenerationSuperseded()
				return
			}
			opCtx, end := context.WithTimeout(ctx, 8*time.Second)
			batch, err := s.replayFetch(opCtx, base, state.SessionID, state.TurnID, state.ReplaySeq, state.LeaseGeneration)
			end()
			if ctx.Err() != nil || t.LeaseLost() {
				return
			}
			var reason string
			if err != nil || batch == nil {
				reason = "sidecar_replay_unavailable"
			} else {
				reason = s.followReplayBatch(ctx, t, &state, batch)
			}
			if reason != "" {
				t.mu.Lock()
				state = t.buildRedisMetaLocked(t.nextRedisSeq)
				t.mu.Unlock()
				if state.LeaseGeneration != meta.LeaseGeneration {
					return
				}
				_, err = s.transitionTurnToInterrupted(ctx, s.activeRedis(), b, &state, state.LeaseGeneration, reason)
				if err != nil {
					t.triggerGenerationSuperseded()
				}
				return
			}
			if state.ReplayTerminal {
				t.finish()
				return
			}
		}
	}()
}

func (s *AgentTurnTakeoverService) followReplayBatch(ctx context.Context, t *LiveTurn, state *redisTurnMeta, batch *SidecarReplayResponse) string {
	if batch.SessionID != "" && batch.SessionID != state.SessionID || batch.TurnID != "" && batch.TurnID != state.TurnID {
		return "sidecar_turn_mismatch"
	}
	if batch.Truncated || batch.OldestSeq > state.ReplaySeq+1 || batch.LatestSeq < state.ReplaySeq {
		return "replay_gap_detected"
	}
	for _, ev := range batch.Events {
		seq := ev.effectiveSeq()
		if seq <= state.ReplaySeq {
			continue
		}
		if seq != state.ReplaySeq+1 || ev.TurnID != "" && ev.TurnID != state.TurnID {
			return "replay_gap_detected"
		}
		if ev.Event == "done" && !s.hasCommittedFinal(ctx, state.SessionID, state.TurnID) {
			return "terminal_step_unverified"
		}
		if !t.publishWithCursor(state.TurnID, ev.Event, ev.Data, seq) {
			return "replay_publish_failed"
		}
		state.ReplaySeq = seq
		if terminalReplayEvent(ev.Event) {
			state.ReplayTerminal = true
			return ""
		}
	}
	if state.ReplaySeq != batch.LatestSeq {
		return "replay_gap_detected"
	}
	if batch.Active != nil && !*batch.Active {
		return "sidecar_turn_lost_without_terminal"
	}
	if batch.PendingConfirmIDs != nil {
		t.mu.Lock()
		defer t.mu.Unlock()
		if len(batch.PendingConfirmIDs) != len(t.pending) {
			return "confirm_state_unverifiable"
		}
		for _, id := range batch.PendingConfirmIDs {
			if _, ok := t.pending[id]; !ok {
				return "confirm_state_unverifiable"
			}
		}
	}
	return ""
}

func (s *AgentTurnTakeoverService) fetchSidecarReplayHTTP(ctx context.Context, sidecarURL, sessionID, turnID string, afterSeq int, leaseGen int64) (*SidecarReplayResponse, error) {
	base := strings.TrimRight(strings.TrimSpace(sidecarURL), "/")
	if base == "" {
		return nil, errors.New("empty sidecar url")
	}
	endpoint := fmt.Sprintf("%s/session/%s/replay?turn_id=%s&after_seq=%d",
		base, url.PathEscape(sessionID), url.QueryEscape(turnID), afterSeq)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if tok := s.sidecarToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if leaseGen > 0 {
		req.Header.Set("X-Kubea-Lease-Generation", strconv.FormatInt(leaseGen, 10))
	}
	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, newSidecarHTTPError(resp.StatusCode, body)
	}
	var out SidecarReplayResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("invalid replay response JSON: %w", err)
	}
	return &out, nil
}
