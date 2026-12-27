package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

// TestIntegrationMemoryLifecyclePG18 exercises the same persisted sessions, Pi entries,
// inbox, and prompt assembly as HA. Use an isolated test database only.
func TestIntegrationMemoryLifecyclePG18(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("KUBEA_TEST_PG_DSN"))
	if dsn == "" {
		t.Skip("KUBEA_TEST_PG_DSN is required")
	}
	ctx := t.Context()
	pg, err := store.OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	if _, err := store.RunMigrations(ctx, pg.DB()); err != nil {
		t.Fatal(err)
	}
	sessions := store.NewPostgresAgentRepo(pg, nil)
	defer SetHARuntime(GetHARuntime())
	SetHARuntime(&HARuntime{Postgres: pg, Agent: sessions})
	entries := store.NewPostgresAgentSessionEntriesRepo(pg)
	repo := store.NewPostgresAgentMemoryRepo(pg)
	mem := NewAgentMemoryV2Service(nil, repo, "")
	hybrid := NewAgentMemoryHybridService(mem, store.NewPostgresAgentMemoryHybridRepo(pg))
	inbox := NewAgentMemoryInboxService(store.NewPostgresAgentMemoryInboxRepo(pg), mem)
	mem.SetHybridService(hybrid)
	mem.SetInboxService(inbox)
	tag := time.Now().UTC().Format("20060102150405.000000000")
	uid, other := "alice-"+tag, "bob-"+tag
	prompt := func(t *testing.T, user string) string {
		t.Helper()
		layers, err := mem.BuildThreeLayerContextForUser(ctx, user, "isolated-test", "SAPPHIRE-2846 网关排查 OBSIDIAN-4867")
		if err != nil {
			t.Fatal(err)
		}
		return formatThreeLayerMemoryPrompt(layers)
	}
	t.Run("personal", func(t *testing.T) {
		instruction, err := mem.WritePersonalMemory(ctx, uid, store.AgentPersonalMemoryRecord{
			Kind: store.PersonalMemoryKindInstruction, Title: "输出偏好", Content: "使用 JADE-4671 格式",
		})
		if err != nil {
			t.Fatal(err)
		}
		// Seed an older persisted note, then edit it like PUT /memories/personal/:id.
		note := store.AgentPersonalMemoryRecord{
			ID: "note-" + tag, UserID: uid, Kind: store.PersonalMemoryKindNote, Title: "测试代号",
			Content: "旧代号", Tags: []string{"pi28"}, CreatedAt: "2025-01-01T00:00:00Z", UpdatedAt: "2025-01-02T00:00:00Z",
		}
		if err := repo.UpsertPersonalMemory(ctx, &note); err != nil {
			t.Fatal(err)
		}
		// Fill the twelve-note prompt budget with more recent notes.
		for i := range 12 {
			newer := store.AgentPersonalMemoryRecord{
				ID: fmt.Sprintf("newer-%d-%s", i, tag), UserID: uid, Kind: store.PersonalMemoryKindNote,
				Title: "占位", Content: "普通笔记", UpdatedAt: "2025-01-03T00:00:00Z",
			}
			if err := repo.UpsertPersonalMemory(ctx, &newer); err != nil {
				t.Fatal(err)
			}
		}
		if strings.Contains(prompt(t, uid), note.Content) {
			t.Fatal("unrelated note included despite missing query match")
		}
		if blank, err := mem.BuildThreeLayerContextForUser(ctx, uid, "isolated-test", ""); err != nil || len(blank.Experiences) > 0 || len(blank.PersonalNotes) > 0 || len(blank.PersonalInstructions) != 1 {
			t.Fatalf("empty query must only retain the standing instruction, got %+v %v", blank, err)
		}
		if _, err := mem.GetPersonalMemory(ctx, other, note.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("cross-owner read: %v", err)
		}
		if _, err := mem.WritePersonalMemory(ctx, other, note); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("cross-owner update: %v", err)
		}
		if err := mem.DeletePersonalMemory(ctx, other, note.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("cross-owner delete: %v", err)
		}
		updated, err := mem.GetPersonalMemory(ctx, uid, note.ID)
		if err != nil {
			t.Fatal(err)
		}
		updated.Content = "SAPPHIRE-2846"
		saved, err := mem.WritePersonalMemory(ctx, uid, *updated)
		if err != nil {
			t.Fatal(err)
		}
		items, err := mem.ListPersonalMemories(ctx, uid, "")
		if err != nil {
			t.Fatal(err)
		}
		hits := FilterPersonalMemories(items, "sapphire", []string{"pi28"})
		if len(hits) != 1 || hits[0].ID != note.ID || hits[0].CreatedAt != note.CreatedAt || hits[0].UpdatedAt == note.UpdatedAt || hits[0].UpdatedAt != saved.UpdatedAt {
			t.Errorf("edit and search: %+v, saved=%+v", hits, saved)
		}
		for _, value := range []string{instruction.Content, updated.Content} {
			if !strings.Contains(prompt(t, uid), value) || strings.Contains(prompt(t, other), value) || strings.Contains(prompt(t, ""), value) {
				t.Errorf("unexpected prompt visibility for %q", value)
			}
		}
		// MCP supplies an ID but no timestamps; keep the original creation time.
		updated.CreatedAt, updated.UpdatedAt = "", ""
		if viaMCP, err := mem.WritePersonalMemory(ctx, uid, *updated); err != nil || viaMCP.CreatedAt != note.CreatedAt {
			t.Errorf("write by ID: %+v, %v", viaMCP, err)
		}
		if err := mem.DeletePersonalMemory(ctx, uid, note.ID); err != nil || strings.Contains(prompt(t, uid), updated.Content) {
			t.Fatalf("delete note: %v", err)
		}
	})
	t.Run("dream", func(t *testing.T) {
		session := store.AgentSessionRecord{ID: "s-" + tag, OwnerUserID: uid, SdkSessionID: "sdk-" + tag, Title: "网关排查"}
		for _, rec := range []store.AgentSessionRecord{
			session,
			{ID: "other-" + tag, OwnerUserID: other, Title: "其他用户的排查记录"},
			{ID: "sys-" + tag, OwnerUserID: uid, Kind: AgentSessionKindInvestigate, Title: "系统自动排查的记录"},
		} {
			if err := sessions.UpsertSession(ctx, &rec); err != nil {
				t.Fatal(err)
			}
		}
		if err := entries.AppendEntries(ctx, session.SdkSessionID, uid, []store.AgentSessionEntry{
			{EntryID: "e1", Seq: 1, EntryType: "message", Payload: json.RawMessage(`{"role":"user","content":[{"type":"text","text":"网关 502 时优先检查 upstream OBSIDIAN-4867"}]}`)},
			{EntryID: "e2", Seq: 2, EntryType: "message", Payload: json.RawMessage(`{"role":"toolResult","content":"FORBIDDEN_TOOL_OUTPUT"}`)},
		}); err != nil {
			t.Fatal(err)
		}
		agent := &AgentService{Sessions: &AgentSessionStore{}, SessionEntries: entries}
		worker := NewAgentMemoryDreamWorker(agent, mem, hybrid, inbox, nil)
		worker.isActiveSession = func(string) bool { return false }
		run, err := worker.RunPersonal(ctx, uid)
		if err != nil || run.Status != store.DreamStatusSkipped {
			t.Fatalf("disabled Dream: %+v, %v", run, err)
		}
		if err := inbox.SetUserDreamEnabled(ctx, uid, true); err != nil {
			t.Fatal(err)
		}
		on := true
		if _, err := inbox.PatchUserMemoryPreferences(ctx, uid, store.PersonalMemoryPreferencesPatch{HygieneEnabled: &on}); err != nil {
			t.Fatal(err)
		}
		seedDueNote(t, mem, uid)
		run, err = worker.RunPersonal(ctx, uid)
		if err != nil || run.Status != store.DreamStatusSucceeded || run.ArchivedCount != 1 || run.ScannedMemories != 1 || run.ScannedSessions != 0 || run.ProposedCount != 0 {
			t.Fatalf("personal Dream: %+v, %v", run, err)
		}
		archivedRunID := run.RunID
		if existing, err := inbox.ListItems(ctx, uid, store.MemoryInboxStatusPending, 10); err != nil || len(existing) > 0 {
			t.Fatalf("automatic proposal leak: %+v %v", existing, err)
		}
		const marker = "OBSIDIAN-4867"
		legacy := store.AgentPersonalMemoryInboxRecord{UserID: uid, Title: session.Title, Content: "网关 502 时优先检查 upstream " + marker, SourceSessionID: session.ID}
		if ok, err := inbox.ProposeItem(ctx, &legacy); err != nil || !ok {
			t.Fatalf("seed existing proposal: %t %v", ok, err)
		}
		items, err := inbox.ListItems(ctx, uid, store.MemoryInboxStatusPending, 10)
		if err != nil || len(items) != 1 || !strings.Contains(items[0].Content, marker) || strings.Contains(items[0].Content, "FORBIDDEN_TOOL_OUTPUT") || strings.Contains(prompt(t, uid), marker) {
			t.Fatalf("pending proposal: %+v, %v", items, err)
		}
		item := items[0]
		if _, _, err := inbox.DecideItem(ctx, other, item.ID, "accept", item.Revision); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("cross-owner acceptance: %v", err)
		}
		_, promoted, err := inbox.DecideItem(ctx, uid, item.ID, "accept", item.Revision)
		if err != nil || promoted == nil || !strings.Contains(prompt(t, uid), marker) || strings.Contains(prompt(t, other), marker) {
			t.Fatalf("promoted note: %+v, %v", promoted, err)
		}
		if _, _, err := inbox.DecideItem(ctx, uid, item.ID, "accept", item.Revision); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("stale revision: %v", err)
		}
		if err := mem.DeletePersonalMemory(ctx, uid, promoted.ID); err != nil || strings.Contains(prompt(t, uid), marker) {
			t.Fatalf("delete promoted note: %v", err)
		}
		run, err = worker.RunPersonal(ctx, uid)
		if err != nil || run.Status != store.DreamStatusSkipped || run.ScannedSessions != 0 || run.ProposedCount != 0 {
			t.Fatalf("resubmission suppression: %+v, %v", run, err)
		}
		if ok, err := inbox.ProposeItem(ctx, &legacy); err != nil || ok {
			t.Fatalf("proposal must remain suppressed: %t %v", ok, err)
		}
		history, err := inbox.ListDreamRuns(ctx, store.DreamScopePersonal, uid, 10)
		if err != nil || len(history) != 3 {
			t.Fatalf("Dream history: %+v, %v", history, err)
		}
		archived := 0
		for _, item := range history {
			if item.RunID == archivedRunID {
				archived = item.ArchivedCount
			}
		}
		if archived != 1 {
			t.Fatalf("missing archive statistics: %+v", history)
		}
	})
}
