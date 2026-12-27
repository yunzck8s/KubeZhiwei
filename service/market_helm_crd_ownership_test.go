package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/registry"
	"helm.sh/helm/v3/pkg/chart"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func newCRDTestMapper() meta.RESTMapper {
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{
		{Group: "", Version: "v1"},
		{Group: "apiextensions.k8s.io", Version: "v1"},
		{Group: "rbac.authorization.k8s.io", Version: "v1"},
		{Group: "admissionregistration.k8s.io", Version: "v1"},
	})
	mapper.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ServiceAccount"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}, meta.RESTScopeRoot)
	mapper.Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}, meta.RESTScopeRoot)
	mapper.Add(schema.GroupVersionKind{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingWebhookConfiguration"}, meta.RESTScopeRoot)
	return mapper
}

func TestApplyChartCRDsSSA_SubchartCRDsStripStatusAndWaitEstablished(t *testing.T) {
	origTimeout := marketCRDEstablishWaitTimeout
	origInterval := marketCRDEstablishPollInterval
	marketCRDEstablishWaitTimeout = 2 * time.Second
	marketCRDEstablishPollInterval = 15 * time.Millisecond
	t.Cleanup(func() {
		marketCRDEstablishWaitTimeout = origTimeout
		marketCRDEstablishPollInterval = origInterval
	})

	scheme := runtime.NewScheme()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		crdResourceGVR: "CustomResourceDefinitionList",
	})
	mapper := newCRDTestMapper()

	var patchPayloads []map[string]interface{}
	var getCounts sync.Map
	dyn.PrependReactor("patch", "customresourcedefinitions", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa := action.(k8stesting.PatchAction)
		var raw map[string]interface{}
		if err := json.Unmarshal(pa.GetPatch(), &raw); err != nil {
			return true, nil, err
		}
		patchPayloads = append(patchPayloads, raw)
		outObj := make(map[string]interface{}, len(raw))
		for k, v := range raw {
			outObj[k] = v
		}
		out := &unstructured.Unstructured{Object: outObj}
		if pa.GetName() == "root.example.com" {
			out.Object["status"] = map[string]interface{}{
				"conditions": []interface{}{
					map[string]interface{}{"type": "Established", "status": "True"},
				},
			}
		}
		// 同步写入 tracker，使后续 Get 可查询并逐步转为 Established=True
		_ = dyn.Tracker().Delete(crdResourceGVR, "", pa.GetName())
		_ = dyn.Tracker().Add(out)
		return true, out, nil
	})
	dyn.PrependReactor("get", "customresourcedefinitions", func(action k8stesting.Action) (bool, runtime.Object, error) {
		ga := action.(k8stesting.GetAction)
		if ga.GetName() == "sub.example.com" {
			val, _ := getCounts.LoadOrStore(ga.GetName(), &atomic.Int32{})
			cnt := val.(*atomic.Int32).Add(1)
			obj := &unstructured.Unstructured{
				Object: map[string]interface{}{
					"apiVersion": "apiextensions.k8s.io/v1",
					"kind":       "CustomResourceDefinition",
					"metadata":   map[string]interface{}{"name": "sub.example.com"},
				},
			}
			if cnt >= 2 {
				obj.Object["status"] = map[string]interface{}{
					"conditions": []interface{}{
						map[string]interface{}{"type": "Established", "status": "True"},
					},
				}
			}
			return true, obj, nil
		}
		return false, nil, nil
	})

	subChart := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "sub", Version: "1.0.0"},
		Files: []*chart.File{
			{
				Name: "crds/sub-crd.yaml",
				Data: []byte(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: sub.example.com
  creationTimestamp: null
spec:
  group: example.com
status: {}
`),
			},
		},
	}
	rootChart := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "root", Version: "1.0.0"},
		Files: []*chart.File{
			{
				Name: "crds/root-crd.yaml",
				Data: []byte(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: root.example.com
spec:
  group: example.com
`),
			},
		},
	}
	rootChart.AddDependency(subChart)

	var logs []string
	err := applyChartCRDsSSAWithClient(context.Background(), dyn, mapper, rootChart, func(s string) { logs = append(logs, s) })
	if err != nil {
		t.Fatalf("applyChartCRDsSSAWithClient failed: %v", err)
	}
	if len(patchPayloads) != 2 {
		t.Fatalf("expected 2 CRD SSA patches (root + subchart), got %d", len(patchPayloads))
	}
	for _, p := range patchPayloads {
		if _, hasStatus := p["status"]; hasStatus {
			t.Fatalf("expected status stripped from SSA payload: %+v", p)
		}
		if metaMap, ok := p["metadata"].(map[string]interface{}); ok {
			if _, hasCT := metaMap["creationTimestamp"]; hasCT {
				t.Fatalf("expected nil creationTimestamp stripped from SSA payload: %+v", metaMap)
			}
		}
	}
	if val, ok := getCounts.Load("sub.example.com"); !ok || val.(*atomic.Int32).Load() < 2 {
		t.Fatalf("expected polling wait for sub.example.com Established=True")
	}

	// 拒绝非 CRD 资源与 kubea 自保护资源
	nonCRDChart := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "bad", Version: "1.0.0"},
		Files: []*chart.File{
			{
				Name: "crds/secret.yaml",
				Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: rogue-cm\n"),
			},
		},
	}
	if err := applyChartCRDsSSAWithClient(context.Background(), dyn, mapper, nonCRDChart, nil); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for non-CRD in crds/, got %v", err)
	}

	protectedChart := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "prot", Version: "1.0.0"},
		Files: []*chart.File{
			{
				Name: "crds/prot.yaml",
				Data: []byte("apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: prot.example.com\n  labels:\n    app.kubernetes.io/part-of: kubea\n"),
			},
		},
	}
	if err := applyChartCRDsSSAWithClient(context.Background(), dyn, mapper, protectedChart, nil); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for self-protected CRD, got %v", err)
	}

	malformedChart := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "bad-yaml", Version: "1.0.0"},
		Files:    []*chart.File{{Name: "crds/bad.yaml", Data: []byte("apiVersion: [\nbroken: yaml")}},
	}
	if err := applyChartCRDsSSAWithClient(context.Background(), dyn, mapper, malformedChart, nil); err == nil {
		t.Fatalf("expected error for malformed YAML in crds/, got nil")
	}
}

func TestInstallRelease_AppliesCRDsViaSSAWhenUpgradeCRDsTrue(t *testing.T) {
	runCase := func(upgradeCRDs bool) (ssaPatchHits int32, crdPostHits int32, opOrder []string) {
		var mu sync.Mutex
		var secrets sync.Map
		var crdCreated atomic.Bool
		record := func(op string) {
			mu.Lock()
			opOrder = append(opOrder, op)
			mu.Unlock()
		}

		k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			bodyBytes, _ := io.ReadAll(r.Body)
			switch {
			case r.URL.Path == "/version":
				_, _ = w.Write([]byte(`{"major":"1","minor":"30","gitVersion":"v1.30.0","platform":"linux/amd64"}`))
			case r.URL.Path == "/openapi/v2":
				w.Header().Set("Content-Type", "application/octet-stream")
				w.WriteHeader(http.StatusOK)
			case r.URL.Path == "/openapi/v3":
				_, _ = w.Write([]byte(`{"paths":{}}`))
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write(bodyBytes)
			case r.URL.Path == "/api":
				_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
			case r.URL.Path == "/apis":
				_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"apiextensions.k8s.io","versions":[{"groupVersion":"apiextensions.k8s.io/v1","version":"v1"}],"preferredVersion":{"groupVersion":"apiextensions.k8s.io/v1","version":"v1"}}]}`))
			case r.URL.Path == "/api/v1":
				_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"configmaps","namespaced":true,"kind":"ConfigMap","verbs":["get","list","create","update","patch","delete"]},{"name":"secrets","namespaced":true,"kind":"Secret","verbs":["get","list","create","update","patch","delete"]},{"name":"namespaces","namespaced":false,"kind":"Namespace","verbs":["get","list","create"]}]}`))
			case r.URL.Path == "/apis/apiextensions.k8s.io/v1":
				_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"apiextensions.k8s.io/v1","resources":[{"name":"customresourcedefinitions","namespaced":false,"kind":"CustomResourceDefinition","verbs":["get","list","create","update","patch","delete"]}]}`))
			case r.Method == http.MethodGet && r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
				if crdCreated.Load() {
					_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinitionList","items":[{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"demos.example.com"},"status":{"conditions":[{"type":"Established","status":"True"}]}}]}`))
				} else {
					_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinitionList","items":[]}`))
				}
			case r.Method == http.MethodGet && r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/demos.example.com":
				if crdCreated.Load() {
					_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"demos.example.com"},"status":{"conditions":[{"type":"Established","status":"True"}]}}`))
				} else {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"not found","reason":"NotFound","code":404}`))
				}
			case r.Method == http.MethodPatch && r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/demos.example.com":
				atomic.AddInt32(&ssaPatchHits, 1)
				crdCreated.Store(true)
				record("ssa-patch-crd")
				_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"demos.example.com"},"status":{"conditions":[{"type":"Established","status":"True"}]}}`))
			case r.Method == http.MethodPost && r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
				atomic.AddInt32(&crdPostHits, 1)
				crdCreated.Store(true)
				record("helm-post-crd")
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"demos.example.com"},"status":{"conditions":[{"type":"Established","status":"True"}]}}`))
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/app-ns":
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"app-ns"}}`))
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/app-ns/secrets":
				var items []json.RawMessage
				secrets.Range(func(_, v interface{}) bool {
					items = append(items, v.(json.RawMessage))
					return true
				})
				b, _ := json.Marshal(map[string]interface{}{"apiVersion": "v1", "kind": "SecretList", "items": items})
				_, _ = w.Write(b)
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/app-ns/secrets":
				var obj map[string]interface{}
				_ = json.Unmarshal(bodyBytes, &obj)
				if metaMap, ok := obj["metadata"].(map[string]interface{}); ok {
					if name, _ := metaMap["name"].(string); name != "" {
						secrets.Store(name, json.RawMessage(bodyBytes))
					}
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write(bodyBytes)
			case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/app-ns/secrets/"):
				name := strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/app-ns/secrets/")
				secrets.Store(name, json.RawMessage(bodyBytes))
				_, _ = w.Write(bodyBytes)
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/app-ns/secrets/"):
				name := strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/app-ns/secrets/")
				if raw, ok := secrets.Load(name); ok {
					_, _ = w.Write(raw.(json.RawMessage))
				} else {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
				}
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/app-ns/configmaps":
				record("create-configmap")
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write(bodyBytes)
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/app-ns/configmaps/"):
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"not found","reason":"NotFound","code":404}`))
			}
		}))
		defer k8sSrv.Close()

		restCfg := &rest.Config{Host: k8sSrv.URL}
		cs, err := kubernetes.NewForConfig(restCfg)
		if err != nil {
			t.Fatalf("NewForConfig failed: %v", err)
		}
		if K8s.ClientMap == nil {
			K8s.ClientMap = map[string]*kubernetes.Clientset{}
		}
		if K8s.RestConfigMap == nil {
			K8s.RestConfigMap = map[string]*rest.Config{}
		}
		prevCS, hasCS := K8s.ClientMap["default"]
		prevRC, hasRC := K8s.RestConfigMap["default"]
		K8s.ClientMap["default"] = cs
		K8s.RestConfigMap["default"] = restCfg
		defer func() {
			if hasCS {
				K8s.ClientMap["default"] = prevCS
			} else {
				delete(K8s.ClientMap, "default")
			}
			if hasRC {
				K8s.RestConfigMap["default"] = prevRC
			} else {
				delete(K8s.RestConfigMap, "default")
			}
		}()

		ch := &chart.Chart{
			Metadata: &chart.Metadata{APIVersion: "v2", Name: "demo", Version: "1.0.0", AppVersion: "1.0.0"},
			Templates: []*chart.File{
				{
					Name: "templates/cm.yaml",
					Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}-cfg\ndata:\n  ok: \"true\"\n"),
				},
			},
			Files: []*chart.File{
				{
					Name: "crds/demo-crd.yaml",
					Data: []byte("apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: demos.example.com\nspec:\n  group: example.com\n  names:\n    kind: Demo\n    plural: demos\n  scope: Namespaced\n"),
				},
			},
		}

		eng := NewMarketHelmEngine(newStubRegistryRepo(), nil, nil)
		rel, err := eng.InstallRelease(context.Background(), MarketDeployRequest{
			Cluster:     "default",
			Namespace:   "app-ns",
			ReleaseName: "demo-rel",
			UpgradeCRDs: upgradeCRDs,
			Principal:   &store.Principal{IsSuperAdmin: true, User: store.UserSummary{Username: "admin"}},
		}, ch, nil, nil)
		if err != nil {
			t.Fatalf("InstallRelease(upgradeCRDs=%v) failed: %v", upgradeCRDs, err)
		}
		if rel == nil || rel.Version != 1 {
			t.Fatalf("expected release rev 1, got %+v", rel)
		}
		return ssaPatchHits, crdPostHits, opOrder
	}

	ssaHits, postHits, order := runCase(true)
	if ssaHits != 1 || postHits != 0 {
		t.Fatalf("expected 1 SSA patch and 0 Helm CRD POST when UpgradeCRDs=true, got ssa=%d post=%d order=%v", ssaHits, postHits, order)
	}
	if len(order) < 2 || order[0] != "ssa-patch-crd" || order[1] != "create-configmap" {
		t.Fatalf("expected SSA CRD patch before template ConfigMap creation, got order=%v", order)
	}

	ssaOffHits, postOffHits, _ := runCase(false)
	if ssaOffHits != 0 || postOffHits != 1 {
		t.Fatalf("expected 0 SSA patch and 1 Helm CRD POST when UpgradeCRDs=false, got ssa=%d post=%d", ssaOffHits, postOffHits)
	}
}

func TestCheckHelmManifestOwnershipConflicts(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	mapper := newCRDTestMapper()
	gvrList := map[schema.GroupVersionResource]string{
		{Group: "", Version: "v1", Resource: "configmaps"}:                                            "ConfigMapList",
		{Group: "", Version: "v1", Resource: "serviceaccounts"}:                                       "ServiceAccountList",
		{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}:         "CustomResourceDefinitionList",
		{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}:                 "ClusterRoleList",
		{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations"}: "ValidatingWebhookConfigurationList",
	}

	// 1. 跨命名空间归属冲突（模拟 prometheus/opentelemetry-operator 冲突 vmks/opentelemetry-operator）
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrList,
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "rbac.authorization.k8s.io/v1",
			"kind":       "ClusterRole",
			"metadata": map[string]interface{}{
				"name":   "opentelemetry-operator-manager",
				"labels": map[string]interface{}{"app.kubernetes.io/managed-by": "Helm"},
				"annotations": map[string]interface{}{
					"meta.helm.sh/release-name":      "opentelemetry-operator",
					"meta.helm.sh/release-namespace": "prometheus",
				},
			},
		}},
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "admissionregistration.k8s.io/v1",
			"kind":       "ValidatingWebhookConfiguration",
			"metadata": map[string]interface{}{
				"name":   "opentelemetry-operator-validation",
				"labels": map[string]interface{}{"app.kubernetes.io/managed-by": "Helm"},
				"annotations": map[string]interface{}{
					"meta.helm.sh/release-name":      "opentelemetry-operator",
					"meta.helm.sh/release-namespace": "prometheus",
				},
			},
		}},
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "apiextensions.k8s.io/v1",
			"kind":       "CustomResourceDefinition",
			"metadata": map[string]interface{}{
				"name":   "chart-crds.example.com",
				"labels": map[string]interface{}{"app.kubernetes.io/managed-by": "Helm"},
				"annotations": map[string]interface{}{
					"meta.helm.sh/release-name":      "legacy-rel",
					"meta.helm.sh/release-namespace": "prometheus",
				},
			},
		}},
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata": map[string]interface{}{
				"name":      "hook-cm",
				"namespace": "vmks",
				"annotations": map[string]interface{}{
					"meta.helm.sh/release-name":      "other-rel",
					"meta.helm.sh/release-namespace": "prometheus",
				},
			},
		}},
	)
	chWithCRD := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "otel", Version: "1.0.0"},
		Files: []*chart.File{
			{
				Name: "crds/chart-crd.yaml",
				Data: []byte("apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: chart-crds.example.com\n"),
			},
		},
	}
	manifest := `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: chart-crds.example.com
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: opentelemetry-operator-manager
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: opentelemetry-operator-validation
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: hook-cm
  annotations:
    helm.sh/hook: post-install
`
	// 目标命名空间 vmks 不存在时快路径跳过 namespaced 查询，仍命中集群级冲突，且排除 crds/ 与 helm.sh/hook
	kubeNoVMKS := k8sfake.NewSimpleClientset()
	chk, matches := checkHelmManifestOwnershipConflicts(ctx, kubeNoVMKS, dyn, mapper, "install", "vmks", "opentelemetry-operator", manifest, chWithCRD)
	if chk == nil || chk.Name != "helm_ownership_conflict" || chk.Status != "fail" {
		t.Fatalf("expected helm_ownership_conflict fail check, got %+v", chk)
	}
	if strings.Contains(chk.Message, "chart-crds.example.com") || strings.Contains(chk.Message, "hook-cm") {
		t.Fatalf("must exclude chart CRDObjects and helm hooks, got %q", chk.Message)
	}
	if len(matches) != 1 || matches[0].Namespace != "prometheus" || matches[0].AllowGuidedCleanup || len(matches[0].ExistingReleases) != 1 || matches[0].ExistingReleases[0] != "opentelemetry-operator" {
		t.Fatalf("unexpected conflict matches: %+v", matches)
	}

	// 2. 同 Release 归属放行
	dynSame := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrList,
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata": map[string]interface{}{
				"name":      "app-cm",
				"namespace": "vmks",
				"labels":    map[string]interface{}{"app.kubernetes.io/managed-by": "Helm"},
				"annotations": map[string]interface{}{
					"meta.helm.sh/release-name":      "app-rel",
					"meta.helm.sh/release-namespace": "vmks",
				},
			},
		}},
	)
	kubeWithVMKS := k8sfake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vmks"}})
	sameManifest := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app-cm\n"
	if chk, matches := checkHelmManifestOwnershipConflicts(ctx, kubeWithVMKS, dynSame, mapper, "install", "vmks", "app-rel", sameManifest, nil); chk != nil || len(matches) != 0 {
		t.Fatalf("expected same release ownership allowed, got chk=%+v matches=%+v", chk, matches)
	}

	// 3. 无归属既有资源：install 拦截，upgrade_chart 放行
	dynUnowned := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrList,
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata":   map[string]interface{}{"name": "legacy-cm", "namespace": "vmks"},
		}},
	)
	unownedManifest := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: legacy-cm\n"
	if chk, matches := checkHelmManifestOwnershipConflicts(ctx, kubeWithVMKS, dynUnowned, mapper, "install", "vmks", "app-rel", unownedManifest, nil); chk == nil || len(matches) != 0 {
		t.Fatalf("expected install blocked for unowned existing resource without helm matches, got chk=%+v matches=%+v", chk, matches)
	}
	if chk, matches := checkHelmManifestOwnershipConflicts(ctx, kubeWithVMKS, dynUnowned, mapper, "upgrade_chart", "vmks", "app-rel", unownedManifest, nil); chk != nil || len(matches) != 0 {
		t.Fatalf("expected upgrade_chart not false-positive on unowned resource, got chk=%+v matches=%+v", chk, matches)
	}

	// 4. 同 (targetNS, releaseName) 但缺少 app.kubernetes.io/managed-by=Helm 标签：install 拦截且不生成自冲突 matches，upgrade_chart 放行
	dynMissingLabel := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrList,
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata": map[string]interface{}{
				"name":      "app-cm",
				"namespace": "vmks",
				"annotations": map[string]interface{}{
					"meta.helm.sh/release-name":      "app-rel",
					"meta.helm.sh/release-namespace": "vmks",
				},
			},
		}},
	)
	if chk, matches := checkHelmManifestOwnershipConflicts(ctx, kubeWithVMKS, dynMissingLabel, mapper, "install", "vmks", "app-rel", sameManifest, nil); chk == nil || len(matches) != 0 {
		t.Fatalf("expected install blocked without self-conflict match when managed-by=Helm is missing, got chk=%+v matches=%+v", chk, matches)
	}
	if chk, matches := checkHelmManifestOwnershipConflicts(ctx, kubeWithVMKS, dynMissingLabel, mapper, "upgrade_chart", "vmks", "app-rel", sameManifest, nil); chk != nil || len(matches) != 0 {
		t.Fatalf("expected upgrade_chart allowed for same (ns, release) even without managed-by=Helm, got chk=%+v matches=%+v", chk, matches)
	}

	// 5. kind: List 清单展开检测归属冲突
	listManifest := `apiVersion: v1
kind: List
items:
  - apiVersion: rbac.authorization.k8s.io/v1
    kind: ClusterRole
    metadata:
      name: opentelemetry-operator-manager
`
	if chk, matches := checkHelmManifestOwnershipConflicts(ctx, kubeWithVMKS, dyn, mapper, "install", "vmks", "opentelemetry-operator", listManifest, nil); chk == nil || len(matches) != 1 || matches[0].Namespace != "prometheus" {
		t.Fatalf("expected kind: List expansion to detect ClusterRole ownership conflict, got chk=%+v matches=%+v", chk, matches)
	}

	// 6. upgrade_chart 模式下跨 Release 冲突仍必须拦截
	if chk, matches := checkHelmManifestOwnershipConflicts(ctx, kubeWithVMKS, dyn, mapper, "upgrade_chart", "vmks", "opentelemetry-operator", manifest, chWithCRD); chk == nil || len(matches) != 1 || matches[0].Namespace != "prometheus" {
		t.Fatalf("expected upgrade_chart mode to still catch cross-release conflict, got chk=%+v matches=%+v", chk, matches)
	}
}

func TestBuildStaleCRDPreflightCheck(t *testing.T) {
	diffsWithUpdate := []MarketCrdDiff{
		{Name: "vmclusters.operator.victoriametrics.com", Action: "update"},
		{Name: "vmagents.operator.victoriametrics.com", Action: "unchanged"},
	}
	chk := buildStaleCRDPreflightCheck(diffsWithUpdate, false)
	if chk == nil || chk.Name != "crd_upgrade_needed" || chk.Status != "warn" || !strings.Contains(chk.Message, "vmclusters.operator.victoriametrics.com") {
		t.Fatalf("expected crd_upgrade_needed warn, got %+v", chk)
	}
	if got := buildStaleCRDPreflightCheck(diffsWithUpdate, true); got != nil {
		t.Fatalf("expected nil when upgradeCRDs=true, got %+v", got)
	}
	if got := buildStaleCRDPreflightCheck([]MarketCrdDiff{
		{Name: "new.example.com", Action: "create"},
		{Name: "same.example.com", Action: "unchanged"},
	}, false); got != nil {
		t.Fatalf("expected nil when only create/unchanged CRDs exist, got %+v", got)
	}
}

func TestMarketStack_PreviewAndDeployCatchOwnershipConflictAndStaleCRD(t *testing.T) {
	ctx := context.Background()
	ociSrv := httptest.NewServer(registry.New())
	defer ociSrv.Close()
	ou, _ := url.Parse(ociSrv.URL)

	dir := t.TempDir()
	cmImgTar := filepath.Join(dir, "cert-manager-amd64.tar")
	writeTestImageTar(t, cmImgTar, "harbor.example.com/middle/cert-manager:v1.18.6", "amd64")
	cmImgBytes, _ := os.ReadFile(cmImgTar)

	makeBundle := func(appSlug, conflictsYAML string) string {
		bundleYAML := `schema_version: "2.0"
kind: stack
runtime_type: k8s
metadata:
  app_slug: ` + appSlug + `
  display_name: "Conflict Stack"
  version: "1.0.0"
  app_version: "1.0.0"
  default_namespace: vmks
preflight:
  requires_cluster_admin: true
` + conflictsYAML + `images:
  source_registries: ["harbor.example.com"]
  archives:
    - file: "images/cert-manager-amd64.tar"
      arch: amd64
      steps: ["cert-manager"]
steps:
  - id: cert-manager
    type: helm
    release_name: cert-manager
    chart_path: cert-manager
    namespace: "${release.namespace}"
  - id: vmks
    type: helm
    depends_on: ["cert-manager"]
    release_name: vmks
    chart_path: vmks
    namespace: "${release.namespace}"
  - id: opentelemetry-operator
    type: helm
    depends_on: ["vmks"]
    release_name: opentelemetry-operator
    chart_path: opentelemetry-operator
    namespace: "${release.namespace}"
`
		entries := []tarEntrySpec{
			{name: "stack/bundle.yaml", body: bundleYAML},
			{name: "stack/images/cert-manager-amd64.tar", body: string(cmImgBytes)},
			{name: "stack/cert-manager/Chart.yaml", body: "apiVersion: v2\nname: cert-manager\nversion: 1.0.0\nappVersion: 1.0.0\n"},
			{name: "stack/cert-manager/values.yaml", body: "{}\n"},
			{name: "stack/cert-manager/templates/cm.yaml", body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cert-manager-cfg\ndata:\n  img: harbor.example.com/middle/cert-manager:v1.18.6\n"},
			{name: "stack/vmks/Chart.yaml", body: "apiVersion: v2\nname: vmks\nversion: 0.77.0\nappVersion: v1.142.0\n"},
			{name: "stack/vmks/values.yaml", body: "{}\n"},
			{name: "stack/vmks/templates/cm.yaml", body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: vmks-cfg\n"},
			{name: "stack/vmks/crds/vmcluster.yaml", body: "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: vmclusters.operator.victoriametrics.com\nspec:\n  group: operator.victoriametrics.com\n  scope: Namespaced\n  names:\n    kind: VMCluster\n    plural: vmclusters\n"},
			{name: "stack/opentelemetry-operator/Chart.yaml", body: "apiVersion: v2\nname: opentelemetry-operator\nversion: 0.83.0\nappVersion: 0.120.0\n"},
			{name: "stack/opentelemetry-operator/values.yaml", body: "{}\n"},
			{name: "stack/opentelemetry-operator/templates/cr.yaml", body: "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: opentelemetry-operator-manager\nrules: []\n"},
		}
		out := filepath.Join(dir, "bundle-"+strings.ReplaceAll(fmt.Sprintf("%d", len(conflictsYAML)), " ", "")+".tar.gz")
		writeTestTarGZ(t, out, entries)
		return out
	}

	repo := newMemMarketRepo()
	fakeS3 := newFakeMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(fakeS3, config.DefaultMarketS3Bucket)
	regSvc := NewMarketRegistryService(repo, s3)
	regSvc.allowLoopbackForTest = true
	if _, err := regSvc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "default", RegistryType: "zot", PushEndpoint: "127.0.0.1:" + ou.Port(),
		PullRegistry: "127.0.0.1:" + ou.Port(), InsecureHTTP: true, ProjectPrefix: "kubernetes",
	}); err != nil {
		t.Fatal(err)
	}
	svc := NewMarketServiceWithDeps(repo, s3, regSvc, nil)

	kubeClient := k8sfake.NewSimpleClientset(
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "openebs-hostpath"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.1"}}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vmks"}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "sh.helm.release.v1.opentelemetry-operator.v1",
				Namespace: "prometheus",
				Labels:    map[string]string{"owner": "helm", "name": "opentelemetry-operator", "status": "deployed"},
			},
			Type: corev1.SecretType("helm.sh/release.v1"),
		},
	)
	execStub := newFakeStackExec(kubeClient)
	execStub.mapper.(*meta.DefaultRESTMapper).Add(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}, meta.RESTScopeRoot)
	execStub.mapper.(*meta.DefaultRESTMapper).Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}, meta.RESTScopeRoot)
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	execStub.dynClient = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		crdResourceGVR: "CustomResourceDefinitionList",
		{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}: "ClusterRoleList",
	},
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "apiextensions.k8s.io/v1",
			"kind":       "CustomResourceDefinition",
			"metadata":   map[string]interface{}{"name": "vmclusters.operator.victoriametrics.com"},
			"spec":       map[string]interface{}{"group": "operator.victoriametrics.com", "scope": "Cluster"},
		}},
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "rbac.authorization.k8s.io/v1",
			"kind":       "ClusterRole",
			"metadata": map[string]interface{}{
				"name":   "opentelemetry-operator-manager",
				"labels": map[string]interface{}{"app.kubernetes.io/managed-by": "Helm"},
				"annotations": map[string]interface{}{
					"meta.helm.sh/release-name":      "opentelemetry-operator",
					"meta.helm.sh/release-namespace": "prometheus",
				},
			},
		}},
	)
	prevExec := stackExecOverride
	stackExecOverride = execStub
	t.Cleanup(func() { stackExecOverride = prevExec })

	sa := &store.Principal{IsSuperAdmin: true, User: store.UserSummary{Username: "admin"}}

	// A. 未声明白名单：PreviewStack 返回 Blocked=true + helm_ownership_conflict + AllowGuidedCleanup=false + crd_upgrade_needed；
	//    StartStackDeploy 在 Step 1 之前快失败
	undeclaredPath := makeBundle("conflict-stack-undeclared", "")
	upA, err := svc.ProcessUploadedArchive(ctx, undeclaredPath, "undeclared.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	detailA, err := svc.GetAppDetail(ctx, upA.AppID)
	if err != nil {
		t.Fatal(err)
	}
	chartsA := detailA["charts"].([]MarketChartVersionView)
	cvIDA := chartsA[0].ID
	prevA, err := svc.PreviewStack(ctx, MarketStackPreviewRequest{
		Cluster: "default", Namespace: "vmks", InstanceName: "vmks-stack", AppID: upA.AppID, ChartVersionID: cvIDA,
	}, sa)
	if err != nil {
		t.Fatalf("PreviewStack failed: %v", err)
	}
	if !prevA.Blocked {
		t.Fatalf("expected PreviewStack Blocked=true")
	}
	var hasOwnFail bool
	for _, chk := range prevA.PreflightChecks {
		if chk.Name == "opentelemetry-operator:helm_ownership_conflict" && chk.Status == "fail" {
			hasOwnFail = true
		}
	}
	if !hasOwnFail {
		t.Fatalf("expected opentelemetry-operator:helm_ownership_conflict fail check, got %+v", prevA.PreflightChecks)
	}
	if len(prevA.Conflicts) != 1 || prevA.Conflicts[0].Type != "helm_ownership" || prevA.Conflicts[0].AllowGuidedCleanup {
		t.Fatalf("expected single discovered conflict with AllowGuidedCleanup=false, got %+v", prevA.Conflicts)
	}
	var hasStaleWarn bool
	for _, st := range prevA.Steps {
		if st.StepID == "vmks" {
			for _, w := range st.Warnings {
				if strings.Contains(w, "vmclusters.operator.victoriametrics.com") {
					hasStaleWarn = true
				}
			}
		}
	}
	if !hasStaleWarn {
		t.Fatalf("expected vmks step stale CRD warning, got steps=%+v", prevA.Steps)
	}

	instView, err := svc.StartStackDeploy(ctx, MarketStackDeployRequest{
		Cluster: "default", Namespace: "vmks", InstanceName: "vmks-stack", AppID: upA.AppID, ChartVersionID: cvIDA,
	}, sa, "u1", "admin")
	if err != nil {
		t.Fatalf("StartStackDeploy failed: %v", err)
	}
	finalView := waitStackTerminalStatus(t, svc, instView.ID, sa, 5*time.Second)
	if finalView.Status != "failed" || !strings.Contains(finalView.LastError, "opentelemetry-operator") {
		t.Fatalf("expected fast failure before Step 1 mentioning opentelemetry-operator, got %+v", finalView)
	}
	execStub.mu.Lock()
	cmCalls := execStub.installCalls["cert-manager"]
	execStub.mu.Unlock()
	if cmCalls != 0 {
		t.Fatalf("expected cert-manager installCalls == 0 on fast precheck failure, got %d", cmCalls)
	}

	// B. 已在 bundle.yaml 声明该冲突时保留 AllowGuidedCleanup=true 且不重复生成冲突卡
	declaredPath := makeBundle("conflict-stack-declared", `  conflicts:
    - type: helm_release
      namespace: prometheus
      release_names: ["opentelemetry-operator"]
      action: block
      allow_guided_cleanup: true
      message: "old stack"
`)
	upB, err := svc.ProcessUploadedArchive(ctx, declaredPath, "declared.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	detailB, err := svc.GetAppDetail(ctx, upB.AppID)
	if err != nil {
		t.Fatal(err)
	}
	chartsB := detailB["charts"].([]MarketChartVersionView)
	cvIDB := chartsB[0].ID
	prevB, err := svc.PreviewStack(ctx, MarketStackPreviewRequest{
		Cluster: "default", Namespace: "vmks", InstanceName: "vmks-stack-2", AppID: upB.AppID, ChartVersionID: cvIDB,
	}, sa)
	if err != nil {
		t.Fatalf("PreviewStack (declared) failed: %v", err)
	}
	if len(prevB.Conflicts) != 1 || !prevB.Conflicts[0].AllowGuidedCleanup || prevB.Conflicts[0].Type != "helm_release" {
		t.Fatalf("expected single declared conflict with AllowGuidedCleanup=true without duplicate, got %+v", prevB.Conflicts)
	}
}

func TestUpgradeChartAndPreviewRelease_CRDSSAAOwnershipAndStaleCRD(t *testing.T) {
	ctx := context.Background()
	var secrets sync.Map
	var cmBody atomic.Value
	var conflictCleared atomic.Bool
	var ssaPatchHits atomic.Int32
	var cfgUpdateHits atomic.Int32

	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		bodyBytes, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/version":
			_, _ = w.Write([]byte(`{"major":"1","minor":"30","gitVersion":"v1.30.0","platform":"linux/amd64"}`))
		case r.URL.Path == "/openapi/v2":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/openapi/v3":
			_, _ = w.Write([]byte(`{"paths":{}}`))
		case r.URL.Path == "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
		case r.URL.Path == "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"apiextensions.k8s.io","versions":[{"groupVersion":"apiextensions.k8s.io/v1","version":"v1"}],"preferredVersion":{"groupVersion":"apiextensions.k8s.io/v1","version":"v1"}}]}`))
		case r.URL.Path == "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"configmaps","namespaced":true,"kind":"ConfigMap","verbs":["get","list","create","update","patch","delete"]},{"name":"secrets","namespaced":true,"kind":"Secret","verbs":["get","list","create","update","patch","delete"]},{"name":"namespaces","namespaced":false,"kind":"Namespace","verbs":["get","list","create"]}]}`))
		case r.URL.Path == "/apis/apiextensions.k8s.io/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"apiextensions.k8s.io/v1","resources":[{"name":"customresourcedefinitions","namespaced":false,"kind":"CustomResourceDefinition","verbs":["get","list","create","update","patch","delete"]}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/app-ns":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"app-ns"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(bodyBytes)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/demos.example.com":
			_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"demos.example.com"},"spec":{"group":"example.com","scope":"Namespaced","names":{"kind":"Demo","plural":"demos-old"}},"status":{"conditions":[{"type":"Established","status":"True"}]}}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/demos.example.com":
			ssaPatchHits.Add(1)
			_, _ = w.Write([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"demos.example.com"},"status":{"conditions":[{"type":"Established","status":"True"}]}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/app-ns/secrets":
			var items []json.RawMessage
			secrets.Range(func(_, v interface{}) bool {
				items = append(items, v.(json.RawMessage))
				return true
			})
			b, _ := json.Marshal(map[string]interface{}{"apiVersion": "v1", "kind": "SecretList", "items": items})
			_, _ = w.Write(b)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/app-ns/secrets":
			var obj map[string]interface{}
			_ = json.Unmarshal(bodyBytes, &obj)
			if metaMap, ok := obj["metadata"].(map[string]interface{}); ok {
				if name, _ := metaMap["name"].(string); name != "" {
					secrets.Store(name, json.RawMessage(bodyBytes))
				}
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(bodyBytes)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/app-ns/secrets/"):
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/app-ns/secrets/")
			secrets.Store(name, json.RawMessage(bodyBytes))
			_, _ = w.Write(bodyBytes)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/app-ns/secrets/"):
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/app-ns/secrets/")
			if raw, ok := secrets.Load(name); ok {
				_, _ = w.Write(raw.(json.RawMessage))
			} else {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"not found","reason":"NotFound","code":404}`))
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/app-ns/configmaps":
			cmBody.Store(json.RawMessage(bodyBytes))
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(bodyBytes)
		case (r.Method == http.MethodPut || r.Method == http.MethodPatch) && r.URL.Path == "/api/v1/namespaces/app-ns/configmaps/demo-rel-cfg":
			cfgUpdateHits.Add(1)
			if r.Method == http.MethodPut {
				cmBody.Store(json.RawMessage(bodyBytes))
				_, _ = w.Write(bodyBytes)
			} else if raw, ok := cmBody.Load().(json.RawMessage); ok {
				_, _ = w.Write(raw)
			} else {
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"demo-rel-cfg","namespace":"app-ns"}}`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/app-ns/configmaps/demo-rel-cfg":
			if raw, ok := cmBody.Load().(json.RawMessage); ok {
				_, _ = w.Write(raw)
			} else if !conflictCleared.Load() {
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"demo-rel-cfg","namespace":"app-ns","labels":{"app.kubernetes.io/managed-by":"Helm"},"annotations":{"meta.helm.sh/release-name":"other-rel","meta.helm.sh/release-namespace":"other-ns"}}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"not found","reason":"NotFound","code":404}`))
			}
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/app-ns/configmaps/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"not found","reason":"NotFound","code":404}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"not found","reason":"NotFound","code":404}`))
		}
	}))
	defer k8sSrv.Close()

	restCfg := &rest.Config{Host: k8sSrv.URL}
	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		t.Fatal(err)
	}
	if K8s.ClientMap == nil {
		K8s.ClientMap = map[string]*kubernetes.Clientset{}
	}
	if K8s.RestConfigMap == nil {
		K8s.RestConfigMap = map[string]*rest.Config{}
	}
	prevCS, hasCS := K8s.ClientMap["default"]
	prevRC, hasRC := K8s.RestConfigMap["default"]
	K8s.ClientMap["default"] = cs
	K8s.RestConfigMap["default"] = restCfg
	t.Cleanup(func() {
		if hasCS {
			K8s.ClientMap["default"] = prevCS
		} else {
			delete(K8s.ClientMap, "default")
		}
		if hasRC {
			K8s.RestConfigMap["default"] = prevRC
		} else {
			delete(K8s.RestConfigMap, "default")
		}
	})

	ch := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "demo", Version: "1.0.0", AppVersion: "1.0.0"},
		Templates: []*chart.File{
			{Name: "templates/cm.yaml", Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}-cfg\ndata:\n  ver: \"{{ .Chart.Version }}\"\n")},
		},
		Files: []*chart.File{
			{Name: "crds/demo-crd.yaml", Data: []byte("apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: demos.example.com\nspec:\n  group: example.com\n  scope: Namespaced\n  names:\n    kind: Demo\n    plural: demos\n")},
		},
	}
	eng := NewMarketHelmEngine(newStubRegistryRepo(), nil, nil)
	sa := &store.Principal{IsSuperAdmin: true, User: store.UserSummary{Username: "admin"}}

	// 1. PreviewRelease 验证同时检出 helm_ownership_conflict (fail) 与 crd_upgrade_needed (warn)
	prevOff, err := eng.PreviewRelease(ctx, MarketPreviewRequest{
		Mode: "install", Cluster: "default", Namespace: "app-ns", ReleaseName: "demo-rel", UpgradeCRDs: false, Principal: sa,
	}, ch, nil)
	if err != nil {
		t.Fatalf("PreviewRelease(upgrade_crds=false) failed: %v", err)
	}
	checksMap := map[string]MarketPreflightCheck{}
	for _, c := range prevOff.PreflightChecks {
		checksMap[c.Name] = c
	}
	if checksMap["helm_ownership_conflict"].Status != "fail" || !strings.Contains(checksMap["helm_ownership_conflict"].Message, "other-ns/other-rel") {
		t.Fatalf("expected PreviewRelease helm_ownership_conflict fail, got %+v", prevOff.PreflightChecks)
	}
	if checksMap["crd_upgrade_needed"].Status != "warn" || !strings.Contains(checksMap["crd_upgrade_needed"].Message, "demos.example.com") {
		t.Fatalf("expected PreviewRelease crd_upgrade_needed warn, got %+v", prevOff.PreflightChecks)
	}
	prevOn, err := eng.PreviewRelease(ctx, MarketPreviewRequest{
		Mode: "install", Cluster: "default", Namespace: "app-ns", ReleaseName: "demo-rel", UpgradeCRDs: true, Principal: sa,
	}, ch, nil)
	if err != nil {
		t.Fatalf("PreviewRelease(upgrade_crds=true) failed: %v", err)
	}
	for _, c := range prevOn.PreflightChecks {
		if c.Name == "crd_upgrade_needed" {
			t.Fatalf("did not expect crd_upgrade_needed when UpgradeCRDs=true, got %+v", prevOn.PreflightChecks)
		}
	}

	// 2. 清理冲突后执行 InstallRelease + UpgradeChart(UpgradeCRDs=true) 验证 SSA CRD 应用、刷新 cfg 与 Rev 2 升级
	conflictCleared.Store(true)
	if _, err := eng.InstallRelease(ctx, MarketDeployRequest{
		Cluster: "default", Namespace: "app-ns", ReleaseName: "demo-rel", UpgradeCRDs: true, Principal: sa,
	}, ch, nil, nil); err != nil {
		t.Fatalf("InstallRelease failed: %v", err)
	}
	chV2 := &chart.Chart{
		Metadata:  &chart.Metadata{APIVersion: "v2", Name: "demo", Version: "1.1.0", AppVersion: "1.1.0"},
		Templates: ch.Templates,
		Files:     ch.Files,
	}
	var upgLogs []string
	rel2, err := eng.UpgradeChart(ctx, MarketDeployRequest{
		Cluster: "default", Namespace: "app-ns", ReleaseName: "demo-rel", UpgradeCRDs: true, Principal: sa,
	}, chV2, nil, func(s string) { upgLogs = append(upgLogs, s) })
	if err != nil {
		t.Fatalf("UpgradeChart failed: %v", err)
	}
	if rel2 == nil || rel2.Version != 2 || ssaPatchHits.Load() != 2 || cfgUpdateHits.Load() != 1 {
		t.Fatalf("expected rev=2 ssa=2 cfgUpdate=1, got rel=%+v ssa=%d cfgUpd=%d", rel2, ssaPatchHits.Load(), cfgUpdateHits.Load())
	}
	if strings.Contains(strings.Join(upgLogs, "\n"), "刷新 Helm 客户端缓存失败") {
		t.Fatalf("unexpected cfg refresh warning in logs: %v", upgLogs)
	}
}

func TestMarketStack_PrecheckDoesNotBlockMissingCRDTemplateDryRun(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	bundleYAML := `schema_version: "2.0"
kind: stack
runtime_type: k8s
metadata:
  app_slug: dep-crd-stack
  display_name: "Dependent CRD Stack"
  version: "1.0.0"
  app_version: "1.0.0"
  default_namespace: vmks
steps:
  - id: crds-step
    type: helm
    release_name: crds-step
    chart_path: crds-step
    namespace: "${release.namespace}"
  - id: dependent-step
    type: helm
    depends_on: ["crds-step"]
    release_name: dependent-step
    chart_path: dependent-step
    namespace: "${release.namespace}"
`
	entries := []tarEntrySpec{
		{name: "stack/bundle.yaml", body: bundleYAML},
		{name: "stack/crds-step/Chart.yaml", body: "apiVersion: v2\nname: crds-step\nversion: 1.0.0\nappVersion: 1.0.0\n"},
		{name: "stack/crds-step/values.yaml", body: "{}\n"},
		{name: "stack/crds-step/templates/cm.yaml", body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: crds-step-cm\n"},
		{name: "stack/dependent-step/Chart.yaml", body: "apiVersion: v2\nname: dependent-step\nversion: 1.0.0\nappVersion: 1.0.0\n"},
		{name: "stack/dependent-step/values.yaml", body: "{}\n"},
		{name: "stack/dependent-step/templates/require-crd.yaml", body: "{{- if not (.Capabilities.APIVersions.Has \"missing.example.com/v1\") }}\n{{- fail \"missing prerequisite CRD\" }}\n{{- end }}\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: dep-cm\n"},
	}
	bundlePath := filepath.Join(dir, "dep-crd.tar.gz")
	writeTestTarGZ(t, bundlePath, entries)

	repo := newMemMarketRepo()
	s3 := NewMarketS3ServiceWithClient(newFakeMarketS3Client(), config.DefaultMarketS3Bucket)
	svc := NewMarketServiceWithDeps(repo, s3, NewMarketRegistryService(repo, s3), nil)
	up, err := svc.ProcessUploadedArchive(ctx, bundlePath, "dep-crd.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	detail, err := svc.GetAppDetail(ctx, up.AppID)
	if err != nil {
		t.Fatal(err)
	}
	cvID := detail["charts"].([]MarketChartVersionView)[0].ID

	kubeClient := k8sfake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vmks"}})
	execStub := newFakeStackExec(kubeClient)
	prevExec := stackExecOverride
	stackExecOverride = execStub
	t.Cleanup(func() { stackExecOverride = prevExec })

	sa := &store.Principal{IsSuperAdmin: true, User: store.UserSummary{Username: "admin"}}
	instView, err := svc.StartStackDeploy(ctx, MarketStackDeployRequest{
		Cluster: "default", Namespace: "vmks", InstanceName: "dep-stack", AppID: up.AppID, ChartVersionID: cvID,
	}, sa, "u1", "admin")
	if err != nil {
		t.Fatalf("StartStackDeploy failed: %v", err)
	}
	finalView := waitStackTerminalStatus(t, svc, instView.ID, sa, 5*time.Second)
	if finalView.Status != "deployed" {
		t.Fatalf("expected stack deployed when downstream step dry-run fails only due to missing prerequisite CRD, got %+v", finalView)
	}
	execStub.mu.Lock()
	c1, c2 := execStub.installCalls["crds-step"], execStub.installCalls["dependent-step"]
	execStub.mu.Unlock()
	if c1 != 1 || c2 != 1 {
		t.Fatalf("expected both steps installed (1,1), got (%d,%d)", c1, c2)
	}
}
