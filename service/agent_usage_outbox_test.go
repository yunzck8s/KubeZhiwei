package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

type r4MemKV struct {
	mu   sync.Mutex
	data map[string]string
}

func (m *r4MemKV) Get(_ context.Context, k string) (*store.KVConfigEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[k]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &store.KVConfigEntry{Key: k, Value: v, Version: 1}, nil
}
func (m *r4MemKV) Set(_ context.Context, k, v, _ string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[k] = v
	return 1, nil
}
func (m *r4MemKV) SetIfAbsent(_ context.Context, k, v, _ string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.data[k]; ok {
		return false, nil
	}
	m.data[k] = v
	return true, nil
}
func (m *r4MemKV) Delete(_ context.Context, k string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, k)
	return nil
}
func (m *r4MemKV) ListKeys(_ context.Context, _ string) ([]string, error) { return nil, nil }

type stubGetErrKV struct {
	err error
}

func (s *stubGetErrKV) Get(context.Context, string) (*store.KVConfigEntry, error) {
	return nil, s.err
}
func (s *stubGetErrKV) Set(context.Context, string, string, string) (int64, error) { return 1, nil }
func (s *stubGetErrKV) SetIfAbsent(context.Context, string, string, string) (bool, error) {
	return true, nil
}
func (s *stubGetErrKV) Delete(context.Context, string) error               { return nil }
func (s *stubGetErrKV) ListKeys(context.Context, string) ([]string, error) { return nil, nil }

func TestR4_SidecarSettingsGetStrictAndCacheFlag(t *testing.T) {
	prevHA := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(prevHA) })

	kv := &r4MemKV{data: make(map[string]string)}
	SetHARuntime(&HARuntime{KV: kv, HAEnabled: true})
	st, err := NewAgentSidecarSettingsStore(filepath.Join(t.TempDir(), "sidecar.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.UnregisterHA)
	if !st.HasValidatedCache() {
		t.Fatal("expected HasValidatedCache() == true after initial KV load")
	}
	turns := 42
	if err := st.Set(SidecarSettings{AgentMaxTurns: &turns}); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetStrict(context.Background())
	if err != nil || got.AgentMaxTurns == nil || *got.AgentMaxTurns != 42 {
		t.Fatalf("GetStrict valid = (%+v, %v)", got, err)
	}

	// Simulate KV failure: GetStrict must return error instead of stale cached 42
	SetHARuntime(&HARuntime{KV: &stubGetErrKV{err: errors.New("kv down")}, HAEnabled: true})
	if st.HasValidatedCache() {
		t.Fatal("expected HasValidatedCache() == false for different HARuntime")
	}
	if _, err := st.GetStrict(context.Background()); err == nil {
		t.Fatal("expected GetStrict to return error on KV failure")
	}
}

func TestR4_LocalSettingsJSONRestartVersionAndConflict(t *testing.T) {
	prevHA := GetHARuntime()
	SetHARuntime(nil)
	t.Cleanup(func() { SetHARuntime(prevHA) })

	dir := t.TempDir()
	svc := &AgentService{cfg: &config.AgentConfig{SessionsFile: filepath.Join(dir, "sessions.json")}}
	amTrue, amFalse, adTrue := true, false, true

	if err := svc.ApplyMemorySettingsWithVersion(&amTrue, &adTrue, 5); err != nil {
		t.Fatalf("initial write v5 failed: %v", err)
	}
	// Verify _kubea_settings_version persisted on disk
	raw, err := os.ReadFile(svc.ClaudeSettingsPath())
	if err != nil {
		t.Fatal(err)
	}
	var disk map[string]any
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatal(err)
	}
	if ver, _ := disk["_kubea_settings_version"].(float64); int64(ver) != 5 {
		t.Fatalf("expected _kubea_settings_version=5 on disk, got %v", disk["_kubea_settings_version"])
	}

	// Simulate process restart by clearing in-memory version map
	localSettingsJSONMu.Lock()
	delete(localSettingsJSONVersions, svc.ClaudeSettingsPath())
	localSettingsJSONMu.Unlock()

	// Stale version < 5 must conflict after restart
	if err := svc.ApplyMemorySettingsWithVersion(&amFalse, nil, 4); !errors.Is(err, ErrSettingsVersionConflict) {
		t.Fatalf("expected ErrSettingsVersionConflict on 4 < 5 after restart, got %v", err)
	}
	// Same version with exact same toggles is idempotent
	if err := svc.ApplyMemorySettingsWithVersion(&amTrue, &adTrue, 5); err != nil {
		t.Fatalf("expected same-version identical toggles to succeed idempotently, got %v", err)
	}
	// Same version with different toggles conflicts
	if err := svc.ApplyMemorySettingsWithVersion(&amFalse, &adTrue, 5); !errors.Is(err, ErrSettingsVersionConflict) {
		t.Fatalf("expected ErrSettingsVersionConflict on same-version content conflict, got %v", err)
	}
}

type stubSweepAgentRepo struct {
	store.AgentRepository
	called atomic.Int32
}

func (s *stubSweepAgentRepo) SweepPendingUsageReconciliations(_ context.Context, _ int) (int, int, error) {
	s.called.Add(1)
	return 1, 0, nil
}
func (s *stubSweepAgentRepo) DeleteExpiredSystemSessions(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}

func TestR4_LeaderMaintenanceSweepsUsageOutbox(t *testing.T) {
	prevHA := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(prevHA) })

	repo := &stubSweepAgentRepo{}
	SetHARuntime(&HARuntime{Agent: repo, HAEnabled: true})
	mgr := NewHALeaderManager(&config.AppConfig{}, nil, HALeaderHooks{})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		mgr.runLeaderMaintenanceLoop(ctx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && repo.called.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if repo.called.Load() < 1 {
		t.Fatalf("expected runLeaderMaintenanceLoop to call SweepPendingUsageReconciliations on acquire, got %d", repo.called.Load())
	}
}

func TestR4_StandaloneLateUsageConcurrencyAndPreservingFields(t *testing.T) {
	prevHA := GetHARuntime()
	SetHARuntime(nil)
	t.Cleanup(func() { SetHARuntime(prevHA) })

	dir := t.TempDir()
	schedStore, err := NewAgentScheduleStore(
		filepath.Join(dir, "schedules.json"),
		filepath.Join(dir, "runs.json"),
	)
	if err != nil {
		t.Fatal(err)
	}
	run, err := schedStore.CreateRun(&AgentSchedule{ID: "sch-1", Name: "R4"}, "manual")
	if err != nil {
		t.Fatal(err)
	}
	run.Status = ScheduleRunStatusSucceeded
	run.SummaryMarkdown = "keep-summary"
	if err := schedStore.UpdateRun(run); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var applied atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, aerr := schedStore.AddLateRunUsage(run.ID, "turn-r4", "led-r4", 100, 20, 0.5)
			if aerr != nil {
				t.Errorf("AddLateRunUsage err: %v", aerr)
			}
			if ok {
				applied.Add(1)
			}
		}()
	}
	wg.Wait()

	if applied.Load() != 1 {
		t.Fatalf("expected AddLateRunUsage to apply exactly once concurrently, got %d", applied.Load())
	}
	got := schedStore.GetRun(run.ID)
	if got.InputTokens != 100 || got.OutputTokens != 20 || !almostEqual(got.CostUSD, 0.5, 1e-9) {
		t.Fatalf("unexpected run usage: %+v", got)
	}
	if got.Status != ScheduleRunStatusSucceeded || got.SummaryMarkdown != "keep-summary" {
		t.Fatalf("non-usage fields were clobbered: %+v", got)
	}

	// Session reconciler concurrent dedupe
	sessions, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := sessions.Create("R4", "", "p1", "m1", "", "")
	recFn := NewSessionUsageReconcilerErr(sessions, sess.ID)
	delta := TurnUsageDelta{HasNewUsage: true, InputTokens: 50, OutputTokens: 10, CostUSD: 0.2}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := recFn("turn-s1", "led-s1", delta, TurnStepRecord{}); err != nil {
				t.Errorf("NewSessionUsageReconcilerErr err: %v", err)
			}
		}()
	}
	wg.Wait()
	afterSess := sessions.Get(sess.ID)
	if afterSess.TotalInputTokens != 50 || afterSess.TotalOutputTokens != 10 || !almostEqual(afterSess.TotalCostUSD, 0.2, 1e-9) {
		t.Fatalf("session reconciler applied wrong total: %+v", afterSess)
	}
}

func TestR4_DrainingWindowAndPositiveCostStatus(t *testing.T) {
	// 1. Step finishing within drain window MUST NOT falsely set incomplete
	acc := NewTurnUsageAccumulator()
	finish, ok := acc.BeginStep()
	if !ok {
		t.Fatal("expected BeginStep ok")
	}
	doneWait := make(chan TurnUsageSnapshot, 1)
	go func() {
		doneWait <- acc.CloseAndWait(2 * time.Second)
	}()
	time.Sleep(25 * time.Millisecond)
	acc.RecordStepResult(TurnStepRecord{
		TurnID: "t1", LedgerID: "l1", StepKey: "s1",
		InputTokens: 100, OutputTokens: 20, CostAmount: 0.1, CostCurrency: "USD",
		Inserted: true, Priced: true,
	})
	finish()
	snap := <-doneWait
	if snap.Incomplete || snap.LateSteps != 0 || snap.CostStatus != TurnCostStatusPriced {
		t.Fatalf("in-window draining step must not be incomplete: %+v", snap)
	}
	if _, okAfter := acc.BeginStep(); okAfter {
		t.Fatal("expected BeginStep after CloseAndWait to return false")
	}

	// 2. PatchTerminalUsageEvent preserves cost_incomplete / cost_status / unpriced_steps / write_failed_steps on positive cost
	ev := AgentSSEEvent{
		Event: "done",
		Data:  json.RawMessage(`{"total_cost_usd":1.5,"usage":{"input_tokens":10,"output_tokens":5}}`),
	}
	badSnap := TurnUsageSnapshot{
		TotalCostUSD:     0.2,
		Incomplete:       true,
		UnpricedSteps:    1,
		WriteFailedSteps: 2,
		CostStatus:       TurnCostStatusWriteFailed,
	}
	inTok, outTok, cost := PatchTerminalUsageEvent(&ev, badSnap, true)
	if inTok != 10 || outTok != 5 || !almostEqual(cost, 1.5, 1e-9) {
		t.Fatalf("positive cost return changed: (%d,%d,%v)", inTok, outTok, cost)
	}
	var m map[string]any
	if err := json.Unmarshal(ev.Data, &m); err != nil {
		t.Fatal(err)
	}
	if m["cost_incomplete"] != true || m["cost_status"] != TurnCostStatusWriteFailed || m["unpriced_steps"].(float64) != 1 || m["write_failed_steps"].(float64) != 2 {
		t.Fatalf("PatchTerminalUsageEvent dropped warning flags on positive cost: %s", string(ev.Data))
	}

	// 3. SettleTerminalUsage persists incomplete onto accumulator
	zeroAcc := NewTurnUsageAccumulator()
	doneEv := AgentSSEEvent{Event: "done", Data: json.RawMessage(`{"total_cost_usd":0.4,"usage":{"input_tokens":10,"output_tokens":5}}`)}
	SettleTerminalUsage(zeroAcc, &doneEv, "done", true, 20*time.Millisecond)
	if !zeroAcc.Snapshot().Incomplete {
		t.Fatal("expected SettleTerminalUsage to persist incomplete on accumulator")
	}

	// 4. ReconcileRecordedSteps marks accumulator incomplete on failure
	recAcc := NewTurnUsageAccumulator()
	recAcc.RecordStepResult(TurnStepRecord{TurnID: "t2", LedgerID: "l2", StepKey: "s2", InputTokens: 10, OutputTokens: 2, CostAmount: 0.01, CostCurrency: "USD", Inserted: true, Priced: true})
	recAcc.AddReconcilerWithError("t2", func(string, string, TurnUsageDelta, TurnStepRecord) error {
		return errors.New("db temp down")
	})
	if failed := recAcc.ReconcileRecordedSteps(context.Background()); failed != 1 {
		t.Fatalf("expected 1 failed reconciliation, got %d", failed)
	}
	if !recAcc.Snapshot().Incomplete {
		t.Fatal("expected accumulator to be marked incomplete after ReconcileRecordedSteps failure")
	}
}

func TestR4_UserEventsTurnCostReconciledAndOutboxTargets(t *testing.T) {
	hub := NewAgentUserEventsHub(nil, nil)
	alice := makeServiceTestPrincipal("u-alice", "alice", false, nil)
	bob := makeServiceTestPrincipal("u-bob", "bob", false, nil)
	_, aliceCh, cancelA := hub.Subscribe(alice)
	defer cancelA()
	_, bobCh, cancelB := hub.Subscribe(bob)
	defer cancelB()

	hub.PublishTurnCostReconciled(context.Background(), TurnCostReconciledEvent{
		SessionID:   "s-a",
		TurnID:      "t-a",
		OwnerUserID: "u-alice",
		CostUSD:     0.42,
		CostStatus:  TurnCostStatusPriced,
	})
	select {
	case ev := <-aliceCh:
		if ev.Type != "turn_cost_reconciled" || ev.TurnCostReconciled == nil || ev.TurnCostReconciled.TurnID != "t-a" {
			t.Fatalf("unexpected alice event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("alice did not receive turn_cost_reconciled")
	}
	select {
	case ev := <-bobCh:
		t.Fatalf("bob must not receive alice's turn_cost_reconciled: %+v", ev)
	default:
	}

	// Context target propagation and deduplication for LLM router
	ctx := WithUsageReconcileTarget(context.Background(), store.AgentUsageTargetReport, "rep-1")
	ctx = WithUsageReconcileTarget(ctx, store.AgentUsageTargetReport, "rep-1")
	ctx = WithUsageReconcileTarget(ctx, store.AgentUsageTargetScheduleRun, "sr-1")
	targets := buildLLMRouterReconcileTargets(&LLMRouteEntry{
		SessionID: "sess-1",
		ReconcileTargets: []store.AgentUsageReconcileTarget{
			{Kind: store.AgentUsageTargetSession, ID: "sess-1"},
		},
	}, ctx)
	if len(targets) != 3 {
		t.Fatalf("expected 3 deduped targets, got %+v", targets)
	}
}

type stubOutboxQuotaRepo struct {
	store.AgentQuotaRepository
	outboxCalls atomic.Int32
	lastTargets []store.AgentUsageReconcileTarget
}

func (s *stubOutboxQuotaRepo) GetQuotaPool(context.Context, string) (*store.AgentProviderQuotaPoolRecord, error) {
	return nil, store.ErrNotFound
}
func (s *stubOutboxQuotaRepo) GetProviderShare(context.Context, string, string) (*store.AgentProviderShareRecord, error) {
	return nil, store.ErrNotFound
}
func (s *stubOutboxQuotaRepo) InsertUsageLedgerIdempotent(context.Context, *store.AgentUsageLedgerRecord) (bool, error) {
	return true, nil
}
func (s *stubOutboxQuotaRepo) InsertUsageLedgerWithOutboxTx(_ context.Context, _ *store.AgentUsageLedgerRecord, targets []store.AgentUsageReconcileTarget, _, _ int64, _ float64) (bool, error) {
	s.outboxCalls.Add(1)
	s.lastTargets = append([]store.AgentUsageReconcileTarget(nil), targets...)
	return true, nil
}

func TestR4_QuotaServiceUsesOutboxTxWhenTargetsPresent(t *testing.T) {
	repo := &stubOutboxQuotaRepo{}
	qs := NewAgentQuotaService(nil, repo, nil, "")
	res, err := qs.RecordStepUsage(context.Background(), StepUsageInput{
		StepID:       "stp-1",
		ProviderID:   "prov-1",
		CallerUserID: "u-1",
		SessionID:    "s-1",
		TurnID:       "t-1",
		InputTokens:  100,
		OutputTokens: 20,
		ReconcileTargets: []store.AgentUsageReconcileTarget{
			{Kind: store.AgentUsageTargetSession, ID: "s-1"},
			{Kind: store.AgentUsageTargetReport, ID: "r-1"},
		},
	})
	if err != nil || !res.Inserted {
		t.Fatalf("RecordStepUsage = (%+v, %v)", res, err)
	}
	if repo.outboxCalls.Load() != 1 || len(repo.lastTargets) != 2 {
		t.Fatalf("expected InsertUsageLedgerWithOutboxTx called once with 2 targets, got calls=%d targets=%+v", repo.outboxCalls.Load(), repo.lastTargets)
	}
}
