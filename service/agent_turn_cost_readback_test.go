package service

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestStandaloneTurnCostRetryAndReload(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "quota.json")
	q := NewAgentQuotaService(nil, nil, nil, path)
	input := StepUsageInput{
		StepID: "first", ProviderID: "unknown", CallerUserID: "alice",
		TurnID: "t1", SessionID: "s1", InputTokens: 51,
	}
	// A directory in place of the temp file makes the atomic write fail even as root.
	if err := os.Mkdir(path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := q.RecordStepUsage(ctx, input); err == nil || len(q.ledgerByID) != 0 || len(q.ledger) != 0 {
		t.Fatalf("failed write poisoned in-memory ledger: %v", err)
	}
	if err := os.Remove(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	save := func(id string) {
		t.Helper()
		input.StepID = id
		res, err := q.RecordStepUsage(ctx, input)
		if err != nil || !res.Inserted {
			t.Fatalf("record %s: %+v %v", id, res, err)
		}
	}
	save("first")
	acc := NewTurnUsageAccumulator()
	acc.onMissingCost = q.trackMissingCost(input.SessionID, input.TurnID)
	acc.RecordStepResult(TurnStepRecord{StepKey: "first", Inserted: true, InputTokens: input.InputTokens})
	done, _ := acc.BeginStep()
	event := &AgentSSEEvent{Event: "done", Data: json.RawMessage(`{}`)}
	SettleTerminalUsage(acc, event, "done", true, time.Millisecond)
	var data map[string]any
	if err := json.Unmarshal(event.Data, &data); err != nil || data["cost_version"] != float64(1) || data["cost_incomplete"] != true {
		t.Fatalf("unexpected provisional event data: %s", event.Data)
	}
	check := func(version int, status string) {
		t.Helper()
		reloaded := NewAgentQuotaService(nil, nil, nil, path)
		costs, err := reloaded.SessionTurnCosts(ctx, "s1")
		if err != nil || len(costs) != 1 || costs[0].Status != status || costs[0].CostVersion != version {
			t.Fatalf("reload costs=%+v err=%v", costs, err)
		}
		if other, err := reloaded.SessionTurnCosts(ctx, "s2"); len(other) > 0 || err != nil {
			t.Fatalf("unrelated session cost=%+v err=%v", other, err)
		}
	}
	check(1, TurnCostStatusIncomplete)
	save("late")
	done()
	check(2, TurnCostStatusUnpriced)
	acc.RecordStepResult(TurnStepRecord{WriteFailed: true})
	check(2, TurnCostStatusWriteFailed)
}

func TestScheduleFallbackCancelPreservesUsage(t *testing.T) {
	now := time.Now().UTC()
	s := &AgentScheduleStore{
		runsFile: filepath.Join(t.TempDir(), "runs.json"),
		runs: []*AgentScheduleRun{{
			ID: t.Name(), Status: ScheduleRunStatusRunning, StartedAt: now.Format(time.RFC3339),
		}},
	}
	stale := s.GetRun(t.Name())
	if ok, err := s.AddLateRunUsage(stale.ID, "task", now.String(), 30, 10, .2); !ok || err != nil {
		t.Fatal(err)
	}
	if err := s.cancelRunning(stale.ID, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	stale.Status = ScheduleRunStatusSucceeded
	if err := s.UpdateRunPreservingUsage(stale); err == nil {
		t.Fatal("old owner overwrote cancellation")
	}
	if err := s.cancelRunning(stale.ID, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	run := s.GetRun(stale.ID)
	if run.Status != ScheduleRunStatusCanceled || run.InputTokens != 30 || run.OutputTokens != 10 || run.CostUSD != .2 || run.DurationMs >= 2000 {
		t.Fatalf("canceled run=%+v", run)
	}
}

// 刷新后的页脚要与直播一致：按主/子代理拆步数与原币种金额，并带回 done 事件的耗时。
func TestStandaloneTurnCostRoleBreakdownAndDurationSurviveReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota.json")
	q := NewAgentQuotaService(nil, nil, nil, path)
	priced := true
	add := func(role, currency string, amount float64, steps int) {
		q.ledger = append(q.ledger, store.AgentUsageLedgerRecord{
			ID: role + currency + string(rune('a'+len(q.ledger))), SessionID: "s1", TurnID: "t1", RoleKind: role,
			CostAmount: amount, CostCurrency: currency, Priced: &priced, StepCount: steps, InputTokens: 100,
		})
	}
	for range 6 {
		add("main", "CNY", 0.191/6, 1)
	}
	add("subagent", "CNY", 0.08, 3)
	add("subagent", "CNY", 0, 1)
	q.RecordTurnDuration("s1", "t1", 48000)
	q.RecordTurnDuration("s1", "t2", 0)

	reloaded := NewAgentQuotaService(nil, nil, nil, path)
	costs, err := reloaded.SessionTurnCosts(context.Background(), "s1")
	if err != nil || len(costs) != 1 {
		t.Fatalf("costs=%+v err=%v", costs, err)
	}
	c := costs[0]
	if c.DurationMs != 48000 || c.UsageBreakdown == nil {
		t.Fatalf("duration or breakdown missing: %+v", c)
	}
	main, sub := c.UsageBreakdown.Main, c.UsageBreakdown.Subagent
	if main.Steps != 6 || main.InputTokens != 600 || math.Abs(main.CostsByCurrency["CNY"]-0.191) > 1e-9 {
		t.Fatalf("main=%+v", main)
	}
	if sub.Steps != 4 || sub.FreeSteps != 1 || sub.PricedSteps != 3 || sub.CostsByCurrency["CNY"] != 0.08 {
		t.Fatalf("subagent=%+v", sub)
	}
	if _, ok := reloaded.durations["s1"]["t2"]; ok {
		t.Fatal("zero duration must not be recorded")
	}
}

func TestTurnCostReadbackBounded(t *testing.T) {
	q := NewAgentQuotaService(nil, nil, nil, "")
	priced := true
	for i := 0; i < store.MaxSessionTurnCosts+2; i++ {
		q.ledger = append(q.ledger, store.AgentUsageLedgerRecord{SessionID: "s", TurnID: string(rune(1000 + i)), Priced: &priced})
	}
	costs, err := q.SessionTurnCosts(context.Background(), "s")
	if err != nil || len(costs) != store.MaxSessionTurnCosts || costs[0].Status != TurnCostStatusFree {
		t.Fatalf("costs=%d err=%v", len(costs), err)
	}
}
