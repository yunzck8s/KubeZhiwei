package service

import (
	"context"
	"encoding/json"
	"io"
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
	"github.com/redis/go-redis/v9"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestK8sWriteAuthz_UnattendedIsolationAndRBAC(t *testing.T) {
	savedHA := GetHARuntime()
	savedK8s := K8s
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		K8s = savedK8s
		handleRBACInvalidateTopic("rbac:all")
	})

	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/namespaces/prod/secrets/db-secret" {
			_, _ = w.Write([]byte(`{"kind":"Secret","apiVersion":"v1","metadata":{"name":"db-secret","namespace":"prod","labels":{"app.kubernetes.io/managed-by":"Helm"},"annotations":{"meta.helm.sh/release-name":"app-rel"}},"type":"Opaque","data":{"DB_PASS":"c3VwZXItc2VjcmV0LXZhbHVl"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer k8sSrv.Close()
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	K8s = k8s{
		ClientMap:     map[string]*kubernetes.Clientset{"TST-1": cs},
		RestConfigMap: map[string]*rest.Config{"TST-1": {Host: k8sSrv.URL}},
		KubeConfMap:   map[string]string{"TST-1": "/fake/tst"},
	}
	K8s.SetDefaultClusterForTest("TST-1")

	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, HAEnabled: true})

	mcpURL := setupAgentMCPTestServer(t, &config.AgentConfig{
		Enabled:  true,
		MCPToken: "k8s-write-authz-secret",
	})

	writeTools := []struct {
		name string
		args map[string]any
	}{
		{"k8s_rollout_restart", map[string]any{"namespace": "prod", "kind": "Deployment", "name": "api"}},
		{"k8s_scale_workload", map[string]any{"namespace": "prod", "kind": "Deployment", "name": "api", "replicas": 2}},
		{"k8s_rollback_workload", map[string]any{"namespace": "prod", "name": "api"}},
		{"k8s_delete_pod", map[string]any{"namespace": "prod", "name": "api-0"}},
		{"k8s_patch_configmap", map[string]any{"namespace": "prod", "name": "cfg", "set_keys": map[string]any{"a": "b"}}},
		{"k8s_apply_yaml", map[string]any{"yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm1\n  namespace: prod\n"}},
		{"k8s_prepare_secret_update", map[string]any{"namespace": "prod", "name": "db-secret", "keys": []string{"DB_PASS"}, "ticket_id": "t-1"}},
	}

	// 1. Both schedule & investigate sessions: get_secret_metadata allowed (zero values!), all 7 k8s_* writes hard-blocked
	for _, kind := range []string{AgentSessionKindSchedule, AgentSessionKindInvestigate} {
		scope := BuildSystemAgentExecutionScope(kind, "TST-1", kind == AgentSessionKindInvestigate, kind == AgentSessionKindSchedule)
		for _, wt := range writeTools {
			if stringSliceContains(scope.AllowedMCPTools, mcpToolPrefix+wt.name) {
				t.Fatalf("system scope %s must NOT include %s", kind, wt.name)
			}
		}
		if !stringSliceContains(scope.AllowedMCPTools, mcpToolPrefix+"get_secret_metadata") {
			t.Fatalf("system scope %s MUST include get_secret_metadata", kind)
		}
		tok, _ := SignAgentMCPScopeToken("k8s-write-authz-secret", scope)
		sess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
			"Authorization":     "Bearer k8s-write-authz-secret",
			"X-Kubea-MCP-Scope": tok,
		})
		if err != nil {
			t.Fatalf("connect(%s): %v", kind, err)
		}
		metaOut := callToolText(t, sess, "get_secret_metadata", map[string]any{"namespace": "prod", "name": "db-secret"})
		if strings.HasPrefix(metaOut, "ERROR:") || !strings.Contains(metaOut, `"DB_PASS"`) {
			t.Fatalf("system %s get_secret_metadata failed: %s", kind, metaOut)
		}
		if strings.Contains(metaOut, "super-secret-value") || strings.Contains(metaOut, "c3VwZXItc2VjcmV0LXZhbHVl") {
			t.Fatalf("get_secret_metadata leaked secret value: %s", metaOut)
		}
		for _, wt := range writeTools {
			if out := callToolText(t, sess, wt.name, wt.args); !strings.HasPrefix(out, "ERROR: 权限不足") {
				t.Fatalf("system %s must deny %s, got: %s", kind, wt.name, out)
			}
		}
		sess.Close()
	}

	// 2. Interactive non-super-admin: only granted tools appear and only authorized namespace succeeds
	bob := seedIAMUserWithPerms(t, repo, "u-bob", "bob", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions: []string{"agent.chat"},
			NamespacePermissions: map[string][]string{
				"prod": {"secret.read", "configmap.write"},
			},
		},
	})
	bobScope := BuildAgentExecutionScope(bob, "TST-1")
	if !stringSliceContains(bobScope.AllowedMCPTools, mcpToolPrefix+"get_secret_metadata") ||
		!stringSliceContains(bobScope.AllowedMCPTools, mcpToolPrefix+"k8s_patch_configmap") {
		t.Fatalf("bob scope missing expected tools: %v", bobScope.AllowedMCPTools)
	}
	if stringSliceContains(bobScope.AllowedMCPTools, mcpToolPrefix+"k8s_delete_pod") ||
		stringSliceContains(bobScope.AllowedMCPTools, mcpToolPrefix+"k8s_prepare_secret_update") {
		t.Fatalf("bob scope leaked unauthorized write tools: %v", bobScope.AllowedMCPTools)
	}
	bobTok, _ := SignAgentMCPScopeToken("k8s-write-authz-secret", bobScope)
	bobSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer k8s-write-authz-secret",
		"X-Kubea-MCP-Scope": bobTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer bobSess.Close()

	if out := callToolText(t, bobSess, "k8s_patch_configmap", map[string]any{"namespace": "kube-system", "name": "coredns", "set_keys": map[string]any{"a": "b"}}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("bob must be denied configmap write in kube-system, got: %s", out)
	}
	if out := callToolText(t, bobSess, "k8s_delete_pod", map[string]any{"namespace": "prod", "name": "p1"}); !strings.HasPrefix(out, "ERROR: 权限不足") {
		t.Fatalf("bob must be denied k8s_delete_pod without pod.write, got: %s", out)
	}
}

func TestK8sWriteTools_GuardsAndExecution(t *testing.T) {
	savedHA := GetHARuntime()
	savedK8s := K8s
	savedFactory := k8sApplyClientFactory
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		K8s = savedK8s
		k8sApplyClientFactory = savedFactory
	})

	var (
		mu             sync.Mutex
		patchedPaths   []string
		deletedPods    []string
		updatedCMData  map[string]string
		dryRunCMCalled bool
		appliedNames   []string
	)

	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/kube-system/secrets/sys-sec":
			_, _ = w.Write([]byte(`{"kind":"Secret","apiVersion":"v1","metadata":{"name":"sys-sec","namespace":"kube-system"},"type":"Opaque","data":{"TOKEN":"c2VjcmV0"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/kube-system/deployments/coredns":
			_, _ = w.Write([]byte(`{"kind":"Deployment","apiVersion":"apps/v1","metadata":{"name":"coredns","namespace":"kube-system","labels":{"app.kubernetes.io/managed-by":"Helm"},"annotations":{"meta.helm.sh/release-name":"coredns","deployment.kubernetes.io/revision":"2"}},"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"coredns","image":"coredns:1.11"}]}}}}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/kube-system/deployments/coredns":
			patchedPaths = append(patchedPaths, r.URL.Path)
			_, _ = w.Write([]byte(`{"kind":"Deployment","apiVersion":"apps/v1","metadata":{"name":"coredns","namespace":"kube-system"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/kubea-server":
			_, _ = w.Write([]byte(`{"kind":"Deployment","apiVersion":"apps/v1","metadata":{"name":"kubea-server","namespace":"prod","labels":{"app":"kubea"}},"spec":{"replicas":1,"template":{"metadata":{"labels":{"app":"kubea"}},"spec":{"containers":[{"name":"kubea","image":"kubea:1"}]}}}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/web":
			_, _ = w.Write([]byte(`{"kind":"Deployment","apiVersion":"apps/v1","metadata":{"name":"web","namespace":"prod","annotations":{"deployment.kubernetes.io/revision":"2"}},"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"web","image":"nginx:1.25"}]}}}}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/web":
			patchedPaths = append(patchedPaths, r.URL.Path)
			_, _ = w.Write([]byte(`{"kind":"Deployment","apiVersion":"apps/v1","metadata":{"name":"web","namespace":"prod"}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/web":
			patchedPaths = append(patchedPaths, "PUT:"+r.URL.Path)
			_, _ = w.Write(body)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/prod/replicasets":
			_, _ = w.Write([]byte(`{"kind":"ReplicaSetList","apiVersion":"apps/v1","items":[` +
				`{"metadata":{"name":"web-rs-1","namespace":"prod","annotations":{"deployment.kubernetes.io/revision":"1"},"ownerReferences":[{"apiVersion":"apps/v1","kind":"Deployment","name":"web","uid":"","controller":true}]},"spec":{"template":{"spec":{"containers":[{"name":"web","image":"nginx:1.24"}]}}}},` +
				`{"metadata":{"name":"web-rs-2","namespace":"prod","annotations":{"deployment.kubernetes.io/revision":"2"},"ownerReferences":[{"apiVersion":"apps/v1","kind":"Deployment","name":"web","uid":"","controller":true}]},"spec":{"template":{"spec":{"containers":[{"name":"web","image":"nginx:1.25"}]}}}}` +
				`]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/apis/autoscaling/v2/namespaces/prod/horizontalpodautoscalers":
			_, _ = w.Write([]byte(`{"kind":"HorizontalPodAutoscalerList","apiVersion":"autoscaling/v2","items":[{"metadata":{"name":"web-hpa","namespace":"prod"},"spec":{"minReplicas":2,"maxReplicas":6,"scaleTargetRef":{"kind":"Deployment","name":"web"}}}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/prod/pods/oom-pod":
			_, _ = w.Write([]byte(`{"kind":"Pod","apiVersion":"v1","metadata":{"name":"oom-pod","namespace":"prod","uid":"u-oom","labels":{"kubea.io/oom-dump":"quarantined"}}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/prod/pods/bare-pod":
			_, _ = w.Write([]byte(`{"kind":"Pod","apiVersion":"v1","metadata":{"name":"bare-pod","namespace":"prod","uid":"u-bare"}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/namespaces/prod/pods/bare-pod":
			deletedPods = append(deletedPods, "prod/bare-pod")
			_, _ = w.Write([]byte(`{"kind":"Pod","apiVersion":"v1","metadata":{"name":"bare-pod","namespace":"prod"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/prod/configmaps/app-cfg":
			_, _ = w.Write([]byte(`{"kind":"ConfigMap","apiVersion":"v1","metadata":{"name":"app-cfg","namespace":"prod"},"data":{"LOG_LEVEL":"info","OLD_KEY":"1"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/prod/configmaps/imm-cfg":
			_, _ = w.Write([]byte(`{"kind":"ConfigMap","apiVersion":"v1","metadata":{"name":"imm-cfg","namespace":"prod"},"immutable":true,"data":{"A":"1"}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/namespaces/prod/configmaps/app-cfg":
			var cm corev1.ConfigMap
			_ = json.Unmarshal(body, &cm)
			if r.URL.Query().Get("dryRun") == "All" {
				dryRunCMCalled = true
			} else {
				updatedCMData = cm.Data
			}
			_, _ = w.Write(body)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/prod/configmaps/cm-ssa":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/namespaces/prod/configmaps/cm-ssa":
			fm := r.URL.Query().Get("fieldManager")
			if r.URL.Query().Get("dryRun") != "All" {
				appliedNames = append(appliedNames, "ConfigMap/prod/cm-ssa:"+fm)
			}
			_, _ = w.Write(body)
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
		KubeConfMap:   map[string]string{"TST-1": "/fake/tst"},
	}
	K8s.SetDefaultClusterForTest("TST-1")
	SetHARuntime(nil)

	dynClient, err := dynamic.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Group: "", Version: "v1"}, {Group: "apps", Version: "v1"}, {Group: "storage.k8s.io", Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Group: "storage.k8s.io", Version: "v1", Kind: "StorageClass"}, meta.RESTScopeRoot)
	k8sApplyClientFactory = func(string) (dynamic.Interface, meta.RESTMapper, error) {
		return dynClient, mapper, nil
	}

	mcpURL := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true, MCPToken: "k8s-write-test-tok"})
	unscopedSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization": "Bearer k8s-write-test-tok",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer unscopedSess.Close()

	// 1. Read-only tool allowed without scope in non-HA mode; write tool MUST fail closed (R2-H-07)
	secMeta := callToolText(t, unscopedSess, "get_secret_metadata", map[string]any{"namespace": "kube-system", "name": "sys-sec"})
	if !strings.Contains(secMeta, `"system_namespace":true`) || !strings.Contains(secMeta, `"TOKEN"`) || strings.Contains(secMeta, "secret\"") {
		t.Fatalf("unexpected get_secret_metadata output: %s", secMeta)
	}
	if out := callToolText(t, unscopedSess, "k8s_rollout_restart", map[string]any{"namespace": "kube-system", "kind": "Deployment", "name": "coredns"}); !strings.HasPrefix(out, "ERROR:") {
		t.Fatalf("expected unscoped k8s_rollout_restart rejected in non-HA mode, got: %s", out)
	}

	adminScope := &AgentExecutionScope{
		UserID:             "u-admin",
		Actor:              "admin",
		IsSuperAdmin:       true,
		TargetCluster:      "TST-1",
		AllowedClusters:    []string{"TST-1"},
		AllNamespaces:      true,
		AllowPlatformShell: false,
		AllowedMCPTools: []string{
			mcpToolPrefix + "k8s_rollout_restart",
			mcpToolPrefix + "k8s_scale_workload",
			mcpToolPrefix + "k8s_rollback_workload",
			mcpToolPrefix + "k8s_delete_pod",
			mcpToolPrefix + "k8s_patch_configmap",
			mcpToolPrefix + "k8s_apply_yaml",
		},
	}
	adminTok, err := SignAgentMCPScopeToken("k8s-write-test-tok", adminScope)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer k8s-write-test-tok",
		"X-Kubea-MCP-Scope": adminTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	restartOut := callToolText(t, sess, "k8s_rollout_restart", map[string]any{"namespace": "kube-system", "kind": "Deployment", "name": "coredns"})
	if strings.HasPrefix(restartOut, "ERROR:") || !strings.Contains(restartOut, `"system_namespace":true`) || !strings.Contains(restartOut, `"Helm"`) {
		t.Fatalf("expected kube-system rollout restart allowed with system_namespace+Helm warning, got: %s", restartOut)
	}

	// 2. KubeZhiwei self-protected hard-blocked
	repeated := callToolText(t, sess, "k8s_rollout_restart", map[string]any{
		"namespace": "kube-system", "kind": "deployment", "name": "coredns", "cluster": "TST-1",
		"wait_ready_seconds": 1, "reason": "same action, different wording",
	})
	if !strings.Contains(repeated, "禁止重复执行") {
		t.Fatalf("same restart must not execute again with a different reason or wait time: %s", repeated)
	}
	if out := callToolText(t, sess, "k8s_rollout_restart", map[string]any{"namespace": "prod", "kind": "Deployment", "name": "kubea-server"}); !strings.HasPrefix(out, "ERROR: 安全策略拦截") {
		t.Fatalf("expected kubea-server blocked, got: %s", out)
	}

	// 3. Scale workload + HPA warning
	scaleOut := callToolText(t, sess, "k8s_scale_workload", map[string]any{"namespace": "prod", "kind": "Deployment", "name": "web", "replicas": 4})
	if strings.HasPrefix(scaleOut, "ERROR:") || !strings.Contains(scaleOut, "web-hpa") || !strings.Contains(scaleOut, `"to_replicas":4`) {
		t.Fatalf("unexpected k8s_scale_workload output: %s", scaleOut)
	}

	// 4. Rollback workload + image diff
	rbOut := callToolText(t, sess, "k8s_rollback_workload", map[string]any{"namespace": "prod", "name": "web"})
	if strings.HasPrefix(rbOut, "ERROR:") || !strings.Contains(rbOut, "nginx:1.24") || !strings.Contains(rbOut, `"to_revision":1`) {
		t.Fatalf("unexpected k8s_rollback_workload output: %s", rbOut)
	}

	// 5. Delete pod: blocks oom-dump=quarantined, warns on bare Pod
	if out := callToolText(t, sess, "k8s_delete_pod", map[string]any{"namespace": "prod", "name": "oom-pod"}); !strings.HasPrefix(out, "ERROR: 安全策略拦截") {
		t.Fatalf("expected oom-dump quarantined pod blocked, got: %s", out)
	}
	delOut := callToolText(t, sess, "k8s_delete_pod", map[string]any{"namespace": "prod", "name": "bare-pod"})
	if strings.HasPrefix(delOut, "ERROR:") || !strings.Contains(delOut, `"bare_pod":true`) {
		t.Fatalf("expected bare-pod warning, got: %s", delOut)
	}

	// 6. Patch configmap: DryRun=All + diff + blocks immutable
	if out := callToolText(t, sess, "k8s_patch_configmap", map[string]any{"namespace": "prod", "name": "imm-cfg", "set_keys": map[string]any{"A": "2"}}); !strings.HasPrefix(out, "ERROR: 安全策略拦截") {
		t.Fatalf("expected immutable ConfigMap blocked, got: %s", out)
	}
	cmOut := callToolText(t, sess, "k8s_patch_configmap", map[string]any{
		"namespace":   "prod",
		"name":        "app-cfg",
		"set_keys":    map[string]any{"LOG_LEVEL": "debug", "NEW_KEY": "ok"},
		"delete_keys": []string{"OLD_KEY"},
	})
	if strings.HasPrefix(cmOut, "ERROR:") || !dryRunCMCalled || updatedCMData["LOG_LEVEL"] != "debug" || updatedCMData["OLD_KEY"] != "" {
		t.Fatalf("unexpected k8s_patch_configmap result: out=%s dryRun=%v data=%+v", cmOut, dryRunCMCalled, updatedCMData)
	}

	// 7. k8s_apply_yaml: multi-doc pre-check aborts whole batch if doc #2 is Secret / forbidden / Node / self-protected
	multiDocWithSecret := `apiVersion: v1
kind: ConfigMap
metadata:
  name: should-never-apply
  namespace: prod
data:
  a: b
---
apiVersion: v1
kind: Secret
metadata:
  name: sneaky
  namespace: prod
stringData:
  k: v
`
	if out := callToolText(t, sess, "k8s_apply_yaml", map[string]any{"yaml": multiDocWithSecret}); !strings.HasPrefix(out, "ERROR: 安全策略拦截") || !strings.Contains(out, "k8s_prepare_secret_update") {
		t.Fatalf("expected Secret in k8s_apply_yaml blocked with k8s_prepare_secret_update hint, got: %s", out)
	}
	if len(appliedNames) != 0 {
		t.Fatalf("doc #1 must NOT be applied when doc #2 fails pre-check, applied=%v", appliedNames)
	}

	// Node & RBAC forbidden group blocked
	if out := callToolText(t, sess, "k8s_apply_yaml", map[string]any{"yaml": "apiVersion: v1\nkind: Node\nmetadata:\n  name: n1\n"}); !strings.HasPrefix(out, "ERROR: 安全策略拦截") {
		t.Fatalf("expected Node blocked, got: %s", out)
	}
	if out := callToolText(t, sess, "k8s_apply_yaml", map[string]any{"yaml": "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: cr1\n"}); !strings.HasPrefix(out, "ERROR: 安全策略拦截") {
		t.Fatalf("expected ClusterRole blocked, got: %s", out)
	}

	// Valid ConfigMap applies with FieldManager="kubea-agent"
	validYAML := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm-ssa\n  namespace: prod\ndata:\n  foo: bar\n"
	applyOut := callToolText(t, sess, "k8s_apply_yaml", map[string]any{"yaml": validYAML})
	if strings.HasPrefix(applyOut, "ERROR:") || len(appliedNames) != 1 || appliedNames[0] != "ConfigMap/prod/cm-ssa:kubea-agent" {
		t.Fatalf("unexpected k8s_apply_yaml result: out=%s applied=%v", applyOut, appliedNames)
	}
}

func TestSecretOOB_ValkeyGETDEL_ZeroPlaintextAndAuthz(t *testing.T) {
	installOOBSession(t, "s1")
	savedHA := GetHARuntime()
	savedPlatformAudit := PlatformAudit
	savedOOB := AgentSecretOOB
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		PlatformAudit = savedPlatformAudit
		AgentSecretOOB = savedOOB
	})

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, Redis: rs, HAEnabled: true})
	PlatformAudit = NewPlatformAuditLog(filepath.Join(t.TempDir(), "platform_audit.jsonl"))

	// Note: alice has secret.write ONLY (NO secret.value.read!)
	alice := seedIAMUserWithPerms(t, repo, "u-alice", "alice", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:   []string{"agent.chat"},
			NamespacePermissions: map[string][]string{"prod": {"secret.write"}},
		},
	})
	bob := seedIAMUserWithPerms(t, repo, "u-bob", "bob", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:   []string{"agent.chat"},
			NamespacePermissions: map[string][]string{"prod": {"secret.write"}},
		},
	})

	fakeK8s := k8sfake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "app-secret", Namespace: "prod"},
			Type:       corev1.SecretTypeOpaque,
			Data:       map[string][]byte{"EXISTING": []byte("keep-me"), "OLD_KEY": []byte("drop-me")},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "imm-secret", Namespace: "prod"},
			Immutable:  func() *bool { b := true; return &b }(),
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "kubea-sec", Namespace: "prod", Labels: map[string]string{"app": "kubea"}},
		},
	)
	oob := NewAgentSecretOOBStore()
	oob.clientFn = func(string) (kubernetes.Interface, error) { return fakeK8s, nil }
	AgentSecretOOB = oob

	prevTurns := Turns
	Turns = &agentTurnBroker{
		turns: map[string]*LiveTurn{
			"s1": {
				sessionID: "s1",
				turnID:    "turn-oob-s1", defaultCluster: "TST-1",
				ownerUserID: "u-alice",
				pending:     map[string]string{"tu1": secretOOBMCPToolName},
				pendingMeta: map[string]PendingConfirmMeta{
					"tu1": {ToolName: secretOOBMCPToolName, Cluster: "TST-1", Namespace: "prod", SecretName: "app-secret"},
				},
			},
		},
	}
	_ = mr.Set(store.RedisKeyAgentTurnActive("s1"), "turn-oob-s1")
	s1MetaRaw, _ := json.Marshal(Turns.turns["s1"].buildRedisMetaLocked(0))
	_ = mr.Set(store.RedisKeyAgentTurnMeta("s1"), string(s1MetaRaw))
	t.Cleanup(func() { Turns = prevTurns })

	ctx := context.Background()
	// Immutable & self-protected blocked at prepare
	Turns.turns["s1"].pendingMeta["tu1"] = PendingConfirmMeta{ToolName: secretOOBMCPToolName, Cluster: "TST-1", Namespace: "prod", SecretName: "imm-secret"}
	Turns.saveRemoteTurnMeta("s1", Turns.turns["s1"].buildRedisMetaLocked(0))
	if _, err := oob.PrepareSecretChange(ctx, alice, PrepareSecretChangeRequest{
		SessionID: "s1", TurnID: "turn-oob-s1", ToolUseID: "tu1", Cluster: "TST-1", Namespace: "prod", Name: "imm-secret", Keys: []string{"K"},
	}); err == nil {
		t.Fatal("expected immutable secret prepare to fail")
	}
	Turns.turns["s1"].pendingMeta["tu1"] = PendingConfirmMeta{ToolName: secretOOBMCPToolName, Cluster: "TST-1", Namespace: "prod", SecretName: "kubea-sec"}
	Turns.saveRemoteTurnMeta("s1", Turns.turns["s1"].buildRedisMetaLocked(0))
	if _, err := oob.PrepareSecretChange(ctx, alice, PrepareSecretChangeRequest{
		SessionID: "s1", TurnID: "turn-oob-s1", ToolUseID: "tu1", Cluster: "TST-1", Namespace: "prod", Name: "kubea-sec", Keys: []string{"K"},
	}); err == nil {
		t.Fatal("expected self-protected secret prepare to fail")
	}
	Turns.turns["s1"].pendingMeta["tu1"] = PendingConfirmMeta{ToolName: secretOOBMCPToolName, Cluster: "TST-1", Namespace: "prod", SecretName: "app-secret"}
	Turns.saveRemoteTurnMeta("s1", Turns.turns["s1"].buildRedisMetaLocked(0))

	// Prepare succeeds with secret.write (even without secret.value.read)
	prep, err := oob.PrepareSecretChange(ctx, alice, PrepareSecretChangeRequest{
		SessionID: "s1", TurnID: "turn-oob-s1", ToolUseID: "tu1", Cluster: "TST-1", Namespace: "prod", Name: "app-secret", Keys: []string{"API_KEY"},
	})
	if err != nil {
		t.Fatalf("PrepareSecretChange failed: %v", err)
	}
	if prep.TicketID == "" || !prep.Exists || len(prep.ExistingKeys) != 2 {
		t.Fatalf("unexpected PrepareSecretChangeResponse: %+v", prep)
	}
	if !mr.Exists(store.RedisKeyAgentSecretTicket(prep.TicketID)) {
		t.Fatal("expected ticket stored in Valkey")
	}

	second, err := oob.PrepareSecretChange(ctx, alice, PrepareSecretChangeRequest{SessionID: "s1", TurnID: "turn-oob-s1", ToolUseID: "tu1", Cluster: "TST-1", Namespace: "prod", Name: "app-secret", Keys: []string{"API_KEY"}})
	if err != nil {
		t.Fatal(err)
	}
	// Bob cannot commit Alice's ticket (and must not burn Alice's ticket)
	if _, err := oob.CommitSecretChange(ctx, bob, prep.TicketID, CommitSecretChangeRequest{
		TurnID: "turn-oob-s1",
		Values: map[string]string{"API_KEY": "hijack"},
	}); err == nil {
		t.Fatal("expected cross-user commit to fail")
	}

	// Alice commits -> secret updated, ticket consumed, zero-plaintext receipt stored
	const rawSecret = "UltraSecretValue!999"
	commitResp, err := oob.CommitSecretChange(ctx, alice, prep.TicketID, CommitSecretChangeRequest{
		TurnID:     "turn-oob-s1",
		Values:     map[string]string{"API_KEY": rawSecret},
		DeleteKeys: []string{"OLD_KEY"},
	})
	if err != nil {
		t.Fatalf("CommitSecretChange failed: %v", err)
	}
	if !commitResp.Committed || len(commitResp.SHA256Prefix) != 8 {
		t.Fatalf("unexpected commitResp: %+v", commitResp)
	}
	if _, err := oob.CommitSecretChange(ctx, alice, second.TicketID, CommitSecretChangeRequest{TurnID: "turn-oob-s1", Values: map[string]string{"API_KEY": "second"}}); err == nil {
		t.Fatal("second ticket repeated a committed write")
	}
	// Ticket replay must fail (GETDEL)
	if _, err := oob.CommitSecretChange(ctx, alice, prep.TicketID, CommitSecretChangeRequest{
		TurnID: "turn-oob-s1",
		Values: map[string]string{"API_KEY": "replay"},
	}); err == nil {
		t.Fatal("expected ticket replay to fail after GETDEL")
	}

	// Verify K8s Secret merged properly
	updatedSec, err := fakeK8s.CoreV1().Secrets("prod").Get(ctx, "app-secret", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(updatedSec.Data["API_KEY"]) != rawSecret || string(updatedSec.Data["EXISTING"]) != "keep-me" {
		t.Fatalf("unexpected Secret Data after commit: %+v", updatedSec.Data)
	}
	if _, stillThere := updatedSec.Data["OLD_KEY"]; stillThere {
		t.Fatal("expected OLD_KEY deleted")
	}

	// Verify Valkey receipt & PlatformAudit contain ZERO plaintext
	rawReceipt, err := mr.Get(store.RedisKeyAgentSecretReceipt(prep.TicketID))
	if err != nil || strings.Contains(rawReceipt, rawSecret) {
		t.Fatalf("receipt missing or leaked plaintext: err=%v raw=%s", err, rawReceipt)
	}
	_, auditItems := PlatformAudit.List("", "POST", "Secret", 1, 10)
	if len(auditItems) == 0 {
		t.Fatal("expected zero-plaintext PlatformAudit entry")
	}
	auditJSON, _ := json.Marshal(auditItems)
	if strings.Contains(string(auditJSON), rawSecret) {
		t.Fatal("PlatformAudit leaked secret plaintext")
	}

	// ConsumeReceiptBound via MCP tool (requires matching SessionID + X-Kubea-Tool-Use-Id)
	mcpURL := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true, MCPToken: "oob-mcp-tok"})
	aliceScope := BuildAgentExecutionScope(alice, "TST-1")
	aliceScope.SessionID = "s1"
	aliceScope.TurnID = "turn-oob-s1"
	aliceTok, _ := SignAgentMCPScopeToken("oob-mcp-tok", aliceScope)

	// Missing X-Kubea-Tool-Use-Id must fail WITHOUT consuming the receipt
	noHeaderSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":     "Bearer oob-mcp-tok",
		"X-Kubea-MCP-Scope": aliceTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out := callToolText(t, noHeaderSess, "k8s_prepare_secret_update", map[string]any{
		"namespace": "prod",
		"name":      "app-secret",
		"keys":      []string{"API_KEY"},
		"ticket_id": prep.TicketID,
	}); !strings.HasPrefix(out, "ERROR:") {
		noHeaderSess.Close()
		t.Fatalf("expected missing X-Kubea-Tool-Use-Id to fail, got: %s", out)
	}
	noHeaderSess.Close()

	// Wrong X-Kubea-Tool-Use-Id must fail WITHOUT consuming the receipt
	wrongHeaderSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":       "Bearer oob-mcp-tok",
		"X-Kubea-MCP-Scope":   aliceTok,
		"X-Kubea-Tool-Use-Id": "tu-wrong",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out := callToolText(t, wrongHeaderSess, "k8s_prepare_secret_update", map[string]any{
		"namespace": "prod",
		"name":      "app-secret",
		"keys":      []string{"API_KEY"},
		"ticket_id": prep.TicketID,
	}); !strings.HasPrefix(out, "ERROR:") {
		wrongHeaderSess.Close()
		t.Fatalf("expected wrong X-Kubea-Tool-Use-Id to fail, got: %s", out)
	}
	wrongHeaderSess.Close()

	aliceSess, err := connectAgentMCPWithHeaders(t, mcpURL, map[string]string{
		"Authorization":       "Bearer oob-mcp-tok",
		"X-Kubea-MCP-Scope":   aliceTok,
		"X-Kubea-Tool-Use-Id": "tu1",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer aliceSess.Close()

	toolOut := callToolText(t, aliceSess, "k8s_prepare_secret_update", map[string]any{
		"namespace": "prod",
		"name":      "app-secret",
		"keys":      []string{"API_KEY"},
		"ticket_id": prep.TicketID,
	})
	if strings.HasPrefix(toolOut, "ERROR:") || !strings.Contains(toolOut, commitResp.SHA256Prefix) || strings.Contains(toolOut, rawSecret) {
		t.Fatalf("unexpected k8s_prepare_secret_update output: %s", toolOut)
	}
	// Replay receipt via MCP tool must fail
	if replayOut := callToolText(t, aliceSess, "k8s_prepare_secret_update", map[string]any{
		"namespace": "prod",
		"name":      "app-secret",
		"keys":      []string{"API_KEY"},
		"ticket_id": prep.TicketID,
	}); !strings.HasPrefix(replayOut, "ERROR:") {
		t.Fatalf("expected receipt replay to fail, got: %s", replayOut)
	}
}

func TestBuildK8sToolPreview_DiffCapAndHostBypass(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })

	bigValue := strings.Repeat("line-of-config-1234567890\n", 400)
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/kube-system/configmaps/big-cm" {
			_ = json.NewEncoder(w).Encode(corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "big-cm",
					Namespace: "kube-system",
					Labels:    map[string]string{"argocd.argoproj.io/instance": "sys-app"},
				},
				Data: map[string]string{"app.conf": "old"},
			})
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/api/v1/namespaces/kube-system/configmaps/big-cm" {
			_, _ = w.Write([]byte(`{"kind":"ConfigMap","apiVersion":"v1","metadata":{"name":"big-cm","namespace":"kube-system"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer k8sSrv.Close()
	cs, _ := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	K8s = k8s{
		ClientMap:     map[string]*kubernetes.Clientset{"TST-1": cs},
		RestConfigMap: map[string]*rest.Config{"TST-1": {Host: k8sSrv.URL}},
		KubeConfMap:   map[string]string{"TST-1": "/fake/tst"},
	}
	K8s.SetDefaultClusterForTest("TST-1")

	prev, err := BuildK8sToolPreview(context.Background(), nil, K8sToolPreviewRequest{
		ToolName: "mcp__kubea__k8s_patch_configmap",
		ToolInput: map[string]any{
			"namespace": "kube-system",
			"name":      "big-cm",
			"set_keys":  map[string]any{"app.conf": bigValue},
		},
	})
	if err != nil {
		t.Fatalf("BuildK8sToolPreview failed: %v", err)
	}
	if !prev.Supported || !prev.SystemNamespace || !prev.SingleApprovalOnly || prev.RiskLevel != "high" {
		t.Fatalf("unexpected preview flags: %+v", prev)
	}
	if prev.ManagedBy == nil || prev.ManagedBy.Tool != "ArgoCD" {
		t.Fatalf("expected ArgoCD drift detection, got: %+v", prev.ManagedBy)
	}
	if len(prev.Diff) > maxPreviewDiffBytes || !strings.Contains(prev.Diff, "truncated") {
		t.Fatalf("expected diff capped at %d bytes, got len=%d", maxPreviewDiffBytes, len(prev.Diff))
	}
	if prev.RiskReasons == nil || prev.Warnings == nil {
		t.Fatal("slices in K8sToolPreviewResponse must be non-nil")
	}

	hostPrev, err := BuildK8sToolPreview(context.Background(), nil, K8sToolPreviewRequest{
		ToolName:  "mcp__kubea__host_exec",
		ToolInput: map[string]any{"host": "node-1", "command": "kubectl delete pod p1 -n prod"},
	})
	if err != nil || !hostPrev.Supported || hostPrev.Blocked || hostPrev.RiskLevel != "high" || !hostPrev.SingleApprovalOnly {
		t.Fatalf("unexpected host_exec bypass preview: %+v err=%v", hostPrev, err)
	}

	var _ = appsv1.Deployment{}
	var _ = autoscalingv2.HorizontalPodAutoscaler{}
}
