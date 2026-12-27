package store

import (
	"database/sql"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestUndoTurnMemoryPostgresTransaction(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewPostgresAgentTurnMemoryRecallRepo(NewPostgresStoreFromDB(db, 5*time.Second))
	ctx := t.Context()
	req := MemoryUndoRequest{SessionID: "s", TurnID: "t", ID: "pm", ExpectedRevision: 4}
	hash := ComputeMemoryContentHash("时区", "东八区")
	const saved = `[{"destination":"inbox","inbox_id":"pending"},{"destination":"memory","id":"pm","operation":"create","revision":4}]`
	loadTurn := func(raw string) {
		mock.ExpectBegin()
		q := mock.ExpectQuery(regexp.QuoteMeta("SELECT saved_json FROM agent_turn_memory_recalls WHERE session_id = $1 AND turn_id = $2 AND user_id = $3 FOR UPDATE")).WithArgs("s", "t", "alice")
		if raw == "" {
			q.WillReturnError(sql.ErrNoRows)
		} else {
			q.WillReturnRows(sqlmock.NewRows([]string{"saved_json"}).AddRow(raw))
		}
	}
	loadVersion := func(revision int64) {
		loadTurn(saved)
		mock.ExpectQuery(regexp.QuoteMeta("SELECT title, content_hash, revision FROM agent_personal_memories WHERE user_id = $1 AND id = $2")).
			WithArgs("alice", "pm").WillReturnRows(sqlmock.NewRows([]string{"title", "content_hash", "revision"}).AddRow("时区", hash, revision))
	}
	deleteVersion := func(rows int64) {
		loadVersion(req.ExpectedRevision)
		expectMemoryHashLock(mock, "alice", hash)
		mock.ExpectExec(regexp.QuoteMeta("DELETE FROM agent_personal_memories WHERE user_id = $1 AND id = $2 AND revision = $3")).
			WithArgs("alice", "pm", req.ExpectedRevision).WillReturnResult(sqlmock.NewResult(0, rows))
	}
	checkUndo := func(want error) {
		t.Helper()
		if err := repo.UndoTurnMemory(ctx, "alice", req); !errors.Is(err, want) {
			t.Fatalf("undo: %v, want %v", err, want)
		}
	}
	loadTurn("")
	mock.ExpectRollback()
	checkUndo(ErrNotFound)
	for _, raw := range []string{
		`[{"destination":"memory","id":"pm","revision":4}]`,
		`[{"destination":"memory","id":"pm","operation":"update","revision":4}]`,
		`[{"destination":"inbox","id":"pm","operation":"create","revision":4}]`,
		`[{"destination":"memory","id":"pm","operation":"create","revision":3}]`,
	} {
		loadTurn(raw)
		mock.ExpectRollback()
		checkUndo(ErrConflict)
	}
	loadVersion(5)
	mock.ExpectRollback()
	checkUndo(ErrConflict)
	// 等待哈希锁期间，正式项被其他节点更新。
	deleteVersion(0)
	mock.ExpectRollback()
	checkUndo(ErrConflict)
	suppress := func() *sqlmock.ExpectedExec {
		deleteVersion(1)
		return mock.ExpectExec("INSERT INTO agent_personal_memory_inbox .* 'rejected'").
			WithArgs(sqlmock.AnyArg(), "alice", "时区", hash, sqlmock.AnyArg())
	}
	failed := errors.New("write failed")
	suppress().WillReturnError(failed)
	mock.ExpectRollback()
	checkUndo(failed)
	removeEvent := func() *sqlmock.ExpectedExec {
		suppress().WillReturnResult(sqlmock.NewResult(1, 1))
		return mock.ExpectExec(regexp.QuoteMeta("UPDATE agent_turn_memory_recalls SET saved_json = saved_json - $4::integer, updated_at = NOW() WHERE session_id = $1 AND turn_id = $2 AND user_id = $3")).
			WithArgs("s", "t", "alice", 1)
	}
	removeEvent().WillReturnError(failed)
	mock.ExpectRollback()
	checkUndo(failed)
	removeEvent().WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	checkUndo(nil)
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryHistoryPostgresCurrentRevisions(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentTurnMemoryRecallRepo(pg)
	ctx := t.Context()
	mock.ExpectQuery("SELECT false, id, revision, cluster_scope, namespace_scope FROM agent_personal_memories WHERE user_id = .* UNION ALL SELECT true, id, revision, '', '' FROM agent_personal_memory_inbox WHERE user_id = .* AND status = 'pending'").
		WithArgs("alice", `["same"]`, `["same","processed"]`).
		WillReturnRows(sqlmock.NewRows([]string{"is_inbox", "id", "revision", "cluster_scope", "namespace_scope"}).AddRow(false, "same", 42, "prod", "apps").AddRow(true, "same", 2, "", ""))
	got, err := repo.CurrentSavedRevisions(ctx, "alice", []string{"same"}, []string{"same", "processed"})
	if err != nil || got.Personal["same"] != 42 || got.Pending["same"] != 2 || len(got.Pending) != 1 || got.Scopes["same"] != (SavedMemoryScope{Cluster: "prod", Namespace: "apps"}) {
		t.Fatalf("unexpected saved revisions: %+v %v", got, err)
	}
	for _, appendSaved := range []bool{false, true} {
		mock.ExpectExec("INSERT INTO agent_turn_memory_recalls .* WHERE agent_turn_memory_recalls.user_id = EXCLUDED.user_id").
			WithArgs("s", "t", "bob", sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 0))
		if appendSaved {
			err = repo.AppendTurnSaved(ctx, "s", "t", "bob", TurnMemorySavedItem{ID: "x"})
		} else {
			err = repo.UpsertTurnRecalls(ctx, "s", "t", "bob", nil)
		}
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("owner mismatch: %v", err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryHistoryPostgresWriteOperation(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewPostgresAgentMemoryRepo(NewPostgresStoreFromDB(db, 5*time.Second))
	rec := AgentPersonalMemoryRecord{ID: "pm", UserID: "alice", Title: "时区", Content: "东八区"}
	now := time.Now().UTC()
	for i, op := range []string{MemoryOperationCreate, MemoryOperationUpdate} {
		mock.ExpectBegin()
		expectMemoryHashLock(mock, "alice", ComputeMemoryContentHash(rec.Title, rec.Content))
		mock.ExpectQuery("INSERT INTO agent_personal_memories .* RETURNING .* revision, OLD.id IS NULL").
			WillReturnRows(sqlmock.NewRows([]string{"last_referenced_at", "expires_at", "confidence", "source_kind", "created_at", "updated_at", "revision", "created"}).
				AddRow(nil, nil, 1, MemorySourceKindAgentTool, now, now, i+7, i == 0))
		mock.ExpectCommit()
		if err := repo.UpsertPersonalMemory(t.Context(), &rec); err != nil || rec.Operation != op || rec.Revision != int64(i+7) {
			t.Fatalf("upsert %s: %+v %v", op, rec, err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
