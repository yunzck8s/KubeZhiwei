package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestMemoryTurnEventsRespectActorOnReplay(t *testing.T) {
	turn := &LiveTurn{sessionID: "s", turnID: "t", ownerUserID: "system:investigate", actorUserID: "alice"}
	original := json.RawMessage(`{"session_id":"s","turn_id":"t","items":[{"id":"p","layer":"personal"},{"id":"e","layer":"experience"}]}`)
	for _, viewer := range []string{"bob", "", "system:investigate"} {
		if data := turn.MemoryEventForViewer(viewer, "memory_saved", original); data != nil {
			t.Fatalf("%q received a saved event", viewer)
		}
		var got struct {
			SessionID string                       `json:"session_id"`
			TurnID    string                       `json:"turn_id"`
			Items     []store.TurnMemoryRecallItem `json:"items"`
		}
		b := turn.MemoryEventForViewer(viewer, "memory_recalled", original)
		if err := json.Unmarshal(b, &got); err != nil || got.SessionID != "s" || got.TurnID != "t" || len(got.Items) != 1 || got.Items[0].ID != "e" {
			t.Fatalf("shared event = %s, err = %v", b, err)
		}
	}
	for _, event := range []string{"memory_recalled", "memory_saved"} {
		if got := turn.MemoryEventForViewer("alice", event, original); string(got) != string(original) {
			t.Fatalf("actor replay changed for %s", event)
		}
		for _, other := range []string{
			`{"session_id":"s","turn_id":"next","items":[{"layer":"personal"}]}`,
			`{"session_id":"other","turn_id":"t","items":[{"layer":"personal"}]}`,
			`{"session_id":"s","items":[{"layer":"personal"}]}`,
		} {
			if turn.MemoryEventForViewer("alice", event, json.RawMessage(other)) != nil {
				t.Fatalf("previous turn actor received %s from a different or unidentified turn", event)
			}
		}
	}
	for _, frame := range []string{`{"items":[{"layer":"personal"}]}`, `{"items":[{"layer":"unknown"}]}`, `{`} {
		if turn.MemoryEventForViewer("bob", "memory_recalled", json.RawMessage(frame)) != nil {
			t.Fatalf("unexpected shared event for %s", frame)
		}
	}
}

func TestMemoryTurnRollingUpgradeReplay(t *testing.T) {
	rt, _, _, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	const sid = "shared-memory"
	started, finish := make(chan struct{}), make(chan struct{})
	broker := newAgentTurnBroker(func(_ context.Context, _ *AgentChatRequest, _ func(string, json.RawMessage)) error {
		close(started)
		<-finish
		return nil
	}, nil)
	defer broker.Close()
	defer close(finish)
	turn, err := broker.Start(&AgentChatRequest{
		SessionID: sid, Message: "memory", OwnerUserID: "system:investigate", Kind: AgentSessionKindInvestigate,
		ExecutionScope: &AgentExecutionScope{UserID: "alice", AuthMode: AgentAuthModeInteractive},
	}, "Memory")
	if err != nil {
		t.Fatal(err)
	}
	<-started
	tid := turn.TurnID()
	frame := func(items string) json.RawMessage {
		return json.RawMessage(`{"session_id":"` + sid + `","turn_id":"` + tid + `","items":` + items + `}`)
	}
	recalls := frame(`[{"id":"private","layer":"personal"},{"id":"team","layer":"experience"}]`)
	saved := frame(`[{"id":"private","destination":"memory"}]`)
	ctx := t.Context()
	broker.PublishEvent(ctx, sid, tid, "memory_recalled", recalls)
	backlog, ch, unsub := broker.subscribeRemote(sid, tid)
	defer unsub()
	if len(backlog) == 0 || !bytes.Equal(backlog[len(backlog)-1].Data, recalls) {
		t.Fatal("new reader did not recover complete replay")
	}
	if turnEventCommand("memory_saved") == publishTurnEventCommand || turnEventCommand("memory_recalled") == publishTurnEventCommand {
		t.Fatal("legacy owners must not handle memory relays")
	}
	if err := broker.dispatchCtrlCommand(redisCtrlCommand{
		Kind: publishTurnEventCommand, SessionID: sid, TurnID: tid, Event: "memory_saved", EventData: saved,
	}); err == nil {
		t.Fatal("memory save accepted by the generic relay")
	}
	if err := broker.relayPublishEvent(ctx, "pod-a", sid, tid, "memory_saved", saved); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-ch:
		if ev.Event != "memory_saved" || !bytes.Equal(ev.Data, saved) {
			t.Fatal("new reader did not recover live save")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("live save timed out")
	}
	// 旧副本只解码 event 和 data，且不会再按操作者做过滤。
	raw, err := rt.Redis.Client().LRange(ctx, turnEventsRedisKey(sid, tid), 0, -1).Result()
	if err != nil || len(raw) < 2 {
		t.Fatalf("replay size=%d err=%v", len(raw), err)
	}
	for _, encoded := range raw[len(raw)-2:] {
		var legacy struct {
			Event string          `json:"event"`
			Data  json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal([]byte(encoded), &legacy); err != nil || bytes.Contains(legacy.Data, []byte("private")) {
			t.Fatalf("legacy reader received a private event or invalid JSON, err=%v", err)
		}
		if legacy.Event == "memory_recalled" && !bytes.Contains(legacy.Data, []byte("team")) {
			t.Fatal("legacy reader lost public experience")
		}
	}
	old, err := decodeRedisTurnEvent([]byte(`{"event":"memory_recalled","data":{"items":[]}}`))
	if err != nil || string(old.Data) != `{"items":[]}` {
		t.Fatalf("cannot read previous format: %v", err)
	}
}

func TestMemoryPostTurnScope(t *testing.T) {
	for _, name := range []string{"interactive", "readonly", "plan", "scope-plan", "watch", "unattended", "system", "different-user", "disabled", "non-ha", "no-write"} {
		t.Run(name, func(t *testing.T) {
			scope := &AgentExecutionScope{UserID: "owner", AuthMode: AgentAuthModeInteractive, AllowedMCPTools: []string{mcpToolPrefix + "personal_memory_write"}}
			req := &AgentChatRequest{ExecutionScope: scope}
			sess := &AgentSession{OwnerUserID: "owner"}
			switch name {
			case "readonly":
				scope.ReadOnlyCeiling = true
			case "plan":
				req.PermissionMode = "plan"
			case "scope-plan":
				scope.PermissionMode = "plan"
			case "watch":
				scope.AuthMode = AgentAuthModeWatch
			case "unattended":
				scope.PermissionMode = agentUnattendedPermissionMode
			case "system":
				sess.Kind = AgentSessionKindInvestigate
			case "different-user":
				scope.UserID = "other"
			case "disabled":
				req.MemoryDisabled = true
			case "non-ha":
				req.ExecutionScope = nil
			case "no-write":
				scope.AllowedMCPTools = nil
			}
			want := name == "interactive" || name == "readonly"
			if got := canExtractTurnMemory(req, scope, sess, "owner"); got != want {
				t.Fatalf("extract = %t, want %t", got, want)
			}
		})
	}
}

func TestMemoryExtractionUsesCurrentPersonalProvider(t *testing.T) {
	s, _, _, _, _ := setupMemoryV3TestAgent(t, "")
	p, err := s.Providers.Create(AgentProvider{
		ID: "personal-test", Name: "Mock", Template: "custom", OwnerScope: AgentProviderOwnerScopePersonal,
		OwnerUserID: "u-local", AuthStyle: AgentAuthAPIKey, BaseURL: "https://local-example.invalid", APIKey: "test-only", Enabled: true,
		Models: []AgentModel{{ID: "demo", Label: "Test", ContextWindow: 128000, EffortLevels: []string{AgentEffortLow}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, previous := range []string{"", "previous-provider"} {
		initial := &AgentSession{OwnerUserID: "u-local", ProviderID: previous}
		snapshot := memoryExtractionSession(initial, &AgentCredentials{ProviderID: p.ID, OwnerUserID: "u-local", Model: "demo"})
		creds := ResolveDirectLLMCredentials(s, snapshot)
		if initial.ProviderID != previous || len(creds) != 1 || creds[0].ProviderID != p.ID || creds[0].Model != "demo" {
			t.Fatalf("previous=%q, provider=%q, candidates=%d", previous, snapshot.ProviderID, len(creds))
		}
	}
}

func memoryLLMFixture(t *testing.T, result string, wait func()) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if wait != nil {
			wait()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]string{{"type": "text", "text": result}}})
	}))
	t.Cleanup(server.Close)
	return server
}

func TestMemoryDreamDeclineIsFinal(t *testing.T) {
	for _, result := range []string{`{"items":[]}`, `{"items":[{"action":"skip"}]}`, `{"items":[{"title":"Temporary","content":"Check redis","confidence":0.2}]}`} {
		server := memoryLLMFixture(t, result, nil)
		s, _, _, _, _ := setupMemoryV3TestAgent(t, server.URL)
		if run, err := s.DreamWorker.RunPersonalWithOptions(t.Context(), "uid", "", true); err != nil || run.ProposedCount != 0 || run.ScannedSessions != 0 {
			t.Fatalf("model decline %s produced a personal inbox item", result)
		}
	}
	server := memoryLLMFixture(t, `{"title":""}`, nil)
	s, _, _, _, _ := setupMemoryV3TestAgent(t, server.URL)
	if _, ok := buildSystemDreamDraft(context.Background(), s.DreamWorker, DreamSessionCandidate{}, "Redis timeout", "Check the Redis server connection"); ok {
		t.Fatal("model decline produced a system draft")
	}
}

func TestMemoryExtractionChecksDeletionAndLatestPreferences(t *testing.T) {
	for _, name := range []string{"deleted", "disabled", "auto-off", "pending-before-auto"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			started, resume := make(chan struct{}, 2), make(chan struct{})
			server := memoryLLMFixture(t, `{"items":[{"action":"create","title":"Reports","kind":"note","content":"Prefer short reports","entity_key":"preference/reports","evidence_quote":"prefer short reports","confidence":0.92}]}`, func() {
				started <- struct{}{}
				select {
				case <-resume:
				case <-time.After(5 * time.Second):
					t.Error("model timeout")
				}
			})
			s, mem, _, inbox, recalls := setupMemoryV3TestAgent(t, server.URL)
			s.Sessions.SetSidecarFS(nil)
			const uid = "owner"
			sess := s.Sessions.CreateWithOwner(uid, "Reports", "", s.Providers.List()[0].ID, "mock", "mock-model-1", "low")
			setPrefs := func(auto, extract bool) {
				t.Helper()
				on := auto && extract
				if _, err := inbox.PatchUserMemoryPreferences(ctx, uid, store.PersonalMemoryPreferencesPatch{AutoMemoryEnabled: &on}); err != nil {
					t.Fatal(err)
				}
			}
			setPrefs(name != "pending-before-auto", true)
			run := func(turn string) {
				extractV4ForTest(s, sess, uid, turn, "Please prefer short reports in the future", "Understood")
			}
			if name == "pending-before-auto" {
				run("one")
				if len(started) != 0 {
					t.Fatal("disabled extraction called the model")
				}
				item := store.AgentPersonalMemoryInboxRecord{UserID: uid, Title: "Reports", Kind: "note", Content: "Prefer short reports", SourceKind: store.MemorySourceKindAutoExtract}
				if ok, err := inbox.ProposeItem(ctx, &item); err != nil || !ok {
					t.Fatal(err)
				}
				setPrefs(true, true)
			}
			done := make(chan struct{})
			go func() { defer close(done); run("one") }()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("no model request")
			}
			switch name {
			case "deleted":
				s.Sessions.Delete(sess.ID)
			case "disabled":
				setPrefs(false, false)
			case "auto-off":
				setPrefs(false, true)
			}
			close(resume)
			<-done
			if name == "pending-before-auto" {
				setPrefs(true, true)
				run("two")
			}
			items, err := mem.ListPersonalMemories(ctx, uid, "")
			if err != nil || len(items) != 0 {
				t.Fatalf("unexpected automatic writes=%d, err=%v", len(items), err)
			}
			records, err := recalls.ListSessionTurnRecalls(ctx, sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			pending, err := inbox.ListItems(ctx, uid, "pending", 5)
			if err != nil {
				t.Fatal(err)
			}
			if name != "pending-before-auto" {
				if len(records) != 0 || len(pending) != 0 {
					t.Fatalf("stale recalls=%d pending=%d", len(records), len(pending))
				}
				return
			}
			if len(records) != 0 || len(pending) != 1 {
				t.Fatalf("recalls=%d pending=%d", len(records), len(pending))
			}
			_, promoted, err := inbox.DecideItem(ctx, uid, pending[0].ID, "accept", pending[0].Revision)
			if err != nil || promoted == nil || promoted.SourceKind != store.MemorySourceKindAutoExtract {
				t.Fatalf("wrong origin after promotion, err=%v", err)
			}
			if items, err = mem.ListPersonalMemories(ctx, uid, ""); err != nil || len(items) != 1 {
				t.Fatalf("memories=%d err=%v", len(items), err)
			}
		})
	}
}

func TestMemoryReferencePersistenceRollbackAndRetry(t *testing.T) {
	for _, kind := range []string{store.MemoryRefEventAdopt, store.MemoryRefEventDetailRead} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			_, mem, hybrid, _, _ := setupMemoryV3TestAgent(t, "")
			draft, err := mem.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{Title: "Report", Symptoms: "symptom", RootCause: "reason", Resolution: "fixed", AuthorUserID: "u", Applicability: "报表超时", VerificationSteps: "检查报表耗时"})
			if err != nil {
				t.Fatal(err)
			}
			pub, err := mem.PublishExperience(ctx, *draft)
			if err != nil {
				t.Fatal(err)
			}
			path := mem.filePath
			file := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(file, []byte("file"), 0600); err != nil {
				t.Fatal(err)
			}
			mem.filePath = filepath.Join(file, "state.json")
			ev := store.ExperienceReferenceEvent{ExperienceID: pub.ID, Revision: pub.Revision, UserID: "u", TurnID: "t", EventType: kind}
			// 失败的并发引用不得提前暴露去重键。每个请求都必须看到写入失败。
			failures := make(chan error, 12)
			for range cap(failures) {
				go func() {
					_, err := hybrid.RecordReference(ctx, ev)
					failures <- err
				}()
			}
			for range cap(failures) {
				if err := <-failures; err == nil {
					t.Error("failed persistence reported as success or duplicate")
				}
			}
			partial, err := mem.GetExperience(ctx, pub.ID)
			if err != nil || partial.HitCount != pub.HitCount || partial.LastReferencedAt != pub.LastReferencedAt || partial.ExpiresAt != pub.ExpiresAt || partial.VerifiedAt != pub.VerifiedAt {
				t.Fatalf("partial update after persistence failure, err=%v", err)
			}
			mem.filePath = path
			if ok, err := hybrid.RecordReference(ctx, ev); err != nil || !ok {
				t.Fatalf("retry failed %v", err)
			}
			after, err := mem.GetExperience(ctx, pub.ID)
			if err != nil || after.HitCount != pub.HitCount+1 || after.Revision != pub.Revision || after.UpdatedAt != pub.UpdatedAt {
				t.Fatalf("unexpected counters after retry, err=%v", err)
			}
		})
	}
}

func TestMemoryExperienceActivityAndReferencesSurviveRestart(t *testing.T) {
	ctx := t.Context()
	s, mem, hybrid, _, _ := setupMemoryV3TestAgent(t, "")
	draft, err := mem.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "Report", Symptoms: "symptom", RootCause: "reason", Resolution: "fixed", AuthorUserID: "u",
		Applicability: "报表超时", VerificationSteps: "检查报表耗时",
	})
	if err != nil {
		t.Fatal(err)
	}
	pub, err := mem.PublishExperience(ctx, *draft)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(120 * 24 * time.Hour).Truncate(time.Second)
	hybrid.nowFn = func() time.Time { return now }
	s.DreamWorker.nowFn = hybrid.nowFn
	checkStale := func(want bool) {
		t.Helper()
		items, err := s.DreamWorker.buildGovernanceSuggestions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		stale := false
		for _, item := range items {
			if item.ExperienceID == pub.ID && item.Kind == "stale" {
				stale = true
			}
		}
		if stale != want {
			t.Fatalf("stale=%t want %t", stale, want)
		}
	}
	checkStale(true)
	ev := store.ExperienceReferenceEvent{ExperienceID: pub.ID, Revision: pub.Revision, UserID: "u", TurnID: "t"}
	for _, kind := range []string{store.MemoryRefEventIrrelevant, store.MemoryRefEventAdopt} {
		ev.EventType = kind
		if ok, err := hybrid.RecordReference(ctx, ev); !ok || err != nil {
			t.Fatalf("first %s: recorded=%t err=%v", kind, ok, err)
		}
		checkStale(true) // expired entries cannot be renewed by feedback
	}
	if !lastExperienceActivity(pub.UpdatedAt, now.Format(time.RFC3339)).Equal(now) {
		t.Fatal("earlier reference masked a more recent edit")
	}
	reloaded := NewAgentMemoryV2Service(nil, nil, mem.filePath)
	for _, kind := range []string{store.MemoryRefEventIrrelevant, store.MemoryRefEventAdopt} {
		ev.EventType = kind
		if ok, err := reloaded.RecordExperienceReference(ctx, ev); ok || err != nil {
			t.Fatalf("replayed %s: recorded=%t err=%v", kind, ok, err)
		}
	}
	after, err := reloaded.GetExperience(ctx, pub.ID)
	if err != nil || after.HitCount != 0 || after.LastReferencedAt != pub.LastReferencedAt || after.ExpiresAt != pub.ExpiresAt {
		t.Fatalf("retry after restart changed reference, err=%v", err)
	}
	if err := reloaded.DeleteExperience(ctx, *after); err != nil || reloaded.referenceKeys[pub.ID] != nil {
		t.Fatalf("delete did not clear reference keys, err=%v", err)
	}
}

func TestMemoryDreamRechecksSourceAfterModel(t *testing.T) {
	for _, scenario := range []string{"deleted", "active", "disabled"} {
		t.Run(scenario, func(t *testing.T) {
			started, resume := make(chan struct{}), make(chan struct{})
			server := memoryLLMFixture(t, `{"title":"Redis","category":"database","symptoms":"timeouts","root_cause":"insufficient connections","resolution":"tune pool","confidence":0.9}`, func() {
				close(started)
				select {
				case <-resume:
				case <-time.After(5 * time.Second):
					t.Error("model wait timed out")
				}
			})
			s, _, _, inbox, _ := setupMemoryV3TestAgent(t, server.URL)
			s.Sessions.SetSidecarFS(nil)
			worker := s.DreamWorker
			if _, err := worker.RunPersonalSession(t.Context(), "owner", "  "); !errors.Is(err, store.ErrValidation) {
				t.Fatalf("empty target err=%v", err)
			}
			sess := s.Sessions.CreateWithOwner("owner", "Reports", AgentSessionKindInvestigate, "prov-mock-platform", "mock", "mock-model-1", "low")
			candidate := DreamSessionCandidate{Kind: AgentSessionKindInvestigate, SessionID: sess.ID, OwnerUserID: "owner", Title: "Reports", SummaryText: "Redis connection pool timeout"}
			allowSystemDream(worker, sess.ID)
			var active atomic.Bool
			worker.isActiveSession = func(string) bool { return active.Load() }
			run := &store.AgentMemoryDreamRunRecord{Scope: store.DreamScopeSystem}
			done := make(chan error, 1)
			go func() {
				done <- worker.proposeSystem(t.Context(), run, []DreamSessionCandidate{candidate})
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("no model request")
			}
			if scenario == "deleted" {
				s.Sessions.Delete(sess.ID)
			} else if scenario == "disabled" {
				s.MemoryRecalls.mu.Lock()
				s.MemoryRecalls.records[sess.ID]["denied"] = &store.AgentTurnMemoryRecallRecord{Policy: store.TurnMemoryPolicy{Disabled: true}}
				s.MemoryRecalls.mu.Unlock()
			} else {
				active.Store(true)
			}
			close(resume)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if rows, err := s.MemoryV2.SearchExperiencesFiltered(t.Context(), store.ExperienceListFilter{Status: store.ExperienceStatusDraft}); err != nil || len(rows) != 0 {
				t.Fatalf("source changed but saved %d drafts, err=%v", len(rows), err)
			}
			if rows, err := inbox.ListItems(t.Context(), "owner", "pending", 5); err != nil || len(rows) != 0 || run.ProposedCount != 0 {
				t.Fatalf("pending=%d, err=%v", len(rows), err)
			}
		})
	}
}

func TestMemoryReplayDropsUndoneVersionForNewSubscriber(t *testing.T) {
	s, _, _, _, _ := setupMemoryV3TestAgent(t, "")
	req := saveTurnMemoryWithTool(t, s, "t", "", "使用北京时区")
	data, err := json.Marshal(AgentMemorySavedEvent{SessionID: req.SessionID, TurnID: req.TurnID, Items: []store.TurnMemorySavedItem{
		{ID: req.ID, Revision: req.ExpectedRevision, Destination: "memory", Operation: store.MemoryOperationCreate},
	}})
	if err != nil {
		t.Fatal(err)
	}
	turn := &LiveTurn{actorUserID: "alice", done: true, events: []TurnEvent{{Event: "memory_saved", Data: data}, {Event: "done", Data: json.RawMessage(`{}`)}}}
	for _, undone := range []bool{false, true} {
		if undone {
			if err := s.UndoTurnMemory(t.Context(), "alice", req); err != nil {
				t.Fatal(err)
			}
		}
		backlog, _, unsub := turn.Subscribe()
		s.RefreshMemoryReplay(t.Context(), "alice", backlog)
		unsub()
		if (len(backlog[0].Data) == 0) != undone || string(backlog[1].Data) != "{}" || len(turn.events[0].Data) == 0 {
			t.Fatalf("replay visibility after undone=%t: %+v", undone, backlog)
		}
	}
}
