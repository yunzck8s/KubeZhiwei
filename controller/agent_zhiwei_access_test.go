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

	"github.com/gin-gonic/gin"
)

func TestZhiweiRefactor_AuditPermsMemoryRedactionForkRBACAndSharingGuards(t *testing.T) {
	setupZhiweiControllerTestService(t)
	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	bob := makeCtrlPrincipal("u-bob", "bob", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	settingsAdmin := makeCtrlPrincipal("u-sadmin", "sadmin", false, nil)
	settingsAdmin.PlatformPermissions = []string{"agent.settings.manage"}

	// 1. GET /api/agent/audit permits agent.settings.manage without platform.audit.read.
	auditW := httptest.NewRecorder()
	auditCtx, _ := gin.CreateTestContext(auditW)
	auditCtx.Request = httptest.NewRequest(http.MethodGet, "/api/agent/audit", nil)
	if !middle.AuthorizeRoute(auditCtx, settingsAdmin) {
		t.Fatalf("expected agent.settings.manage to access GET /api/agent/audit, got %d %s", auditW.Code, auditW.Body.String())
	}

	// 2. GET /api/agent/memory redacts internal paths and auto-memory files for non-admin agent.chat user.
	_ = service.Agent.WriteMemoryFile("note.md", "internal content")
	wMemAlice := performParamReq(alice, http.MethodGet, "/api/agent/memory", "", Agent.GetMemory)
	if wMemAlice.Code != http.StatusOK {
		t.Fatalf("Alice GetMemory failed: %d %s", wMemAlice.Code, wMemAlice.Body.String())
	}
	var memAlice struct {
		Data struct {
			ClaudeMdPath string `json:"claude_md_path"`
			MemoryDir    string `json:"memory_dir"`
			Files        []any  `json:"files"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wMemAlice.Body.Bytes(), &memAlice)
	if memAlice.Data.ClaudeMdPath != "" || memAlice.Data.MemoryDir != "" || len(memAlice.Data.Files) != 0 {
		t.Fatalf("expected non-admin GetMemory to strip paths & files, got %+v", memAlice.Data)
	}
	wMemAdmin := performParamReq(settingsAdmin, http.MethodGet, "/api/agent/memory", "", Agent.GetMemory)
	var memAdmin struct {
		Data struct {
			ClaudeMdPath string `json:"claude_md_path"`
			Files        []any  `json:"files"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wMemAdmin.Body.Bytes(), &memAdmin)
	if memAdmin.Data.ClaudeMdPath == "" || len(memAdmin.Data.Files) == 0 {
		t.Fatalf("expected admin GetMemory to include paths & files, got %+v", memAdmin.Data)
	}

	// 3. ForkSession checks cluster RBAC agent.chat on sess.SourceCluster.
	prodSess := service.Agent.Sessions.CreateWithMeta("system:investigate", "告警分诊：PROD", service.AgentSessionKindInvestigate, "PROD-2", "default", "a1", "", "", "", "")
	wForkDeny := performParamReq(bob, http.MethodPost, "/api/agent/sessions/"+prodSess.ID+"/fork", "", Agent.ForkSession, "id", prodSess.ID)
	if wForkDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 forking system session on unauthorized cluster PROD-2, got %d %s", wForkDeny.Code, wForkDeny.Body.String())
	}

	// 4. Create personal provider -> UpdateProvider partial body preserves enabled=true -> PutProviderSharing guards.
	wCreate := performParamReq(alice, http.MethodPost, "/api/agent/providers", `{
		"template":"deepseek","name":"Alice DS","api_key":"sk-alice-key-123"
	}`, Agent.CreateProvider)
	if wCreate.Code != http.StatusOK {
		t.Fatalf("CreateProvider failed: %d %s", wCreate.Code, wCreate.Body.String())
	}
	var createResp struct {
		Data service.AgentProvider `json:"data"`
	}
	_ = json.Unmarshal(wCreate.Body.Bytes(), &createResp)
	pid := createResp.Data.ID

	// Omitting enabled in UpdateProvider must NOT disable provider!
	wUpdate := performParamReq(alice, http.MethodPut, "/api/agent/providers?id="+pid, `{
		"name":"Alice DS Renamed"
	}`, Agent.UpdateProvider)
	if wUpdate.Code != http.StatusOK {
		t.Fatalf("partial UpdateProvider failed: %d %s", wUpdate.Code, wUpdate.Body.String())
	}
	var updResp struct {
		Data service.AgentProvider `json:"data"`
	}
	_ = json.Unmarshal(wUpdate.Body.Bytes(), &updResp)
	if !updResp.Data.Enabled || updResp.Data.Name != "Alice DS Renamed" || updResp.Data.OwnerScope != service.AgentProviderOwnerScopePersonal {
		t.Fatalf("partial UpdateProvider clobbered Enabled or OwnerScope: %+v", updResp.Data)
	}

	// Adding personal owner to shares list must fail with 400.
	wSelfShare := performParamReq(alice, http.MethodPut, "/api/agent/providers/"+pid+"/sharing", `{
		"share_mode":"specific_users",
		"shares":[{"target_user_id":"u-alice","quota_mode":"turns","quota_limit":5,"enabled":true}]
	}`, Agent.PutProviderSharing, "id", pid)
	if wSelfShare.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when sharing personal provider to owner, got %d %s", wSelfShare.Code, wSelfShare.Body.String())
	}

	// Switching from all_users to specific_users strips "*" cleanly.
	wStripWildcard := performParamReq(alice, http.MethodPut, "/api/agent/providers/"+pid+"/sharing", `{
		"share_mode":"specific_users",
		"pool":{"quota_mode":"turns","period":"daily","quota_limit":10,"enabled":true},
		"shares":[
			{"target_user_id":"*","quota_mode":"turns","quota_limit":3,"enabled":true},
			{"target_user_id":"u-bob","quota_mode":"turns","quota_limit":5,"enabled":true}
		]
	}`, Agent.PutProviderSharing, "id", pid)
	if wStripWildcard.Code != http.StatusOK {
		t.Fatalf("PutProviderSharing failed: %d %s", wStripWildcard.Code, wStripWildcard.Body.String())
	}
	if strings.Contains(wStripWildcard.Body.String(), `"target_user_id":"*"`) {
		t.Fatalf("expected '*' stripped when share_mode=specific_users, got %s", wStripWildcard.Body.String())
	}

	// Usage analytics includes pool_used / pool_limit / pool_period.
	wUsage := performParamReq(alice, http.MethodGet, "/api/agent/providers/"+pid+"/usage", "", Agent.GetProviderUsageAnalytics, "id", pid)
	if wUsage.Code != http.StatusOK || !strings.Contains(wUsage.Body.String(), `"pool_limit":10`) || !strings.Contains(wUsage.Body.String(), `"pool_period":"daily"`) {
		t.Fatalf("expected pool_limit/pool_period in usage analytics, got %d %s", wUsage.Code, wUsage.Body.String())
	}

	// Non-IAM standalone ListProviders?view=chat (p == nil) must skip disabled and platform+private providers.
	disPlat, err := service.Agent.Providers.Create(service.AgentProvider{
		Name: "Disabled Plat", Template: service.AgentTemplateDeepseek, BaseURL: "https://api.deepseek.com/anthropic",
		APIKey: "sk-dis", OwnerScope: service.AgentProviderOwnerScopePlatform, ShareMode: service.AgentProviderShareModeAllUsers,
		Models: []service.AgentModel{{ID: "m1", Label: "M1", ContextWindow: 128000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	disFlag := false
	if _, err := service.Agent.Providers.Patch(disPlat.ID, service.AgentProviderPatch{Enabled: &disFlag}); err != nil {
		t.Fatal(err)
	}
	wAnon := performParamReq(nil, http.MethodGet, "/api/agent/providers?view=chat", "", Agent.ListProviders)
	if wAnon.Code != http.StatusOK {
		t.Fatalf("anon ListProviders failed: %d %s", wAnon.Code, wAnon.Body.String())
	}
	if strings.Contains(wAnon.Body.String(), "PlatBgOnly") || strings.Contains(wAnon.Body.String(), "Disabled Plat") {
		t.Fatalf("expected view=chat without principal to exclude platform+private and disabled providers, got %s", wAnon.Body.String())
	}
}
