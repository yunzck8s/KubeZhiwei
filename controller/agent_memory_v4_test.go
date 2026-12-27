package controller

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestMemoryV4SelfService(t *testing.T) {
	_, mem, _ := setupMemoryInboxTestRouter(t)
	const path = "/api/agent/memories/personal"
	const prefs = "/api/agent/memories/dream/preference"
	actor := func(uid string) *gin.Engine {
		r := gin.New()
		r.Use(func(c *gin.Context) {
			middle.SetPrincipal(c, &store.Principal{User: store.UserSummary{ID: uid, Username: uid, Status: store.UserStatusActive}, IsSuperAdmin: uid == "bob", ClusterGrants: map[string]*store.ClusterGrant{"one": {ClusterPermissions: []string{"agent.chat"}}}})
			c.Next()
		})
		registerAgentMemoryInboxRoutes(r)
		r.GET(path, Agent.ListPersonalMemories)
		r.POST(path, Agent.CreatePersonalMemory)
		r.PUT(path+"/:id", Agent.UpdatePersonalMemory)
		r.DELETE(path+"/:id", Agent.DeletePersonalMemory)
		r.GET(path+"/:id/revisions", Agent.MemoryRevisions)
		r.POST(path+"/:id/rollback", Agent.RollbackMemory)
		r.POST(path+"/:id/restore", Agent.RestoreMemory)
		r.POST(path+"/:id/resolve-conflict", Agent.ResolveMemoryConflict)
		r.PUT("/api/agent/sessions/:id/memory", Agent.PutSessionMemory)
		return r
	}
	alice, bob := actor("alice"), actor("bob")
	request := func(r *gin.Engine, method, url, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s got %d, want %d %s", method, url, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	parse := func(response string) store.AgentPersonalMemoryRecord {
		t.Helper()
		var result struct {
			Data store.AgentPersonalMemoryRecord `json:"data"`
		}
		if json.Unmarshal([]byte(response), &result) != nil || result.Data.ID == "" || result.Data.Revision < 1 {
			t.Fatalf("invalid record %s", response)
		}
		return result.Data
	}
	request(alice, "GET", "/api/agent/memories/inbox", "", 404)
	request(alice, "PUT", prefs, `{"auto_memory_enabled":true}`, 400)
	request(alice, "PUT", prefs, `{"memory_auto_write":true}`, 400)
	request(alice, "PUT", prefs, `{"auto_memory_enabled":true,"expected_revision":1}`, 200)
	request(alice, "PUT", prefs, `{"hygiene_enabled":true,"expected_revision":1}`, 409)
	if body := request(alice, "PUT", prefs, `{"memory_auto_write":false}`, 200); !strings.Contains(body, `"auto_memory_enabled":false`) {
		t.Fatal(body)
	}
	sess := service.Agent.Sessions.CreateWithOwner("alice", "private", "", "", "", "", "")
	policy := "/api/agent/sessions/" + sess.ID + "/memory"
	request(bob, "PUT", policy, `{"memory_disabled":true,"expected_revision":1}`, 404)
	request(alice, "PUT", policy, `{"memory_disabled":true,"expected_revision":1}`, 200)
	request(alice, "PUT", policy, `{"memory_disabled":false,"expected_revision":1}`, 409)
	request(alice, "PUT", policy, `{"memory_disabled":false,"expected_revision":2}`, 200)
	for _, invalid := range []string{`{"content":"简要说明"}`, `{"kind":"note","title":" ","content":"简要说明"}`, `{"kind":"note","title":"报告"}`} {
		request(alice, "POST", path, invalid, 400)
	}
	create := `{"title":"报告","kind":"instruction","entity_key":"preference/report","content":"简要说明","operation_id":"one"}`
	first := parse(request(alice, "POST", path, create, 200))
	if !first.UserEdited || parse(request(alice, "POST", path, create, 200)).ID != first.ID {
		t.Fatal("manual protection or idempotency lost")
	}
	item := path + "/" + first.ID
	for _, scope := range []string{"", `,"cluster_scope":"one"`} {
		request(alice, "POST", path, `{"kind":"note","title":"alias","content":"order-api","entity_key":"service/order-api/alias"`+scope+"}", 400)
		request(alice, "PUT", item, fmt.Sprintf(`{"entity_key":"Service/order-api/alias","expected_revision":%d%s}`, first.Revision, scope), 400)
	}
	request(bob, "GET", item+"/revisions", "", 404)
	request(alice, "GET", item+"/revisions?limit=51", "", 400)
	request(alice, "PUT", item, `{"content":"错误"}`, 400)
	edited := parse(request(alice, "PUT", item, fmt.Sprintf(`{"content":"详细说明","expected_revision":%d}`, first.Revision), 200))
	request(alice, "DELETE", fmt.Sprintf("%s?expected_revision=%d", item, first.Revision), "", 409)
	rolled := parse(request(alice, "POST", item+"/rollback", fmt.Sprintf(`{"target_revision":%d,"expected_revision":%d}`, first.Revision, edited.Revision), 200))
	if rolled.Content != first.Content || rolled.Revision <= edited.Revision {
		t.Fatal("rollback failed")
	}
	proposal := rolled
	proposal.Content = "只输出表格"
	conflict, err := mem.MutatePersonalMemory(t.Context(), "alice", store.PersonalMemoryMutation{Record: proposal, ActorKind: store.MemorySourceKindAutoExtract, Action: "correct", ExpectedRevision: rolled.Revision})
	if err != nil || conflict.Status != "contested" {
		t.Fatal(conflict, err)
	}
	if response := request(alice, "GET", path+"?status=conflict", "", 200); !strings.Contains(response, "只输出表格") {
		t.Fatal("proposal missing")
	}
	kept := parse(request(alice, "POST", item+"/resolve-conflict", fmt.Sprintf(`{"decision":"keep_mine","expected_revision":%d}`, conflict.Revision), 200))
	if kept.Content != first.Content || !kept.UserEdited || kept.Status != "active" {
		t.Fatal("resolution failed")
	}
	inactive, err := mem.MutatePersonalMemory(t.Context(), "alice", store.PersonalMemoryMutation{Record: kept, ActorKind: store.MemorySourceKindAgentTool, Action: "invalidate", UserConfirmed: true, ExpectedRevision: kept.Revision})
	if err != nil || inactive.Status != "invalidated" {
		t.Fatalf("invalidated %v %v", inactive, err)
	}
	restore := fmt.Sprintf(`{"expected_revision":%d,"confirm_content":true,"operation_id":"restore"}`, inactive.Revision)
	request(bob, "POST", item+"/restore", restore, 404)
	restored := parse(request(alice, "POST", item+"/restore", restore, 200))
	replayed := parse(request(alice, "POST", item+"/restore", restore, 200))
	if restored.ExpiresAt == "" || restored.Revision != replayed.Revision || restored.ExpiresAt != replayed.ExpiresAt {
		t.Fatal("restore should set deadline once")
	}
	request(alice, "DELETE", fmt.Sprintf("%s?expected_revision=%d", item, restored.Revision), "", 200)
	request(alice, "GET", item+"/revisions", "", 404)
}

func TestMemoryV4FeedbackMatchesRecalledRevision(t *testing.T) {
	_, mem, _ := setupMemoryInboxTestRouter(t)
	uid := "owner"
	ctx := t.Context()
	r := makePrincipalGin(&store.Principal{User: store.UserSummary{ID: uid, Username: uid, Status: store.UserStatusActive}, IsSuperAdmin: true})
	draft, err := mem.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{Title: "checkout", Category: "kubernetes", Symptoms: "OOM", RootCause: "heap", Resolution: "fix", Applicability: "JVM", VerificationSteps: "monitor"})
	if err != nil {
		t.Fatal(err)
	}
	pub, err := mem.PublishExperience(ctx, *draft)
	if err != nil {
		t.Fatal(err)
	}
	sess := service.Agent.Sessions.CreateWithOwner(uid, "s", "", "", "", "", "")
	if err = service.Agent.MemoryRecalls.UpsertTurnRecalls(ctx, sess.ID, "t", uid, []store.TurnMemoryRecallItem{{Layer: "experience", ID: pub.ID, Revision: pub.Revision}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tid   string
		rev   int64
		code  int
		renew bool
	}{{"other", pub.Revision, 404, false}, {"t", pub.Revision + 1, 409, false}, {"t", pub.Revision, 200, true}, {"t", pub.Revision, 200, false}} {
		body := fmt.Sprintf(`{"session_id":%q,"turn_id":%q,"expected_revision":%d,"event_type":"adopt"}`, sess.ID, tc.tid, tc.rev)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/api/agent/experiences/"+pub.ID+"/reference", strings.NewReader(body)))
		if w.Code != tc.code || strings.Contains(w.Body.String(), `"renewed":true`) != tc.renew {
			t.Fatalf("case %+v returned %d %s", tc, w.Code, w.Body.String())
		}
	}
}
