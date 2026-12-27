package controller

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

func setupZhiweiControllerTestService(t *testing.T) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	savedAgent := service.Agent
	t.Cleanup(func() {
		if service.Agent != nil {
			service.Agent.Close()
		}
		service.Agent = savedAgent
	})
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SidecarURL:          "http://127.0.0.1:19999",
		SidecarToken:        "sidecar-tok",
		MCPToken:            "mcp-tok",
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar_settings.json"),
	})
}

func performParamReq(p *store.Principal, method, target, body string, handler gin.HandlerFunc, paramKeys ...string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	c.Request = req
	if p != nil {
		middle.SetPrincipal(c, p)
	}
	for i := 0; i+1 < len(paramKeys); i += 2 {
		c.Params = append(c.Params, gin.Param{Key: paramKeys[i], Value: paramKeys[i+1]})
	}
	handler(c)
	return w
}

func TestZhiweiControllerProvidersSharingPrefsForkMemoriesAndExperiences(t *testing.T) {
	setupZhiweiControllerTestService(t)
	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat", "alert.read"}},
	})
	bob := makeCtrlPrincipal("u-bob", "bob", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	platAdmin := makeCtrlPrincipal("u-admin", "admin", false, nil)
	platAdmin.PlatformPermissions = []string{"agent.settings.manage"}

	// 1. Alice creates a personal provider -> forced owner_scope=personal & owner_user_id=u-alice
	wCreate := performParamReq(alice, http.MethodPost, "/api/agent/providers", `{
		"template":"deepseek","name":"Alice DS","api_key":"sk-alice-key-123","owner_scope":"platform"
	}`, Agent.CreateProvider)
	if wCreate.Code != http.StatusOK {
		t.Fatalf("Alice CreateProvider failed: %d %s", wCreate.Code, wCreate.Body.String())
	}
	var createResp struct {
		Data service.AgentProvider `json:"data"`
	}
	_ = json.Unmarshal(wCreate.Body.Bytes(), &createResp)
	pAliceID := createResp.Data.ID
	if createResp.Data.OwnerScope != service.AgentProviderOwnerScopePersonal || createResp.Data.OwnerUserID != "u-alice" {
		t.Fatalf("non-admin provider must stay personal owned by alice: %+v", createResp.Data)
	}

	// Admin creates a platform provider
	wPlat := performParamReq(platAdmin, http.MethodPost, "/api/agent/providers", `{
		"template":"deepseek","name":"Plat DS","api_key":"sk-plat-secret","share_mode":"all_users"
	}`, Agent.CreateProvider)
	if wPlat.Code != http.StatusOK {
		t.Fatalf("Admin CreateProvider failed: %d %s", wPlat.Code, wPlat.Body.String())
	}
	var platResp struct {
		Data service.AgentProvider `json:"data"`
	}
	_ = json.Unmarshal(wPlat.Body.Bytes(), &platResp)
	pPlatID := platResp.Data.ID

	// Bob cannot update/delete Alice's or Platform provider (403)
	if w := performParamReq(bob, http.MethodPut, "/api/agent/providers?id="+pAliceID, `{"name":"hijack"}`, Agent.UpdateProvider); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Bob updating Alice provider, got %d", w.Code)
	}
	if w := performParamReq(bob, http.MethodDelete, "/api/agent/providers?id="+pPlatID, "", Agent.DeleteProvider); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Bob deleting platform provider, got %d", w.Code)
	}

	// Alice configures sharing + quota pool + Bob quota share
	wShare := performParamReq(alice, http.MethodPut, "/api/agent/providers/"+pAliceID+"/sharing", `{
		"share_mode":"specific_users",
		"shared_models":["deepseek-v4-flash"],
		"pool":{"quota_mode":"cost","currency":"CNY","quota_limit":50,"period":"monthly","output_weight":4,"enabled":true},
		"shares":[{"target_user_id":"u-bob","quota_mode":"turns","currency":"CNY","quota_limit":10,"period":"daily","output_weight":4,"enabled":true}]
	}`, Agent.PutProviderSharing, "id", pAliceID)
	if wShare.Code != http.StatusOK {
		t.Fatalf("PutProviderSharing failed: %d %s", wShare.Code, wShare.Body.String())
	}

	// Bob lists providers -> sees Plat DS (platform) and Alice DS (shared, with my_quota & redacted base_url/api_key)
	wBobList := performParamReq(bob, http.MethodGet, "/api/agent/providers", "", Agent.ListProviders)
	if wBobList.Code != http.StatusOK {
		t.Fatalf("Bob ListProviders failed: %d %s", wBobList.Code, wBobList.Body.String())
	}
	var listResp struct {
		Data struct {
			Providers []service.VisibleAgentProvider `json:"providers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(wBobList.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Data.Providers) != 2 {
		t.Fatalf("expected 2 providers for Bob (Plat DS + Alice DS), got %d: %+v", len(listResp.Data.Providers), listResp.Data.Providers)
	}
	for _, vp := range listResp.Data.Providers {
		if vp.APIKey != "" || vp.BaseURL != "" {
			t.Fatalf("non-owner provider leaked credentials/base_url: %+v", vp)
		}
		if vp.ID == pAliceID && (vp.Ownership != "shared" || vp.MyQuota == nil || vp.MyQuota.Limit != 10) {
			t.Fatalf("shared Alice DS projection/my_quota mismatch: %+v", vp)
		}
	}

	// Alice views provider usage analytics -> exact OwnerShareAnalytics shape
	_, _ = service.Agent.Quota.RecordStepUsage(context.Background(), service.StepUsageInput{
		StepID: "ctrl-step-1", ProviderID: pAliceID, CallerUserID: "u-bob", SessionID: "s1", TurnID: "t1",
		ModelID: "deepseek-v4-flash", InputTokens: 1000, OutputTokens: 100,
	})
	wUsage := performParamReq(alice, http.MethodGet, "/api/agent/providers/"+pAliceID+"/usage", "", Agent.GetProviderUsageAnalytics, "id", pAliceID)
	if wUsage.Code != http.StatusOK || !strings.Contains(wUsage.Body.String(), `"total_weighted_tokens"`) || !strings.Contains(wUsage.Body.String(), `"turns":1`) {
		t.Fatalf("GetProviderUsageAnalytics mismatch: %d %s", wUsage.Code, wUsage.Body.String())
	}

	// 2. Preferences CRUD
	wPutPref := performParamReq(bob, http.MethodPut, "/api/agent/preferences", `{"subagent_enabled":true,"subagent_provider_id":"`+pAliceID+`","subagent_model_id":"deepseek-v4-flash","subagent_effort":"low"}`, Agent.PutPreferences)
	if wPutPref.Code != http.StatusOK {
		t.Fatalf("PutPreferences failed: %d %s", wPutPref.Code, wPutPref.Body.String())
	}
	wGetPref := performParamReq(bob, http.MethodGet, "/api/agent/preferences", "", Agent.GetPreferences)
	if wGetPref.Code != http.StatusOK || !strings.Contains(wGetPref.Body.String(), "deepseek-v4-flash") {
		t.Fatalf("GetPreferences failed: %d %s", wGetPref.Code, wGetPref.Body.String())
	}

	// 3. Fork system investigate session -> private session for Alice; reject forking personal session
	invSess := service.Agent.Sessions.CreateWithMeta("system:investigate", "告警分诊：HighCPU", service.AgentSessionKindInvestigate, "TST-1", "prod", "a1", pPlatID, "Plat DS", "deepseek-v4-pro", "high")
	wFork := performParamReq(alice, http.MethodPost, "/api/agent/sessions/"+invSess.ID+"/fork", "", Agent.ForkSession, "id", invSess.ID)
	if wFork.Code != http.StatusOK {
		t.Fatalf("ForkSession failed: %d %s", wFork.Code, wFork.Body.String())
	}
	var forkResp struct {
		Data service.AgentSession `json:"data"`
	}
	_ = json.Unmarshal(wFork.Body.Bytes(), &forkResp)
	if forkResp.Data.OwnerUserID != "u-alice" || forkResp.Data.ForkedFromSessionID != invSess.ID {
		t.Fatalf("ForkSession output mismatch: %+v", forkResp.Data)
	}
	previewCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	middle.SetPrincipal(previewCtx, alice)
	if !canReadForkParent(previewCtx, &forkResp.Data) {
		t.Fatal("fork owner with alert.read must be able to preview the parent")
	}
	revokedAlice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	middle.SetPrincipal(previewCtx, revokedAlice)
	if canReadForkParent(previewCtx, &forkResp.Data) {
		t.Fatal("fork owner without alert.read must not receive new parent context")
	}
	if wForkPersonal := performParamReq(alice, http.MethodPost, "/api/agent/sessions/"+forkResp.Data.ID+"/fork", "", Agent.ForkSession, "id", forkResp.Data.ID); wForkPersonal.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when forking personal session, got %d", wForkPersonal.Code)
	}

	// 4. Personal memory isolation
	wMemCreate := performParamReq(alice, http.MethodPost, "/api/agent/memories/personal", `{"kind":"instruction","title":"Alice 规则","content":"先看日志"}`, Agent.CreatePersonalMemory)
	if wMemCreate.Code != http.StatusOK {
		t.Fatalf("CreatePersonalMemory failed: %d %s", wMemCreate.Code, wMemCreate.Body.String())
	}
	var memResp struct {
		Data store.AgentPersonalMemoryRecord `json:"data"`
	}
	_ = json.Unmarshal(wMemCreate.Body.Bytes(), &memResp)
	if wBobMem := performParamReq(bob, http.MethodDelete, "/api/agent/memories/personal/"+memResp.Data.ID, "", Agent.DeletePersonalMemory, "id", memResp.Data.ID); wBobMem.Code != http.StatusNotFound {
		t.Fatalf("Bob must not delete Alice personal memory, got %d", wBobMem.Code)
	}

	// 5. Experiences lifecycle & Layer 1 memory read/write isolation
	wExp := performParamReq(alice, http.MethodPost, "/api/agent/experiences", `{"title":"DNS 抖动","symptoms":"timeout","root_cause":"conntrack 满","resolution":"扩容 conntrack","applicability":"节点连接跟踪表已满","verification_steps":"确认 DNS 成功率恢复"}`, Agent.CreateExperience)
	if wExp.Code != http.StatusOK {
		t.Fatalf("CreateExperience failed: %d %s", wExp.Code, wExp.Body.String())
	}
	var expResp struct {
		Data store.AgentTroubleshootingExperienceRecord `json:"data"`
	}
	_ = json.Unmarshal(wExp.Body.Bytes(), &expResp)
	if wPubDenied := performParamReq(alice, http.MethodPost, "/api/agent/experiences/"+expResp.Data.ID+"/publish", "", Agent.PublishExperience, "id", expResp.Data.ID); wPubDenied.Code != http.StatusForbidden {
		t.Fatalf("non-admin must get 403 on PublishExperience, got %d", wPubDenied.Code)
	}
	wPub := performParamReq(platAdmin, http.MethodPost, "/api/agent/experiences/"+expResp.Data.ID+"/publish", experienceRevisionJSON(expResp.Data.Revision), Agent.PublishExperience, "id", expResp.Data.ID)
	if wPub.Code != http.StatusOK {
		t.Fatalf("PublishExperience failed: %d %s", wPub.Code, wPub.Body.String())
	}
	published := readExperienceResponse(t, wPub)
	if wDepDenied := performParamReq(alice, http.MethodPost, "/api/agent/experiences/"+expResp.Data.ID+"/deprecate", "", Agent.DeprecateExperience, "id", expResp.Data.ID); wDepDenied.Code != http.StatusForbidden {
		t.Fatalf("non-admin must get 403 on DeprecateExperience, got %d", wDepDenied.Code)
	}
	if wDepOK := performParamReq(platAdmin, http.MethodPost, "/api/agent/experiences/"+expResp.Data.ID+"/deprecate", experienceRevisionJSON(published.Revision), Agent.DeprecateExperience, "id", expResp.Data.ID); wDepOK.Code != http.StatusOK {
		t.Fatalf("admin DeprecateExperience failed: %d %s", wDepOK.Code, wDepOK.Body.String())
	}
	if wMemWriteDenied := performParamReq(alice, http.MethodPut, "/api/agent/memory/claude-md", `{"content":"hack"}`, Agent.PutClaudeMd); wMemWriteDenied.Code != http.StatusForbidden {
		t.Fatalf("agent.chat user must get 403 on PutClaudeMd, got %d", wMemWriteDenied.Code)
	}

	// 6. Internal LLM Router fail-closed 401 via full Gin router + TokenAuth()
	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)
	req := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/nonexistent-turn-tok/v1/messages", strings.NewReader(`{"model":"__kubea_main__"}`))
	req.Header.Set("Authorization", "Bearer bogus")
	wRouter := httptest.NewRecorder()
	r.ServeHTTP(wRouter, req)
	if wRouter.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on invalid internal llm-router token via InitApiRouter, got %d: %s", wRouter.Code, wRouter.Body.String())
	}
}

type failingZhiweiPrefsRepo struct{}

func (f *failingZhiweiPrefsRepo) GetPreferences(context.Context, string) (*store.UserAIPreferencesRecord, error) {
	return nil, errors.New("pg connection refused secret_dsn=postgres://user:pass@10.0.0.1")
}

func (f *failingZhiweiPrefsRepo) UpsertPreferences(context.Context, *store.UserAIPreferencesRecord) error {
	return errors.New("pg write failed")
}

func (f *failingZhiweiPrefsRepo) UpsertLastModel(context.Context, string, string, string, string) error {
	return errors.New("pg write failed")
}

func TestZhiweiReviewHardening_AdminPersonalProviderIsolationPendingTurnPrefsAndSSE(t *testing.T) {
	setupZhiweiControllerTestService(t)
	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	bob := makeCtrlPrincipal("u-bob", "bob", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	platAdmin := makeCtrlPrincipal("u-admin", "admin", false, nil)
	platAdmin.PlatformPermissions = []string{"agent.settings.manage"}
	superAdmin := makeCtrlPrincipal("u-super", "super", true, nil)

	// 1. Alice creates a personal provider -> even platAdmin & superAdmin MUST get 403 on all 6 governance/mutation endpoints
	wCreate := performParamReq(alice, http.MethodPost, "/api/agent/providers", `{
		"template":"deepseek","name":"Alice Private","api_key":"sk-alice-priv-999"
	}`, Agent.CreateProvider)
	if wCreate.Code != http.StatusOK {
		t.Fatalf("CreateProvider failed: %d %s", wCreate.Code, wCreate.Body.String())
	}
	var createResp struct {
		Data service.AgentProvider `json:"data"`
	}
	_ = json.Unmarshal(wCreate.Body.Bytes(), &createResp)
	pAliceID := createResp.Data.ID

	for _, actor := range []*store.Principal{platAdmin, superAdmin} {
		if w := performParamReq(actor, http.MethodPut, "/api/agent/providers?id="+pAliceID, `{"name":"admin-hijack"}`, Agent.UpdateProvider); w.Code != http.StatusForbidden {
			t.Fatalf("admin %s UpdateProvider on personal provider must return 403, got %d", actor.User.ID, w.Code)
		}
		if w := performParamReq(actor, http.MethodDelete, "/api/agent/providers?id="+pAliceID, "", Agent.DeleteProvider); w.Code != http.StatusForbidden {
			t.Fatalf("admin %s DeleteProvider on personal provider must return 403, got %d", actor.User.ID, w.Code)
		}
		if w := performParamReq(actor, http.MethodPost, "/api/agent/providers/fetch-models", `{"id":"`+pAliceID+`"}`, Agent.FetchProviderModels); w.Code != http.StatusForbidden {
			t.Fatalf("admin %s FetchProviderModels on personal provider must return 403, got %d", actor.User.ID, w.Code)
		}
		if w := performParamReq(actor, http.MethodGet, "/api/agent/providers/"+pAliceID+"/sharing", "", Agent.GetProviderSharing, "id", pAliceID); w.Code != http.StatusForbidden {
			t.Fatalf("admin %s GetProviderSharing on personal provider must return 403, got %d", actor.User.ID, w.Code)
		}
		if w := performParamReq(actor, http.MethodPut, "/api/agent/providers/"+pAliceID+"/sharing", `{"share_mode":"all_users"}`, Agent.PutProviderSharing, "id", pAliceID); w.Code != http.StatusForbidden {
			t.Fatalf("admin %s PutProviderSharing on personal provider must return 403, got %d", actor.User.ID, w.Code)
		}
		if w := performParamReq(actor, http.MethodGet, "/api/agent/providers/"+pAliceID+"/usage", "", Agent.GetProviderUsageAnalytics, "id", pAliceID); w.Code != http.StatusForbidden {
			t.Fatalf("admin %s GetProviderUsageAnalytics on personal provider must return 403, got %d", actor.User.ID, w.Code)
		}
	}

	// 2. PutPreferences partial update preserves subagent_enabled=false and subagent_model_id
	if w := performParamReq(alice, http.MethodPut, "/api/agent/preferences", `{
		"subagent_enabled":false,"subagent_provider_id":"`+pAliceID+`","subagent_model_id":"deepseek-v4-flash","subagent_effort":"low"
	}`, Agent.PutPreferences); w.Code != http.StatusOK {
		t.Fatalf("PutPreferences initial failed: %d %s", w.Code, w.Body.String())
	}
	wPatch := performParamReq(alice, http.MethodPut, "/api/agent/preferences", `{
		"last_provider_id":"`+pAliceID+`","last_model_id":"deepseek-v4-pro","last_effort":"high"
	}`, Agent.PutPreferences)
	if wPatch.Code != http.StatusOK {
		t.Fatalf("PutPreferences partial failed: %d %s", wPatch.Code, wPatch.Body.String())
	}
	var prefResp struct {
		Data store.UserAIPreferencesRecord `json:"data"`
	}
	_ = json.Unmarshal(wPatch.Body.Bytes(), &prefResp)
	if prefResp.Data.SubagentEnabled || prefResp.Data.SubagentModelID != "deepseek-v4-flash" || prefResp.Data.LastModelID != "deepseek-v4-pro" {
		t.Fatalf("PutPreferences partial merge clobbered subagent fields: %+v", prefResp.Data)
	}

	// 3. ForkSession returns 404 when session does not exist
	if wFork404 := performParamReq(alice, http.MethodPost, "/api/agent/sessions/s-not-found/fork", "", Agent.ForkSession, "id", "s-not-found"); wFork404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing ForkSession, got %d %s", wFork404.Code, wFork404.Body.String())
	}

	// 4. Unpersisted pending-* live turn RBAC + 404 when neither session nor turn exists
	blocked := make(chan struct{})
	origRunner := service.Agent.Runner
	service.Agent.Runner = &blockingTestRunner{release: blocked}
	defer func() {
		service.Agent.Runner = origRunner
	}()
	autoTurn, err := service.Turns.Start(&service.AgentChatRequest{
		Message:     "pending turn test",
		OwnerUserID: "u-alice",
		ProviderID:  pAliceID,
		ModelID:     "deepseek-v4-pro",
		Effort:      service.AgentEffortHigh,
	}, "pending turn test")
	if err != nil {
		close(blocked)
		t.Fatalf("Turns.Start failed: %v", err)
	}
	// Manually register a deterministic pending-* key on Turns to verify AttachChat/StopChat/ConfirmTool RBAC before resolved
	pendingKey := "pending-rbac-test-1"
	detTurn, err := service.Turns.Start(&service.AgentChatRequest{
		SessionID:   pendingKey,
		Message:     "pending turn test",
		OwnerUserID: "u-alice",
	}, "pending turn test")
	if err != nil {
		close(blocked)
		t.Fatalf("Turns.Start with pendingKey failed: %v", err)
	}
	if wBobStop := performParamReq(bob, http.MethodPost, "/api/agent/chat/stop", `{"session_id":"`+pendingKey+`"}`, Agent.StopChat); wBobStop.Code != http.StatusForbidden {
		close(blocked)
		t.Fatalf("Bob StopChat on Alice's unpersisted pending turn must return 403, got %d %s", wBobStop.Code, wBobStop.Body.String())
	}
	if wBobConfirm := performParamReq(bob, http.MethodPost, "/api/agent/chat/confirm", `{"session_id":"`+pendingKey+`","tool_use_id":"tu-1","decision":"allow"}`, Agent.ConfirmTool); wBobConfirm.Code != http.StatusForbidden {
		close(blocked)
		t.Fatalf("Bob ConfirmTool on Alice's unpersisted pending turn must return 403, got %d %s", wBobConfirm.Code, wBobConfirm.Body.String())
	}
	if wMissingStop := performParamReq(bob, http.MethodPost, "/api/agent/chat/stop", `{"session_id":"s-does-not-exist"}`, Agent.StopChat); wMissingStop.Code != http.StatusNotFound {
		close(blocked)
		t.Fatalf("StopChat on non-existent session/turn must return 404, got %d %s", wMissingStop.Code, wMissingStop.Body.String())
	}
	close(blocked)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (!autoTurn.Done() || !detTurn.Done()) {
		time.Sleep(10 * time.Millisecond)
	}
	// Drain any pending run_done events before subscribing in Step 5
	time.Sleep(20 * time.Millisecond)

	// 5. StreamUserEvents emits runs_snapshot + run_updated + run_done + quota_alert
	r := gin.New()
	r.GET("/api/agent/events", func(c *gin.Context) {
		middle.SetPrincipal(c, alice)
		Agent.StreamUserEvents(c)
	})
	srv := httptest.NewServer(r)
	defer srv.Close()

	ctxReq, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	sseReq, _ := http.NewRequestWithContext(ctxReq, http.MethodGet, srv.URL+"/api/agent/events", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()

	br := bufio.NewReader(sseResp.Body)
	readOneEvent := func() (string, string) {
		var ev, data string
		for {
			line, rerr := br.ReadString('\n')
			line = strings.TrimRight(line, "\r\n")
			if line == "" && ev != "" {
				return ev, data
			}
			if strings.HasPrefix(line, "event: ") {
				ev = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") {
				data = strings.TrimPrefix(line, "data: ")
			}
			if rerr != nil {
				return ev, data
			}
		}
	}
	ev0, _ := readOneEvent()
	if ev0 != "runs_snapshot" {
		t.Fatalf("expected initial runs_snapshot event, got %q", ev0)
	}
	service.Agent.UserEvents.PublishRunEvent(context.Background(), "run_updated", service.AgentRunSummary{
		SessionID: "s-sse-1", Title: "SSE", Status: "waiting_confirm", PendingConfirms: 2, OwnerUserID: "u-alice", StartedAt: time.Now().Format(time.RFC3339),
	})
	ev1, data1 := readOneEvent()
	if ev1 != "run_updated" || !strings.Contains(data1, `"pending_confirms":2`) {
		t.Fatalf("expected run_updated with pending_confirms=2, got %q %s", ev1, data1)
	}
	service.Agent.UserEvents.PublishRunEvent(context.Background(), "run_done", service.AgentRunSummary{
		SessionID: "s-sse-1", Title: "SSE", Status: "done", OwnerUserID: "u-alice", StartedAt: time.Now().Format(time.RFC3339),
	})
	ev2, _ := readOneEvent()
	if ev2 != "run_done" {
		t.Fatalf("expected run_done event, got %q", ev2)
	}
	service.Agent.UserEvents.PublishQuotaAlert(context.Background(), "u-alice", map[string]any{
		"provider_id": pAliceID, "code": "quota_exhausted", "message": "额度不足",
	})
	ev3, data3 := readOneEvent()
	if ev3 != "quota_alert" || !strings.Contains(data3, `"quota_alert"`) || !strings.Contains(data3, `"provider_id"`) {
		t.Fatalf("expected structured quota_alert event, got %q %s", ev3, data3)
	}
	service.Agent.UserEvents.PublishTurnCostReconciled(context.Background(), service.TurnCostReconciledEvent{
		SessionID: "s-sse-1", TurnID: "t-sse-1", OwnerUserID: "u-alice",
		TotalCostUSD: 0.35, CostUSD: 0.35, CostStatus: service.TurnCostStatusPriced, CostIncomplete: false,
	})
	ev4, data4 := readOneEvent()
	if ev4 != "turn_cost_reconciled" || !strings.Contains(data4, `"turn_id":"t-sse-1"`) || !strings.Contains(data4, `"cost_incomplete":false`) || !strings.Contains(data4, `"total_cost_usd":0.35`) {
		t.Fatalf("expected flat turn_cost_reconciled event matching Web contract, got %q %s", ev4, data4)
	}

	// 6. 500 error redaction: GetPreferences failure must NOT leak raw DSN/err.Error()
	service.Agent.Prefs = service.NewAgentPrefsService(&failingZhiweiPrefsRepo{}, "")
	w500 := performParamReq(alice, http.MethodGet, "/api/agent/preferences", "", Agent.GetPreferences)
	if w500.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on failing prefs repo, got %d", w500.Code)
	}
	if strings.Contains(w500.Body.String(), "secret_dsn") || strings.Contains(w500.Body.String(), "connection refused") {
		t.Fatalf("500 response leaked internal error details: %s", w500.Body.String())
	}
}

type blockingTestRunner struct {
	release <-chan struct{}
}

func (b *blockingTestRunner) Name() string { return "blocking-test-runner" }

func (b *blockingTestRunner) RunChatStream(ctx context.Context, _ any, _ func(service.AgentSSEEvent) error) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.release:
		return nil
	}
}

func (b *blockingTestRunner) AbortTurn(context.Context, string, string) error { return nil }

func TestZhiweiReviewFixes_ControllerSecurityAndContracts(t *testing.T) {
	setupZhiweiControllerTestService(t)
	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	bob := makeCtrlPrincipal("u-bob", "bob", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	platAdmin := makeCtrlPrincipal("u-admin", "admin", false, nil)
	platAdmin.PlatformPermissions = []string{"agent.settings.manage"}

	// 1. Admin creates a disabled private platform provider -> must stay visible in admin ListProviders?include_platform=true,
	//    and disappear in ?scope=personal.
	wPlat := performParamReq(platAdmin, http.MethodPost, "/api/agent/providers", `{
		"template":"deepseek","name":"Plat Private Disabled","api_key":"sk-plat-1",
		"owner_scope":"platform","share_mode":"private","enabled":false
	}`, Agent.CreateProvider)
	if wPlat.Code != http.StatusOK {
		t.Fatalf("admin CreateProvider failed: %d %s", wPlat.Code, wPlat.Body.String())
	}
	var platResp struct {
		Data service.AgentProvider `json:"data"`
	}
	_ = json.Unmarshal(wPlat.Body.Bytes(), &platResp)

	wAdminManage := performParamReq(platAdmin, http.MethodGet, "/api/agent/providers?view=manage&scope=platform", "", Agent.ListProviders)
	if wAdminManage.Code != http.StatusOK || !strings.Contains(wAdminManage.Body.String(), platResp.Data.ID) || !strings.Contains(wAdminManage.Body.String(), `"share_summary"`) {
		t.Fatalf("admin ListProviders?view=manage missing disabled private platform provider or share_summary: %d %s", wAdminManage.Code, wAdminManage.Body.String())
	}
	wAdminChat := performParamReq(platAdmin, http.MethodGet, "/api/agent/providers?view=chat&include_platform=true", "", Agent.ListProviders)
	if wAdminChat.Code != http.StatusOK || strings.Contains(wAdminChat.Body.String(), platResp.Data.ID) {
		t.Fatalf("admin ListProviders?view=chat should hide disabled private platform provider: %d %s", wAdminChat.Code, wAdminChat.Body.String())
	}
	wPersonalOnly := performParamReq(platAdmin, http.MethodGet, "/api/agent/providers?scope=personal", "", Agent.ListProviders)
	if wPersonalOnly.Code != http.StatusOK || strings.Contains(wPersonalOnly.Body.String(), platResp.Data.ID) {
		t.Fatalf("ListProviders?scope=personal leaked platform provider: %d %s", wPersonalOnly.Code, wPersonalOnly.Body.String())
	}

	// 2. Non-admin FetchProviderModels with owner_scope=platform & private IP -> coerced to personal & SSRF-blocked.
	wFetchSSRF := performParamReq(alice, http.MethodPost, "/api/agent/providers/fetch-models", `{
		"template":"custom","base_url":"http://10.0.0.5:8080/v1","api_key":"sk-probe","owner_scope":"platform"
	}`, Agent.FetchProviderModels)
	if wFetchSSRF.Code == http.StatusOK {
		t.Fatalf("expected non-admin FetchProviderModels to private IP to fail, got 200: %s", wFetchSSRF.Body.String())
	}

	// 3. Experience draft/publish/cluster_scope-clear, visibility isolation and stale revisions.
	wExpCreate := performParamReq(alice, http.MethodPost, "/api/agent/experiences", `{
		"title":"Alice Draft Exp","category":"pod","cluster_scope":"TST-1","symptoms":"s","root_cause":"r","resolution":"fix",
		"applicability":"Pod 启动故障","verification_steps":"确认 Pod 已 Ready"
	}`, Agent.CreateExperience)
	if wExpCreate.Code != http.StatusOK {
		t.Fatalf("Alice CreateExperience failed: %d %s", wExpCreate.Code, wExpCreate.Body.String())
	}
	var expResp struct {
		Data store.AgentTroubleshootingExperienceRecord `json:"data"`
	}
	_ = json.Unmarshal(wExpCreate.Body.Bytes(), &expResp)
	expID := expResp.Data.ID
	expURL := "/api/agent/experiences/" + expID

	// Non-admin Bob cannot see Alice's draft.
	wBobList := performParamReq(bob, http.MethodGet, "/api/agent/experiences", "", Agent.ListExperiences)
	if strings.Contains(wBobList.Body.String(), expID) {
		t.Fatalf("Bob should not see Alice's draft experience: %s", wBobList.Body.String())
	}

	// Non-admin Alice cannot publish via PUT status or PublishExperience.
	expEdit := fmt.Sprintf(`{"title":"Alice Updated Draft","status":"published","cluster_scope":"","expected_revision":%d}`, expResp.Data.Revision)
	wTamper := performParamReq(alice, http.MethodPut, expURL, expEdit, Agent.UpdateExperience, "id", expID)
	if wTamper.Code != http.StatusOK {
		t.Fatalf("Alice UpdateExperience failed: %d %s", wTamper.Code, wTamper.Body.String())
	}
	var expAfterPut struct {
		Data store.AgentTroubleshootingExperienceRecord `json:"data"`
	}
	_ = json.Unmarshal(wTamper.Body.Bytes(), &expAfterPut)
	if expAfterPut.Data.Status != store.ExperienceStatusDraft || expAfterPut.Data.ClusterScope != "" || expAfterPut.Data.Revision <= expResp.Data.Revision {
		t.Fatalf("expected draft status preserved and cluster_scope cleared, got %+v", expAfterPut.Data)
	}

	wAlicePub := performParamReq(alice, http.MethodPost, "/api/agent/experiences/"+expID+"/publish", "", Agent.PublishExperience, "id", expID)
	if wAlicePub.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin PublishExperience, got %d", wAlicePub.Code)
	}

	if stalePub := performParamReq(platAdmin, http.MethodPost, expURL+"/publish", experienceRevisionJSON(expResp.Data.Revision), Agent.PublishExperience, "id", expID); stalePub.Code != http.StatusConflict {
		t.Fatalf("expected 409 publishing stale revision, got %d: %s", stalePub.Code, stalePub.Body.String())
	}
	if staleEdit := performParamReq(alice, http.MethodPut, expURL, expEdit, Agent.UpdateExperience, "id", expID); staleEdit.Code != http.StatusConflict {
		t.Fatalf("expected 409 editing stale revision, got %d: %s", staleEdit.Code, staleEdit.Body.String())
	}
	if staleDelete := performParamReq(alice, http.MethodDelete, fmt.Sprintf("%s?expected_revision=%d", expURL, expResp.Data.Revision), "", Agent.DeleteExperience, "id", expID); staleDelete.Code != http.StatusConflict {
		t.Fatalf("expected 409 deleting stale revision, got %d: %s", staleDelete.Code, staleDelete.Body.String())
	}
	if unreviewedPub := performParamReq(platAdmin, http.MethodPost, expURL+"/publish", "", Agent.PublishExperience, "id", expID); unreviewedPub.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 publishing without a review revision, got %d", unreviewedPub.Code)
	}
	wAdminPub := performParamReq(platAdmin, http.MethodPost, expURL+"/publish", experienceRevisionJSON(expAfterPut.Data.Revision), Agent.PublishExperience, "id", expID)
	if wAdminPub.Code != http.StatusOK {
		t.Fatalf("expected 200 on admin PublishExperience(draft), got %d: %s", wAdminPub.Code, wAdminPub.Body.String())
	}
	published := readExperienceResponse(t, wAdminPub)
	wDep := performParamReq(platAdmin, http.MethodPost, expURL+"/deprecate", experienceRevisionJSON(published.Revision), Agent.DeprecateExperience, "id", expID)
	deprecated := readExperienceResponse(t, wDep)
	wRepub := performParamReq(platAdmin, http.MethodPost, expURL+"/publish", experienceRevisionJSON(deprecated.Revision), Agent.PublishExperience, "id", expID)
	if wRepub.Code != http.StatusOK {
		t.Fatalf("expected 200 restoring deprecated experience to published, got %d: %s", wRepub.Code, wRepub.Body.String())
	}
	if repub := readExperienceResponse(t, wRepub); repub.Status != store.ExperienceStatusPublished {
		t.Fatalf("expected restored status published, got %q", repub.Status)
	}
	wAdminCreate := performParamReq(platAdmin, http.MethodPost, "/api/agent/experiences", `{"title":"Admin Proposal","status":"published","author_user_id":"u-bob"}`, Agent.CreateExperience)
	adminDraft := readExperienceResponse(t, wAdminCreate)
	if adminDraft.Status != store.ExperienceStatusDraft || adminDraft.AuthorUserID != platAdmin.User.ID {
		t.Fatalf("expected a draft owned by the authenticated caller, got %+v", adminDraft)
	}

	// 4. Analytics ?period=daily honored cleanly.
	wUsage := performParamReq(platAdmin, http.MethodGet, "/api/agent/providers/"+platResp.Data.ID+"/usage?period=daily", "", Agent.GetProviderUsageAnalytics, "id", platResp.Data.ID)
	if wUsage.Code != http.StatusOK || !strings.Contains(wUsage.Body.String(), `"period":"daily"`) {
		t.Fatalf("expected 200 period=daily analytics, got %d: %s", wUsage.Code, wUsage.Body.String())
	}

	// 5. Internal LLM Router skipped by PlatformAuditMiddleware (no body buffering or audit event recorded).
	savedAudit := service.PlatformAudit
	t.Cleanup(func() { service.PlatformAudit = savedAudit })
	service.InitPlatformAudit(filepath.Join(t.TempDir(), "platform-audit.json"))
	r := gin.New()
	r.Use(middle.PlatformAuditMiddleware())
	r.POST("/api/agent/internal/llm-router/:turnToken/*path", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	reqRouter := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/tok-secret-123/v1/messages", strings.NewReader(`{"model":"x"}`))
	reqRouter.Header.Set("Content-Type", "application/json")
	wRouter := httptest.NewRecorder()
	r.ServeHTTP(wRouter, reqRouter)
	if wRouter.Code != http.StatusOK {
		t.Fatalf("expected 200 on dummy llm-router route, got %d", wRouter.Code)
	}
	if total, _ := service.PlatformAudit.List("", "", "", 1, 100); total != 0 {
		t.Fatalf("llm-router request must not emit platform audit record (got total=%d)", total)
	}
}

func experienceRevisionJSON(revision int64) string {
	return fmt.Sprintf(`{"expected_revision":%d}`, revision)
}

func readExperienceResponse(t *testing.T, response *httptest.ResponseRecorder) store.AgentTroubleshootingExperienceRecord {
	t.Helper()
	var decoded struct {
		Data store.AgentTroubleshootingExperienceRecord `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &decoded); response.Code != http.StatusOK || err != nil || decoded.Data.Revision < 1 {
		t.Fatalf("expected versioned experience, got %d: %s", response.Code, response.Body.String())
	}
	return decoded.Data
}
