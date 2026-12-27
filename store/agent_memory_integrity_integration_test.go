package store

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/google/uuid"
)

// Exercise real row locks, trigger-generated revisions and cascades on a dedicated test database.
func TestIntegrationPostgresMemoryIntegrity(t *testing.T) {
	dsn := os.Getenv("KUBEA_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUBEA_TEST_PG_DSN is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pg, err := OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	if _, err := RunMigrations(ctx, pg.DB()); err != nil {
		t.Fatal(err)
	}
	t.Run("UpgradeFrom032WithExistingRows", func(t *testing.T) {
		tx, err := pg.DB().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		// An isolated schema lets the real upgrade run against pre-034 data twice.
		schema := `"memory_upgrade_` + uuid.NewString() + `"`
		for _, stmt := range []string{
			"CREATE SCHEMA " + schema,
			"SET LOCAL search_path TO " + schema,
			"CREATE TABLE agent_sessions (id varchar(64) PRIMARY KEY)",
			"CREATE TABLE agent_turn_memory_recalls (session_id varchar(64))",
			"CREATE TABLE agent_personal_memory_inbox (id varchar(64))",
			"CREATE TABLE agent_personal_memories (id varchar(64) PRIMARY KEY)",
			"INSERT INTO agent_sessions VALUES ('kept')",
			"INSERT INTO agent_turn_memory_recalls VALUES ('kept'), ('deleted')",
			"INSERT INTO agent_personal_memory_inbox VALUES ('suggestion')",
			"INSERT INTO agent_personal_memories VALUES ('first'), ('second')",
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				t.Fatal(err)
			}
		}
		sqlText, err := embeddedMigrations.ReadFile("migrations/" + memoryIntegrityVersion)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			for _, stmt := range splitSQLStatements(string(sqlText)) {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					t.Fatal(err)
				}
			}
		}
		var valid bool
		err = tx.QueryRowContext(ctx, `SELECT
			(SELECT count(*) = 1 AND min(session_id) = 'kept' FROM agent_turn_memory_recalls)
			AND (SELECT source_kind = 'dream' FROM agent_personal_memory_inbox)
			AND (SELECT count(DISTINCT revision) = 2 AND min(revision) > 0 FROM agent_personal_memories)`).Scan(&valid)
		if err != nil || !valid {
			t.Fatalf("existing records after upgrade: valid=%v err=%v", valid, err)
		}
	})
	uid, sid := "u-"+uuid.NewString(), "s-"+uuid.NewString()
	db := pg.DB()
	if _, err := db.ExecContext(ctx, `INSERT INTO agent_sessions (id,owner_user_id,created_at,updated_at) VALUES ($1,$2,NOW(),NOW())`, sid, uid); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, query := range []string{
			"DELETE FROM agent_sessions WHERE owner_user_id=$1",
			"DELETE FROM agent_personal_memory_inbox WHERE user_id=$1",
			"DELETE FROM agent_personal_memories WHERE user_id=$1",
			"DELETE FROM user_ai_preferences WHERE user_id=$1",
		} {
			if _, err := db.ExecContext(cleanup, query, uid); err != nil {
				t.Error(err)
			}
		}
	}()
	inbox := NewPostgresAgentMemoryInboxRepo(pg)
	mem := NewPostgresAgentMemoryRepo(pg)
	recalls := NewPostgresAgentTurnMemoryRecallRepo(pg)
	t.Run("ConcurrentPreferences", func(t *testing.T) {
		on, off := true, false
		var group sync.WaitGroup
		for _, patch := range []PersonalMemoryPreferencesPatch{{DreamEnabled: &on}, {MemoryAutoWrite: &on}, {PostTurnExtractEnabled: &off}} {
			group.Go(func() {
				if _, err := inbox.PatchUserMemoryPreferences(ctx, uid, patch); err != nil {
					t.Error(err)
				}
			})
		}
		group.Wait()
		prefs, err := inbox.GetUserMemoryPreferences(ctx, uid)
		if err != nil || !prefs.DreamEnabled || !prefs.MemoryAutoWrite || prefs.PostTurnExtractEnabled {
			t.Fatalf("merged preferences = %+v err=%v", prefs, err)
		}
	})

	t.Run("PendingAndAutomatic", func(t *testing.T) {
		proposal := AgentPersonalMemoryInboxRecord{UserID: uid, Title: "Style", Content: "Short reports", SourceKind: MemorySourceKindAutoExtract, SourceSessionID: sid}
		if ok, err := inbox.ProposeInboxItem(ctx, &proposal); err != nil || !ok {
			t.Fatalf("proposal=%t err=%v", ok, err)
		}
		var group sync.WaitGroup
		group.Go(func() {
			_, promoted, err := inbox.DecideInboxItem(ctx, uid, proposal.ID, "accept", proposal.Revision)
			if err != nil || promoted == nil || promoted.SourceKind != MemorySourceKindAutoExtract {
				t.Errorf("missing promoted origin, err=%v", err)
			}
		})
		group.Go(func() {
			saved, err := inbox.WriteExtractedMemory(ctx, uid, sid, AgentPersonalMemoryRecord{Title: proposal.Title, Content: proposal.Content})
			if err != nil || saved != nil {
				t.Errorf("duplicate automatic write, err=%v", err)
			}
		})
		group.Wait()
		list, err := mem.ListPersonalMemories(ctx, uid, "")
		if err != nil || len(list) != 1 || list[0].SourceKind != MemorySourceKindAutoExtract {
			t.Fatalf("count=%d err=%v", len(list), err)
		}
	})

	write := func(title, turn string) MemoryUndoRequest {
		t.Helper()
		row, err := inbox.WriteExtractedMemory(ctx, uid, sid, AgentPersonalMemoryRecord{Title: title, Content: "Future responses"})
		if err != nil || row == nil || row.Operation != MemoryOperationCreate || row.Revision < 1 {
			t.Fatalf("creation failed: %v", err)
		}
		if err := recalls.AppendTurnSaved(ctx, sid, turn, uid, TurnMemorySavedItem{ID: row.ID, Destination: "memory", Revision: row.Revision, Operation: row.Operation}); err != nil {
			t.Fatal(err)
		}
		return MemoryUndoRequest{SessionID: sid, TurnID: turn, ID: row.ID, ExpectedRevision: row.Revision}
	}
	stale := write("Language", "t-old")
	updated, err := inbox.WriteExtractedMemory(ctx, uid, sid, AgentPersonalMemoryRecord{ID: stale.ID, Title: "Language", Content: "Updated response preferences"})
	if err != nil || updated == nil || updated.Operation != MemoryOperationUpdate || updated.Revision <= stale.ExpectedRevision {
		t.Fatalf("revision did not advance: %v", err)
	}
	if err := recalls.UndoTurnMemory(ctx, uid, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale undo err=%v", err)
	}
	if row, err := mem.GetPersonalMemory(ctx, uid, stale.ID); err != nil || row.Content != updated.Content {
		t.Fatalf("update lost: %v", err)
	}
	created := write("Format", "t-new")
	current, err := recalls.CurrentSavedRevisions(ctx, uid, []string{stale.ID, created.ID}, nil)
	if err != nil || current.Personal[stale.ID] != updated.Revision || current.Personal[created.ID] != created.ExpectedRevision {
		t.Fatalf("invalid revision snapshot: %+v err=%v", current, err)
	}
	if err := recalls.UndoTurnMemory(ctx, uid, created); err != nil {
		t.Fatal(err)
	}
	if row, err := inbox.WriteExtractedMemory(ctx, uid, sid, AgentPersonalMemoryRecord{Title: "Format", Content: "Future responses"}); err != nil || row != nil {
		t.Fatalf("undone item returned: %v", err)
	}
	if rows, err := recalls.ListSessionTurnRecalls(ctx, sid); err != nil || len(rows) != 2 || rows["t-new"] == nil || len(rows["t-new"].Saved) != 0 {
		t.Fatalf("unexpected undo history: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM agent_sessions WHERE id=$1`, sid); err != nil {
		t.Fatal(err)
	}
	if rows, err := recalls.ListSessionTurnRecalls(ctx, sid); err != nil || len(rows) != 0 {
		t.Fatalf("orphaned provenance: %v", err)
	}
	if _, err := inbox.WriteExtractedMemory(ctx, uid, sid, AgentPersonalMemoryRecord{Title: "Late", Content: "Late write"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("late write err=%v", err)
	}
}
