package store

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yunzck8s/KubeZhiwei/config"
)

// 真实 PG 上覆盖跨连接争用、序列触发器、回滚、旧行保护和删除清理。
func TestIntegrationMemoryV4Personal(t *testing.T) {
	dsn := os.Getenv("KUBEA_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUBEA_TEST_PG_DSN is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	pg, err := OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	db := pg.DB()
	if _, err := RunMigrations(ctx, db); err != nil {
		t.Fatal(err)
	}
	uid, sid := "u-"+uuid.NewString(), "s-"+uuid.NewString()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, query := range []string{
			"DELETE FROM agent_sessions WHERE owner_user_id=$1",
			"DELETE FROM agent_personal_memories WHERE user_id=$1",
			"DELETE FROM agent_personal_memory_inbox WHERE user_id=$1",
			"DELETE FROM agent_personal_memory_tombstones WHERE user_id=$1",
			"DELETE FROM agent_memory_operations WHERE user_id=$1",
			"DELETE FROM user_ai_preferences WHERE user_id=$1",
		} {
			if _, err := db.ExecContext(cleanup, query, uid); err != nil {
				t.Error(err)
			}
		}
	}()
	if _, err := db.ExecContext(ctx, `INSERT INTO agent_sessions(id,owner_user_id,created_at,updated_at) VALUES($1,$2,NOW(),NOW())`, sid, uid); err != nil {
		t.Fatal(err)
	}
	repo := NewPostgresAgentMemoryRepo(pg)
	item := AgentPersonalMemoryInboxRecord{UserID: uid, Title: "Reports", Content: "Prefer short reports"}
	if ok, err := NewPostgresAgentMemoryInboxRepo(pg).ProposeInboxItem(ctx, &item); err != nil || !ok {
		t.Fatalf("seed pending: %t %v", ok, err)
	}
	if _, err := repo.MutatePersonalMemory(ctx, uid, PersonalMemoryMutation{ActorKind: "auto_extract", Action: "create", OperationID: "pending", SessionID: sid, TurnID: "candidate", Record: AgentPersonalMemoryRecord{Kind: "note", Title: item.Title, Content: item.Content, EntityKey: "preference/reports"}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("pending promoted automatically: %v", err)
	}
	m := PersonalMemoryMutation{ActorKind: "auto_extract", Action: "create", OperationID: "initial", SessionID: sid, TurnID: "first", PolicyRevision: 1, PreferenceRevision: 1,
		Record: AgentPersonalMemoryRecord{Kind: "note", Title: "service alias", Content: "first value", ClusterScope: "c1", NamespaceScope: "dev", EntityKey: "orders/alias", Tags: []string{"order"}}}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := NewPostgresAgentMemoryRepo(pg).MutatePersonalMemory(ctx, uid, m); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	rows, err := repo.ListPersonalMemoriesV4(ctx, uid, "note", "active")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	first := rows[0]
	apply := func(m PersonalMemoryMutation) *AgentPersonalMemoryRecord {
		t.Helper()
		item, err := repo.MutatePersonalMemory(ctx, uid, m)
		if err != nil {
			t.Fatalf("%s: %v", m.Action, err)
		}
		return item
	}
	m.ActorKind, m.Action, m.OperationID, m.Record.ID, m.ExpectedRevision, m.Record.Content = "agent_tool", "correct", "edit", first.ID, first.Revision, "second value"
	updated := apply(m)
	if updated.Revision <= first.Revision || updated.Operation != "correct" {
		t.Fatalf("wrong update %+v", updated)
	}
	m.OperationID = "late"
	if _, err := repo.MutatePersonalMemory(ctx, uid, m); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale edit: %v", err)
	}
	history, err := repo.ListPersonalMemoryRevisions(ctx, uid, first.ID, 0, 50)
	if err != nil || len(history) != 2 || history[0].Revision != updated.Revision || history[0].Before.Content != first.Content {
		t.Fatalf("history=%+v err=%v", history, err)
	}
	undo := PersonalMemoryMutation{ActorKind: "user", Action: "undo", SessionID: sid, TurnID: "first", Record: AgentPersonalMemoryRecord{ID: first.ID}, ExpectedRevision: updated.Revision}
	previous := apply(undo)
	if previous.Content != first.Content || previous.Revision <= updated.Revision {
		t.Fatalf("undo: %+v", previous)
	}
	m.Action, m.ExpectedRevision, m.OperationID = "invalidate", previous.Revision, "invalidate"
	invalid := apply(m)
	if invalid.Status != PersonalMemoryInvalidated || PersonalMemoryUsable(*invalid, time.Now()) {
		t.Fatalf("invalidation: %+v", invalid)
	}
	m.Action, m.Record.ID, m.ExpectedRevision, m.OperationID = "create", "", 0, "repeat"
	if _, err := repo.MutatePersonalMemory(ctx, uid, m); !errors.Is(err, ErrConflict) {
		t.Fatalf("revived inactive entry: %v", err)
	}
	recalls := NewPostgresAgentTurnMemoryRecallRepo(pg)
	if err := recalls.UpsertTurnRecalls(ctx, sid, "first", uid, []TurnMemoryRecallItem{{ID: first.ID, Layer: "personal", Title: first.Title}, {ID: "shared", Layer: "experience"}}); err != nil {
		t.Fatal(err)
	}
	if err := recalls.AppendTurnSaved(ctx, sid, "first", uid, TurnMemorySavedItem{ID: first.ID, Destination: "memory", Content: first.Content}); err != nil {
		t.Fatal(err)
	}
	apply(PersonalMemoryMutation{ActorKind: "user", Action: "delete", Record: AgentPersonalMemoryRecord{ID: first.ID}, ExpectedRevision: invalid.Revision})
	events, err := recalls.ListSessionTurnRecalls(ctx, sid)
	if err != nil || events["first"] == nil || len(events["first"].Saved) != 0 || len(events["first"].Recalls) != 1 || events["first"].Recalls[0].ID != "shared" {
		t.Fatalf("bad cleanup: %+v %v", events, err)
	}
	if _, err := repo.MutatePersonalMemory(ctx, uid, m); !errors.Is(err, ErrConflict) {
		t.Fatalf("revived deleted entry: %v", err)
	}
	old := AgentPersonalMemoryRecord{UserID: uid, Title: "legacy", Content: "old value"}
	if err := repo.UpsertPersonalMemory(ctx, &old); err != nil {
		t.Fatal(err)
	}
	legacy, err := repo.GetPersonalMemoryV4(ctx, uid, old.ID)
	if err != nil || !legacy.UserEdited {
		t.Fatalf("legacy protection: %+v %v", legacy, err)
	}
	legacy.Content = "new value"
	changed := apply(PersonalMemoryMutation{ActorKind: "user", Action: "user_edit", Record: *legacy, ExpectedRevision: legacy.Revision})
	history, err = repo.ListPersonalMemoryRevisions(ctx, uid, old.ID, changed.Revision, 50)
	if err != nil || len(history) != 1 || history[0].Op != "baseline" || history[0].Revision != old.Revision {
		t.Fatalf("legacy baseline: %+v, %v", history, err)
	}
	// 同一次旧投递的精确重复。源会话、归属、前值和同组版本应持久化。
	for _, id := range []string{"first-" + uid, "second-" + uid} {
		if _, err := db.ExecContext(ctx, `INSERT INTO agent_personal_memories
		(id,user_id,kind,title,content,source_kind,user_edited,source_session_id,source_turn_id,created_at,updated_at)
		VALUES($1,$2,'note','duplicate','same content','auto_extract',FALSE,$3,'turn',NOW(),NOW())`, id, uid, sid); err != nil {
			t.Fatal(err)
		}
	}
	notes, err := repo.ListPersonalMemoriesV4(ctx, uid, "note", "hygiene")
	if err != nil || len(notes) != 2 {
		t.Fatalf("automatic notes: %+v %v", notes, err)
	}
	group := PersonalMemoryMutation{PreferenceRevision: 1}
	group.SetHygieneGroup(notes)
	merged := apply(group)
	if merged.ID != "first-"+uid || merged.Status != PersonalMemoryActive {
		t.Fatalf("survivor: %+v", merged)
	}
	archived, err := repo.GetPersonalMemoryV4(ctx, uid, "second-"+uid)
	if err != nil || archived.Status != PersonalMemoryArchived {
		t.Fatalf("archived: %+v %v", archived, err)
	}
	restore := PersonalMemoryMutation{ActorKind: "user", Action: "restore", ExpectedRevision: archived.Revision, Record: *archived}
	restored := apply(restore)
	survivor, err := repo.GetPersonalMemoryV4(ctx, uid, merged.ID)
	if err != nil || survivor.Revision <= merged.Revision || !survivor.UserEdited || restored.Status != PersonalMemoryActive || !restored.UserEdited {
		t.Fatalf("restored: %+v %+v %v", survivor, restored, err)
	}
	expired := apply(PersonalMemoryMutation{ActorKind: "auto_extract", Action: "create", Record: AgentPersonalMemoryRecord{Kind: "note", EntityKey: "expired/test", Content: "old note"}})
	if _, err := db.ExecContext(ctx, `UPDATE agent_personal_memories SET created_at=NOW()-INTERVAL '91 days' WHERE id=$1`, expired.ID); err != nil {
		t.Fatal(err)
	}
	if hidden, err := repo.ListPersonalMemoriesV4(ctx, uid, "note", "inactive"); err != nil || len(hidden) != 1 || hidden[0].ID != expired.ID || hidden[0].Status != "active" {
		t.Fatalf("inactive TTL: %+v %v", hidden, err)
	}
	if saved, err := recalls.CurrentSavedRevisions(ctx, uid, []string{expired.ID, survivor.ID}, nil); err != nil || saved.Personal[expired.ID] != 0 || saved.Personal[survivor.ID] != survivor.Revision {
		t.Fatalf("replay expiry: %+v %v", saved, err)
	}

	manual := PersonalMemoryMutation{Action: "create", ActorKind: "user", OperationID: "manual-format", Record: AgentPersonalMemoryRecord{Kind: "instruction", Title: "报告格式", Content: "报告统一使用纯文本"}}
	apply(manual)
	manual.ActorKind, manual.OperationID, manual.Record.EntityKey, manual.Record.Content = "auto_extract", "delayed", "workflow/format", "以后报告的默认格式是表格。"
	if _, err := repo.MutatePersonalMemory(ctx, uid, manual); !errors.Is(err, ErrConflict) {
		t.Fatalf("manual entry missed: %v", err)
	}
	manual.OperationID, manual.Record.Title = "another", "演练版式"
	apply(manual)
	manual.OperationID, manual.Record.EntityKey, manual.Record.Content = "parallel", "workflow/report", "以后报告的默认格式是图片。"
	if _, err := repo.MutatePersonalMemory(ctx, uid, manual); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate assignment: %v", err)
	}
}
