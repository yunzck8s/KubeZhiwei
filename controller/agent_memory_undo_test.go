package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestUndoTurnMemoryRoute(t *testing.T) {
	_, mem, _ := setupMemoryInboxTestRouter(t)
	const path = "/api/agent/memories/undo"
	if policy, ok := middle.LookupRoutePolicy(http.MethodPost, path); !ok || policy.Perm != "agent.chat" || policy.AltPlatformPerm != "" {
		t.Fatalf("missing self-only route policy: %+v", policy)
	}
	ctx := t.Context()
	saved, err := mem.WritePersonalMemory(ctx, "alice", store.AgentPersonalMemoryRecord{Title: "时区", Content: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Agent.MemoryRecalls.AppendTurnSaved(ctx, "s", "t", "alice", store.TurnMemorySavedItem{
		ID: saved.ID, Destination: "memory", Operation: saved.Operation, Revision: saved.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	request := func(uid string, chat bool, body string, status int) {
		t.Helper()
		principal := &store.Principal{
			User:                store.UserSummary{ID: uid, Status: store.UserStatusActive},
			PlatformPermissions: []string{"agent.settings.manage"},
		}
		if chat {
			principal.ClusterGrants = map[string]*store.ClusterGrant{"cluster": {ClusterPermissions: []string{"agent.chat"}}}
		}
		router := makePrincipalGin(principal)
		router.POST(path, Agent.UndoTurnMemory)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		if w.Code != status || status == http.StatusOK && !strings.Contains(w.Body.String(), `"data":{"undone":true}`) {
			t.Fatalf("POST %s by %s: %d %s, want %d", path, uid, w.Code, w.Body.String(), status)
		}
	}
	req := store.MemoryUndoRequest{SessionID: "s", TurnID: "t", ID: saved.ID, ExpectedRevision: saved.Revision}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	request("alice", false, string(body), http.StatusForbidden)
	request("bob", true, `{"user_id":"alice",`+string(body[1:]), http.StatusNotFound)
	for _, invalid := range []string{`{`, `{}`, `{"session_id":"s","turn_id":"t","id":"x","expected_revision":0}`, `{"session_id":"s","turn_id":" ","id":"x","expected_revision":1}`} {
		request("alice", true, invalid, http.StatusBadRequest)
	}
	req.ExpectedRevision++
	stale, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	request("alice", true, string(stale), http.StatusConflict)
	request("alice", true, string(body), http.StatusOK)
	request("alice", true, string(body), http.StatusConflict)
}
