package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func v4PersonalFixture() store.PersonalMemoryMutation {
	return store.PersonalMemoryMutation{Action: "create", ActorKind: "auto_extract", OperationID: "create", Record: store.AgentPersonalMemoryRecord{Kind: "note", Title: "支付别名", Content: "alias-v1", Tags: []string{"api"}, ClusterScope: "blue", NamespaceScope: "orders", EntityKey: "service/order-api/alias", Confidence: .95}}
}

func TestPersonalV4AtomicHistoryAndForget(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "mem.json")
	svc := NewAgentMemoryV2Service(nil, nil, path)
	apply := func(m store.PersonalMemoryMutation) *store.AgentPersonalMemoryRecord {
		t.Helper()
		r, err := svc.MutatePersonalMemory(ctx, "alice", m)
		if err != nil {
			t.Fatal(m.Action, err)
		}
		return r
	}
	m := v4PersonalFixture()
	m.SessionID, m.TurnID = "session", "turn"
	first := apply(m)
	if replay := apply(m); replay.Revision != first.Revision || replay.Operation != "noop" {
		t.Fatalf("duplicate receipt: %+v", replay)
	}
	m.Record.Content = "alias-v2"
	if _, err := svc.MutatePersonalMemory(ctx, "alice", m); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("changed retry: %v", err)
	}
	m.Action, m.ActorKind, m.OperationID, m.ExpectedRevision, m.Record.ID = "correct", "agent_tool", "correct", first.Revision, first.ID
	second := apply(m)
	if second.Status != "active" || second.Revision <= first.Revision {
		t.Fatalf("correction: %+v", second)
	}
	if _, err := svc.GetPersonalMemoryV4(ctx, "bob", second.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("user isolation: %v", err)
	}
	m.OperationID = "stale"
	if _, err := svc.MutatePersonalMemory(ctx, "alice", m); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale accepted: %v", err)
	}
	svc = NewAgentMemoryV2Service(nil, nil, path)
	undo := store.PersonalMemoryMutation{ActorKind: "user", Action: "undo", SessionID: "session", TurnID: "turn", ExpectedRevision: second.Revision, Record: store.AgentPersonalMemoryRecord{ID: first.ID}}
	undone := apply(undo)
	if undone.Content != "alias-v1" || undone.Revision <= second.Revision || undone.UserEdited {
		t.Fatalf("undo: %+v", undone)
	}
	undo.ExpectedRevision = first.Revision
	if _, err := svc.MutatePersonalMemory(ctx, "alice", undo); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale undo: %v", err)
	}
	m.Record.Content, m.OperationID, m.ExpectedRevision = "alias-v3", "flip", undone.Revision
	conflict := apply(m)
	if conflict.Status != "contested" || conflict.ConflictNote == nil || conflict.Content != "alias-v1" || conflict.ConflictNote.ProposedContent != "alias-v3" || store.PersonalMemoryUsable(*conflict, time.Now()) {
		t.Fatalf("flip: %+v", conflict)
	}
	conflict.ConflictNote.ProposedTags[0] = "mutated"
	resolve := store.PersonalMemoryMutation{ActorKind: "user", Action: "resolve_conflict", ExpectedRevision: conflict.Revision, Record: store.AgentPersonalMemoryRecord{ID: first.ID}, Decision: "accept_proposed"}
	accepted := apply(resolve)
	if !accepted.UserEdited || accepted.Content != "alias-v3" || accepted.Tags[0] != "api" || accepted.ConflictNote != nil {
		t.Fatalf("resolution: %+v", accepted)
	}
	history, err := svc.ListPersonalMemoryRevisions(ctx, "alice", first.ID, 0, 50)
	if err != nil || len(history) != 5 || history[0].Revision != accepted.Revision || history[0].Before.ConflictNote == nil {
		t.Fatalf("history=%+v err=%v", history, err)
	}
	resolve.Action, resolve.ExpectedRevision, resolve.TargetRevision = "rollback", accepted.Revision, first.Revision
	restored := apply(resolve)
	if restored.Content != "alias-v1" || restored.Revision <= accepted.Revision || !restored.UserEdited {
		t.Fatalf("rollback: %+v", restored)
	}
	resolve.Action, resolve.ExpectedRevision = "delete", restored.Revision
	apply(resolve)
	svc = NewAgentMemoryV2Service(nil, nil, path)
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), "alias-v") || strings.Contains(string(raw), "支付别名") {
		t.Fatalf("deleted record retained: err=%v", err)
	}
	if _, err := svc.ListPersonalMemoryRevisions(ctx, "alice", first.ID, 0, 10); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted history: %v", err)
	}
	m = v4PersonalFixture()
	m.OperationID, m.Record.Content = "changed", "alias-v4"
	if _, err := svc.MutatePersonalMemory(ctx, "alice", m); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("tombstone missed: %v", err)
	}
	m.ActorKind = "user"
	if recreated := apply(m); recreated.Revision <= restored.Revision || recreated.ID == first.ID {
		t.Fatal("recreated stale identity")
	}
}

func TestPersonalV4RecheckCreateAfterModelCall(t *testing.T) {
	ctx := t.Context()
	svc := NewAgentMemoryV2Service(nil, nil, filepath.Join(t.TempDir(), "memory.json"))
	m := store.PersonalMemoryMutation{Action: "create", ActorKind: "user", OperationID: "manual", Record: store.AgentPersonalMemoryRecord{Kind: "instruction", Title: "报告格式", Content: "报告统一使用纯文本"}}
	if _, err := svc.MutatePersonalMemory(ctx, "alice", m); err != nil {
		t.Fatal(err)
	}
	m.ActorKind, m.OperationID, m.Record.EntityKey, m.Record.Content = "auto_extract", "auto", "workflow/format", "以后报告的默认格式是表格。"
	if _, err := svc.MutatePersonalMemory(ctx, "alice", m); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("manual entry missed: %v", err)
	}
	m.OperationID, m.Record.Title = "another", "演练版式"
	if _, err := svc.MutatePersonalMemory(ctx, "alice", m); err != nil {
		t.Fatal(err)
	}
	m.OperationID, m.Record.EntityKey, m.Record.Content = "parallel", "workflow/report", "以后报告的默认格式是图片。"
	if _, err := svc.MutatePersonalMemory(ctx, "alice", m); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate assignment: %v", err)
	}
}

func TestPersonalV4ScopeLockAndPersistenceFailure(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "mem.json")
	svc := NewAgentMemoryV2Service(nil, nil, path)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			m := v4PersonalFixture()
			m.OperationID = ""
			if i%2 == 0 {
				m.Record.NamespaceScope = "payments"
			}
			if _, err := svc.MutatePersonalMemory(ctx, "alice", m); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	rows, err := svc.ListPersonalMemoriesV4(ctx, "alice", "", "active")
	if err != nil || len(rows) != 2 {
		t.Fatalf("concurrent rows=%+v err=%v", rows, err)
	}
	saved := rows[0]
	m := store.PersonalMemoryMutation{Action: "user_edit", ActorKind: "user", OperationID: "edit", Record: saved, ExpectedRevision: saved.Revision}
	m.Record.Content = "new"
	svc.filePath = filepath.Join(path, "unwritable")
	if _, err := svc.MutatePersonalMemory(ctx, "alice", m); err == nil {
		t.Fatal("unexpected successful write")
	}
	svc.filePath = path
	current, err := svc.GetPersonalMemoryV4(ctx, "alice", saved.ID)
	if err != nil || current.Revision != saved.Revision || current.Content != saved.Content {
		t.Fatalf("partial write %+v %v", current, err)
	}
	current, err = svc.MutatePersonalMemory(ctx, "alice", m)
	if err != nil || !current.UserEdited {
		t.Fatalf("retry %+v %v", current, err)
	}
	m.ActorKind, m.Action, m.Record.Content, m.OperationID = "auto_extract", "correct", "overwrite", "late"
	if _, err := svc.MutatePersonalMemory(ctx, "alice", m); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("late write: %v", err)
	}
	m.ExpectedRevision = current.Revision
	disputed, err := svc.MutatePersonalMemory(ctx, "alice", m)
	if err != nil || disputed.Status != "contested" || disputed.Content != "new" {
		t.Fatalf("user lock: %+v %v", disputed, err)
	}
}

func TestPersonalV4PolicyAndExpiry(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	mem := NewAgentMemoryV2Service(nil, nil, "")
	mem.nowFn = func() time.Time { return now }
	inbox := NewAgentMemoryInboxService(nil, mem)
	mem.SetInboxService(inbox)
	m := v4PersonalFixture()
	recalls := NewAgentTurnMemoryRecallService(nil)
	mem.agent = &AgentService{MemoryRecalls: recalls, MemoryV2: mem}
	m.SessionID, m.TurnID, m.PolicyRevision, m.PreferenceRevision = "s", "t", 1, 1
	created, err := mem.MutatePersonalMemory(ctx, "alice", m)
	if err != nil {
		t.Fatal(err)
	}
	disable := true
	if _, err := inbox.SessionPolicy(ctx, "alice", "s", &disable, 1); err != nil {
		t.Fatal(err)
	}
	disable = false
	if _, err := inbox.SessionPolicy(ctx, "alice", "s", &disable, 2); err != nil {
		t.Fatal(err)
	}
	m.OperationID, m.Record.EntityKey = "delayed", "other"
	if _, err := mem.MutatePersonalMemory(ctx, "alice", m); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale policy: %v", err)
	}
	now = now.Add(90 * 24 * time.Hour)
	if store.PersonalMemoryUsable(*created, now) {
		t.Fatal("expiry boundary still eligible")
	}
	if err := recalls.AppendTurnSaved(ctx, "s", "t", "alice", store.TurnMemorySavedItem{Destination: "memory", ID: created.ID, Revision: created.Revision, Operation: "create"}); err != nil {
		t.Fatal(err)
	}
	if events, err := mem.agent.GetSessionTurnMemoryRecallsForUser(ctx, "s", "alice"); err != nil || events["t"] == nil || len(events["t"].Saved) != 0 {
		t.Fatalf("expired in history: %+v %v", events, err)
	}
	if err := mem.agent.UndoTurnMemory(ctx, "alice", store.MemoryUndoRequest{SessionID: "s", TurnID: "t", ID: created.ID, ExpectedRevision: created.Revision}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expired undo: %v", err)
	}
	rows, err := mem.ListPersonalMemoriesV4(ctx, "alice", "", "inactive")
	if err != nil || len(rows) != 1 || rows[0].ExpiresAt != now.Format(time.RFC3339Nano) {
		t.Fatalf("without periodic hygiene: %+v %v", rows, err)
	}
	if _, err := mem.MutatePersonalMemory(ctx, "alice", store.PersonalMemoryMutation{Action: "rollback", ActorKind: "user", Record: store.AgentPersonalMemoryRecord{ID: created.ID}, ExpectedRevision: created.Revision, TargetRevision: created.Revision}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("rollback revived expired content: %v", err)
	}
	restored, err := mem.MutatePersonalMemory(ctx, "alice", store.PersonalMemoryMutation{ActorKind: "user", Action: "restore", Record: store.AgentPersonalMemoryRecord{ID: created.ID}, ExpectedRevision: created.Revision})
	if err != nil || !store.PersonalMemoryUsable(*restored, now) || !restored.UserEdited {
		t.Fatalf("restore %+v %v", restored, err)
	}
}

func TestPersonalV4LegacyReviewDeadlinePersists(t *testing.T) {
	file := filepath.Join(t.TempDir(), "legacy.json")
	if err := os.WriteFile(file, []byte(`{"personal":{"old":{"id":"old","user_id":"alice","kind":"note","content":"old","source_kind":"auto_extract","created_at":"2018-01-01T00:00:00Z","revision":42}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	mem := NewAgentMemoryV2Service(nil, nil, file)
	first, err := mem.GetPersonalMemoryV4(t.Context(), "alice", "old")
	if err != nil || first.LastVerifiedAt != "" || first.Revision != 42 || !first.UserEdited {
		t.Fatalf("legacy record: %+v %v", first, err)
	}
	if d, err := time.Parse(time.RFC3339, first.ExpiresAt); err != nil || d.Before(time.Now().Add(89*24*time.Hour)) {
		t.Fatalf("missing cutover deadline: %+v", first)
	}
	reloaded := NewAgentMemoryV2Service(nil, nil, file)
	if got, err := reloaded.GetPersonalMemoryV4(t.Context(), "alice", "old"); err != nil || got.ExpiresAt != first.ExpiresAt {
		t.Fatalf("renewed after restart: %+v %v", got, err)
	}
}
