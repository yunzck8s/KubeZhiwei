package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestStandaloneRejectedHashesSurviveRestartAndRollback(t *testing.T) {
	for _, action := range []string{"reject", "delete", "undo", "suppress"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			file := filepath.Join(t.TempDir(), "memory.json")
			legacy := `{"personal":{"old":{"id":"old","user_id":"bob","title":"old","content":"legacy"}},"experiences":{}}`
			if err := os.WriteFile(file, []byte(legacy), 0600); err != nil {
				t.Fatal(err)
			}
			open := func() (*AgentMemoryV2Service, *AgentMemoryInboxService) {
				mem := NewAgentMemoryV2Service(nil, nil, file)
				inbox := NewAgentMemoryInboxService(nil, mem)
				mem.SetInboxService(inbox)
				return mem, inbox
			}
			mem, inbox := open()
			rec := store.AgentPersonalMemoryRecord{Title: "短报告偏好", Content: "先给结论并附上关键证据"}
			hash := store.ComputeMemoryContentHash(rec.Title, rec.Content)
			proposal := store.AgentPersonalMemoryInboxRecord{UserID: "alice", Title: rec.Title, Content: rec.Content}
			var apply func() error
			switch action {
			case "reject":
				if ok, err := inbox.ProposeItem(ctx, &proposal); err != nil || !ok {
					t.Fatalf("initial proposal: %v %v", ok, err)
				}
				apply = func() error {
					_, _, err := inbox.DecideItem(ctx, "alice", proposal.ID, "reject", proposal.Revision)
					return err
				}
			case "delete", "undo":
				saved, err := mem.WritePersonalMemory(ctx, "alice", rec)
				if err != nil {
					t.Fatal(err)
				}
				if action == "delete" {
					apply = func() error { return mem.DeletePersonalMemory(ctx, "alice", saved.ID) }
					break
				}
				svc := &AgentService{MemoryV2: mem, MemoryInbox: inbox, MemoryRecalls: NewAgentTurnMemoryRecallService(nil)}
				if err := svc.MemoryRecalls.AppendTurnSaved(ctx, "s", "t", "alice", store.TurnMemorySavedItem{
					ID: saved.ID, Destination: "memory", Operation: store.MemoryOperationCreate, Revision: saved.Revision,
				}); err != nil {
					t.Fatal(err)
				}
				apply = func() error {
					return svc.UndoTurnMemory(ctx, "alice", store.MemoryUndoRequest{
						SessionID: "s", TurnID: "t", ID: saved.ID, ExpectedRevision: saved.Revision,
					})
				}
			case "suppress":
				apply = func() error { return inbox.SuppressDeletedMemoryHash(ctx, "alice", rec.Title, rec.Content) }
			}

			// 将已有快照文件当作父目录，稳定触发写入失败。随后用原版本重试。
			mem.filePath = filepath.Join(file, "blocked")
			if err := apply(); err == nil {
				t.Fatal("expected snapshot failure")
			}
			mem.filePath = file
			check := func(mem *AgentMemoryV2Service, inbox *AgentMemoryInboxService, rejected bool) {
				t.Helper()
				if blocked, err := inbox.IsContentHashSuppressed(ctx, "alice", hash); err != nil || blocked != rejected {
					t.Fatalf("blocked=%t, want %t, err=%v", blocked, rejected, err)
				}
				want := 0
				if !rejected && (action == "delete" || action == "undo") {
					want = 1
				}
				if items, err := mem.ListPersonalMemories(ctx, "alice", ""); err != nil || len(items) != want {
					t.Fatalf("memories=%d, want %d, err=%v", len(items), want, err)
				}
				if old, err := mem.GetPersonalMemory(ctx, "bob", "old"); err != nil || old.Content != "legacy" {
					t.Fatalf("legacy memory lost: %+v %v", old, err)
				}
			}
			check(mem, inbox, false)
			fromDisk, diskInbox := open()
			check(fromDisk, diskInbox, false)
			if err := apply(); err != nil {
				t.Fatalf("retry failed: %v", err)
			}
			check(mem, inbox, true)
			raw, err := os.ReadFile(file)
			if err != nil || !strings.Contains(string(raw), hash) || strings.Contains(string(raw), rec.Title) || strings.Contains(string(raw), rec.Content) {
				t.Fatalf("snapshot should only retain the hash for removed content, err=%v", err)
			}
			fromDisk, diskInbox = open()
			check(fromDisk, diskInbox, true)
			if ok, err := diskInbox.ProposeItem(ctx, &proposal); err != nil || ok {
				t.Fatalf("re-proposed after restart: %v %v", ok, err)
			}
			if saved, err := diskInbox.WriteExtractedMemory(ctx, "alice", "s", rec); err != nil || saved != nil {
				t.Fatalf("auto-written after restart: %+v %v", saved, err)
			}
			proposal.UserID = "bob"
			if ok, err := diskInbox.ProposeItem(ctx, &proposal); err != nil || !ok {
				t.Fatalf("another user's hash blocked proposal: %v %v", ok, err)
			}
		})
	}
}

func TestMemoryPreferencesMergeAndRestart(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "memory.json")
	open := func() *AgentMemoryInboxService {
		return NewAgentMemoryInboxService(nil, NewAgentMemoryV2Service(nil, nil, file))
	}
	inbox := open()
	on, off := true, false
	patches := []store.PersonalMemoryPreferencesPatch{
		{DreamEnabled: &on}, {PostTurnExtractEnabled: &off}, {MemoryAutoWrite: &on},
	}
	start := make(chan struct{})
	results := make(chan error, len(patches))
	for _, patch := range patches {
		go func() {
			<-start
			_, err := inbox.PatchUserMemoryPreferences(ctx, "alice", patch)
			results <- err
		}()
	}
	close(start)
	for range patches {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	want := store.PersonalMemoryPreferences{DreamEnabled: true, MemoryAutoWrite: true, PostTurnExtractEnabled: false, Revision: 4}
	check := func(s *AgentMemoryInboxService) {
		t.Helper()
		if got, err := s.GetUserMemoryPreferences(ctx, "alice"); err != nil || got != want {
			t.Fatalf("expected merged preferences %+v, got %+v %v", want, got, err)
		}
		if got, err := s.GetUserMemoryPreferences(ctx, "bob"); err != nil || got != (store.PersonalMemoryPreferences{PostTurnExtractEnabled: true, Revision: 1}) {
			t.Fatalf("unexpected defaults for another user: %+v %v", got, err)
		}
		if users, err := s.ListDreamEnabledUsers(ctx); err != nil || !want.HygieneEnabled && len(users) != 0 || want.HygieneEnabled && (len(users) != 1 || users[0] != "alice") {
			t.Fatalf("unexpected dream users: %+v %v", users, err)
		}
	}
	check(inbox)
	check(open())
	if _, err := inbox.PatchUserMemoryPreferences(ctx, "alice", store.PersonalMemoryPreferencesPatch{ExpectedRevision: 4, HygieneEnabled: &on}); err != nil {
		t.Fatal(err)
	}
	want.Revision, want.DreamEnabled, want.HygieneEnabled = 5, false, true
	check(inbox)
	check(open())
	// 模拟临时文件不可写，内存、重启后的文件均需保留上一次成功结果。
	if err := os.Mkdir(inbox.prefsFile+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if err := inbox.SetUserDreamEnabled(ctx, "alice", false); err == nil {
		t.Fatal("write failure must propagate")
	}
	check(inbox)
	check(open())

	if err := os.WriteFile(inbox.prefsFile, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	broken := open()
	if got, err := broken.GetUserMemoryPreferences(ctx, "alice"); err == nil || got.PostTurnExtractEnabled {
		t.Fatalf("unreadable preferences must not re-enable extraction: %+v %v", got, err)
	}
	if err := broken.SetUserDreamEnabled(ctx, "bob", true); err == nil {
		t.Fatal("must not overwrite unreadable preferences")
	}
}

func TestInboxSerializesProposalAutoWriteAndDecision(t *testing.T) {
	ctx := t.Context()
	mem := NewAgentMemoryV2Service(nil, nil, "")
	inbox := NewAgentMemoryInboxService(nil, mem)
	mem.SetInboxService(inbox)
	rec := store.AgentPersonalMemoryRecord{Title: "回答偏好", Content: "先给结论", Confidence: 0.9}
	propose := func(uid string) store.AgentPersonalMemoryInboxRecord {
		t.Helper()
		item := store.AgentPersonalMemoryInboxRecord{
			UserID: uid, Title: rec.Title, Content: rec.Content, SourceSessionID: "s", SourceKind: store.MemorySourceKindAutoExtract,
		}
		if inserted, err := inbox.ProposeItem(ctx, &item); err != nil || !inserted {
			t.Fatalf("expected a proposal: %v %v", inserted, err)
		}
		return item
	}
	assertSkipped := func(uid string) {
		t.Helper()
		if got, err := inbox.WriteExtractedMemory(ctx, uid, "s", rec); err != nil || got != nil {
			t.Fatalf("expected duplicate to be skipped: %+v %v", got, err)
		}
	}
	pending := propose("alice")
	assertSkipped("alice")
	other, err := inbox.WriteExtractedMemory(ctx, "bob", "s", rec)
	if err != nil || other == nil || other.SourceKind != store.MemorySourceKindAutoExtract {
		t.Fatalf("another user's proposal must not block Bob: %+v %v", other, err)
	}
	if ok, err := inbox.ProposeItem(ctx, &store.AgentPersonalMemoryInboxRecord{
		UserID: "bob", Title: rec.Title, Content: rec.Content,
	}); err != nil || ok {
		t.Fatalf("existing memory must block proposal: %v %v", ok, err)
	}
	_, saved, err := inbox.DecideItem(ctx, "alice", pending.ID, "accept", pending.Revision)
	if err != nil || saved == nil || saved.SourceKind != store.MemorySourceKindAutoExtract {
		t.Fatalf("accept must preserve extraction source: %+v %v", saved, err)
	}
	assertSkipped("alice")
	if err := mem.DeletePersonalMemory(ctx, "alice", saved.ID); err != nil {
		t.Fatal(err)
	}
	assertSkipped("alice")
	rejected := propose("carol")
	if _, _, err := inbox.DecideItem(ctx, "carol", rejected.ID, "reject", rejected.Revision); err != nil {
		t.Fatal(err)
	}
	assertSkipped("carol")

	// 在提案与用户审批之间手动写入相同内容，审批应返回原记录，保留来源和版本。
	manual := propose("dan")
	existing, err := mem.WritePersonalMemory(ctx, "dan", rec)
	if err != nil {
		t.Fatal(err)
	}
	_, got, err := inbox.DecideItem(ctx, "dan", manual.ID, "accept", manual.Revision)
	if err != nil || got == nil || got.ID != existing.ID || got.Revision != existing.Revision || got.SourceKind != store.MemorySourceKindManual {
		t.Fatalf("accept must reuse the existing record: %+v %v", got, err)
	}
	if items, err := mem.ListPersonalMemories(ctx, "dan", ""); err != nil || len(items) != 1 {
		t.Fatalf("duplicate memory after accepting proposal: %+v %v", items, err)
	}
}

func TestInboxConcurrentAutoWriteAndProposal(t *testing.T) {
	ctx := t.Context()
	mem := NewAgentMemoryV2Service(nil, nil, "")
	inbox := NewAgentMemoryInboxService(nil, mem)
	ctxStart := make(chan struct{})
	const writers = 32
	type result struct {
		wrote bool
		err   error
	}
	results := make(chan result, writers)
	for n := range writers {
		go func() {
			<-ctxStart
			if n%2 == 0 {
				rec, err := inbox.WriteExtractedMemory(ctx, "u", "s", store.AgentPersonalMemoryRecord{Title: "T", Content: "C"})
				results <- result{rec != nil, err}
				return
			}
			added, err := inbox.ProposeItem(ctx, &store.AgentPersonalMemoryInboxRecord{UserID: "u", Title: " t ", Content: "c"})
			results <- result{added, err}
		}()
	}
	close(ctxStart)
	var writes int
	for range writers {
		res := <-results
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.wrote {
			writes++
		}
	}
	if writes != 1 {
		t.Fatalf("expected one write across inbox and formal memory, got %d", writes)
	}
	if pending, err := inbox.ListItems(ctx, "u", "pending", 5); err != nil {
		t.Fatal(err)
	} else if len(pending) == 1 {
		if _, _, err := inbox.DecideItem(ctx, "u", pending[0].ID, "accept", pending[0].Revision); err != nil {
			t.Fatal(err)
		}
	}
	if items, err := mem.ListPersonalMemories(ctx, "u", ""); err != nil || len(items) != 1 {
		t.Fatalf("expected exactly one record: %+v %v", items, err)
	}
}

func TestInboxAcceptFailureKeepsPending(t *testing.T) {
	ctx := t.Context()
	mem := NewAgentMemoryV2Service(nil, nil, filepath.Join(t.TempDir(), "memory.json"))
	inbox := NewAgentMemoryInboxService(nil, mem)
	item := store.AgentPersonalMemoryInboxRecord{UserID: "u", Title: "T", Content: "C"}
	if inserted, err := inbox.ProposeItem(ctx, &item); err != nil || !inserted {
		t.Fatalf("proposal: %v %v", inserted, err)
	}
	if err := os.Mkdir(mem.filePath+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := inbox.DecideItem(ctx, "u", item.ID, "accept", item.Revision); err == nil {
		t.Fatal("expected save error")
	}
	items, err := inbox.ListItems(ctx, "u", "pending", 5)
	if err != nil || len(items) != 1 || items[0].Revision != item.Revision {
		t.Fatalf("must keep proposal pending: %+v %v", items, err)
	}
	if saved, err := mem.ListPersonalMemories(ctx, "u", ""); err != nil || len(saved) != 0 {
		t.Fatalf("failed accept left a record: %+v %v", saved, err)
	}
	got, err := inbox.WriteExtractedMemory(ctx, "u", "s", store.AgentPersonalMemoryRecord{ID: "gone", Title: "T", Content: "new"})
	if !errors.Is(err, store.ErrNotFound) || got != nil {
		t.Fatalf("missing update target must not be recreated: %+v %v", got, err)
	}
}
