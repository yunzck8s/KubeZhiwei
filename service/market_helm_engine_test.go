package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func buildTestChartForEngine(withSchema, withCRD bool) *chart.Chart {
	ch := &chart.Chart{
		Metadata: &chart.Metadata{
			APIVersion: "v2",
			Name:       "demo-web",
			Version:    "1.0.0",
			AppVersion: "2.1.0",
		},
		Values: map[string]interface{}{
			"replicaCount": 1,
			"image": map[string]interface{}{
				"repository": "library/nginx",
				"tag":        "2.1.0",
			},
			"service": map[string]interface{}{
				"type":     "NodePort",
				"nodePort": 30888,
			},
			"ingress": map[string]interface{}{
				"tlsSecret": "missing-tls-secret",
			},
		},
		Templates: []*chart.File{
			{
				Name: "templates/all.yaml",
				Data: []byte(`apiVersion: v1
kind: Service
metadata:
  name: {{ .Release.Name }}
spec:
  type: {{ .Values.service.type }}
  ports:
    - port: 80
      nodePort: {{ .Values.service.nodePort }}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ .Release.Name }}
spec:
  replicas: {{ .Values.replicaCount }}
  template:
    spec:
      containers:
        - name: app
          image: {{ .Values.image.repository }}:{{ .Values.image.tag }}
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: {{ .Release.Name }}
spec:
  tls:
    - secretName: {{ .Values.ingress.tlsSecret }}
`),
			},
		},
	}
	if withSchema {
		ch.Schema = []byte(`{
  "type": "object",
  "properties": {
    "replicaCount": { "type": "integer", "minimum": 1 }
  }
}`)
	}
	if withCRD {
		ch.Files = append(ch.Files, &chart.File{
			Name: "crds/demo-crd.yaml",
			Data: []byte(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: demos.example.com
spec:
  group: example.com
  names:
    kind: Demo
    plural: demos
  scope: Namespaced
`),
		})
	}
	return ch
}

func TestMarketHelmEngine_ValuesHelpersAndEffectiveValues(t *testing.T) {
	vals := map[string]interface{}{
		"replicaCount": 2,
		"image":        map[string]interface{}{"repository": "old/app", "tag": "1.0.0"},
	}
	PatchValuesImageRef(vals, "harbor.local/kubernetes/app", "2.0.0")
	r, tag := ExtractValuesImageRef(vals)
	if r != "harbor.local/kubernetes/app" || tag != "2.0.0" {
		t.Fatalf("ExtractValuesImageRef got (%q, %q)", r, tag)
	}

	// upgrade_image preserves non-image config 100% and patches only image
	effImg := computeEffectiveValues("upgrade_image", vals, map[string]interface{}{"replicaCount": 9}, "new/repo", "3.0.0", false)
	if effImg["replicaCount"] != float64(2) && effImg["replicaCount"] != 2 {
		t.Fatalf("upgrade_image must preserve existing replicaCount=2, got %v", effImg["replicaCount"])
	}
	if er, et := ExtractValuesImageRef(effImg); er != "new/repo" || et != "3.0.0" {
		t.Fatalf("upgrade_image expected new/repo:3.0.0, got %s:%s", er, et)
	}

	// upgrade_chart with updateImage=false preserves old image tag while applying new values
	effChart := computeEffectiveValues("upgrade_chart", vals, map[string]interface{}{"replicaCount": 4, "image": map[string]interface{}{"repository": "chart/default", "tag": "9.9.9"}}, "new/repo", "3.0.0", false)
	if effChart["replicaCount"] != float64(4) && effChart["replicaCount"] != 4 {
		t.Fatalf("upgrade_chart expected replicaCount=4, got %v (%T)", effChart["replicaCount"], effChart["replicaCount"])
	}
	if er, et := ExtractValuesImageRef(effChart); er != "harbor.local/kubernetes/app" || et != "2.0.0" {
		t.Fatalf("upgrade_chart updateImage=false expected preserved image, got %s:%s", er, et)
	}
}

func TestMarketHelmEngine_PreviewPreflightAndSchemaErrors(t *testing.T) {
	ctx := context.Background()
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/nodes":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"NodeList","items":[{"metadata":{"name":"n1"},"status":{"nodeInfo":{"architecture":"amd64"}}}]}`))
		case r.URL.Path == "/api/v1/services":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ServiceList","items":[{"metadata":{"namespace":"other-ns","name":"existing-svc"},"spec":{"type":"NodePort","ports":[{"port":80,"nodePort":30888}]}}]}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/app-ns/secrets/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		default:
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"List","items":[]}`))
		}
	}))
	defer k8sSrv.Close()
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatalf("NewForConfig failed: %v", err)
	}
	if K8s.ClientMap == nil {
		K8s.ClientMap = map[string]*kubernetes.Clientset{}
	}
	prevClient, exists := K8s.ClientMap["default"]
	K8s.ClientMap["default"] = cs
	defer func() {
		if exists {
			K8s.ClientMap["default"] = prevClient
		} else {
			delete(K8s.ClientMap, "default")
		}
	}()

	repo := newStubRegistryRepo()
	reg := NewMarketRegistryService(repo, nil)
	eng := NewMarketHelmEngine(repo, nil, reg)
	ch := buildTestChartForEngine(true, true)
	art := &store.MarketImageArtifact{SourceImage: "library/nginx:2.1.0", ImageTag: "2.1.0", Arch: "arm64"}

	// 1. Invalid values trigger SchemaErrors
	sa := &store.Principal{IsSuperAdmin: true}
	badResp, err := eng.PreviewRelease(ctx, MarketPreviewRequest{
		Mode: "install", Cluster: "default", Namespace: "app-ns", ReleaseName: "demo-rel", ValuesYAML: "replicaCount: 0\n", Principal: sa,
	}, ch, art)
	if err != nil {
		t.Fatalf("PreviewRelease bad values failed: %v", err)
	}
	if len(badResp.SchemaErrors) == 0 {
		t.Fatalf("expected schema error for replicaCount=0 < minimum 1")
	}

	// 2. Valid values render manifest, CRD diffs, and run preflight checks
	resp, err := eng.PreviewRelease(ctx, MarketPreviewRequest{
		Mode:        "install",
		Cluster:     "default",
		Namespace:   "app-ns",
		ReleaseName: "demo-rel",
		ValuesYAML:  "replicaCount: 2\n",
		Principal:   sa,
	}, ch, art)
	if err != nil {
		t.Fatalf("PreviewRelease failed: %v", err)
	}
	if len(resp.SchemaErrors) != 0 {
		t.Fatalf("unexpected schema errors: %v", resp.SchemaErrors)
	}
	if !strings.Contains(resp.ManifestDiff, "kind: Deployment") {
		t.Fatalf("expected rendered manifest diff, got %q (checks=%+v)", resp.ManifestDiff, resp.PreflightChecks)
	}
	if len(resp.CrdDiffs) != 1 || resp.CrdDiffs[0].Name != "demos.example.com" || resp.CrdDiffs[0].Action != "create" {
		t.Fatalf("expected CRD create diff, got %+v", resp.CrdDiffs)
	}
	checkStatus := map[string]string{}
	for _, c := range resp.PreflightChecks {
		checkStatus[c.Name] = c.Status
	}
	if checkStatus["nodeport_conflict"] != "fail" || checkStatus["tls_secrets"] != "warn" || checkStatus["node_arch"] != "warn" {
		t.Fatalf("unexpected preflight statuses: %+v", checkStatus)
	}
	if resp.DriftWarnings == nil {
		t.Fatal("DriftWarnings slice must be non-nil")
	}
}

func TestMarketHelmEngine_ReleaseLockConflictAndExpectedRevision(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	redisStore := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer redisStore.Close()

	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: redisStore})
	defer SetHARuntime(prevRT)

	eng := NewMarketHelmEngine(nil, nil, nil)
	ctx := context.Background()

	// Pre-acquire Valkey lock for same release to verify 409 conflict
	lockKey := store.RedisKeyMarketReleaseLock("default", "app-ns", "demo-rel")
	ok, err := redisStore.AcquireLock(ctx, lockKey, "holder-1", marketReleaseLockTTL)
	if err != nil || !ok {
		t.Fatalf("AcquireLock failed: ok=%v err=%v", ok, err)
	}
	_, err = eng.withReleaseLock(ctx, "default", "app-ns", "demo-rel", func() (*release.Release, error) {
		return nil, nil
	})
	if !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict when release lock is held, got %v", err)
	}
	_, _ = redisStore.ReleaseLock(ctx, lockKey, "holder-1")

	// Memory RESTClientGetter returns defensive copies of RestConfig
	g := newMemoryRESTClientGetter(&rest.Config{Host: "https://127.0.0.1:6443"}, "app-ns")
	rc, err := g.ToRESTConfig()
	if err != nil || rc.Host != "https://127.0.0.1:6443" {
		t.Fatalf("ToRESTConfig failed: rc=%v err=%v", rc, err)
	}
	ns, explicit, err := g.ToRawKubeConfigLoader().Namespace()
	if err != nil || !explicit || ns != "app-ns" {
		t.Fatalf("ToRawKubeConfigLoader Namespace got (%q, %v, %v)", ns, explicit, err)
	}

	// Ensure buildReleaseItemDTO & toReleaseTaskView return non-nil Logs slice and update badges
	_ = runtime.Scheme{}
	taskView := toReleaseTaskView(store.MarketReleaseTask{ID: "t1", Action: "install", Status: "running", LogText: ""})
	if taskView.Logs == nil || taskView.ProgressPct != 50 {
		t.Fatalf("expected non-nil Logs and 50%% progress, got %+v", taskView)
	}
	relItem := buildReleaseItemDTO(
		store.MarketReleaseBinding{ID: "b1", Cluster: "default", Namespace: "app-ns", ReleaseName: "demo", ChartVersion: "1.0.0", ValuesYAML: "image:\n  repository: harbor/app\n  tag: \"1.0.0\"\n"},
		&store.MarketApp{DisplayName: "Demo"},
		&store.MarketChartVersion{Version: "1.1.0", AppVersion: "2.0.0"},
		&HelmReleaseSummary{ChartVersion: "1.0.0", AppVersion: "1.0.0", Revision: 2, Status: "deployed"},
	)
	if !relItem.HasChartUpdate || !relItem.HasImageUpdate || relItem.CurrentImageRef != "harbor/app:1.0.0" {
		t.Fatalf("unexpected relItem badges: %+v", relItem)
	}
}

func TestMarketHelmEngine_DetectLiveResourceDrift(t *testing.T) {
	manifest := `apiVersion: v1
kind: ConfigMap
metadata:
  name: nginx-proxy-config
data:
  nginx.conf: "worker_processes 4;"
  default.conf: "server {}"
---
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: nginx-proxy
spec:
  template:
    spec:
      containers:
        - name: nginx
          image: harbor/nginx:1.31.9
`
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
		case r.URL.Path == "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"apps","versions":[{"groupVersion":"apps/v1","version":"v1"}],"preferredVersion":{"groupVersion":"apps/v1","version":"v1"}}]}`))
		case r.URL.Path == "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"configmaps","namespaced":true,"kind":"ConfigMap","verbs":["get"]}]}`))
		case r.URL.Path == "/apis/apps/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"apps/v1","resources":[{"name":"daemonsets","namespaced":true,"kind":"DaemonSet","verbs":["get"]}]}`))
		case r.URL.Path == "/api/v1/namespaces/frontend/configmaps/nginx-proxy-config":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"nginx-proxy-config","namespace":"frontend"},"data":{"nginx.conf":"worker_processes 4;","default.conf":"server {}","opsweave.conf":"server { listen 8090; }"}}`))
		case r.URL.Path == "/apis/apps/v1/namespaces/frontend/daemonsets/nginx-proxy":
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"nginx-proxy","namespace":"frontend"},"spec":{"template":{"spec":{"containers":[{"name":"nginx","image":"harbor/nginx:1.31.9-manual"}]}}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
	defer k8sSrv.Close()
	g := newMemoryRESTClientGetter(&rest.Config{Host: k8sSrv.URL}, "frontend")
	rc, err := g.ToRESTConfig()
	if err != nil {
		t.Fatalf("ToRESTConfig failed: %v", err)
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		t.Fatalf("dynamic.NewForConfig failed: %v", err)
	}
	mapper, err := g.ToRESTMapper()
	if err != nil {
		t.Fatalf("ToRESTMapper failed: %v", err)
	}
	warnings := detectManifestLiveDrift(context.Background(), dyn, mapper, "frontend", manifest)
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, "opsweave.conf") {
		t.Fatalf("expected opsweave.conf drift warning, got: %v", warnings)
	}
	if !strings.Contains(joined, "DaemonSet/nginx-proxy") {
		t.Fatalf("expected DaemonSet/nginx-proxy image drift warning, got: %v", warnings)
	}
}

func TestMarketHelmEngine_PreviewSecretRedactionAndValuesShapes(t *testing.T) {
	ctx := context.Background()
	eng := NewMarketHelmEngine(nil, nil, nil)
	sa := &store.Principal{IsSuperAdmin: true}

	secretChart := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "sec-demo", Version: "1.0.0"},
		Templates: []*chart.File{{
			Name: "templates/secret.yaml",
			Data: []byte(`apiVersion: v1
kind: Secret
metadata:
  name: db-creds
type: Opaque
data:
  db_pass: c3VwZXItc2VjcmV0LTEyMw==
stringData:
  api_key: top-secret-token-xyz
`),
		}},
	}
	resp, err := eng.PreviewRelease(ctx, MarketPreviewRequest{
		Mode: "install", Cluster: "default", Namespace: "app-ns", ReleaseName: "sec-rel", Principal: sa,
	}, secretChart, nil)
	if err != nil {
		t.Fatalf("PreviewRelease secret chart failed: %v", err)
	}
	if strings.Contains(resp.ManifestDiff, "c3VwZXItc2VjcmV0LTEyMw==") || strings.Contains(resp.ManifestDiff, "top-secret-token-xyz") {
		t.Fatalf("ManifestDiff leaked plaintext Secret values: %s", resp.ManifestDiff)
	}
	if !strings.Contains(resp.ManifestDiff, RedactedSecretPlaceholder) || !strings.Contains(resp.ManifestDiff, "db_pass") {
		t.Fatalf("ManifestDiff expected redacted Secret keys, got: %s", resp.ManifestDiff)
	}

	// String image value & global.image shape preservation
	strDefaults := map[string]interface{}{"image": "library/nginx:1.25", "replicaCount": 1}
	effStr := computeEffectiveValuesWithDefaults("upgrade_image", map[string]interface{}{"replicaCount": 3}, strDefaults, nil, "", "1.26", true)
	if effStr["image"] != "library/nginx:1.26" {
		t.Fatalf("expected string image preserved as library/nginx:1.26, got %#v", effStr["image"])
	}

	globalDefaults := map[string]interface{}{
		"global": map[string]interface{}{
			"image": map[string]interface{}{"repository": "old/svc", "tag": "1.0", "pullPolicy": "Always"},
		},
	}
	effGlobal := computeEffectiveValuesWithDefaults("upgrade_image", map[string]interface{}{}, globalDefaults, nil, "harbor.local/svc", "2.0", true)
	gMap, _ := effGlobal["global"].(map[string]interface{})
	giMap, _ := gMap["image"].(map[string]interface{})
	if giMap["repository"] != "harbor.local/svc" || giMap["tag"] != "2.0" || giMap["pullPolicy"] != "Always" {
		t.Fatalf("expected global.image patched with pullPolicy preserved, got %#v", effGlobal)
	}

	// upgrade_chart merges prevConfig + userVals cleanly (preview parity)
	prev := map[string]interface{}{"existingKey": "keep", "replicaCount": 2, "image": map[string]interface{}{"repository": "old/r", "tag": "1.0"}}
	user := map[string]interface{}{"replicaCount": 5, "image": map[string]interface{}{"repository": "chart/def", "tag": "9.9"}}
	effUpg := computeEffectiveValuesWithDefaults("upgrade_chart", prev, nil, user, "new/r", "2.0", false)
	if effUpg["existingKey"] != "keep" || (effUpg["replicaCount"] != 5 && effUpg["replicaCount"] != float64(5)) {
		t.Fatalf("upgrade_chart must merge prevConfig and userVals, got %#v", effUpg)
	}
	if r, tag := ExtractValuesImageRef(effUpg); r != "old/r" || tag != "1.0" {
		t.Fatalf("upgrade_chart updateImage=false expected old/r:1.0, got %s:%s", r, tag)
	}
}

func TestMarketHelmEngine_ExpectedRevisionUpgradeActionAndLockRenewal(t *testing.T) {
	if err := checkExpectedRevision(&release.Release{Version: 2}, 3, "app-ns", "demo"); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict on revision mismatch, got %v", err)
	}
	if err := checkExpectedRevision(nil, 1, "app-ns", "demo"); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict on nil release with expectedRevision>0, got %v", err)
	}
	if err := checkExpectedRevision(&release.Release{Version: 2}, 2, "app-ns", "demo"); err != nil {
		t.Fatalf("expected matching revision to pass, got %v", err)
	}

	upgChart := &action.Upgrade{ReuseValues: true, ResetValues: true}
	configureUpgradeAction(upgChart, "upgrade_chart", "app-ns", true, nil)
	if !upgChart.ResetThenReuseValues || upgChart.ReuseValues || upgChart.ResetValues || !upgChart.Atomic || !upgChart.Wait {
		t.Fatalf("unexpected upgrade_chart flags: %+v", upgChart)
	}
	upgImg := &action.Upgrade{ResetValues: true, ResetThenReuseValues: true}
	configureUpgradeAction(upgImg, "upgrade_image", "app-ns", false, nil)
	if !upgImg.ReuseValues || upgImg.ResetValues || upgImg.ResetThenReuseValues {
		t.Fatalf("unexpected upgrade_image flags: %+v", upgImg)
	}

	// Lock renewal & shared lock between withMarketReleaseLock and Helm.RollbackRelease / UninstallRelease
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs})
	defer SetHARuntime(prevRT)

	prevInterval := marketReleaseLockRenewInterval
	marketReleaseLockRenewInterval = 15 * time.Millisecond
	defer func() { marketReleaseLockRenewInterval = prevInterval }()

	ctx := context.Background()
	lockKey := store.RedisKeyMarketReleaseLock(K8s.Normalize("default"), "app-ns", "shared-rel")
	_, err := withMarketReleaseLock(ctx, "default", "app-ns", "shared-rel", func() (*release.Release, error) {
		time.Sleep(55 * time.Millisecond)
		if !mr.Exists(lockKey) {
			t.Fatal("expected lock key to exist while held")
		}
		// Concurrent RollbackRelease must hit ErrMarketConflict on the same lock key
		rerr := Helm.RollbackRelease(ctx, k8sfake.NewSimpleClientset(), nil, nil, "default", "app-ns", "shared-rel", 1, "127.0.0.1")
		if !errors.Is(rerr, ErrMarketConflict) {
			t.Fatalf("expected RollbackRelease to hit ErrMarketConflict on shared lock, got %v", rerr)
		}
		// Concurrent UninstallRelease on same lock must also hit ErrMarketConflict
		_, uerr := Helm.UninstallRelease(ctx, k8sfake.NewSimpleClientset(), &clusterDynamicClient{cluster: "default"}, nil, "app-ns", "shared-rel")
		if !errors.Is(uerr, ErrMarketConflict) {
			t.Fatalf("expected UninstallRelease to hit ErrMarketConflict on shared lock, got %v", uerr)
		}
		return nil, nil
	})
	if err != nil {
		t.Fatalf("withMarketReleaseLock failed: %v", err)
	}
	if mr.Exists(lockKey) {
		t.Fatal("expected lock key to be released after completion")
	}
}

func TestMarketHelmDrift_NormalizeManifestAndLiveAccuracy(t *testing.T) {
	raw := "\r\n---\r\n# empty comment\r\n---\r\napiVersion: v1\r\nkind: Secret\r\nmetadata:\r\n  name: app-sec\r\n  uid: 123\r\n  resourceVersion: \"99\"\r\n  labels:\r\n    app.kubernetes.io/managed-by: Helm\r\n  annotations:\r\n    meta.helm.sh/release-name: rel\r\n    kubectl.kubernetes.io/last-applied-configuration: secret-json\r\ndata:\r\n  password: c2VjcmV0\r\n...\r\n---\r\n"
	norm := NormalizeManifest(raw)
	if strings.Contains(norm, "resourceVersion") || strings.Contains(norm, "meta.helm.sh/release-name") || strings.Contains(norm, "c2VjcmV0") {
		t.Fatalf("NormalizeManifest did not strip runtime/helm/secret fields: %s", norm)
	}
	if !strings.Contains(norm, RedactedSecretPlaceholder) {
		t.Fatalf("NormalizeManifest must redact Secret data, got: %s", norm)
	}

	// Omitted spec.replicas on Deployment with live replicas=1 should NOT trigger false drift
	wantDep := buildUnstructuredObj(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\nspec:\n  template:\n    spec:\n      containers:\n        - name: app\n          image: nginx:1.25\n        - name: sidecar\n          image: envoy:1.0\n")
	liveDep := buildUnstructuredObj(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\nspec:\n  replicas: 1\n  template:\n    spec:\n      containers:\n        - name: app\n          image: nginx:1.25\n        - name: sidecar\n          image: envoy:1.1\n")
	depWarnings := detectLiveResourceDrift(wantDep, liveDep)
	if len(depWarnings) != 1 || !strings.Contains(depWarnings[0], "sidecar") {
		t.Fatalf("expected only sidecar image drift (no omitted-replicas false positive), got: %v", depWarnings)
	}

	// Secret drift must NOT leak secret value
	wantSec := buildUnstructuredObj(t, "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\ndata:\n  pass: b2xk\n")
	liveSec := buildUnstructuredObj(t, "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\ndata:\n  pass: bmV3LXNlY3JldA==\n")
	secWarnings := detectLiveResourceDrift(wantSec, liveSec)
	if len(secWarnings) != 1 || strings.Contains(secWarnings[0], "bmV3") || !strings.Contains(secWarnings[0], "pass") {
		t.Fatalf("Secret drift warning unexpected or leaked value: %v", secWarnings)
	}

	// RedactManifestSecrets must fail closed when manifest contains malformed YAML alongside Secret data
	malformedMixed := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: s1\ndata:\n  token: dG9wLXNlY3JldA==\n---\nkind: Broken\n  bad: [unclosed\n"
	redMixed := RedactManifestSecrets(malformedMixed)
	if strings.Contains(redMixed, "dG9wLXNlY3JldA==") || strings.Contains(redMixed, "bad: [unclosed") {
		t.Fatalf("RedactManifestSecrets leaked raw content on malformed YAML: %s", redMixed)
	}
	if !strings.Contains(redMixed, RedactedSecretPlaceholder) || !strings.Contains(redMixed, "[redacted: malformed YAML document]") {
		t.Fatalf("expected redacted Secret and malformed placeholder, got: %s", redMixed)
	}

	malformedSingle := "kind: Secret\n\tdata:\n\t  password: raw-plaintext-leak\n"
	redSingle := RedactManifestSecrets(malformedSingle)
	if strings.Contains(redSingle, "raw-plaintext-leak") {
		t.Fatalf("RedactManifestSecrets leaked raw plaintext on split/parse failure: %s", redSingle)
	}
	_ = corev1.Secret{}
	_ = metav1.ObjectMeta{}
}

func buildUnstructuredObj(t *testing.T, yml string) *unstructured.Unstructured {
	t.Helper()
	docs, err := parseApplyDocsStrict(yml)
	if err != nil || len(docs) == 0 {
		t.Fatalf("parseApplyDocsStrict failed: %v", err)
	}
	return docs[0]
}

func TestBuildReleaseItemDTO_EffectiveImageTagAfterUpgradeImage(t *testing.T) {
	now := time.Date(2026, 11, 27, 2, 41, 9, 0, time.UTC)
	app := &store.MarketApp{ID: "app-nginx", Name: "nginx-proxy", DisplayName: "Nginx Proxy"}
	latestCV := &store.MarketChartVersion{ID: "mcv-1", AppID: "app-nginx", Version: "0.5.1", AppVersion: "1.31.9-otel-lua"}

	cases := []struct {
		name               string
		binding            store.MarketReleaseBinding
		latestCV           *store.MarketChartVersion
		live               *HelmReleaseSummary
		wantAppVersion     string
		wantHasImageUpdate bool
		wantCurrentImgRef  string
	}{
		{
			name: "post_upgrade_image_matching_revision_clears_badge",
			binding: store.MarketReleaseBinding{
				ID: "mrb-1", Cluster: "TST-1", Namespace: "frontend", ReleaseName: "nginx-proxy",
				AppID: "app-nginx", ChartVersion: "0.5.1", Revision: 11, Status: "deployed", UpdatedAt: now,
				ValuesYAML: "image:\n  repository: 10.0.0.155:30500/kubernetes/nginx\n  tag: 1.31.9-otel-lua\n",
			},
			latestCV:           latestCV,
			live:               &HelmReleaseSummary{ChartVersion: "0.5.1", AppVersion: "1.31.9", Revision: 11, Status: "deployed"},
			wantAppVersion:     "1.31.9-otel-lua",
			wantHasImageUpdate: false,
			wantCurrentImgRef:  "10.0.0.155:30500/kubernetes/nginx:1.31.9-otel-lua",
		},
		{
			name: "pre_upgrade_without_image_tag_keeps_badge",
			binding: store.MarketReleaseBinding{
				ID: "mrb-1", Cluster: "TST-1", Namespace: "frontend", ReleaseName: "nginx-proxy",
				AppID: "app-nginx", ChartVersion: "0.5.1", Revision: 10, Status: "deployed", UpdatedAt: now,
				ValuesYAML: "otel:\n  enabled: true\n",
			},
			latestCV:           latestCV,
			live:               &HelmReleaseSummary{ChartVersion: "0.5.1", AppVersion: "1.31.9", Revision: 10, Status: "deployed"},
			wantAppVersion:     "1.31.9",
			wantHasImageUpdate: true,
			wantCurrentImgRef:  "",
		},
		{
			name: "newer_image_uploaded_after_upgrade_shows_update",
			binding: store.MarketReleaseBinding{
				ID: "mrb-1", Cluster: "TST-1", Namespace: "frontend", ReleaseName: "nginx-proxy",
				AppID: "app-nginx", ChartVersion: "0.5.1", Revision: 11, Status: "deployed", UpdatedAt: now,
				ValuesYAML: "image:\n  repository: 10.0.0.155:30500/kubernetes/nginx\n  tag: 1.31.9-otel-lua\n",
			},
			latestCV:           &store.MarketChartVersion{ID: "mcv-2", AppID: "app-nginx", Version: "0.5.1", AppVersion: "1.31.10-otel-lua"},
			live:               &HelmReleaseSummary{ChartVersion: "0.5.1", AppVersion: "1.31.9", Revision: 11, Status: "deployed"},
			wantAppVersion:     "1.31.9-otel-lua",
			wantHasImageUpdate: true,
			wantCurrentImgRef:  "10.0.0.155:30500/kubernetes/nginx:1.31.9-otel-lua",
		},
		{
			name: "external_rollback_revision_mismatch_ignores_stale_values",
			binding: store.MarketReleaseBinding{
				ID: "mrb-1", Cluster: "TST-1", Namespace: "frontend", ReleaseName: "nginx-proxy",
				AppID: "app-nginx", ChartVersion: "0.5.1", Revision: 11, Status: "deployed", UpdatedAt: now,
				ValuesYAML: "image:\n  repository: 10.0.0.155:30500/kubernetes/nginx\n  tag: 1.31.9-otel-lua\n",
			},
			latestCV:           latestCV,
			live:               &HelmReleaseSummary{ChartVersion: "0.5.1", AppVersion: "1.31.9", Revision: 12, Status: "deployed"},
			wantAppVersion:     "1.31.9",
			wantHasImageUpdate: true,
			wantCurrentImgRef:  "",
		},
		{
			name: "live_nil_get_app_detail_uses_binding_image_tag",
			binding: store.MarketReleaseBinding{
				ID: "mrb-1", Cluster: "TST-1", Namespace: "frontend", ReleaseName: "nginx-proxy",
				AppID: "app-nginx", ChartVersion: "0.5.1", Revision: 11, Status: "deployed", UpdatedAt: now,
				ValuesYAML: "image:\n  repository: 10.0.0.155:30500/kubernetes/nginx\n  tag: 1.31.9-otel-lua\n",
			},
			latestCV:           latestCV,
			live:               nil,
			wantAppVersion:     "1.31.9-otel-lua",
			wantHasImageUpdate: false,
			wantCurrentImgRef:  "10.0.0.155:30500/kubernetes/nginx:1.31.9-otel-lua",
		},
		{
			name: "tag_only_values_overrides_app_version_without_repo",
			binding: store.MarketReleaseBinding{
				ID: "mrb-1", Cluster: "TST-1", Namespace: "frontend", ReleaseName: "nginx-proxy",
				AppID: "app-nginx", ChartVersion: "0.5.1", Revision: 11, Status: "deployed", UpdatedAt: now,
				ValuesYAML: "image:\n  tag: 1.31.9-otel-lua\n",
			},
			latestCV:           latestCV,
			live:               &HelmReleaseSummary{ChartVersion: "0.5.1", AppVersion: "1.31.9", Revision: 11, Status: "deployed"},
			wantAppVersion:     "1.31.9-otel-lua",
			wantHasImageUpdate: false,
			wantCurrentImgRef:  "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dto := buildReleaseItemDTO(tc.binding, app, tc.latestCV, tc.live)
			if dto.AppVersion != tc.wantAppVersion {
				t.Fatalf("AppVersion = %q, want %q", dto.AppVersion, tc.wantAppVersion)
			}
			if dto.HasImageUpdate != tc.wantHasImageUpdate {
				t.Fatalf("HasImageUpdate = %v, want %v", dto.HasImageUpdate, tc.wantHasImageUpdate)
			}
			if dto.CurrentImageRef != tc.wantCurrentImgRef {
				t.Fatalf("CurrentImageRef = %q, want %q", dto.CurrentImageRef, tc.wantCurrentImgRef)
			}
		})
	}
}
