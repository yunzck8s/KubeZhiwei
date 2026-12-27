package service

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestValidateHelmChartAndManifest_C2SecurityGuards(t *testing.T) {
	ctx := context.Background()

	// Setup mock cluster where "existing-ns" exists and "missing-ns" returns 404.
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
		case r.URL.Path == "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"custom.io","versions":[{"groupVersion":"custom.io/v1","version":"v1"}],"preferredVersion":{"groupVersion":"custom.io/v1","version":"v1"}},{"name":"storage.k8s.io","versions":[{"groupVersion":"storage.k8s.io/v1","version":"v1"}],"preferredVersion":{"groupVersion":"storage.k8s.io/v1","version":"v1"}}]}`))
		case r.URL.Path == "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"configmaps","namespaced":true,"kind":"ConfigMap","verbs":["get"]},{"name":"namespaces","namespaced":false,"kind":"Namespace","verbs":["get"]}]}`))
		case r.URL.Path == "/apis/storage.k8s.io/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"storage.k8s.io/v1","resources":[{"name":"storageclasses","namespaced":false,"kind":"StorageClass","verbs":["get"]}]}`))
		case r.URL.Path == "/apis/custom.io/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"custom.io/v1","resources":[{"name":"clusterquotas","namespaced":false,"kind":"ClusterQuota","verbs":["get"]}]}`))
		case r.URL.Path == "/api/v1/namespaces/existing-ns":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"existing-ns"}}`))
		case r.URL.Path == "/api/v1/namespaces/missing-ns":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer k8sSrv.Close()

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatalf("NewForConfig failed: %v", err)
	}
	origClients, origRest := K8s.ClientMap, K8s.RestConfigMap
	K8s.ClientMap = map[string]*kubernetes.Clientset{"default": cs}
	K8s.RestConfigMap = map[string]*rest.Config{"default": {Host: k8sSrv.URL}}
	K8s.SetDefaultClusterForTest("default")
	t.Cleanup(func() {
		K8s.ClientMap = origClients
		K8s.RestConfigMap = origRest
		K8s.SetDefaultClusterForTest("")
	})

	helmWriter := makeServiceTestPrincipal("u-dev", "dev", false, map[string]*store.ClusterGrant{
		"default": {
			NamespacePermissions: map[string][]string{
				"existing-ns": {"helm.write"},
				"missing-ns":  {"helm.write"},
			},
		},
	})
	crdWriter := makeServiceTestPrincipal("u-crd", "crd-ops", false, map[string]*store.ClusterGrant{
		"default": {
			ClusterPermissions: []string{"cluster.crd.write"},
			NamespacePermissions: map[string][]string{
				"existing-ns": {"helm.write"},
			},
		},
	})
	nsWriter := makeServiceTestPrincipal("u-ns", "ns-ops", false, map[string]*store.ClusterGrant{
		"default": {
			ClusterPermissions: []string{"cluster.namespace.write"},
			NamespacePermissions: map[string][]string{
				"missing-ns": {"helm.write"},
			},
		},
	})
	superAdmin := makeServiceTestPrincipal("u-sa", "root", true, nil)

	safeCM := `apiVersion: v1
kind: ConfigMap
metadata:
  name: app-cm
  namespace: existing-ns
data:
  k: v
`
	// 1. Fail closed on nil principal
	if err := validateHelmChartAndManifest(ctx, "default", nil, "existing-ns", nil, safeCM, false); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden on nil principal, got %v", err)
	}

	// 2. Reject missing helm.write
	if err := validateHelmChartAndManifest(ctx, "default", helmWriter, "other-ns", nil, safeCM, false); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden when lacking helm.write, got %v", err)
	}

	// 3. Block ALL forbidden GVKs for non-super-admin (including crdWriter)
	forbiddenDocs := []string{
		"apiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata:\n  name: r1\n  namespace: existing-ns\n",
		"apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: cr1\n",
		"apiVersion: admissionregistration.k8s.io/v1\nkind: MutatingWebhookConfiguration\nmetadata:\n  name: mw1\n",
		"apiVersion: authentication.k8s.io/v1\nkind: TokenReview\nmetadata:\n  name: tr1\n",
		"apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: x.example.com\n",
		"apiVersion: v1\nkind: Node\nmetadata:\n  name: n1\n",
	}
	for _, doc := range forbiddenDocs {
		if err := validateHelmChartAndManifest(ctx, "default", crdWriter, "existing-ns", nil, doc, false); !errors.Is(err, ErrMarketForbidden) {
			t.Fatalf("expected ErrMarketForbidden for forbidden GVK %s, got %v", doc, err)
		}
		if err := validateHelmChartAndManifest(ctx, "default", superAdmin, "existing-ns", nil, doc, false); err != nil {
			t.Fatalf("superAdmin should be allowed for %s, got %v", doc, err)
		}
	}

	// 4. Cluster-scoped resource (StorageClass / RESTMapper custom CRD) requires cluster.crd.write
	scYAML := "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata:\n  name: fast-sc\n"
	if err := validateHelmChartAndManifest(ctx, "default", helmWriter, "existing-ns", nil, scYAML, false); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for StorageClass without cluster.crd.write, got %v", err)
	}
	if err := validateHelmChartAndManifest(ctx, "default", crdWriter, "existing-ns", nil, scYAML, false); err != nil {
		t.Fatalf("expected crdWriter to pass StorageClass check, got %v", err)
	}
	customClusterYAML := "apiVersion: custom.io/v1\nkind: ClusterQuota\nmetadata:\n  name: q1\n"
	if err := validateHelmChartAndManifest(ctx, "default", helmWriter, "existing-ns", nil, customClusterYAML, false); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for RESTMapper cluster-scoped CRD without cluster.crd.write, got %v", err)
	}
	if err := validateHelmChartAndManifest(ctx, "default", crdWriter, "existing-ns", nil, customClusterYAML, false); err != nil {
		t.Fatalf("expected crdWriter to pass RESTMapper cluster-scoped CRD, got %v", err)
	}

	// 5. Cross-namespace manifest rejected even if caller has helm.write on targetNS
	crossNS := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: leak\n  namespace: kube-system\n"
	if err := validateHelmChartAndManifest(ctx, "default", crdWriter, "existing-ns", nil, crossNS, false); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for cross-namespace manifest, got %v", err)
	}
	implicitNS := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ok-implicit\n"
	if err := validateHelmChartAndManifest(ctx, "default", helmWriter, "existing-ns", nil, implicitNS, false); err != nil {
		t.Fatalf("expected empty metadata.namespace to default to targetNS, got %v", err)
	}

	// 6. ch.CRDObjects() gated on cluster.crd.write & forbids non-CRD smuggling
	crdChart := buildTestChartForEngine(false, true)
	if err := validateHelmChartAndManifest(ctx, "default", helmWriter, "existing-ns", crdChart, safeCM, false); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for ch.CRDObjects() without cluster.crd.write, got %v", err)
	}
	if err := validateHelmChartAndManifest(ctx, "default", crdWriter, "existing-ns", crdChart, safeCM, false); err != nil {
		t.Fatalf("expected crdWriter to pass valid ch.CRDObjects(), got %v", err)
	}
	smuggledChart := &chart.Chart{
		Metadata: &chart.Metadata{Name: "evil", Version: "1.0.0"},
		Files: []*chart.File{{
			Name: "crds/evil.yaml",
			Data: []byte("apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: evil-cr\n"),
		}},
	}
	if err := validateHelmChartAndManifest(ctx, "default", crdWriter, "existing-ns", smuggledChart, safeCM, false); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden when crds/ smuggles ClusterRole, got %v", err)
	}

	// 7. UpgradeCRDs flag requires cluster.crd.write
	if err := validateHelmChartAndManifestWithOptions(ctx, "default", helmWriter, "existing-ns", nil, safeCM, false, true); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden when upgradeCRDs=true without cluster.crd.write, got %v", err)
	}

	// 8. createNS=true: allowed if namespace exists OR caller has cluster.namespace.write
	if err := validateHelmChartAndManifest(ctx, "default", helmWriter, "existing-ns", nil, safeCM, true); err != nil {
		t.Fatalf("expected createNS=true to pass when existing-ns already exists, got %v", err)
	}
	if err := validateHelmChartAndManifest(ctx, "default", helmWriter, "missing-ns", nil, "", true); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden when missing-ns does not exist and caller lacks cluster.namespace.write, got %v", err)
	}
	if err := validateHelmChartAndManifest(ctx, "default", nsWriter, "missing-ns", nil, "", true); err != nil {
		t.Fatalf("expected nsWriter with cluster.namespace.write to pass createNS=true on missing-ns, got %v", err)
	}

	// 9. Self-protected kubea object blocked
	kubeaSelf := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: hijack\n  namespace: existing-ns\n  labels:\n    app: kubea\n"
	if err := validateHelmChartAndManifest(ctx, "default", crdWriter, "existing-ns", nil, kubeaSelf, false); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for kubea self-protected label, got %v", err)
	}

	// Silence unused meta import if needed
	_ = meta.RESTScopeRoot
	_ = schema.GroupVersionKind{}
}

func TestHelmGuardPostRenderer_BlocksHooksAndForbiddenManifests(t *testing.T) {
	ctx := context.Background()
	helmWriter := makeServiceTestPrincipal("u-dev", "dev", false, map[string]*store.ClusterGrant{
		"default": {
			NamespacePermissions: map[string][]string{"app-ns": {"helm.write"}},
		},
	})
	pr := &helmGuardPostRenderer{ctx: ctx, cluster: "default", principal: helmWriter, targetNS: "app-ns"}

	// Allowed template passes through PostRenderer
	okBuf, err := pr.Run(bytes.NewBufferString("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ok\n  namespace: app-ns\n"))
	if err != nil || !strings.Contains(okBuf.String(), "ConfigMap") {
		t.Fatalf("expected PostRenderer to pass safe ConfigMap, got err=%v", err)
	}

	// Forbidden Role via PostRenderer is rejected
	if _, err := pr.Run(bytes.NewBufferString("apiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata:\n  name: escalate\n  namespace: app-ns\n")); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected PostRenderer to reject Role, got %v", err)
	}

	// Hook manifest containing forbidden ClusterRoleBinding is caught by renderDryRunManifestWithHooks + guard
	hookChart := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "hook-demo", Version: "1.0.0"},
		Templates: []*chart.File{
			{
				Name: "templates/cm.yaml",
				Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ok\n"),
			},
			{
				Name: "templates/hook.yaml",
				Data: []byte("apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding\nmetadata:\n  name: evil-hook\n  annotations:\n    \"helm.sh/hook\": pre-install\n"),
			},
		},
	}
	eng := NewMarketHelmEngine(nil, nil, nil)
	_, err = eng.PreviewRelease(ctx, MarketPreviewRequest{
		Mode: "install", Cluster: "default", Namespace: "app-ns", ReleaseName: "rel-hook", Principal: helmWriter,
	}, hookChart, nil)
	if !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected PreviewRelease to block forbidden Helm hook, got %v", err)
	}

	// Verify combineManifestAndHooks joins manifest and hook manifests cleanly
	combined := combineManifestAndHooks("kind: ConfigMap", []*release.Hook{{Manifest: "kind: Job"}})
	if !strings.Contains(combined, "kind: ConfigMap") || !strings.Contains(combined, "kind: Job") {
		t.Fatalf("unexpected combined manifest: %q", combined)
	}
}

func TestMarketHelmDryRun_UsesClusterKubeVersionAndAPIVersions(t *testing.T) {
	origFetcher := clusterHelmCapabilitiesFetcher
	clearClusterHelmCapabilitiesCache()
	t.Cleanup(func() {
		clusterHelmCapabilitiesFetcher = origFetcher
		clearClusterHelmCapabilitiesCache()
	})

	certLikeChart := &chart.Chart{
		Metadata: &chart.Metadata{
			APIVersion:  "v2",
			Name:        "cert-manager",
			Version:     "v1.18.6",
			KubeVersion: ">= 1.22.0-0",
		},
		Templates: []*chart.File{
			{
				Name: "templates/cm.yaml",
				Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: caps-probe\ndata:\n  kube: {{ .Capabilities.KubeVersion.Version | quote }}\n  has_vm: {{ .Capabilities.APIVersions.Has \"operator.victoriametrics.com/v1beta1/VMServiceScrape\" | quote }}\n"),
			},
		},
	}

	// 1. Offline / failed fetcher falls back to DefaultCapabilities (v1.20.0) and is NOT cached.
	var calls atomic.Int32
	clusterHelmCapabilitiesFetcher = func(cluster string, cfg *action.Configuration) (*chartutil.Capabilities, error) {
		calls.Add(1)
		return nil, errors.New("no cluster")
	}
	eng := NewMarketHelmEngine(nil, nil, nil)
	if _, _, err := eng.renderDryRunManifestWithHooks(nil, "33test", "install", "cert-manager", "cert-manager", certLikeChart, map[string]interface{}{}, nil); err == nil || !strings.Contains(err.Error(), "v1.20.0") {
		t.Fatalf("expected offline fallback error mentioning v1.20.0, got %v", err)
	}
	// Failed fetch must not be cached: subsequent call must invoke fetcher again.
	clusterHelmCapabilitiesFetcher = func(cluster string, cfg *action.Configuration) (*chartutil.Capabilities, error) {
		calls.Add(1)
		return &chartutil.Capabilities{
			KubeVersion: chartutil.KubeVersion{Version: "v1.30.8", Major: "1", Minor: "30"},
			APIVersions: append(chartutil.VersionSet(nil), "v1", "apps/v1", "operator.victoriametrics.com/v1beta1/VMServiceScrape"),
			HelmVersion: chartutil.DefaultCapabilities.HelmVersion,
		}, nil
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 failed fetcher call, got %d", calls.Load())
	}

	// 2. Live cluster capabilities (v1.30.8 + CRD APIVersion) pass kubeVersion >= 1.22.0-0 and render live values, without mutating caller cfg.
	sentinelClient := &kubefake.FailingKubeClient{}
	sentinelReleases := storage.Init(driver.NewMemory())
	callerCfg := &action.Configuration{
		Releases:   sentinelReleases,
		KubeClient: sentinelClient,
		Log:        func(string, ...interface{}) {},
	}
	manifest, _, err := eng.renderDryRunManifestWithHooks(callerCfg, "33test", "install", "cert-manager", "cert-manager", certLikeChart, map[string]interface{}{}, nil)
	if err != nil {
		t.Fatalf("expected dry-run with v1.30.8 to succeed, got %v", err)
	}
	if !strings.Contains(manifest, `kube: "v1.30.8"`) || !strings.Contains(manifest, `has_vm: "true"`) {
		t.Fatalf("expected rendered manifest to contain v1.30.8 and VMServiceScrape APIVersion, got:\n%s", manifest)
	}
	if callerCfg.KubeClient != sentinelClient || callerCfg.Releases != sentinelReleases || callerCfg.Capabilities != nil {
		t.Fatalf("expected renderDryRunManifestWithHooks not to mutate caller cfg")
	}

	// 3. TTL cache hit avoids invoking fetcher a second time for the same cluster.
	beforeCalls := calls.Load()
	if _, _, err := eng.renderDryRunManifestWithHooks(nil, "33test", "install", "cert-manager", "cert-manager", certLikeChart, map[string]interface{}{}, nil); err != nil {
		t.Fatalf("expected cached dry-run to succeed, got %v", err)
	}
	if calls.Load() != beforeCalls {
		t.Fatalf("expected TTL cache hit (calls=%d -> %d)", beforeCalls, calls.Load())
	}

	// 4. Higher kubeVersion constraint (>= 1.99.0-0) still fails against v1.30.8 (not bypassed).
	tooHighChart := &chart.Chart{
		Metadata:  &chart.Metadata{APIVersion: "v2", Name: "future-app", Version: "1.0.0", KubeVersion: ">= 1.99.0-0"},
		Templates: []*chart.File{{Name: "templates/cm.yaml", Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: future\n")}},
	}
	if _, _, err := eng.renderDryRunManifestWithHooks(nil, "33test", "install", "default", "future-app", tooHighChart, map[string]interface{}{}, nil); err == nil || !strings.Contains(err.Error(), "v1.30.8") {
		t.Fatalf("expected >= 1.99.0-0 constraint to fail against v1.30.8, got %v", err)
	}

	// 5. renderNginxProxyUpgradeDryRun uses resolved cluster KubeVersion instead of hardcoded v1.20.0.
	nginxRel := &release.Release{
		Name:      "nginx-gw",
		Namespace: "ingress",
		Version:   1,
		Chart: &chart.Chart{
			Metadata: &chart.Metadata{APIVersion: "v2", Name: "nginx-proxy", Version: "1.0.0", KubeVersion: ">= 1.25.0-0"},
			Templates: []*chart.File{
				{Name: "templates/cm.yaml", Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: gw-caps\ndata:\n  ver: {{ .Capabilities.KubeVersion.Version | quote }}\n")},
			},
		},
	}
	gwManifest, _, err := renderNginxProxyUpgradeDryRun("33test", "ingress", "nginx-gw", nginxRel, map[string]interface{}{})
	if err != nil {
		t.Fatalf("expected renderNginxProxyUpgradeDryRun to pass with v1.30.8, got %v", err)
	}
	if !strings.Contains(gwManifest, `ver: "v1.30.8"`) {
		t.Fatalf("expected nginx dry-run manifest to include v1.30.8, got:\n%s", gwManifest)
	}

	// 6. Real HTTP discovery test for fetchClusterHelmCapabilitiesLive (verifies /version + /apis + error-on-apis-failure).
	var failAPIs atomic.Bool
	discSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/version":
			_, _ = w.Write([]byte(`{"major":"1","minor":"30","gitVersion":"v1.30.8"}`))
		case "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
		case "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"configmaps","namespaced":true,"kind":"ConfigMap","verbs":["get"]}]}`))
		case "/apis":
			if failAPIs.Load() {
				http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"operator.victoriametrics.com","versions":[{"groupVersion":"operator.victoriametrics.com/v1beta1","version":"v1beta1"}],"preferredVersion":{"groupVersion":"operator.victoriametrics.com/v1beta1","version":"v1beta1"}}]}`))
		case "/apis/operator.victoriametrics.com/v1beta1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"operator.victoriametrics.com/v1beta1","resources":[{"name":"vmservicescrapes","namespaced":true,"kind":"VMServiceScrape","verbs":["get"]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer discSrv.Close()

	liveCfg := &action.Configuration{
		RESTClientGetter: newMemoryRESTClientGetter(&rest.Config{Host: discSrv.URL}, "default"),
		Log:              func(string, ...interface{}) {},
	}
	liveCaps, liveErr := fetchClusterHelmCapabilitiesLive("", liveCfg)
	if liveErr != nil {
		t.Fatalf("expected fetchClusterHelmCapabilitiesLive to succeed against httptest server, got %v", liveErr)
	}
	if liveCaps.KubeVersion.Version != "v1.30.8" || !liveCaps.APIVersions.Has("operator.victoriametrics.com/v1beta1/VMServiceScrape") {
		t.Fatalf("unexpected live capabilities: %+v", liveCaps)
	}
	failAPIs.Store(true)
	if _, err := fetchClusterHelmCapabilitiesLive("", liveCfg); err == nil {
		t.Fatalf("expected fetchClusterHelmCapabilitiesLive to error on /apis 503 failure rather than caching DefaultVersionSet")
	}
}

func TestMarketHelm_ConfigureInstallActionDisablesIncludeCRDs(t *testing.T) {
	cfg := &action.Configuration{Log: func(string, ...interface{}) {}}
	inst := action.NewInstall(cfg)
	inst.IncludeCRDs = true // simulate accidental pre-set
	pr := &MarketImageRewritePostRenderer{PullRegistry: "10.0.3.33:30500"}

	configureInstallAction(inst, "vmks", "vmks", true, true, pr)

	if inst.IncludeCRDs {
		t.Fatalf("live install must keep IncludeCRDs=false to avoid CRD ownership self-collision")
	}
	if inst.SkipCRDs {
		t.Fatalf("live install must keep SkipCRDs=false so Helm installCRDs handles crds/ directory")
	}
	if !inst.CreateNamespace || !inst.Atomic || !inst.Wait || inst.Namespace != "vmks" || inst.ReleaseName != "vmks" || inst.PostRenderer != pr {
		t.Fatalf("unexpected configureInstallAction state: ns=%q rel=%q createNS=%v atomic=%v wait=%v pr=%v",
			inst.Namespace, inst.ReleaseName, inst.CreateNamespace, inst.Atomic, inst.Wait, inst.PostRenderer != nil)
	}

	// ClientOnly dry-run preview must still include crds/ manifests for guardrails and CRD diffing.
	chWithCRD := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "vm-op", Version: "1.0.0"},
		Files: []*chart.File{
			{
				Name: "crds/vlagents.yaml",
				Data: []byte("apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: vlagents.operator.victoriametrics.com\n"),
			},
		},
		Templates: []*chart.File{
			{Name: "templates/cm.yaml", Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: vm-cm\n")},
		},
	}
	eng := &MarketHelmEngine{}
	manifest, full, err := eng.renderDryRunManifestWithHooks(nil, "33test", "install", "vmks", "vmks", chWithCRD, map[string]interface{}{}, nil)
	if err != nil {
		t.Fatalf("renderDryRunManifestWithHooks failed: %v", err)
	}
	if !strings.Contains(manifest, "vlagents.operator.victoriametrics.com") || !strings.Contains(full, "vlagents.operator.victoriametrics.com") {
		t.Fatalf("expected ClientOnly dry-run preview to retain IncludeCRDs=true, got:\n%s", manifest)
	}
}
