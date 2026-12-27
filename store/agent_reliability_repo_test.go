package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestRedisKeysP3SlotIsolation(t *testing.T) {
	sid := "s-ha-1"
	tid := "turn-1"
	tok := "tok-high-entropy-1"

	// All session turn keys share {<sid>} hash tag
	for _, k := range []string{
		RedisKeyAgentTurnActive(sid),
		RedisKeyAgentTurnMeta(sid),
		RedisKeyAgentTurnStopping(sid),
		RedisKeyAgentTurnLeaseGen(sid),
		RedisKeyAgentTurnReplayCursor(sid, tid),
		RedisKeyAgentTurnLLMToken(sid, tid),
		RedisKeyAgentHostExecApproval(sid, tid, "tu-1"),
		RedisKeyAgentExtMCPApproval(sid, tid, "tu-1"),
		RedisKeyAgentHostExecTier0Session(sid, "u-alice"),
	} {
		if !RedisKeyHasSameHashTag(RedisKeyAgentTurnActive(sid), k) {
			t.Fatalf("expected %q to share {<sid>} hash tag with active key", k)
		}
		if strings.Count(k, "{") != 1 || strings.Count(k, "}") != 1 {
			t.Fatalf("key %q must contain exactly one {hash_tag}", k)
		}
	}

	// Host exec concurrency shares {agent_conc} with user/pool concurrency
	concKey := RedisKeyAgentHostExecConc("u-alice")
	if concKey != "kubea:agent:{agent_conc}:host_exec:u-alice:v1" {
		t.Fatalf("unexpected host exec concurrency key: %q", concKey)
	}
	if !RedisKeyHasSameHashTag(concKey, RedisKeyAgentUserConcurrency("u-alice")) {
		t.Fatalf("expected %q to share {agent_conc} hash tag", concKey)
	}
	if got := RedisKeyAgentHostExecApproval("s{1}", "t{2}", "tu}3"); got != "kubea:agent:turn:{s_1_}:host_exec_approval:t_2_:tu_3:v1" {
		t.Fatalf("brace sanitization failed for host_exec approval key: %q", got)
	}
	if got := RedisKeyAgentExtMCPApproval("s{1}", "t{2}", "tu}3"); got != "kubea:agent:turn:{s_1_}:ext_mcp_approval:t_2_:tu_3:v1" {
		t.Fatalf("brace sanitization failed for ext_mcp approval key: %q", got)
	}
	if !RedisKeyHasSameHashTag(RedisKeyAuditIngestStreamV2, RedisKeyAuditIngestDLQV2) {
		t.Fatalf("audit ingest v2 stream/dlq must share {ingest_v2} hash tag")
	}
	if RedisKeyHasSameHashTag(RedisKeyAuditIngestStreamV2, RedisKeyAuditIngestStream) {
		t.Fatalf("audit ingest v2 stream must isolate hash tag from v1 stream")
	}
	if RedisAuditIngestGroupV2 != "kubea-audit-writers-v2-plat" {
		t.Fatalf("unexpected RedisAuditIngestGroupV2: %q", RedisAuditIngestGroupV2)
	}

	// LLM route key uses isolated {<turnToken>} hash tag (never same slot as {<sid>})
	routeKey := RedisKeyAgentLLMRoute(tok)
	if routeKey != "kubea:agent:llm_route:{tok-high-entropy-1}:v1" {
		t.Fatalf("unexpected route key: %q", routeKey)
	}
	if RedisKeyHasSameHashTag(routeKey, RedisKeyAgentTurnActive(sid)) {
		t.Fatalf("LLM route key %q must NOT share {<sid>} hash tag with turn active key", routeKey)
	}
	if got := RedisKeyAgentLLMRoute("a{b}c"); got != "kubea:agent:llm_route:{a_b_c}:v1" {
		t.Fatalf("brace sanitization failed for LLM route key: %q", got)
	}
}

func TestPostgresAgentReliabilityRepo_TurnStepsIdempotencyConflictAndFencing(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentReliabilityRepo(pg)
	ctx := context.Background()
	now := time.Now().UTC()
	shaA := strings.Repeat("a", 64)
	shaB := strings.Repeat("b", 64)

	stepCols := []string{
		"session_id", "turn_id", "step_id", "sdk_session_id", "owner_user_id",
		"lease_generation", "status", "final_entry_id", "last_entry_seq", "payload_sha256",
		"created_at", "updated_at",
	}

	// 1. Fresh commit succeeds (replayed=false)
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COALESCE(MAX(lease_generation), 0) FROM agent_turn_steps WHERE session_id = $1 AND turn_id = $2")).
		WithArgs("s-1", "t-1").
		WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow(int64(1)))
	mock.ExpectQuery("SELECT session_id, turn_id, step_id").
		WithArgs("s-1", "t-1", "step-1").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("SELECT step_id FROM agent_turn_steps").
		WithArgs("s-1", "t-1").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("INSERT INTO agent_turn_steps").
		WillReturnRows(sqlmock.NewRows(stepCols).AddRow("s-1", "t-1", "step-1", "pi:1", "u-1", int64(2), "committed", "", 5, shaA, now, now))
	mock.ExpectCommit()

	saved, replayed, err := repo.CommitTurnStep(ctx, &AgentTurnStepRecord{
		SessionID: "s-1", TurnID: "t-1", StepID: "step-1", SdkSessionID: "pi:1", OwnerUserID: "u-1",
		LeaseGeneration: 2, Status: "committed", LastEntrySeq: 5, PayloadSHA256: shaA,
	})
	if err != nil || replayed || saved == nil || saved.LeaseGeneration != 2 {
		t.Fatalf("fresh CommitTurnStep = (%+v, replayed=%v, err=%v)", saved, replayed, err)
	}

	// 2. Identical retry succeeds idempotently (replayed=true)
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COALESCE(MAX(lease_generation), 0) FROM agent_turn_steps WHERE session_id = $1 AND turn_id = $2")).
		WithArgs("s-1", "t-1").
		WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow(int64(2)))
	mock.ExpectQuery("SELECT session_id, turn_id, step_id").
		WithArgs("s-1", "t-1", "step-1").
		WillReturnRows(sqlmock.NewRows(stepCols).AddRow("s-1", "t-1", "step-1", "pi:1", "u-1", int64(2), "committed", "", 5, shaA, now, now))
	mock.ExpectCommit()

	saved, replayed, err = repo.CommitTurnStep(ctx, &AgentTurnStepRecord{
		SessionID: "s-1", TurnID: "t-1", StepID: "step-1",
		LeaseGeneration: 2, Status: "committed", LastEntrySeq: 5, PayloadSHA256: shaA,
	})
	if err != nil || !replayed || saved == nil {
		t.Fatalf("idempotent retry CommitTurnStep = (%+v, replayed=%v, err=%v)", saved, replayed, err)
	}

	// 3. Same step_id with different payload digest -> ErrStepPayloadConflict
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COALESCE(MAX(lease_generation), 0) FROM agent_turn_steps WHERE session_id = $1 AND turn_id = $2")).
		WithArgs("s-1", "t-1").
		WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow(int64(2)))
	mock.ExpectQuery("SELECT session_id, turn_id, step_id").
		WithArgs("s-1", "t-1", "step-1").
		WillReturnRows(sqlmock.NewRows(stepCols).AddRow("s-1", "t-1", "step-1", "pi:1", "u-1", int64(2), "committed", "", 5, shaA, now, now))
	mock.ExpectRollback()

	_, _, err = repo.CommitTurnStep(ctx, &AgentTurnStepRecord{
		SessionID: "s-1", TurnID: "t-1", StepID: "step-1",
		LeaseGeneration: 2, Status: "committed", LastEntrySeq: 5, PayloadSHA256: shaB,
	})
	if !errors.Is(err, ErrStepPayloadConflict) {
		t.Fatalf("expected ErrStepPayloadConflict, got %v", err)
	}

	// 4. Stale lease generation -> ErrStaleLeaseGeneration
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COALESCE(MAX(lease_generation), 0) FROM agent_turn_steps WHERE session_id = $1 AND turn_id = $2")).
		WithArgs("s-1", "t-1").
		WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow(int64(3)))
	mock.ExpectRollback()

	_, _, err = repo.CommitTurnStep(ctx, &AgentTurnStepRecord{
		SessionID: "s-1", TurnID: "t-1", StepID: "step-2",
		LeaseGeneration: 2, Status: "committed", LastEntrySeq: 6, PayloadSHA256: shaB,
	})
	if !errors.Is(err, ErrStaleLeaseGeneration) {
		t.Fatalf("expected ErrStaleLeaseGeneration, got %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestPostgresAgentReliabilityRepo_ModelRequestsAndExternalActions(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentReliabilityRepo(pg)
	ctx := context.Background()
	now := time.Now().UTC()

	reqCols := []string{
		"request_id", "session_id", "turn_id", "task_id", "role_kind",
		"provider_id", "model", "status", "usage_json", "created_at", "updated_at",
	}

	// 1. CreateModelRequestIfAbsent: insert new, then duplicate returns created=false
	mock.ExpectExec("INSERT INTO agent_model_requests").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery("SELECT request_id, session_id, turn_id").
		WithArgs("req-1").
		WillReturnRows(sqlmock.NewRows(reqCols).AddRow("req-1", "s-1", "t-1", "task-1", "subagent", "p-1", "m-1", "pending", "{}", now, now))

	mr, created, err := repo.CreateModelRequestIfAbsent(ctx, &AgentModelRequestRecord{
		RequestID: "req-1", SessionID: "s-1", TurnID: "t-1", TaskID: "task-1", RoleKind: "subagent", ProviderID: "p-1", Model: "m-1",
	})
	if err != nil || !created || mr.Status != "pending" {
		t.Fatalf("CreateModelRequestIfAbsent(new) = (%+v, created=%v, err=%v)", mr, created, err)
	}

	// SettleModelRequest: first succeeds (transitioned=true), second is idempotent (transitioned=false)
	mock.ExpectQuery("UPDATE agent_model_requests").
		WithArgs("req-1", "settled", `{"input_tokens":100}`, sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows(reqCols).AddRow("req-1", "s-1", "t-1", "task-1", "subagent", "p-1", "m-1", "settled", `{"input_tokens":100}`, now, now))
	settled, trans, err := repo.SettleModelRequest(ctx, "req-1", "settled", json.RawMessage(`{"input_tokens":100}`))
	if err != nil || !trans || settled.Status != "settled" {
		t.Fatalf("SettleModelRequest(1st) = (%+v, trans=%v, err=%v)", settled, trans, err)
	}

	mock.ExpectQuery("UPDATE agent_model_requests").
		WithArgs("req-1", "settled", `{"input_tokens":100}`, sqlmock.AnyArg()).
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("SELECT request_id, session_id, turn_id").
		WithArgs("req-1").
		WillReturnRows(sqlmock.NewRows(reqCols).AddRow("req-1", "s-1", "t-1", "task-1", "subagent", "p-1", "m-1", "settled", `{"input_tokens":100}`, now, now))
	settled2, trans2, err := repo.SettleModelRequest(ctx, "req-1", "settled", json.RawMessage(`{"input_tokens":100}`))
	if err != nil || trans2 || settled2.Status != "settled" {
		t.Fatalf("SettleModelRequest(2nd) = (%+v, trans=%v, err=%v)", settled2, trans2, err)
	}

	// 2. PrepareExternalAction: dedup on PG 23505 uniq_aea_run_dedup returns existing row with created=false
	actCols := []string{
		"action_id", "session_id", "turn_id", "run_id", "owner_user_id",
		"action_kind", "target_summary", "params_sha256", "approval_ref",
		"status", "receipt_json", "error_msg", "created_at", "updated_at",
	}
	sha := strings.Repeat("c", 64)
	mock.ExpectQuery("INSERT INTO agent_external_actions").
		WillReturnError(&pgconn.PgError{Code: "23505", Message: `duplicate key value violates unique constraint "uniq_aea_run_dedup"`})
	mock.ExpectQuery("SELECT action_id, session_id, turn_id").
		WithArgs("act-2").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("SELECT action_id, session_id, turn_id").
		WithArgs("schedule:sr-1", "send_wecom_notification", "bot-1", sha).
		WillReturnRows(sqlmock.NewRows(actCols).AddRow("act-1", "s-1", "t-1", "schedule:sr-1", "u-1", "send_wecom_notification", "bot-1", sha, "", "unknown", `{}`, "receipt write failed", now, now))

	act, createdAct, err := repo.PrepareExternalAction(ctx, &AgentExternalActionRecord{
		ActionID: "act-2", SessionID: "s-1", TurnID: "t-1", RunID: "schedule:sr-1", OwnerUserID: "u-1",
		ActionKind: "send_wecom_notification", TargetSummary: "bot-1", ParamsSHA256: sha,
	})
	if err != nil || createdAct || act == nil || act.ActionID != "act-1" || act.Status != "unknown" {
		t.Fatalf("PrepareExternalAction(dedup) = (%+v, created=%v, err=%v)", act, createdAct, err)
	}

	// 3. TransitionExternalAction: unknown -> reconciled succeeds; invalid transition returns ErrInvalidActionTransition
	mock.ExpectQuery("UPDATE agent_external_actions").
		WillReturnRows(sqlmock.NewRows(actCols).AddRow("act-1", "s-1", "t-1", "schedule:sr-1", "u-1", "send_wecom_notification", "bot-1", sha, "", "reconciled", `{"verified":true}`, "", now, now))
	recAct, err := repo.TransitionExternalAction(ctx, "act-1", []string{"unknown"}, "reconciled", json.RawMessage(`{"verified":true}`), "")
	if err != nil || recAct.Status != "reconciled" {
		t.Fatalf("TransitionExternalAction(ok) = (%+v, %v)", recAct, err)
	}

	mock.ExpectQuery("UPDATE agent_external_actions").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("SELECT action_id, session_id, turn_id").
		WithArgs("act-1").
		WillReturnRows(sqlmock.NewRows(actCols).AddRow("act-1", "s-1", "t-1", "schedule:sr-1", "u-1", "send_wecom_notification", "bot-1", sha, "", "reconciled", `{"verified":true}`, "", now, now))
	if _, err := repo.TransitionExternalAction(ctx, "act-1", []string{"prepared"}, "executing", nil, ""); !errors.Is(err, ErrInvalidActionTransition) {
		t.Fatalf("expected ErrInvalidActionTransition, got %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestPostgresAgentReliabilityStepRollsBackHistoryOnLeaseChange(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewPostgresAgentReliabilityRepo(NewPostgresStoreFromDB(db, 5*time.Second))
	now := time.Now().UTC()
	digest := strings.Repeat("a", 64)
	cols := []string{"session_id", "turn_id", "step_id", "sdk_session_id", "owner_user_id", "lease_generation", "status", "final_entry_id", "last_entry_seq", "payload_sha256", "created_at", "updated_at"}
	mock.ExpectBegin()
	mock.ExpectExec("SELECT pg_advisory_xact_lock").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT COALESCE").WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow(int64(1)))
	mock.ExpectQuery("SELECT session_id, turn_id, step_id").WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("SELECT step_id FROM agent_turn_steps").WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("INSERT INTO agent_turn_steps").WillReturnRows(sqlmock.NewRows(cols).AddRow("sid", "tid", "s1", "pi:1", "alice", int64(1), "committed", "", 1, digest, now, now))
	mock.ExpectQuery("SELECT id,COALESCE.*FOR UPDATE").WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("SELECT user_id FROM agent_session_entries").WillReturnError(sql.ErrNoRows)
	mock.ExpectExec("INSERT INTO agent_session_entries").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectRollback()
	checks := 0
	_, _, err = repo.CommitTurnStepWithEntries(context.Background(), &AgentTurnStepRecord{
		SessionID: "sid", TurnID: "tid", StepID: "s1", SdkSessionID: "pi:1", OwnerUserID: "alice",
		LeaseGeneration: 1, Status: "committed", LastEntrySeq: 1, PayloadSHA256: digest,
	}, []AgentSessionEntry{{EntryID: "e1", EntryType: "message", Seq: 1, Payload: json.RawMessage(`{"role":"user"}`)}}, func(context.Context) error {
		checks++
		if checks == 2 {
			return ErrStaleLeaseGeneration
		}
		return nil
	})
	if !errors.Is(err, ErrStaleLeaseGeneration) || checks != 2 {
		t.Fatalf("verify calls=%d err=%v", checks, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationAgentReliabilityRepo025(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("KUBEA_TEST_PG_DSN"))
	if dsn == "" {
		t.Skip("KUBEA_TEST_PG_DSN not set")
	}
	ctx := context.Background()
	pg, err := OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatalf("OpenPostgres failed: %v", err)
	}
	defer pg.Close()

	if _, err := RunMigrations(ctx, pg.DB()); err != nil {
		t.Fatalf("RunMigrations 1st pass failed: %v", err)
	}
	if applied2, err := RunMigrations(ctx, pg.DB()); err != nil || len(applied2) != 0 {
		t.Fatalf("RunMigrations 2nd pass must be idempotent: applied=%v err=%v", applied2, err)
	}

	repo := NewPostgresAgentReliabilityRepo(pg)
	suffix := time.Now().UTC().Format("20060102150405.000000000")
	sid := "s-it-025-" + suffix
	tid := "t-it-025-" + suffix
	shaA := strings.Repeat("a", 64)
	shaB := strings.Repeat("b", 64)

	atomic := &AgentTurnStepRecord{SessionID: sid, TurnID: tid + "-atomic", StepID: "s1", SdkSessionID: "pi:atomic-" + suffix,
		OwnerUserID: "alice", LeaseGeneration: 1, Status: "committed", LastEntrySeq: 1, PayloadSHA256: shaA}
	batch := []AgentSessionEntry{{EntryID: "e1", EntryType: "message", Seq: 1, Payload: json.RawMessage(`{"role":"user"}`)}}
	checks := 0
	_, _, err = repo.CommitTurnStepWithEntries(ctx, atomic, batch, func(context.Context) error {
		checks++
		if checks == 2 {
			return ErrStaleLeaseGeneration
		}
		return nil
	})
	if !errors.Is(err, ErrStaleLeaseGeneration) {
		t.Fatalf("expected stale generation, got %v", err)
	}
	history := NewPostgresAgentSessionEntriesRepo(pg)
	if entries, err := history.ListEntries(ctx, atomic.SdkSessionID, "alice"); err != nil || len(entries) != 0 {
		t.Fatalf("rollback history=%v err=%v", entries, err)
	}
	atomic.LeaseGeneration = 2
	for _, retry := range []bool{false, true} {
		if _, replayed, err := repo.CommitTurnStepWithEntries(ctx, atomic, batch, func(context.Context) error { return nil }); err != nil || replayed != retry {
			t.Fatalf("atomic commit replayed=%v err=%v", replayed, err)
		}
	}
	if entries, err := history.ListEntries(ctx, atomic.SdkSessionID, "alice"); err != nil || len(entries) != 1 {
		t.Fatalf("committed history=%v err=%v", entries, err)
	}

	// 1. agent_turn_steps: fresh -> idempotent retry -> conflict -> stale generation -> terminal uniqueness
	s1, rep1, err := repo.CommitTurnStep(ctx, &AgentTurnStepRecord{
		SessionID: sid, TurnID: tid, StepID: "step-1", SdkSessionID: "pi:" + suffix, OwnerUserID: "u-it",
		LeaseGeneration: 2, Status: AgentTurnStepStatusCommitted, LastEntrySeq: 3, PayloadSHA256: shaA,
	})
	if err != nil || rep1 || s1 == nil || s1.LeaseGeneration != 2 {
		t.Fatalf("CommitTurnStep(1) = (%+v, rep=%v, err=%v)", s1, rep1, err)
	}
	_, rep2, err := repo.CommitTurnStep(ctx, &AgentTurnStepRecord{
		SessionID: sid, TurnID: tid, StepID: "step-1", SdkSessionID: "pi:" + suffix, OwnerUserID: "u-it",
		LeaseGeneration: 2, Status: AgentTurnStepStatusCommitted, LastEntrySeq: 3, PayloadSHA256: shaA,
	})
	if err != nil || !rep2 {
		t.Fatalf("CommitTurnStep(retry) = (rep=%v, err=%v)", rep2, err)
	}
	if _, _, err := repo.CommitTurnStep(ctx, &AgentTurnStepRecord{
		SessionID: sid, TurnID: tid, StepID: "step-1",
		LeaseGeneration: 2, Status: AgentTurnStepStatusCommitted, LastEntrySeq: 3, PayloadSHA256: shaB,
	}); !errors.Is(err, ErrStepPayloadConflict) {
		t.Fatalf("expected ErrStepPayloadConflict, got %v", err)
	}
	if _, _, err := repo.CommitTurnStep(ctx, &AgentTurnStepRecord{
		SessionID: sid, TurnID: tid, StepID: "step-2",
		LeaseGeneration: 1, Status: AgentTurnStepStatusCommitted, LastEntrySeq: 4, PayloadSHA256: shaB,
	}); !errors.Is(err, ErrStaleLeaseGeneration) {
		t.Fatalf("expected ErrStaleLeaseGeneration, got %v", err)
	}
	if _, _, err := repo.CommitTurnStep(ctx, &AgentTurnStepRecord{
		SessionID: sid, TurnID: tid, StepID: "step-final",
		LeaseGeneration: 2, Status: AgentTurnStepStatusFinal, FinalEntryID: "e-final", LastEntrySeq: 5, PayloadSHA256: shaB,
	}); err != nil {
		t.Fatalf("CommitTurnStep(final) failed: %v", err)
	}
	if _, _, err := repo.CommitTurnStep(ctx, &AgentTurnStepRecord{
		SessionID: sid, TurnID: tid, StepID: "step-after-final",
		LeaseGeneration: 2, Status: AgentTurnStepStatusCommitted, LastEntrySeq: 6, PayloadSHA256: shaB,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict committing after terminal step, got %v", err)
	}

	// 2. agent_model_requests: dedupe & atomic single settlement
	reqID := "req-it-025-" + suffix
	_, created, err := repo.CreateModelRequestIfAbsent(ctx, &AgentModelRequestRecord{
		RequestID: reqID, SessionID: sid, TurnID: tid, TaskID: "task-1", RoleKind: "subagent", ProviderID: "p-1", Model: "m-1",
	})
	if err != nil || !created {
		t.Fatalf("CreateModelRequestIfAbsent(1) = (created=%v, err=%v)", created, err)
	}
	_, created2, err := repo.CreateModelRequestIfAbsent(ctx, &AgentModelRequestRecord{
		RequestID: reqID, SessionID: sid, TurnID: tid, TaskID: "task-1", RoleKind: "subagent",
	})
	if err != nil || created2 {
		t.Fatalf("CreateModelRequestIfAbsent(dup) = (created=%v, err=%v)", created2, err)
	}
	_, trans1, err := repo.SettleModelRequest(ctx, reqID, AgentModelRequestStatusSettled, json.RawMessage(`{"input_tokens":50}`))
	if err != nil || !trans1 {
		t.Fatalf("SettleModelRequest(1) = (trans=%v, err=%v)", trans1, err)
	}
	_, trans2, err := repo.SettleModelRequest(ctx, reqID, AgentModelRequestStatusSettled, json.RawMessage(`{"input_tokens":50}`))
	if err != nil || trans2 {
		t.Fatalf("SettleModelRequest(2) = (trans=%v, err=%v)", trans2, err)
	}

	// 3. agent_external_actions: partial unique dedup on run_id <> '', state transitions, consumed approval ref
	runID := "schedule:it-" + suffix
	act1, aCreated1, err := repo.PrepareExternalAction(ctx, &AgentExternalActionRecord{
		ActionID: "act-it-1-" + suffix, SessionID: sid, TurnID: tid, RunID: runID, OwnerUserID: "u-it",
		ActionKind: "send_wecom_notification", TargetSummary: "bot-1", ParamsSHA256: shaA, ApprovalRef: "appr-it-" + suffix,
	})
	if err != nil || !aCreated1 || act1.Status != AgentExternalActionStatusPrepared {
		t.Fatalf("PrepareExternalAction(1) = (%+v, created=%v, err=%v)", act1, aCreated1, err)
	}
	// Different action_id but same (run_id, action_kind, target_summary, params_sha256) hits uniq_aea_run_dedup!
	actDup, aCreatedDup, err := repo.PrepareExternalAction(ctx, &AgentExternalActionRecord{
		ActionID: "act-it-2-" + suffix, SessionID: sid, TurnID: tid, RunID: runID, OwnerUserID: "u-it",
		ActionKind: "send_wecom_notification", TargetSummary: "bot-1", ParamsSHA256: shaA,
	})
	if err != nil || aCreatedDup || actDup.ActionID != act1.ActionID {
		t.Fatalf("PrepareExternalAction(run dedup) = (%+v, created=%v, err=%v)", actDup, aCreatedDup, err)
	}
	if _, err := repo.TransitionExternalAction(ctx, act1.ActionID, []string{AgentExternalActionStatusPrepared}, AgentExternalActionStatusExecuting, nil, ""); err != nil {
		t.Fatalf("Transition prepared->executing failed: %v", err)
	}
	if consumed, err := repo.HasConsumedApprovalRef(ctx, "appr-it-"+suffix); err != nil || !consumed {
		t.Fatalf("HasConsumedApprovalRef = (%v, %v), want (true, nil)", consumed, err)
	}
	if _, err := repo.TransitionExternalAction(ctx, act1.ActionID, []string{AgentExternalActionStatusExecuting}, AgentExternalActionStatusUnknown, nil, "receipt write err"); err != nil {
		t.Fatalf("Transition executing->unknown failed: %v", err)
	}
	if _, err := repo.TransitionExternalAction(ctx, act1.ActionID, []string{AgentExternalActionStatusUnknown}, AgentExternalActionStatusReconciled, json.RawMessage(`{"verified":true}`), ""); err != nil {
		t.Fatalf("Transition unknown->reconciled failed: %v", err)
	}
	listed, err := repo.ListExternalActionsBySession(ctx, sid, tid, 20)
	if err != nil || len(listed) != 1 || listed[0].Status != AgentExternalActionStatusReconciled {
		t.Fatalf("ListExternalActionsBySession = (%+v, %v)", listed, err)
	}
}
