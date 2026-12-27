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

	"github.com/gin-gonic/gin"
)

func setupP4ControllerRouter(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	savedAgent := service.Agent
	savedAdmin := config.AdminToken
	savedAudit := service.PlatformAudit
	t.Cleanup(func() {
		service.Agent = savedAgent
		config.AdminToken = savedAdmin
		service.PlatformAudit = savedAudit
	})
	config.AdminToken = "test-admin-token"
	dir := t.TempDir()
	service.InitPlatformAudit(dir + "/platform_audit.jsonl")
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SidecarURL:          "http://127.0.0.1:19192",
		SidecarToken:        "test-sidecar-secret",
		SessionsFile:        dir + "/sessions.json",
		ProvidersFile:       dir + "/providers.json",
		SidecarSettingsFile: dir + "/sidecar_settings.json",
		SkillsStateFile:     dir + "/skills_state.json",
		AuditFile:           dir + "/audit.jsonl",
	})
	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)
	return r
}

func TestAgentExternalMCPAndWebAccess_ControllerAuthAndCAS(t *testing.T) {
	r := setupP4ControllerRouter(t)

	// 1. Admin CRUD requires authentication & agent.settings.manage
	req := httptest.NewRequest(http.MethodGet, "/api/agent/external-mcp-servers", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", w.Code)
	}

	// 2. Internal endpoints reject missing/wrong SIDECAR_TOKEN (fail-closed)
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/agent/internal/external-mcp/catalog?user_id=alice&cluster=c1", ""},
		{http.MethodPost, "/api/agent/internal/external-mcp/invoke", `{"server_id":"x","tool_name":"t","user_id":"alice","cluster":"c1"}`},
		{http.MethodPost, "/api/agent/internal/web-access/fetch", `{"url":"https://docs.example.com"}`},
	} {
		rNoTok := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		rNoTok.Header.Set("Content-Type", "application/json")
		rNoTok.Header.Set("Authorization", "Bearer wrong-token")
		wNoTok := httptest.NewRecorder()
		r.ServeHTTP(wNoTok, rNoTok)
		if wNoTok.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s expected 401 for wrong sidecar token, got %d", tc.method, tc.path, wNoTok.Code)
		}
	}

	// 2b. Internal endpoints reject missing X-Kubea-MCP-Scope (403 fail-closed G4/G5)
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/agent/internal/external-mcp/catalog?user_id=alice&cluster=c1", ""},
		{http.MethodPost, "/api/agent/internal/external-mcp/invoke", `{"server_id":"x","tool_name":"t","user_id":"alice","cluster":"c1"}`},
		{http.MethodPost, "/api/agent/internal/web-access/fetch", `{"url":"https://docs.example.com"}`},
	} {
		rNoScope := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		rNoScope.Header.Set("Content-Type", "application/json")
		rNoScope.Header.Set("Authorization", "Bearer test-sidecar-secret")
		wNoScope := httptest.NewRecorder()
		r.ServeHTTP(wNoScope, rNoScope)
		if wNoScope.Code != http.StatusForbidden {
			t.Fatalf("%s %s expected 403 without X-Kubea-MCP-Scope, got %d (%s)", tc.method, tc.path, wNoScope.Code, wNoScope.Body.String())
		}
	}

	aliceScopeTok, err := service.SignAgentMCPScopeToken("test-sidecar-secret", &service.AgentExecutionScope{
		UserID:        "alice",
		Actor:         "alice",
		SessionID:     "sess-p4-1",
		TurnID:        "turn-p4-1",
		TargetCluster: "c1",
		ScopeVersion:  service.AgentScopeVersionV2,
		AuthMode:      service.AgentAuthModeInteractive,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 3. Enabled gateway with no registered servers exposes an empty catalog (with verified scope).
	rCat := httptest.NewRequest(http.MethodGet, "/api/agent/internal/external-mcp/catalog?user_id=spoofed&cluster=other", nil)
	rCat.Header.Set("Authorization", "Bearer test-sidecar-secret")
	rCat.Header.Set("X-Kubea-MCP-Scope", aliceScopeTok)
	wCat := httptest.NewRecorder()
	r.ServeHTTP(wCat, rCat)
	if wCat.Code != http.StatusOK || !strings.Contains(wCat.Body.String(), `"plugin_enabled":true`) || !strings.Contains(wCat.Body.String(), `"servers":[]`) {
		t.Fatalf("catalog unexpected response: %d %s", wCat.Code, wCat.Body.String())
	}

	// 4. Even with the plugin enabled, an empty domain allowlist denies all requests (and emits attributed platform audit).
	rWeb := httptest.NewRequest(http.MethodPost, "/api/agent/internal/web-access/fetch", bytes.NewBufferString(`{"url":"https://docs.example.com"}`))
	rWeb.Header.Set("Content-Type", "application/json")
	rWeb.Header.Set("Authorization", "Bearer test-sidecar-secret")
	rWeb.Header.Set("X-Kubea-MCP-Scope", aliceScopeTok)
	wWeb := httptest.NewRecorder()
	r.ServeHTTP(wWeb, rWeb)
	if wWeb.Code != http.StatusForbidden {
		t.Fatalf("web-access expected 403 without an allowlist, got %d %s", wWeb.Code, wWeb.Body.String())
	}

	// 5. Admin create stdio allowlisted server & CAS conflict 409
	createBody := `{"name":"git-ro","transport":"stdio","command_template_id":"readonly-git-mcp","direct_tools_mode":"search","enabled":true}`
	rCreate := httptest.NewRequest(http.MethodPost, "/api/agent/external-mcp-servers", bytes.NewBufferString(createBody))
	rCreate.Header.Set("Content-Type", "application/json")
	rCreate.Header.Set("Authorization", "Bearer test-admin-token")
	wCreate := httptest.NewRecorder()
	r.ServeHTTP(wCreate, rCreate)
	if wCreate.Code != http.StatusOK {
		t.Fatalf("create failed: %d %s", wCreate.Code, wCreate.Body.String())
	}
	var env struct {
		Data service.ExternalMCPServerView `json:"data"`
	}
	if err := json.Unmarshal(wCreate.Body.Bytes(), &env); err != nil || env.Data.ID == "" {
		t.Fatalf("unmarshal create failed: %v %s", err, wCreate.Body.String())
	}

	rConflict := httptest.NewRequest(http.MethodPut, "/api/agent/external-mcp-servers/"+env.Data.ID, bytes.NewBufferString(`{"expected_revision":99,"enabled":false}`))
	rConflict.Header.Set("Content-Type", "application/json")
	rConflict.Header.Set("Authorization", "Bearer test-admin-token")
	wConflict := httptest.NewRecorder()
	r.ServeHTTP(wConflict, rConflict)
	if wConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 CAS conflict, got %d %s", wConflict.Code, wConflict.Body.String())
	}

	// 6. Admin rejects arbitrary stdio command (400)
	rBad := httptest.NewRequest(http.MethodPost, "/api/agent/external-mcp-servers", bytes.NewBufferString(`{"name":"bad","transport":"stdio","command_template_id":"rm -rf /"}`))
	rBad.Header.Set("Content-Type", "application/json")
	rBad.Header.Set("Authorization", "Bearer test-admin-token")
	wBad := httptest.NewRecorder()
	r.ServeHTTP(wBad, rBad)
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for arbitrary stdio command, got %d %s", wBad.Code, wBad.Body.String())
	}
}
