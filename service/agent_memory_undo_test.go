package service

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func saveTurnMemoryWithTool(t *testing.T, svc *AgentService, tid, id, content string) store.MemoryUndoRequest {
	t.Helper()
	svc.Sessions.SetSidecarFS(nil)
	svc.Sessions.mu.Lock()
	if svc.Sessions.sessions["s"] == nil {
		svc.Sessions.sessions["s"] = &AgentSession{ID: "s", OwnerUserID: "alice"}
	}
	svc.Sessions.mu.Unlock()
	svc.memoryEvidence.Store(extractionKey{"s", tid}, &turnEvidence{userID: "alice", message: "请记住集群时区" + content})
	defer svc.memoryEvidence.Delete(extractionKey{"s", tid})
	ctx := withAgentExecutionScope(t.Context(), &AgentExecutionScope{
		UserID: "alice", Actor: "alice", AuthMode: AgentAuthModeInteractive,
		MemoryPolicyRevision: 1, MemoryPreferenceRevision: 1,
		SessionID: "s", TurnID: tid, AllowedMCPTools: []string{mcpToolPrefix + "personal_memory_write"},
	})
	ctx = WithMCPToolUseID(ctx, "call-"+tid)
	input := agentPersonalMemoryWriteInput{
		ID: id, Title: "集群时区", Content: content, Kind: store.PersonalMemoryKindNote,
		Action: "create", EntityKey: "preference/timezone", EvidenceQuote: content,
	}
	if id != "" {
		cur, err := svc.MemoryV2.GetPersonalMemoryV4(ctx, "alice", id)
		if err != nil {
			t.Fatal(err)
		}
		input.Action, input.ExpectedRevision, input.Reason = "correct", cur.Revision, "本人更正"
	}
	res, _, err := svc.toolPersonalMemoryWrite(ctx, nil, input)
	if err != nil || res == nil || res.IsError {
		t.Fatalf("write through MCP: %+v %v", res, err)
	}
	detail, err := svc.GetSessionTurnMemoryRecallsForUser(ctx, "s", "alice")
	if err != nil || detail[tid] == nil || len(detail[tid].Saved) != 1 {
		t.Fatalf("missing saved memory: %+v %v", detail, err)
	}
	item := detail[tid].Saved[0]
	wantOp := store.MemoryOperationCreate
	if id != "" {
		wantOp = "correct"
	}
	if item.Operation != wantOp || item.Revision <= 0 || item.ID == "" || (id != "" && item.ID != id) {
		t.Fatalf("invalid operation or revision: %+v", item)
	}
	return store.MemoryUndoRequest{SessionID: "s", TurnID: tid, ID: item.ID, ExpectedRevision: item.Revision}
}

func TestUndoTurnMemoryCreationOnce(t *testing.T) {
	svc, mem, _, inbox, recalls := setupMemoryV3TestAgent(t, "")
	ctx := t.Context()
	req := saveTurnMemoryWithTool(t, svc, "create", "", "默认显示 UTC")
	for _, tc := range []struct {
		uid  string
		req  store.MemoryUndoRequest
		want error
	}{
		{"bob", req, store.ErrNotFound},
		{"alice", store.MemoryUndoRequest{SessionID: "other", TurnID: req.TurnID, ID: req.ID, ExpectedRevision: req.ExpectedRevision}, store.ErrNotFound},
		{"alice", store.MemoryUndoRequest{SessionID: "s", TurnID: "other", ID: req.ID, ExpectedRevision: req.ExpectedRevision}, store.ErrNotFound},
		{"alice", store.MemoryUndoRequest{SessionID: "s", TurnID: req.TurnID, ID: req.ID, ExpectedRevision: req.ExpectedRevision + 1}, store.ErrConflict},
		{"alice", store.MemoryUndoRequest{SessionID: "s", TurnID: req.TurnID, ID: req.ID}, store.ErrValidation},
	} {
		if err := svc.UndoTurnMemory(ctx, tc.uid, tc.req); !errors.Is(err, tc.want) {
			t.Fatalf("undo %+v by %s: %v, want %v", tc.req, tc.uid, err, tc.want)
		}
	}
	// 同回合其他事件不受影响。
	if err := recalls.AppendTurnSaved(ctx, "s", req.TurnID, "alice", store.TurnMemorySavedItem{ID: "legacy", Destination: "memory"}); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- svc.UndoTurnMemory(ctx, "alice", req) }()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, store.ErrConflict) {
		t.Fatalf("concurrent undo results: %v, %v", first, second)
	}
	if _, err := mem.GetPersonalMemory(ctx, "alice", req.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("memory still present after undo: %v", err)
	}
	raw, err := recalls.ListSessionTurnRecalls(ctx, "s")
	if err != nil || raw[req.TurnID] == nil || len(raw[req.TurnID].Saved) != 1 || raw[req.TurnID].Saved[0].ID != "legacy" {
		t.Fatalf("incorrect provenance after undo: %+v %v", raw, err)
	}
	item := store.AgentPersonalMemoryInboxRecord{UserID: "alice", Title: "集群时区", Content: "默认显示 UTC"}
	if ok, err := inbox.ProposeItem(ctx, &item); err != nil || ok {
		t.Fatalf("undo must suppress reproposal: %v %v", ok, err)
	}
}

func TestUndoTurnMemoryRejectsUpdatedLegacyAndRecreated(t *testing.T) {
	svc, mem, _, _, recalls := setupMemoryV3TestAgent(t, "")
	ctx := t.Context()
	created := saveTurnMemoryWithTool(t, svc, "create", "", "默认显示 UTC")
	updated := saveTurnMemoryWithTool(t, svc, "update", created.ID, "改为东八区")
	if created.ExpectedRevision == updated.ExpectedRevision {
		t.Fatal("update reused the original revision")
	}
	if err := recalls.AppendTurnSaved(ctx, "s", "legacy", "alice", store.TurnMemorySavedItem{
		Destination: "memory", ID: created.ID, Revision: updated.ExpectedRevision,
	}); err != nil {
		t.Fatal(err)
	}
	legacy := updated
	legacy.TurnID = "legacy"
	for _, req := range []store.MemoryUndoRequest{created, legacy} {
		if err := svc.UndoTurnMemory(ctx, "alice", req); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("unsafe undo accepted: %+v, %v", req, err)
		}
	}
	view, err := svc.GetSessionTurnMemoryRecallsForUser(ctx, "s", "alice")
	if err != nil || view["create"] == nil || view["create"].Saved == nil || len(view["create"].Saved) != 0 || len(view["update"].Saved) != 1 {
		t.Fatalf("expected only current revision: %+v %v", view, err)
	}
	if err := svc.UndoTurnMemory(ctx, "alice", updated); err != nil {
		t.Fatal(err)
	}
	reverted, err := mem.GetPersonalMemoryV4(ctx, "alice", created.ID)
	if err != nil || reverted.Content != "默认显示 UTC" || reverted.Revision <= updated.ExpectedRevision {
		t.Fatalf("undo correction: %+v %v", reverted, err)
	}
	if err := svc.UndoTurnMemory(ctx, "alice", updated); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale undo correction: %v", err)
	}
	if err := mem.DeletePersonalMemory(ctx, "alice", created.ID); err != nil {
		t.Fatal(err)
	}
	recreated, err := mem.WritePersonalMemory(ctx, "alice", store.AgentPersonalMemoryRecord{ID: created.ID, Content: "同 ID 的新内容", Revision: created.ExpectedRevision})
	if err != nil || recreated.Operation != store.MemoryOperationCreate || recreated.Revision == created.ExpectedRevision {
		t.Fatalf("new incarnation reused an old revision: %+v %v", recreated, err)
	}
	if err := svc.UndoTurnMemory(ctx, "alice", created); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale event could undo a recreated memory: %v", err)
	}
}

func TestUndoTurnMemoryRollbackOnPersistenceError(t *testing.T) {
	svc, mem, _, _, recalls := setupMemoryV3TestAgent(t, "")
	ctx := t.Context()
	req := saveTurnMemoryWithTool(t, svc, "create", "", "默认显示 UTC")
	path := mem.filePath
	// 将普通文件作为父目录，稳定地模拟无法落盘。
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	mem.filePath = filepath.Join(blocked, "child")
	if err := svc.UndoTurnMemory(ctx, "alice", req); err == nil {
		t.Fatal("missing persistence error")
	}
	mem.filePath = path
	if _, err := mem.GetPersonalMemory(ctx, "alice", req.ID); err != nil {
		t.Fatalf("failed undo removed the memory: %v", err)
	}
	raw, err := recalls.ListSessionTurnRecalls(ctx, "s")
	if err != nil || len(raw[req.TurnID].Saved) != 1 {
		t.Fatalf("failed undo removed the event: %+v, %v", raw, err)
	}
	if err := svc.UndoTurnMemory(ctx, "alice", req); err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
}

func TestMemoryHistoryPendingInboxOnly(t *testing.T) {
	svc, _, _, inbox, recalls := setupMemoryV3TestAgent(t, "")
	ctx := t.Context()
	for _, decision := range []string{"accept", "reject"} {
		item := store.AgentPersonalMemoryInboxRecord{UserID: "alice", Title: "集群时区", Content: "默认显示 UTC " + decision}
		if ok, err := inbox.ProposeItem(ctx, &item); err != nil || !ok {
			t.Fatalf("propose: %v, %v", ok, err)
		}
		if err := recalls.AppendTurnSaved(ctx, "s", decision, "alice", store.TurnMemorySavedItem{
			Destination: "inbox", InboxID: item.ID, Revision: item.Revision,
		}); err != nil {
			t.Fatal(err)
		}
		view, err := svc.GetSessionTurnMemoryRecallsForUser(ctx, "s", "alice")
		if err != nil || len(view[decision].Saved) != 1 {
			t.Fatalf("pending item missing: %+v %v", view, err)
		}
		if _, _, err := inbox.DecideItem(ctx, "alice", item.ID, decision, item.Revision); err != nil {
			t.Fatal(err)
		}
		view, err = svc.GetSessionTurnMemoryRecallsForUser(ctx, "s", "alice")
		if err != nil || view[decision].Saved == nil || len(view[decision].Saved) != 0 {
			t.Fatalf("processed item visible after %s: %+v %v", decision, view, err)
		}
	}
}

func TestMemoryHistoryPublicLayersAndNonNilArrays(t *testing.T) {
	svc, _, _, _, recalls := setupMemoryV3TestAgent(t, "")
	svc.MemoryV2.experiences["shared"] = store.AgentTroubleshootingExperienceRecord{ID: "shared", Status: store.ExperienceStatusPublished, ExpiresAt: time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)}
	ctx := t.Context()
	if err := recalls.UpsertTurnRecalls(ctx, "s", "empty", "alice", nil); err != nil {
		t.Fatal(err)
	}
	if err := recalls.UpsertTurnRecalls(ctx, "s", "unknown", "", []store.TurnMemoryRecallItem{
		{Layer: "personal", ID: "private"}, {Layer: "future", ID: "future"}, {Layer: "experience", ID: "shared"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := recalls.AppendTurnSaved(ctx, "s", "unknown", "", store.TurnMemorySavedItem{ID: "unowned", Destination: "memory"}); err != nil {
		t.Fatal(err)
	}
	if err := recalls.AppendTurnSaved(ctx, "s", "unknown", "alice", store.TurnMemorySavedItem{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unowned record was reassigned: %v", err)
	}
	if err := recalls.UpsertTurnRecalls(ctx, "s", "empty", "bob", nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-account replacement: %v", err)
	}
	// V4 requires a known viewer even for a public team experience.
	if view, err := svc.GetSessionTurnMemoryRecallsForUser(ctx, "s", ""); err != nil || len(view) != 0 {
		t.Fatalf("anonymous replay: %+v %v", view, err)
	}
	for _, uid := range []string{"alice", "bob"} {
		view, err := svc.GetSessionTurnMemoryRecallsForUser(ctx, "s", uid)
		if err != nil || view["unknown"] == nil || len(view["unknown"].Recalls) != 1 || view["unknown"].Recalls[0].ID != "shared" || len(view["unknown"].Saved) != 0 {
			t.Fatalf("non-public items exposed to %q: %+v %v", uid, view, err)
		}
		if uid == "alice" {
			raw, err := json.Marshal(view["empty"])
			if err != nil || !strings.Contains(string(raw), `"saved":[]`) || !strings.Contains(string(raw), `"recalls":[]`) {
				t.Fatalf("empty arrays must serialize as []: %s %v", raw, err)
			}
		}
	}
}

func TestMemoryHistoryAppendFailureDisablesUndo(t *testing.T) {
	svc, mem, _, _, recalls := setupMemoryV3TestAgent(t, "")
	ctx := t.Context()
	if err := recalls.UpsertTurnRecalls(ctx, "s", "t", "bob", nil); err != nil {
		t.Fatal(err)
	}
	_, events, stop := svc.UserEvents.Subscribe(&store.Principal{User: store.UserSummary{ID: "alice", Status: store.UserStatusActive}})
	defer stop()
	row, err := mem.WritePersonalMemory(ctx, "alice", store.AgentPersonalMemoryRecord{Title: "时区", Content: "东八区"})
	if err != nil {
		t.Fatal(err)
	}
	svc.recordAndEmitTurnMemorySaved(ctx, "s", "t", "alice", store.TurnMemorySavedItem{
		ID: row.ID, Destination: "memory", Operation: row.Operation, Revision: row.Revision,
	}, false)
	select {
	case event := <-events:
		if event.MemorySaved == nil || len(event.MemorySaved.Items) != 1 || event.MemorySaved.Items[0].ID != row.ID || event.MemorySaved.Items[0].Operation != "" {
			t.Fatalf("failed provenance must not advertise undo: %+v", event)
		}
	default:
		t.Fatal("committed write must still be reported")
	}
	if _, err := mem.GetPersonalMemory(ctx, "alice", row.ID); err != nil {
		t.Fatalf("failed provenance rolled back committed write: %v", err)
	}
}
