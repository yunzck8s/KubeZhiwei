package store

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
)

// TestIntegrationTurnCostRecovery 使用独立 schema，真实验证最旧 100 行失效后的恢复与迟到取消。
func TestIntegrationTurnCostRecovery(t *testing.T) {
	dsn := os.Getenv("KUBEA_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUBEA_TEST_PG_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pg, err := OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	db := pg.DB()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	schema := fmt.Sprintf("test_turn_cost_%d", time.Now().UnixNano())
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	// pg_trgm is database-wide. Migration 023 needs its public operator class
	// while all test tables and the migration ledger stay in the private schema.
	if _, err := db.ExecContext(ctx, "SET search_path TO "+schema+", public"); err != nil {
		t.Fatal(err)
	}
	if _, err := RunMigrations(ctx, db); err != nil {
		t.Fatal(err)
	}
	var isolated bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass($1||'.agent_usage_pending_reconciliations') IS NOT NULL`, schema).Scan(&isolated); err != nil || !isolated {
		t.Fatalf("test migration did not create isolated tables: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO agent_usage_pending_reconciliations(target_kind,target_id,turn_id,ledger_id,input_tokens,created_at)
		 SELECT 'session','missing-'||i,'old','led-'||i,1,NOW()-interval '1 hour' FROM generate_series(1,100) i`); err != nil {
		t.Fatal(err)
	}
	agent := NewPostgresAgentRepo(pg, nil)
	quota := NewPostgresAgentQuotaRepo(pg)
	const sid = "my-session"
	const tid = "task-turn"
	now := time.Now().UTC()
	if err := agent.CreateScheduleRun(ctx, &AgentScheduleRunRecord{
		ID: "run", ScheduleID: "sched", Status: "running", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// Simulate a cancellation issued before the worker applies the pending ledger.
	stale, err := agent.GetScheduleRun(ctx, "run")
	if err != nil || stale == nil || stale.CostUSD != 0 {
		t.Fatalf("stale run=%+v err=%v", stale, err)
	}
	priced := true
	if ok, err := quota.InsertUsageLedgerWithOutboxTx(ctx, &AgentUsageLedgerRecord{
		ID: "ledger", ProviderID: "p", TurnID: tid, SessionID: sid,
		CostAmount: 0.25, CostCurrency: "USD", Priced: &priced, InputTokens: 12,
	}, []AgentUsageReconcileTarget{{Kind: AgentUsageTargetScheduleRun, ID: "run"}}, 12, 0, 0.25); err != nil || !ok {
		t.Fatalf("insert=%v err=%v", ok, err)
	}
	if err := quota.MarkPendingTurnCost(ctx, sid, tid, 1, false); err != nil {
		t.Fatal(err)
	}
	assertCost := func(incomplete bool) {
		t.Helper()
		items, err := NewPostgresAgentQuotaRepo(pg).ListSessionTurnCosts(ctx, sid)
		if err != nil || len(items) != 1 || items[0].TurnID != tid || items[0].TotalUSD != 0.25 ||
			items[0].CostVersion != 1 || items[0].Incomplete != incomplete || items[0].Unpriced {
			t.Fatalf("cost=%+v err=%v want incomplete=%v", items, err, incomplete)
		}
	}
	assertCost(true)
	if applied, failed, err := agent.SweepPendingUsageReconciliations(ctx, 100); err != nil || failed != 100 || applied != 0 {
		t.Fatalf("first sweep applied=%d failed=%d err=%v", applied, failed, err)
	}
	if applied, failed, err := agent.SweepPendingUsageReconciliations(ctx, 1); err != nil || failed != 0 || applied != 1 {
		t.Fatalf("second sweep applied=%d failed=%d err=%v", applied, failed, err)
	}
	assertCost(false)
	if err := agent.CancelRunningSchedule(ctx, stale.ID, now.Add(time.Second), "cancel"); err != nil {
		t.Fatal(err)
	}
	stale.Status = "succeeded"
	if err := agent.UpdateScheduleRunPreservingUsage(ctx, stale); err == nil {
		t.Fatal("stale owner must not overwrite cancellation")
	}
	if err := agent.CancelRunningSchedule(ctx, stale.ID, now.Add(2*time.Second), "again"); err != nil {
		t.Fatal(err)
	}
	run, err := agent.GetScheduleRun(ctx, "run")
	if err != nil || run == nil || run.CostUSD != 0.25 || run.InputTokens != 12 || run.Status != "canceled" || run.Error != "cancel" {
		t.Fatalf("run=%+v err=%v", run, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO agent_sessions(id,created_at,updated_at) VALUES ('missing-1',NOW(),NOW())`); err != nil {
		t.Fatal(err)
	}
	if applied, _, err := agent.SweepPendingUsageReconciliations(ctx, 100); err != nil || applied != 1 {
		t.Fatalf("recreated target did not recover, applied=%d err=%v", applied, err)
	}
}
