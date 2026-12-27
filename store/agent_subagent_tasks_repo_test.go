package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/yunzck8s/KubeZhiwei/config"
)

func TestIntegrationEvidenceReviewPG18(t *testing.T) {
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
	repo := NewPostgresAgentSubagentTasksRepo(pg)
	sid := "review-" + time.Now().UTC().Format("20060102150405.000000000")
	for i, verdict := range []string{"revise", "pass"} {
		rec := &AgentEvidenceReviewRecord{
			ReviewID: sid + verdict, SessionID: sid, TurnID: "cmd", OwnerUserID: "user",
			TargetKind: "manual_review", ContentSHA256: strings.Repeat("a", 64), Verdict: verdict,
			EvidenceRefsJSON: json.RawMessage(`["tool-1"]`),
		}
		got, err := repo.CreateEvidenceReview(ctx, rec)
		if err != nil || got.Revision != int64(i+1) {
			t.Fatalf("review %d: got %+v, err=%v", i+1, got, err)
		}
	}
	last, err := repo.GetLatestEvidenceReview(ctx, sid, "cmd", "manual_review")
	if err != nil || last.Verdict != "pass" || last.Revision != 2 || string(last.EvidenceRefsJSON) != `["tool-1"]` {
		t.Fatalf("latest: %+v, err=%v", last, err)
	}
}

func TestPostgresAgentSubagentTasksRepoSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentSubagentTasksRepo(pg)
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)

	// 1. UpsertSubagentTask succeeds and returns persisted row
	mock.ExpectQuery("INSERT INTO agent_subagent_tasks .* AND agent_subagent_tasks.status NOT IN .*'completed', 'failed', 'cancelled'").
		WithArgs("task-1", "s-1", "t-1", "", "u-alice", "k8s-inspector",
			`[]`, "running", `["art_1"]`, `{"input_tokens":120}`, "k8s-summary", "", now, now).
		WillReturnRows(sqlmock.NewRows([]string{
			"task_id", "session_id", "turn_id", "parent_task_id", "owner_user_id", "subagent_type",
			"depends_on_json", "status", "evidence_refs_json", "usage_json", "artifact_key", "error_msg",
			"created_at", "updated_at",
		}).AddRow("task-1", "s-1", "t-1", "", "u-alice", "k8s-inspector",
			`[]`, "running", `["art_1"]`, `{"input_tokens":120}`, "k8s-summary", "", now, now))

	saved, err := repo.UpsertSubagentTask(ctx, &AgentSubagentTaskRecord{
		TaskID: "task-1", SessionID: "s-1", TurnID: "t-1", OwnerUserID: "u-alice",
		SubagentType: "k8s-inspector", Status: "running",
		EvidenceRefsJSON: json.RawMessage(`["art_1"]`),
		UsageJSON:        json.RawMessage(`{"input_tokens":120}`),
		ArtifactKey:      "k8s-summary", CreatedAt: now, UpdatedAt: now,
	})
	if err != nil || saved.TaskID != "task-1" || saved.Status != "running" {
		t.Fatalf("UpsertSubagentTask = (%+v, %v)", saved, err)
	}

	// 2. Conflicting ownership on same task_id returns ErrConflict
	mock.ExpectQuery("INSERT INTO agent_subagent_tasks").
		WillReturnRows(sqlmock.NewRows([]string{
			"task_id", "session_id", "turn_id", "parent_task_id", "owner_user_id", "subagent_type",
			"depends_on_json", "status", "evidence_refs_json", "usage_json", "artifact_key", "error_msg",
			"created_at", "updated_at",
		}))
	if _, err := repo.UpsertSubagentTask(ctx, &AgentSubagentTaskRecord{
		TaskID: "task-1", SessionID: "s-other", TurnID: "t-1", OwnerUserID: "u-bob",
		SubagentType: "k8s-inspector", Status: "running", CreatedAt: now, UpdatedAt: now,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on mismatched ownership, got %v", err)
	}

	// 3. ListSubagentTasksBySession returns non-nil empty slice when none
	mock.ExpectQuery("SELECT task_id, session_id, turn_id.*FROM agent_subagent_tasks").
		WithArgs("s-empty", 100).
		WillReturnRows(sqlmock.NewRows([]string{
			"task_id", "session_id", "turn_id", "parent_task_id", "owner_user_id", "subagent_type",
			"depends_on_json", "status", "evidence_refs_json", "usage_json", "artifact_key", "error_msg",
			"created_at", "updated_at",
		}))
	empty, err := repo.ListSubagentTasksBySession(ctx, "s-empty", "", 0)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("ListSubagentTasksBySession empty = (%#v, %v)", empty, err)
	}

	// 4. CreateEvidenceReview and GetLatestEvidenceReview trim CHAR(64) sha256
	sha := strings.Repeat("b", 64)
	mock.ExpectQuery("INSERT INTO agent_evidence_reviews").
		WithArgs("rev-1", "s-1", "t-1", "u-alice", "wecom_notification", sha, "pass", `[]`, `["art_1"]`, now).
		WillReturnRows(sqlmock.NewRows([]string{
			"review_id", "session_id", "turn_id", "owner_user_id", "target_kind",
			"content_sha256", "verdict", "findings_json", "evidence_refs_json", "revision", "created_at",
		}).AddRow("rev-1", "s-1", "t-1", "u-alice", "wecom_notification", sha, "pass", `[]`, `["art_1"]`, int64(1), now))

	rev, err := repo.CreateEvidenceReview(ctx, &AgentEvidenceReviewRecord{
		ReviewID: "rev-1", SessionID: "s-1", TurnID: "t-1", OwnerUserID: "u-alice",
		TargetKind: "wecom_notification", ContentSHA256: sha, Verdict: "pass",
		EvidenceRefsJSON: json.RawMessage(`["art_1"]`), CreatedAt: now,
	})
	if err != nil || rev.Revision != 1 || rev.Verdict != "pass" || rev.ContentSHA256 != sha {
		t.Fatalf("CreateEvidenceReview = (%+v, %v)", rev, err)
	}

	mock.ExpectQuery("SELECT review_id, session_id, turn_id.*FROM agent_evidence_reviews.*ORDER BY revision DESC, created_at DESC, review_id DESC.*LIMIT 1").
		WithArgs("s-1", "t-1", "wecom_notification").
		WillReturnRows(sqlmock.NewRows([]string{
			"review_id", "session_id", "turn_id", "owner_user_id", "target_kind",
			"content_sha256", "verdict", "findings_json", "evidence_refs_json", "revision", "created_at",
		}).AddRow("rev-1", "s-1", "t-1", "u-alice", "wecom_notification", sha+"   ", "pass", `[]`, `["art_1"]`, int64(1), now))
	latest, err := repo.GetLatestEvidenceReview(ctx, "s-1", "t-1", "wecom_notification")
	if err != nil || latest.ContentSHA256 != sha {
		t.Fatalf("GetLatestEvidenceReview = (%+v, %v)", latest, err)
	}

	// 5. GetSubagentTask returns ErrNotFound when missing
	mock.ExpectQuery("SELECT task_id, session_id, turn_id.*FROM agent_subagent_tasks.*WHERE task_id = \\$1").
		WithArgs("missing").
		WillReturnRows(sqlmock.NewRows([]string{
			"task_id", "session_id", "turn_id", "parent_task_id", "owner_user_id", "subagent_type",
			"depends_on_json", "status", "evidence_refs_json", "usage_json", "artifact_key", "error_msg",
			"created_at", "updated_at",
		}))
	if _, err := repo.GetSubagentTask(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}
