package controller

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

func TestRawFileSetsSandboxCSPHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	savedAgent := service.Agent
	t.Cleanup(func() { service.Agent = savedAgent })

	dataDir := t.TempDir()
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SessionsFile:        filepath.Join(dataDir, "sessions.json"),
		ProvidersFile:       filepath.Join(dataDir, "providers.json"),
		SidecarSettingsFile: filepath.Join(dataDir, "sidecar_settings.json"),
		SkillsDir:           t.TempDir(),
		SkillsStateFile:     filepath.Join(dataDir, "skills.json"),
		AuditFile:           filepath.Join(dataDir, "audit.jsonl"),
		SidecarURL:          "http://127.0.0.1:19192",
	})
	sess := service.Agent.Sessions.Create("", "default", "provider", "Provider", "model", "low")
	wsDir := filepath.Join(dataDir, "workspaces", sess.WorkspaceID)
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "report.html"), []byte("<html><body>ok</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.GET("/api/agent/files/raw", Agent.RawFile)

	req := httptest.NewRequest(http.MethodGet, "/api/agent/files/raw?session="+sess.ID+"&path=report.html", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "sandbox allow-scripts") {
		t.Fatalf("expected sandbox CSP header, got %q", csp)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options=nosniff, got %q", w.Header().Get("X-Content-Type-Options"))
	}
}

func TestInternalAuditLoopbackAndRemoteAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	savedAgent := service.Agent
	savedAdmin := config.AdminToken
	config.AdminToken = "admin-tok"
	t.Cleanup(func() {
		service.Agent = savedAgent
		config.AdminToken = savedAdmin
	})

	dataDir := t.TempDir()
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SessionsFile:        filepath.Join(dataDir, "sessions.json"),
		ProvidersFile:       filepath.Join(dataDir, "providers.json"),
		SidecarSettingsFile: filepath.Join(dataDir, "sidecar_settings.json"),
		SkillsDir:           t.TempDir(),
		SkillsStateFile:     filepath.Join(dataDir, "skills.json"),
		AuditFile:           filepath.Join(dataDir, "audit.jsonl"),
		SidecarURL:          "http://127.0.0.1:19192",
	})

	r := gin.New()
	r.POST("/api/agent/internal/audit", Agent.InternalAudit)

	reqRemote := httptest.NewRequest(http.MethodPost, "/api/agent/internal/audit", strings.NewReader(`{"session_id":"s1","tool_name":"Bash"}`))
	reqRemote.RemoteAddr = "10.0.0.8:12345"
	wRemote := httptest.NewRecorder()
	r.ServeHTTP(wRemote, reqRemote)
	if wRemote.Code != http.StatusUnauthorized {
		t.Fatalf("remote unauthenticated InternalAudit should return 401, got %d", wRemote.Code)
	}

	reqLoop := httptest.NewRequest(http.MethodPost, "/api/agent/internal/audit", strings.NewReader(`{"session_id":"s1","tool_name":"Bash"}`))
	reqLoop.RemoteAddr = "127.0.0.1:12345"
	wLoop := httptest.NewRecorder()
	r.ServeHTTP(wLoop, reqLoop)
	if wLoop.Code != http.StatusOK {
		t.Fatalf("loopback InternalAudit should return 200, got %d (%s)", wLoop.Code, wLoop.Body.String())
	}
}
