package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestMemoryV4ExperienceVisibilityBeforeLimitAndLiveReplay(t *testing.T) {
	old := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(old) })
	SetHARuntime(nil)
	s, m, _, _, _ := setupMemoryV3TestAgent(t, "")
	p := makeServiceTestPrincipal("alice", "alice", false, map[string]*store.ClusterGrant{
		"prod": {ClusterPermissions: []string{"agent.chat"}, NamespacePermissions: map[string][]string{"apps": {"pod.read"}}},
	})
	repo := &v2TestIAMRepo{principals: map[string]*store.Principal{"alice": p}}
	SetHARuntime(&HARuntime{IAM: repo})
	ctx := t.Context()
	v := CurrentExperienceVisibility(ctx, "alice", false, p)
	if !v.Allows("prod", "apps") || v.Allows("prod", "other") || v.Allows("test", "apps") || v.Allows("", "apps") {
		t.Fatalf("bad visibility %+v", v)
	}
	for i, ns := range []string{"apps", "other"} {
		m.experiences[ns] = store.AgentTroubleshootingExperienceRecord{ID: ns, ClusterScope: "prod", NamespaceScope: ns, Revision: 1, HitCount: i * 100, Status: "published", ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339)}
	}
	rows, err := m.SearchExperiencesFiltered(ctx, store.ExperienceListFilter{Visibility: v, Limit: 1})
	if err != nil || len(rows) != 1 || rows[0].ID != "apps" {
		t.Fatalf("before limit %+v %v", rows, err)
	}
	session := s.Sessions.CreateWithOwner("alice", "session", "", "", "", "", "")
	turn := &LiveTurn{sessionID: session.ID, turnID: "t", actorUserID: "alice", ownerUserID: "alice"}
	frame, _ := json.Marshal(map[string]any{"session_id": session.ID, "turn_id": "t", "items": []store.TurnMemoryRecallItem{{Layer: "experience", ID: "apps", Revision: 1, ClusterScope: "prod", NamespaceScope: "apps"}}})
	if s.MemoryEventForSubscriber(ctx, turn, "alice", "memory_recalled", frame, p) == nil {
		t.Fatal("missing authorized replay")
	}
	repo.principals["alice"] = makeServiceTestPrincipal("alice", "alice", false, nil)
	if s.MemoryEventForSubscriber(ctx, turn, "alice", "memory_recalled", frame, p) != nil {
		t.Fatal("stale replay survived revoked grants")
	}
}
func TestMemoryV4LiveSavedNeverResurrectsDeletedOrInbox(t *testing.T) {
	s, m, _, _, _ := setupMemoryV3TestAgent(t, "")
	session := s.Sessions.CreateWithOwner("alice", "test", "", "", "", "", "")
	turn := &LiveTurn{sessionID: session.ID, turnID: "t", actorUserID: "alice", ownerUserID: "alice"}
	frame, _ := json.Marshal(AgentMemorySavedEvent{SessionID: session.ID, TurnID: "t", Items: []store.TurnMemorySavedItem{{ID: "pm", Revision: 1, Destination: "memory"}, {InboxID: "old", Revision: 1, Destination: "inbox"}}})
	m.personal["pm"] = store.AgentPersonalMemoryRecord{ID: "pm", Kind: "note", UserID: "alice", Revision: 1, Status: "active", CreatedAt: time.Now().Format(time.RFC3339)}
	raw := s.MemoryEventForSubscriber(t.Context(), turn, "alice", "memory_saved", frame)
	var saved AgentMemorySavedEvent
	if json.Unmarshal(raw, &saved) != nil || len(saved.Items) != 1 || saved.Items[0].ID != "pm" {
		t.Fatalf("live frame=%s", raw)
	}
	delete(m.personal, "pm")
	if raw = s.MemoryEventForSubscriber(t.Context(), turn, "alice", "memory_saved", frame); raw != nil {
		t.Fatalf("deleted frame=%s", raw)
	}
}

func TestMemoryV4SavedScopeAndMinimalReceipt(t *testing.T) {
	s, m, _, _, recalls := setupMemoryV3TestAgent(t, "")
	ctx := t.Context()
	session := s.Sessions.CreateWithOwner("alice", "test", "", "", "", "", "")
	turn := &LiveTurn{sessionID: session.ID, turnID: "t", actorUserID: "alice", ownerUserID: "alice"}
	item := store.TurnMemorySavedItem{ID: "saved", Destination: "memory", Operation: "create", Revision: 2, Title: "old title", Content: "old text", Kind: "note", SourceKind: "agent_tool", Confidence: 1}
	m.personal[item.ID] = store.AgentPersonalMemoryRecord{ID: item.ID, Kind: "note", UserID: "alice", Revision: 2, Status: store.PersonalMemoryInvalidated, ClusterScope: "prod", NamespaceScope: "apps"}
	if err := recalls.AppendTurnSaved(ctx, session.ID, "t", "alice", item); err != nil {
		t.Fatal(err)
	}
	frame, _ := json.Marshal(AgentMemorySavedEvent{SessionID: session.ID, TurnID: "t", Items: []store.TurnMemorySavedItem{item}})
	for _, ns := range []string{"apps", "finance"} {
		p := makeServiceTestPrincipal("alice", "alice", false, map[string]*store.ClusterGrant{"prod": {ClusterPermissions: []string{"agent.chat"}, NamespacePermissions: map[string][]string{ns: {"pod.read"}}}})
		records, err := s.GetSessionTurnMemoryRecallsForUser(ctx, session.ID, "alice", p)
		if err != nil || records["t"] == nil {
			t.Fatalf("detail: %+v %v", records, err)
		}
		raw := s.MemoryEventForSubscriber(ctx, turn, "alice", "memory_saved", frame, p)
		if ns != "apps" {
			if len(raw) > 0 || len(records["t"].Saved) > 0 {
				t.Fatalf("revoked namespace: %s %+v", raw, records)
			}
			continue
		}
		var live AgentMemorySavedEvent
		if err := json.Unmarshal(raw, &live); err != nil {
			t.Fatal(err)
		}
		for _, items := range [][]store.TurnMemorySavedItem{live.Items, records["t"].Saved} {
			want := store.TurnMemorySavedItem{ID: item.ID, Destination: "memory", Operation: "create", Revision: 2}
			if len(items) != 1 || items[0] != want {
				t.Fatalf("expected minimal undo receipt: %+v", items)
			}
		}
	}
}
