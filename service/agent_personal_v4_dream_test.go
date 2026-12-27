package service

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestPersonalV4HygieneRateAndIsolation(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "mem.json")
	now := time.Now().UTC().Truncate(time.Second)
	open := func() (*AgentMemoryV2Service, *AgentMemoryInboxService, *AgentMemoryDreamWorker) {
		mem := NewAgentMemoryV2Service(nil, nil, file)
		inbox := NewAgentMemoryInboxService(nil, mem)
		mem.SetInboxService(inbox)
		w := NewAgentMemoryDreamWorker(nil, mem, nil, inbox, nil)
		w.nowFn = func() time.Time { return now }
		mem.nowFn, inbox.nowFn = w.nowFn, w.nowFn
		return mem, inbox, w
	}
	mem, inbox, w := open()
	on := true
	if _, err := inbox.PatchUserMemoryPreferences(ctx, "alice", store.PersonalMemoryPreferencesPatch{HygieneEnabled: &on}); err != nil {
		t.Fatal(err)
	}
	run := func(force bool) *store.AgentMemoryDreamRunRecord {
		t.Helper()
		r, err := w.RunPersonalWithOptions(ctx, "alice", "", force)
		if err != nil || r.ScannedSessions != 0 || r.ProposedCount != 0 {
			t.Fatalf("unexpected run: %+v %v", r, err)
		}
		return r
	}
	seedDueNote(t, mem, "bob")
	m := v4PersonalFixture()
	m.ActorKind, m.OperationID, m.Record.ExpiresAt = "user", "manual", now.Add(-time.Second).Format(time.RFC3339)
	if _, err := mem.MutatePersonalMemory(ctx, "alice", m); err != nil {
		t.Fatal(err)
	}
	m.ActorKind, m.Record.Kind, m.Record.EntityKey, m.OperationID = "auto_extract", "instruction", "style", "instruction"
	if _, err := mem.MutatePersonalMemory(ctx, "alice", m); err != nil {
		t.Fatal(err)
	}
	if r := run(false); r.Status != store.DreamStatusSkipped || r.ScannedMemories != 0 {
		t.Fatalf("manual, instruction or other user leaked: %+v", r)
	}
	m.Record.Kind, m.Record.EntityKey, m.OperationID = "note", "due", "due"
	if _, err := mem.MutatePersonalMemory(ctx, "alice", m); err != nil {
		t.Fatal(err)
	}
	if r := run(false); !strings.Contains(r.ErrorMsg, "10 分钟") {
		t.Fatalf("interval not honored: %+v", r)
	}
	now = now.Add(10 * time.Minute)
	if r := run(false); r.ArchivedCount != 1 || r.ScannedMemories != 1 || r.Status != store.DreamStatusSucceeded {
		t.Fatalf("due archive: %+v", r)
	}
	mem, inbox, w = open()
	m.Record.EntityKey, m.OperationID = "another", "another"
	if _, err := mem.MutatePersonalMemory(ctx, "alice", m); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if r := run(false); !strings.Contains(r.ErrorMsg, "24 小时") {
		t.Fatalf("lost persisted interval: %+v", r)
	}
	if r := run(true); r.ArchivedCount != 1 {
		t.Fatalf("force: %+v", r)
	}
	if rows, err := mem.ListPersonalMemoriesV4(ctx, "bob", "", "inactive"); err != nil || len(rows) != 1 || rows[0].Status != "active" {
		t.Fatalf("altered another user: %+v %v", rows, err)
	}
	prefs, err := inbox.GetUserMemoryPreferences(ctx, "alice")
	if err != nil || !prefs.HygieneEnabled {
		t.Fatalf("force changed preference: %+v %v", prefs, err)
	}
}

func TestPersonalV4HygieneGroupCAS(t *testing.T) {
	for _, scenario := range []string{"restore", "edit", "delete", "changed-before-merge"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			mem := NewAgentMemoryV2Service(nil, nil, filepath.Join(t.TempDir(), "mem.json"))
			inbox := NewAgentMemoryInboxService(nil, mem)
			mem.SetInboxService(inbox)
			w := NewAgentMemoryDreamWorker(nil, mem, nil, inbox, nil)
			m := v4PersonalFixture()
			m.SessionID, m.TurnID, m.Record.EntityKey = "same-session", "same-turn", ""
			first, err := mem.MutatePersonalMemory(ctx, "alice", m)
			if err != nil {
				t.Fatal(err)
			}
			// 模拟切换前反复投递产生的同源重复。正常入口不会创建第二条。
			second := *first
			second.ID = "second"
			mem.personalRevision++
			second.Revision = mem.personalRevision
			mem.personal[second.ID] = second
			if scenario == "changed-before-merge" {
				var change store.PersonalMemoryMutation
				change.SetHygieneGroup([]store.AgentPersonalMemoryRecord{*first, second})
				second.Revision++
				mem.personal[second.ID] = second
				if _, err := mem.MutatePersonalMemory(ctx, "alice", change); !errors.Is(err, store.ErrConflict) {
					t.Fatalf("stale merge: %v", err)
				}
				if mem.personal[first.ID].Revision != first.Revision {
					t.Fatal("partly merged")
				}
				return
			}
			run, err := w.RunPersonalWithOptions(ctx, "alice", "", true)
			if err != nil || run.MergedCount != 1 || run.Status != store.DreamStatusSucceeded {
				t.Fatalf("merge: %+v %v", run, err)
			}
			mem = NewAgentMemoryV2Service(nil, nil, mem.filePath)
			a, b := mem.personal[first.ID], mem.personal[second.ID]
			if a.Status != "active" || b.Status != "archived" || a.Revision == first.Revision || b.Revision == second.Revision {
				t.Fatal("incomplete merge")
			}
			ha, hb := mem.journal.Revisions[a.ID], mem.journal.Revisions[b.ID]
			if ha[len(ha)-1].OperationID != hb[len(hb)-1].OperationID || ha[len(ha)-1].Before.SourceSessionID != m.SessionID {
				t.Fatal("lost group identity or origin")
			}
			if scenario != "restore" {
				action := "delete"
				if scenario == "edit" {
					a.Content = "manual change"
					action = "user_edit"
				}
				if _, err := mem.MutatePersonalMemory(ctx, "alice", store.PersonalMemoryMutation{ActorKind: "user", Action: action, Record: a, ExpectedRevision: a.Revision}); err != nil {
					t.Fatal(err)
				}
			}
			_, err = mem.MutatePersonalMemory(ctx, "alice", store.PersonalMemoryMutation{ActorKind: "user", Action: "restore", Record: b, ExpectedRevision: b.Revision})
			if scenario == "restore" {
				if err != nil || mem.personal[b.ID].Status != "active" || !mem.personal[a.ID].UserEdited || mem.personal[a.ID].Revision == a.Revision {
					t.Fatalf("group restore: %v", err)
				}
			} else if !errors.Is(err, store.ErrConflict) || mem.personal[b.ID].Revision != b.Revision {
				t.Fatalf("changed sibling should block group restore: %v", err)
			}
		})
	}
}
