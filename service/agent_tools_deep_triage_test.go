package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/prometheus/alertmanager/template"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestAgentGetK8sResource_ListDetailRedactAndRBAC(t *testing.T) {
	savedHA := GetHARuntime()
	savedK8s := K8s
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		K8s = savedK8s
		handleRBACInvalidateTopic("rbac:all")
	})

	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apps/v1/namespaces/prod/deployments/web-api":
			_, _ = w.Write([]byte(`{
				"apiVersion":"apps/v1","kind":"Deployment",
				"metadata":{"name":"web-api","namespace":"prod","uid":"dep-uid-1","annotations":{"kubectl.kubernetes.io/last-applied-configuration":"secret","app.kubernetes.io/token":"tok-123","note":"ok"}},
				"spec":{"replicas":2,"strategy":{"type":"RollingUpdate"},"template":{"spec":{"containers":[{"name":"app","image":"reg/web:v2","env":[{"name":"DB_PASSWORD","value":"plain-pwd"},{"name":"JDBC_URL","value":"jdbc:mysql://db:3306/app?password=abc"},{"name":"API_KEY_REF","valueFrom":{"secretKeyRef":{"name":"app-sec","key":"apiKey"}}}]}]}}},
				"status":{"readyReplicas":2,"updatedReplicas":2}
			}`))
		case "/apis/apps/v1/namespaces/prod/replicasets":
			_, _ = w.Write([]byte(`{
				"apiVersion":"apps/v1","kind":"ReplicaSetList",
				"items":[
					{"metadata":{"name":"web-api-v1","namespace":"prod","annotations":{"deployment.kubernetes.io/revision":"1"},"ownerReferences":[{"uid":"dep-uid-1"}]},"spec":{"replicas":0,"template":{"spec":{"containers":[{"name":"app","image":"reg/web:v1"}]}}},"status":{"readyReplicas":0}},
					{"metadata":{"name":"web-api-v2","namespace":"prod","annotations":{"deployment.kubernetes.io/revision":"2"},"ownerReferences":[{"uid":"dep-uid-1"}]},"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"app","image":"reg/web:v2"}]}}},"status":{"readyReplicas":2}}
				]
			}`))
		case "/api/v1/namespaces/prod/configmaps/app-cfg":
			_, _ = w.Write([]byte(`{
				"apiVersion":"v1","kind":"ConfigMap",
				"metadata":{"name":"app-cfg","namespace":"prod"},
				"data":{"app.yaml":"server:\n  port: 8080\n  db_password: super-secret\n  url: mysql://u:pass123@10.0.0.2/db\n  redis: redis://:secretpass@10.0.0.1:6379\n","API_TOKEN":"secret-val","public.txt":"hello"}
			}`))
		case "/apis/networking.k8s.io/v1/namespaces/prod/ingresses/main-gw":
			_, _ = w.Write([]byte(`{
				"apiVersion":"networking.k8s.io/v1","kind":"Ingress",
				"metadata":{"name":"main-gw","namespace":"prod"},
				"spec":{"ingressClassName":"nginx","rules":[{"host":"mes.example.com","http":{"paths":[{"path":"/mainApi","pathType":"Prefix","backend":{"service":{"name":"gateway","port":{"number":8080}}}}]}}]}
			}`))
		case "/api/v1/nodes":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"NodeList","items":[{"metadata":{"name":"node-1"},"spec":{"taints":[{"key":"kubea.io/retired","value":"true","effect":"NoSchedule"}]},"status":{"conditions":[{"type":"Ready","status":"True","reason":"KubeletReady"}]}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","status":"Failure","message":"not found"}`))
		}
	}))
	defer k8sSrv.Close()

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	K8s = k8s{
		ClientMap:     map[string]*kubernetes.Clientset{"TST-1": cs},
		RestConfigMap: map[string]*rest.Config{"TST-1": {Host: k8sSrv.URL}},
		KubeConfMap:   map[string]string{"TST-1": "/tst"},
	}
	K8s.SetDefaultClusterForTest("TST-1")

	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, HAEnabled: true})
	mcpURL := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true, MCPToken: "dt-secret"})

	connectScope := func(scope *AgentExecutionScope) *string {
		tok, sErr := SignAgentMCPScopeToken("dt-secret", scope)
		if sErr != nil {
			t.Fatal(sErr)
		}
		return &tok
	}

	// 1. Investigate system session: secret blocked, deployment includes ReplicaSet history & redacts env, ConfigMap redacts inline secrets
	invTok := connectScope(BuildSystemAgentExecutionScope(AgentSessionKindInvestigate, "TST-1", false, false))
	invSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer dt-secret",
		"X-Kubea-MCP-Scope": *invTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer invSess.Close()

	if out := callToolText(t, invSess, "get_k8s_resource", map[string]any{"kind": "Secret", "namespace": "prod"}); !strings.HasPrefix(out, "ERROR: 安全策略禁止") {
		t.Fatalf("expected Secret read blocked, got: %s", out)
	}

	depOut := callToolText(t, invSess, "get_k8s_resource", map[string]any{"kind": "deployment", "namespace": "prod", "name": "web-api"})
	if !strings.Contains(depOut, "web-api-v2") || !strings.Contains(depOut, "app-sec.apiKey") || !strings.Contains(depOut, RedactedSecretPlaceholder) {
		t.Fatalf("unexpected deployment detail output: %s", depOut)
	}
	if strings.Contains(depOut, "plain-pwd") || strings.Contains(depOut, "tok-123") || strings.Contains(depOut, "password=abc") {
		t.Fatalf("deployment env/annotations leaked secret: %s", depOut)
	}

	cmOut := callToolText(t, invSess, "get_k8s_resource", map[string]any{"kind": "configmap", "namespace": "prod", "name": "app-cfg"})
	if !strings.Contains(cmOut, "public.txt") || !strings.Contains(cmOut, RedactedSecretPlaceholder) {
		t.Fatalf("unexpected configmap output: %s", cmOut)
	}
	if strings.Contains(cmOut, "super-secret") || strings.Contains(cmOut, "pass123") || strings.Contains(cmOut, "secretpass") || strings.Contains(cmOut, "secret-val") {
		t.Fatalf("configmap leaked inline secrets: %s", cmOut)
	}

	ingOut := callToolText(t, invSess, "get_k8s_resource", map[string]any{"kind": "ingress", "namespace": "prod", "name": "main-gw"})
	if !strings.Contains(ingOut, "mes.example.com") || !strings.Contains(ingOut, "gateway:8080") {
		t.Fatalf("unexpected ingress output: %s", ingOut)
	}

	nodeOut := callToolText(t, invSess, "get_k8s_resource", map[string]any{"kind": "node"})
	if !strings.Contains(nodeOut, "node-1") || !strings.Contains(nodeOut, "kubea.io/retired") {
		t.Fatalf("unexpected node list output: %s", nodeOut)
	}

	// 2. Non-admin RBAC: has workload.read in prod, lacks configmap.read and secret.value.read
	user := seedIAMUserWithPerms(t, repo, "u-res-prod", "res-prod", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:   []string{"agent.chat"},
			NamespacePermissions: map[string][]string{"prod": {"workload.read"}},
		},
	})
	userTok := connectScope(BuildAgentExecutionScope(user, "TST-1"))
	userSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer dt-secret",
		"X-Kubea-MCP-Scope": *userTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer userSess.Close()

	if out := callToolText(t, userSess, "get_k8s_resource", map[string]any{"kind": "deployment", "namespace": "prod", "name": "web-api"}); strings.HasPrefix(out, "ERROR:") {
		t.Fatalf("user with workload.read in prod must read deployment, got: %s", out)
	}
	if out := callToolText(t, userSess, "get_k8s_resource", map[string]any{"kind": "configmap", "namespace": "prod", "name": "app-cfg"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("user without configmap.read must be denied configmap, got: %s", out)
	}
	if out := callToolText(t, userSess, "get_k8s_resource", map[string]any{"kind": "deployment", "namespace": "kube-system", "name": "coredns"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("user without kube-system access must be denied, got: %s", out)
	}
}

func TestAgentGetPodLogsK8s_PreviousTailAndRBAC(t *testing.T) {
	savedHA := GetHARuntime()
	savedK8s := K8s
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		K8s = savedK8s
		handleRBACInvalidateTopic("rbac:all")
	})

	longLogs := strings.Repeat("INFO line padding for truncation test\n", 260) + "FATAL: OutOfMemoryError at TailMarker\n"
	var sawPrevious string
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/namespaces/prod/pods/api-0":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api-0","namespace":"prod"},"spec":{"containers":[{"name":"main"}]}}`))
		case "/api/v1/namespaces/prod/pods/api-0/log":
			sawPrevious = r.URL.Query().Get("previous")
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(longLogs))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer k8sSrv.Close()

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	K8s = k8s{
		ClientMap:     map[string]*kubernetes.Clientset{"TST-1": cs},
		RestConfigMap: map[string]*rest.Config{"TST-1": {Host: k8sSrv.URL}},
		KubeConfMap:   map[string]string{"TST-1": "/tst"},
	}
	K8s.SetDefaultClusterForTest("TST-1")

	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, HAEnabled: true})
	mcpURL := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true, MCPToken: "log-secret"})

	invTok, _ := SignAgentMCPScopeToken("log-secret", BuildSystemAgentExecutionScope(AgentSessionKindInvestigate, "TST-1", false, false))
	invSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer log-secret",
		"X-Kubea-MCP-Scope": invTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer invSess.Close()

	out := callToolText(t, invSess, "get_pod_logs_k8s", map[string]any{"namespace": "prod", "pod": "api-0", "previous": true, "tail_lines": 200})
	if sawPrevious != "true" {
		t.Fatalf("expected previous=true query param, got %q", sawPrevious)
	}
	if !strings.Contains(out, `"truncated_head":true`) || !strings.Contains(out, "TailMarker") {
		t.Fatalf("expected head truncation preserving tail crash marker, got: %s", out)
	}

	// Non-admin with pod.read only (missing pod.log.read) must be denied
	noLogUser := seedIAMUserWithPerms(t, repo, "u-nolog", "nolog", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:   []string{"agent.chat"},
			NamespacePermissions: map[string][]string{"prod": {"pod.read"}},
		},
	})
	uTok, _ := SignAgentMCPScopeToken("log-secret", BuildAgentExecutionScope(noLogUser, "TST-1"))
	uSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer log-secret",
		"X-Kubea-MCP-Scope": uTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer uSess.Close()
	if out := callToolText(t, uSess, "get_pod_logs_k8s", map[string]any{"namespace": "prod", "pod": "api-0"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("user without pod.log.read must be denied, got: %s", out)
	}
}

func TestAgentHTTPProbeReadonly_AllowlistSearchSSRFAndSecurity(t *testing.T) {
	savedHA := GetHARuntime()
	savedAlert := AlertPipe
	savedLoopback := httpProbeAllowLoopbackForTest
	savedK8s := K8s
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		AlertPipe = savedAlert
		httpProbeAllowLoopbackForTest = savedLoopback
		K8s = savedK8s
		handleRBACInvalidateTopic("rbac:all")
	})

	largeJS := strings.Repeat("var noop=function(){return 1;};\n", 4000) +
		`const idname_6d15abwf_tableConfig = {"tableCode":"","searchFields":"","serviceName":""};` +
		`function externalTableSearch(s){ return s + '/bn/smart'; }` +
		strings.Repeat("\nvar tail=0;", 500)

	var disallowedTargetURL string
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "JSESSIONID", Value: "secret-cookie"})
		switch r.URL.Path {
		case "/vendorui.umd.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(largeJS))
		case "/logo.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte{0x89, 0x50, 0x4E, 0x47, 0x00, 0x01})
		case "/redirect-bad":
			http.Redirect(w, r, disallowedTargetURL, http.StatusFound)
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><script src="/vendorui.umd.js"></script></html>`))
		}
	}))
	defer targetSrv.Close()

	// Second loopback server on 127.0.0.1 is NOT on a different IP unless we bind 127.0.0.2 or use blocked hostname localhost!
	uParsed, _ := url.Parse(targetSrv.URL)
	disallowedTargetURL = fmt.Sprintf("http://localhost:%s/secret", uParsed.Port())

	// Seed active alert whose instance is 127.0.0.1 so allowlist permits 127.0.0.1
	silences, _ := NewSilenceStore(filepath.Join(t.TempDir(), "sil.json"))
	AlertPipe = &AlertPipeline{
		silences: silences,
		states: map[string]*alertState{
			"a-probe": {
				alert: template.Alert{
					Status: "firing",
					Labels: template.KV{"alertname": "SLAErr", "severity": "warning", "instance": "127.0.0.1", "cluster": "TST-1"},
				},
			},
		},
	}
	httpProbeAllowLoopbackForTest = true
	K8s = k8s{}
	K8s.SetDefaultClusterForTest("TST-1")

	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, HAEnabled: true})
	mcpURL := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true, MCPToken: "probe-secret"})

	invTok, _ := SignAgentMCPScopeToken("probe-secret", BuildSystemAgentExecutionScope(AgentSessionKindInvestigate, "TST-1", false, false))
	sess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer probe-secret",
		"X-Kubea-MCP-Scope": invTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	// 1. Search inside large JS file succeeds within 8KB budget and strips Set-Cookie
	jsOut := callToolText(t, sess, "http_probe_readonly", map[string]any{
		"url":    targetSrv.URL + "/vendorui.umd.js",
		"search": "idname_6d15abwf|/bn/smart",
	})
	if !strings.Contains(jsOut, "idname_6d15abwf_tableConfig") || !strings.Contains(jsOut, "/bn/smart") {
		t.Fatalf("expected search snippets from large JS, got: %s", jsOut)
	}
	if strings.Contains(jsOut, "JSESSIONID") || strings.Contains(jsOut, "secret-cookie") {
		t.Fatalf("http_probe_readonly must strip Set-Cookie header, got: %s", jsOut)
	}

	// 2. Binary response omits body
	binOut := callToolText(t, sess, "http_probe_readonly", map[string]any{"url": targetSrv.URL + "/logo.png"})
	if !strings.Contains(binOut, `"binary_omitted":true`) {
		t.Fatalf("expected binary response omitted, got: %s", binOut)
	}

	// 3. Disallowed host, metadata IP (AWS + Alibaba Cloud), blocked ports, userinfo, and redirect to localhost must all fail closed
	for _, badURL := range []string{
		"https://evil.example.com/",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://127.0.0.1:19090/api/agent/mcp",
		"http://user:pass@127.0.0.1:80/",
		"http://kubea-agent-sidecar:19192/healthz",
		targetSrv.URL + "/redirect-bad",
	} {
		if out := callToolText(t, sess, "http_probe_readonly", map[string]any{"url": badURL}); !strings.HasPrefix(out, "ERROR:") {
			t.Fatalf("expected SSRF/allowlist block for %s, got: %s", badURL, out)
		}
	}

	// 4. Schedule system session can also use http_probe_readonly with identical Set-Cookie stripping and SSRF guards
	schedTok, _ := SignAgentMCPScopeToken("probe-secret", BuildSystemAgentExecutionScope(AgentSessionKindSchedule, "TST-1", false, false))
	schedSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer probe-secret",
		"X-Kubea-MCP-Scope": schedTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer schedSess.Close()

	schedJSOut := callToolText(t, schedSess, "http_probe_readonly", map[string]any{
		"url":    targetSrv.URL + "/vendorui.umd.js",
		"search": "idname_6d15abwf|/bn/smart",
	})
	if !strings.Contains(schedJSOut, "idname_6d15abwf_tableConfig") || !strings.Contains(schedJSOut, "/bn/smart") {
		t.Fatalf("expected schedule session search snippets from large JS, got: %s", schedJSOut)
	}
	if strings.Contains(schedJSOut, "JSESSIONID") || strings.Contains(schedJSOut, "secret-cookie") {
		t.Fatalf("schedule http_probe_readonly must strip Set-Cookie header, got: %s", schedJSOut)
	}
	for _, badURL := range []string{
		"https://evil.example.com/",
		"http://169.254.169.254/latest/meta-data/",
	} {
		if out := callToolText(t, schedSess, "http_probe_readonly", map[string]any{"url": badURL}); !strings.HasPrefix(out, "ERROR:") {
			t.Fatalf("expected schedule SSRF/allowlist block for %s, got: %s", badURL, out)
		}
	}

	// 5. Production loopback block check (disable test hook)
	httpProbeAllowLoopbackForTest = false
	if out := callToolText(t, sess, "http_probe_readonly", map[string]any{"url": targetSrv.URL + "/"}); !strings.HasPrefix(out, "ERROR:") {
		t.Fatalf("expected loopback blocked when test hook is false, got: %s", out)
	}
	// Verify net.ParseIP check directly too
	if err := validateHTTPProbeDialIP(net.ParseIP("127.0.0.1")); err == nil {
		t.Fatal("expected validateHTTPProbeDialIP to block loopback when test hook is false")
	}
}

func TestAgentGetSLAErrorDetails_QueriesAndFilters(t *testing.T) {
	conn := &agentSLAErrorTestConn{}
	ch := &ClickHouseService{conn: conn}
	got, err := ch.GetSLAErrorDetailsForAgent(context.Background(), SLAErrorDetailsQuery{
		Domain:     EmptyDomainSentinel,
		Path:       "/mainApi//bn/smart",
		TimeRange:  "1h",
		OnlyErrors: true,
		ClientIP:   "172.16.17.5",
		Limit:      10,
	})
	if err != nil {
		t.Fatalf("GetSLAErrorDetailsForAgent failed: %v", err)
	}
	if got.TotalMatched != 19 || len(got.StatusBreakdown) != 1 || got.StatusBreakdown[0].Status != 404 {
		t.Fatalf("unexpected SLA breakdown: %+v", got)
	}
	if len(got.RecentSamples) != 1 || got.RecentSamples[0].TraceID != "tr-1" || got.RecentSamples[0].Referer == "" {
		t.Fatalf("unexpected SLA samples: %+v", got.RecentSamples)
	}
	joinedSQL := strings.Join(conn.queries, "\n")
	for _, want := range []string{"domain = ''", "path = ?", "client_ip = ?", "NOT ((status >= 200", "'(未采集/本地直响)'"} {
		if !strings.Contains(joinedSQL, want) {
			t.Fatalf("expected SQL fragment %q in queries:\n%s", want, joinedSQL)
		}
	}
	rawJSON, _ := json.Marshal(got)
	if strings.Contains(string(rawJSON), ":null") {
		t.Fatalf("SLA error details JSON must not serialize nil slices: %s", rawJSON)
	}
}

// ----- ClickHouse multi-query mock for GetSLAErrorDetailsForAgent -----

type agentSLAErrorTestConn struct {
	driver.Conn
	queries []string
}

func (c *agentSLAErrorTestConn) QueryRow(_ context.Context, query string, _ ...any) driver.Row {
	c.queries = append(c.queries, query)
	return &agentSLAErrorTestRow{val: uint64(19)}
}

func (c *agentSLAErrorTestConn) Query(_ context.Context, query string, _ ...any) (driver.Rows, error) {
	c.queries = append(c.queries, query)
	switch {
	case strings.Contains(query, "FROM system.columns"):
		return &agentSLAErrorMultiRows{rows: [][]any{{"trace_id"}, {"referer"}, {"http_user_agent"}, {"upstreamhost"}}}, nil
	case strings.Contains(query, "GROUP BY st"):
		return &agentSLAErrorMultiRows{rows: [][]any{{int32(404), uint64(19), 0.012, 0.002}}}, nil
	case strings.Contains(query, "GROUP BY up"):
		return &agentSLAErrorMultiRows{rows: [][]any{{"10.0.0.9:8080", uint64(19), 0.002}}}, nil
	case strings.Contains(query, "GROUP BY val"):
		return &agentSLAErrorMultiRows{rows: [][]any{{"sample-dim", uint64(19)}}}, nil
	default:
		return &agentSLAErrorMultiRows{rows: [][]any{{
			time.Date(2026, 12, 1, 5, 32, 0, 0, time.UTC),
			"", "POST", int32(404), "/mainApi//bn/smart", "",
			0.012, 0.002, "172.16.17.5",
			"tr-1", "https://mes.example.com/eam/mobile.html", "tester", "10.0.0.9:8080",
		}}}, nil
	}
}

type agentSLAErrorTestRow struct {
	driver.Row
	val uint64
}

func (r *agentSLAErrorTestRow) Scan(dest ...any) error {
	*dest[0].(*uint64) = r.val
	return nil
}

type agentSLAErrorMultiRows struct {
	driver.Rows
	rows [][]any
	pos  int
}

func (r *agentSLAErrorMultiRows) Next() bool {
	r.pos++
	return r.pos <= len(r.rows)
}

func (r *agentSLAErrorMultiRows) Scan(dest ...any) error {
	row := r.rows[r.pos-1]
	for i, d := range dest {
		switch ptr := d.(type) {
		case *string:
			*ptr = row[i].(string)
		case *int32:
			*ptr = row[i].(int32)
		case *uint64:
			*ptr = row[i].(uint64)
		case *float64:
			*ptr = row[i].(float64)
		case *time.Time:
			*ptr = row[i].(time.Time)
		}
	}
	return nil
}

func (r *agentSLAErrorMultiRows) Close() error { return nil }
func (r *agentSLAErrorMultiRows) Err() error   { return nil }
