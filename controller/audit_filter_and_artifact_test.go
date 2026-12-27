package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

type stubIAMRepoForArtifactTest struct {
	store.IAMRepository
	principals map[string]*store.Principal
}

func (r *stubIAMRepoForArtifactTest) ResolvePrincipal(_ context.Context, userID string) (*store.Principal, error) {
	if p, ok := r.principals[userID]; ok {
		return p.Clone(), nil
	}
	return nil, store.ErrNotFound
}

func TestAuditControllers_SourceFilterAndAgentAuditQueryForwarding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()

	savedAgent := service.Agent
	savedPA := service.PlatformAudit
	savedHA := service.HostAudit
	savedRT := service.GetHARuntime()
	t.Cleanup(func() {
		service.Agent = savedAgent
		service.PlatformAudit = savedPA
		service.HostAudit = savedHA
		service.SetHARuntime(savedRT)
	})
	service.SetHARuntime(nil)

	service.InitPlatformAudit(filepath.Join(dir, "platform_audit.jsonl"))
	service.InitHostAudit(filepath.Join(dir, "host_audit.jsonl"))
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar_settings.json"),
		SkillsDir:           t.TempDir(),
		SkillsStateFile:     filepath.Join(dir, "skills.json"),
		AuditFile:           filepath.Join(dir, "agent_audit.jsonl"),
		SidecarURL:          "http://127.0.0.1:19192",
	})

	// Seed PlatformAudit: human, human_via_ai, system, service, anonymous
	service.PlatformAudit.Append(service.PlatformAuditEntry{Actor: "alice", ActorType: service.AuditActorTypeHuman, ViaAgent: false, Method: "POST", Path: "/api/k8s/pod", Action: "delete"})
	service.PlatformAudit.Append(service.PlatformAuditEntry{Actor: "alice", ActorType: service.AuditActorTypeHumanViaAI, ViaAgent: true, SessionID: "s-1", Method: "POST", Path: "/api/agent/mcp/k8s_delete_pod", Action: "ai_delete"})
	service.PlatformAudit.Append(service.PlatformAuditEntry{Actor: "system:investigate", ActorType: service.AuditActorTypeSystem, ViaAgent: true, SessionID: "s-sys", Method: "POST", Path: "/api/agent/mcp/remediate", Action: "remediate"})
	service.PlatformAudit.Append(service.PlatformAuditEntry{Actor: "service:unattributed", ActorType: service.AuditActorTypeService, ViaAgent: false, Method: "POST", Path: "/api/agent/internal/x", Action: "internal"})
	service.PlatformAudit.Append(service.PlatformAuditEntry{Actor: "anonymous", ActorType: service.AuditActorTypeHuman, ViaAgent: false, Method: "POST", Path: "/api/legacy", Action: "legacy"})

	// Seed HostAudit: direct human, human_via_ai, system, legacy ai-agent
	service.HostAudit.Append(service.HostAuditEntry{Actor: "alice", ActorType: service.AuditActorTypeHuman, ViaAgent: false, HostID: "h-1", Action: "ssh_cmd", Command: "ls"})
	service.HostAudit.Append(service.HostAuditEntry{Actor: "bob", ActorType: service.AuditActorTypeHumanViaAI, ViaAgent: true, HostID: "h-1", Action: "ai_exec", Command: "df -h"})
	service.HostAudit.Append(service.HostAuditEntry{Actor: "ai-agent", HostID: "h-1", Action: "ai_exec", Command: "uptime"})
	service.HostAudit.Append(service.HostAuditEntry{Actor: "system:watch", ActorType: service.AuditActorTypeSystem, ViaAgent: true, HostID: "h-1", Action: "ai_exec", Command: "free -m"})

	// Seed AgentAudit: human_via_ai (two different turns/clusters) + system
	service.Agent.Audit.Append(service.AgentAuditEntry{
		Actor: "alice", ActorType: service.AuditActorTypeHumanViaAI, ViaAgent: true,
		SessionID: "s-ag-1", TurnID: "turn-1", ToolUseID: "tu-1", Cluster: "TST-1", ToolName: "mcp__kubea__get_events", Reason: "needle-kw",
	})
	service.Agent.Audit.Append(service.AgentAuditEntry{
		Actor: "bob", ActorType: service.AuditActorTypeHumanViaAI, ViaAgent: true,
		SessionID: "s-ag-2", TurnID: "turn-2", ToolUseID: "tu-2", Cluster: "PROD-1", ToolName: "mcp__kubea__get_events", Reason: "other",
	})
	service.Agent.Audit.Append(service.AgentAuditEntry{
		Actor: "system:schedule", ActorType: service.AuditActorTypeSystem, ViaAgent: true,
		SessionID: "s-ag-sys", TurnID: "turn-sys", ToolUseID: "tu-sys", Cluster: "TST-1", ToolName: "mcp__kubea__get_events",
	})

	superP := &store.Principal{User: store.UserSummary{ID: "u-root", Username: "root", IsSuperAdmin: true}, IsSuperAdmin: true}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		middle.SetPrincipal(c, superP)
		c.Next()
	})
	r.GET("/api/audit/platform", AuditCenter.ListPlatformAudit)
	r.GET("/api/k8s/hosts/audit", Host.ListAudit)
	r.GET("/api/agent/audit", Agent.ListAudit)

	getTotal := func(url string) int {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d %s", url, w.Code, w.Body.String())
		}
		var env struct {
			Data struct {
				Total int `json:"total"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal %s failed: %v", url, err)
		}
		return env.Data.Total
	}

	// Platform audit source buckets: 1 human, 1 ai (NO system!), 3 system (system + service + anonymous)
	if got := getTotal("/api/audit/platform?source=human"); got != 1 {
		t.Fatalf("platform source=human got %d, want 1", got)
	}
	if got := getTotal("/api/audit/platform?source=ai"); got != 1 {
		t.Fatalf("platform source=ai got %d, want 1", got)
	}
	if got := getTotal("/api/audit/platform?source=system"); got != 3 {
		t.Fatalf("platform source=system got %d, want 3", got)
	}

	// Host audit source buckets: 1 human, 2 ai (human_via_ai + legacy ai-agent), 1 system
	if got := getTotal("/api/k8s/hosts/audit?source=human"); got != 1 {
		t.Fatalf("host source=human got %d, want 1", got)
	}
	if got := getTotal("/api/k8s/hosts/audit?source=ai"); got != 2 {
		t.Fatalf("host source=ai got %d, want 2", got)
	}
	if got := getTotal("/api/k8s/hosts/audit?source=system"); got != 1 {
		t.Fatalf("host source=system got %d, want 1", got)
	}

	// Agent audit forwards source, actor_type, via_agent, turn_id, tool_use_id, cluster, keyword
	if got := getTotal("/api/agent/audit?source=system"); got != 1 {
		t.Fatalf("agent source=system got %d, want 1", got)
	}
	if got := getTotal("/api/agent/audit?source=ai"); got != 2 {
		t.Fatalf("agent source=ai got %d, want 2", got)
	}
	if got := getTotal("/api/agent/audit?turn_id=turn-1&tool_use_id=tu-1&cluster=TST-1&keyword=needle-kw&actor_type=human_via_ai&via_agent=true"); got != 1 {
		t.Fatalf("agent combined query filter got %d, want 1", got)
	}
	if got := getTotal("/api/agent/audit?cluster=PROD-1"); got != 1 {
		t.Fatalf("agent cluster=PROD-1 got %d, want 1", got)
	}
}

func TestInternalPutArtifact_ScopeVerificationAndExtMCPToolUseIDMismatch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()

	savedAgent := service.Agent
	savedRT := service.GetHARuntime()
	savedPA := service.PlatformAudit
	t.Cleanup(func() {
		service.Agent = savedAgent
		service.SetHARuntime(savedRT)
		service.PlatformAudit = savedPA
	})
	service.SetHARuntime(nil)
	service.InitPlatformAudit(filepath.Join(dir, "pa.jsonl"))
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SidecarToken:        "art-sidecar-secret",
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar_settings.json"),
		SkillsDir:           t.TempDir(),
		SkillsStateFile:     filepath.Join(dir, "skills.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarURL:          "http://127.0.0.1:19192",
	})

	r := gin.New()
	r.POST("/api/agent/internal/artifacts", Agent.InternalPutArtifact)
	r.POST("/api/agent/internal/external-mcp/invoke", Agent.InternalExternalMCPInvoke)

	post := func(path, body, scopeTok, toolUseID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer art-sidecar-secret")
		if scopeTok != "" {
			req.Header.Set("X-Kubea-MCP-Scope", scopeTok)
		}
		if toolUseID != "" {
			req.Header.Set("X-Kubea-Tool-Use-Id", toolUseID)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// 1. Standalone non-IAM mode preserves compatibility when X-Kubea-MCP-Scope is omitted
	if w := post("/api/agent/internal/artifacts", `{"session_id":"s-1","owner_user_id":"u-alice","source_tool":"query_logs","content":"hello"}`, "", ""); w.Code != http.StatusOK {
		t.Fatalf("non-IAM InternalPutArtifact without scope should succeed, got %d %s", w.Code, w.Body.String())
	}

	// 2. Invalid X-Kubea-MCP-Scope is rejected with 403 even in standalone mode
	if w := post("/api/agent/internal/artifacts", `{"session_id":"s-1","source_tool":"query_logs","content":"hello"}`, "bad-token", ""); w.Code != http.StatusForbidden {
		t.Fatalf("invalid scope must return 403, got %d", w.Code)
	}

	// 3. HA IAM mode requires X-Kubea-MCP-Scope fail-closed and enforces session_id/owner_user_id match
	aliceP := &store.Principal{
		User:                store.UserSummary{ID: "u-alice", Username: "alice", Status: store.UserStatusActive},
		PlatformPermissions: []string{"agent.chat"},
	}
	aliceP.Normalize()
	service.SetHARuntime(&service.HARuntime{
		IAM: &stubIAMRepoForArtifactTest{principals: map[string]*store.Principal{"u-alice": aliceP}},
	})

	if w := post("/api/agent/internal/artifacts", `{"session_id":"s-1","owner_user_id":"u-alice","source_tool":"query_logs","content":"hello"}`, "", ""); w.Code != http.StatusForbidden {
		t.Fatalf("HA IAM mode must reject InternalPutArtifact without X-Kubea-MCP-Scope, got %d", w.Code)
	}

	aliceScopeTok, err := service.SignAgentMCPScopeToken("art-sidecar-secret", &service.AgentExecutionScope{
		UserID: "u-alice", Actor: "alice", SessionID: "s-1", TurnID: "t-1", TargetCluster: "c1",
		ScopeVersion: service.AgentScopeVersionV2, AuthMode: service.AgentAuthModeInteractive,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mismatched session_id -> 403
	if w := post("/api/agent/internal/artifacts", `{"session_id":"s-other","owner_user_id":"u-alice","source_tool":"query_logs","content":"hello"}`, aliceScopeTok, ""); w.Code != http.StatusForbidden {
		t.Fatalf("mismatched session_id must return 403, got %d %s", w.Code, w.Body.String())
	}
	// Mismatched owner_user_id -> 403
	if w := post("/api/agent/internal/artifacts", `{"session_id":"s-1","owner_user_id":"u-bob","source_tool":"query_logs","content":"hello"}`, aliceScopeTok, ""); w.Code != http.StatusForbidden {
		t.Fatalf("mismatched owner_user_id must return 403, got %d %s", w.Code, w.Body.String())
	}
	// Matching scope -> 200
	if w := post("/api/agent/internal/artifacts", `{"session_id":"s-1","owner_user_id":"u-alice","source_tool":"query_logs","content":"hello"}`, aliceScopeTok, ""); w.Code != http.StatusOK {
		t.Fatalf("valid scoped InternalPutArtifact failed: %d %s", w.Code, w.Body.String())
	}

	// 4. External MCP invoke rejects mismatched X-Kubea-Tool-Use-Id header vs body tool_use_id
	if w := post("/api/agent/internal/external-mcp/invoke", `{"server_id":"srv1","tool_name":"t1","tool_use_id":"tu-body"}`, aliceScopeTok, "tu-header"); w.Code != http.StatusForbidden {
		t.Fatalf("mismatched X-Kubea-Tool-Use-Id vs body tool_use_id must return 403, got %d %s", w.Code, w.Body.String())
	}
}
