package store

import (
	"database/sql"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func expectMemoryHashLock(mock sqlmock.Sqlmock, uid, hash string) {
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).
		WithArgs(advisoryLockKey("agent_memory:" + uid + ":" + hash)).
		WillReturnResult(sqlmock.NewResult(0, 1))
}

func TestInboxRepoExtractionGuards(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewPostgresAgentMemoryInboxRepo(NewPostgresStoreFromDB(db, 5*time.Second))
	ctx := t.Context()
	record := AgentPersonalMemoryRecord{Title: "标题", Content: "内容", Confidence: 0.9}
	hash := ComputeMemoryContentHash(record.Title, record.Content)
	proposal := AgentPersonalMemoryInboxRecord{
		UserID: "u", SourceSessionID: "s", SourceKind: MemorySourceKindAutoExtract,
		Title: record.Title, Content: record.Content,
	}
	expectSession := func(found bool) {
		mock.ExpectBegin()
		rows := sqlmock.NewRows([]string{"id"})
		if found {
			rows.AddRow("s")
		}
		mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM agent_sessions WHERE id = $1 AND owner_user_id = $2 FOR KEY SHARE")).
			WithArgs("s", "u").WillReturnRows(rows)
	}
	expectSession(false)
	mock.ExpectRollback()
	if got, err := repo.WriteExtractedMemory(ctx, "u", "s", record); !errors.Is(err, ErrNotFound) || got != nil {
		t.Fatalf("missing session must block auto write: %+v %v", got, err)
	}
	expectSession(false)
	mock.ExpectRollback()
	if ok, err := repo.ProposeInboxItem(ctx, &proposal); !errors.Is(err, ErrNotFound) || ok {
		t.Fatalf("missing session must block proposal: %v %v", ok, err)
	}

	expectSession(true)
	expectMemoryHashLock(mock, "u", hash)
	mock.ExpectExec("INSERT INTO agent_personal_memory_inbox .*source_kind.* WHERE NOT EXISTS .* FROM agent_personal_memories "+
		regexp.QuoteMeta("WHERE user_id = $2::varchar AND content_hash = $7::char(64)) AND NOT EXISTS (SELECT 1 FROM agent_personal_memory_tombstones WHERE user_id = $2::varchar AND cluster_scope='' AND namespace_scope='' AND content_hash = $7::char(64)) ON CONFLICT (user_id, content_hash) DO NOTHING")).
		WithArgs(proposal.ID, "u", "note", "标题", "内容", "[]", hash, "s", MemorySourceKindAutoExtract, 0.7, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if ok, err := repo.ProposeInboxItem(ctx, &proposal); err != nil || !ok {
		t.Fatalf("proposal failed: %v %v", ok, err)
	}
	expectAuto := func(blocked bool) {
		expectSession(true)
		expectMemoryHashLock(mock, "u", hash)
		mock.ExpectQuery(regexp.QuoteMeta(`SELECT EXISTS (SELECT 1 FROM agent_personal_memory_inbox WHERE user_id = $1 AND content_hash = $2)
			OR EXISTS (SELECT 1 FROM agent_personal_memory_tombstones WHERE user_id=$1 AND cluster_scope='' AND namespace_scope='' AND content_hash=$2)
			OR EXISTS (SELECT 1 FROM agent_personal_memories WHERE user_id = $1 AND content_hash = $2)`)).
			WithArgs("u", hash).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(blocked))
	}
	expectAuto(true)
	mock.ExpectRollback()
	if got, err := repo.WriteExtractedMemory(ctx, "u", "s", record); err != nil || got != nil {
		t.Fatalf("pending item must skip auto write: %+v %v", got, err)
	}
	expectAuto(false)
	record.ID = "gone"
	mock.ExpectQuery("UPDATE agent_personal_memories SET .* WHERE id=.+ AND user_id=").
		WithArgs("gone", "u", "note", "标题", "内容", "[]", nil, nil, 0.9, MemorySourceKindAutoExtract, sqlmock.AnyArg()).
		WillReturnError(sql.ErrNoRows)
	mock.ExpectRollback()
	if got, err := repo.WriteExtractedMemory(ctx, "u", "s", record); !errors.Is(err, ErrNotFound) || got != nil {
		t.Fatalf("missing update target must not be recreated: %+v %v", got, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
