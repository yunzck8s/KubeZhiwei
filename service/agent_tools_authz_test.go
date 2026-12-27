package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/alertmanager/template"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func connectAgentMCPWithHeaders(t *testing.T, endpoint string, headers map[string]string) (*mcp.ClientSession, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	httpClient := &http.Client{
		Transport: &headerRoundTripper{
			base:    http.DefaultTransport,
			headers: headers,
		},
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "authz-test", Version: "v0"}, nil)
	return client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   endpoint,
		MaxRetries: -1,
		HTTPClient: httpClient,
	}, nil)
}

func seedIAMUserWithPerms(t *testing.T, repo *memIAMRepo, id, username, status string, superAdmin bool, platPerms []string, clusterPerms map[string]*store.ClusterGrant) *store.Principal {
	t.Helper()
	ctx := context.Background()
	u := &store.UserRecord{
		UserSummary: store.UserSummary{
			ID:           id,
			Username:     username,
			DisplayName:  username,
			Status:       status,
			IsSuperAdmin: superAdmin,
		},
		PasswordHash: "hash",
	}
	if err := repo.CreateUser(ctx, u); err != nil {
		t.Fatalf("CreateUser(%s): %v", id, err)
	}
	var bindings []store.UserRoleBinding
	if len(platPerms) > 0 {
		rl := &store.Role{ID: "r-plat-" + id, Code: "r-plat-" + id, Name: "Plat", ScopeLevel: store.ScopePlatform, Permissions: platPerms}
		if err := repo.CreateRole(ctx, rl); err != nil {
			t.Fatalf("CreateRole plat: %v", err)
		}
		bindings = append(bindings, store.UserRoleBinding{UserID: id, RoleID: rl.ID, ScopeType: store.ScopePlatform})
	}
	for cluster, cg := range clusterPerms {
		if cg == nil {
			continue
		}
		if len(cg.ClusterPermissions) > 0 {
			rl := &store.Role{ID: "r-clus-" + id + "-" + cluster, Code: "r-clus-" + id + "-" + cluster, Name: "Clus", ScopeLevel: store.ScopeCluster, Permissions: cg.ClusterPermissions}
			if err := repo.CreateRole(ctx, rl); err != nil {
				t.Fatalf("CreateRole clus: %v", err)
			}
			bindings = append(bindings, store.UserRoleBinding{UserID: id, RoleID: rl.ID, ScopeType: store.ScopeCluster, Cluster: cluster})
		}
		if cg.AllNamespaces && len(cg.AllNamespacePermissions) > 0 {
			rl := &store.Role{ID: "r-allns-" + id + "-" + cluster, Code: "r-allns-" + id + "-" + cluster, Name: "AllNS", ScopeLevel: store.ScopeNamespace, Permissions: cg.AllNamespacePermissions}
			if err := repo.CreateRole(ctx, rl); err != nil {
				t.Fatalf("CreateRole allns: %v", err)
			}
			bindings = append(bindings, store.UserRoleBinding{UserID: id, RoleID: rl.ID, ScopeType: store.ScopeNamespace, Cluster: cluster, AllNamespaces: true})
		}
		for ns, perms := range cg.NamespacePermissions {
			rl := &store.Role{ID: "r-ns-" + id + "-" + cluster + "-" + ns, Code: "r-ns-" + id + "-" + cluster + "-" + ns, Name: "NS", ScopeLevel: store.ScopeNamespace, Permissions: perms}
			if err := repo.CreateRole(ctx, rl); err != nil {
				t.Fatalf("CreateRole ns: %v", err)
			}
			bindings = append(bindings, store.UserRoleBinding{UserID: id, RoleID: rl.ID, ScopeType: store.ScopeNamespace, Cluster: cluster, Namespaces: []string{ns}})
		}
	}
	if len(bindings) > 0 {
		if err := repo.ReplaceUserBindings(ctx, id, bindings); err != nil {
			t.Fatalf("ReplaceUserBindings: %v", err)
		}
	}
	p, err := repo.ResolvePrincipal(ctx, id)
	if err != nil {
		t.Fatalf("ResolvePrincipal: %v", err)
	}
	return p
}

func TestMCPHandlerScopeTokenEnforcementAndFailClosedInHA(t *testing.T) {
	savedHA := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(savedHA) })

	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, HAEnabled: true})

	mcpURL := setupAgentMCPTestServer(t, &config.AgentConfig{
		Enabled:  true,
		MCPToken: "mcp-ha-shared-secret",
	})

	// 1. Missing X-Kubea-MCP-Scope fails closed (403) in HA IAM mode
	if _, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization": "Bearer mcp-ha-shared-secret",
	}); err == nil {
		t.Fatal("expected missing X-Kubea-MCP-Scope to be rejected in HA IAM mode")
	}

	// 2. Tampered or expired X-Kubea-MCP-Scope fails closed (403)
	if _, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer mcp-ha-shared-secret",
		"X-Kubea-MCP-Scope": "tampered.sig",
	}); err == nil {
		t.Fatal("expected invalid X-Kubea-MCP-Scope to be rejected")
	}

	expiredTok, err := SignAgentMCPScopeToken("mcp-ha-shared-secret", &AgentExecutionScope{
		UserID:     "u-exp",
		IssuedAt:   time.Now().Add(-2 * time.Hour).Unix(),
		ExpiresAt:  time.Now().Add(-time.Hour).Unix(),
		SystemKind: AgentSessionKindSchedule,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer mcp-ha-shared-secret",
		"X-Kubea-MCP-Scope": expiredTok,
	}); err == nil {
		t.Fatal("expected expired X-Kubea-MCP-Scope to be rejected")
	}

	// 3. Even when HA is nil (dev mode), malformed X-Kubea-MCP-Scope header must be rejected
	SetHARuntime(nil)
	if _, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer mcp-ha-shared-secret",
		"X-Kubea-MCP-Scope": "bad.token",
	}); err == nil {
		t.Fatal("expected malformed X-Kubea-MCP-Scope to be rejected even when HARuntime is nil")
	}
}

func TestMCPToolsEnforceLiveRBACRevocationAndCrossClusterIsolation(t *testing.T) {
	savedHA := GetHARuntime()
	savedK8s := K8s
	savedHosts := Hosts
	savedOOM := OOMDump
	savedLogQuery := LogQuery
	savedNotify := NotifyStore
	savedAlert := AlertPipe
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		K8s = savedK8s
		Hosts = savedHosts
		OOMDump = savedOOM
		LogQuery = savedLogQuery
		NotifyStore = savedNotify
		AlertPipe = savedAlert
		handleRBACInvalidateTopic("rbac:all")
	})

	var tstK8sHits atomic.Int32
	tstK8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tstK8sHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/namespaces/prod/pods/api-pod":
			_, _ = w.Write([]byte(`{"kind":"Pod","apiVersion":"v1","metadata":{"name":"api-pod","namespace":"prod"},"status":{"phase":"Running"}}`))
		case "/api/v1/events", "/api/v1/namespaces/prod/events":
			_, _ = w.Write([]byte(`{"kind":"EventList","apiVersion":"v1","items":[` +
				`{"metadata":{"name":"ev1","namespace":"prod"},"involvedObject":{"kind":"Pod","name":"api-pod"},"type":"Warning","reason":"BackOff","message":"prod err","count":1},` +
				`{"metadata":{"name":"ev2","namespace":"kube-system"},"involvedObject":{"kind":"Pod","name":"coredns"},"type":"Warning","reason":"BackOff","message":"sys err","count":1}` +
				`]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tstK8sSrv.Close()

	csTST, err := kubernetes.NewForConfig(&rest.Config{Host: tstK8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	K8s = k8s{
		ClientMap:     map[string]*kubernetes.Clientset{"TST-1": csTST},
		RestConfigMap: map[string]*rest.Config{"TST-1": {Host: tstK8sSrv.URL}},
		KubeConfMap:   map[string]string{"TST-1": "/fake/tst"},
	}
	K8s.SetDefaultClusterForTest("TST-1")

	vlogSrv := mockVLogQueryServer(t, "/select/logsql/query", []string{
		`{"_msg":"prod-log-hit","_time":"2026-11-24T01:00:00Z","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"api-pod"}`,
		`{"_msg":"sys-log-leak","_time":"2026-11-24T01:00:00Z","kubernetes.pod_namespace":"kube-system","kubernetes.pod_name":"coredns"}`,
	})
	defer vlogSrv.Close()
	InitLogQueryService(&config.LogOOMAutoDumpConfig{
		ForceBackend: "vlog_cluster",
		Backends:     config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	})

	hs, err := NewHostStore(filepath.Join(t.TempDir(), "hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	Hosts = hs
	Hosts.mu.Lock()
	Hosts.data.Hosts = append(Hosts.data.Hosts, HostAsset{ID: "h-1", Name: "node-1", IP: "10.0.0.10", Status: "online"})
	Hosts.mu.Unlock()

	InitOOMDumpService()
	OOMDump.records["d-tst-prod"] = &model.DumpRecord{ID: "d-tst-prod", Cluster: "TST-1", Namespace: "prod", PodName: "api-pod", OccurredAt: time.Now()}
	OOMDump.records["d-tst-sys"] = &model.DumpRecord{ID: "d-tst-sys", Cluster: "TST-1", Namespace: "kube-system", PodName: "coredns", OccurredAt: time.Now()}
	OOMDump.records["d-prod2"] = &model.DumpRecord{ID: "d-prod2", Cluster: "PROD-2", Namespace: "prod", PodName: "other-pod", OccurredAt: time.Now()}

	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, HAEnabled: true})
	alice := seedIAMUserWithPerms(t, repo, "u-alice", "alice", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions: []string{"agent.chat"},
			NamespacePermissions: map[string][]string{
				"prod": {"pod.read", "event.read", "log.read", "oom.read"},
			},
		},
	})

	mcpURL := setupAgentMCPTestServer(t, &config.AgentConfig{
		Enabled:  true,
		MCPToken: "mcp-authz-secret",
	})
	scope := BuildAgentExecutionScope(alice, "TST-1")
	if scope.AllowPlatformShell || scope.AllowMemoryWrite {
		t.Fatalf("cluster-scoped user must not receive AllowPlatformShell or AllowMemoryWrite: %+v", scope)
	}
	scopeTok, err := SignAgentMCPScopeToken("mcp-authz-secret", scope)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer mcp-authz-secret",
		"X-Kubea-MCP-Scope": scopeTok,
	})
	if err != nil {
		t.Fatalf("connectAgentMCPWithHeaders failed: %v", err)
	}
	defer sess.Close()

	// Platform & remediation tools denied for cluster-scoped user
	for _, blocked := range []struct {
		name string
		args map[string]any
	}{
		{"list_hosts", map[string]any{}},
		{"probe_host", map[string]any{"host": "h-1"}},
		{"host_exec", map[string]any{"host": "h-1", "command": "id"}},
		{"host_file_read", map[string]any{"host": "h-1", "path": "/etc/hosts"}},
		{"list_wecom_targets", map[string]any{}},
		{"send_wecom_notification", map[string]any{"title": "t", "content": "c"}},
		{"get_slo_status", map[string]any{"domain": "api.example.com"}},
		{remediationToolDeletePod, map[string]any{"namespace": "prod", "pod": "api-pod", "reason": "test"}},
	} {
		if out := callToolText(t, sess, blocked.name, blocked.args); !strings.HasPrefix(out, "ERROR: 权限不足") {
			t.Fatalf("%s should return permission denied ERROR, got: %s", blocked.name, out)
		}
	}

	// Cross-cluster call for unregistered PROD-2 must fail closed without touching TST-1 K8s client
	hitsBefore := tstK8sHits.Load()
	if out := callToolText(t, sess, "get_pod_detail", map[string]any{"cluster": "PROD-2", "namespace": "prod", "pod": "api-pod"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("expected PROD-2 pod detail to fail closed, got: %s", out)
	}
	if tstK8sHits.Load() != hitsBefore {
		t.Fatal("unauthorized PROD-2 call leaked through to TST-1 K8s client")
	}

	// Unauthorized namespace denied; authorized namespace allowed
	if out := callToolText(t, sess, "get_pod_detail", map[string]any{"namespace": "kube-system", "pod": "coredns"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("expected kube-system pod detail denied, got: %s", out)
	}
	if out := callToolText(t, sess, "get_pod_detail", map[string]any{"namespace": "prod", "pod": "api-pod"}); strings.HasPrefix(out, "ERROR:") || !strings.Contains(out, "api-pod") {
		t.Fatalf("expected prod pod detail allowed, got: %s", out)
	}

	// Unfiltered events, logs, and OOM dumps filter to authorized cluster & namespaces only
	evOut := callToolText(t, sess, "get_events", map[string]any{})
	if !strings.Contains(evOut, "prod err") || strings.Contains(evOut, "sys err") {
		t.Fatalf("get_events leaked unauthorized namespace event: %s", evOut)
	}
	var events map[string]any
	if err := json.Unmarshal([]byte(evOut), &events); err != nil || events["total"] != float64(1) || events["shown"] != float64(1) || events["omitted"] != float64(0) || events["is_complete"] != true {
		t.Fatalf("get_events must count only authorized events before limiting: %s", evOut)
	}
	logOut := callToolText(t, sess, "query_logs", map[string]any{})
	if !strings.Contains(logOut, "prod-log-hit") || strings.Contains(logOut, "sys-log-leak") {
		t.Fatalf("query_logs leaked unauthorized namespace log: %s", logOut)
	}
	oomOut := callToolText(t, sess, "list_oom_dumps", map[string]any{})
	if !strings.Contains(oomOut, "d-tst-prod") || strings.Contains(oomOut, "d-tst-sys") || strings.Contains(oomOut, "d-prod2") {
		t.Fatalf("list_oom_dumps leaked unauthorized dump: %s", oomOut)
	}

	// Mid-turn live revocation takes effect immediately on the next MCP call using the same token!
	_ = repo.ReplaceUserBindings(context.Background(), "u-alice", nil)
	handleRBACInvalidateTopic("rbac:u-alice")
	if out := callToolText(t, sess, "get_pod_detail", map[string]any{"namespace": "prod", "pod": "api-pod"}); !strings.HasPrefix(out, "ERROR: 权限不足") && !strings.HasPrefix(out, "ERROR: k8s ops forbidden") {
		t.Fatalf("expected mid-turn revoked user to fail on next tool call, got: %s", out)
	}

	// Disabled user rejected immediately even if scope token is still unexpired
	_ = repo.UpdateUserStatus(context.Background(), "u-alice", store.UserStatusDisabled)
	handleRBACInvalidateTopic("rbac:u-alice")
	if out := callToolText(t, sess, "get_events", map[string]any{}); !strings.HasPrefix(out, "ERROR: 权限不足") && !strings.HasPrefix(out, "ERROR: k8s ops forbidden") {
		t.Fatalf("expected disabled user to fail mid-turn, got: %s", out)
	}
}

func TestMCPToolsSystemScopesAlertsCRDRedactionAndAuditIdentity(t *testing.T) {
	savedHA := GetHARuntime()
	savedK8s := K8s
	savedHosts := Hosts
	savedAlert := AlertPipe
	savedNotify := NotifyStore
	savedConsumer := scheduleNotifyTokenConsumer
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		K8s = savedK8s
		Hosts = savedHosts
		AlertPipe = savedAlert
		NotifyStore = savedNotify
		scheduleNotifyTokenConsumer = savedConsumer
		handleRBACInvalidateTopic("rbac:all")
	})

	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, HAEnabled: false})

	silences, _ := NewSilenceStore(filepath.Join(t.TempDir(), "sil.json"))
	AlertPipe = &AlertPipeline{
		silences: silences,
		states: map[string]*alertState{
			"a-tst-prod": {
				alert: template.Alert{Status: "firing", Labels: template.KV{"alertname": "ProdAlert", "cluster": "TST-1", "namespace": "prod", "pod": "p1"}},
			},
			"a-tst-sys": {
				alert: template.Alert{Status: "firing", Labels: template.KV{"alertname": "SysAlert", "cluster": "TST-1", "namespace": "kube-system", "pod": "p2"}},
			},
			"a-prod2": {
				alert: template.Alert{Status: "firing", Labels: template.KV{"alertname": "OtherClusterAlert", "cluster": "PROD-2", "namespace": "prod"}},
			},
		},
	}

	hs, _ := NewHostStore(filepath.Join(t.TempDir(), "hosts.json"))
	Hosts = hs
	Hosts.mu.Lock()
	Hosts.data.Hosts = append(Hosts.data.Hosts, HostAsset{ID: "h-1", Name: "host-01", IP: "10.0.0.5", Status: "online"})
	Hosts.mu.Unlock()

	K8s = k8s{
		ClientMap:   map[string]*kubernetes.Clientset{"TST-1": nil, "PROD-2": nil},
		KubeConfMap: map[string]string{"TST-1": "/tst", "PROD-2": "/prod2"},
	}
	K8s.SetDefaultClusterForTest("TST-1")

	mcpURL := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true, MCPToken: "sys-secret"})

	// 1. User with monitor.observability.read + alert.read (ns prod) + monitor.sla.read on PROD-2:
	// - get_inspection_snapshot must omit hosts
	// - list_active_alerts must exclude PROD-2 and kube-system
	// - get_slo_status must deny PROD-2 non-default cluster unless superadmin
	obsUser := seedIAMUserWithPerms(t, repo, "u-obs", "obs-user", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:   []string{"agent.chat", "monitor.observability.read", "alert.read"},
			NamespacePermissions: map[string][]string{"prod": {"pod.read"}},
		},
		"PROD-2": {
			ClusterPermissions: []string{"agent.chat", "monitor.sla.read"},
		},
	})
	obsScope := BuildAgentExecutionScope(obsUser, "TST-1")
	obsTok, _ := SignAgentMCPScopeToken("sys-secret", obsScope)
	obsSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer sys-secret",
		"X-Kubea-MCP-Scope": obsTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer obsSess.Close()

	snapOut := callToolText(t, obsSess, "get_inspection_snapshot", map[string]any{"domains": []string{"alerts", "backup_hosts"}})
	if strings.Contains(snapOut, "host-01") || strings.Contains(snapOut, `"hosts":`) {
		t.Fatalf("non-host-reader snapshot must omit hosts completely, got: %s", snapOut)
	}
	if !strings.Contains(snapOut, "ProdAlert") || strings.Contains(snapOut, "OtherClusterAlert") || strings.Contains(snapOut, "SysAlert") {
		t.Fatalf("snapshot alerts filter mismatch: %s", snapOut)
	}
	alertOut := callToolText(t, obsSess, "list_active_alerts", map[string]any{})
	if !strings.Contains(alertOut, "ProdAlert") || strings.Contains(alertOut, "OtherClusterAlert") || strings.Contains(alertOut, "SysAlert") {
		t.Fatalf("list_active_alerts filter mismatch: %s", alertOut)
	}

	// PROD-2 user calling get_slo_status on PROD-2 (non-default cluster) denied
	prod2Scope := BuildAgentExecutionScope(obsUser, "PROD-2")
	prod2Tok, _ := SignAgentMCPScopeToken("sys-secret", prod2Scope)
	prod2Sess, _ := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer sys-secret",
		"X-Kubea-MCP-Scope": prod2Tok,
	})
	defer prod2Sess.Close()
	if out := callToolText(t, prod2Sess, "get_slo_status", map[string]any{"cluster": "PROD-2", "domain": "api.example.com"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("expected non-default cluster SLA query denied for non-superadmin, got: %s", out)
	}

	// 2. Schedule system session: includes hosts in snapshot & list_hosts, allows http_probe_readonly & list_wecom_targets with token, blocks host_exec & remediate
	scheduleNotifyTokenConsumer = func(tok string) (string, bool, string) {
		if tok == "sched-tok-1" {
			return "run-1", true, ""
		}
		return "", false, "bad"
	}
	schedScope := BuildSystemAgentExecutionScope(AgentSessionKindSchedule, "TST-1", false, true)
	if !stringSliceContains(schedScope.AllowedMCPTools, "mcp__kubea__http_probe_readonly") {
		t.Fatalf("schedule scope must include mcp__kubea__http_probe_readonly, got: %v", schedScope.AllowedMCPTools)
	}
	schedTok, _ := SignAgentMCPScopeToken("sys-secret", schedScope)
	schedSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":               "Bearer sys-secret",
		"X-Kubea-MCP-Scope":           schedTok,
		"X-Kubea-Schedule-Notify-Run": "sched-tok-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer schedSess.Close()

	schedSnap := callToolText(t, schedSess, "get_inspection_snapshot", map[string]any{"domains": []string{"backup_hosts"}})
	if !strings.Contains(schedSnap, `"hosts":`) {
		t.Fatalf("schedule snapshot must include hosts domain, got: %s", schedSnap)
	}
	if out := callToolText(t, schedSess, "list_hosts", map[string]any{}); !strings.Contains(out, "host-01") {
		t.Fatalf("schedule session must allow list_hosts, got: %s", out)
	}
	if out := callToolText(t, schedSess, "probe_host", map[string]any{"host": ""}); strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("schedule session must allow probe_host (param validation, not authz denial), got: %s", out)
	}
	if out := callToolText(t, schedSess, "http_probe_readonly", map[string]any{"url": ""}); strings.HasPrefix(out, "ERROR: 权限不足") || !strings.Contains(out, "url 不能为空") {
		t.Fatalf("schedule session must allow http_probe_readonly (param validation, not authz denial), got: %s", out)
	}
	if out := callToolText(t, schedSess, "http_probe_readonly", map[string]any{"url": "https://evil.example.com/"}); strings.HasPrefix(out, "ERROR: 权限不足") || !strings.HasPrefix(out, "ERROR: 安全策略拦截") {
		t.Fatalf("schedule session must still enforce allowlist/SSRF guard on http_probe_readonly, got: %s", out)
	}
	if out := callToolText(t, schedSess, "host_file_read", map[string]any{"host": "h-1", "path": "/etc/hosts"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("schedule session must deny host_file_read, got: %s", out)
	}
	if out := callToolText(t, schedSess, "host_exec", map[string]any{"host": "h-1", "command": "id"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("schedule session must deny host_exec, got: %s", out)
	}
	if out := callToolText(t, schedSess, remediationToolDeletePod, map[string]any{"namespace": "prod", "pod": "p1", "reason": "r"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("schedule session must deny remediation, got: %s", out)
	}

	// 3. Investigate system session: allows deep-triage readonly tools + list_hosts/probe_host, denies send_wecom_notification, host_file_read, and host_exec
	invScope := BuildSystemAgentExecutionScope(AgentSessionKindInvestigate, "TST-1", true, false)
	invTok, _ := SignAgentMCPScopeToken("sys-secret", invScope)
	invSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":               "Bearer sys-secret",
		"X-Kubea-MCP-Scope":           invTok,
		"X-Kubea-Schedule-Notify-Run": "sched-tok-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer invSess.Close()
	if out := callToolText(t, invSess, "send_wecom_notification", map[string]any{"title": "t", "content": "c"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("investigate session must deny send_wecom_notification, got: %s", out)
	}
	if out := callToolText(t, invSess, "list_wecom_targets", map[string]any{}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("investigate session must deny list_wecom_targets, got: %s", out)
	}
	if out := callToolText(t, invSess, "host_file_read", map[string]any{"host": "h-1", "path": "/etc/hosts"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("investigate session must deny host_file_read, got: %s", out)
	}
	if out := callToolText(t, invSess, "host_exec", map[string]any{"host": "h-1", "command": "id"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("investigate session must deny host_exec, got: %s", out)
	}
	if out := callToolText(t, invSess, "list_hosts", map[string]any{}); !strings.Contains(out, "host-01") {
		t.Fatalf("investigate session must allow list_hosts, got: %s", out)
	}
	for _, allowedTool := range []struct {
		name string
		args map[string]any
	}{
		{"probe_host", map[string]any{"host": ""}},
		{"get_sla_error_details", map[string]any{}},
		{"get_pod_logs_k8s", map[string]any{"namespace": "prod", "pod": "p1"}},
		{"get_k8s_resource", map[string]any{"kind": "deployment", "namespace": "prod"}},
		{"http_probe_readonly", map[string]any{"url": ""}},
	} {
		if out := callToolText(t, invSess, allowedTool.name, allowedTool.args); strings.HasPrefix(out, "ERROR: 权限不足") {
			t.Fatalf("investigate session must allow %s, got: %s", allowedTool.name, out)
		}
	}

	// 4. CanReadSecretsIn: system sessions always redact, interactive only if superadmin or secret.value.read
	sysDec := &mcpAuthzDecision{Scope: schedScope, SystemKind: AgentSessionKindSchedule}
	if sysDec.CanReadSecretsIn("prod") {
		t.Fatal("system session must never bypass CR secret redaction")
	}
	secUser := seedIAMUserWithPerms(t, repo, "u-sec", "sec", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {NamespacePermissions: map[string][]string{"prod": {"cluster.crd.read", "secret.value.read"}}},
	})
	secDec := &mcpAuthzDecision{Scope: BuildAgentExecutionScope(secUser, "TST-1"), Principal: secUser, EffCluster: "TST-1"}
	if !secDec.CanReadSecretsIn("prod") || secDec.CanReadSecretsIn("kube-system") {
		t.Fatal("secret.value.read check failed per namespace")
	}

	// 5. EnrichAgentAuditEntry populates UserID and Actor from session store & IAM
	sessStore, _ := NewAgentSessionStore(filepath.Join(t.TempDir(), "sessions.json"))
	sObs := sessStore.CreateWithOwner("u-obs", "hello", "", "", "", "", "")
	entry := AgentAuditEntry{SessionID: sObs.ID, ToolName: "DirectShell"}
	EnrichAgentAuditEntry(sessStore, &entry)
	if entry.UserID != "u-obs" || entry.Actor != "obs-user" {
		t.Fatalf("EnrichAgentAuditEntry = %+v, want UserID=u-obs Actor=obs-user", entry)
	}

	var _ = json.Marshal
}

func TestMCPRBACHardening_CRDs_UnattributedOOM_UnlabelledAlert_InspectionAPM(t *testing.T) {
	savedHA := GetHARuntime()
	savedK8s := K8s
	savedOOM := OOMDump
	savedAlert := AlertPipe
	apmSvcMu.RLock()
	savedApm := ApmSvc
	savedCoroot := CorootSvc
	apmSvcMu.RUnlock()

	t.Cleanup(func() {
		SetHARuntime(savedHA)
		K8s = savedK8s
		OOMDump = savedOOM
		AlertPipe = savedAlert
		apmSvcMu.Lock()
		ApmSvc = savedApm
		CorootSvc = savedCoroot
		apmSvcMu.Unlock()
		handleRBACInvalidateTopic("rbac:all")
	})

	// Mock K8s API server for CRD/CR queries on TST-1
	crdSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
			_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinitionList","items":[` +
				`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.demo.io"},"spec":{"group":"demo.io","names":{"kind":"Widget","listKind":"WidgetList","plural":"widgets","singular":"widget"},"scope":"Namespaced","versions":[{"name":"v1","served":true,"storage":true}]}},` +
				`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"clusterconfigs.demo.io"},"spec":{"group":"demo.io","names":{"kind":"ClusterConfig","listKind":"ClusterConfigList","plural":"clusterconfigs","singular":"clusterconfig"},"scope":"Cluster","versions":[{"name":"v1","served":true,"storage":true}]}}` +
				`]}`))
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets.demo.io":
			_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.demo.io"},"spec":{"group":"demo.io","names":{"kind":"Widget","listKind":"WidgetList","plural":"widgets","singular":"widget"},"scope":"Namespaced","versions":[{"name":"v1","served":true,"storage":true}]}}`))
		case "/apis/demo.io/v1/namespaces/prod/widgets":
			_, _ = w.Write([]byte(`{"apiVersion":"demo.io/v1","kind":"WidgetList","items":[{"apiVersion":"demo.io/v1","kind":"Widget","metadata":{"name":"w-prod","namespace":"prod"}}]}`))
		case "/apis/demo.io/v1/namespaces/kube-system/widgets":
			_, _ = w.Write([]byte(`{"apiVersion":"demo.io/v1","kind":"WidgetList","items":[{"apiVersion":"demo.io/v1","kind":"Widget","metadata":{"name":"w-sys","namespace":"kube-system"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer crdSrv.Close()

	csTST, err := kubernetes.NewForConfig(&rest.Config{Host: crdSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	csDEV, err := kubernetes.NewForConfig(&rest.Config{Host: crdSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	K8s = k8s{
		ClientMap:     map[string]*kubernetes.Clientset{"TST-1": csTST, "DEV": csDEV},
		RestConfigMap: map[string]*rest.Config{"TST-1": {Host: crdSrv.URL}, "DEV": {Host: crdSrv.URL}},
		KubeConfMap:   map[string]string{"TST-1": "/tst", "DEV": "/dev"},
	}
	K8s.SetDefaultClusterForTest("TST-1")

	// Seed OOM dump records: TST-1 attributed + empty-cluster unattributed legacy record
	InitOOMDumpService()
	OOMDump.records["d-tst-prod"] = &model.DumpRecord{ID: "d-tst-prod", Cluster: "TST-1", Namespace: "prod", PodName: "api-pod", OccurredAt: time.Now()}
	OOMDump.records["d-legacy-empty"] = &model.DumpRecord{ID: "d-legacy-empty", Cluster: "", Namespace: "prod", PodName: "legacy-pod", OccurredAt: time.Now()}

	// Seed AlertPipe with an unlabelled default-cluster alert and a DEV-cluster alert
	silences, _ := NewSilenceStore(filepath.Join(t.TempDir(), "sil.json"))
	AlertPipe = &AlertPipeline{
		silences: silences,
		states: map[string]*alertState{
			"a-unlabelled": {
				alert: template.Alert{Status: "firing", Labels: template.KV{"alertname": "DefaultClusterUnlabelledAlert", "namespace": "prod"}},
			},
			"a-dev": {
				alert: template.Alert{Status: "firing", Labels: template.KV{"alertname": "DevScopedAlert", "cluster": "DEV", "namespace": "prod"}},
			},
		},
	}

	// Seed isolated ApmService with 2 abnormal apps across prod & kube-system
	apmSvc := NewApmService(&config.ApmConfig{}, nil, nil, nil, nil)
	defer apmSvc.Close()
	apmSvc.worldBuilder.mu.Lock()
	apmSvc.worldBuilder.cache["TST-1|5m|live"] = apmWorldCacheEntry{
		expiresAt: time.Now().Add(5 * time.Minute),
		world: &ApmWorld{
			Cluster:      "TST-1",
			MetricsReady: true,
			Apps: map[string]*ApmAppSnapshot{
				"TST-1:prod:Deployment:api-prod": {
					ID: "TST-1:prod:Deployment:api-prod", Cluster: "TST-1", Namespace: "prod", Kind: "Deployment", Name: "api-prod",
					DesiredReplicas: 2, ReadyInstances: 0, LogErrorCount: 5, InboundRPS: 10, InboundErrorRPS: 5, HasMetrics: true,
				},
				"TST-1:kube-system:Deployment:coredns": {
					ID: "TST-1:kube-system:Deployment:coredns", Cluster: "TST-1", Namespace: "kube-system", Kind: "Deployment", Name: "coredns",
					DesiredReplicas: 2, ReadyInstances: 0, LogErrorCount: 12, InboundRPS: 20, InboundErrorRPS: 10, HasMetrics: true,
				},
			},
		},
	}
	apmSvc.worldBuilder.mu.Unlock()
	apmSvcMu.Lock()
	ApmSvc = apmSvc
	CorootSvc = apmSvc
	apmSvcMu.Unlock()

	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, HAEnabled: true})
	mcpURL := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true, MCPToken: "hardening-secret"})

	connectForUser := func(u *store.Principal, targetCluster string) *mcp.ClientSession {
		t.Helper()
		scope := BuildAgentExecutionScope(u, targetCluster)
		tok, serErr := SignAgentMCPScopeToken("hardening-secret", scope)
		if serErr != nil {
			t.Fatal(serErr)
		}
		sess, cErr := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
			"Authorization":     "Bearer hardening-secret",
			"X-Kubea-MCP-Scope": tok,
		})
		if cErr != nil {
			t.Fatalf("connect MCP (%s/%s): %v", u.User.Username, targetCluster, cErr)
		}
		t.Cleanup(func() { _ = sess.Close() })
		return sess
	}

	// 1. Cluster-scoped cluster.crd.read (all_namespaces=false) can query namespaced CRDs/CRs; apply.yaml remains NS-bounded
	crdClusterUser := seedIAMUserWithPerms(t, repo, "u-crd-clus", "crd-clus", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat", "cluster.crd.read"}},
	})
	crdSess := connectForUser(crdClusterUser, "TST-1")
	if out := callToolText(t, crdSess, "list_crds", map[string]any{"namespace": "prod"}); strings.HasPrefix(out, "ERROR:") || !strings.Contains(out, "widgets.demo.io") {
		t.Fatalf("cluster.crd.read user must allow list_crds with namespace=prod, got: %s", out)
	}
	if out := callToolText(t, crdSess, "get_custom_resource", map[string]any{"crd": "widgets.demo.io", "namespace": "prod"}); strings.HasPrefix(out, "ERROR:") || !strings.Contains(out, "w-prod") {
		t.Fatalf("cluster.crd.read user must allow get_custom_resource in prod, got: %s", out)
	}
	if out := callToolText(t, crdSess, "get_custom_resource", map[string]any{"crd": "widgets.demo.io", "namespace": "kube-system"}); strings.HasPrefix(out, "ERROR:") || !strings.Contains(out, "w-sys") {
		t.Fatalf("cluster.crd.read user must allow get_custom_resource in kube-system, got: %s", out)
	}

	applyOnlyUser := seedIAMUserWithPerms(t, repo, "u-apply-ns", "apply-ns", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:   []string{"agent.chat"},
			NamespacePermissions: map[string][]string{"prod": {"apply.yaml"}},
		},
	})
	applySess := connectForUser(applyOnlyUser, "TST-1")
	if out := callToolText(t, applySess, "list_crds", map[string]any{"namespace": "prod"}); strings.HasPrefix(out, "ERROR:") || !strings.Contains(out, "widgets.demo.io") || strings.Contains(out, "clusterconfigs.demo.io") {
		t.Fatalf("apply.yaml user must see namespaced CRD only in prod, got: %s", out)
	}
	if out := callToolText(t, applySess, "get_custom_resource", map[string]any{"crd": "widgets.demo.io", "namespace": "kube-system"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("apply.yaml user must be denied kube-system CRs, got: %s", out)
	}

	// 2. Unattributed legacy OOM records denied to restricted users, visible to super-admin
	oomTSTUser := seedIAMUserWithPerms(t, repo, "u-oom-tst", "oom-tst", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:   []string{"agent.chat", "monitor.observability.read"},
			NamespacePermissions: map[string][]string{"prod": {"oom.read"}},
		},
	})
	oomTSTSess := connectForUser(oomTSTUser, "TST-1")
	if out := callToolText(t, oomTSTSess, "list_oom_dumps", map[string]any{}); !strings.Contains(out, "d-tst-prod") || strings.Contains(out, "d-legacy-empty") {
		t.Fatalf("restricted TST-1 user must not see unattributed OOM dump, got: %s", out)
	}
	if out := callToolText(t, oomTSTSess, "get_inspection_snapshot", map[string]any{"domains": []string{"workloads"}}); strings.HasPrefix(out, "ERROR:") || !strings.Contains(out, "d-tst-prod") || strings.Contains(out, "d-legacy-empty") {
		t.Fatalf("inspection OOM snapshot must include d-tst-prod and omit unattributed dump: %s", out)
	}

	oomDEVUser := seedIAMUserWithPerms(t, repo, "u-oom-dev", "oom-dev", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"DEV": {
			ClusterPermissions:   []string{"agent.chat"},
			NamespacePermissions: map[string][]string{"prod": {"oom.read"}},
		},
	})
	oomDEVSess := connectForUser(oomDEVUser, "DEV")
	if out := callToolText(t, oomDEVSess, "list_oom_dumps", map[string]any{}); strings.Contains(out, "d-legacy-empty") || strings.Contains(out, "d-tst-prod") {
		t.Fatalf("restricted DEV user must not see unattributed or TST-1 OOM dumps, got: %s", out)
	}

	superAdmin := seedIAMUserWithPerms(t, repo, "u-sa-oom", "sa-oom", store.UserStatusActive, true, nil, nil)
	saSess := connectForUser(superAdmin, "")
	if out := callToolText(t, saSess, "list_oom_dumps", map[string]any{}); !strings.Contains(out, "d-legacy-empty") || !strings.Contains(out, "d-tst-prod") {
		t.Fatalf("super-admin querying without cluster filter must see legacy & attributed OOM dumps, got: %s", out)
	}

	if out := callToolText(t, saSess, "get_inspection_snapshot", map[string]any{"cluster": "TST-1", "domains": []string{"workloads"}}); !strings.Contains(out, "d-tst-prod") || strings.Contains(out, "d-legacy-empty") {
		t.Fatalf("targeted inspection must not attribute a legacy dump to TST-1: %s", out)
	}

	// 3. Unlabelled alert defaults to TST-1 and must not leak to DEV-only caller
	devAlertUser := seedIAMUserWithPerms(t, repo, "u-alert-dev", "alert-dev", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"DEV": {
			ClusterPermissions:   []string{"agent.chat", "alert.read", "monitor.observability.read"},
			NamespacePermissions: map[string][]string{"prod": {"pod.read"}},
		},
	})
	devAlertSess := connectForUser(devAlertUser, "DEV")
	if out := callToolText(t, devAlertSess, "list_active_alerts", map[string]any{}); !strings.Contains(out, "DevScopedAlert") || strings.Contains(out, "DefaultClusterUnlabelledAlert") {
		t.Fatalf("DEV user must not see unlabelled default-cluster alert, got: %s", out)
	}
	if out := callToolText(t, devAlertSess, "get_alert_context", map[string]any{"alertname": "DefaultClusterUnlabelledAlert"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("DEV user must be denied get_alert_context on unlabelled default-cluster alert, got: %s", out)
	}
	if out := callToolText(t, devAlertSess, "get_inspection_snapshot", map[string]any{"domains": []string{"alerts"}}); !strings.Contains(out, "DevScopedAlert") || strings.Contains(out, "DefaultClusterUnlabelledAlert") {
		t.Fatalf("DEV inspection snapshot alerts leaked unlabelled default-cluster alert: %s", out)
	}

	tstAlertUser := seedIAMUserWithPerms(t, repo, "u-alert-tst", "alert-tst", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:   []string{"agent.chat", "alert.read"},
			NamespacePermissions: map[string][]string{"prod": {"pod.read"}},
		},
	})
	tstAlertSess := connectForUser(tstAlertUser, "TST-1")
	if out := callToolText(t, tstAlertSess, "list_active_alerts", map[string]any{}); !strings.Contains(out, "DefaultClusterUnlabelledAlert") || strings.Contains(out, "DevScopedAlert") {
		t.Fatalf("TST-1 user must see unlabelled default-cluster alert and exclude DEV, got: %s", out)
	}

	// 4. collectInspectionAPMSection: !allNS && len(allowedNS)==0 returns empty abnormal_apps and zeroed summary; single NS recomputes summary
	parseAPMDomain := func(sess *mcp.ClientSession) (total int, critical int, names []string) {
		t.Helper()
		raw := callToolText(t, sess, "get_inspection_snapshot", map[string]any{"domains": []string{"sla_apm"}, "window": "1h"})
		if strings.HasPrefix(raw, "ERROR:") {
			t.Fatalf("get_inspection_snapshot sla_apm error: %s", raw)
		}
		var env struct {
			Domains struct {
				SLAAPM struct {
					APM struct {
						Summary struct {
							Total    int `json:"total"`
							Critical int `json:"critical"`
						} `json:"summary"`
						AbnormalApps []struct {
							Name string `json:"name"`
						} `json:"abnormal_apps"`
					} `json:"apm"`
				} `json:"sla_apm"`
			} `json:"domains"`
		}
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			t.Fatalf("parse APM snapshot failed: %v\nraw: %s", err, raw)
		}
		for _, a := range env.Domains.SLAAPM.APM.AbnormalApps {
			names = append(names, a.Name)
		}
		return env.Domains.SLAAPM.APM.Summary.Total, env.Domains.SLAAPM.APM.Summary.Critical, names
	}

	apmNoNSUser := seedIAMUserWithPerms(t, repo, "u-apm-nons", "apm-nons", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat", "monitor.observability.read"}},
	})
	noNSTotal, noNSCrit, noNSApps := parseAPMDomain(connectForUser(apmNoNSUser, "TST-1"))
	if noNSTotal != 0 || noNSCrit != 0 || len(noNSApps) != 0 {
		t.Fatalf("expected !allNS && len(allowedNS)==0 APM summary=0/0 and empty abnormal_apps, got total=%d crit=%d apps=%v", noNSTotal, noNSCrit, noNSApps)
	}

	apmProdUser := seedIAMUserWithPerms(t, repo, "u-apm-prod", "apm-prod", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:   []string{"agent.chat", "monitor.observability.read"},
			NamespacePermissions: map[string][]string{"prod": {"pod.read"}},
		},
	})
	prodTotal, prodCrit, prodApps := parseAPMDomain(connectForUser(apmProdUser, "TST-1"))
	if prodTotal != 1 || prodCrit != 1 || len(prodApps) != 1 || prodApps[0] != "api-prod" {
		t.Fatalf("expected single-NS APM summary recomputed to prod only (1/1, [api-prod]), got total=%d crit=%d apps=%v", prodTotal, prodCrit, prodApps)
	}

	apmAllNSUser := seedIAMUserWithPerms(t, repo, "u-apm-allns", "apm-allns", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:      []string{"agent.chat", "monitor.observability.read"},
			AllNamespaces:           true,
			AllNamespacePermissions: []string{"pod.read"},
		},
	})
	allTotal, allCrit, allApps := parseAPMDomain(connectForUser(apmAllNSUser, "TST-1"))
	if allTotal != 2 || allCrit != 2 || len(allApps) != 2 {
		t.Fatalf("expected AllNamespaces APM summary 2/2 and 2 abnormal_apps, got total=%d crit=%d apps=%v", allTotal, allCrit, allApps)
	}
}

func TestMCPClusterDefaultAliasAndActionableDeniedHint(t *testing.T) {
	savedHA := GetHARuntime()
	savedK8s := K8s
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		K8s = savedK8s
		handleRBACInvalidateTopic("rbac:all")
	})

	newMockMetricsK8s := func(nodeName string, hits *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits != nil {
				hits.Add(1)
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/apis/metrics.k8s.io/v1beta1/nodes":
				_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"` + nodeName + `"},"usage":{"cpu":"100m","memory":"256Mi"}}]}`))
			case "/api/v1/nodes":
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"NodeList","items":[{"metadata":{"name":"` + nodeName + `"},"status":{"capacity":{"cpu":"4","memory":"8Gi"}}}]}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
	}

	var tstHits, devHits atomic.Int32
	tstSrv := newMockMetricsK8s("node-tst-1", &tstHits)
	defer tstSrv.Close()
	devSrv := newMockMetricsK8s("node-dev-1", &devHits)
	defer devSrv.Close()

	csTST, err := kubernetes.NewForConfig(&rest.Config{Host: tstSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	csDEV, err := kubernetes.NewForConfig(&rest.Config{Host: devSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	K8s = k8s{
		ClientMap:     map[string]*kubernetes.Clientset{"TST-1": csTST, "DEV": csDEV, "PROD-2": nil},
		RestConfigMap: map[string]*rest.Config{"TST-1": {Host: tstSrv.URL}, "DEV": {Host: devSrv.URL}},
		KubeConfMap:   map[string]string{"TST-1": "/tst", "DEV": "/dev", "PROD-2": "/prod2"},
	}
	K8s.SetDefaultClusterForTest("TST-1")

	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, HAEnabled: true})
	mcpURL := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true, MCPToken: "alias-secret"})

	connectScope := func(scope *AgentExecutionScope) *mcp.ClientSession {
		t.Helper()
		tok, serErr := SignAgentMCPScopeToken("alias-secret", scope)
		if serErr != nil {
			t.Fatal(serErr)
		}
		sess, cErr := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
			"Authorization":     "Bearer alias-secret",
			"X-Kubea-MCP-Scope": tok,
		})
		if cErr != nil {
			t.Fatalf("connect MCP failed: %v", cErr)
		}
		t.Cleanup(func() { _ = sess.Close() })
		return sess
	}

	// (a) investigate system session bound to TST-1
	invSess := connectScope(BuildSystemAgentExecutionScope(AgentSessionKindInvestigate, "TST-1", true, false))
	if out := callToolText(t, invSess, "get_node_metrics", map[string]any{"cluster": "default"}); strings.HasPrefix(out, "ERROR:") || !strings.Contains(out, "node-tst-1") {
		t.Fatalf("investigate session cluster=default should resolve to TST-1, got: %s", out)
	}
	for _, bogus := range []string{"kubernetes", "君正MES系统生产环境"} {
		out := callToolText(t, invSess, "get_node_metrics", map[string]any{"cluster": bogus})
		if !strings.HasPrefix(out, "ERROR: 权限不足: 当前会话未授权访问集群 "+bogus) ||
			!strings.Contains(out, "当前会话已绑定集群 TST-1，请省略 cluster 参数或传入 TST-1") {
			t.Fatalf("unexpected denied hint for %s: %s", bogus, out)
		}
	}

	// (b) Restricted DEV-only user (default cluster is TST-1)
	devUser := seedIAMUserWithPerms(t, repo, "u-dev-only", "dev-only", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"DEV": {ClusterPermissions: []string{"agent.chat", "cluster.node.read"}},
	})
	devSess := connectScope(BuildAgentExecutionScope(devUser, ""))
	tstBefore, devBefore := tstHits.Load(), devHits.Load()
	if out := callToolText(t, devSess, "get_node_metrics", map[string]any{"cluster": "default"}); strings.HasPrefix(out, "ERROR:") || !strings.Contains(out, "node-dev-1") || strings.Contains(out, "node-tst-1") {
		t.Fatalf("DEV-only user cluster=default should resolve to DEV only, got: %s", out)
	}
	if tstHits.Load() != tstBefore || devHits.Load() <= devBefore {
		t.Fatalf("DEV-only user cluster=default hit wrong cluster (tstDelta=%d, devDelta=%d)", tstHits.Load()-tstBefore, devHits.Load()-devBefore)
	}
	if out := callToolText(t, devSess, "get_node_metrics", map[string]any{"cluster": "TST-1"}); !strings.HasPrefix(out, "ERROR: 权限不足: 当前会话未授权访问集群 TST-1") ||
		!strings.Contains(out, "当前会话已绑定集群 DEV，请省略 cluster 参数或传入 DEV") ||
		strings.Contains(out, "PROD-2") {
		t.Fatalf("DEV-only user cluster=TST-1 should deny and hint DEV only, got: %s", out)
	}

	// Revoke DEV agent.chat mid-turn
	_ = repo.ReplaceUserBindings(context.Background(), "u-dev-only", nil)
	handleRBACInvalidateTopic("rbac:u-dev-only")
	if out := callToolText(t, devSess, "get_node_metrics", map[string]any{"cluster": "default"}); !strings.HasPrefix(out, "ERROR: 权限不足") && !strings.HasPrefix(out, "ERROR: k8s ops forbidden") {
		t.Fatalf("revoked DEV user cluster=default must be denied, got: %s", out)
	}
	if out := callToolText(t, devSess, "get_node_metrics", map[string]any{"cluster": "DEV"}); !strings.HasPrefix(out, "ERROR: 权限不足: 当前会话未授权访问集群 DEV") ||
		strings.Contains(out, "已绑定集群 DEV") {
		t.Fatalf("revoked DEV user cluster=DEV must deny without claiming bound cluster DEV, got: %s", out)
	}

	// (c) Multi-cluster user (DEV + PROD-2) with empty TargetCluster
	multiUser := seedIAMUserWithPerms(t, repo, "u-multi-node", "multi-node", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"DEV":    {ClusterPermissions: []string{"agent.chat", "cluster.node.read"}},
		"PROD-2": {ClusterPermissions: []string{"agent.chat", "cluster.node.read"}},
	})
	multiScope := BuildAgentExecutionScope(multiUser, "")
	if multiScope.TargetCluster != "" {
		t.Fatalf("expected multi-cluster scope TargetCluster to be empty, got %q", multiScope.TargetCluster)
	}
	multiSess := connectScope(multiScope)
	if out := callToolText(t, multiSess, "get_node_metrics", map[string]any{"cluster": "default"}); !strings.HasPrefix(out, "ERROR: 权限不足: 当前会话未授权访问集群 default（请省略 cluster 参数或指定已授权集群）") ||
		strings.Contains(out, "DEV") || strings.Contains(out, "PROD-2") || strings.Contains(out, "TST-1") {
		t.Fatalf("multi-cluster user cluster=default must deny without leaking cluster names, got: %s", out)
	}

	// (d) When "default" IS a registered cluster, alias rewrite must NOT trigger
	K8s.ClientMap["default"] = csTST
	K8s.KubeConfMap["default"] = "/default"
	tstUser := seedIAMUserWithPerms(t, repo, "u-tst-only", "tst-only", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat", "cluster.node.read"}},
	})
	tstSess := connectScope(BuildAgentExecutionScope(tstUser, "TST-1"))
	if out := callToolText(t, tstSess, "get_node_metrics", map[string]any{"cluster": "default"}); !strings.HasPrefix(out, "ERROR: 权限不足: 当前会话未授权访问集群 default") ||
		!strings.Contains(out, "当前会话已绑定集群 TST-1，请省略 cluster 参数或传入 TST-1") {
		t.Fatalf("registered 'default' cluster must not rewrite alias for TST-1 user, got: %s", out)
	}
}
