package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestMemoryV4HistoryForkAndToolReplay(t *testing.T) {
	const history = `{"status":"ok","messages":[
	  {"role":"user","text":"keep question"},
	  {"role":"assistant","text":"keep explanation","tools":[
	    {"id":"a","name":"mcp__kubea__personal_memory_read","input":{"key":"private-marker"}},
	    {"id":"b","name":"mcp__kubea__get_events","input":{"cluster":"keep-cluster"}}]},
	  {"role":"user","text":"","results":[
	    {"tool_use_id":"a","preview":"private-marker"},
	    {"tool_use_id":"b","preview":"keep-result"}]},
	  {"role":"assistant","text":"keep answer","tools":[{"id":"c","name":"search_troubleshooting_experience"}]},
	  {"role":"tool","text":"","results":[{"tool_use_id":"c","preview":"private-marker"}]}
	]}`
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(history))
	}))
	defer sidecar.Close()
	s := setupDualSidecarTestService(t, sidecar.URL, "test-only")
	parent := s.Sessions.CreateWithMeta("system:investigate", "test", AgentSessionKindInvestigate, "TST-1", "apps", "alert-1", "", "", "", "")
	if err := s.Sessions.TouchAfterTurn(parent.ID, "pi:history", "p", "P", "m", "high", 1, 1, 0); err != nil {
		t.Fatal(err)
	}
	raw, err := s.SessionMessagesAuthorized(t.Context(), parent.ID, SessionMessagesAuth{InternalPurpose: "fork_parent_context"})
	if err != nil {
		t.Fatal(err)
	}
	messages, historyErr, _, status, _ := ExtractSessionMessagesDetails(raw, true, false)
	if strings.Contains(string(messages), "private-marker") || !strings.Contains(string(messages), "keep-result") ||
		!strings.Contains(string(messages), "keep-cluster") || status != "ok" || historyErr != "" {
		t.Fatalf("history = %s, %s, %s", messages, historyErr, status)
	}
	fork := s.buildForkedParentContextPrompt(t.Context(), parent.ID)
	if strings.Contains(fork, "private-marker") || !strings.Contains(fork, "keep question") || !strings.Contains(fork, "keep answer") {
		t.Fatalf("fork = %s", fork)
	}
	var filter MemoryToolEventFilter
	for _, name := range []string{"personal_memory_list", "personal_memory_read", "personal_memory_write", "personal_memory_delete", "search_troubleshooting_experience", "propose_troubleshooting_experience"} {
		start := json.RawMessage(`{"id":"m","name":"mcp__kubea__` + name + `","input":{"x":"private-marker"}}`)
		if filter.Allow("tool_call_start", start) || !filter.Allow("tool_call_start", json.RawMessage(`{"id":"other","name":"Bash"}`)) ||
			filter.Allow("tool_call_result", json.RawMessage(`{"tool_use_id":"m","preview":"private-marker"}`)) ||
			!filter.Allow("tool_call_result", json.RawMessage(`{"tool_use_id":"other","preview":"keep"}`)) {
			t.Fatalf("tool pair mismatch: %s", name)
		}
	}
	if filter.Allow("tool_call_result", json.RawMessage(`{"tool_use_id":"orphan","preview":"private-marker"}`)) {
		t.Fatal("unmatched result leaked after reconnect")
	}
}

func TestMemoryV4ResolvedPolicyOnlyForTurnActor(t *testing.T) {
	s, mem, _, _, _ := setupMemoryV3TestAgent(t, "")
	ctx := t.Context()
	turn := &LiveTurn{sessionID: "shared", turnID: "one", actorUserID: "alice"}
	raw := json.RawMessage(`{"session_id":"shared","turn_id":"one","model":"test","memory_disabled":true,"policy_revision":8,"memory_warning":"private warning"}`)
	for _, viewer := range []string{"bob", "", "alice"} {
		frame := s.MemoryEventForSubscriber(ctx, turn, viewer, "resolved", raw)
		var info map[string]any
		if json.Unmarshal(frame, &info) != nil || info["model"] != "test" {
			t.Fatal("model lost")
		}
		for _, field := range []string{"memory_disabled", "policy_revision", "memory_warning"} {
			if _, ok := info[field]; ok != (viewer == "alice") {
				t.Fatalf("policy field %s for %q", field, viewer)
			}
		}
	}
	turn.turnID = "two"
	if strings.Contains(string(s.MemoryEventForSubscriber(ctx, turn, "alice", "resolved", raw)), "private warning") {
		t.Fatal("old turn projection")
	}
	mem.snapshotErr = store.ErrConflict
	policy := &turnMemoryPolicy{platform: PlatformPolicySnapshot{Content: "platform"}, warning: "已有提醒"}
	prompt := s.turnMemoryPrompt(ctx, policy, &AgentExecutionScope{UserID: "alice"}, "", "query", nil)
	if !strings.Contains(prompt, "platform") || !strings.Contains(policy.warning, "已有提醒") || !strings.Contains(policy.warning, "未能读取个人记忆") {
		t.Fatalf("silent layer failure %q, %q", policy.warning, prompt)
	}
}

func TestMemoryV4ReplayChecksSessionPolicyAndCurrentVersion(t *testing.T) {
	s, mem, _, inbox, _ := setupMemoryV3TestAgent(t, "")
	ctx := t.Context()
	session := s.Sessions.CreateWithOwner("alice", "private", "", "", "", "", "")
	turn := &LiveTurn{sessionID: session.ID, turnID: "t", actorUserID: "alice", ownerUserID: "alice"}
	draft, err := mem.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "report", AuthorUserID: "alice", Symptoms: "timeout", Applicability: "导出大报表",
		RootCause: "未建索引", Resolution: "建立索引", VerificationSteps: "检查执行计划",
	})
	if err != nil {
		t.Fatal(err)
	}
	proposal, _ := json.Marshal(map[string]any{"experience_id": draft.ID, "experience": draft})
	if s.MemoryEventForSubscriber(ctx, turn, "bob", "experience_proposed", proposal) != nil ||
		s.MemoryEventForSubscriber(ctx, turn, "alice", "experience_proposed", proposal) == nil {
		t.Fatal("proposal must remain private to the current author")
	}
	pub, err := mem.PublishExperience(ctx, *draft)
	if err != nil {
		t.Fatal(err)
	}
	recall, _ := json.Marshal(map[string]any{"session_id": session.ID, "turn_id": "t",
		"items": []store.TurnMemoryRecallItem{{ID: pub.ID, Layer: "experience", Revision: pub.Revision}}})
	visible := func() bool { return len(s.MemoryEventForSubscriber(ctx, turn, "alice", "memory_recalled", recall)) > 0 }
	if !visible() {
		t.Fatal("missing applicable team recall")
	}
	disabled := true
	policy, err := inbox.SessionPolicy(ctx, "alice", session.ID, &disabled, 0)
	if err != nil || visible() {
		t.Fatalf("disabled session replayed a memory event: %v", err)
	}
	disabled = false
	if _, err := inbox.SessionPolicy(ctx, "alice", session.ID, &disabled, policy.Revision); err != nil || !visible() {
		t.Fatalf("explicit re-enable: %v", err)
	}
	pub.Applicability = "每日报表"
	if _, err := mem.UpdateExperience(ctx, *pub); err != nil || visible() {
		t.Fatalf("stale recall after edit: %v", err)
	}
}
