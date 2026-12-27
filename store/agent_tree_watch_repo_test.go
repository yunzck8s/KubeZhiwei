package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/yunzck8s/KubeZhiwei/config"
)

func TestMigrations026And027DDL(t *testing.T) {
	files := []struct {
		name     string
		required []string
	}{
		{
			name: "026_agent_session_tree_and_checkpoints.sql",
			required: []string{
				"ALTER TABLE agent_sessions",
				"active_leaf_entry_id VARCHAR(128)",
				"branch_revision BIGINT NOT NULL DEFAULT 1",
				"branched BOOLEAN NOT NULL DEFAULT FALSE",
				"CREATE TABLE IF NOT EXISTS agent_workspace_checkpoints",
				"checkpoint_id VARCHAR(64) PRIMARY KEY",
				"manifest_json JSONB NOT NULL DEFAULT '[]'::jsonb",
				"skipped_json  JSONB NOT NULL DEFAULT '[]'::jsonb",
				"total_bytes   BIGINT NOT NULL DEFAULT 0",
				"TIMESTAMPTZ(3)",
				"CREATE INDEX IF NOT EXISTS",
			},
		},
		{
			name: "027_agent_session_watches.sql",
			required: []string{
				"CREATE TABLE IF NOT EXISTS agent_session_watches",
				"watch_id         VARCHAR(64) PRIMARY KEY",
				"interval_sec     INT NOT NULL DEFAULT 120",
				"max_rounds       INT NOT NULL DEFAULT 5",
				"completed_rounds INT NOT NULL DEFAULT 0",
				"max_cost_usd     DOUBLE PRECISION NOT NULL DEFAULT 0",
				"spent_cost_usd   DOUBLE PRECISION NOT NULL DEFAULT 0",
				"status           VARCHAR(32) NOT NULL DEFAULT 'active'",
				"CREATE TABLE IF NOT EXISTS agent_session_watch_rounds",
				"PRIMARY KEY (watch_id, round_no)",
				"TIMESTAMPTZ(3)",
				"CREATE INDEX IF NOT EXISTS",
			},
		},
	}

	forbidden := []string{"CONCURRENTLY", "AUTO_INCREMENT", "utf8mb4", "DATETIME("}
	for _, tc := range files {
		raw, err := os.ReadFile(filepath.Join("migrations", tc.name))
		if err != nil {
			t.Fatalf("read migration %s failed: %v", tc.name, err)
		}
		sqlText := string(raw)
		upper := strings.ToUpper(sqlText)
		for _, bad := range forbidden {
			if strings.Contains(upper, strings.ToUpper(bad)) {
				t.Errorf("migration %s contains forbidden token %q", tc.name, bad)
			}
		}
		for _, req := range tc.required {
			if !strings.Contains(sqlText, req) {
				t.Errorf("migration %s missing required DDL fragment %q", tc.name, req)
			}
		}
	}
}

func TestAgentTreeWatchReposSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	treeRepo := NewPostgresAgentSessionTreeRepo(pg)
	watchRepo := NewPostgresAgentWatchRepo(pg)
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)

	// 1. Branch CAS success + conflict
	mock.ExpectQuery("SELECT id, COALESCE\\(active_leaf_entry_id, ''\\), branch_revision, branched").
		WithArgs("s-1").
		WillReturnRows(sqlmock.NewRows([]string{"id", "active_leaf_entry_id", "branch_revision", "branched"}).
			AddRow("s-1", "e-1", int64(1), false))
	st, err := treeRepo.GetSessionBranchState(ctx, "s-1")
	if err != nil || st.ActiveLeafEntryID != "e-1" || st.BranchRevision != 1 || st.Branched {
		t.Fatalf("GetSessionBranchState = (%+v, %v)", st, err)
	}

	mock.ExpectBegin()
	mock.ExpectQuery("UPDATE agent_sessions").
		WithArgs("e-2", "s-1", int64(1), "e-1").
		WillReturnRows(sqlmock.NewRows([]string{"id", "active_leaf_entry_id", "branch_revision", "branched"}).
			AddRow("s-1", "e-2", int64(2), true))
	mock.ExpectCommit()
	updated, err := treeRepo.SwitchSessionBranchCAS(ctx, "s-1", "e-1", 1, "e-2")
	if err != nil || updated.ActiveLeafEntryID != "e-2" || updated.BranchRevision != 2 || !updated.Branched {
		t.Fatalf("SwitchSessionBranchCAS = (%+v, %v)", updated, err)
	}

	mock.ExpectBegin()
	mock.ExpectQuery("UPDATE agent_sessions").
		WithArgs("e-3", "s-1", int64(1), "e-1").
		WillReturnRows(sqlmock.NewRows([]string{"id", "active_leaf_entry_id", "branch_revision", "branched"}))
	mock.ExpectRollback()
	if _, err := treeRepo.SwitchSessionBranchCAS(ctx, "s-1", "e-1", 1, "e-3"); !errors.Is(err, ErrBranchConflict) {
		t.Fatalf("expected ErrBranchConflict, got %v", err)
	}

	// 2. Checkpoint create + prune
	mock.ExpectQuery("INSERT INTO agent_workspace_checkpoints").
		WithArgs("ck-1", "s-1", "u-alice", "e-2", "write", false, `[{"path":"a.yaml","sha256":"abc","size_bytes":100}]`, `[]`, int64(100), now).
		WillReturnRows(sqlmock.NewRows([]string{
			"checkpoint_id", "session_id", "owner_user_id", "entry_id", "source_tool",
			"partial", "manifest_json", "skipped_json", "total_bytes", "created_at",
		}).AddRow("ck-1", "s-1", "u-alice", "e-2", "write", false, `[{"path":"a.yaml","sha256":"abc","size_bytes":100}]`, `[]`, int64(100), now))
	ck, err := treeRepo.CreateCheckpoint(ctx, &AgentWorkspaceCheckpointRecord{
		CheckpointID: "ck-1", SessionID: "s-1", OwnerUserID: "u-alice", EntryID: "e-2", SourceTool: "write",
		ManifestJSON: json.RawMessage(`[{"path":"a.yaml","sha256":"abc","size_bytes":100}]`),
		TotalBytes:   100, CreatedAt: now,
	})
	if err != nil || ck.CheckpointID != "ck-1" {
		t.Fatalf("CreateCheckpoint = (%+v, %v)", ck, err)
	}

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT checkpoint_id, total_bytes").
		WithArgs("s-1").
		WillReturnRows(sqlmock.NewRows([]string{"checkpoint_id", "total_bytes"}).
			AddRow("ck-3", int64(150)).
			AddRow("ck-2", int64(150)).
			AddRow("ck-1", int64(100)))
	mock.ExpectExec("DELETE FROM agent_workspace_checkpoints").
		WithArgs("s-1", "ck-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	evicted, err := treeRepo.PruneCheckpoints(ctx, "s-1", 2, 1000)
	if err != nil || len(evicted) != 1 || evicted[0] != "ck-1" {
		t.Fatalf("PruneCheckpoints = (%v, %v)", evicted, err)
	}

	// 3. Watch create, unique round claim, finish, advance, idempotent cancel
	exp := now.Add(30 * time.Minute)
	nextRun := now.Add(2 * time.Minute)
	mock.ExpectQuery("INSERT INTO agent_session_watches").
		WithArgs("wt-1", "s-1", "u-alice", "c1", "check pods", 120, 5, 0, 1.5, 0.0, "all ready", WatchStatusActive, exp, nextRun, "", now, now).
		WillReturnRows(sqlmock.NewRows([]string{
			"watch_id", "session_id", "owner_user_id", "cluster", "prompt",
			"interval_sec", "max_rounds", "completed_rounds", "max_cost_usd", "spent_cost_usd",
			"stop_condition", "status", "expires_at", "next_run_at", "stop_reason", "created_at", "updated_at",
		}).AddRow("wt-1", "s-1", "u-alice", "c1", "check pods", 120, 5, 0, 1.5, 0.0, "all ready", WatchStatusActive, exp, nextRun, "", now, now))
	w, err := watchRepo.CreateWatch(ctx, &AgentSessionWatchRecord{
		WatchID: "wt-1", SessionID: "s-1", OwnerUserID: "u-alice", Cluster: "c1", Prompt: "check pods",
		IntervalSec: 120, MaxRounds: 5, MaxCostUSD: 1.5, StopCondition: "all ready",
		Status: WatchStatusActive, ExpiresAt: exp, NextRunAt: nextRun, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil || w.WatchID != "wt-1" {
		t.Fatalf("CreateWatch = (%+v, %v)", w, err)
	}

	mock.ExpectExec("INSERT INTO agent_session_watch_rounds").
		WithArgs("wt-1", 1, "pod-a", WatchRoundRunning, nextRun, nextRun, nextRun.Add(-WatchRoundLeaseTTL)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	claimed, err := watchRepo.ClaimWatchRound(ctx, "wt-1", 1, "pod-a", nextRun, nextRun)
	if err != nil || !claimed {
		t.Fatalf("ClaimWatchRound first = (%v, %v)", claimed, err)
	}

	mock.ExpectExec("INSERT INTO agent_session_watch_rounds").
		WithArgs("wt-1", 1, "pod-b", WatchRoundRunning, nextRun, nextRun, nextRun.Add(-WatchRoundLeaseTTL)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	claimed2, err := watchRepo.ClaimWatchRound(ctx, "wt-1", 1, "pod-b", nextRun, nextRun)
	if err != nil || claimed2 {
		t.Fatalf("ClaimWatchRound duplicate = (%v, %v), want false", claimed2, err)
	}

	settlement := WatchRoundSettlement{WatchID: "wt-1", RoundNo: 1, LeaseOwner: "pod-a", RoundStatus: WatchRoundCompleted, Summary: "ok", CostUSD: 0.12, FinishedAt: nextRun.Add(time.Second), NextRunAt: nextRun.Add(2 * time.Minute), NextStatus: WatchStatusActive}
	for _, affected := range []int64{1, 0} {
		mock.ExpectExec("WITH locked AS .* FOR UPDATE.*UPDATE agent_session_watch_rounds.*lease_owner=.*AND status='running'.*UPDATE agent_session_watches").
			WithArgs("wt-1", 1, "pod-a", WatchRoundCompleted, "ok", 0.12, settlement.FinishedAt, 1, settlement.NextRunAt, WatchStatusActive, "").
			WillReturnResult(sqlmock.NewResult(0, affected))
		err := watchRepo.SettleWatchRound(ctx, settlement)
		if (affected == 1 && err != nil) || (affected == 0 && err != ErrConflict) {
			t.Fatalf("settle affected=%d: %v", affected, err)
		}
	}

	mock.ExpectQuery("UPDATE agent_session_watches").
		WithArgs(1, 0.12, nextRun.Add(2*time.Minute), WatchStatusActive, "", nextRun.Add(time.Second), "wt-1").
		WillReturnRows(sqlmock.NewRows([]string{
			"watch_id", "session_id", "owner_user_id", "cluster", "prompt",
			"interval_sec", "max_rounds", "completed_rounds", "max_cost_usd", "spent_cost_usd",
			"stop_condition", "status", "expires_at", "next_run_at", "stop_reason", "created_at", "updated_at",
		}).AddRow("wt-1", "s-1", "u-alice", "c1", "check pods", 120, 5, 1, 1.5, 0.12, "all ready", WatchStatusActive, exp, nextRun.Add(2*time.Minute), "", now, nextRun.Add(time.Second)))
	adv, err := watchRepo.AdvanceWatchAfterRound(ctx, "wt-1", 1, 0.12, nextRun.Add(2*time.Minute), WatchStatusActive, "", nextRun.Add(time.Second))
	if err != nil || adv.CompletedRounds != 1 || adv.SpentCostUSD != 0.12 {
		t.Fatalf("AdvanceWatchAfterRound = (%+v, %v)", adv, err)
	}

	mock.ExpectQuery("UPDATE agent_session_watches").
		WithArgs("cancelled_by_user", nextRun.Add(2*time.Second), "wt-1", "u-alice").
		WillReturnRows(sqlmock.NewRows([]string{
			"watch_id", "session_id", "owner_user_id", "cluster", "prompt",
			"interval_sec", "max_rounds", "completed_rounds", "max_cost_usd", "spent_cost_usd",
			"stop_condition", "status", "expires_at", "next_run_at", "stop_reason", "created_at", "updated_at",
		}).AddRow("wt-1", "s-1", "u-alice", "c1", "check pods", 120, 5, 1, 1.5, 0.12, "all ready", WatchStatusCancelled, exp, nextRun.Add(2*time.Minute), "cancelled_by_user", now, nextRun.Add(2*time.Second)))
	cancelled, err := watchRepo.CancelWatch(ctx, "wt-1", "u-alice", "cancelled_by_user", nextRun.Add(2*time.Second))
	if err != nil || cancelled.Status != WatchStatusCancelled {
		t.Fatalf("CancelWatch = (%+v, %v)", cancelled, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestIntegrationWatchLeaseRecoveryAndSettlement(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("KUBEA_TEST_PG_DSN"))
	if dsn == "" {
		t.Skip("KUBEA_TEST_PG_DSN not set")
	}
	ctx := t.Context()
	pg, err := OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	if _, err := RunMigrations(ctx, pg.DB()); err != nil {
		t.Fatal(err)
	}
	repo := NewPostgresAgentWatchRepo(pg)
	now := time.Now().UTC().Truncate(time.Millisecond)
	id := "watch-test-" + now.Format("20060102150405.000000000")
	rec, err := repo.CreateWatch(ctx, &AgentSessionWatchRecord{WatchID: id, SessionID: "s", OwnerUserID: "alice", Prompt: "check", IntervalSec: 30, MaxRounds: 5, Status: WatchStatusActive, ExpiresAt: now.Add(time.Hour), NextRunAt: now, CreatedAt: now.Add(-30 * time.Second), UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, stmt := range []string{"DELETE FROM agent_session_watch_rounds WHERE watch_id=$1", "DELETE FROM agent_session_watches WHERE watch_id=$1"} {
			if _, err := pg.DB().ExecContext(ctx, stmt, id); err != nil {
				t.Error(err)
			}
		}
	}()
	claim := func(owner string, at time.Time, want bool) {
		t.Helper()
		got, err := repo.ClaimWatchRound(ctx, id, 1, owner, rec.NextRunAt, at)
		if err != nil || got != want {
			t.Fatalf("claim %s = %v, %v", owner, got, err)
		}
	}
	claim("old", now, true)
	claim("new", now.Add(time.Second), false)
	at := now.Add(WatchRoundLeaseTTL)
	claim("new", at, true)
	result := WatchRoundSettlement{WatchID: id, RoundNo: 1, LeaseOwner: "old", RoundStatus: WatchRoundCompleted, CostUSD: 0.42, FinishedAt: at, NextRunAt: at.Add(time.Minute), NextStatus: WatchStatusActive}
	if err := repo.SettleWatchRound(ctx, result); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale settlement: %v", err)
	}
	if _, err := repo.CancelWatch(ctx, id, "alice", "cancel", at); err != nil {
		t.Fatal(err)
	}
	result.LeaseOwner = "new"
	if err := repo.SettleWatchRound(ctx, result); err != nil {
		t.Fatal(err)
	}
	if err := repo.SettleWatchRound(ctx, result); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate settlement: %v", err)
	}
	w, err := repo.GetWatch(ctx, id)
	if err != nil || w.Status != WatchStatusCancelled || w.SpentCostUSD != 0.42 || w.CompletedRounds != 1 {
		t.Fatalf("watch %+v err %v", w, err)
	}
	rounds, err := repo.ListWatchRounds(ctx, id, 5)
	if err != nil || len(rounds) != 1 || rounds[0].Status != WatchRoundCompleted || rounds[0].LeaseOwner != "new" {
		t.Fatalf("rounds %+v err %v", rounds, err)
	}
}
