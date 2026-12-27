package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func makeServiceTestPrincipal(id, username string, superAdmin bool, grants map[string]*store.ClusterGrant) *store.Principal {
	p := &store.Principal{
		User: store.UserSummary{
			ID:           id,
			Username:     username,
			IsSuperAdmin: superAdmin,
		},
		IsSuperAdmin:  superAdmin,
		ClusterGrants: grants,
	}
	for _, cg := range p.ClusterGrants {
		cg.Normalize()
	}
	return p
}

func TestRBACDomainClusterNormalizationAndGrants(t *testing.T) {
	origClients := K8s.ClientMap
	origConfs := K8s.KubeConfMap
	defer func() {
		K8s.ClientMap = origClients
		K8s.KubeConfMap = origConfs
		K8s.SetDefaultClusterForTest("")
	}()

	K8s.ClientMap = map[string]*kubernetes.Clientset{
		"TST-1": nil,
		"PROD":  nil,
	}
	K8s.KubeConfMap = map[string]string{
		"TST-1": "/fake/tst",
		"PROD":  "/fake/prod",
	}
	K8s.SetDefaultClusterForTest("TST-1")

	if got := NormalizeClusterForRBAC(""); got != "TST-1" {
		t.Fatalf("NormalizeClusterForRBAC empty = %q, want TST-1", got)
	}

	pEmptyGrant := makeServiceTestPrincipal("u1", "alice", false, map[string]*store.ClusterGrant{
		"": {
			NamespacePermissions: map[string][]string{"app-a": {"pod.read"}},
		},
	})
	if !PrincipalHasAnyClusterGrant(pEmptyGrant, "TST-1") {
		t.Fatal("expected normalized default cluster TST-1 to match \"\" cluster grant")
	}
	if PrincipalHasAnyClusterGrant(pEmptyGrant, "PROD") {
		t.Fatal("expected ungranted cluster PROD to be denied")
	}
	filtered := FilterClustersForPrincipal([]string{"PROD", "TST-1"}, pEmptyGrant)
	if !reflect.DeepEqual(filtered, []string{"TST-1"}) {
		t.Fatalf("FilterClustersForPrincipal = %v, want [TST-1]", filtered)
	}

	pWildcard := makeServiceTestPrincipal("u2", "bob", false, map[string]*store.ClusterGrant{
		"*": {ClusterPermissions: []string{"cluster.read"}},
	})
	filteredWildcard := FilterClustersForPrincipal([]string{"PROD", "TST-1"}, pWildcard)
	if !reflect.DeepEqual(filteredWildcard, []string{"PROD", "TST-1"}) {
		t.Fatalf("FilterClustersForPrincipal wildcard = %v, want [PROD TST-1]", filteredWildcard)
	}
}

func TestRBACDomainApplyPreParseAtomicRejection(t *testing.T) {
	var writeCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
			return
		}
		if r.URL.Path == "/apis" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"rbac.authorization.k8s.io","versions":[{"groupVersion":"rbac.authorization.k8s.io/v1","version":"v1"}],"preferredVersion":{"groupVersion":"rbac.authorization.k8s.io/v1","version":"v1"}}]}`))
			return
		}
		if r.URL.Path == "/api/v1" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"configmaps","namespaced":true,"kind":"ConfigMap","verbs":["get","create","update","patch"]},{"name":"namespaces","namespaced":false,"kind":"Namespace","verbs":["get","create","update","patch"]}]}`))
			return
		}
		if r.URL.Path == "/apis/rbac.authorization.k8s.io/v1" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"rbac.authorization.k8s.io/v1","resources":[{"name":"clusterroles","namespaced":false,"kind":"ClusterRole","verbs":["get","create","update","patch"]}]}`))
			return
		}
		writeCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	origRest := K8s.RestConfigMap
	defer func() {
		K8s.RestConfigMap = origRest
		K8s.SetDefaultClusterForTest("")
	}()
	K8s.RestConfigMap = map[string]*rest.Config{
		"TST-1": {Host: srv.URL},
	}
	K8s.SetDefaultClusterForTest("TST-1")

	restricted := makeServiceTestPrincipal("u1", "dev", false, map[string]*store.ClusterGrant{
		"TST-1": {
			NamespacePermissions: map[string][]string{
				"allowed-ns": {"apply.yaml"},
			},
		},
	})

	// Multi-doc batch: doc1 allowed, doc2 unauthorized namespace -> entire batch rejected before applying doc1.
	yamlMixedNS := `
apiVersion: v1
kind: ConfigMap
metadata:
  name: cm-ok
  namespace: allowed-ns
data:
  a: "1"
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: cm-deny
  namespace: forbidden-ns
data:
  b: "2"
`
	if _, err := Apply.ApplyYamlWithAuth("TST-1", yamlMixedNS, "allowed-ns", "127.0.0.1", restricted); !errors.Is(err, ErrApplyForbidden) {
		t.Fatalf("expected ErrApplyForbidden for unauthorized doc2, got: %v", err)
	}
	if got := writeCalls.Load(); got != 0 {
		t.Fatalf("expected 0 apiserver write calls when batch pre-parse auth fails, got %d", got)
	}

	// Doc1 allowed + Doc2 cluster-scoped ClusterRole -> rejected before applying doc1.
	yamlClusterDoc := `
apiVersion: v1
kind: ConfigMap
metadata:
  name: cm-ok
  namespace: allowed-ns
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: bad-cr
rules: []
`
	if _, err := Apply.ApplyYamlWithAuth("TST-1", yamlClusterDoc, "allowed-ns", "127.0.0.1", restricted); !errors.Is(err, ErrApplyForbidden) {
		t.Fatalf("expected ErrApplyForbidden for cluster-scoped doc2, got: %v", err)
	}
	if got := writeCalls.Load(); got != 0 {
		t.Fatalf("expected 0 apiserver write calls on cluster-scoped deny, got %d", got)
	}

	// Empty metadata.namespace inherits defaultNS (forbidden-ns) -> denied.
	yamlImplicitNS := `
apiVersion: v1
kind: ConfigMap
metadata:
  name: cm-implicit
`
	if _, err := Apply.ApplyYamlWithAuth("TST-1", yamlImplicitNS, "forbidden-ns", "127.0.0.1", restricted); !errors.Is(err, ErrApplyForbidden) {
		t.Fatalf("expected ErrApplyForbidden when defaultNS=forbidden-ns, got: %v", err)
	}

	// Cluster admin / crd writer passes offline + RESTMapper authorization for cluster-scoped resource.
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Group: "custom.io", Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Group: "custom.io", Version: "v1", Kind: "ClusterQuota"}, meta.RESTScopeRoot)
	docs, err := parseApplyDocsStrict(`
apiVersion: custom.io/v1
kind: ClusterQuota
metadata:
  name: q1
`)
	if err != nil {
		t.Fatalf("parseApplyDocsStrict error: %v", err)
	}
	if err := AuthorizeApplyDocs("TST-1", docs, mapper, "default", restricted); !errors.Is(err, ErrApplyForbidden) {
		t.Fatalf("expected RESTMapper root scope custom CRD to be denied, got: %v", err)
	}
	clusterAdmin := makeServiceTestPrincipal("u2", "ops", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"cluster.crd.write"}},
	})
	if err := AuthorizeApplyDocs("TST-1", docs, mapper, "default", clusterAdmin); err != nil {
		t.Fatalf("expected cluster.crd.write user to pass RESTMapper root scope check, got: %v", err)
	}
}

func TestRBACDomainCRDAuthAndScope(t *testing.T) {
	crdListJSON := `{
  "apiVersion": "apiextensions.k8s.io/v1",
  "kind": "CustomResourceDefinitionList",
  "items": [
    {
      "apiVersion": "apiextensions.k8s.io/v1",
      "kind": "CustomResourceDefinition",
      "metadata": {"name": "widgets.demo.io"},
      "spec": {
        "group": "demo.io",
        "names": {"kind": "Widget", "listKind": "WidgetList", "plural": "widgets", "singular": "widget"},
        "scope": "Namespaced",
        "versions": [{"name": "v1", "served": true, "storage": true}]
      }
    },
    {
      "apiVersion": "apiextensions.k8s.io/v1",
      "kind": "CustomResourceDefinition",
      "metadata": {"name": "clusterconfigs.demo.io"},
      "spec": {
        "group": "demo.io",
        "names": {"kind": "ClusterConfig", "listKind": "ClusterConfigList", "plural": "clusterconfigs", "singular": "clusterconfig"},
        "scope": "Cluster",
        "versions": [{"name": "v1", "served": true, "storage": true}]
      }
    }
  ]
}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(crdListJSON))
		case r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/clusterconfigs.demo.io":
			_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"clusterconfigs.demo.io"},"spec":{"group":"demo.io","names":{"kind":"ClusterConfig","listKind":"ClusterConfigList","plural":"clusterconfigs","singular":"clusterconfig"},"scope":"Cluster","versions":[{"name":"v1","served":true,"storage":true}]}}`))
		case r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets.demo.io":
			_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.demo.io"},"spec":{"group":"demo.io","names":{"kind":"Widget","listKind":"WidgetList","plural":"widgets","singular":"widget"},"scope":"Namespaced","versions":[{"name":"v1","served":true,"storage":true}]}}`))
		case r.URL.Path == "/apis/demo.io/v1/namespaces/ns-a/widgets":
			_, _ = w.Write([]byte(`{"apiVersion":"demo.io/v1","kind":"WidgetList","items":[{"apiVersion":"demo.io/v1","kind":"Widget","metadata":{"name":"w1","namespace":"ns-a","creationTimestamp":"2026-01-01T00:00:02Z"}},{"apiVersion":"demo.io/v1","kind":"Widget","metadata":{"name":"w2","namespace":"ns-a","creationTimestamp":"2026-01-01T00:00:01Z"}}]}`))
		case r.URL.Path == "/apis/demo.io/v1/namespaces/ns-b/widgets":
			_, _ = w.Write([]byte(`{"apiVersion":"demo.io/v1","kind":"WidgetList","items":[{"apiVersion":"demo.io/v1","kind":"Widget","metadata":{"name":"w3","namespace":"ns-b","creationTimestamp":"2026-01-01T00:00:03Z"}}]}`))
		case r.URL.Path == "/apis/demo.io/v1/widgets":
			_, _ = w.Write([]byte(`{"apiVersion":"demo.io/v1","kind":"WidgetList","items":[{"apiVersion":"demo.io/v1","kind":"Widget","metadata":{"name":"secret-w","namespace":"ns-secret"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	origRest := K8s.RestConfigMap
	defer func() {
		K8s.RestConfigMap = origRest
		K8s.SetDefaultClusterForTest("")
	}()
	K8s.RestConfigMap = map[string]*rest.Config{"TST-1": {Host: srv.URL}}
	K8s.SetDefaultClusterForTest("TST-1")

	nsUser := makeServiceTestPrincipal("u1", "dev", false, map[string]*store.ClusterGrant{
		"TST-1": {
			NamespacePermissions: map[string][]string{
				"ns-a": {"apply.yaml"},
				"ns-b": {"cluster.crd.read"},
			},
		},
	})

	crds, err := CRD.ListCRDsWithAuth("TST-1", "", nsUser)
	if err != nil {
		t.Fatalf("ListCRDsWithAuth failed: %v", err)
	}
	if len(crds) != 1 || crds[0].Name != "widgets.demo.io" {
		t.Fatalf("expected only Namespaced CRD for nsUser, got %+v", crds)
	}

	if _, err := CRD.ListCRItemsWithAuth("TST-1", "clusterconfigs.demo.io", "", "", "", 1, 20, nsUser); !errors.Is(err, ErrCRDForbidden) {
		t.Fatalf("expected ErrCRDForbidden on cluster-scoped CRD items, got: %v", err)
	}

	itemsResp, err := CRD.ListCRItemsWithAuth("TST-1", "widgets.demo.io", "", "", "", 1, 2, nsUser)
	if err != nil {
		t.Fatalf("ListCRItemsWithAuth failed: %v", err)
	}
	if itemsResp.Total != 3 || len(itemsResp.Items) != 2 {
		t.Fatalf("expected Total=3 pageItems=2, got Total=%d len=%d", itemsResp.Total, len(itemsResp.Items))
	}
	for _, it := range itemsResp.Items {
		if it.Namespace == "ns-secret" {
			t.Fatalf("leaked unauthorized namespace item: %+v", it)
		}
	}

	if _, err := CRD.CreateCRItemWithAuth("TST-1", "widgets.demo.io", "ns-a", "apiVersion: demo.io/v1\nkind: Widget\nmetadata:\n  name: x\n  namespace: ns-secret\n", nsUser); !errors.Is(err, ErrCRDForbidden) {
		t.Fatalf("expected ErrCRDForbidden creating CR in ns-secret, got: %v", err)
	}
}

func TestRBACDomainLogUnifiedDSL(t *testing.T) {
	nsOnlyUser := makeServiceTestPrincipal("u1", "dev", false, map[string]*store.ClusterGrant{
		"TST-1": {
			NamespacePermissions: map[string][]string{
				"ns-b": {"log.read"},
				"ns-a": {"log.read"},
			},
		},
	})

	if _, err := AuthorizeAndScopeLogDSL("TST-1", "ns:forbidden-ns error", nsOnlyUser); !errors.Is(err, ErrLogExplorerForbidden) {
		t.Fatalf("expected ErrLogExplorerForbidden on unauthorized ns filter, got: %v", err)
	}
	if _, err := AuthorizeAndScopeLogDSL("TST-1", "source:mw timeout", nsOnlyUser); !errors.Is(err, ErrLogExplorerForbidden) {
		t.Fatalf("expected ErrLogExplorerForbidden on explicit source:mw, got: %v", err)
	}
	if _, err := AuthorizeAndScopeLogDSL("TST-1", "log_type:slow select", nsOnlyUser); !errors.Is(err, ErrLogExplorerForbidden) {
		t.Fatalf("expected ErrLogExplorerForbidden on log_type facet, got: %v", err)
	}

	scoped, err := AuthorizeAndScopeLogDSL("TST-1", "error OR warn", nsOnlyUser)
	if err != nil {
		t.Fatalf("AuthorizeAndScopeLogDSL error query failed: %v", err)
	}
	if !strings.Contains(scoped, `ns:("ns-a" OR "ns-b")`) {
		t.Fatalf("unexpected scoped DSL: %q", scoped)
	}
	parsed, parseErr := ParseUnifiedLogDSL(scoped, nil, nil)
	if parseErr != nil {
		t.Fatalf("ParseUnifiedLogDSL failed on injected DSL %q: %v", scoped, parseErr)
	}
	if parsed.IncludesMiddleware() {
		t.Fatalf("expected IncludesMiddleware() == false after injection, parsed=%+v", parsed)
	}
	if !reflect.DeepEqual(parsed.Facets["ns"], []string{"ns-a", "ns-b"}) {
		t.Fatalf("parsed ns facets = %v, want [ns-a ns-b]", parsed.Facets["ns"])
	}
	if parsed.KeywordExpr == nil || !strings.EqualFold(parsed.KeywordExpr.Op, "or") {
		t.Fatalf("expected preserved OR keyword expr, got %+v", parsed.KeywordExpr)
	}

	emptyScoped, err := AuthorizeAndScopeLogDSL("TST-1", "", nsOnlyUser)
	if err != nil {
		t.Fatalf("AuthorizeAndScopeLogDSL empty failed: %v", err)
	}
	if _, err := ParseUnifiedLogDSL(emptyScoped, nil, nil); err != nil {
		t.Fatalf("ParseUnifiedLogDSL failed on empty-injected DSL %q: %v", emptyScoped, err)
	}

	obsUser := makeServiceTestPrincipal("u2", "sre", false, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions: []string{"monitor.observability.read"},
			AllNamespaces:      true,
			AllNamespacePermissions: []string{
				"log.read",
			},
		},
	})
	unmodified, err := AuthorizeAndScopeLogDSL("TST-1", "source:mw timeout", obsUser)
	if err != nil || unmodified != "source:mw timeout" {
		t.Fatalf("expected observability user to keep source:mw query unchanged, got %q err=%v", unmodified, err)
	}
}

func TestRBACDomainOverviewSummaryAndVMMultiCluster(t *testing.T) {
	svc := newOverviewSummaryService()
	var metaCallsA, metaCallsB atomic.Int32
	svc.computers["meta"] = func() (any, error) {
		metaCallsA.Add(1)
		return OverviewMeta{Cluster: "TST-1", K8sVersion: "v1.30.1"}, nil
	}
	svc.clusterComputers["meta"] = func(cl string) (any, error) {
		metaCallsB.Add(1)
		return OverviewMeta{Cluster: cl, K8sVersion: "v1.31.2"}, nil
	}
	for _, name := range svc.order {
		if name == "meta" {
			continue
		}
		n := name
		svc.computers[n] = func() (any, error) { return map[string]string{"sec": n}, nil }
		svc.clusterComputers[n] = func(cl string) (any, error) { return map[string]string{"sec": n, "cluster": cl}, nil }
	}

	origClients := K8s.ClientMap
	origConfs := K8s.KubeConfMap
	defer func() {
		K8s.ClientMap = origClients
		K8s.KubeConfMap = origConfs
		K8s.SetDefaultClusterForTest("")
	}()
	K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": nil, "PROD": nil}
	K8s.KubeConfMap = map[string]string{"TST-1": "a", "PROD": "b"}
	K8s.SetDefaultClusterForTest("TST-1")

	ungranted := makeServiceTestPrincipal("u0", "guest", false, map[string]*store.ClusterGrant{})
	if _, err := svc.SummaryForClusterAndPrincipal("PROD", ungranted); !errors.Is(err, ErrOverviewForbidden) {
		t.Fatalf("expected ErrOverviewForbidden for ungranted cluster, got %v", err)
	}

	nsUser := makeServiceTestPrincipal("u1", "dev", false, map[string]*store.ClusterGrant{
		"PROD": {NamespacePermissions: map[string][]string{"ns-a": {"pod.read"}}},
	})
	scoped, err := svc.SummaryForClusterAndPrincipal("PROD", nsUser)
	if err != nil {
		t.Fatalf("SummaryForClusterAndPrincipal nsUser failed: %v", err)
	}
	if _, ok := scoped["meta"]; !ok {
		t.Fatalf("expected meta section in allowed-ns overview")
	}
	if _, ok := scoped["sla"]; ok {
		t.Fatalf("did not expect sla section without monitor.sla.read")
	}
	if got := scoped["meta"].Data.(OverviewMeta).Cluster; got != "PROD" {
		t.Fatalf("scoped meta cluster = %q, want PROD", got)
	}

	clusterReader := makeServiceTestPrincipal("u2", "viewer", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"cluster.read"}},
	})
	full, err := svc.SummaryForClusterAndPrincipal("TST-1", clusterReader)
	if err != nil || len(full) != 5 {
		t.Fatalf("expected full 5 sections for cluster.read, got len=%d err=%v", len(full), err)
	}

	// Verify multi-cluster MetricsBackendResolver routing across two clusters via SetOverride + cluster getter.
	var hitA, hitB atomic.Int32
	vmA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitA.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"instance":"node-a:9100"},"value":[1700000000,"42.5"]}]}}`))
	}))
	defer vmA.Close()
	vmB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"instance":"node-b:9100"},"value":[1700000000,"88.1"]}]}}`))
	}))
	defer vmB.Close()

	resolver := GetMetricsBackendResolver()
	origResA, okA := resolver.cache["TST-1"]
	origResB, okB := resolver.cache["PROD"]
	resolver.mu.Lock()
	resolver.cache["TST-1"] = metricsBackendCacheEntry{
		backend:   &ResolvedMetricsBackend{BackendType: MetricsBackendVMPrometheus, BaseURL: vmA.URL, TenantID: "0"},
		expiresAt: time.Now().Add(time.Minute),
	}
	resolver.cache["PROD"] = metricsBackendCacheEntry{
		backend:   &ResolvedMetricsBackend{BackendType: MetricsBackendVMPrometheus, BaseURL: vmB.URL, TenantID: "0"},
		expiresAt: time.Now().Add(time.Minute),
	}
	resolver.mu.Unlock()
	defer func() {
		resolver.mu.Lock()
		if okA {
			resolver.cache["TST-1"] = origResA
		} else {
			delete(resolver.cache, "TST-1")
		}
		if okB {
			resolver.cache["PROD"] = origResB
		} else {
			delete(resolver.cache, "PROD")
		}
		resolver.mu.Unlock()
	}()

	resA, err := GetMemoryTop5ForCluster("TST-1")
	if err != nil || len(resA) == 0 || !strings.Contains(resA[0], "node-a") {
		t.Fatalf("GetMemoryTop5ForCluster(TST-1) = %v err=%v", resA, err)
	}
	resB, err := GetMemoryTop5ForCluster("PROD")
	if err != nil || len(resB) == 0 || !strings.Contains(resB[0], "node-b") {
		t.Fatalf("GetMemoryTop5ForCluster(PROD) = %v err=%v", resB, err)
	}
	if hitA.Load() != 1 || hitB.Load() != 1 {
		t.Fatalf("expected each cluster VM server to receive 1 query, got hitA=%d hitB=%d", hitA.Load(), hitB.Load())
	}
}

func TestRBACDomainAPMFiltersAndAgentSessionOwner(t *testing.T) {
	appsResp := CorootApplicationsResponse{
		Cluster: "TST-1",
		Items: []CorootApplicationItem{
			{ID: "TST-1:ns-a:Deployment:api", Namespace: "ns-a", Status: "critical", Category: "web"},
			{ID: "TST-1:ns-b:Deployment:worker", Namespace: "ns-b", Status: "ok", Category: "worker"},
		},
	}
	filteredApps := FilterApmApplicationsByNamespaces(appsResp, []string{"ns-a"})
	if len(filteredApps.Items) != 1 || filteredApps.Items[0].ID != "TST-1:ns-a:Deployment:api" {
		t.Fatalf("unexpected filtered apps: %+v", filteredApps.Items)
	}
	if filteredApps.Summary.Total != 1 || filteredApps.Summary.Critical != 1 {
		t.Fatalf("unexpected filtered summary: %+v", filteredApps.Summary)
	}

	mapResp := CorootServiceMapResponse{
		Nodes: []CorootMapNode{
			{ID: "n1", Namespace: "ns-a", Status: "warning"},
			{ID: "n2", Namespace: "ns-b", Status: "ok"},
		},
		Edges: []CorootMapEdge{
			{ID: "e1", Source: "n1", Target: "n2", Status: "critical"},
			{ID: "e2", Source: "n1", Target: "n1", Status: "ok"},
		},
	}
	filteredMap := FilterApmServiceMapByNamespaces(mapResp, []string{"ns-a"})
	if len(filteredMap.Nodes) != 1 || len(filteredMap.Edges) != 1 || filteredMap.Edges[0].ID != "e2" {
		t.Fatalf("unexpected filtered map: nodes=%+v edges=%+v", filteredMap.Nodes, filteredMap.Edges)
	}

	// AgentSession ownership & Turn resolved auto-binding
	dir := t.TempDir()
	sessStore, err := NewAgentSessionStore(dir + "/sessions.json")
	if err != nil {
		t.Fatalf("NewAgentSessionStore error: %v", err)
	}
	sessLegacy := sessStore.Create("legacy", "", "", "", "", "")
	sessAlice := sessStore.Create("alice-chat", "", "", "", "", "")

	turn := &LiveTurn{subs: make(map[int]chan TurnEvent)}
	EnsureChatTurnOwner(turn, sessStore, "u-alice")
	rawResolved, _ := json.Marshal(map[string]string{"session_id": sessAlice.ID})
	turn.publish("resolved", rawResolved)
	turn.finish()

	// Wait briefly if async, though backlog/publish runs immediately.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if sessStore.Get(sessAlice.ID).OwnerUserID == "u-alice" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	sessAlice = sessStore.Get(sessAlice.ID)
	if sessAlice == nil || sessAlice.OwnerUserID != "u-alice" {
		t.Fatalf("expected resolved event to bind OwnerUserID=u-alice, got %+v", sessAlice)
	}

	alice := makeServiceTestPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	bob := makeServiceTestPrincipal("u-bob", "bob", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	mgr := makeServiceTestPrincipal("u-mgr", "mgr", false, map[string]*store.ClusterGrant{})
	mgr.PlatformPermissions = []string{"agent.settings.manage"}
	super := makeServiceTestPrincipal("u-super", "super", true, nil)

	if CanPrincipalAccessSession(sessLegacy, bob) {
		t.Fatal("expected legacy session with empty OwnerUserID to fail closed for non-super-admin")
	}
	if CanPrincipalAccessSession(sessLegacy, super) {
		t.Fatal("expected super_admin NOT to access legacy session with empty OwnerUserID under strict personal session isolation")
	}
	if CanPrincipalAccessSession(sessAlice, super) {
		t.Fatal("expected super_admin NOT to access another user's personal session")
	}
	if !CanPrincipalAccessSession(sessAlice, alice) || CanPrincipalAccessSession(sessAlice, bob) || CanPrincipalAccessSession(sessAlice, mgr) {
		t.Fatal("session owner isolation failed across owner/other/manager principals")
	}
	bobList := FilterAgentSessionsForPrincipal([]*AgentSession{sessLegacy, sessAlice}, bob)
	if len(bobList) != 0 {
		t.Fatalf("FilterAgentSessionsForPrincipal for bob = %+v, want empty", bobList)
	}
	aliceList := FilterAgentSessionsForPrincipal([]*AgentSession{sessLegacy, sessAlice}, alice)
	if len(aliceList) != 1 || aliceList[0].ID != sessAlice.ID {
		t.Fatalf("FilterAgentSessionsForPrincipal for alice = %+v", aliceList)
	}

	// 系统会话 provenance 与隔离测试（schedule / investigate 禁止被人工认领）
	sessSched := sessStore.CreateWithMeta("system:schedule", "定时巡检", AgentSessionKindSchedule, "", "", "", "", "", "", "")
	sessInv := sessStore.CreateWithMeta("", "告警分诊", AgentSessionKindInvestigate, "TST-1", "prod", "alert-1", "", "", "", "")
	sessStore.SetOwnerUserIDIfEmpty(sessSched.ID, "u-alice")
	sessStore.SetOwnerUserIDIfEmpty(sessInv.ID, "u-alice")
	if got := sessStore.Get(sessSched.ID); got == nil || got.OwnerUserID != "system:schedule" {
		t.Fatalf("schedule session must not be claimed by user, got %+v", got)
	}
	if got := sessStore.Get(sessInv.ID); got == nil || got.OwnerUserID != "" {
		t.Fatalf("investigate session must not be claimed by user even when owner empty, got %+v", got)
	}

	schedReader := makeServiceTestPrincipal("u-sr", "sched-reader", false, nil)
	schedReader.PlatformPermissions = []string{"agent.schedule.read"}
	schedWriter := makeServiceTestPrincipal("u-sw", "sched-writer", false, nil)
	schedWriter.PlatformPermissions = []string{"agent.schedule.write"}

	if !CanPrincipalReadSession(sessSched, schedReader) || CanPrincipalChatOnSession(sessSched, schedReader) || CanPrincipalMutateSession(sessSched, schedReader) {
		t.Fatal("agent.schedule.read must allow read only on schedule session")
	}
	if !CanPrincipalReadSession(sessSched, schedWriter) || !CanPrincipalChatOnSession(sessSched, schedWriter) || !CanPrincipalMutateSession(sessSched, schedWriter) {
		t.Fatal("agent.schedule.write must allow read/chat/mutate on schedule session")
	}
	if CanPrincipalReadSession(sessSched, alice) || CanPrincipalChatOnSession(sessSched, alice) {
		t.Fatal("cluster agent.chat user must not access schedule session")
	}

	alertReader := makeServiceTestPrincipal("u-ar", "alert-reader", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"alert.read"}},
	})
	alertChatter := makeServiceTestPrincipal("u-ac", "alert-chatter", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"alert.read", "agent.chat"}},
	})
	alertWriter := makeServiceTestPrincipal("u-aw", "alert-writer", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"alert.write"}},
	})
	otherClusterAlertUser := makeServiceTestPrincipal("u-prod", "prod-alert", false, map[string]*store.ClusterGrant{
		"PROD-2": {ClusterPermissions: []string{"alert.read", "alert.write", "agent.chat"}},
	})
	if !CanPrincipalReadSession(sessInv, alertReader) || CanPrincipalChatOnSession(sessInv, alertReader) || CanPrincipalMutateSession(sessInv, alertReader) {
		t.Fatal("alert.read on source cluster must grant read only on investigate session")
	}
	if !CanPrincipalReadSession(sessInv, alertChatter) || !CanPrincipalChatOnSession(sessInv, alertChatter) || CanPrincipalMutateSession(sessInv, alertChatter) {
		t.Fatal("alert.read + agent.chat on source cluster must grant read and chat but not mutate")
	}
	if !CanPrincipalMutateSession(sessInv, alertWriter) {
		t.Fatal("alert.write on source cluster must grant mutate on investigate session")
	}
	if CanPrincipalReadSession(sessInv, otherClusterAlertUser) || CanPrincipalChatOnSession(sessInv, otherClusterAlertUser) || CanPrincipalMutateSession(sessInv, otherClusterAlertUser) {
		t.Fatal("wrong cluster user must not access investigate session")
	}

	// Retired / unregistered cluster investigate session must NOT collapse to defaultCluster ("TST-1")
	origClients := K8s.ClientMap
	origDefault := K8s.defaultCluster
	K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": nil}
	K8s.SetDefaultClusterForTest("TST-1")
	t.Cleanup(func() {
		K8s.ClientMap = origClients
		K8s.SetDefaultClusterForTest(origDefault)
	})
	sessRetired := sessStore.CreateWithMeta("system:investigate", "告警分诊：已退役", AgentSessionKindInvestigate, "RETIRED-PROD", "prod", "alert-ret", "", "", "", "")
	retiredReader := makeServiceTestPrincipal("u-ret", "retired-reader", false, map[string]*store.ClusterGrant{
		"RETIRED-PROD": {ClusterPermissions: []string{"alert.read", "agent.chat"}},
	})
	if CanPrincipalReadSession(sessRetired, alertReader) || CanPrincipalChatOnSession(sessRetired, alertChatter) {
		t.Fatal("default-cluster TST-1 grant must NOT grant access to RETIRED-PROD investigate session")
	}
	if !CanPrincipalReadSession(sessRetired, retiredReader) || !CanPrincipalChatOnSession(sessRetired, retiredReader) {
		t.Fatal("exact RETIRED-PROD grant must grant read/chat access to RETIRED-PROD investigate session")
	}
}
