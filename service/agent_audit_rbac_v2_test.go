package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/redis/go-redis/v9"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

type v2TestIAMRepo struct {
	store.IAMRepository
	principals map[string]*store.Principal
}

func (r *v2TestIAMRepo) ResolvePrincipal(_ context.Context, userID string) (*store.Principal, error) {
	if p, ok := r.principals[userID]; ok {
		return p.Clone(), nil
	}
	return nil, store.ErrNotFound
}

func TestG3_WatchReadOnlyCeilingBlocksSuperAdminWrites(t *testing.T) {
	oldRT := GetHARuntime()
	t.Cleanup(func() {
		SetHARuntime(oldRT)
		clearRBACLocalCache()
	})
	clearRBACLocalCache()

	superP := &store.Principal{
		User:         store.UserSummary{ID: "u-root", Username: "root", Status: store.UserStatusActive, IsSuperAdmin: true, TokenVersion: 3},
		IsSuperAdmin: true,
	}
	superP.Normalize()

	SetHARuntime(&HARuntime{
		IAM: &v2TestIAMRepo{principals: map[string]*store.Principal{"u-root": superP}},
	})

	sess := &AgentSession{ID: "s-watch-1", OwnerUserID: "u-root", SourceCluster: "TST-1"}
	watchScope := BuildWatchReadOnlyScope(superP, sess, "w-g3", 1)

	if watchScope.ScopeVersion != AgentScopeVersionV2 || watchScope.AuthMode != AgentAuthModeWatch ||
		!watchScope.ReadOnlyCeiling || watchScope.IsSuperAdmin || watchScope.WatchID != "w-g3" ||
		watchScope.PermissionMode != agentUnattendedPermissionMode {
		t.Fatalf("unexpected Watch v2 scope: %+v", watchScope)
	}

	ctx := withAgentExecutionScope(context.Background(), watchScope)
	for _, blocked := range []string{
		"k8s_rollout_restart",
		"k8s_delete_pod",
		"k8s_apply_yaml",
		"host_exec",
		"send_wecom_notification",
		"personal_memory_write",
		"export_logs",
	} {
		if _, err := authorizeMCPTool(ctx, blocked, "TST-1", "default"); err == nil {
			t.Fatalf("G3 regression: super-admin /watch scope MUST deny %s", blocked)
		}
	}
	if _, err := authorizeMCPTool(ctx, "get_events", "TST-1", "default"); err != nil {
		t.Fatalf("watch scope should allow read-only get_events, got: %v", err)
	}
}

func TestScopeV2_BuildPermissionsCeilingAndBangShell(t *testing.T) {
	superP := &store.Principal{
		User:                store.UserSummary{ID: "u-sa", Username: "admin", Status: store.UserStatusActive, IsSuperAdmin: true, TokenVersion: 2},
		IsSuperAdmin:        true,
		PlatformPermissions: []string{"agent.shell.exec", "host.ssh.exec"},
	}
	superP.Normalize()
	superScope := BuildAgentExecutionScope(superP, "TST-1")
	if !superScope.IsV2() || !superScope.AllowPlatformShell || !superScope.HasAnyWriteTool || superScope.ReadOnlyCeiling || superScope.HostExecPolicy != HostExecPolicyOperate {
		t.Fatalf("unexpected super-admin scope v2: %+v", superScope)
	}
	if !scopeAllowsMCPTool(superScope, "export_logs") || !scopeAllowsMCPTool(superScope, "host_exec") {
		t.Fatalf("super-admin must have export_logs and host_exec: %v", superScope.AllowedMCPTools)
	}

	// platform-admin without agent.shell.exec must NOT get AllowPlatformShell
	platAdmin := &store.Principal{
		User:                store.UserSummary{ID: "u-pa", Username: "platadmin", Status: store.UserStatusActive},
		PlatformPermissions: []string{"agent.chat", "host.read", "host.exec.readonly"},
		ClusterGrants: map[string]*store.ClusterGrant{
			"TST-1": {
				ClusterPermissions: []string{"agent.chat", "pod.read", "log.read"},
				AllNamespaces:      true,
				AllNamespacePermissions: []string{"pod.read", "log.read"},
			},
		},
	}
	platAdmin.Normalize()
	paScope := BuildAgentExecutionScope(platAdmin, "TST-1")
	if paScope.AllowPlatformShell {
		t.Fatalf("user without agent.shell.exec must have AllowPlatformShell=false")
	}
	if !paScope.ReadOnlyCeiling || paScope.HasAnyWriteTool {
		t.Fatalf("viewer+host.exec.readonly without write tools should have ReadOnlyCeiling=true HasAnyWriteTool=false, got %+v", paScope)
	}
	if paScope.HostExecPolicy != HostExecPolicyReadonly {
		t.Fatalf("expected HostExecPolicy=readonly, got %q", paScope.HostExecPolicy)
	}
	for _, want := range []string{"export_logs", "probe_host", "host_exec", "get_inspection_snapshot"} {
		if !scopeAllowsMCPTool(paScope, want) {
			t.Fatalf("expected tool %s in AllowedMCPTools, got %v", want, paScope.AllowedMCPTools)
		}
	}
	for _, memWrite := range []string{"personal_memory_write", "personal_memory_delete"} {
		if !scopeAllowsMCPTool(paScope, memWrite) {
			t.Fatalf("interactive viewer user must receive %s in AllowedMCPTools: %v", memWrite, paScope.AllowedMCPTools)
		}
	}
	if scopeAllowsMCPTool(paScope, "propose_troubleshooting_experience") {
		t.Fatalf("readonly ceiling user must not receive propose_troubleshooting_experience in AllowedMCPTools: %v", paScope.AllowedMCPTools)
	}

	// EnforceChatScopeV2AndPermissionCeiling: bang shell blocked for non-shell user, bypassPermissions blocked, ClientIP captured
	bangReq := &AgentChatRequest{Message: "!ls -la", ExecutionScope: BuildAgentExecutionScope(platAdmin, "TST-1")}
	if err := EnforceChatScopeV2AndPermissionCeiling(platAdmin, bangReq, "10.1.2.3"); err == nil {
		t.Fatal("expected bang shell rejected for user without agent.shell.exec")
	}
	bypassReq := &AgentChatRequest{Message: "check pods", PermissionMode: "bypassPermissions", ExecutionScope: BuildAgentExecutionScope(platAdmin, "TST-1")}
	if err := EnforceChatScopeV2AndPermissionCeiling(platAdmin, bypassReq, "10.1.2.3"); err == nil {
		t.Fatal("expected bypassPermissions rejected for non-super-admin")
	}
	okReq := &AgentChatRequest{Message: "check pods", PermissionMode: "acceptEdits", ExecutionScope: BuildAgentExecutionScope(platAdmin, "TST-1")}
	if err := EnforceChatScopeV2AndPermissionCeiling(platAdmin, okReq, "10.1.2.3"); err != nil {
		t.Fatalf("unexpected error for viewer chat: %v", err)
	}
	if okReq.ExecutionScope.ClientIP != "10.1.2.3" || okReq.PermissionMode != "default" || !okReq.ExecutionScope.ReadOnlyCeiling {
		t.Fatalf("expected ClientIP=10.1.2.3, mode downgraded to default, ReadOnlyCeiling=true; got req=%+v scope=%+v", okReq, okReq.ExecutionScope)
	}

	// Super-admin bang shell allowed
	saBangReq := &AgentChatRequest{Message: "!id", PermissionMode: "bypassPermissions", ExecutionScope: BuildAgentExecutionScope(superP, "TST-1")}
	if err := EnforceChatScopeV2AndPermissionCeiling(superP, saBangReq, "10.9.9.9"); err != nil {
		t.Fatalf("super-admin bang shell + bypassPermissions should succeed: %v", err)
	}

	// Check readonly user with host.exec.readonly passes checkMCPToolPolicy for host_exec while K8s writes stay denied
	oldRT := GetHARuntime()
	t.Cleanup(func() {
		SetHARuntime(oldRT)
		clearRBACLocalCache()
	})
	clearRBACLocalCache()
	SetHARuntime(&HARuntime{
		IAM: &v2TestIAMRepo{principals: map[string]*store.Principal{"u-pa": platAdmin}},
	})
	paCtx := withAgentExecutionScope(context.Background(), paScope)
	if _, err := authorizeMCPTool(paCtx, "host_exec", "TST-1", ""); err != nil {
		t.Fatalf("interactive host.exec.readonly must pass checkMCPToolPolicy for host_exec, got %v", err)
	}
	if _, err := authorizeMCPTool(paCtx, "probe_host", "TST-1", ""); err != nil {
		t.Fatalf("host.read must allow probe_host, got %v", err)
	}
	if _, err := authorizeMCPTool(paCtx, "export_logs", "TST-1", "prod"); err != nil {
		t.Fatalf("log.read must allow export_logs, got %v", err)
	}
	if _, err := authorizeMCPTool(paCtx, "k8s_rollout_restart", "TST-1", "prod"); err == nil {
		t.Fatal("readonly user must be denied k8s_rollout_restart")
	}
	if _, err := authorizeMCPTool(paCtx, "personal_memory_write", "", ""); err != nil {
		t.Fatalf("interactive viewer must pass checkMCPToolPolicy for personal_memory_write, got %v", err)
	}
	if _, err := authorizeMCPTool(paCtx, "personal_memory_delete", "", ""); err != nil {
		t.Fatalf("interactive viewer must pass checkMCPToolPolicy for personal_memory_delete, got %v", err)
	}
	if _, err := authorizeMCPTool(paCtx, "propose_troubleshooting_experience", "", ""); err == nil {
		t.Fatal("interactive viewer must be denied propose_troubleshooting_experience")
	}
	planScope := *paScope
	planScope.PermissionMode = "plan"
	planCtx := withAgentExecutionScope(context.Background(), &planScope)
	if _, err := authorizeMCPTool(planCtx, "personal_memory_write", "", ""); err == nil {
		t.Fatal("plan mode must block personal_memory_write")
	}
	if _, err := authorizeMCPTool(planCtx, "personal_memory_delete", "", ""); err == nil {
		t.Fatal("plan mode must block personal_memory_delete")
	}
	watchScope := BuildWatchReadOnlyScope(platAdmin, &AgentSession{ID: "s-pa-watch", OwnerUserID: "u-pa", SourceCluster: "TST-1"}, "w-pa", 1)
	watchCtx := withAgentExecutionScope(context.Background(), watchScope)
	if _, err := authorizeMCPTool(watchCtx, "personal_memory_write", "", ""); err == nil {
		t.Fatal("/watch scope must block personal_memory_write")
	}
	if _, err := authorizeMCPTool(watchCtx, "personal_memory_delete", "", ""); err == nil {
		t.Fatal("/watch scope must block personal_memory_delete")
	}

	// Non-ReadOnlyCeiling SuperAdmin & Operator MUST still be blocked from all memory writes in plan mode
	opUser := &store.Principal{
		User: store.UserSummary{ID: "u-op", Username: "operator", Status: store.UserStatusActive},
		ClusterGrants: map[string]*store.ClusterGrant{
			"TST-1": {
				ClusterPermissions:      []string{"agent.chat", "workload.write"},
				AllNamespaces:           true,
				AllNamespacePermissions: []string{"workload.write"},
			},
		},
	}
	opUser.Normalize()
	SetHARuntime(&HARuntime{
		IAM: &v2TestIAMRepo{principals: map[string]*store.Principal{"u-pa": platAdmin, "u-sa": superP, "u-op": opUser}},
	})
	saPlanScope := *superScope
	saPlanScope.PermissionMode = "plan"
	saPlanCtx := withAgentExecutionScope(context.Background(), &saPlanScope)
	for _, memWrite := range []string{"personal_memory_write", "personal_memory_delete", "propose_troubleshooting_experience"} {
		if _, err := authorizeMCPTool(saPlanCtx, memWrite, "", ""); err == nil || !strings.Contains(err.Error(), "plan") {
			t.Fatalf("super-admin plan mode must block %s with plan error even when ReadOnlyCeiling=false, got: %v", memWrite, err)
		}
		if _, err := authorizeMCPTool(saPlanCtx, mcpToolPrefix+memWrite, "", ""); err == nil || !strings.Contains(err.Error(), "plan") {
			t.Fatalf("super-admin plan mode must block prefixed %s with plan error even when ReadOnlyCeiling=false, got: %v", memWrite, err)
		}
	}
	opPlanScope := BuildAgentExecutionScope(opUser, "TST-1")
	if opPlanScope.ReadOnlyCeiling {
		t.Fatalf("expected operator scope ReadOnlyCeiling=false, got %+v", opPlanScope)
	}
	opPlanScope.PermissionMode = "plan"
	opPlanCtx := withAgentExecutionScope(context.Background(), opPlanScope)
	for _, memWrite := range []string{"personal_memory_write", "personal_memory_delete", "propose_troubleshooting_experience"} {
		if _, err := authorizeMCPTool(opPlanCtx, memWrite, "", ""); err == nil || !strings.Contains(err.Error(), "plan") {
			t.Fatalf("operator plan mode must block %s with plan error even when ReadOnlyCeiling=false, got: %v", memWrite, err)
		}
	}
}

func TestDecision5_UniversalRedactionForSuperAdminInMCP(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "app-cfg", Namespace: "prod"},
			Data: map[string]string{
				"DB_PASSWORD": "super-secret-password-123",
				"APP_MODE":    "production",
			},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name:  "api",
							Image: "nginx:1.27",
							Env: []corev1.EnvVar{
								{Name: "API_TOKEN", Value: "tok-plain-secret-999"},
								{Name: "LOG_LEVEL", Value: "info"},
							},
						}},
					},
				},
			},
		},
	)
	superDec := &mcpAuthzDecision{
		Scope:        &AgentExecutionScope{UserID: "u-sa", IsSuperAdmin: true},
		IsSuperAdmin: true,
	}
	cmOut, err := getK8sResourceDetail(context.Background(), client, superDec, "configmap", "prod", "app-cfg")
	if err != nil {
		t.Fatal(err)
	}
	rawCM, _ := json.Marshal(cmOut)
	if strings.Contains(string(rawCM), "super-secret-password-123") || !strings.Contains(string(rawCM), RedactedSecretPlaceholder) {
		t.Fatalf("Decision #5 violation: ConfigMap secret leaked to super-admin MCP output: %s", string(rawCM))
	}

	depOut, err := getK8sResourceDetail(context.Background(), client, superDec, "deployment", "prod", "api")
	if err != nil {
		t.Fatal(err)
	}
	rawDep, _ := json.Marshal(depOut)
	if strings.Contains(string(rawDep), "tok-plain-secret-999") || !strings.Contains(string(rawDep), RedactedSecretPlaceholder) {
		t.Fatalf("Decision #5 violation: Deployment env secret leaked to super-admin MCP output: %s", string(rawDep))
	}
}

func TestAuditIngesterV2_PlatformAndHostAttributionStream(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	var mu sync.Mutex
	var gotPlats []store.AuditPlatformLog
	var gotHosts []store.AuditHostLog
	repo := &captureV2AuditRepo{
		onPlat: func(rows []store.AuditPlatformLog) {
			mu.Lock()
			gotPlats = append(gotPlats, rows...)
			mu.Unlock()
		},
		onHost: func(rows []store.AuditHostLog) {
			mu.Lock()
			gotHosts = append(gotHosts, rows...)
			mu.Unlock()
		},
	}

	oldRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs, Audit: repo})
	t.Cleanup(func() {
		ShutdownAuditIngester(context.Background())
		SetHARuntime(oldRT)
	})

	startAuditIngesterWithConfig(context.Background(), auditIngesterConfig{
		batchSize:     10,
		flushInterval: 30 * time.Millisecond,
		reclaimIdle:   time.Second,
		reclaimEvery:  time.Second,
		maxRetries:    2,
		queueCap:      64,
	})

	AppendPlatformAuditAsync(PlatformAuditEntry{
		UserID:    "u-alice",
		Actor:     "alice",
		ActorType: AuditActorTypeHumanViaAI,
		ViaAgent:  true,
		SessionID: "sess-v2-1",
		TurnID:    "turn-v2-1",
		ToolUseID: "tu-v2-1",
		ToolName:  "mcp__kubea__k8s_rollout_restart",
		Method:    "POST",
		Path:      "/api/agent/mcp/k8s_rollout_restart",
		Action:    "AI 滚动重启 Deployment",
		Cluster:   "TST-1",
		Kind:      "Deployment",
		Namespace: "prod",
		Name:      "web",
		Status:    200,
	})
	hLog := NewHostAuditLog(filepath.Join(t.TempDir(), "host.jsonl"))
	hLog.Append(HostAuditEntry{
		UserID:       "u-alice",
		Actor:        "alice",
		ActorType:    AuditActorTypeHumanViaAI,
		ViaAgent:     true,
		SessionID:    "sess-v2-1",
		TurnID:       "turn-v2-1",
		ToolUseID:    "tu-host-1",
		HostID:       "h-1",
		HostName:     "node-1",
		HostIP:       "10.0.0.1",
		SSHUser:      "ops",
		Action:       "ai_exec",
		Command:      "df -h",
		RiskLevel:    "normal",
		RiskTier:     "tier0",
		ApprovalMode: "auto_approve",
	})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := len(gotPlats) >= 1 && len(gotHosts) >= 1
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(gotPlats) != 1 || gotPlats[0].ActorType != AuditActorTypeHumanViaAI || !gotPlats[0].ViaAgent || gotPlats[0].TurnID != "turn-v2-1" || gotPlats[0].ToolName != "mcp__kubea__k8s_rollout_restart" {
		t.Fatalf("platform v2 stream did not preserve 031 fields: %+v", gotPlats)
	}
	if len(gotHosts) != 1 || gotHosts[0].ActorType != AuditActorTypeHumanViaAI || !gotHosts[0].ViaAgent || gotHosts[0].RiskTier != "tier0" || gotHosts[0].ApprovalMode != "auto_approve" {
		t.Fatalf("host v2 stream did not preserve 031 fields: %+v", gotHosts)
	}
	// Verify V2 consumer group was created on RedisKeyAuditIngestStreamV2
	if _, err := rs.Client().XInfoGroups(context.Background(), store.RedisKeyAuditIngestStreamV2).Result(); err != nil {
		t.Fatalf("expected ingest_v2 stream group created: %v", err)
	}
}

type captureV2AuditRepo struct {
	store.AuditRepository
	onPlat func([]store.AuditPlatformLog)
	onHost func([]store.AuditHostLog)
}

func (r *captureV2AuditRepo) AppendPlatformLog(_ context.Context, e store.AuditPlatformLog) error {
	r.onPlat([]store.AuditPlatformLog{e})
	return nil
}
func (r *captureV2AuditRepo) AppendPlatformLogsBatch(_ context.Context, rows []store.AuditPlatformLog) (int, error) {
	r.onPlat(rows)
	return len(rows), nil
}
func (r *captureV2AuditRepo) AppendHostLog(_ context.Context, e store.AuditHostLog) error {
	r.onHost([]store.AuditHostLog{e})
	return nil
}
func (r *captureV2AuditRepo) AppendHostLogsBatch(_ context.Context, rows []store.AuditHostLog) (int, error) {
	r.onHost(rows)
	return len(rows), nil
}

func TestExternalMCP_VisibleRolesAndWritePermissionGate(t *testing.T) {
	plugins, ext, web, _ := newP4TestServices(t)
	ctx := context.Background()
	prevLoopback := externalMCPAllowLoopbackInTest
	externalMCPAllowLoopbackInTest = true
	t.Cleanup(func() { externalMCPAllowLoopbackInTest = prevLoopback })

	srv := mcp.NewServer(&mcp.Implementation{Name: "role-mcp", Version: "1"}, nil)
	type emptyIn struct{}
	mcp.AddTool(srv, &mcp.Tool{Name: "read_info", Description: "read"}, func(context.Context, *mcp.CallToolRequest, emptyIn) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
	})
	mcp.AddTool(srv, &mcp.Tool{Name: "mutate_thing", Description: "write"}, func(context.Context, *mcp.CallToolRequest, emptyIn) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "mutated"}}}, nil, nil
	})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	defer ts.Close()

	enabled := true
	if _, err := plugins.UpdatePlugin(ctx, AgentPluginIDExternalMCP, AgentPluginUpdateRequest{Enabled: &enabled}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.UpdatePlugin(ctx, AgentPluginIDWebAccess, AgentPluginUpdateRequest{Enabled: &enabled, Config: map[string]any{"allowed_domains": []string{"127.0.0.1"}}}, "admin"); err != nil {
		t.Fatal(err)
	}

	created, err := ext.CreateServer(ctx, ExternalMCPCreateRequest{
		Name:                    "ops-ext",
		Transport:               ExternalMCPTransportStreamableHTTP,
		EndpointURL:             ts.URL,
		VisibleRoles:            []string{"cluster-operator"},
		VisibleClusters:         []string{"c1"},
		ApprovedReadonlyTools:   []string{"read_info"},
		RequiredWritePermission: "agent.settings.manage",
		Enabled:                 &enabled,
	}, "admin", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if len(created.VisibleRoles) != 1 || created.VisibleRoles[0] != "cluster-operator" || created.RequiredWritePermission != "agent.settings.manage" {
		t.Fatalf("unexpected created view: %+v", created)
	}

	opPrincipal := &store.Principal{
		User:  store.UserSummary{ID: "u-op", Username: "op"},
		Roles: []store.RoleBindingSummary{{RoleCode: "cluster-operator", ScopeType: store.ScopeCluster, Cluster: "c1"}},
	}
	opPrincipal.Normalize()
	opScope := &AgentExecutionScope{UserID: "u-op", Actor: "op", TargetCluster: "c1", ScopeVersion: AgentScopeVersionV2, AuthMode: AgentAuthModeInteractive}

	cat, err := ext.GetCatalogForPrincipal(ctx, opScope, opPrincipal)
	if err != nil || len(cat.Servers) != 1 {
		t.Fatalf("role-visible user should see server in catalog: err=%v cat=%+v", err, cat)
	}
	sha := cat.Servers[0].ObservedCatalogSchemaSHA256

	// Unapproved mutating tool MUST be blocked even with SingleApproved=true because op lacks agent.settings.manage
	if _, err := ext.InvokeForScope(ctx, opScope, opPrincipal, ExternalMCPInvokeRequest{
		ServerID: created.ID, ToolName: "mutate_thing", Revision: created.Revision,
		ObservedCatalogSchemaSHA256: sha, SingleApproved: true,
	}); !errors.Is(err, ErrExternalMCPForbidden) {
		t.Fatalf("expected ErrExternalMCPForbidden for user without RequiredWritePermission, got %v", err)
	}

	// Admin holding agent.settings.manage MUST fail closed without a Go-minted ticket even when SingleApproved=true
	adminP := &store.Principal{
		User:                store.UserSummary{ID: "u-mgr", Username: "mgr"},
		PlatformPermissions: []string{"agent.settings.manage"},
		Roles:               []store.RoleBindingSummary{{RoleCode: "cluster-operator", ScopeType: store.ScopeCluster, Cluster: "c1"}},
	}
	adminP.Normalize()
	adminScope := &AgentExecutionScope{
		UserID: "u-mgr", Actor: "mgr", SessionID: "sess-ext-1", TurnID: "turn-ext-1",
		TargetCluster: "c1", ScopeVersion: AgentScopeVersionV2, AuthMode: AgentAuthModeInteractive,
	}
	if _, err := ext.InvokeForScope(ctx, adminScope, adminP, ExternalMCPInvokeRequest{
		ServerID: created.ID, ToolName: "mutate_thing", Revision: created.Revision,
		ObservedCatalogSchemaSHA256: sha, SingleApproved: true, ToolUseID: "tu-ext-1",
	}); !errors.Is(err, ErrExternalMCPForbidden) {
		t.Fatalf("expected ErrExternalMCPForbidden without Go-minted approval ticket, got %v", err)
	}
	// Mint single-use Go ticket -> succeeds ONCE, replay fails closed
	savedExtApprovals := ExtMCPApprovals
	ExtMCPApprovals = NewExtMCPApprovalStore(nil)
	t.Cleanup(func() { ExtMCPApprovals = savedExtApprovals })
	if err := ExtMCPApprovals.MintApprovalTicket(ctx, ExtMCPApprovalTicket{
		UserID: "u-mgr", SessionID: "sess-ext-1", TurnID: "turn-ext-1", ToolUseID: "tu-ext-1",
		ServerID: created.ID, ToolName: "mutate_thing", ArgsSHA256: ComputeExtMCPArgsHash(nil),
	}); err != nil {
		t.Fatalf("MintApprovalTicket failed: %v", err)
	}
	if _, err := ext.InvokeForScope(WithMCPToolUseID(ctx, "tu-ext-1"), adminScope, adminP, ExternalMCPInvokeRequest{
		ServerID: created.ID, ToolName: "mutate_thing", Revision: created.Revision,
		ObservedCatalogSchemaSHA256: sha, SingleApproved: true, ToolUseID: "tu-ext-1",
	}); err != nil {
		t.Fatalf("expected user holding RequiredWritePermission + valid ticket to succeed, got %v", err)
	}
	if _, err := ext.InvokeForScope(WithMCPToolUseID(ctx, "tu-ext-1"), adminScope, adminP, ExternalMCPInvokeRequest{
		ServerID: created.ID, ToolName: "mutate_thing", Revision: created.Revision,
		ObservedCatalogSchemaSHA256: sha, SingleApproved: true, ToolUseID: "tu-ext-1",
	}); !errors.Is(err, ErrExternalMCPForbidden) {
		t.Fatalf("expected replay of single-use ext MCP ticket to fail closed, got %v", err)
	}

	// WebAccess.FetchForScope blocks unattended modes
	if _, err := web.FetchForScope(ctx, &AgentExecutionScope{AuthMode: AgentAuthModeWatch}, WebAccessFetchRequest{URL: ts.URL}); !errors.Is(err, ErrWebAccessForbidden) {
		t.Fatalf("expected unattended FetchForScope forbidden, got %v", err)
	}
}

func TestSidecarSettings_HostExecFieldsAndCapabilitiesProjection(t *testing.T) {
	dir := t.TempDir()
	ss, err := NewAgentSidecarSettingsStore(filepath.Join(dir, "sidecar.json"))
	if err != nil {
		t.Fatal(err)
	}
	if ss.Get().EffectiveHostExecTier0Policy() != HostExecTier0PolicyAutoApprove || ss.Get().EffectiveHostExecRequireNonRootForNormalUsers() {
		t.Fatalf("unexpected default host_exec settings: %+v", ss.Get())
	}
	if err := ss.Set(SidecarSettings{HostExecTier0Policy: "invalid_mode"}); err == nil {
		t.Fatal("expected invalid host_exec_tier0_policy rejected")
	}
	reqNonRoot := true
	if err := ss.Set(SidecarSettings{
		HostExecTier0Policy:                  HostExecTier0PolicySessionOnce,
		HostExecRequireNonRootForNormalUsers: &reqNonRoot,
	}); err != nil {
		t.Fatal(err)
	}
	if got := ss.Get(); got.EffectiveHostExecTier0Policy() != HostExecTier0PolicySessionOnce || !got.EffectiveHostExecRequireNonRootForNormalUsers() {
		t.Fatalf("failed to persist new host_exec settings: %+v", got)
	}

	svc := &AgentService{
		SidecarSettings: ss,
		cfg:             &config.AgentConfig{SidecarToken: "cap-test-tok"},
	}
	viewer := &store.Principal{
		User:  store.UserSummary{ID: "u-v", Username: "viewer"},
		Roles: []store.RoleBindingSummary{{RoleCode: "namespace-viewer", RoleName: "命名空间只读", ScopeType: store.ScopeNamespace, Cluster: "TST-1", Namespaces: []string{"ns-a"}}},
		ClusterGrants: map[string]*store.ClusterGrant{
			"TST-1": {NamespacePermissions: map[string][]string{"ns-a": {"agent.chat", "pod.read", "log.read"}}},
		},
	}
	viewer.Normalize()
	caps, err := svc.SessionCapabilitiesForPrincipal(context.Background(), &AgentSession{ID: "default", SourceCluster: "TST-1"}, viewer, "TST-1")
	if err != nil {
		t.Fatal(err)
	}
	if caps.AllowPlatformShell || caps.HasWriteTools || caps.HostExecPolicy != HostExecPolicyNone || caps.HostExecTier0Policy != HostExecTier0PolicySessionOnce {
		t.Fatalf("unexpected viewer capabilities: %+v", caps)
	}
	if caps.EffectiveRoleSummary != "命名空间只读" || len(caps.AuthorizedNamespaces) != 1 || caps.AuthorizedNamespaces[0] != "ns-a" {
		t.Fatalf("unexpected role/ns projection: %+v", caps)
	}
	for _, m := range caps.AllowedPermissionModes {
		if m == "bypassPermissions" || m == "auto" {
			t.Fatalf("pure viewer must not receive %s in allowed_permission_modes: %v", m, caps.AllowedPermissionModes)
		}
	}
}

func TestK8sWriteTools_PlatformAuditAttributionAndObjectAnnotations(t *testing.T) {
	savedPlatformAudit := PlatformAudit
	savedK8sMap := K8s.ClientMap
	t.Cleanup(func() {
		PlatformAudit = savedPlatformAudit
		K8s.ClientMap = savedK8sMap
	})
	InitPlatformAudit(filepath.Join(t.TempDir(), "plat_k8s_write.jsonl"))

	dec := &mcpAuthzDecision{
		Scope: &AgentExecutionScope{
			UserID:        "u-ops",
			Actor:         "alice",
			SessionID:     "sess-k8s-1",
			TurnID:        "turn-k8s-1",
			ClientIP:      "10.5.6.7",
			TargetCluster: "TST-1",
			ScopeVersion:  AgentScopeVersionV2,
			AuthMode:      AgentAuthModeInteractive,
		},
		UserID:     "u-ops",
		Actor:      "alice",
		EffCluster: "TST-1",
	}

	// 1. Verify annotation builder stamps non-PII kubea.io/* annotations and strips control chars
	ann := buildAgentK8sAttributionAnnotations(dec)
	if ann["kubea.io/actor"] != "alice" || ann["kubea.io/via-agent"] != "true" ||
		ann["kubea.io/session-id"] != "sess-k8s-1" || ann["kubea.io/turn-id"] != "turn-k8s-1" {
		t.Fatalf("unexpected kubea.io attribution annotations: %+v", ann)
	}
	if got := sanitizeK8sAnnotationValue("bad\r\nval\x00"+strings.Repeat("x", 200), k8sAttributionMaxValueLen); strings.ContainsAny(got, "\r\n\x00") || len(got) > k8sAttributionMaxValueLen {
		t.Fatalf("sanitizeK8sAnnotationValue failed: len=%d val=%q", len(got), got)
	}

	// 2. Verify recordMCPToolPlatformAudit emits full 031 attribution
	ctx := WithMCPToolUseID(context.Background(), "tu-k8s-99")
	recordMCPToolPlatformAudit(ctx, dec, "k8s_rollout_restart", "POST", "AI 滚动重启 Deployment", "Deployment", "prod", "web", 200, time.Now().Add(-15*time.Millisecond))
	total, items := PlatformAudit.ListWithFilter(store.AuditPlatformFilter{SessionID: "sess-k8s-1", Page: 1, PageSize: 10})
	if total != 1 || len(items) != 1 {
		t.Fatalf("expected 1 platform audit entry for sess-k8s-1, got total=%d items=%+v", total, items)
	}
	e := items[0]
	if e.Actor != "alice" || e.ActorType != AuditActorTypeHumanViaAI || !e.ViaAgent ||
		e.SessionID != "sess-k8s-1" || e.TurnID != "turn-k8s-1" || e.ToolUseID != "tu-k8s-99" ||
		e.ToolName != "mcp__kubea__k8s_rollout_restart" || e.ClientIP != "10.5.6.7" ||
		e.Cluster != "TST-1" || e.Kind != "Deployment" || e.Namespace != "prod" || e.Name != "web" {
		t.Fatalf("unexpected K8s write platform audit entry: %+v", e)
	}
}
