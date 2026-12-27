package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	"k8s.io/client-go/kubernetes"
)

func setupChatSecurityEnv(t *testing.T) (string, string, *service.AgentSessionStore, func() (map[string]any, string)) {
	t.Helper()
	var mu sync.Mutex
	var lastChatBody map[string]any
	var lastRaw string

	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/chat":
			var body map[string]any
			rawBytes := make([]byte, 0)
			if r.Body != nil {
				buf := make([]byte, 64*1024)
				for {
					n, err := r.Body.Read(buf)
					if n > 0 {
						rawBytes = append(rawBytes, buf[:n]...)
					}
					if err != nil {
						break
					}
				}
			}
			_ = json.Unmarshal(rawBytes, &body)
			mu.Lock()
			lastChatBody = body
			lastRaw = string(rawBytes)
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("event: init\ndata: {\"sdk_session_id\":\"sdk-sec-1\"}\n\nevent: done\ndata: {\"num_turns\":1,\"duration_ms\":5}\n\n"))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/confirm"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/session/"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/messages"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"messages":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(sidecar.Close)

	dir := t.TempDir()
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SidecarURL:          sidecar.URL,
		MCPToken:            "ctrl-mcp-secret",
		SidecarToken:        "ctrl-sidecar-secret",
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar.json"),
		SkillsStateFile:     filepath.Join(dir, "skills.json"),
		SkillsDir:           filepath.Join(dir, "skills"),
	})
	t.Cleanup(func() {
		service.Agent = nil
		service.Turns = nil
	})

	prov, err := service.Agent.Providers.Create(service.AgentProvider{
		Name: "stub", Template: service.AgentTemplateCustom, BaseURL: "http://127.0.0.1:1/v1",
		AuthStyle: "api_key", APIKey: "k", Enabled: true,
		Models: []service.AgentModel{{ID: "m1", Label: "m1", ContextWindow: 200000, EffortLevels: []string{"high"}}},
	})
	if err != nil {
		t.Fatal(err)
	}

	getCaptured := func() (map[string]any, string) {
		mu.Lock()
		defer mu.Unlock()
		return lastChatBody, lastRaw
	}
	return dir, prov.ID, service.Agent.Sessions, getCaptured
}

func TestAgentChatTargetClusterPermissionModeAndKindEnforcement(t *testing.T) {
	origClients, origConfs := service.K8s.ClientMap, service.K8s.KubeConfMap
	t.Cleanup(func() {
		service.K8s.ClientMap = origClients
		service.K8s.KubeConfMap = origConfs
		service.K8s.SetDefaultClusterForTest("")
	})
	// Single-cluster K8s registry (TST-1): PROD-2 must still be rejected rather than silently normalized to TST-1
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": nil}
	service.K8s.KubeConfMap = map[string]string{"TST-1": "/fake/tst"}
	service.K8s.SetDefaultClusterForTest("TST-1")

	_, provID, _, getCaptured := setupChatSecurityEnv(t)

	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:   []string{"agent.chat"},
			NamespacePermissions: map[string][]string{"prod": {"pod.read"}},
		},
	})
	superAdmin := makeCtrlPrincipal("u-root", "admin", true, nil)

	// 1. Target cluster mismatch via JSON body or query -> 403
	if w := performRBACRequest(alice, false, http.MethodPost, "/api/agent/chat", `{"message":"hi","context":{"cluster":"PROD-2"}}`, Agent.Chat); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized context.cluster PROD-2, got %d body=%s", w.Code, w.Body.String())
	}
	if w := performRBACRequest(alice, false, http.MethodPost, "/api/agent/chat?cluster=PROD-2", `{"message":"hi"}`, Agent.Chat); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized query cluster PROD-2, got %d", w.Code)
	}

	// 2. Spoofing system kind via HTTP chat -> 403
	for _, kind := range []string{"schedule", "investigate"} {
		body := `{"message":"hi","kind":"` + kind + `","context":{"cluster":"TST-1"}}`
		if w := performRBACRequest(alice, false, http.MethodPost, "/api/agent/chat", body, Agent.Chat); w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 when HTTP caller sets kind=%s, got %d", kind, w.Code)
		}
	}

	// 3. PermissionMode enforcement
	if w := performRBACRequest(alice, false, http.MethodPost, "/api/agent/chat", `{"message":"hi","permission_mode":"bypassPermissions","context":{"cluster":"TST-1"}}`, Agent.Chat); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-superadmin bypassPermissions, got %d", w.Code)
	}
	if w := performRBACRequest(alice, false, http.MethodPost, "/api/agent/chat", `{"message":"hi","permission_mode":"dontAsk","context":{"cluster":"TST-1"}}`, Agent.Chat); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for HTTP caller dontAsk, got %d", w.Code)
	}
	if w := performRBACRequest(alice, false, http.MethodPost, "/api/agent/chat", `{"message":"hi","permission_mode":"invalid_mode","context":{"cluster":"TST-1"}}`, Agent.Chat); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown permission_mode, got %d", w.Code)
	}

	// 4. Valid cluster-scoped chat forwards signed ExecutionScope restricting MCP tools & shell
	wOK := performRBACRequest(alice, false, http.MethodPost, "/api/agent/chat", `{"message":"check pods","provider_id":"`+provID+`","model_id":"m1","effort":"high","permission_mode":"plan","context":{"cluster":"TST-1"}}`, Agent.Chat)
	if wOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for authorized cluster-scoped chat, got %d body=%s", wOK.Code, wOK.Body.String())
	}
	captured, raw := getCaptured()
	scopeTok, _ := captured["mcp_scope_token"].(string)
	if scopeTok == "" {
		t.Fatalf("expected non-empty mcp_scope_token in sidecar payload (sse=%s): %s", wOK.Body.String(), raw)
	}
	verified, err := service.VerifyAgentMCPScopeToken("ctrl-mcp-secret", scopeTok)
	if err != nil {
		t.Fatalf("VerifyAgentMCPScopeToken failed: %v", err)
	}
	if verified.AllowPlatformShell || verified.AllowMemoryWrite || verified.TargetCluster != "TST-1" || verified.UserID != "u-alice" {
		t.Fatalf("unexpected verified ExecutionScope: %+v", verified)
	}
	if strings.Contains(raw, "mcp__kubea__host_exec") || strings.Contains(raw, "send_wecom_notification") || strings.Contains(raw, "remediate_delete_pod") {
		t.Fatalf("cluster-scoped user leaked privileged MCP tool in scope: %s", raw)
	}
	if !strings.Contains(raw, "mcp__kubea__get_pod_detail") {
		t.Fatalf("expected authorized get_pod_detail in allowed_mcp_tools: %s", raw)
	}

	// 5. SuperAdmin allows bypassPermissions and sets AllowPlatformShell
	wSuper := performRBACRequest(superAdmin, false, http.MethodPost, "/api/agent/chat", `{"message":"hi","provider_id":"`+provID+`","model_id":"m1","effort":"high","permission_mode":"bypassPermissions"}`, Agent.Chat)
	if wSuper.Code != http.StatusOK {
		t.Fatalf("expected superadmin bypassPermissions 200, got %d", wSuper.Code)
	}
	capSuper, _ := getCaptured()
	supTok, _ := capSuper["mcp_scope_token"].(string)
	verSuper, err := service.VerifyAgentMCPScopeToken("ctrl-mcp-secret", supTok)
	if err != nil || !verSuper.AllowPlatformShell || !verSuper.IsSuperAdmin {
		t.Fatalf("expected superadmin AllowPlatformShell scope (sse=%s), err=%v got=%+v", wSuper.Body.String(), err, verSuper)
	}
}

func TestAgentSystemSessionProvenanceAndSummarizeRBAC(t *testing.T) {
	origClients, origConfs := service.K8s.ClientMap, service.K8s.KubeConfMap
	t.Cleanup(func() {
		service.K8s.ClientMap = origClients
		service.K8s.KubeConfMap = origConfs
		service.K8s.SetDefaultClusterForTest("")
	})
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": nil, "PROD-2": nil}
	service.K8s.KubeConfMap = map[string]string{"TST-1": "/tst", "PROD-2": "/prod2"}

	_, provID, sessStore, _ := setupChatSecurityEnv(t)

	sessSched := sessStore.CreateWithMeta("system:schedule", "定时巡检", service.AgentSessionKindSchedule, "", "", "", "", "", "", "")
	sessInv := sessStore.CreateWithMeta("system:investigate", "告警分诊", service.AgentSessionKindInvestigate, "TST-1", "prod", "alert-1", "", "", "", "")

	schedReader := makeCtrlPrincipal("u-sr", "sched-reader", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	schedReader.PlatformPermissions = []string{"agent.schedule.read"}
	schedWriter := makeCtrlPrincipal("u-sw", "sched-writer", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	schedWriter.PlatformPermissions = []string{"agent.schedule.write"}

	alertReader := makeCtrlPrincipal("u-ar", "alert-reader", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"alert.read", "agent.chat"}},
	})
	prod2User := makeCtrlPrincipal("u-p2", "prod2", false, map[string]*store.ClusterGrant{
		"PROD-2": {ClusterPermissions: []string{"alert.read", "alert.write", "agent.chat"}},
	})
	superAdmin := makeCtrlPrincipal("u-root", "admin", true, nil)

	// Schedule session: read allows GetSession/ListFiles, denies Chat/Delete/Rename/WriteFile
	if w := performRBACRequest(schedReader, false, http.MethodGet, "/api/agent/session/detail?id="+sessSched.ID, "", Agent.GetSession); w.Code != http.StatusOK {
		t.Fatalf("schedReader GetSession want 200, got %d body=%s", w.Code, w.Body.String())
	}
	if w := performRBACRequest(schedReader, false, http.MethodGet, "/api/agent/files/list?session="+sessSched.ID, "", Agent.ListFiles); w.Code != http.StatusOK {
		t.Fatalf("schedReader ListFiles want 200, got %d", w.Code)
	}
	if w := performRBACRequest(schedReader, false, http.MethodPost, "/api/agent/chat", `{"session_id":"`+sessSched.ID+`","message":"follow up"}`, Agent.Chat); w.Code != http.StatusForbidden {
		t.Fatalf("schedReader Chat want 403, got %d", w.Code)
	}
	if w := performRBACRequest(schedReader, false, http.MethodDelete, "/api/agent/sessions?id="+sessSched.ID, "", Agent.DeleteSession); w.Code != http.StatusForbidden {
		t.Fatalf("schedReader DeleteSession want 403, got %d", w.Code)
	}
	if w := performRBACRequest(schedReader, false, http.MethodPost, "/api/agent/files/write", `{"session":"`+sessSched.ID+`","path":"a.txt","content":"x"}`, Agent.WriteFile); w.Code != http.StatusForbidden {
		t.Fatalf("schedReader WriteFile want 403, got %d", w.Code)
	}

	// Investigate session: PROD-2 user blocked; TST-1 alert.read+agent.chat can read & chat without claiming OwnerUserID, blocked from Delete
	if w := performRBACRequest(prod2User, false, http.MethodGet, "/api/agent/session/detail?id="+sessInv.ID, "", Agent.GetSession); w.Code != http.StatusForbidden {
		t.Fatalf("PROD-2 user GetSession on TST-1 investigate session want 403, got %d", w.Code)
	}
	if w := performRBACRequest(alertReader, false, http.MethodDelete, "/api/agent/sessions?id="+sessInv.ID, "", Agent.DeleteSession); w.Code != http.StatusForbidden {
		t.Fatalf("alert.read without alert.write DeleteSession want 403, got %d", w.Code)
	}
	if w := performRBACRequest(alertReader, false, http.MethodPost, "/api/agent/chat", `{"session_id":"`+sessInv.ID+`","message":"why?","provider_id":"`+provID+`","model_id":"m1"}`, Agent.Chat); w.Code != http.StatusOK {
		t.Fatalf("alert.read + agent.chat follow-up want 200, got %d body=%s", w.Code, w.Body.String())
	}
	if latest := sessStore.Get(sessInv.ID); latest == nil || latest.OwnerUserID != "system:investigate" {
		t.Fatalf("follow-up chat must preserve system:investigate owner, got %+v", latest)
	}

	// Schedule writer can chat and rename schedule session
	if w := performRBACRequest(schedWriter, false, http.MethodPut, "/api/agent/sessions/title", `{"id":"`+sessSched.ID+`","title":"新标题"}`, Agent.RenameSession); w.Code != http.StatusOK {
		t.Fatalf("schedWriter RenameSession want 200, got %d", w.Code)
	}

	// SummarizeSessionTitles restricted to superadmin
	if w := performRBACRequest(schedWriter, false, http.MethodPost, "/api/agent/sessions/summarize", "", Agent.SummarizeSessionTitles); w.Code != http.StatusForbidden {
		t.Fatalf("non-superadmin SummarizeSessionTitles want 403, got %d", w.Code)
	}
	if w := performRBACRequest(superAdmin, false, http.MethodPost, "/api/agent/sessions/summarize", "", Agent.SummarizeSessionTitles); w.Code != http.StatusOK {
		t.Fatalf("superadmin SummarizeSessionTitles want 200, got %d", w.Code)
	}
}

func TestAgentDownloadRFC5987AndInternalAuditEnrichment(t *testing.T) {
	dir, _, sessStore, _ := setupChatSecurityEnv(t)
	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	sess := sessStore.CreateWithOwner("u-alice", "utf8 download test", "", "", "", "", "")
	wsDir := filepath.Join(dir, "workspaces", sess.WorkspaceID)
	subDir := filepath.Join(wsDir, "诊断日志🎉")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "报告🚀.txt"), []byte("hello-utf8"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Directory tar.gz download emits RFC 5987 header + ASCII fallback
	wDir := performRBACRequest(alice, false, http.MethodGet, "/api/agent/files/download?session="+sess.ID+"&path="+url.QueryEscape("诊断日志🎉"), "", Agent.DownloadFile)
	if wDir.Code != http.StatusOK {
		t.Fatalf("directory download want 200, got %d body=%s", wDir.Code, wDir.Body.String())
	}
	cdDir := wDir.Header().Get("Content-Disposition")
	if !strings.Contains(cdDir, `filename*=UTF-8''`+url.PathEscape("诊断日志🎉.tar.gz")) || !strings.HasPrefix(cdDir, `attachment; filename="`) {
		t.Fatalf("unexpected RFC 5987 Content-Disposition for dir: %q", cdDir)
	}

	// 2. Single file download emits RFC 5987 header
	wFile := performRBACRequest(alice, false, http.MethodGet, "/api/agent/files/download?session="+sess.ID+"&path="+url.QueryEscape("诊断日志🎉/报告🚀.txt"), "", Agent.DownloadFile)
	if wFile.Code != http.StatusOK {
		t.Fatalf("file download want 200, got %d", wFile.Code)
	}
	cdFile := wFile.Header().Get("Content-Disposition")
	if !strings.Contains(cdFile, `filename*=UTF-8''`+url.PathEscape("报告🚀.txt")) {
		t.Fatalf("unexpected RFC 5987 Content-Disposition for file: %q", cdFile)
	}

	// 3. InternalAudit enriches missing UserID & Actor from session owner
	r := gin.New()
	r.POST("/api/agent/internal/audit", Agent.InternalAudit)
	req := httptest.NewRequest(http.MethodPost, "/api/agent/internal/audit", strings.NewReader(`{"session_id":"`+sess.ID+`","tool_name":"Read"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer ctrl-sidecar-secret")
	wAudit := httptest.NewRecorder()
	r.ServeHTTP(wAudit, req)
	if wAudit.Code != http.StatusOK {
		t.Fatalf("InternalAudit want 200, got %d body=%s", wAudit.Code, wAudit.Body.String())
	}
	_, items := service.Agent.Audit.List(sess.ID, "", "", 1, 10)
	if len(items) != 1 || items[0].UserID != "u-alice" {
		t.Fatalf("expected enriched audit UserID=u-alice, got %+v", items)
	}
}
