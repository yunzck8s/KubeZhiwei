package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
)

type scanCountHook struct {
	scanCalls     atomic.Int32
	failAfter     atomic.Int32
	failWrite     atomic.Bool
	failRead      atomic.Bool
	beforeWrite   func()
	beforeRead    func() error
	scriptedPages map[uint64]struct {
		keys []string
		next uint64
	}
}

func (h *scanCountHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

func (h *scanCountHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {

		if isLegacyTurnIndexWrite(cmd) {
			if h.failWrite.Load() {
				err := errors.New("simulated running index write timeout")
				cmd.SetErr(err)
				return err
			}
			if h.beforeWrite != nil {
				h.beforeWrite()
			}
		}
		if strings.EqualFold(cmd.Name(), "scan") {
			n := h.scanCalls.Add(1)
			if limit := h.failAfter.Load(); limit > 0 && n == limit {
				err := errors.New("simulated scan timeout")
				cmd.SetErr(err)
				return err
			}
			if h.scriptedPages != nil {
				if sc, ok := cmd.(*redis.ScanCmd); ok {
					var cursor uint64
					if args := cmd.Args(); len(args) > 1 {
						switch v := args[1].(type) {
						case uint64:
							cursor = v
						case int64:
							cursor = uint64(v)
						case int:
							cursor = uint64(v)
						}
					}
					if page, found := h.scriptedPages[cursor]; found {
						sc.SetVal(page.keys, page.next)
						return nil
					}
				}
			}
		}
		return next(ctx, cmd)
	}
}

func isLegacyTurnIndexWrite(cmd redis.Cmder) bool {
	args := cmd.Args()
	return (cmd.Name() == "eval" || cmd.Name() == "evalsha") && len(args) > 4 && args[4] == store.RedisKeyAgentRunningTurns()
}

func (h *scanCountHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if len(cmds) > 0 && cmds[0].Name() == "get" {
			if h.failRead.Load() {
				return errors.New("simulated turn metadata read timeout")
			}
			if h.beforeRead != nil {
				return h.beforeRead()
			}
		}
		return next(ctx, cmds)
	}
}

func TestTurnBrokerRunningSet_LegacyMetaCompatAndBackfill(t *testing.T) {
	rt, _, _, _, _, _ := setupHALeaderTestRuntime(t, "pod-b")
	ctx := context.Background()

	hook := &scanCountHook{}
	rt.Redis.Client().AddHook(hook)

	activeMeta, _ := json.Marshal(redisTurnMeta{
		SessionID:     "s-legacy",
		TurnID:        "turn-legacy-1",
		Title:         "Legacy Active Turn",
		OwnerPod:      "pod-old",
		OwnerUserID:   "u-bob",
		SourceCluster: "TST-1",
		StartedAtNs:   time.Now().Add(-30 * time.Second).UnixNano(),
		Done:          false,
	})
	doneMeta, _ := json.Marshal(redisTurnMeta{
		SessionID:   "s-legacy-done",
		TurnID:      "turn-legacy-done",
		Title:       "Legacy Finished Turn",
		OwnerPod:    "pod-old",
		StartedAtNs: time.Now().Add(-2 * time.Minute).UnixNano(),
		Done:        true,
	})
	if err := rt.Redis.Client().Set(ctx, store.RedisKeyAgentTurnActive("s-legacy"), "turn-legacy-1", time.Minute).Err(); err != nil {
		t.Fatalf("seed s-legacy active failed: %v", err)
	}
	if err := rt.Redis.Client().Set(ctx, store.RedisKeyAgentTurnMeta("s-legacy"), string(activeMeta), time.Minute).Err(); err != nil {
		t.Fatalf("seed s-legacy meta failed: %v", err)
	}
	if err := rt.Redis.Client().Set(ctx, store.RedisKeyAgentTurnMeta("s-legacy-done"), string(doneMeta), time.Minute).Err(); err != nil {
		t.Fatalf("seed s-legacy-done meta failed: %v", err)
	}

	broker := &agentTurnBroker{
		turns:        map[string]*LiveTurn{},
		closeCh:      make(chan struct{}),
		legacyBootAt: time.Now(),
	}

	// 1. Hot request path broker.Running() MUST NOT invoke SCAN synchronously
	hook.scanCalls.Store(0)
	if got := broker.Running(); len(got) != 0 {
		t.Fatalf("expected 0 running turns before background backfill, got %+v", got)
	}
	if got := hook.scanCalls.Load(); got != 0 {
		t.Fatalf("broker.Running() must perform 0 SCAN calls on request path, got %d", got)
	}

	// 2. Background bounded step discovers and backfills s-legacy while ignoring s-legacy-done
	backfilled, passDone, err := broker.stepLegacyTurnBackfill(ctx)
	if backfilled != 1 || !passDone || err != nil {
		t.Fatalf("stepLegacyTurnBackfill = (backfilled=%d, passDone=%v, err=%v), want (1, true, nil)", backfilled, passDone, err)
	}

	// After backfill, broker.Running() returns s-legacy with zero SCAN calls
	hook.scanCalls.Store(0)
	running := broker.Running()
	if got := hook.scanCalls.Load(); got != 0 {
		t.Fatalf("broker.Running() after backfill must perform 0 SCAN calls, got %d", got)
	}
	if len(running) != 1 || running[0].SessionID != "s-legacy" {
		t.Fatalf("expected 1 legacy running turn (s-legacy), got %+v", running)
	}
	if running[0].Title != "Legacy Active Turn" || running[0].OwnerUserID != "u-bob" || running[0].SourceCluster != "TST-1" {
		t.Fatalf("unexpected legacy turn metadata: %+v", running[0])
	}

	isMember, err := rt.Redis.Client().SIsMember(ctx, store.RedisKeyAgentRunningTurns(), "s-legacy").Result()
	if err != nil || !isMember {
		t.Fatalf("expected s-legacy backfilled into running SET, isMember=%v err=%v", isMember, err)
	}
	isDoneMember, err := rt.Redis.Client().SIsMember(ctx, store.RedisKeyAgentRunningTurns(), "s-legacy-done").Result()
	if err != nil || isDoneMember {
		t.Fatalf("done legacy turn must not be added to running SET, isDoneMember=%v err=%v", isDoneMember, err)
	}
}

func TestTurnBrokerRunningSet_BoundedCursorResumeAndSteadyScan(t *testing.T) {
	rt, _, _, _, _, _ := setupHALeaderTestRuntime(t, "pod-b")
	ctx := context.Background()

	hook := &scanCountHook{}
	rt.Redis.Client().AddHook(hook)

	// Seed 20 unrelated keys + 3 legacy-only active turns to force multi-batch cursor traversal
	for i := 0; i < 20; i++ {
		_ = rt.Redis.Client().Set(ctx, fmt.Sprintf("kubea:noise:%02d", i), "1", time.Minute).Err()
	}
	for i := 1; i <= 3; i++ {
		sid := fmt.Sprintf("s-legacy-%d", i)
		raw, _ := json.Marshal(redisTurnMeta{
			SessionID:   sid,
			TurnID:      "turn-" + sid,
			Title:       "Legacy " + sid,
			OwnerPod:    "pod-old",
			StartedAtNs: time.Now().UnixNano(),
			Done:        false,
		})
		_ = rt.Redis.Client().Set(ctx, store.RedisKeyAgentTurnActive(sid), "turn-"+sid, time.Minute).Err()
		_ = rt.Redis.Client().Set(ctx, store.RedisKeyAgentTurnMeta(sid), string(raw), time.Minute).Err()
	}

	// Simulate multi-cursor SCAN pagination: cursor 0 -> [s-legacy-1] (next=17) -> cursor 17 -> [s-legacy-2, s-legacy-3] (next=0)
	hook.scriptedPages = map[uint64]struct {
		keys []string
		next uint64
	}{
		0:  {keys: []string{store.RedisKeyAgentTurnMeta("s-legacy-1")}, next: 17},
		17: {keys: []string{store.RedisKeyAgentTurnMeta("s-legacy-2"), store.RedisKeyAgentTurnMeta("s-legacy-3")}, next: 0},
	}

	broker := &agentTurnBroker{
		turns:              map[string]*LiveTurn{},
		closeCh:            make(chan struct{}),
		legacyBootAt:       time.Now(),
		legacyScanCount:    1,
		legacyScanMaxSteps: 1,
	}

	// Step 1 stops after 1 bounded SCAN batch with cursor=17 open (passDone=false) and backfills s-legacy-1.
	backfilled1, passDone1, _ := broker.stepLegacyTurnBackfill(ctx)
	if passDone1 || backfilled1 != 1 {
		t.Fatalf("step 1 = (backfilled=%d, passDone=%v), want (1, false)", backfilled1, passDone1)
	}
	broker.legacyMu.Lock()
	savedCursor := broker.legacyScanState.NodeCursors[""]
	broker.legacyMu.Unlock()
	if savedCursor != 17 {
		t.Fatalf("expected saved SCAN cursor=17 after step 1, got %d", savedCursor)
	}

	// Step 2 injects a SCAN error on cursor=17: cursor must remain preserved at 17 (NOT reset to 0!)
	hook.failAfter.Store(hook.scanCalls.Load() + 1)
	_, passDoneErr, scanErr := broker.stepLegacyTurnBackfill(ctx)
	if passDoneErr || scanErr == nil {
		t.Fatal("failed scan step must not mark passDone=true")
	}
	broker.legacyMu.Lock()
	cursorAfterErr := broker.legacyScanState.NodeCursors[""]
	startedAfterErr := broker.legacyScanState.Started
	broker.legacyMu.Unlock()
	if !startedAfterErr || cursorAfterErr != 17 {
		t.Fatalf("expected scan cursor preserved at 17 after error: started=%v cursor=%d", startedAfterErr, cursorAfterErr)
	}
	hook.failAfter.Store(0)

	// Step 3 resumes from cursor=17, finishes pass (passDone=true), and backfills s-legacy-2 + s-legacy-3
	backfilled3, passDone3, _ := broker.stepLegacyTurnBackfill(ctx)
	if !passDone3 || backfilled3 != 2 {
		t.Fatalf("step 3 = (backfilled=%d, passDone=%v), want (2, true)", backfilled3, passDone3)
	}
	if got := broker.Running(); len(got) != 3 {
		t.Fatalf("expected all 3 legacy turns backfilled after cursor-resumed pass, got %+v", got)
	}

	// A steady scanner still discovers a late turn from an idle old replica.
	broker.legacyBootAt = time.Now().Add(-2 * legacyTurnScanWindow)
	broker.legacyCompatUntil = time.Time{}
	hook.scriptedPages[0] = struct {
		keys []string
		next uint64
	}{}
	if err := rt.Redis.Client().Del(ctx, store.RedisKeyAgentLegacyTurnScanLock()).Err(); err != nil {
		t.Fatal(err)
	}
	if _, done, err := broker.stepLegacyTurnBackfill(ctx); err != nil || !done {
		t.Fatalf("empty steady pass: done=%v, err=%v", done, err)
	}
	if delay := broker.nextLegacyScanDelay(); delay != legacyTurnSteadyScanInterval {
		t.Fatalf("empty pass chose delay %v, want %v", delay, legacyTurnSteadyScanInterval)
	}
	if ttl, err := rt.Redis.Client().PTTL(ctx, store.RedisKeyAgentLegacyTurnScanLock()).Result(); err != nil || ttl <= legacyTurnScanInterval || ttl > legacyTurnSteadyScanInterval {
		t.Fatalf("steady cooldown TTL = %v, err=%v", ttl, err)
	}
	lateKey := store.RedisKeyAgentTurnMeta("s-late")
	if err := rt.Redis.Client().Set(ctx, lateKey, `{"session_id":"s-late","turn_id":"late","owner_pod":"pod-old"}`, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	hook.scriptedPages[0] = struct {
		keys []string
		next uint64
	}{keys: []string{lateKey}}
	if err := rt.Redis.Client().Del(ctx, store.RedisKeyAgentLegacyTurnScanLock()).Err(); err != nil {
		t.Fatal(err)
	}
	if added, done, err := broker.stepLegacyTurnBackfill(ctx); err != nil || !done || added != 1 {
		t.Fatalf("late legacy turn: added=%d, done=%v, err=%v", added, done, err)
	}
}

func TestTurnBrokerRunningSet_RetriesFailedBackfillBatch(t *testing.T) {
	rt, _, _, _, _, _ := setupHALeaderTestRuntime(t, "pod-b")
	ctx := context.Background()
	legacyKey := store.RedisKeyAgentTurnMeta("s-retry")
	if err := rt.Redis.Client().Set(ctx, legacyKey, `{"session_id":"s-retry","turn_id":"retry","owner_pod":"pod-old"}`, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	hook := &scanCountHook{scriptedPages: map[uint64]struct {
		keys []string
		next uint64
	}{0: {keys: []string{legacyKey}}}}
	rt.Redis.Client().AddHook(hook)
	broker := &agentTurnBroker{legacyBootAt: time.Now().Add(-2 * legacyTurnScanWindow)}

	hook.failRead.Store(true)
	if added, done, err := broker.stepLegacyTurnBackfill(ctx); err == nil || done || added != 0 {
		t.Fatalf("failed metadata read: added=%d, done=%v, err=%v", added, done, err)
	}
	hook.failRead.Store(false)
	hook.failWrite.Store(true)
	if added, done, err := broker.stepLegacyTurnBackfill(ctx); err == nil || done || added != 0 {
		t.Fatalf("failed index write: added=%d, done=%v, err=%v", added, done, err)
	}

	hook.failWrite.Store(false)
	if added, done, err := broker.stepLegacyTurnBackfill(ctx); err != nil || !done || added != 1 {
		t.Fatalf("retried backfill: added=%d, done=%v, err=%v", added, done, err)
	}
	if count := hook.scanCalls.Load(); count != 1 {
		t.Fatalf("same batch must be retried without rescanning, saw %d scans", count)
	}
}

func TestTurnBrokerRunningSet_RenewsLeaseAcrossScanPages(t *testing.T) {
	rt, mr, _, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	ctx := context.Background()
	hook := &scanCountHook{scriptedPages: map[uint64]struct {
		keys []string
		next uint64
	}{0: {next: 17}, 17: {next: 42}, 42: {}}}
	rt.Redis.Client().AddHook(hook)
	owner := &agentTurnBroker{legacyBootAt: time.Now(), legacyScanMaxSteps: 1}
	contender := &agentTurnBroker{legacyBootAt: time.Now(), legacyScanMaxSteps: 1}

	if _, done, err := owner.stepLegacyTurnBackfill(ctx); err != nil || done {
		t.Fatalf("start pass: done=%v, err=%v", done, err)
	}
	key := store.RedisKeyAgentLegacyTurnScanLock()
	originalTTL := mr.TTL(key)
	mr.FastForward(originalTTL - time.Second)
	if _, done, err := owner.stepLegacyTurnBackfill(ctx); err != nil || done {
		t.Fatalf("continue pass: done=%v, err=%v", done, err)
	}
	mr.FastForward(1100 * time.Millisecond)
	if _, done, err := contender.stepLegacyTurnBackfill(ctx); err != nil || done {
		t.Fatalf("contending pass: done=%v, err=%v", done, err)
	}
	if got := hook.scanCalls.Load(); got != 2 {
		t.Fatalf("contender started scanning before the renewed pass finished: %d SCAN calls", got)
	}
	if _, done, err := owner.stepLegacyTurnBackfill(ctx); err != nil || !done {
		t.Fatalf("finish pass: done=%v, err=%v", done, err)
	}
	if _, done, err := contender.stepLegacyTurnBackfill(ctx); err != nil || done || hook.scanCalls.Load() != 3 {
		t.Fatalf("contender bypassed completed pass cooldown: done=%v, err=%v, scans=%d", done, err, hook.scanCalls.Load())
	}
}

func TestTurnBrokerRunningSet_DropsFailedBatchAfterLeaseHandoff(t *testing.T) {
	rt, mr, _, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	ctx := context.Background()
	legacyKey := store.RedisKeyAgentTurnMeta("s-handoff")
	if err := rt.Redis.Client().Set(ctx, legacyKey, `{"session_id":"s-handoff","turn_id":"old","owner_pod":"pod-old"}`, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	hook := &scanCountHook{scriptedPages: map[uint64]struct {
		keys []string
		next uint64
	}{0: {keys: []string{legacyKey}}}}
	rt.Redis.Client().AddHook(hook)
	broker := &agentTurnBroker{legacyBootAt: time.Now()}
	hook.failRead.Store(true)
	if added, done, err := broker.stepLegacyTurnBackfill(ctx); err == nil || added != 0 || done {
		t.Fatalf("failed batch: added=%d, done=%v, err=%v", added, done, err)
	}
	key := store.RedisKeyAgentLegacyTurnScanLock()
	mr.FastForward(mr.TTL(key) + time.Second)
	if acquired, err := rt.Redis.AcquireLock(ctx, key, "next-scanner", time.Minute); err != nil || !acquired {
		t.Fatalf("acquire successor lease: acquired=%v, err=%v", acquired, err)
	}
	hook.failRead.Store(false)
	if added, done, _ := broker.stepLegacyTurnBackfill(ctx); added != 0 || done {
		t.Fatalf("previous owner resumed stale batch: added=%d, done=%v", added, done)
	}
	if got, err := rt.Redis.Client().Get(ctx, key).Result(); err != nil || got != "next-scanner" {
		t.Fatalf("successor lease changed: owner=%q, err=%v", got, err)
	}
	if exists, err := rt.Redis.Client().SIsMember(ctx, store.RedisKeyAgentRunningTurns(), "s-handoff").Result(); err != nil || exists {
		t.Fatalf("previous owner wrote running index: exists=%v, err=%v", exists, err)
	}
}

func TestTurnBrokerRunningSet_StopsWhenLeaseIsLostDuringBackfill(t *testing.T) {
	for _, tt := range []struct {
		name    string
		timeout bool
	}{
		{name: "index write"},
		{name: "metadata timeout", timeout: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rt, mr, _, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
			ctx := context.Background()
			legacyKey := store.RedisKeyAgentTurnMeta("s-in-flight")
			if err := rt.Redis.Client().Set(ctx, legacyKey, `{"session_id":"s-in-flight","turn_id":"old","owner_pod":"pod-old"}`, time.Minute).Err(); err != nil {
				t.Fatal(err)
			}
			lockKey := store.RedisKeyAgentLegacyTurnScanLock()
			handoff := func() {
				mr.FastForward(mr.TTL(lockKey) + time.Second)
				if err := mr.Set(lockKey, "next-scanner"); err != nil {
					t.Fatal(err)
				}
				mr.SetTTL(lockKey, time.Minute)
			}
			hook := &scanCountHook{scriptedPages: map[uint64]struct {
				keys []string
				next uint64
			}{0: {keys: []string{legacyKey}}}}
			if tt.timeout {
				hook.beforeRead = func() error {
					handoff()
					return context.DeadlineExceeded
				}
			} else {
				hook.beforeWrite = func() {
					hook.beforeWrite = nil
					handoff()
				}
			}
			rt.Redis.Client().AddHook(hook)
			broker := &agentTurnBroker{legacyBootAt: time.Now()}
			added, done, err := broker.stepLegacyTurnBackfill(ctx)
			if added != 0 || done || err == nil || (tt.timeout && !errors.Is(err, context.DeadlineExceeded)) {
				t.Fatalf("backfill on ownership loss: added=%d, done=%v, err=%v", added, done, err)
			}
			if delay := broker.nextLegacyScanDelay(); delay != legacyTurnScanInterval {
				t.Fatalf("previous owner is still treating the pass as active: delay=%v", delay)
			}
			broker.releaseLegacyScanLease()
			if got, err := rt.Redis.Client().Get(ctx, lockKey).Result(); err != nil || got != "next-scanner" {
				t.Fatalf("successor lease changed: owner=%q, err=%v", got, err)
			}
			if exists, err := rt.Redis.Client().SIsMember(ctx, store.RedisKeyAgentRunningTurns(), "s-in-flight").Result(); err != nil || exists {
				t.Fatalf("previous owner wrote running index: exists=%v, err=%v", exists, err)
			}
		})
	}
}
