package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// TestIntegrationMemoryV4UpgradeFrom033 keeps both connections in an isolated schema.
// Only the operator classes of an already installed pg_trgm extension come from public.
func TestIntegrationMemoryV4UpgradeFrom033(t *testing.T) {
	dsn := os.Getenv("KUBEA_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUBEA_TEST_PG_DSN is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test DSN")
	}
	schema := fmt.Sprintf("test_memory_v4_%d", time.Now().UnixNano())
	cfg.RuntimeParams["search_path"] = schema + ", public"
	open := func() *PostgresStore {
		db := stdlib.OpenDB(*cfg)
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		return NewPostgresStoreFromDB(db, 10*time.Second)
	}
	a := open()
	defer a.Close()
	db := a.DB()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE SCHEMA " + schema)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := db.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	seedMemory034(t, ctx, db, schema)
	combos := []struct {
		uid            string
		write, extract bool
	}{
		{"off-off", false, false}, {"off-on", false, true}, {"on-off", true, false}, {"on-on", true, true},
	}
	for _, u := range combos {
		exec(`INSERT INTO user_ai_preferences(user_id,dream_enabled,memory_auto_write,post_turn_extract_enabled,updated_at)
   VALUES($1,TRUE,$2,$3,NOW())`, u.uid, u.write, u.extract)
	}
	const uid = "on-on"
	exec(`INSERT INTO agent_personal_memories(id,user_id,title,content,created_at,updated_at)
  VALUES('legacy',$1,'accepted','legacy content',NOW(),NOW())`, uid)
	exec(`INSERT INTO agent_personal_memories(id,user_id,source_kind,title,content,created_at,updated_at,expires_at)
	VALUES ('legacy-auto','legacy-auto','auto_extract','first','old note','2020-01-01','2020-01-01',NULL),
	('legacy-expired','legacy-auto','auto_extract','second','early expiry','2020-01-01','2020-01-01','2020-03-01')`)
	var legacyRev int64
	if err := db.QueryRowContext(ctx, "SELECT revision FROM agent_personal_memories WHERE id='legacy-auto'").Scan(&legacyRev); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO agent_sessions(id,owner_user_id,created_at,updated_at)VALUES('source',$1,NOW(),NOW())`, uid)
	exec(`INSERT INTO agent_turn_memory_recalls(session_id,turn_id,user_id)VALUES('source','old-turn',$1)`, uid)
	proposal := func(title, body, status string) {
		t.Helper()
		exec(`INSERT INTO agent_personal_memory_inbox(id,user_id,title,content,status,content_hash) VALUES($1,$2,$1,$3,$4,$5)`, title, uid, body, status, ComputeMemoryContentHash(title, body))
	}
	proposal("accepted", "legacy content", "accepted")
	proposal("pending", "undecided", "pending")
	proposal("rejected", "removed", "rejected")
	versions, err := RunMigrations(ctx, db)
	if err != nil || !slices.Equal(versions, []string{memoryV4Version}) {
		t.Fatalf("upgrade: %v %v", versions, err)
	}
	b := open()
	defer b.Close()
	if more, err := RunMigrations(ctx, b.DB()); err != nil || len(more) != 0 {
		t.Fatalf("migration replay: %v %v", more, err)
	}
	ia, ib := NewPostgresAgentMemoryInboxRepo(a), NewPostgresAgentMemoryInboxRepo(b)
	ma, mb := NewPostgresAgentMemoryRepo(a), NewPostgresAgentMemoryRepo(b)
	assert := func(query string, args ...any) {
		t.Helper()
		var ok bool
		if err := b.DB().QueryRowContext(ctx, query, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("check failed %s: %v", query, err)
		}
	}
	assert(`SELECT current_schema()=$1 AND (SELECT mode='compat' FROM agent_memory_rollout WHERE singleton)`, schema)
	assert(`SELECT count(*)=1 AND min(content_hash::text)=$1 FROM agent_personal_memory_tombstones`, ComputeMemoryContentHash("rejected", "removed"))
	assert(`SELECT count(*)=1 FROM agent_personal_memories WHERE user_id=$1`, uid)
	assert(`SELECT count(*)=1 FROM agent_personal_memory_inbox WHERE status='pending' AND content='undecided'`)
	assert(`SELECT memory_disabled AND NOT allow_consolidation FROM agent_turn_memory_recalls WHERE session_id='source'`)
	var switched time.Time
	if err := db.QueryRowContext(ctx, "SELECT applied_at FROM schema_migrations WHERE version=$1", memoryV4Version).Scan(&switched); err != nil {
		t.Fatal(err)
	}
	legacyActive, err := ma.ListPersonalMemoriesV4(ctx, "legacy-auto", "note", "active")
	if err != nil || len(legacyActive) != 1 || legacyActive[0].ID != "legacy-auto" || legacyActive[0].Revision != legacyRev || legacyActive[0].LastVerifiedAt != "" || !legacyActive[0].UserEdited {
		t.Fatalf("legacy protection: %+v %v", legacyActive, err)
	}
	if deadline, err := time.Parse(time.RFC3339Nano, legacyActive[0].ExpiresAt); err != nil || !switched.Add(90*24*time.Hour).Equal(deadline) {
		t.Fatalf("switch deadline: %+v %v", legacyActive, err)
	}
	if inactive, err := mb.ListPersonalMemoriesV4(ctx, "legacy-auto", "note", "inactive"); err != nil || len(inactive) != 1 || inactive[0].ID != "legacy-expired" {
		t.Fatalf("earlier cutoff: %+v %v", inactive, err)
	}
	for _, u := range combos {
		p, err := ia.GetUserMemoryPreferences(ctx, u.uid)
		if err != nil || p.AutoMemoryEnabled != (u.write && u.extract) || p.HygieneEnabled || p.Revision != 1 || !p.DreamEnabled {
			t.Fatalf("%s: %+v %v", u.uid, p, err)
		}
	}
	if p, err := ib.GetUserMemoryPreferences(ctx, "new"); err != nil || p.AutoMemoryEnabled || p.HygieneEnabled {
		t.Fatalf("missing preference: %+v %v", p, err)
	}

	// A pre-upgrade binary may outlive the migration. Old fields can turn off
	// consent but can no longer opt anyone in, even after a V4 settings edit.
	exec(`UPDATE user_ai_preferences SET memory_auto_write=TRUE WHERE user_id='off-on'`)
	assert(`SELECT NOT auto_memory_enabled AND memory_revision=2 FROM user_ai_preferences WHERE user_id='off-on'`)
	enable := true

	for _, patch := range []PersonalMemoryPreferencesPatch{{AutoMemoryEnabled: &enable, ExpectedRevision: 1}, {HygieneEnabled: &enable, ExpectedRevision: 1}} {
		if _, err := ia.PatchUserMemoryPreferences(ctx, "off-off", patch); !errors.Is(err, ErrConflict) {
			t.Fatalf("compat allowed enabling: %v", err)
		}
	}
	assert(`SELECT NOT memory_auto_write AND NOT post_turn_extract_enabled AND memory_revision=1 FROM user_ai_preferences WHERE user_id='off-off'`)
	disable := false
	if _, err := ia.PatchUserMemoryPreferences(ctx, "on-off", PersonalMemoryPreferencesPatch{AutoMemoryEnabled: &disable, ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	assert(`SELECT NOT memory_auto_write AND NOT auto_memory_enabled AND memory_revision=2 FROM user_ai_preferences WHERE user_id='on-off'`)
	exec(`INSERT INTO user_ai_preferences(user_id,memory_auto_write,post_turn_extract_enabled,updated_at) VALUES ('late-user',TRUE,TRUE,NOW())`)
	assert(`SELECT NOT auto_memory_enabled FROM user_ai_preferences WHERE user_id='late-user'`)
	initial, err := ma.GetPersonalMemoryV4(ctx, uid, "legacy")
	if err != nil || !initial.UserEdited || initial.Revision == 0 {
		t.Fatalf("legacy protection: %+v %v", initial, err)
	}
	// The 034 writer knows nothing about the extra columns. Its UPDATE must still fence a stale V4 edit.
	exec(`UPDATE agent_personal_memories SET content='034 writer',updated_at=NOW() WHERE id='legacy'`)
	proposal("late-rejection", "removed late", "rejected")
	current, err := mb.GetPersonalMemoryV4(ctx, uid, "legacy")
	if err != nil || current.Revision <= initial.Revision {
		t.Fatalf("legacy update fence: %+v %v", current, err)
	}
	auto := PersonalMemoryMutation{ActorKind: MemorySourceKindAutoExtract, Action: "create", OperationID: "auto", SessionID: "source", TurnID: "fresh", PolicyRevision: 1, PreferenceRevision: 1,
		Record: AgentPersonalMemoryRecord{Kind: "note", Title: "Reports", Content: "brief", EntityKey: "preference/reports"}}
	reject := func(m PersonalMemoryMutation) {
		t.Helper()
		if _, err := mb.MutatePersonalMemory(ctx, uid, m); !errors.Is(err, ErrConflict) {
			t.Fatalf("expected blocked %s/%s, got %v", m.Action, m.OperationID, err)
		}
	}
	reject(auto)
	exec(`UPDATE agent_memory_rollout SET mode='active' WHERE singleton AND mode='compat'`)
	assert(`SELECT mode='active' FROM agent_memory_rollout WHERE singleton`)
	if _, err := ia.PatchUserMemoryPreferences(ctx, "off-on", PersonalMemoryPreferencesPatch{AutoMemoryEnabled: &enable, ExpectedRevision: 2}); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE user_ai_preferences SET post_turn_extract_enabled=FALSE WHERE user_id='off-on'`)
	assert(`SELECT NOT auto_memory_enabled AND memory_revision=4 FROM user_ai_preferences WHERE user_id='off-on'`)
	reject(PersonalMemoryMutation{ActorKind: "user", Action: "user_edit", Record: *initial, ExpectedRevision: initial.Revision})
	for _, pair := range [][2]string{{"pending", "undecided"}, {"rejected", "removed"}, {"late-rejection", "removed late"}} {
		pending := auto
		pending.Record.Title, pending.Record.Content, pending.OperationID = pair[0], pair[1], pair[0]
		reject(pending)
	}
	// Both upgraded replicas start from the same revision. Exactly one update may commit.
	start := make(chan struct{})
	results := make(chan error, 2)
	for index, repo := range []*PostgresAgentMemoryRepo{ma, mb} {
		go func() {
			<-start
			rec := *current
			rec.Content = fmt.Sprintf("manual-%d", index)
			_, err := repo.MutatePersonalMemory(ctx, uid, PersonalMemoryMutation{ActorKind: "user", Action: "user_edit", Record: rec, ExpectedRevision: rec.Revision, OperationID: rec.Content})
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, ErrConflict) {
		t.Fatalf("CAS winners: %v %v", first, second)
	}
	created, err := ma.MutatePersonalMemory(ctx, uid, auto)
	if err != nil {
		t.Fatal(err)
	}
	invalidate := auto
	invalidate.Action, invalidate.OperationID, invalidate.Record.ID, invalidate.ExpectedRevision = "invalidate", "inactive", created.ID, created.Revision
	inactive, err := mb.MutatePersonalMemory(ctx, uid, invalidate)
	if err != nil || inactive.Status != PersonalMemoryInvalidated {
		t.Fatalf("invalidate: %+v %v", inactive, err)
	}
	// A compatible rollback freezes automatic writers without hiding revisions or reviving data.
	exec(`UPDATE agent_memory_rollout SET mode='paused' WHERE singleton`)
	blocked := auto
	blocked.OperationID, blocked.Record.EntityKey = "while-paused", "preference/other"
	reject(blocked)
	if visible, err := ma.ListPersonalMemoriesV4(ctx, uid, "", "active"); err != nil || len(visible) != 1 || visible[0].ID != "legacy" {
		t.Fatalf("paused visibility: %+v %v", visible, err)
	}
	if history, err := mb.ListPersonalMemoryRevisions(ctx, uid, created.ID, 0, 10); err != nil || len(history) != 2 || history[0].Before.Revision != created.Revision {
		t.Fatalf("history after pause: %+v %v", history, err)
	}
	enabled := true
	pref, err := ia.PatchUserMemoryPreferences(ctx, uid, PersonalMemoryPreferencesPatch{HygieneEnabled: &enabled, ExpectedRevision: 1})
	if err != nil || pref.Revision != 2 || !pref.HygieneEnabled || !pref.AutoMemoryEnabled {
		t.Fatalf("retained settings: %+v %v", pref, err)
	}
	if _, err := ib.PatchUserMemoryPreferences(ctx, uid, PersonalMemoryPreferencesPatch{HygieneEnabled: &enabled, ExpectedRevision: 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale preferences accepted: %v", err)
	}
	exec(`UPDATE agent_memory_rollout SET mode='active' WHERE singleton`)
	reject(blocked) // Pre-pause tasks cannot bypass a changed preference revision.
	blocked.PreferenceRevision = pref.Revision
	if _, err := ma.MutatePersonalMemory(ctx, uid, blocked); err != nil {
		t.Fatalf("resumed write: %v", err)
	}
	assert(`SELECT status='invalidated' AND valid_to IS NOT NULL FROM agent_personal_memories WHERE id=$1`, created.ID)
	assert(`SELECT count(*)=1 FROM agent_personal_memory_tombstones`)
	assert(`SELECT status='pending' AND revision=1 FROM agent_personal_memory_inbox WHERE id='pending'`)
}

func seedMemory034(t *testing.T, ctx context.Context, db *sql.DB, schema string) {
	t.Helper()
	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var current string
	if err := tx.QueryRowContext(ctx, "SELECT current_schema()").Scan(&current); err != nil || current != schema {
		t.Fatalf("unexpected test schema %q %v", current, err)
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", advisoryLockKey(migrationLockName)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE schema_migrations(version VARCHAR(64) PRIMARY KEY,checksum CHAR(64) NOT NULL,applied_at TIMESTAMPTZ(3) NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, m := range migs {
		if m.Version > memoryIntegrityVersion {
			break
		}
		for _, stmt := range splitSQLStatements(m.SQL) {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("seed %s: %v", m.Version, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,checksum,applied_at)VALUES($1,$2,NOW())`, m.Version, m.Checksum); err != nil {
			t.Fatal(err)
		}
	}
	var ready bool
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*)=34 FROM schema_migrations) AND to_regclass($1||'.agent_personal_memories') IS NOT NULL`, schema).Scan(&ready); err != nil || !ready {
		t.Fatalf("incomplete 034 seed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
