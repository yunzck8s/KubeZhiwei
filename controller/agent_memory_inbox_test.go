package controller

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

func setupMemoryInboxTestRouter(t *testing.T) (*gin.Engine, *service.AgentMemoryV2Service, *service.AgentMemoryInboxService) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	savedAgent := service.Agent
	t.Cleanup(func() { service.Agent = savedAgent })
	dir := t.TempDir()
	service.InitAgentService(&config.AgentConfig{
		Enabled:      true,
		SessionsFile: filepath.Join(dir, "sessions.json"),
		SidecarURL:   "http://127.0.0.1:19192",
	})
	return nil, service.Agent.MemoryV2, service.Agent.MemoryInbox
}

func makePrincipalGin(p *store.Principal) *gin.Engine {
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if p != nil {
			middle.SetPrincipal(c, p)
		}
		c.Next()
	})
	registerAgentMemoryInboxRoutes(r)
	// Legacy handlers remain testable against archived records, without production routes.
	r.GET("/api/agent/memories/inbox", Agent.ListPersonalMemoryInbox)
	r.POST("/api/agent/memories/inbox/:id/decision", Agent.DecidePersonalMemoryInbox)
	return r
}

type dreamEntryReader struct {
	store.AgentSessionEntriesRepository
	reads []string
}

func (r *dreamEntryReader) ListEntries(_ context.Context, sid, uid string) ([]store.AgentSessionEntry, error) {
	r.reads = append(r.reads, uid+"/"+sid)
	return []store.AgentSessionEntry{{EntryType: "message", Payload: json.RawMessage(`{"role":"user","content":"网关出现 502 时优先检查 upstream"}`)}}, nil
}

type memoryPreferencePatchRepo struct {
	store.AgentMemoryInboxRepository
	userID string
	patch  store.PersonalMemoryPreferencesPatch
}

func (r *memoryPreferencePatchRepo) GetUserMemoryPreferences(context.Context, string) (store.PersonalMemoryPreferences, error) {
	return store.PersonalMemoryPreferences{}, errors.New("PUT 不应先读旧偏好")
}

func (r *memoryPreferencePatchRepo) PatchUserMemoryPreferences(_ context.Context, uid string, patch store.PersonalMemoryPreferencesPatch) (store.PersonalMemoryPreferences, error) {
	r.userID, r.patch = uid, patch
	return store.PersonalMemoryPreferences{DreamEnabled: true, MemoryAutoWrite: true, PostTurnExtractEnabled: false}, nil
}

func TestDreamPreferencePutPassesOnlySuppliedFields(t *testing.T) {
	_, mem, _ := setupMemoryInboxTestRouter(t)
	repo := &memoryPreferencePatchRepo{}
	service.Agent.MemoryInbox = service.NewAgentMemoryInboxService(repo, mem)
	router := makePrincipalGin(&store.Principal{
		User:          store.UserSummary{ID: "alice", Status: store.UserStatusActive},
		ClusterGrants: map[string]*store.ClusterGrant{"TST-1": {ClusterPermissions: []string{"agent.chat"}}},
	})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/agent/memories/dream/preference",
		strings.NewReader(`{"post_turn_extract_enabled":false,"user_id":"bob"}`)))
	var resp struct {
		Data store.PersonalMemoryPreferences `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil ||
		!resp.Data.DreamEnabled || !resp.Data.MemoryAutoWrite || resp.Data.PostTurnExtractEnabled {
		t.Fatalf("expected merged preferences, got %d %s", w.Code, w.Body.String())
	}
	p := repo.patch
	if repo.userID != "alice" || p.DreamEnabled != nil || p.MemoryAutoWrite != nil || p.PostTurnExtractEnabled == nil || *p.PostTurnExtractEnabled {
		t.Fatalf("unexpected preference patch: %s %+v", repo.userID, p)
	}
}

func TestDreamPreferenceAndTargetedRun(t *testing.T) {
	_, _, inbox := setupMemoryInboxTestRouter(t)
	const path = "/api/agent/memories/dream/preference"
	const run = "/api/agent/memories/dream/run"
	alice := makePrincipalGin(&store.Principal{
		User:          store.UserSummary{ID: "alice", Username: "alice", Status: store.UserStatusActive},
		ClusterGrants: map[string]*store.ClusterGrant{"TST-1": {ClusterPermissions: []string{"agent.chat"}}},
	})
	admin := makePrincipalGin(&store.Principal{User: store.UserSummary{ID: "bob", Status: store.UserStatusActive}, PlatformPermissions: []string{"agent.settings.manage"}})
	check := func(r *gin.Engine, method, url, body string, status int, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, url, strings.NewReader(body)))
		if w.Code != status || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%s %s %s: got %d %s", method, url, body, w.Code, w.Body.String())
		}
	}
	for _, method := range []string{"GET", "PUT"} {
		if p, ok := middle.LookupRoutePolicy(method, path); !ok || p.Perm != "agent.chat" || p.AltPlatformPerm != "" {
			t.Fatalf("missing self-only route policy: %+v", p)
		}
		check(admin, method, path, `{"dream_enabled":true}`, 403, "")
	}
	check(alice, "GET", path, "", 200, `"dream_enabled":false`)
	for _, invalid := range []string{`{}`, `{"dream_enabled":null}`, `{"dream_enabled":"false"}`} {
		check(alice, "PUT", path, invalid, 400, "")
	}
	entries := &dreamEntryReader{}
	service.Agent.SessionEntries = entries
	create := func(owner, kind string) string {
		return service.Agent.Sessions.CreateWithOwner(owner, "网关跳转故障", kind, "p", "provider", "m", "medium").ID
	}
	sid := create("alice", "")
	create("alice", "")
	body := func(sid string) string { return `{"scope":"personal","session_id":"` + sid + `"}` }
	check(alice, "POST", run, body(sid), 400, "")
	check(alice, "PUT", path, `{"dream_enabled":true,"user_id":"bob"}`, 400, "")
	check(alice, "GET", path, "", 200, `"hygiene_enabled":false`)
	if enabled, err := inbox.IsUserDreamEnabled(t.Context(), "bob"); err != nil || enabled {
		t.Fatalf("cross-user preference: %v %v", enabled, err)
	}
	for _, invalid := range []string{body("  "), `{"scope":"personal","session_id":null}`, `{"scope":"system","session_id":"x"}`} {
		check(alice, "POST", run, invalid, 400, "")
	}
	for _, invalid := range []string{"missing", create("bob", ""), create("alice", service.AgentSessionKindSchedule), create("alice", service.AgentSessionKindInvestigate)} {
		check(alice, "POST", run, body(invalid), 400, "")
	}
	check(alice, "POST", run, `{"scope":"personal","force":true}`, 200, `"proposed_count":0`)
	if len(entries.reads) != 0 {
		t.Fatalf("unexpected transcript access: %v", entries.reads)
	}
	check(alice, "PUT", path, `{"dream_enabled":false}`, 200, `"dream_enabled":false`)
	check(alice, "GET", path, "", 200, `"dream_enabled":false`)
}

func TestMemoryInboxSelfOnlyAndOptimisticConflict(t *testing.T) {
	_, memV2, inbox := setupMemoryInboxTestRouter(t)
	ctx := context.Background()

	aliceItem := store.AgentPersonalMemoryInboxRecord{
		UserID: "u-alice", Kind: store.PersonalMemoryKindNote,
		Title: "Alice Note", Content: "Prefer YAML diff before apply", Tags: []string{"ops"},
	}
	if inserted, err := inbox.ProposeItem(ctx, &aliceItem); err != nil || !inserted {
		t.Fatalf("seed alice inbox failed: %v %v", inserted, err)
	}

	alice := &store.Principal{
		User:          store.UserSummary{ID: "u-alice", Username: "alice", Status: store.UserStatusActive},
		ClusterGrants: map[string]*store.ClusterGrant{"TST-1": {ClusterPermissions: []string{"agent.chat"}}},
	}
	adminNoChat := &store.Principal{
		User:                store.UserSummary{ID: "u-admin", Username: "admin", Status: store.UserStatusActive},
		PlatformPermissions: []string{"agent.settings.manage"},
	}
	adminWithChat := &store.Principal{
		User:                store.UserSummary{ID: "u-admin2", Username: "admin2", Status: store.UserStatusActive},
		PlatformPermissions: []string{"agent.settings.manage"},
		ClusterGrants:       map[string]*store.ClusterGrant{"TST-1": {ClusterPermissions: []string{"agent.chat"}}},
	}

	// 1. Admin with only agent.settings.manage CANNOT access personal inbox (403)
	rAdmin := makePrincipalGin(adminNoChat)
	wAdmin := httptest.NewRecorder()
	rAdmin.ServeHTTP(wAdmin, httptest.NewRequest(http.MethodGet, "/api/agent/memories/inbox", nil))
	if wAdmin.Code != http.StatusForbidden {
		t.Fatalf("admin without agent.chat must get 403 on personal inbox, got %d", wAdmin.Code)
	}

	// 2. Admin WITH agent.chat still cannot read Alice's inbox even with ?user_id=u-alice
	rAdmin2 := makePrincipalGin(adminWithChat)
	wAdmin2 := httptest.NewRecorder()
	rAdmin2.ServeHTTP(wAdmin2, httptest.NewRequest(http.MethodGet, "/api/agent/memories/inbox?user_id=u-alice", nil))
	if wAdmin2.Code != http.StatusOK || strings.Contains(wAdmin2.Body.String(), "Alice Note") {
		t.Fatalf("admin must NOT view another user's inbox: code=%d body=%s", wAdmin2.Code, wAdmin2.Body.String())
	}

	// 3. Alice reads her own inbox
	rAlice := makePrincipalGin(alice)
	wList := httptest.NewRecorder()
	rAlice.ServeHTTP(wList, httptest.NewRequest(http.MethodGet, "/api/agent/memories/inbox", nil))
	if wList.Code != http.StatusOK || !strings.Contains(wList.Body.String(), "Alice Note") {
		t.Fatalf("alice list inbox failed: code=%d body=%s", wList.Code, wList.Body.String())
	}

	// 4. Stale expected_revision returns 409
	reqConflict := httptest.NewRequest(http.MethodPost, "/api/agent/memories/inbox/"+aliceItem.ID+"/decision", strings.NewReader(`{"decision":"accept","expected_revision":9}`))
	reqConflict.Header.Set("Content-Type", "application/json")
	wConflict := httptest.NewRecorder()
	rAlice.ServeHTTP(wConflict, reqConflict)
	if wConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale revision, got %d (%s)", wConflict.Code, wConflict.Body.String())
	}

	// 5. Accept promotes to agent_personal_memories
	reqAccept := httptest.NewRequest(http.MethodPost, "/api/agent/memories/inbox/"+aliceItem.ID+"/decision", strings.NewReader(`{"decision":"accept","expected_revision":1}`))
	reqAccept.Header.Set("Content-Type", "application/json")
	wAccept := httptest.NewRecorder()
	rAlice.ServeHTTP(wAccept, reqAccept)
	if wAccept.Code != http.StatusOK {
		t.Fatalf("accept failed: %d (%s)", wAccept.Code, wAccept.Body.String())
	}
	pms, _ := memV2.ListPersonalMemories(ctx, "u-alice", "")
	if len(pms) != 1 || pms[0].Title != "Alice Note" {
		t.Fatalf("expected promoted personal memory, got %+v", pms)
	}
}

func TestExperienceReferenceAndDreamAuth(t *testing.T) {
	_, memV2, _ := setupMemoryInboxTestRouter(t)
	ctx := context.Background()

	draft, _ := memV2.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "order-api OOMKilled", Category: "kubernetes",
		Symptoms: "OOMKilled", RootCause: "heap", Resolution: "resize",
		Applicability: "JVM 堆内存不足", VerificationSteps: "检查重启次数和内存使用率",
	})
	pub, _ := memV2.PublishExperience(ctx, *draft)

	alice := &store.Principal{
		User:          store.UserSummary{ID: "u-alice", Username: "alice", Status: store.UserStatusActive},
		ClusterGrants: map[string]*store.ClusterGrant{"TST-1": {ClusterPermissions: []string{"agent.chat"}}},
	}
	admin := &store.Principal{
		User:                store.UserSummary{ID: "u-admin", Username: "admin", Status: store.UserStatusActive},
		PlatformPermissions: []string{"agent.settings.manage"},
	}

	// 1. Reference event dedup
	rAlice := makePrincipalGin(alice)
	refBody := `{"turn_id":"t-1","event_type":"explicit_reference"}`
	req1 := httptest.NewRequest(http.MethodPost, "/api/agent/experiences/"+pub.ID+"/reference", strings.NewReader(refBody))
	req1.Header.Set("Content-Type", "application/json")
	w1 := httptest.NewRecorder()
	rAlice.ServeHTTP(w1, req1)
	if w1.Code != http.StatusOK || !strings.Contains(w1.Body.String(), `"recorded":true`) {
		t.Fatalf("1st reference failed: %d %s", w1.Code, w1.Body.String())
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/agent/experiences/"+pub.ID+"/reference", strings.NewReader(refBody))
	req2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	rAlice.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK || !strings.Contains(w2.Body.String(), `"recorded":false`) {
		t.Fatalf("duplicate reference should be false: %d %s", w2.Code, w2.Body.String())
	}

	// 1b. Cross-branch event_type cite/adopt accepted and deduped
	for _, evType := range []string{"cite", "adopt"} {
		body := `{"turn_id":"t-2","expected_revision":` + strconv.FormatInt(pub.Revision, 10) + `,"event_type":"` + evType + `"}`
		reqA := httptest.NewRequest(http.MethodPost, "/api/agent/experiences/"+pub.ID+"/reference", strings.NewReader(body))
		reqA.Header.Set("Content-Type", "application/json")
		wA := httptest.NewRecorder()
		rAlice.ServeHTTP(wA, reqA)
		if wA.Code != http.StatusOK || !strings.Contains(wA.Body.String(), `"recorded":true`) {
			t.Fatalf("1st %s reference failed: %d %s", evType, wA.Code, wA.Body.String())
		}
		reqB := httptest.NewRequest(http.MethodPost, "/api/agent/experiences/"+pub.ID+"/reference", strings.NewReader(body))
		reqB.Header.Set("Content-Type", "application/json")
		wB := httptest.NewRecorder()
		rAlice.ServeHTTP(wB, reqB)
		if wB.Code != http.StatusOK || !strings.Contains(wB.Body.String(), `"recorded":false`) {
			t.Fatalf("duplicate %s reference should be false: %d %s", evType, wB.Code, wB.Body.String())
		}
	}
	before, err := memV2.GetExperience(ctx, pub.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"event_type":"unknown_event"}`, `{"event_type":123}`, `{"event_type":null}`,
		`{"event_type":"adopt","turn_id":9}`, `{"session_id":false}`, `{"event_type":`, `{} {}`, `null`,
	} {
		reqBad := httptest.NewRequest(http.MethodPost, "/api/agent/experiences/"+pub.ID+"/reference", strings.NewReader(body))
		reqBad.Header.Set("Content-Type", "application/json")
		wBad := httptest.NewRecorder()
		rAlice.ServeHTTP(wBad, reqBad)
		if wBad.Code != http.StatusBadRequest {
			t.Fatalf("invalid reference %s must return 400, got %d (%s)", body, wBad.Code, wBad.Body.String())
		}
	}
	after, err := memV2.GetExperience(ctx, pub.ID)
	if err != nil || before.HitCount != after.HitCount || before.ExpiresAt != after.ExpiresAt {
		t.Fatalf("invalid reference changed counters or expiry, err=%v", err)
	}
	wDefault := httptest.NewRecorder()
	rAlice.ServeHTTP(wDefault, httptest.NewRequest(http.MethodPost, "/api/agent/experiences/"+pub.ID+"/reference", nil))
	if wDefault.Code != http.StatusOK || !strings.Contains(wDefault.Body.String(), `"recorded":true`) {
		t.Fatalf("missing body should record the default reference: %d %s", wDefault.Code, wDefault.Body.String())
	}

	// 2. Dream system scope forbidden for plain agent.chat
	reqSysDeny := httptest.NewRequest(http.MethodPost, "/api/agent/memories/dream/run", strings.NewReader(`{"scope":"system"}`))
	reqSysDeny.Header.Set("Content-Type", "application/json")
	wSysDeny := httptest.NewRecorder()
	rAlice.ServeHTTP(wSysDeny, reqSysDeny)
	if wSysDeny.Code != http.StatusForbidden {
		t.Fatalf("plain user must get 403 on system dream run, got %d", wSysDeny.Code)
	}
	wRunsDeny := httptest.NewRecorder()
	rAlice.ServeHTTP(wRunsDeny, httptest.NewRequest(http.MethodGet, "/api/agent/memories/dream/runs?scope=system", nil))
	if wRunsDeny.Code != http.StatusForbidden {
		t.Fatalf("plain user must get 403 on system dream runs, got %d", wRunsDeny.Code)
	}

	// 3. Personal dream allowed for self (skipped because dream_enabled=false by default)
	reqPers := httptest.NewRequest(http.MethodPost, "/api/agent/memories/dream/run", strings.NewReader(`{"scope":"personal"}`))
	reqPers.Header.Set("Content-Type", "application/json")
	wPers := httptest.NewRecorder()
	rAlice.ServeHTTP(wPers, reqPers)
	if wPers.Code != http.StatusOK || !strings.Contains(wPers.Body.String(), `"status":"skipped"`) {
		t.Fatalf("personal dream default opt-in should skip: %d %s", wPers.Code, wPers.Body.String())
	}

	// 4. Admin can run system dream and list system runs
	rAdmin := makePrincipalGin(admin)
	reqSysOK := httptest.NewRequest(http.MethodPost, "/api/agent/memories/dream/run", strings.NewReader(`{"scope":"system"}`))
	reqSysOK.Header.Set("Content-Type", "application/json")
	wSysOK := httptest.NewRecorder()
	rAdmin.ServeHTTP(wSysOK, reqSysOK)
	if wSysOK.Code != http.StatusOK {
		t.Fatalf("admin system dream run failed: %d %s", wSysOK.Code, wSysOK.Body.String())
	}
	var sysResp struct {
		Data store.AgentMemoryDreamRunRecord `json:"data"`
	}
	_ = json.Unmarshal(wSysOK.Body.Bytes(), &sysResp)
	if sysResp.Data.Scope != store.DreamScopeSystem || sysResp.Data.Status != store.DreamStatusSucceeded {
		t.Fatalf("unexpected system dream response: %+v", sysResp.Data)
	}
}

type unavailableDreamRepo struct {
	store.AgentMemoryInboxRepository
}

func (unavailableDreamRepo) CreateDreamRun(context.Context, *store.AgentMemoryDreamRunRecord) error {
	return errors.New("private database detail")
}

func TestDreamInternalFailureSanitized(t *testing.T) {
	_, mem, _ := setupMemoryInboxTestRouter(t)
	inbox := service.NewAgentMemoryInboxService(unavailableDreamRepo{}, mem)
	service.Agent.DreamWorker = service.NewAgentMemoryDreamWorker(service.Agent, mem, service.Agent.MemoryHybrid, inbox, nil)
	r := makePrincipalGin(&store.Principal{User: store.UserSummary{ID: "u-admin"}, ClusterGrants: map[string]*store.ClusterGrant{"TST-1": {ClusterPermissions: []string{"agent.chat"}}}, PlatformPermissions: []string{"agent.settings.manage"}})
	for _, scope := range []string{"system", "personal"} {
		req := httptest.NewRequest(http.MethodPost, "/api/agent/memories/dream/run", strings.NewReader(`{"scope":"`+scope+`"}`))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != 500 || strings.Contains(w.Body.String(), "private database detail") || !strings.Contains(w.Body.String(), `"data":null`) {
			t.Fatalf("unexpected response %d %s", w.Code, w.Body.String())
		}
	}
}

func TestMemoryV3PreferencesForceRunQuarantineAndIrrelevant(t *testing.T) {
	mockSidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"messages":[]}`))
	}))
	defer mockSidecar.Close()
	_, memV2, inbox := setupMemoryInboxTestRouter(t)
	savedAgent := service.Agent
	t.Cleanup(func() { service.Agent = savedAgent })
	service.InitAgentService(&config.AgentConfig{
		Enabled:      true,
		SessionsFile: filepath.Join(t.TempDir(), "sessions.json"),
		SidecarURL:   mockSidecar.URL,
	})
	memV2 = service.Agent.MemoryV2
	inbox = service.Agent.MemoryInbox
	ctx := context.Background()

	alice := makePrincipalGin(&store.Principal{
		User:          store.UserSummary{ID: "u-alice", Username: "alice", Status: store.UserStatusActive},
		ClusterGrants: map[string]*store.ClusterGrant{"TST-1": {ClusterPermissions: []string{"agent.chat"}}},
	})
	admin := makePrincipalGin(&store.Principal{
		User:                store.UserSummary{ID: "u-admin", Username: "admin", Status: store.UserStatusActive},
		PlatformPermissions: []string{"agent.settings.manage"},
	})
	// Mount quarantine route matching controller/router.go
	alice.POST("/api/agent/experiences/:id/quarantine", Agent.QuarantineExperience)
	admin.POST("/api/agent/experiences/:id/quarantine", Agent.QuarantineExperience)

	// 1. Preferences partial updates preserve omitted fields
	const prefPath = "/api/agent/memories/dream/preference"
	wGet := httptest.NewRecorder()
	alice.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, prefPath, nil))
	if wGet.Code != 200 || !strings.Contains(wGet.Body.String(), `"post_turn_extract_enabled":true`) || !strings.Contains(wGet.Body.String(), `"memory_auto_write":false`) {
		t.Fatalf("unexpected default prefs: %d %s", wGet.Code, wGet.Body.String())
	}
	wAuto := httptest.NewRecorder()
	alice.ServeHTTP(wAuto, httptest.NewRequest(http.MethodPut, prefPath, strings.NewReader(`{"auto_memory_enabled":true,"expected_revision":1}`)))
	if wAuto.Code != 200 || !strings.Contains(wAuto.Body.String(), `"memory_auto_write":true`) || !strings.Contains(wAuto.Body.String(), `"post_turn_extract_enabled":true`) || !strings.Contains(wAuto.Body.String(), `"dream_enabled":false`) {
		t.Fatalf("partial update memory_auto_write failed: %d %s", wAuto.Code, wAuto.Body.String())
	}
	wExtract := httptest.NewRecorder()
	alice.ServeHTTP(wExtract, httptest.NewRequest(http.MethodPut, prefPath, strings.NewReader(`{"post_turn_extract_enabled":false}`)))
	if wExtract.Code != 200 || !strings.Contains(wExtract.Body.String(), `"memory_auto_write":true`) || !strings.Contains(wExtract.Body.String(), `"post_turn_extract_enabled":false`) {
		t.Fatalf("partial update post_turn_extract_enabled must preserve memory_auto_write: %d %s", wExtract.Code, wExtract.Body.String())
	}
	for _, bad := range []string{`{}`, `{"memory_auto_write":null}`, `{"post_turn_extract_enabled":"no"}`} {
		wBad := httptest.NewRecorder()
		alice.ServeHTTP(wBad, httptest.NewRequest(http.MethodPut, prefPath, strings.NewReader(bad)))
		if wBad.Code != 400 {
			t.Fatalf("expected 400 for %s, got %d %s", bad, wBad.Code, wBad.Body.String())
		}
	}

	// 2. force=true personal dream runs when dream_enabled=false
	entries := &dreamEntryReader{}
	service.Agent.SessionEntries = entries
	sid := service.Agent.Sessions.CreateWithOwner("u-alice", "网关排障", "", "p", "provider", "m", "medium").ID
	wSkip := httptest.NewRecorder()
	alice.ServeHTTP(wSkip, httptest.NewRequest(http.MethodPost, "/api/agent/memories/dream/run", strings.NewReader(`{"scope":"personal"}`)))
	if wSkip.Code != 200 || !strings.Contains(wSkip.Body.String(), `"status":"skipped"`) {
		t.Fatalf("expected skip without force: %d %s", wSkip.Code, wSkip.Body.String())
	}
	wForce := httptest.NewRecorder()
	alice.ServeHTTP(wForce, httptest.NewRequest(http.MethodPost, "/api/agent/memories/dream/run", strings.NewReader(`{"scope":"personal","force":true}`)))
	if wForce.Code != 200 || !strings.Contains(wForce.Body.String(), `"status":"skipped"`) || !strings.Contains(wForce.Body.String(), `"proposed_count":0`) || len(entries.reads) != 0 {
		t.Fatalf("expected no work or raw history access with force=true: %d %s", wForce.Code, wForce.Body.String())
	}
	if en, _ := inbox.IsUserDreamEnabled(ctx, "u-alice"); en {
		t.Fatal("force=true must not mutate persisted dream_enabled")
	}

	// 3. Quarantine RBAC + 409 + irrelevant reference event
	if p, ok := middle.LookupRoutePolicy(http.MethodPost, "/api/agent/experiences/:id/quarantine"); !ok || p.Scope != middle.PolicyScopePlatform || p.Perm != "agent.settings.manage" {
		t.Fatalf("missing/invalid quarantine RBAC policy: %+v ok=%v", p, ok)
	}
	draft, _ := memV2.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "k8s evicted", Category: "kubernetes", Symptoms: "evicted", RootCause: "disk", Resolution: "gc", AuthorUserID: "u-bob",
		Applicability: "磁盘压力节点", VerificationSteps: "确认节点无磁盘告警",
	})
	pub, _ := memV2.PublishExperience(ctx, *draft)
	wIrr := httptest.NewRecorder()
	alice.ServeHTTP(wIrr, httptest.NewRequest(http.MethodPost, "/api/agent/experiences/"+pub.ID+"/reference", strings.NewReader(`{"turn_id":"t-irr","event_type":"irrelevant"}`)))
	if wIrr.Code != 200 || !strings.Contains(wIrr.Body.String(), `"recorded":true`) {
		t.Fatalf("irrelevant event failed: %d %s", wIrr.Code, wIrr.Body.String())
	}
	wQDeny := httptest.NewRecorder()
	alice.ServeHTTP(wQDeny, httptest.NewRequest(http.MethodPost, "/api/agent/experiences/"+pub.ID+"/quarantine", strings.NewReader(`{"expected_revision":2,"reason":"bad"}`)))
	if wQDeny.Code != http.StatusForbidden {
		t.Fatalf("non-admin quarantine must return 403, got %d", wQDeny.Code)
	}
	wQConflict := httptest.NewRecorder()
	admin.ServeHTTP(wQConflict, httptest.NewRequest(http.MethodPost, "/api/agent/experiences/"+pub.ID+"/quarantine", strings.NewReader(`{"expected_revision":99,"reason":"stale"}`)))
	if wQConflict.Code != http.StatusConflict {
		t.Fatalf("stale quarantine revision must return 409, got %d %s", wQConflict.Code, wQConflict.Body.String())
	}
	wQOK := httptest.NewRecorder()
	admin.ServeHTTP(wQOK, httptest.NewRequest(http.MethodPost, "/api/agent/experiences/"+pub.ID+"/quarantine", strings.NewReader(`{"expected_revision":`+strconv.FormatInt(pub.Revision, 10)+`,"reason":"contains Authorization: Bearer sk-test-secret-123"}`)))
	if wQOK.Code != 200 || !strings.Contains(wQOK.Body.String(), `"status":"quarantined"`) || strings.Contains(wQOK.Body.String(), "sk-test-secret-123") {
		t.Fatalf("quarantine failed: %d %s", wQOK.Code, wQOK.Body.String())
	}

	// 4. GetSession hydrates turn_memory_recalls keyed by turn_id
	_ = service.Agent.MemoryRecalls.UpsertTurnRecalls(ctx, sid, "turn-hyd-1", "u-alice", []store.TurnMemoryRecallItem{
		{ID: pub.ID, Layer: "experience", Kind: "experience", Title: "k8s evicted", Score: 0.92},
	})
	sessRouter := gin.New()
	sessRouter.Use(func(c *gin.Context) {
		middle.SetPrincipal(c, &store.Principal{
			User:          store.UserSummary{ID: "u-alice", Username: "alice", Status: store.UserStatusActive},
			ClusterGrants: map[string]*store.ClusterGrant{"TST-1": {ClusterPermissions: []string{"agent.chat"}}},
		})
		c.Next()
	})
	sessRouter.GET("/api/agent/session/detail", Agent.GetSession)
	wSess := httptest.NewRecorder()
	sessRouter.ServeHTTP(wSess, httptest.NewRequest(http.MethodGet, "/api/agent/session/detail?id="+sid, nil))
	if wSess.Code != 200 || !strings.Contains(wSess.Body.String(), `"turn_memory_recalls"`) || !strings.Contains(wSess.Body.String(), `"turn-hyd-1"`) {
		t.Fatalf("GetSession missing turn_memory_recalls: %d %s", wSess.Code, wSess.Body.String())
	}
}
