package service

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/postrender"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/yunzck8s/KubeZhiwei/store"
)

type captureNextPostRenderer struct {
	called bool
	input  string
}

func (c *captureNextPostRenderer) Run(rendered *bytes.Buffer) (*bytes.Buffer, error) {
	c.called = true
	if rendered != nil {
		c.input = rendered.String()
	}
	return bytes.NewBufferString(c.input + "# chained\n"), nil
}

var _ postrender.PostRenderer = (*MarketImageRewritePostRenderer)(nil)

func TestMarketTargetImageRefSmart(t *testing.T) {
	cases := []struct {
		name          string
		pushEndpoint  string
		pullRegistry  string
		projectPrefix string
		sourceImage   string
		overrideTag   string
		wantPushRef   string
		wantPullRef   string
		wantRepoPath  string
		wantProject   string
	}{
		{
			name:          "kubernetes nginx preserves project",
			pushEndpoint:  "10.0.0.155:30500",
			pullRegistry:  "10.0.0.155:30500",
			projectPrefix: "kubernetes",
			sourceImage:   "harbor.example.com/kubernetes/nginx:1.31.9-otel-lua",
			wantPushRef:   "10.0.0.155:30500/kubernetes/nginx:1.31.9-otel-lua",
			wantPullRef:   "10.0.0.155:30500/kubernetes/nginx:1.31.9-otel-lua",
			wantRepoPath:  "kubernetes/nginx",
			wantProject:   "kubernetes",
		},
		{
			name:          "metersphere api-test preserves metersphere project",
			pushEndpoint:  "10.0.0.10:5000",
			pullRegistry:  "harbor.cluster.local",
			projectPrefix: "kubernetes",
			sourceImage:   "harbor.example.com/metersphere/api-test:v2.10.26-lts",
			wantPushRef:   "10.0.0.10:5000/metersphere/api-test:v2.10.26-lts",
			wantPullRef:   "harbor.cluster.local/metersphere/api-test:v2.10.26-lts",
			wantRepoPath:  "metersphere/api-test",
			wantProject:   "metersphere",
		},
		{
			name:         "flyway without project defaults to kubernetes",
			pushEndpoint: "10.0.0.155:30500",
			sourceImage:  "flyway:v18",
			wantPushRef:  "10.0.0.155:30500/kubernetes/flyway:v18",
			wantPullRef:  "10.0.0.155:30500/kubernetes/flyway:v18",
			wantRepoPath: "kubernetes/flyway",
			wantProject:  "kubernetes",
		},
		{
			name:          "override tag and custom project prefix",
			pushEndpoint:  "10.0.0.155:30500/",
			pullRegistry:  "harbor.internal/",
			projectPrefix: "middleware",
			sourceImage:   "busybox:1.35",
			overrideTag:   "1.36.1",
			wantPushRef:   "10.0.0.155:30500/middleware/busybox:1.36.1",
			wantPullRef:   "harbor.internal/middleware/busybox:1.36.1",
			wantRepoPath:  "middleware/busybox",
			wantProject:   "middleware",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pushRef, pullRef, repoPath, harborProject := BuildTargetImageRefSmart(
				tc.pushEndpoint, tc.pullRegistry, tc.projectPrefix, tc.sourceImage, tc.overrideTag,
			)
			if pushRef != tc.wantPushRef {
				t.Fatalf("pushRef = %q, want %q", pushRef, tc.wantPushRef)
			}
			if pullRef != tc.wantPullRef {
				t.Fatalf("pullRef = %q, want %q", pullRef, tc.wantPullRef)
			}
			if repoPath != tc.wantRepoPath {
				t.Fatalf("repoPath = %q, want %q", repoPath, tc.wantRepoPath)
			}
			if harborProject != tc.wantProject {
				t.Fatalf("harborProject = %q, want %q", harborProject, tc.wantProject)
			}
		})
	}
}

func TestMarketImageRewritePostRenderer(t *testing.T) {
	manifest := strings.Join([]string{
		`apiVersion: v1
kind: ConfigMap
metadata:
  name: untouched-cm
data:
  # keep verbatim formatting
  note: "harbor.example.com/should/not/rewrite"`,
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: ms-api-test
spec:
  template:
    spec:
      initContainers:
        - name: wait-mysql
          image: busybox:1.36
        - name: wait-kubectl
          image: bitnami/kubectl:1.28
      containers:
        - name: api-test
          image: harbor.example.com/metersphere/api-test:v2.10.26-lts
        - name: sidecar-proxy
          image: harbor.example.com/kubernetes/nginx:1.31.9-otel-lua`,
		`apiVersion: batch/v1
kind: CronJob
metadata:
  name: ms-report-clean
spec:
  jobTemplate:
    spec:
      template:
        spec:
          containers:
            - name: cleaner
              image: harbor.example.com/metersphere/data-streaming:v2.10.26-lts`,
		`apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: nacos
spec:
  template:
    spec:
      initContainers:
        - name: peer-finder
          image: nacos/nacos-peer-finder-plugin:1.1.0
      containers:
        - name: nacos
          image: bitnami/nacos-server:2.3.2`,
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: seata-server
spec:
  template:
    spec:
      containers:
        - name: seata
          image: 10.10.10.10:5000/app/seata-server:1.4.2`,
	}, "\n---\n")

	next := &captureNextPostRenderer{}
	pr := &MarketImageRewritePostRenderer{
		PullRegistry:     "10.0.0.155:30500",
		ProjectPrefix:    "kubernetes",
		SourceRegistries: []string{"harbor.example.com", "10.10.10.10:5000"},
		Artifacts: []store.MarketImageArtifact{
			{
				SourceImage: "harbor.example.com/metersphere/api-test:v2.10.26-lts",
				ImageTag:    "v2.10.26-lts",
			},
			{
				SourceImage: "bitnami/nacos-server:2.3.2",
			},
			{
				SourceImage: "nacos/nacos-peer-finder-plugin:1.1.0",
			},
		},
		ImageOverrides: map[string]string{
			"busybox": "10.0.0.155:30500/kubernetes/busybox:1.36-custom",
		},
		Next: next,
	}

	outBuf, err := pr.Run(bytes.NewBufferString(manifest))
	if err != nil {
		t.Fatalf("PostRenderer.Run failed: %v", err)
	}
	if !next.called {
		t.Fatalf("expected Next postrenderer to be called")
	}
	outStr := outBuf.String()
	if !strings.HasSuffix(outStr, "# chained\n") {
		t.Fatalf("expected chained suffix in output")
	}
	if !strings.Contains(outStr, `# keep verbatim formatting`) {
		t.Fatalf("expected untouched ConfigMap comments preserved verbatim")
	}
	if !strings.Contains(outStr, `note: "harbor.example.com/should/not/rewrite"`) {
		t.Fatalf("expected ConfigMap data to remain untouched")
	}

	// 验证所有容器解析明细与计数
	if pr.RewrittenCount != 7 {
		t.Fatalf("RewrittenCount = %d, want 7; resolved=%+v", pr.RewrittenCount, pr.Resolved)
	}
	if len(pr.Resolved) != 8 {
		t.Fatalf("len(Resolved) = %d, want 8", len(pr.Resolved))
	}

	byContainer := make(map[string]MarketResolvedImage)
	for _, r := range pr.Resolved {
		byContainer[r.Workload+":"+r.Container] = r
	}

	assertResolved := func(key, wantTarget, wantMatchedBy string, wantRewritten bool) {
		t.Helper()
		got, ok := byContainer[key]
		if !ok {
			t.Fatalf("missing resolved entry %q", key)
		}
		if got.TargetImage != wantTarget || got.MatchedBy != wantMatchedBy || got.Rewritten != wantRewritten {
			t.Fatalf("%s => %+v, want target=%q matchedBy=%q rewritten=%v", key, got, wantTarget, wantMatchedBy, wantRewritten)
		}
	}

	assertResolved("Deployment/ms-api-test:wait-mysql", "10.0.0.155:30500/kubernetes/busybox:1.36-custom", "override", true)
	assertResolved("Deployment/ms-api-test:wait-kubectl", "bitnami/kubectl:1.28", "unchanged", false)
	assertResolved("Deployment/ms-api-test:api-test", "10.0.0.155:30500/metersphere/api-test:v2.10.26-lts", "artifact", true)
	assertResolved("Deployment/ms-api-test:sidecar-proxy", "10.0.0.155:30500/kubernetes/nginx:1.31.9-otel-lua", "registry_prefix", true)
	assertResolved("CronJob/ms-report-clean:cleaner", "10.0.0.155:30500/metersphere/data-streaming:v2.10.26-lts", "registry_prefix", true)
	assertResolved("StatefulSet/nacos:peer-finder", "10.0.0.155:30500/nacos/nacos-peer-finder-plugin:1.1.0", "artifact", true)
	assertResolved("StatefulSet/nacos:nacos", "10.0.0.155:30500/bitnami/nacos-server:2.3.2", "artifact", true)
	assertResolved("Deployment/seata-server:seata", "10.0.0.155:30500/app/seata-server:1.4.2", "registry_prefix", true)
}

func TestMarketImageRewritePostRendererCountsAndSeata(t *testing.T) {
	manifest := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: seata-server
spec:
  template:
    spec:
      containers:
        - name: seata
          image: 10.10.10.10:5000/app/seata-server:1.4.2
        - name: helper
          image: busybox:1.36`

	pr := &MarketImageRewritePostRenderer{
		PullRegistry:     "10.0.0.155:30500",
		SourceRegistries: []string{"10.10.10.10:5000"},
	}
	outBuf, err := pr.Run(bytes.NewBufferString(manifest))
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if pr.RewrittenCount != 1 {
		t.Fatalf("RewrittenCount = %d, want 1", pr.RewrittenCount)
	}
	if len(pr.Resolved) != 2 {
		t.Fatalf("len(Resolved) = %d, want 2", len(pr.Resolved))
	}
	if !strings.Contains(outBuf.String(), "10.0.0.155:30500/app/seata-server:1.4.2") {
		t.Fatalf("expected rewritten seata image in output:\n%s", outBuf.String())
	}
	if !strings.Contains(outBuf.String(), "busybox:1.36") {
		t.Fatalf("expected unchanged busybox image in output:\n%s", outBuf.String())
	}
}

func TestMarketAlignValuesForCluster(t *testing.T) {
	// 1. Nacos namespace 对齐（未指定 namespaceValueKey 但 values 含 string "namespace"）
	nacosVals := map[string]interface{}{
		"namespace":    "nacos-default",
		"replicaCount": 3,
		"image": map[string]interface{}{
			"registry":   "harbor.example.com",
			"repository": "bitnami/nacos-server",
		},
	}
	alignedNacos, changed := AlignValuesForCluster(
		nacosVals, "", "prod-middleware",
		[]string{"harbor.example.com"}, "10.0.0.155:30500", true,
	)
	if !changed {
		t.Fatalf("expected nacos values to report changed=true")
	}
	if alignedNacos["namespace"] != "prod-middleware" {
		t.Fatalf("alignedNacos[namespace] = %v, want prod-middleware", alignedNacos["namespace"])
	}
	if nacosVals["namespace"] != "nacos-default" {
		t.Fatalf("original values mutated: %v", nacosVals["namespace"])
	}
	imgMap := alignedNacos["image"].(map[string]interface{})
	if imgMap["registry"] != "10.0.0.155:30500" {
		t.Fatalf("aligned registry = %v, want 10.0.0.155:30500", imgMap["registry"])
	}

	// 2. MeterSphere common.imagePrefix 递归替换 + 显式 namespaceValueKey
	msVals := map[string]interface{}{
		"common": map[string]interface{}{
			"imagePrefix":  "harbor.example.com/metersphere",
			"storageClass": "managed-nfs-storage",
		},
		"extraImages": []interface{}{
			"harbor.example.com/kubernetes/kubectl:1.28",
			map[string]interface{}{
				"image": "10.0.0.155:30500/metersphere/unchanged:v1",
			},
		},
	}
	alignedMS, changedMS := AlignValuesForCluster(
		msVals, "namespace", "metersphere-prod",
		[]string{"harbor.example.com/"}, "10.0.0.155:30500/", true,
	)
	if !changedMS {
		t.Fatalf("expected metersphere values changed=true")
	}
	if alignedMS["namespace"] != "metersphere-prod" {
		t.Fatalf("alignedMS[namespace] = %v", alignedMS["namespace"])
	}
	common := alignedMS["common"].(map[string]interface{})
	if common["imagePrefix"] != "10.0.0.155:30500/metersphere" {
		t.Fatalf("common.imagePrefix = %v, want 10.0.0.155:30500/metersphere", common["imagePrefix"])
	}
	extra := alignedMS["extraImages"].([]interface{})
	if extra[0] != "10.0.0.155:30500/kubernetes/kubectl:1.28" {
		t.Fatalf("extraImages[0] = %v", extra[0])
	}

	// 3. 已对齐时再次调用应返回 changed=false
	_, changedAgain := AlignValuesForCluster(
		alignedMS, "namespace", "metersphere-prod",
		[]string{"harbor.example.com"}, "10.0.0.155:30500", true,
	)
	if changedAgain {
		t.Fatalf("expected idempotent second AlignValuesForCluster call to return changed=false")
	}
}

func TestMarketPreflightChecks(t *testing.T) {
	manifest := `apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: ms-data
spec:
  storageClassName: managed-nfs-storage
---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: ms-mysql
spec:
  template:
    spec:
      nodeSelector:
        metersphere: "true"
      containers:
        - name: mysql
          image: mysql:8.0
  volumeClaimTemplates:
    - metadata:
        name: data
      spec:
        storageClassName: managed-nfs-storage
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: ms-role
rules: []
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: ms-rb
  namespace: custom-ns
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: ms-role
subjects: []`

	cs := fake.NewSimpleClientset(
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "openebs-hostpath"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1", Labels: map[string]string{"kubernetes.io/os": "linux"}}},
	)

	res := RunExtendedPreflightChecks(context.Background(), cs, "ms", "metersphere", manifest, []string{"metersphere"})

	if len(res.MissingStorageClasses) != 1 || res.MissingStorageClasses[0] != "managed-nfs-storage" {
		t.Fatalf("MissingStorageClasses = %v, want [managed-nfs-storage]", res.MissingStorageClasses)
	}
	if len(res.AvailableStorageClasses) != 1 || res.AvailableStorageClasses[0] != "openebs-hostpath" {
		t.Fatalf("AvailableStorageClasses = %v, want [openebs-hostpath]", res.AvailableStorageClasses)
	}
	if len(res.RequiredRBACResources) != 2 ||
		res.RequiredRBACResources[0] != "Role/ms/ms-role" ||
		res.RequiredRBACResources[1] != "RoleBinding/custom-ns/ms-rb" {
		t.Fatalf("RequiredRBACResources = %v", res.RequiredRBACResources)
	}

	checkMap := make(map[string]MarketPreflightCheck)
	for _, c := range res.Checks {
		checkMap[c.Name] = c
	}

	scCheck, ok := checkMap["storage_class"]
	if !ok || scCheck.Status != "warn" || !strings.Contains(scCheck.Message, "managed-nfs-storage") || !strings.Contains(scCheck.Message, "openebs-hostpath") {
		t.Fatalf("unexpected storage_class check: %+v", scCheck)
	}
	naCheck, ok := checkMap["node_affinity"]
	if !ok || naCheck.Status != "warn" || !strings.Contains(naCheck.Message, "metersphere") {
		t.Fatalf("unexpected node_affinity check: %+v", naCheck)
	}
	rbacCheck, ok := checkMap["rbac_resources"]
	if !ok || rbacCheck.Status != "warn" || !strings.Contains(rbacCheck.Message, "非超级管理员部署将被安全策略拦截") {
		t.Fatalf("unexpected rbac_resources check: %+v", rbacCheck)
	}

	// Pass + non-nil slices check
	passCS := fake.NewSimpleClientset(
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "openebs-hostpath"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1", Labels: map[string]string{"metersphere": "true"}}},
	)
	passManifest := `apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: data
spec:
  storageClassName: openebs-hostpath`
	passRes := RunExtendedPreflightChecks(context.Background(), passCS, "ms", "metersphere", passManifest, []string{"metersphere"})
	if passRes.MissingStorageClasses == nil || passRes.RequiredRBACResources == nil || passRes.Checks == nil {
		t.Fatalf("expected all slices non-nil: %+v", passRes)
	}
	if len(passRes.MissingStorageClasses) != 0 || len(passRes.RequiredRBACResources) != 0 {
		t.Fatalf("expected empty missing SC and RBAC: %+v", passRes)
	}
	passMap := make(map[string]MarketPreflightCheck)
	for _, c := range passRes.Checks {
		passMap[c.Name] = c
	}
	if passMap["storage_class"].Status != "pass" || passMap["node_affinity"].Status != "pass" {
		t.Fatalf("expected pass checks, got %+v", passRes.Checks)
	}
}

func TestMarketImageRewriteCRDAndHelper(t *testing.T) {
	manifest := strings.Join([]string{
		`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: vmagents.operator.victoriametrics.com
spec:
  group: operator.victoriametrics.com
  names:
    kind: VMAgent
  versions:
    - name: v1beta1
      schema:
        openAPIV3Schema:
          properties:
            spec:
              properties:
                image:
                  properties:
                    repository:
                      type: string
                    tag:
                      type: string
                  type: object`,
		`apiVersion: operator.victoriametrics.com/v1beta1
kind: VMAgent
metadata:
  name: vmks-agent
spec:
  image:
    repository: harbor.example.com/victoriametrics/vmagent
    tag: v1.142.0
    pullPolicy: IfNotPresent
  configReloaderImage: harbor.example.com/prometheus-operator/prometheus-config-reloader:v0.78.0
  initContainers:
    - name: wait-init
      image: harbor.example.com/kubernetes/busybox:1.36
  containers:
    - name: extra-sidecar
      image: custom/override-sidecar:1.0`,
		`apiVersion: operator.victoriametrics.com/v1beta1
kind: VMCluster
metadata:
  name: vmks-cluster
spec:
  vmstorage:
    image:
      repository: harbor.example.com/victoriametrics/vmstorage
      tag: v1.142.0-cluster
  vmselect:
    image:
      repository: harbor.example.com/victoriametrics/vmselect
      tag: v1.142.0-cluster
  vminsert:
    image:
      repository: harbor.example.com/victoriametrics/vminsert
      tag: v1.142.0-cluster`,
		`apiVersion: operator.victoriametrics.com/v1beta1
kind: VMAlert
metadata:
  name: vmks-alert
spec:
  image: harbor.example.com/victoriametrics/vmalert:v1.142.0
  configReloaderImage:
    repository: harbor.example.com/victoriametrics/config-reloader
    tag: v0.18.0`,
		`apiVersion: operator.victoriametrics.com/v1beta1
kind: VMAlertmanager
metadata:
  name: vmks-am
spec:
  image:
    repository: harbor.example.com/prom/alertmanager
    tag: v0.27.0`,
		`apiVersion: operator.victoriametrics.com/v1beta1
kind: VMAuth
metadata:
  name: vmks-auth
spec:
  image: harbor.example.com/victoriametrics/vmauth:v1.142.0`,
		`apiVersion: operator.victoriametrics.com/v1beta1
kind: VMSingle
metadata:
  name: vmks-single
spec:
  image:
    repository: harbor.example.com/victoriametrics/vmsingle
    tag: v1.142.0`,
		`apiVersion: opentelemetry.io/v1beta1
kind: OpenTelemetryCollector
metadata:
  name: otel
spec:
  image: otel/opentelemetry-collector-contrib:0.153.0`,
		`apiVersion: opentelemetry.io/v1alpha1
kind: Instrumentation
metadata:
  name: my-instrumentation
spec:
  java:
    image: harbor.example.com/otel/autoinstrumentation-java:2.28.1
  nodejs:
    image: harbor.example.com/otel/autoinstrumentation-nodejs:0.53.0
  python:
    image: harbor.example.com/otel/autoinstrumentation-python:0.48b0
  dotnet:
    image: harbor.example.com/otel/autoinstrumentation-dotnet:1.7.0
  go:
    image: harbor.example.com/otel/autoinstrumentation-go:v0.16.0-alpha`,
		`apiVersion: custom.example.io/v1
kind: CustomStackComponent
metadata:
  name: custom-comp
spec:
  image: harbor.example.com/apps/custom-runner:v2.1.0
  helper:
    image:
      repository: harbor.example.com/apps/helper
      tag: v1.0.0
  unmatched:
    image: public.example.org/untouched/demo:1.0.0`,
	}, "\n---\n")

	artifacts := []store.MarketImageArtifact{
		{
			SourceImage: "otel/opentelemetry-collector-contrib:0.153.0",
			ImageTag:    "0.153.0",
		},
	}
	overrides := map[string]string{
		"custom/override-sidecar:1.0":                            "10.0.0.155:30500/kubernetes/override-sidecar:1.1",
		"harbor.example.com/victoriametrics/vmselect:v1.142.0-cluster": "10.0.0.155:30500/victoriametrics/vmselect:v1.142.1-hotfix",
	}

	outYAML, resolved, count, err := RewriteManifestImages(
		manifest,
		"10.0.0.155:30500",
		"kubernetes",
		[]string{"harbor.example.com"},
		artifacts,
		overrides,
	)
	if err != nil {
		t.Fatalf("RewriteManifestImages failed: %v", err)
	}
	if count != 20 {
		t.Fatalf("count = %d, want 20; resolved=%+v", count, resolved)
	}
	if len(resolved) != 20 {
		t.Fatalf("len(resolved) = %d, want 20; resolved=%+v", len(resolved), resolved)
	}
	if !strings.Contains(outYAML, "kind: CustomResourceDefinition") {
		t.Fatalf("expected CustomResourceDefinition preserved in YAML")
	}

	expectedSnippets := []string{
		"repository: 10.0.0.155:30500/victoriametrics/vmagent",
		"tag: v1.142.0",
		"configReloaderImage: 10.0.0.155:30500/prometheus-operator/prometheus-config-reloader:v0.78.0",
		"10.0.0.155:30500/kubernetes/busybox:1.36",
		"10.0.0.155:30500/kubernetes/override-sidecar:1.1",
		"repository: 10.0.0.155:30500/victoriametrics/vmstorage",
		"repository: 10.0.0.155:30500/victoriametrics/vmselect",
		"tag: v1.142.1-hotfix",
		"repository: 10.0.0.155:30500/victoriametrics/vminsert",
		"10.0.0.155:30500/victoriametrics/vmalert:v1.142.0",
		"repository: 10.0.0.155:30500/victoriametrics/config-reloader",
		"repository: 10.0.0.155:30500/prom/alertmanager",
		"10.0.0.155:30500/victoriametrics/vmauth:v1.142.0",
		"repository: 10.0.0.155:30500/victoriametrics/vmsingle",
		"image: 10.0.0.155:30500/otel/opentelemetry-collector-contrib:0.153.0",
		"10.0.0.155:30500/otel/autoinstrumentation-java:2.28.1",
		"10.0.0.155:30500/otel/autoinstrumentation-nodejs:0.53.0",
		"10.0.0.155:30500/otel/autoinstrumentation-python:0.48b0",
		"10.0.0.155:30500/otel/autoinstrumentation-dotnet:1.7.0",
		"10.0.0.155:30500/otel/autoinstrumentation-go:v0.16.0-alpha",
		"10.0.0.155:30500/apps/custom-runner:v2.1.0",
		"repository: 10.0.0.155:30500/apps/helper",
		"image: public.example.org/untouched/demo:1.0.0",
	}
	for _, want := range expectedSnippets {
		if !strings.Contains(outYAML, want) {
			t.Fatalf("expected %q in rewritten YAML:\n%s", want, outYAML)
		}
	}
	if strings.Contains(outYAML, "harbor.example.com") {
		t.Fatalf("expected all harbor.example.com refs rewritten, got:\n%s", outYAML)
	}
}

func TestMarketPreflightStackAndNodeCount(t *testing.T) {
	// 1. CheckClusterNodeCountPreflight
	if empty := CheckClusterNodeCountPreflight(1, 0, 0); len(empty) != 0 {
		t.Fatalf("expected empty checks when no node limits set, got %+v", empty)
	}
	failChecks := CheckClusterNodeCountPreflight(1, 2, 3)
	if len(failChecks) != 1 || failChecks[0].Status != "fail" || failChecks[0].Name != "node_count" {
		t.Fatalf("expected fail check, got %+v", failChecks)
	}
	warnChecks := CheckClusterNodeCountPreflight(1, 1, 2)
	if len(warnChecks) != 1 || warnChecks[0].Status != "warn" || warnChecks[0].Name != "node_count" {
		t.Fatalf("expected warn check, got %+v", warnChecks)
	}
	passChecks := CheckClusterNodeCountPreflight(3, 1, 2)
	if len(passChecks) != 1 || passChecks[0].Status != "pass" || passChecks[0].Name != "node_count" {
		t.Fatalf("expected pass check, got %+v", passChecks)
	}

	// 2. CheckStackPreflightConflicts
	cs := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "sh.helm.release.v1.vm.v1",
				Namespace: "prometheus",
				Labels: map[string]string{
					"owner":  "helm",
					"name":   "vm",
					"status": "deployed",
				},
			},
			Type: corev1.SecretType("helm.sh/release.v1"),
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "sh.helm.release.v1.loki-distributed.v2",
				Namespace: "prometheus",
				Labels: map[string]string{
					"owner":  "helm",
					"name":   "loki-distributed",
					"status": "deployed",
				},
			},
			Type: corev1.SecretType("helm.sh/release.v1"),
		},
	)

	warnConflicts := []StackConflictCheckInput{
		{
			Type:         "helm_release",
			Namespace:    "prometheus",
			ReleaseNames: []string{"vm", "promtail", "loki-distributed"},
			Action:       "warn",
			Message:      "检测到旧版 prometheus 监控栈",
		},
		{
			Type:         "helm_release",
			Namespace:    "other-ns",
			ReleaseNames: []string{"vm"},
			Action:       "block",
			Message:      "不应命中",
		},
	}
	checks, blocked := CheckStackPreflightConflicts(context.Background(), cs, warnConflicts)
	if blocked {
		t.Fatalf("expected blocked=false for warn action")
	}
	if len(checks) != 1 || checks[0].Name != "stack_conflict_prometheus" || checks[0].Status != "warn" {
		t.Fatalf("unexpected conflict checks: %+v", checks)
	}
	if !strings.Contains(checks[0].Message, "loki-distributed, vm") {
		t.Fatalf("expected matched release names in message, got %q", checks[0].Message)
	}

	blockConflicts := []StackConflictCheckInput{
		{
			Type:         "helm_release",
			Namespace:    "prometheus",
			ReleaseNames: []string{"vm"},
			Action:       "block",
		},
	}
	bChecks, bBlocked := CheckStackPreflightConflicts(context.Background(), cs, blockConflicts)
	if !bBlocked || len(bChecks) != 1 || bChecks[0].Status != "fail" || bChecks[0].Name != "stack_conflict_prometheus" {
		t.Fatalf("expected blocked fail check, got blocked=%v checks=%+v", bBlocked, bChecks)
	}

	nilChecks, nilBlocked := CheckStackPreflightConflicts(context.Background(), nil, blockConflicts)
	if nilBlocked || len(nilChecks) != 0 {
		t.Fatalf("expected empty non-blocked result for nil client, got blocked=%v checks=%+v", nilBlocked, nilChecks)
	}
}

func TestMarketEnvHintsNodeCountAndMasterIP(t *testing.T) {
	cs := fake.NewSimpleClientset(
		&storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Name: "openebs-hostpath",
				Annotations: map[string]string{
					"storageclass.kubernetes.io/is-default-class": "true",
				},
			},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name: "master1",
				Labels: map[string]string{
					"node-role.kubernetes.io/control-plane": "",
					"kubernetes.io/os":                      "linux",
				},
			},
			Status: corev1.NodeStatus{
				Addresses: []corev1.NodeAddress{
					{Type: corev1.NodeInternalIP, Address: "10.0.0.155"},
				},
			},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name: "worker-1",
				Labels: map[string]string{
					"kubernetes.io/os": "linux",
					"node-pool":        "compute",
				},
			},
			Status: corev1.NodeStatus{
				Addresses: []corev1.NodeAddress{
					{Type: corev1.NodeInternalIP, Address: "10.0.0.156"},
				},
			},
		},
	)

	hints := &MarketClusterEnvHints{
		Cluster:              "test-cluster",
		StorageClasses:       make([]string, 0),
		NodeLabelKeys:        make([]string, 0),
		DetectedNacosServers: make([]string, 0),
		ToolImages:           make([]MarketToolImageHint, 0),
	}
	collectKubeEnvHints(context.Background(), cs, hints)

	if hints.NodeCount != 2 {
		t.Fatalf("NodeCount = %d, want 2", hints.NodeCount)
	}
	if hints.MasterIP != "10.0.0.155" {
		t.Fatalf("MasterIP = %q, want 10.0.0.155", hints.MasterIP)
	}
	if hints.DefaultStorageClass != "openebs-hostpath" {
		t.Fatalf("DefaultStorageClass = %q, want openebs-hostpath", hints.DefaultStorageClass)
	}
	if len(hints.NodeLabelKeys) != 3 {
		t.Fatalf("NodeLabelKeys = %v, want 3 keys", hints.NodeLabelKeys)
	}
}

func TestMarketHelm_AlignChartDefaultsRewritesHookImagesAndSubchartsNonMutating(t *testing.T) {
	ctx := context.Background()
	repo := newStubRegistryRepo()
	s3 := NewMarketS3ServiceWithClient(newFakeMarketS3Client(), "")
	regSvc := NewMarketRegistryService(repo, s3)
	regSvc.allowLoopbackForTest = true
	if _, err := regSvc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "tst-1", RegistryType: "zot",
		PushEndpoint: "127.0.0.1:30500", PullRegistry: "10.0.3.33:30500",
		InsecureHTTP: true, ProjectPrefix: "kubernetes",
	}); err != nil {
		t.Fatal(err)
	}
	eng := NewMarketHelmEngine(repo, s3, regSvc)

	ch := &chart.Chart{
		Metadata: &chart.Metadata{Name: "cert-manager", Version: "1.18.6", AppVersion: "v1.18.6"},
		Values: map[string]interface{}{
			"replicaCount": 1,
			"image": map[string]interface{}{
				"repository": "harbor.example.com/cert-manager/cert-manager-controller",
				"pullPolicy": "IfNotPresent",
			},
			"startupapicheck": map[string]interface{}{
				"image": map[string]interface{}{
					"repository": "harbor.example.com/cert-manager/cert-manager-startupapicheck",
				},
			},
			"overrideTarget": map[string]interface{}{
				"image": map[string]interface{}{
					"repository": "harbor.example.com/cert-manager/cert-manager-cainjector",
				},
			},
		},
		Templates: []*chart.File{
			{
				Name: "templates/deployment.yaml",
				Data: []byte(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: cert-manager
spec:
  replicas: {{ .Values.replicaCount }}
  template:
    spec:
      containers:
        - name: controller
          image: "{{ .Values.image.repository }}:{{ .Chart.AppVersion }}"
        - name: override-check
          image: "{{ .Values.overrideTarget.image.repository }}:{{ .Chart.AppVersion }}"
        - name: subchart-agent
          image: "{{ index .Values "subop" "image" "repository" }}:v0.1.0"
`),
			},
			{
				Name: "templates/startupapicheck-job.yaml",
				Data: []byte(`apiVersion: batch/v1
kind: Job
metadata:
  name: cert-manager-startupapicheck
  annotations:
    "helm.sh/hook": post-install
spec:
  template:
    spec:
      containers:
        - name: startupapicheck
          image: "{{ .Values.startupapicheck.image.repository }}:{{ .Chart.AppVersion }}"
`),
			},
		},
	}
	ch.AddDependency(&chart.Chart{
		Metadata: &chart.Metadata{Name: "subop", Version: "0.1.0"},
		Values: map[string]interface{}{
			"enabled": true,
			"image": map[string]interface{}{
				"repository": "harbor.example.com/victoriametrics/operator",
			},
		},
	})

	userVals := map[string]interface{}{
		"overrideTarget": map[string]interface{}{
			"image": map[string]interface{}{
				"repository": "custom.local/cert-manager/custom-cainjector",
			},
		},
	}
	meta := &ChartStoredMeta{SourceRegistries: []string{"harbor.example.com"}}

	aligned, changed := eng.alignChartValuesForCluster(ctx, "tst-1", "vmks", ch, meta, userVals, nil)
	if !changed {
		t.Fatalf("expected alignChartValuesForCluster to report changed=true")
	}

	// Verify ch.Values and subchart Values were NOT mutated in-place
	if ch.Values["image"].(map[string]interface{})["repository"] != "harbor.example.com/cert-manager/cert-manager-controller" {
		t.Fatalf("parent ch.Values was mutated in place: %+v", ch.Values)
	}
	if ch.Dependencies()[0].Values["image"].(map[string]interface{})["repository"] != "harbor.example.com/victoriametrics/operator" {
		t.Fatalf("subchart Values was mutated in place: %+v", ch.Dependencies()[0].Values)
	}
	// Verify unrelated default keys (like replicaCount / subop.enabled) do NOT bloat aligned values
	if _, hasReplica := aligned["replicaCount"]; hasReplica {
		t.Fatalf("unrelated default key replicaCount should not be copied into aligned values: %+v", aligned)
	}
	// Verify user override wins over chart default
	if got := aligned["overrideTarget"].(map[string]interface{})["image"].(map[string]interface{})["repository"]; got != "custom.local/cert-manager/custom-cainjector" {
		t.Fatalf("expected user override to win, got %v", got)
	}
	// Idempotent second call on aligned values
	if _, changedAgain := eng.alignChartValuesForCluster(ctx, "tst-1", "vmks", ch, meta, aligned, nil); changedAgain {
		t.Fatalf("expected second alignChartValuesForCluster call to be idempotent (changed=false)")
	}

	// Render with PostRenderer (which Helm skips for rel.Hooks) and confirm hook Job still uses rewritten pull_registry
	pr := eng.buildImageRewritePostRenderer(ctx, "tst-1", ch, meta, nil, nil, nil, nil)
	manifest, fullWithHooks, err := eng.renderDryRunManifestWithHooks(nil, "tst-1", "install", "vmks", "cert-manager", ch, aligned, pr)
	if err != nil {
		t.Fatalf("renderDryRunManifestWithHooks failed: %v", err)
	}
	for _, wantImg := range []string{
		"10.0.3.33:30500/cert-manager/cert-manager-controller:v1.18.6",
		"10.0.3.33:30500/victoriametrics/operator:v0.1.0",
		"custom.local/cert-manager/custom-cainjector:v1.18.6",
	} {
		if !strings.Contains(manifest, wantImg) {
			t.Fatalf("expected regular manifest to contain %q, got:\n%s", wantImg, manifest)
		}
	}
	const wantHookImg = "10.0.3.33:30500/cert-manager/cert-manager-startupapicheck:v1.18.6"
	if !strings.Contains(fullWithHooks, wantHookImg) {
		t.Fatalf("expected hook Job in fullRendered to contain %q, got:\n%s", wantHookImg, fullWithHooks)
	}
	if strings.Contains(fullWithHooks, "harbor.example.com/") {
		t.Fatalf("expected zero leftover harbor.example.com references in rendered manifests + hooks:\n%s", fullWithHooks)
	}
}
