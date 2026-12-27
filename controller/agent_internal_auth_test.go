package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

func TestInternalAuditOverwritesSpoofedIdentityAndSessionEntriesCheckScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	savedAgent := service.Agent
	savedRT := service.GetHARuntime()
	t.Cleanup(func() {
		service.Agent = savedAgent
		service.SetHARuntime(savedRT)
	})
	service.SetHARuntime(nil)
	dir := t.TempDir()
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SidecarToken:        "audit-scope-secret",
		SessionsFile:        dir + "/sessions.json",
		ProvidersFile:       dir + "/providers.json",
		SidecarSettingsFile: dir + "/sidecar.json",
		SkillsStateFile:     dir + "/skills.json",
		AuditFile:           dir + "/audit.jsonl",
	})

	sess := service.Agent.Sessions.CreateWithOwner("u-alice", "test", "", "TST-1", "", "", "")
	scopeTok, err := service.SignAgentMCPScopeToken("audit-scope-secret", &service.AgentExecutionScope{
		UserID:        "u-alice",
		Actor:         "alice",
		SessionID:     sess.ID,
		TurnID:        "turn-real-1",
		ClientIP:      "10.8.8.8",
		TargetCluster: "TST-1",
		ScopeVersion:  service.AgentScopeVersionV2,
		AuthMode:      service.AgentAuthModeInteractive,
	})
	if err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.POST("/api/agent/internal/audit", Agent.InternalAudit)
	r.GET("/api/agent/internal/sessions/:sdkSessionID/entries", Agent.InternalListSessionEntries)
	r.POST("/api/agent/internal/sessions/:sdkSessionID/entries", Agent.InternalAppendSessionEntries)

	// 1. Spoofed user_id/actor in body MUST be overwritten by verified X-Kubea-MCP-Scope
	req := httptest.NewRequest(http.MethodPost, "/api/agent/internal/audit", strings.NewReader(`{"user_id":"spoof-root","actor":"root","session_id":"spoof-sess","tool_name":"Read"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer audit-scope-secret")
	req.Header.Set("X-Kubea-MCP-Scope", scopeTok)
	req.Header.Set("X-Kubea-Tool-Use-Id", "tu-audit-1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("InternalAudit got %d %s", w.Code, w.Body.String())
	}
	_, items := service.Agent.Audit.List(sess.ID, "", "", 1, 10)
	if len(items) != 1 || items[0].UserID != "u-alice" || items[0].Actor != "alice" ||
		items[0].ActorType != service.AuditActorTypeHumanViaAI || !items[0].ViaAgent ||
		items[0].TurnID != "turn-real-1" || items[0].ToolUseID != "tu-audit-1" || items[0].SourceIP != "10.8.8.8" {
		t.Fatalf("InternalAudit did not overwrite spoofed body identity: %+v", items)
	}

	// 2. InternalListSessionEntries / InternalAppendSessionEntries reject mismatched user_id when scope is present
	rListBad := httptest.NewRequest(http.MethodGet, "/api/agent/internal/sessions/pi:s1/entries?user_id=u-bob", nil)
	rListBad.Header.Set("Authorization", "Bearer audit-scope-secret")
	rListBad.Header.Set("X-Kubea-MCP-Scope", scopeTok)
	wListBad := httptest.NewRecorder()
	r.ServeHTTP(wListBad, rListBad)
	if wListBad.Code != http.StatusForbidden {
		t.Fatalf("mismatched user_id on InternalListSessionEntries want 403, got %d (%s)", wListBad.Code, wListBad.Body.String())
	}

	rAppBad := httptest.NewRequest(http.MethodPost, "/api/agent/internal/sessions/pi:s1/entries", strings.NewReader(`{"user_id":"u-bob","entries":[]}`))
	rAppBad.Header.Set("Content-Type", "application/json")
	rAppBad.Header.Set("Authorization", "Bearer audit-scope-secret")
	rAppBad.Header.Set("X-Kubea-MCP-Scope", scopeTok)
	wAppBad := httptest.NewRecorder()
	r.ServeHTTP(wAppBad, rAppBad)
	if wAppBad.Code != http.StatusForbidden {
		t.Fatalf("mismatched user_id on InternalAppendSessionEntries want 403, got %d (%s)", wAppBad.Code, wAppBad.Body.String())
	}
}

func TestAgentZhiweiHandlersFailClosed401WithoutPrincipalAndRejectBangShell(t *testing.T) {
	gin.SetMode(gin.TestMode)
	savedAgent := service.Agent
	savedRT := service.GetHARuntime()
	t.Cleanup(func() {
		service.Agent = savedAgent
		service.SetHARuntime(savedRT)
	})
	service.SetHARuntime(nil)
	dir := t.TempDir()
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SidecarURL:          "http://127.0.0.1:19192",
		SidecarToken:        "zhiwei-sec-tok",
		SessionsFile:        dir + "/sessions.json",
		ProvidersFile:       dir + "/providers.json",
		SidecarSettingsFile: dir + "/sidecar.json",
		SkillsStateFile:     dir + "/skills.json",
		AuditFile:           dir + "/audit.jsonl",
	})

	// 1. All 7 former uid="anonymous" handlers must fail-closed 401 when Principal is absent
	r := gin.New()
	r.GET("/api/agent/preferences", Agent.GetPreferences)
	r.PUT("/api/agent/preferences", Agent.PutPreferences)
	r.GET("/api/agent/memories/personal", Agent.ListPersonalMemories)
	r.POST("/api/agent/memories/personal", Agent.CreatePersonalMemory)
	r.PUT("/api/agent/memories/personal/:id", Agent.UpdatePersonalMemory)
	r.DELETE("/api/agent/memories/personal/:id", Agent.DeletePersonalMemory)

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/agent/preferences", ""},
		{http.MethodPut, "/api/agent/preferences", `{}`},
		{http.MethodGet, "/api/agent/memories/personal", ""},
		{http.MethodPost, "/api/agent/memories/personal", `{"kind":"note","title":"x","content":"y"}`},
		{http.MethodPut, "/api/agent/memories/personal/pm-1", `{"title":"x"}`},
		{http.MethodDelete, "/api/agent/memories/personal/pm-1", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without principal want 401, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 2. Non-shell user sending "!id" to POST /api/agent/chat is rejected 403 BEFORE broker/sidecar
	viewer := &store.Principal{
		User: store.UserSummary{ID: "u-viewer", Username: "viewer", Status: store.UserStatusActive},
		ClusterGrants: map[string]*store.ClusterGrant{
			"TST-1": {ClusterPermissions: []string{"agent.chat", "pod.read"}, AllNamespaces: true, AllNamespacePermissions: []string{"pod.read"}},
		},
	}
	viewer.Normalize()

	rChat := gin.New()
	rChat.Use(func(c *gin.Context) {
		middle.SetPrincipal(c, viewer)
		c.Next()
	})
	rChat.POST("/api/agent/chat", Agent.Chat)
	rChat.GET("/api/agent/capabilities", Agent.GetCapabilities)
	rChat.GET("/api/agent/sessions/:id/capabilities", Agent.GetSessionCapabilities)

	reqBang := httptest.NewRequest(http.MethodPost, "/api/agent/chat", strings.NewReader(`{"message":"!id","context":{"cluster":"TST-1"}}`))
	reqBang.Header.Set("Content-Type", "application/json")
	wBang := httptest.NewRecorder()
	rChat.ServeHTTP(wBang, reqBang)
	if wBang.Code != http.StatusForbidden {
		t.Fatalf("bang shell for viewer want 403, got %d (%s)", wBang.Code, wBang.Body.String())
	}

	// 3. GET /api/agent/sessions/default/capabilities?cluster=TST-1 and alias GET /api/agent/capabilities?cluster=TST-1 work without pre-existing session
	for _, capPath := range []string{
		"/api/agent/sessions/default/capabilities?cluster=TST-1",
		"/api/agent/capabilities?cluster=TST-1",
	} {
		reqCap := httptest.NewRequest(http.MethodGet, capPath, nil)
		wCap := httptest.NewRecorder()
		rChat.ServeHTTP(wCap, reqCap)
		if wCap.Code != http.StatusOK {
			t.Fatalf("GET %s want 200, got %d (%s)", capPath, wCap.Code, wCap.Body.String())
		}
		var env struct {
			Data service.AgentSessionCapabilitiesResponse `json:"data"`
		}
		if err := json.Unmarshal(wCap.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal %s capabilities: %v", capPath, err)
		}
		if env.Data.AllowPlatformShell || env.Data.HasWriteTools || env.Data.HostExecPolicy != service.HostExecPolicyNone || env.Data.HostExecTier0Policy != service.HostExecTier0PolicyAutoApprove {
			t.Fatalf("unexpected capabilities payload for %s: %+v", capPath, env.Data)
		}
	}
}
