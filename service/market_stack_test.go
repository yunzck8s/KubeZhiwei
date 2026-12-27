package service

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/registry"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/yaml"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

type fakeStackExec struct {
	mu             sync.Mutex
	kubeClient     kubernetes.Interface
	dynClient      *dynamicfake.FakeDynamicClient
	mapper         meta.RESTMapper
	installCalls   map[string]int
	upgradeCalls   map[string]int
	installedOrder []string
	uninstallOrder []string
	failRel        string
	failErr        error
	installedRel   map[string]*release.Release
	waitCalls      int
}

func newFakeStackExec(kubeClient kubernetes.Interface) *fakeStackExec {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = appsv1.AddToScheme(scheme)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		{Group: "cert-manager.io", Version: "v1", Resource: "issuers"}:      "IssuerList",
		{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}: "CertificateList",
	})
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{
		{Group: "", Version: "v1"},
		{Group: "apps", Version: "v1"},
		{Group: "cert-manager.io", Version: "v1"},
	})
	mapper.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Secret"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Service"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Endpoints"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Group: "cert-manager.io", Version: "v1", Kind: "Issuer"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Group: "cert-manager.io", Version: "v1", Kind: "Certificate"}, meta.RESTScopeNamespace)
	return &fakeStackExec{
		kubeClient:   kubeClient,
		dynClient:    dyn,
		mapper:       mapper,
		installCalls: make(map[string]int),
		upgradeCalls: make(map[string]int),
		installedRel: make(map[string]*release.Release),
	}
}

func (f *fakeStackExec) GetKubeClient(_ string) (kubernetes.Interface, error) {
	return f.kubeClient, nil
}

func (f *fakeStackExec) GetDynamicAndMapper(_ string) (dynamic.Interface, meta.RESTMapper, error) {
	return f.dynClient, f.mapper, nil
}

func (f *fakeStackExec) GetHelmRelease(_, namespace, releaseName string) (*release.Release, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rel, ok := f.installedRel[namespace+"/"+releaseName]; ok {
		return rel, nil
	}
	return nil, errors.New("not found")
}

func (f *fakeStackExec) InstallHelmChart(_ context.Context, _ *MarketHelmEngine, req MarketDeployRequest, ch *chart.Chart, logFn func(string)) (*release.Release, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRel != "" && req.ReleaseName == f.failRel {
		return nil, f.failErr
	}
	f.installCalls[req.ReleaseName]++
	f.installedOrder = append(f.installedOrder, req.ReleaseName)
	if logFn != nil {
		logFn("installed " + req.ReleaseName + " with values: " + strings.ReplaceAll(req.ValuesYAML, "\n", " "))
	}
	rel := &release.Release{
		Name:      req.ReleaseName,
		Namespace: req.Namespace,
		Version:   1,
		Chart:     ch,
		Info:      &release.Info{Status: release.StatusDeployed},
	}
	f.installedRel[req.Namespace+"/"+req.ReleaseName] = rel
	return rel, nil
}

func (f *fakeStackExec) UpgradeHelmChart(_ context.Context, _ *MarketHelmEngine, req MarketDeployRequest, ch *chart.Chart, logFn func(string)) (*release.Release, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRel != "" && req.ReleaseName == f.failRel {
		return nil, f.failErr
	}
	f.upgradeCalls[req.ReleaseName]++
	if logFn != nil {
		logFn("upgraded " + req.ReleaseName)
	}
	prev := f.installedRel[req.Namespace+"/"+req.ReleaseName]
	ver := 2
	if prev != nil {
		ver = prev.Version + 1
	}
	rel := &release.Release{
		Name:      req.ReleaseName,
		Namespace: req.Namespace,
		Version:   ver,
		Chart:     ch,
		Info:      &release.Info{Status: release.StatusDeployed},
	}
	f.installedRel[req.Namespace+"/"+req.ReleaseName] = rel
	return rel, nil
}

func (f *fakeStackExec) UninstallHelmRelease(ctx context.Context, _, namespace, releaseName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uninstallOrder = append(f.uninstallOrder, releaseName)
	delete(f.installedRel, namespace+"/"+releaseName)
	if !isNilK8sClient(f.kubeClient) {
		if secs, err := f.kubeClient.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{}); err == nil {
			for _, sec := range secs.Items {
				if sec.Labels["owner"] == "helm" && sec.Labels["name"] == releaseName {
					_ = f.kubeClient.CoreV1().Secrets(namespace).Delete(ctx, sec.Name, metav1.DeleteOptions{})
				}
			}
		}
	}
	return nil
}

func (f *fakeStackExec) WaitConditions(_ context.Context, _ kubernetes.Interface, _ dynamic.Interface, _ meta.RESTMapper, _ string, _ *MarketStackWaitSpec, logFn func(string)) error {
	f.mu.Lock()
	f.waitCalls++
	f.mu.Unlock()
	if logFn != nil {
		logFn("wait conditions satisfied")
	}
	return nil
}

func buildVMKSLikeStackBundleTarGZ(t *testing.T, dir string, withSecretParam bool) string {
	t.Helper()
	rawBundle, err := os.ReadFile(filepath.Join("..", "docs", "examples", "vmks-bundle.yaml"))
	if err != nil {
		t.Fatalf("read vmks-bundle.yaml: %v", err)
	}
	var spec MarketStackSpec
	if err := yaml.Unmarshal(rawBundle, &spec); err != nil {
		t.Fatalf("unmarshal vmks-bundle.yaml: %v", err)
	}
	if withSecretParam {
		spec.Parameters = append(spec.Parameters, MarketStackParamSpec{
			Name:    "alert_api_token",
			Label:   "告警令牌",
			Type:    "secret",
			Default: "",
		})
		for i := range spec.Steps {
			if spec.Steps[i].ID == "vmks" {
				if spec.Steps[i].ValueBindings == nil {
					spec.Steps[i].ValueBindings = map[string]string{}
				}
				spec.Steps[i].ValueBindings["alertmanager.token"] = "${params.alert_api_token}"
			}
		}
	}
	specBytes, err := yaml.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}

	cmImgTar := filepath.Join(dir, "cert-manager-amd64.tar")
	writeTestImageTar(t, cmImgTar, "harbor.example.com/middle/cert-manager:v1.18.6", "amd64")
	cmImgBytes, _ := os.ReadFile(cmImgTar)

	otelImgTar := filepath.Join(dir, "otel-java-amd64.tar")
	writeTestImageTar(t, otelImgTar, "harbor.example.com/middle/otel-java:1.0.0", "amd64")
	otelImgBytes, _ := os.ReadFile(otelImgTar)

	entries := []tarEntrySpec{
		{name: "vmks/bundle.yaml", body: string(specBytes)},
		{name: "vmks/install.sh", body: "#!/bin/sh\necho legacy-script-must-be-stripped\n"},
		{name: "vmks/images/cert-manager-amd64.tar", body: string(cmImgBytes)},
		{name: "vmks/images/otel-java-amd64.tar", body: string(otelImgBytes)},
	}

	addChart := func(chartPath, chartName, chartVer, appVer, valuesYAML, tplExtra string) {
		if valuesYAML == "" {
			valuesYAML = "global:\n  imageRegistry: docker.io\n"
		}
		entries = append(entries,
			tarEntrySpec{
				name: fmt.Sprintf("vmks/%s/Chart.yaml", chartPath),
				body: fmt.Sprintf("apiVersion: v2\nname: %s\nversion: %s\nappVersion: %s\n", chartName, chartVer, appVer),
			},
			tarEntrySpec{
				name: fmt.Sprintf("vmks/%s/values.yaml", chartPath),
				body: valuesYAML,
			},
			tarEntrySpec{
				name: fmt.Sprintf("vmks/%s/templates/cm.yaml", chartPath),
				body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}-cfg\ndata:\n  chart: " + chartName + "\n" + tplExtra,
			},
		)
	}

	// cert-manager 携带前导 v（v1.18.6），验证 allowVPrefix=true 归一化
	addChart("cert-manager", "cert-manager", "v1.18.6", "v1.18.6", "", "  img: harbor.example.com/middle/cert-manager:v1.18.6\n")
	addChart("prometheus-operator-crds", "prometheus-operator-crds", "18.0.0", "0.80.0", "", "")
	addChart("victoria-metrics-k8s-stack", "victoria-metrics-k8s-stack", "0.35.0", "v1.142.0",
		"global:\n  imageRegistry: docker.io\ngrafana:\n  persistence:\n    storageClassName: \"\"\nalertmanager:\n  token: \"\"\n",
		"  strictAntiAffinity: {{ .Values.vmcluster.strictAntiAffinity | default \"unset\" }}\n  registry: {{ .Values.global.imageRegistry }}\n  sc: {{ .Values.grafana.persistence.storageClassName | default \"\" }}\n---\napiVersion: v1\nkind: Secret\nmetadata:\n  name: {{ .Release.Name }}-secret\nstringData:\n  token: {{ .Values.alertmanager.token | default \"none\" }}\n")
	addChart("victoria-metrics-alert", "victoria-metrics-alert", "0.14.0", "v1.142.0", "", "")
	addChart("kubernetes-event-exporter", "kubernetes-event-exporter", "3.4.0", "1.7.0", "", "")
	addChart("opentelemetry-operator", "opentelemetry-operator", "0.80.0", "0.119.0", "", "")
	addChart("node-problem-detector", "node-problem-detector", "2.3.14", "0.8.20", "", "")
	addChart("victoria-logs-cluster", "victoria-logs-cluster", "0.4.0", "1.18.0", "", "")

	addKustomize := func(relPath, resName, body string) {
		entries = append(entries,
			tarEntrySpec{
				name: fmt.Sprintf("vmks/%s/kustomization.yaml", relPath),
				body: fmt.Sprintf("apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - %s.yaml\n", resName),
			},
			tarEntrySpec{
				name: fmt.Sprintf("vmks/%s/%s.yaml", relPath, resName),
				body: body,
			},
		)
	}

	addKustomize("kustomize/cert-manager-pki", "issuer", "apiVersion: cert-manager.io/v1\nkind: Issuer\nmetadata:\n  name: selfsigned-issuer\nspec:\n  selfSigned: {}\n")
	addKustomize("kustomize/webhoos-svc", "ep", "apiVersion: v1\nkind: Endpoints\nmetadata:\n  name: vmks-webhook-svc\nsubsets:\n  - addresses:\n      - ip: ${MASTER_IP}\n")
	addKustomize("kustomize/grafana-dashboard", "dash", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: grafana-dash-extra\ndata:\n  ok: \"true\"\n")
	addKustomize("kustomize/external-exporters", "ext", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ext-exporters\ndata:\n  enabled: \"true\"\n")
	addKustomize("kustomize/otel-java", "otel", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: otel-java-cfg\ndata:\n  img: harbor.example.com/middle/otel-java:1.0.0\n")

	bundlePath := filepath.Join(dir, "vmks-stack-1.0.0.tar.gz")
	writeTestTarGZ(t, bundlePath, entries)
	return bundlePath
}

func TestMarketStack_ParsePreviewDeployRetryUninstallAndRBAC(t *testing.T) {
	ctx := context.Background()
	ociSrv := httptest.NewServer(registry.New())
	defer ociSrv.Close()
	ou, _ := url.Parse(ociSrv.URL)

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

	dir := t.TempDir()
	bundlePath := buildVMKSLikeStackBundleTarGZ(t, dir, true)

	// 1. Dry-Run 预检与解析入库 13 步 VMKS Stack 离线包（含重复上传返回校验）
	dryRes, err := svc.ProcessUploadedArchive(ctx, bundlePath, "vmks-stack-1.0.0.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{DryRun: true}, "tester")
	if err != nil {
		t.Fatalf("ProcessUploadedArchive(stack dry-run) failed: %v", err)
	}
	if dryRes.PackageFormat != "stack" || dryRes.PackageKind != "stack" || len(dryRes.StackSpec) == 0 {
		t.Fatalf("expected dry-run stack PackageKind/StackSpec populated, got %+v", dryRes)
	}
	upRes, err := svc.ProcessUploadedArchive(ctx, bundlePath, "vmks-stack-1.0.0.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatalf("ProcessUploadedArchive(stack) failed: %v", err)
	}
	if upRes.PackageFormat != "stack" || upRes.PackageKind != "stack" || len(upRes.StackSpec) == 0 || upRes.ChartVersion != "1.0.0" {
		t.Fatalf("unexpected upload result: %+v", upRes)
	}
	dupRes, err := svc.ProcessUploadedArchive(ctx, bundlePath, "vmks-stack-1.0.0.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatalf("ProcessUploadedArchive(stack duplicate) failed: %v", err)
	}
	if !dupRes.AlreadyExists || dupRes.PackageKind != "stack" || len(dupRes.StackSpec) == 0 {
		t.Fatalf("expected duplicate stack upload to return PackageKind/StackSpec, got %+v", dupRes)
	}
	detail, err := svc.GetAppDetail(ctx, upRes.AppID)
	if err != nil {
		t.Fatalf("GetAppDetail failed: %v", err)
	}
	charts := detail["charts"].([]MarketChartVersionView)
	if len(charts) != 1 || charts[0].PackageKind != "stack" || charts[0].StackAssetsKey == "" || len(charts[0].StackSpec) == 0 {
		t.Fatalf("expected stack chart view fields populated, got %+v", charts)
	}
	// 验证顶层 install.sh 未打包进 stack-assets.tar.gz
	cv, err := repo.GetChartVersion(ctx, charts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	assetsMap, err := svc.loadStackAssets(ctx, cv)
	if err != nil {
		t.Fatal(err)
	}
	for k := range assetsMap {
		if strings.Contains(k, "install.sh") {
			t.Fatalf("stack-assets.tar.gz must strip top-level install.sh, found %q", k)
		}
	}

	// 2. 配置 1 节点集群（NodeCount=1, MasterIP=10.0.0.88, DefaultSC=openebs-hostpath, 存在冲突 Release vm）
	kubeClient := fake.NewSimpleClientset(
		&storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "openebs-hostpath",
				Annotations: map[string]string{"storageclass.kubernetes.io/is-default-class": "true"},
			},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-1", Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""}},
			Status:     corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.88"}}},
		},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vmks"}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "sh.helm.release.v1.vm.v1",
				Namespace: "prometheus",
				Labels:    map[string]string{"owner": "helm", "name": "vm", "status": "deployed"},
			},
			Type: corev1.SecretType("helm.sh/release.v1"),
		},
	)
	execStub := newFakeStackExec(kubeClient)
	prevExec := stackExecOverride
	stackExecOverride = execStub
	t.Cleanup(func() { stackExecOverride = prevExec })

	saPrincipal := &store.Principal{IsSuperAdmin: true, User: store.UserSummary{Username: "admin"}}
	secretToken := "SuperSecretStackToken!999"

	// 3. PreviewStack 验证：
	// - 1 节点 => strictAntiAffinity: false, node_count warn
	// - prometheus 命名空间存在 vm => stack_conflict_prometheus fail (action=block) 且 Blocked=true + Conflicts 返回 allow_guided_cleanup
	// - ${MASTER_IP} 替换至 webhook-svc Kustomize 清单
	// - otel-java 未启用 => otel-java-amd64.tar 不出现在 ResolvedImages 中
	// - ResolvedImages 标注 sync_source
	// - Secret data 与 type: secret 参数均脱敏
	prevResp, err := svc.PreviewStack(ctx, MarketStackPreviewRequest{
		Cluster:        "default",
		Namespace:      "vmks",
		InstanceName:   "vmks-prod",
		AppID:          upRes.AppID,
		ChartVersionID: charts[0].ID,
		Params: map[string]interface{}{
			"alert_api_token": secretToken,
		},
	}, saPrincipal)
	if err != nil {
		t.Fatalf("PreviewStack failed: %v", err)
	}
	if !prevResp.Blocked || len(prevResp.Steps) != 13 {
		t.Fatalf("unexpected preview response: blocked=%v steps=%d", prevResp.Blocked, len(prevResp.Steps))
	}
	var hasNodeWarn, hasConflictFail bool
	for _, chk := range prevResp.PreflightChecks {
		if chk.Name == "node_count" && chk.Status == "warn" {
			hasNodeWarn = true
		}
		if chk.Name == "stack_conflict_prometheus" && chk.Status == "fail" {
			hasConflictFail = true
		}
	}
	if !hasNodeWarn || !hasConflictFail {
		t.Fatalf("expected node_count warn and stack_conflict_prometheus fail, got %+v", prevResp.PreflightChecks)
	}
	if len(prevResp.Conflicts) != 1 || prevResp.Conflicts[0].Namespace != "prometheus" || !prevResp.Conflicts[0].AllowGuidedCleanup || len(prevResp.Conflicts[0].ExistingReleases) != 1 || prevResp.Conflicts[0].ExistingReleases[0] != "vm" {
		t.Fatalf("unexpected preview conflicts: %+v", prevResp.Conflicts)
	}
	var hasS3Archive bool
	for _, img := range prevResp.ResolvedImages {
		if img.SyncSource == "s3_archive" {
			hasS3Archive = true
			break
		}
	}
	if !hasS3Archive {
		t.Fatalf("expected ResolvedImages annotated with sync_source=s3_archive, got %+v", prevResp.ResolvedImages)
	}
	var vmksStep, webhookStep, otelStep MarketStackStepPreview
	for _, st := range prevResp.Steps {
		switch st.StepID {
		case "vmks":
			vmksStep = st
		case "webhook-svc":
			webhookStep = st
		case "otel-java":
			otelStep = st
		}
	}
	if !strings.Contains(vmksStep.EffectiveValuesYAML, "strictAntiAffinity: false") {
		t.Fatalf("expected strictAntiAffinity: false on 1-node cluster, got:\n%s", vmksStep.EffectiveValuesYAML)
	}
	if strings.Contains(vmksStep.EffectiveValuesYAML, secretToken) || strings.Contains(vmksStep.RenderedManifest, secretToken) || strings.Contains(vmksStep.ManifestDiff, secretToken) {
		t.Fatalf("PreviewStack leaked secret param in vmks step!")
	}
	if !strings.Contains(webhookStep.RenderedManifest, "ip: 10.0.0.88") {
		t.Fatalf("expected MASTER_IP substituted in webhook-svc manifest, got:\n%s", webhookStep.RenderedManifest)
	}
	if otelStep.Enabled {
		t.Fatalf("expected otel-java step disabled by default")
	}
	for _, img := range prevResp.ResolvedImages {
		if strings.Contains(img.SourceImage, "otel-java") {
			t.Fatalf("disabled otel-java image must be filtered out of ResolvedImages: %+v", prevResp.ResolvedImages)
		}
	}

	// 4. 非超管缺少 cluster.crd.write 时预览包含 upgrade_crds/CRD 的 Stack 必须被 403 拒绝
	nsOnlyPrincipal := &store.Principal{
		User: store.UserSummary{Username: "ns-dev"},
		ClusterGrants: map[string]*store.ClusterGrant{
			"default": {
				NamespacePermissions: map[string][]string{
					"vmks": {"helm.read", "helm.write"},
				},
			},
		},
	}
	if _, err := svc.PreviewStack(ctx, MarketStackPreviewRequest{
		Cluster: "default", Namespace: "vmks", InstanceName: "vmks-prod", AppID: upRes.AppID, ChartVersionID: charts[0].ID,
	}, nsOnlyPrincipal); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for non-super-admin without cluster.crd.write, got %v", err)
	}

	// 4b. 存在阻塞冲突 Release 时 StartStackDeploy 必须返回 ErrMarketConflict，引导清理后解除阻塞
	if _, err := svc.StartStackDeploy(ctx, MarketStackDeployRequest{
		Cluster: "default", Namespace: "vmks", InstanceName: "vmks-prod",
		AppID: upRes.AppID, ChartVersionID: charts[0].ID,
		Params: map[string]interface{}{"alert_api_token": secretToken},
	}, saPrincipal, "u-admin", "admin"); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict when blocking conflict release exists, got %v", err)
	}
	cleanRes, err := svc.CleanupStackConflicts(ctx, MarketStackConflictCleanupRequest{
		AppID: upRes.AppID, ChartVersionID: charts[0].ID, Cluster: "default",
		Namespace: "prometheus", ReleaseNames: []string{"vm"}, Confirm: true,
	}, saPrincipal, "u-admin", "admin")
	if err != nil || len(cleanRes.Cleaned) != 1 || cleanRes.Cleaned[0] != "vm" {
		t.Fatalf("CleanupStackConflicts failed: res=%+v err=%v", cleanRes, err)
	}
	execStub.mu.Lock()
	execStub.uninstallOrder = nil
	execStub.mu.Unlock()

	// 5. StartStackDeploy：注入第 3 步 prom-operator-crds 失败，验证停机保留已成功步骤且密钥脱敏
	execStub.failRel = "prom-operator-crds"
	execStub.failErr = fmt.Errorf("simulated crd failure token=%s", secretToken)
	instView, err := svc.StartStackDeploy(ctx, MarketStackDeployRequest{
		Cluster:        "default",
		Namespace:      "vmks",
		InstanceName:   "vmks-prod",
		AppID:          upRes.AppID,
		ChartVersionID: charts[0].ID,
		Params: map[string]interface{}{
			"alert_api_token": secretToken,
		},
	}, saPrincipal, "u-admin", "admin")
	if err != nil {
		t.Fatalf("StartStackDeploy failed: %v", err)
	}

	failedView := waitStackTerminalStatus(t, svc, instView.ID, saPrincipal, 5*time.Second)
	if failedView.Status != "failed" {
		t.Fatalf("expected failed stack status, got %+v", failedView)
	}
	if failedView.Params["alert_api_token"] != RedactedSecretPlaceholder {
		t.Fatalf("expected redacted secret param in view, got %#v", failedView.Params["alert_api_token"])
	}
	if strings.Contains(failedView.LastError, secretToken) {
		t.Fatalf("LastError leaked secret param: %s", failedView.LastError)
	}
	stepStatusMap := make(map[string]MarketStackStepRunView)
	for _, sr := range failedView.Steps {
		stepStatusMap[sr.StepID] = sr
		if strings.Contains(sr.LogText, secretToken) || strings.Contains(sr.ErrorText, secretToken) {
			t.Fatalf("step %s leaked secret param in logs/errors", sr.StepID)
		}
	}
	if stepStatusMap["cert-manager"].Status != "succeeded" || stepStatusMap["cert-manager-pki"].Status != "succeeded" {
		t.Fatalf("expected steps 1-2 succeeded, got %+v / %+v", stepStatusMap["cert-manager"], stepStatusMap["cert-manager-pki"])
	}
	if stepStatusMap["prom-operator-crds"].Status != "failed" || stepStatusMap["vmks"].Status != "pending" {
		t.Fatalf("expected step 3 failed and step 4 pending, got %+v / %+v", stepStatusMap["prom-operator-crds"], stepStatusMap["vmks"])
	}
	if len(stepStatusMap["cert-manager-pki"].AppliedObjects) != 1 {
		t.Fatalf("expected 1 SSA applied object recorded on cert-manager-pki, got %+v", stepStatusMap["cert-manager-pki"].AppliedObjects)
	}

	// 6. RetryStackInstance：清除故障并断点续装，验证已成功的 cert-manager 不会被重复安装
	execStub.mu.Lock()
	execStub.failRel = ""
	execStub.failErr = nil
	execStub.mu.Unlock()

	retriedView, err := svc.RetryStackInstance(ctx, instView.ID, MarketStackRetryRequest{}, saPrincipal, "u-admin", "admin")
	if err != nil {
		t.Fatalf("RetryStackInstance failed: %v", err)
	}
	deployedView := waitStackTerminalStatus(t, svc, retriedView.ID, saPrincipal, 5*time.Second)
	if deployedView.Status != "deployed" {
		t.Fatalf("expected deployed status after retry, got %+v", deployedView)
	}
	if execStub.installCalls["cert-manager"] != 1 {
		t.Fatalf("expected cert-manager NOT to be re-installed on retry (count=1), got %d", execStub.installCalls["cert-manager"])
	}
	if execStub.installCalls["prom-operator-crds"] != 1 || execStub.installCalls["vmks"] != 1 {
		t.Fatalf("expected remaining enabled steps executed once: %+v", execStub.installCalls)
	}

	// 7. RBAC 读/写隔离及按 app slug 查询验证
	if slugList, err := svc.ListStackInstancesScoped(ctx, "default", "", "vmks-stack", saPrincipal); err != nil || len(slugList) != 1 || slugList[0].ID != instView.ID {
		t.Fatalf("expected slug query to return 1 stack instance %s, got len=%d err=%v", instView.ID, len(slugList), err)
	}
	otherNSReader := &store.Principal{
		User: store.UserSummary{Username: "other-ns"},
		ClusterGrants: map[string]*store.ClusterGrant{
			"default": {NamespacePermissions: map[string][]string{"other": {"helm.read", "helm.write"}}},
		},
	}
	if _, err := svc.GetStackInstanceScoped(ctx, instView.ID, otherNSReader); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden on unauthorized GetStackInstanceScoped, got %v", err)
	}
	if list, err := svc.ListStackInstancesScoped(ctx, "default", "", "", otherNSReader); err != nil || len(list) != 0 {
		t.Fatalf("expected empty scoped list for other-ns user, got len=%d err=%v", len(list), err)
	}
	if err := svc.UninstallStackInstance(ctx, instView.ID, otherNSReader, "u-other", "other-ns"); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden on unauthorized UninstallStackInstance, got %v", err)
	}
	// 非超管具备全部 helm.write 但无 cluster.crd.write，卸载含 CRD 的 helm release 须被拦截
	nsWriterNoCRD := &store.Principal{
		User: store.UserSummary{Username: "ns-writer"},
		ClusterGrants: map[string]*store.ClusterGrant{
			"default": {NamespacePermissions: map[string][]string{"*": {"helm.read", "helm.write"}}},
		},
	}
	execStub.mu.Lock()
	execStub.installedRel["vmks/cert-manager"].Manifest = "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: certificates.cert-manager.io\n"
	execStub.mu.Unlock()
	if err := svc.UninstallStackInstance(ctx, instView.ID, nsWriterNoCRD, "u-ns", "ns-writer"); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden when non-super-admin without cluster.crd.write uninstalls CRD helm release, got %v", err)
	}
	if len(execStub.uninstallOrder) != 0 {
		t.Fatalf("expected no uninstalls executed after RBAC rejection, got %v", execStub.uninstallOrder)
	}
	// 即使拥有 cluster.crd.write，非超管卸载含禁止高危 ClusterRole 的 helm release 仍须拦截
	nsWriterWithCRD := &store.Principal{
		User: store.UserSummary{Username: "ns-crd-writer"},
		ClusterGrants: map[string]*store.ClusterGrant{
			"default": {
				ClusterPermissions:   []string{"cluster.crd.write"},
				NamespacePermissions: map[string][]string{"*": {"helm.read", "helm.write"}},
			},
		},
	}
	execStub.mu.Lock()
	execStub.installedRel["vmks/cert-manager"].Manifest = "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: cert-manager-controller\n"
	execStub.mu.Unlock()
	if err := svc.UninstallStackInstance(ctx, instView.ID, nsWriterWithCRD, "u-crd", "ns-crd-writer"); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden when non-super-admin uninstalls forbidden ClusterRole helm release, got %v", err)
	}
	if len(execStub.uninstallOrder) != 0 {
		t.Fatalf("expected no uninstalls executed after ClusterRole rejection, got %v", execStub.uninstallOrder)
	}

	// 8. UninstallStackInstance：验证按逆拓扑序卸载 Helm Release 与 SSA 对象，并清理实例记录
	if err := svc.UninstallStackInstance(ctx, instView.ID, saPrincipal, "u-admin", "admin"); err != nil {
		t.Fatalf("UninstallStackInstance failed: %v", err)
	}
	if len(execStub.uninstallOrder) != 8 {
		t.Fatalf("expected 8 enabled helm releases uninstalled, got %v", execStub.uninstallOrder)
	}
	if execStub.uninstallOrder[len(execStub.uninstallOrder)-1] != "cert-manager" {
		t.Fatalf("expected cert-manager uninstalled last in reverse topological order, got %v", execStub.uninstallOrder)
	}
	if _, err := repo.GetStackInstance(ctx, instView.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected stack instance deleted after uninstall, got %v", err)
	}
}

func TestMarketStack_ValidationErrors(t *testing.T) {
	ctx := context.Background()
	repo := newMemMarketRepo()
	s3 := NewMarketS3ServiceWithClient(newFakeMarketS3Client(), config.DefaultMarketS3Bucket)
	svc := NewMarketServiceWithDeps(repo, s3, nil, nil)

	cases := []struct {
		name    string
		entries []tarEntrySpec
	}{
		{
			name: "cycle_in_depends_on",
			entries: []tarEntrySpec{
				{name: "pkg/bundle.yaml", body: "schema_version: \"2.0\"\nkind: stack\nmetadata:\n  app_slug: bad-cycle\n  version: 1.0.0\n  app_version: 1.0.0\nsteps:\n  - id: a\n    type: manifest\n    depends_on: [b]\n    path: manifests\n  - id: b\n    type: manifest\n    depends_on: [a]\n    path: manifests\n"},
				{name: "pkg/manifests/cm.yaml", body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n"},
			},
		},
		{
			name: "missing_depends_on_ref",
			entries: []tarEntrySpec{
				{name: "pkg/bundle.yaml", body: "schema_version: \"2.0\"\nkind: stack\nmetadata:\n  app_slug: bad-ref\n  version: 1.0.0\n  app_version: 1.0.0\nsteps:\n  - id: a\n    type: manifest\n    depends_on: [nonexistent]\n    path: manifests\n"},
				{name: "pkg/manifests/cm.yaml", body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n"},
			},
		},
		{
			name: "remote_url_in_kustomize",
			entries: []tarEntrySpec{
				{name: "pkg/bundle.yaml", body: "schema_version: \"2.0\"\nkind: stack\nmetadata:\n  app_slug: bad-kust\n  version: 1.0.0\n  app_version: 1.0.0\nsteps:\n  - id: k1\n    type: kustomize\n    path: kustomize/app\n"},
				{name: "pkg/kustomize/app/kustomization.yaml", body: "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - https://evil.example.com/manifest.yaml\n"},
			},
		},
		{
			name: "path_traversal_in_chart_path",
			entries: []tarEntrySpec{
				{name: "pkg/bundle.yaml", body: "schema_version: \"2.0\"\nkind: stack\nmetadata:\n  app_slug: bad-path\n  version: 1.0.0\n  app_version: 1.0.0\nsteps:\n  - id: h1\n    type: helm\n    release_name: h1\n    chart_path: ../escape\n"},
			},
		},
	}

	dir := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".tar.gz")
			writeTestTarGZ(t, p, tc.entries)
			_, err := svc.ProcessUploadedArchive(ctx, p, tc.name+".tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
			if !errors.Is(err, ErrBadRequest) {
				t.Fatalf("%s expected ErrBadRequest, got %v", tc.name, err)
			}
		})
	}
}

func waitStackTerminalStatus(t *testing.T, svc *MarketService, instanceID string, p *store.Principal, timeout time.Duration) *MarketStackInstanceView {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		v, err := svc.GetStackInstanceScoped(context.Background(), instanceID, p)
		if err == nil && v != nil && v.Status != "installing" && v.Status != "upgrading" && v.Status != "uninstalling" {
			return v
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for stack instance %s terminal status", instanceID)
	return nil
}

func TestMarketStack_SecurityAndPlatformAudit(t *testing.T) {
	// 1. mergeRetryOrUpgradeStackParams：secret 类型参数传空串或 ****** 时必须保留既有密文
	spec := &MarketStackSpec{
		Parameters: []MarketStackParamSpec{
			{Name: "alert_api_token", Type: "secret", Required: true},
			{Name: "replica_count", Type: "int"},
		},
	}
	prevRaw := []byte(`{"alert_api_token":"saved-secret-xyz","replica_count":2}`)
	merged := mergeRetryOrUpgradeStackParams(spec, prevRaw, map[string]interface{}{
		"alert_api_token": "",
		"replica_count":   3,
	})
	if merged["alert_api_token"] != "saved-secret-xyz" || merged["replica_count"] != 3 {
		t.Fatalf("expected empty secret string to preserve saved secret, got %+v", merged)
	}
	mergedRedacted := mergeRetryOrUpgradeStackParams(spec, prevRaw, map[string]interface{}{
		"alert_api_token": RedactedSecretPlaceholder,
	})
	if mergedRedacted["alert_api_token"] != "saved-secret-xyz" {
		t.Fatalf("expected redacted placeholder to preserve saved secret, got %+v", mergedRedacted)
	}
	mergedUpdated := mergeRetryOrUpgradeStackParams(spec, prevRaw, map[string]interface{}{
		"alert_api_token": "rotated-secret-999",
	})
	if mergedUpdated["alert_api_token"] != "rotated-secret-999" {
		t.Fatalf("expected non-empty secret to overwrite saved secret, got %+v", mergedUpdated)
	}

	// 2. redactStackError：脱敏明文密钥同时保留 sentinel error 语义
	secret := "top-secret-password-42"
	origErr := fmt.Errorf("%w: dry-run failed for token=%s", ErrMarketForbidden, secret)
	redactedErr := redactStackError(origErr, []string{secret})
	if strings.Contains(redactedErr.Error(), secret) || !strings.Contains(redactedErr.Error(), "***") {
		t.Fatalf("expected secret redacted from error string, got %q", redactedErr.Error())
	}
	if !errors.Is(redactedErr, ErrMarketForbidden) {
		t.Fatalf("expected sentinel ErrMarketForbidden preserved, got %v", redactedErr)
	}

	// 3. platform_audit.go：5 条写路由审计分类、instance_name 与 :instanceId 提取
	auditCases := []struct {
		method, fullPath, rawPath string
		body                      string
		wantKind, wantName        string
	}{
		{"POST", "/api/market/stacks/preview", "/api/market/stacks/preview", `{"namespace":"vmks","instance_name":"vmks-prod"}`, "MarketStack", "vmks-prod"},
		{"POST", "/api/market/stacks/install", "/api/market/stacks/install", `{"namespace":"vmks","instance_name":"vmks-prod"}`, "MarketStack", "vmks-prod"},
		{"POST", "/api/market/stacks/:instanceId/upgrade", "/api/market/stacks/msi_123/upgrade", `{}`, "MarketStack", "msi_123"},
		{"POST", "/api/market/stacks/:instanceId/retry", "/api/market/stacks/msi_123/retry", `{}`, "MarketStack", "msi_123"},
		{"DELETE", "/api/market/stacks/:instanceId", "/api/market/stacks/msi_456", ``, "MarketStack", "msi_456"},
	}
	for _, tc := range auditCases {
		action, kind, _, name, ok := ClassifyAuditRequestWithRoute(tc.method, tc.fullPath, tc.rawPath, url.Values{}, []byte(tc.body))
		if !ok || action == "" || kind != tc.wantKind || name != tc.wantName {
			t.Fatalf("ClassifyAuditRequestWithRoute(%s %s) = (action=%q, kind=%q, name=%q, ok=%v), want kind=%q name=%q",
				tc.method, tc.fullPath, action, kind, name, ok, tc.wantKind, tc.wantName)
		}
	}
}

func setupSimpleStackBundleApp(t *testing.T, bundleYAML string, extraEntries ...tarEntrySpec) (*MarketService, *memMarketRepo, string, string) {
	t.Helper()
	ctx := context.Background()
	repo := newMemMarketRepo()
	s3 := NewMarketS3ServiceWithClient(newFakeMarketS3Client(), config.DefaultMarketS3Bucket)
	regSvc := NewMarketRegistryService(repo, s3)
	svc := NewMarketServiceWithDeps(repo, s3, regSvc, nil)

	dir := t.TempDir()
	entries := append([]tarEntrySpec{{name: "pkg/bundle.yaml", body: bundleYAML}}, extraEntries...)
	p := filepath.Join(dir, "simple-stack.tar.gz")
	writeTestTarGZ(t, p, entries)
	res, err := svc.ProcessUploadedArchive(ctx, p, "simple-stack.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatalf("ProcessUploadedArchive failed: %v", err)
	}
	cvs, err := repo.ListChartVersions(ctx, res.AppID)
	if err != nil || len(cvs) == 0 {
		t.Fatalf("ListChartVersions failed: len=%d err=%v", len(cvs), err)
	}
	return svc, repo, res.AppID, cvs[0].ID
}

func TestMarketStack_TxStartConflictAndUpgradeIdentityLock(t *testing.T) {
	ctx := context.Background()
	bundleYAML := `schema_version: "2.0"
kind: stack
runtime_type: k8s
metadata:
  app_slug: tx-lock-stack
  display_name: "Tx Lock Stack"
  version: "1.0.0"
  app_version: "1.0.0"
  default_namespace: app-ns
steps:
  - id: step1
    type: manifest
    path: manifests
`
	svc, repo, appID, cvID := setupSimpleStackBundleApp(t, bundleYAML, tarEntrySpec{
		name: "pkg/manifests/cm.yaml",
		body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm-tx\ndata:\n  k: v\n",
	})
	kubeClient := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app-ns"}})
	execStub := newFakeStackExec(kubeClient)
	prevExec := stackExecOverride
	stackExecOverride = execStub
	t.Cleanup(func() { stackExecOverride = prevExec })
	sa := &store.Principal{IsSuperAdmin: true, User: store.UserSummary{Username: "admin"}}

	// 1. 预先存在 running 任务时，StartStackExecutionTx 返回 ErrMarketConflict，且不残留 Stack 实例或步骤记录
	if err := repo.CreateReleaseTask(ctx, &store.MarketReleaseTask{
		ID: "mrt_conflict", Cluster: "default", Namespace: "app-ns", ReleaseName: "my-stack",
		Action: "stack_install", Status: "running",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartStackDeploy(ctx, MarketStackDeployRequest{
		Cluster: "default", Namespace: "app-ns", InstanceName: "my-stack", AppID: appID, ChartVersionID: cvID,
	}, sa, "u-1", "admin"); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict from StartStackExecutionTx, got %v", err)
	}
	if insts, _ := repo.ListStackInstances(ctx, "default", "app-ns", appID); len(insts) != 0 {
		t.Fatalf("expected atomic rollback leaving 0 stack instances, got %+v", insts)
	}

	// 2. 清理阻塞任务后正常部署，再验证 StartStackUpgrade 锁定 Cluster/Namespace/InstanceName/AppID
	_ = repo.UpdateReleaseTask(ctx, &store.MarketReleaseTask{ID: "mrt_conflict", Status: "failed"})
	view, err := svc.StartStackDeploy(ctx, MarketStackDeployRequest{
		Cluster: "default", Namespace: "app-ns", InstanceName: "my-stack", AppID: appID, ChartVersionID: cvID,
	}, sa, "u-1", "admin")
	if err != nil {
		t.Fatalf("StartStackDeploy failed: %v", err)
	}
	deployed := waitStackTerminalStatus(t, svc, view.ID, sa, 5*time.Second)
	if deployed.Status != "deployed" {
		t.Fatalf("expected deployed, got %+v", deployed)
	}

	badUpgrades := []MarketStackDeployRequest{
		{Cluster: "other-cluster", ChartVersionID: cvID},
		{Namespace: "other-ns", ChartVersionID: cvID},
		{InstanceName: "other-inst", ChartVersionID: cvID},
		{AppID: "other-app", ChartVersionID: cvID},
	}
	for _, breq := range badUpgrades {
		if _, err := svc.StartStackUpgrade(ctx, view.ID, breq, sa, "u-1", "admin"); !errors.Is(err, ErrBadRequest) {
			t.Fatalf("expected ErrBadRequest on mutated upgrade identity %+v, got %v", breq, err)
		}
	}

	upgView, err := svc.StartStackUpgrade(ctx, view.ID, MarketStackDeployRequest{ChartVersionID: cvID}, sa, "u-1", "admin")
	if err != nil {
		t.Fatalf("expected StartStackUpgrade with omitted identity to succeed, got %v", err)
	}
	upgDone := waitStackTerminalStatus(t, svc, upgView.ID, sa, 5*time.Second)
	if upgDone.Status != "deployed" {
		t.Fatalf("expected deployed after upgrade, got %+v", upgDone)
	}
}

func TestMarketStack_PreflightEnforcementAndRBACTargetNS(t *testing.T) {
	ctx := context.Background()
	bundleYAML := `schema_version: "2.0"
kind: stack
runtime_type: k8s
metadata:
  app_slug: pf-enforce-stack
  display_name: "Preflight Enforce Stack"
  version: "1.0.0"
  app_version: "1.0.0"
  default_namespace: target-ns
preflight:
  requires_cluster_admin: true
  required_storage_classes: ["fast-nvme"]
  required_node_labels: ["role=monitoring"]
steps:
  - id: step1
    type: manifest
    enabled_when: "false"
    path: manifests
`
	svc, _, appID, cvID := setupSimpleStackBundleApp(t, bundleYAML, tarEntrySpec{
		name: "pkg/manifests/cm.yaml",
		body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm-pf\n",
	})

	kubeClient := fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"role": "general"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "target-ns"}},
	)
	execStub := newFakeStackExec(kubeClient)
	prevExec := stackExecOverride
	stackExecOverride = execStub
	t.Cleanup(func() { stackExecOverride = prevExec })

	sa := &store.Principal{IsSuperAdmin: true, User: store.UserSummary{Username: "admin"}}
	nsWriter := &store.Principal{
		User: store.UserSummary{Username: "ns-writer"},
		ClusterGrants: map[string]*store.ClusterGrant{
			"default": {NamespacePermissions: map[string][]string{"target-ns": {"helm.read", "helm.write"}}},
		},
	}

	// 1. RequiresClusterAdmin: 非超管 Preview 标记 Blocked=true；Deploy 返回 ErrMarketForbidden
	prevNS, err := svc.PreviewStack(ctx, MarketStackPreviewRequest{
		Cluster: "default", Namespace: "target-ns", InstanceName: "pf-1", AppID: appID, ChartVersionID: cvID,
	}, nsWriter)
	if err != nil {
		t.Fatalf("PreviewStack failed: %v", err)
	}
	if !prevNS.Blocked {
		t.Fatalf("expected PreviewStack Blocked=true for non-admin on requires_cluster_admin")
	}
	if _, err := svc.StartStackDeploy(ctx, MarketStackDeployRequest{
		Cluster: "default", Namespace: "target-ns", InstanceName: "pf-1", AppID: appID, ChartVersionID: cvID,
	}, nsWriter, "u-ns", "ns-writer"); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for non-admin deploy, got %v", err)
	}

	// 2. SuperAdmin 但缺少 StorageClass & NodeLabel: Preview 标记 Blocked=true；Deploy 返回 ErrBadRequest
	prevSA, err := svc.PreviewStack(ctx, MarketStackPreviewRequest{
		Cluster: "default", Namespace: "target-ns", InstanceName: "pf-1", AppID: appID, ChartVersionID: cvID,
	}, sa)
	if err != nil {
		t.Fatalf("PreviewStack (SA) failed: %v", err)
	}
	if !prevSA.Blocked {
		t.Fatal("expected PreviewStack Blocked=true when SC and node labels are missing")
	}
	var hasSCFail, hasLabelFail bool
	for _, chk := range prevSA.PreflightChecks {
		if chk.Name == "required_storage_classes" && chk.Status == "fail" {
			hasSCFail = true
		}
		if chk.Name == "required_node_labels" && chk.Status == "fail" {
			hasLabelFail = true
		}
	}
	if !hasSCFail || !hasLabelFail {
		t.Fatalf("expected required_storage_classes and required_node_labels fail checks, got %+v", prevSA.PreflightChecks)
	}
	if _, err := svc.StartStackDeploy(ctx, MarketStackDeployRequest{
		Cluster: "default", Namespace: "target-ns", InstanceName: "pf-1", AppID: appID, ChartVersionID: cvID,
	}, sa, "u-sa", "admin"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest when SC/node labels missing, got %v", err)
	}

	// 3. 补齐 SC 与 NodeLabel 后，测试全部步骤 disabled 时仍强校验实例 targetNS 的 helm.write 权限
	_, _ = kubeClient.StorageV1().StorageClasses().Create(ctx, &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "fast-nvme"}}, metav1.CreateOptions{})
	n1, _ := kubeClient.CoreV1().Nodes().Get(ctx, "n1", metav1.GetOptions{})
	n1.Labels["role"] = "monitoring"
	_, _ = kubeClient.CoreV1().Nodes().Update(ctx, n1, metav1.UpdateOptions{})

	noAdminBundle := strings.ReplaceAll(bundleYAML, "requires_cluster_admin: true", "requires_cluster_admin: false")
	svc2, _, appID2, cvID2 := setupSimpleStackBundleApp(t, noAdminBundle, tarEntrySpec{
		name: "pkg/manifests/cm.yaml",
		body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm-pf\n",
	})
	otherNSWriter := &store.Principal{
		User: store.UserSummary{Username: "other-writer"},
		ClusterGrants: map[string]*store.ClusterGrant{
			"default": {NamespacePermissions: map[string][]string{"other-ns": {"helm.read", "helm.write"}}},
		},
	}
	if _, err := svc2.StartStackDeploy(ctx, MarketStackDeployRequest{
		Cluster: "default", Namespace: "target-ns", InstanceName: "pf-2", AppID: appID2, ChartVersionID: cvID2,
	}, otherNSWriter, "u-other", "other-writer"); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden when lacking targetNS helm.write even with all steps disabled, got %v", err)
	}
}

func TestMarketStack_PartialSSAPersistedOnFailure(t *testing.T) {
	ctx := context.Background()
	bundleYAML := `schema_version: "2.0"
kind: stack
runtime_type: k8s
metadata:
  app_slug: partial-ssa-stack
  display_name: "Partial SSA Stack"
  version: "1.0.0"
  app_version: "1.0.0"
  default_namespace: ssa-ns
steps:
  - id: apply-step
    type: manifest
    path: manifests
`
	svc, _, appID, cvID := setupSimpleStackBundleApp(t, bundleYAML, tarEntrySpec{
		name: "pkg/manifests/cm.yaml",
		body: `apiVersion: v1
kind: ConfigMap
metadata:
  name: partial-cm-1
data:
  ok: "true"
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: partial-cm-protected
  labels:
    app.kubernetes.io/part-of: kubea
data:
  blocked: "true"
`,
	})
	kubeClient := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ssa-ns"}})
	execStub := newFakeStackExec(kubeClient)
	prevExec := stackExecOverride
	stackExecOverride = execStub
	t.Cleanup(func() { stackExecOverride = prevExec })
	sa := &store.Principal{IsSuperAdmin: true, User: store.UserSummary{Username: "admin"}}

	view, err := svc.StartStackDeploy(ctx, MarketStackDeployRequest{
		Cluster: "default", Namespace: "ssa-ns", InstanceName: "ssa-inst", AppID: appID, ChartVersionID: cvID,
	}, sa, "u-1", "admin")
	if err != nil {
		t.Fatalf("StartStackDeploy failed: %v", err)
	}
	failed := waitStackTerminalStatus(t, svc, view.ID, sa, 5*time.Second)
	if failed.Status != "failed" || len(failed.Steps) != 1 {
		t.Fatalf("expected failed stack with 1 step, got %+v", failed)
	}
	if len(failed.Steps[0].AppliedObjects) != 1 || failed.Steps[0].AppliedObjects[0].Name != "partial-cm-1" {
		t.Fatalf("expected partial-cm-1 persisted on step failure, got %+v", failed.Steps[0].AppliedObjects)
	}
	if err := svc.UninstallStackInstance(ctx, view.ID, sa, "u-1", "admin"); err != nil {
		t.Fatalf("UninstallStackInstance failed: %v", err)
	}
	if _, gerr := execStub.dynClient.Resource(corev1.SchemeGroupVersion.WithResource("configmaps")).Namespace("ssa-ns").Get(ctx, "partial-cm-1", metav1.GetOptions{}); gerr == nil {
		t.Fatal("expected partial-cm-1 to be cleaned up on uninstall")
	}
}

func TestMarketStack_CleanupStackConflicts(t *testing.T) {
	ctx := context.Background()
	origTimeout := stackConflictCleanupWaitTimeout
	origInterval := stackConflictCleanupPollInterval
	stackConflictCleanupWaitTimeout = 200 * time.Millisecond
	stackConflictCleanupPollInterval = 15 * time.Millisecond
	defer func() {
		stackConflictCleanupWaitTimeout = origTimeout
		stackConflictCleanupPollInterval = origInterval
	}()

	bundleYAML := `schema_version: "2.0"
kind: stack
runtime_type: k8s
metadata:
  app_slug: cleanup-stack
  display_name: "Cleanup Stack"
  version: "1.0.0"
  app_version: "1.0.0"
  default_namespace: vmks
preflight:
  conflicts:
    - type: helm_release
      namespace: prometheus
      release_names: ["vm", "promtail"]
      action: block
      allow_guided_cleanup: true
      message: "legacy prometheus"
    - type: helm_release
      namespace: locked-ns
      release_names: ["locked-rel"]
      action: block
      allow_guided_cleanup: false
      message: "locked release"
steps:
  - id: step1
    type: manifest
    path: manifests
`
	svc, repo, appID, cvID := setupSimpleStackBundleApp(t, bundleYAML, tarEntrySpec{
		name: "pkg/manifests/cm.yaml",
		body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm-c\n",
	})
	kubeClient := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: "sh.helm.release.v1.vm.v1", Namespace: "prometheus",
				Labels: map[string]string{"owner": "helm", "name": "vm", "status": "deployed"},
			},
			Type: corev1.SecretType("helm.sh/release.v1"),
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "vm-pod-0", Namespace: "prometheus",
				Labels: map[string]string{"app.kubernetes.io/instance": "vm"},
			},
		},
	)
	execStub := newFakeStackExec(kubeClient)
	prevExec := stackExecOverride
	stackExecOverride = execStub
	t.Cleanup(func() { stackExecOverride = prevExec })

	_ = repo.UpsertReleaseBinding(ctx, &store.MarketReleaseBinding{
		Cluster: "default", Namespace: "prometheus", ReleaseName: "vm", AppID: appID, Status: "deployed",
	})

	sa := &store.Principal{IsSuperAdmin: true, User: store.UserSummary{Username: "admin"}}
	noPerm := &store.Principal{User: store.UserSummary{Username: "viewer"}}

	// 1. confirm=false 拒绝
	if _, err := svc.CleanupStackConflicts(ctx, MarketStackConflictCleanupRequest{
		AppID: appID, ChartVersionID: cvID, Cluster: "default", Namespace: "prometheus", ReleaseNames: []string{"vm"}, Confirm: false,
	}, sa, "u", "admin"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest when confirm=false, got %v", err)
	}
	// 2. 无 helm.write 权限拒绝
	if _, err := svc.CleanupStackConflicts(ctx, MarketStackConflictCleanupRequest{
		AppID: appID, ChartVersionID: cvID, Cluster: "default", Namespace: "prometheus", ReleaseNames: []string{"vm"}, Confirm: true,
	}, noPerm, "u", "viewer"); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden without helm.write, got %v", err)
	}
	// 3. allow_guided_cleanup: false 或不在白名单中的 Release 拒绝
	if _, err := svc.CleanupStackConflicts(ctx, MarketStackConflictCleanupRequest{
		AppID: appID, ChartVersionID: cvID, Cluster: "default", Namespace: "locked-ns", ReleaseNames: []string{"locked-rel"}, Confirm: true,
	}, sa, "u", "admin"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest when allow_guided_cleanup=false, got %v", err)
	}
	if _, err := svc.CleanupStackConflicts(ctx, MarketStackConflictCleanupRequest{
		AppID: appID, ChartVersionID: cvID, Cluster: "default", Namespace: "prometheus", ReleaseNames: []string{"not-allowed"}, Confirm: true,
	}, sa, "u", "admin"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for undeclared release, got %v", err)
	}

	// 4. 关联 Pod 异步删除后成功返回 Cleaned/Deleted/Skipped 并清理 ReleaseBinding
	go func() {
		time.Sleep(45 * time.Millisecond)
		_ = kubeClient.CoreV1().Pods("prometheus").Delete(context.Background(), "vm-pod-0", metav1.DeleteOptions{})
	}()
	res, err := svc.CleanupStackConflicts(ctx, MarketStackConflictCleanupRequest{
		AppID: appID, ChartVersionID: cvID, Cluster: "default", Namespace: "prometheus", ReleaseNames: []string{"vm", "promtail"}, Confirm: true,
	}, sa, "u", "admin")
	if err != nil {
		t.Fatalf("CleanupStackConflicts failed: %v", err)
	}
	if len(res.Cleaned) != 1 || res.Cleaned[0] != "vm" || len(res.Skipped) != 1 || res.Skipped[0] != "promtail" {
		t.Fatalf("unexpected cleanup result: %+v", res)
	}
	if _, berr := repo.GetReleaseBindingByKey(ctx, "default", "prometheus", "vm"); !errors.Is(berr, store.ErrNotFound) {
		t.Fatalf("expected release binding deleted, got %v", berr)
	}

	// 5. 若关联 Pod 未在超时窗口内终止，必须返回超时错误
	_, _ = kubeClient.CoreV1().Secrets("prometheus").Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "sh.helm.release.v1.vm.v1", Namespace: "prometheus",
			Labels: map[string]string{"owner": "helm", "name": "vm", "status": "deployed"},
		},
		Type: corev1.SecretType("helm.sh/release.v1"),
	}, metav1.CreateOptions{})
	_, _ = kubeClient.CoreV1().Pods("prometheus").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "vm-stuck-pod", Namespace: "prometheus",
			Labels: map[string]string{"release": "vm"},
		},
	}, metav1.CreateOptions{})
	if _, err := svc.CleanupStackConflicts(ctx, MarketStackConflictCleanupRequest{
		AppID: appID, ChartVersionID: cvID, Cluster: "default", Namespace: "prometheus", ReleaseNames: []string{"vm"}, Confirm: true,
	}, sa, "u", "admin"); err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("expected pod termination timeout error, got %v", err)
	}
}

func TestMarketStack_PreviewSyncSourceAnnotations(t *testing.T) {
	ctx := context.Background()
	bundleYAML := `schema_version: "2.0"
kind: stack
runtime_type: k8s
metadata:
  app_slug: sync-src-stack
  display_name: "Sync Source Stack"
  version: "1.0.0"
  app_version: "1.0.0"
  default_namespace: vmks
images:
  source_registries: ["harbor.example.com"]
steps:
  - id: app
    type: manifest
    path: manifests
`
	svc, repo, appID, cvID := setupSimpleStackBundleApp(t, bundleYAML, tarEntrySpec{
		name: "pkg/manifests/deploy.yaml",
		body: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: demo-sync
spec:
  template:
    spec:
      containers:
        - name: cached
          image: harbor.example.com/middle/cached:1.0.0
        - name: s3
          image: harbor.example.com/middle/s3only:1.0.0
        - name: copy
          image: harbor.example.com/middle/regcopy:1.0.0
        - name: evicted
          image: harbor.example.com/middle/gone:1.0.0
`,
	})

	if err := repo.UpsertClusterRegistry(ctx, &store.ClusterRegistry{
		ID: "reg_target", Cluster: "default", Name: "target", RegistryType: "zot",
		Endpoint: "10.0.0.10:5000", Project: "kubernetes", InsecureTLS: true, IsDefault: true,
	}); err != nil {
		t.Fatal(err)
	}
	artifacts := []store.MarketImageArtifact{
		{ID: "art_cached", AppID: appID, ChartVersionID: cvID, SourceImage: "harbor.example.com/middle/cached:1.0.0", ImageTag: "1.0.0", TarObjectKey: "images/cached.tar", TarStatus: "stored"},
		{ID: "art_s3", AppID: appID, ChartVersionID: cvID, SourceImage: "harbor.example.com/middle/s3only:1.0.0", ImageTag: "1.0.0", TarObjectKey: "images/s3.tar", TarStatus: "stored"},
		{ID: "art_copy", AppID: appID, ChartVersionID: cvID, SourceImage: "harbor.example.com/middle/regcopy:1.0.0", ImageTag: "1.0.0", TarObjectKey: "images/copy.tar", TarStatus: "evicted"},
		{ID: "art_gone", AppID: appID, ChartVersionID: cvID, SourceImage: "harbor.example.com/middle/gone:1.0.0", ImageTag: "1.0.0", TarObjectKey: "images/gone.tar", TarStatus: "evicted"},
	}
	for i := range artifacts {
		if err := repo.UpsertImageArtifact(ctx, &artifacts[i]); err != nil {
			t.Fatal(err)
		}
	}
	_ = repo.UpsertImageSyncRecord(ctx, &store.MarketImageSyncRecord{
		ArtifactID: "art_cached", ChartVersionID: cvID, RegistryID: "reg_target", Cluster: "default", TargetImage: "10.0.0.10:5000/middle/cached:1.0.0", Status: "synced",
	})
	_ = repo.UpsertImageSyncRecord(ctx, &store.MarketImageSyncRecord{
		ArtifactID: "art_copy", ChartVersionID: cvID, RegistryID: "reg_west", Cluster: "c-west", TargetImage: "10.0.1.10:5000/middle/regcopy:1.0.0", Status: "synced",
	})

	execStub := newFakeStackExec(fake.NewSimpleClientset())
	prevExec := stackExecOverride
	stackExecOverride = execStub
	t.Cleanup(func() { stackExecOverride = prevExec })
	sa := &store.Principal{IsSuperAdmin: true, User: store.UserSummary{Username: "admin"}}

	prev, err := svc.PreviewStack(ctx, MarketStackPreviewRequest{
		Cluster: "default", Namespace: "vmks", InstanceName: "sync-test", AppID: appID, ChartVersionID: cvID,
	}, sa)
	if err != nil {
		t.Fatalf("PreviewStack failed: %v", err)
	}
	byContainer := make(map[string]MarketResolvedImage, len(prev.ResolvedImages))
	for _, img := range prev.ResolvedImages {
		byContainer[img.Container] = img
	}
	if byContainer["cached"].SyncSource != "target_cached" {
		t.Fatalf("expected cached sync_source=target_cached, got %+v", byContainer["cached"])
	}
	if byContainer["s3"].SyncSource != "s3_archive" {
		t.Fatalf("expected s3 sync_source=s3_archive, got %+v", byContainer["s3"])
	}
	if byContainer["copy"].SyncSource != "registry_copy" || byContainer["copy"].SourceCluster != "c-west" {
		t.Fatalf("expected copy sync_source=registry_copy source_cluster=c-west, got %+v", byContainer["copy"])
	}
	if byContainer["evicted"].SyncSource != "evicted_unavailable" {
		t.Fatalf("expected evicted sync_source=evicted_unavailable, got %+v", byContainer["evicted"])
	}
}

func TestMarketStack_PreviewStackTargetNSRBAC(t *testing.T) {
	ctx := context.Background()
	bundleYAML := `schema_version: "2.0"
kind: stack
runtime_type: k8s
metadata:
  app_slug: rbac-preview-stack
  display_name: "RBAC Preview Stack"
  version: "1.0.0"
  app_version: "1.0.0"
  default_namespace: vmks
steps:
  - id: app
    type: manifest
    path: manifests
`
	svc, _, appID, cvID := setupSimpleStackBundleApp(t, bundleYAML, tarEntrySpec{
		name: "pkg/manifests/cm.yaml",
		body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm-rbac\n",
	})
	execStub := newFakeStackExec(fake.NewSimpleClientset())
	prevExec := stackExecOverride
	stackExecOverride = execStub
	t.Cleanup(func() { stackExecOverride = prevExec })

	otherNSOnly := &store.Principal{
		User: store.UserSummary{Username: "other-ns-writer"},
		ClusterGrants: map[string]*store.ClusterGrant{
			"default": {NamespacePermissions: map[string][]string{"other-ns": {"helm.read", "helm.write"}}},
		},
	}
	if _, err := svc.PreviewStack(ctx, MarketStackPreviewRequest{
		Cluster:        "default",
		Namespace:      "",
		InstanceName:   "rbac-inst",
		AppID:          appID,
		ChartVersionID: cvID,
	}, otherNSOnly); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden when caller only holds helm.write on other-ns and req.Namespace is empty (default_namespace=vmks), got %v", err)
	}
}

func TestMarketStack_RetryAutoCleansNeverDeployedFailedRelease(t *testing.T) {
	ctx := context.Background()
	bundleYAML := `schema_version: "2.0"
kind: stack
runtime_type: k8s
metadata:
  app_slug: retry-clean-stack
  display_name: "Retry Clean Stack"
  version: "1.0.0"
  app_version: "1.0.0"
  default_namespace: vmks
steps:
  - id: cert-manager
    type: helm
    release_name: cert-manager
    chart_path: charts/cert-manager
`
	svc, _, appID, cvID := setupSimpleStackBundleApp(
		t,
		bundleYAML,
		tarEntrySpec{name: "pkg/charts/cert-manager/Chart.yaml", body: "apiVersion: v2\nname: cert-manager\nversion: 1.0.0\nappVersion: \"1.0.0\"\n"},
		tarEntrySpec{name: "pkg/charts/cert-manager/values.yaml", body: "replicaCount: 1\n"},
		tarEntrySpec{name: "pkg/charts/cert-manager/templates/cm.yaml", body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm-ok\n"},
	)

	execStub := newFakeStackExec(fake.NewSimpleClientset())
	prevExec := stackExecOverride
	stackExecOverride = execStub
	t.Cleanup(func() { stackExecOverride = prevExec })
	sa := &store.Principal{IsSuperAdmin: true, User: store.UserSummary{Username: "admin"}}

	// 1. Simulate Rev 1 failed release in cluster (e.g. cert-manager failed on first install).
	execStub.mu.Lock()
	execStub.installedRel["vmks/cert-manager"] = &release.Release{
		Name: "cert-manager", Namespace: "vmks", Version: 1,
		Manifest: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: stale-failed\n",
		Info:     &release.Info{Status: release.StatusFailed, Description: "failed RBAC"},
	}
	execStub.mu.Unlock()

	// Preview must stay in install mode (empty manifest diff prev, no upgrade-on-failed error).
	prevRes, err := svc.PreviewStack(ctx, MarketStackPreviewRequest{
		Cluster: "default", Namespace: "vmks", InstanceName: "vmks-stack", AppID: appID, ChartVersionID: cvID,
	}, sa)
	if err != nil {
		t.Fatalf("PreviewStack with Rev 1 failed release failed: %v", err)
	}
	if len(prevRes.Steps) != 1 || strings.Contains(prevRes.Steps[0].ManifestDiff, "stale-failed") {
		t.Fatalf("expected preview install mode ignoring stale failed manifest, got diff=%q", prevRes.Steps[0].ManifestDiff)
	}

	// Execute deploy -> UninstallHelmRelease removes stale Rev 1 failed release, then InstallHelmChart installs Rev 1 cleanly.
	inst, err := svc.StartStackDeploy(ctx, MarketStackDeployRequest{
		Cluster: "default", Namespace: "vmks", InstanceName: "vmks-stack", AppID: appID, ChartVersionID: cvID,
	}, sa, "u1", "admin")
	if err != nil {
		t.Fatalf("StartStackDeploy auto-cleaning Rev 1 failed release failed: %v", err)
	}
	view1 := waitStackTerminalStatus(t, svc, inst.ID, sa, 5*time.Second)
	if view1.Status != "deployed" {
		t.Fatalf("expected deployed status after auto-cleaning Rev 1 failed release, got %+v", view1)
	}

	execStub.mu.Lock()
	uninstalled := append([]string(nil), execStub.uninstallOrder...)
	installCount := execStub.installCalls["cert-manager"]
	upgradeCount := execStub.upgradeCalls["cert-manager"]
	relAfterInstall := execStub.installedRel["vmks/cert-manager"]
	execStub.mu.Unlock()
	if len(uninstalled) != 1 || uninstalled[0] != "cert-manager" {
		t.Fatalf("expected auto uninstall of cert-manager before install, got uninstallOrder=%+v", uninstalled)
	}
	if installCount != 1 || upgradeCount != 0 {
		t.Fatalf("expected InstallHelmChart(1) and UpgradeHelmChart(0) after cleaning failed rev 1, got install=%d upgrade=%d", installCount, upgradeCount)
	}
	if relAfterInstall == nil || relAfterInstall.Version != 1 || relAfterInstall.Info.Status != release.StatusDeployed {
		t.Fatalf("expected clean deployed Rev 1 release, got %+v", relAfterInstall)
	}

	// 2. Deployed Rev 2 release must still take UpgradeHelmChart without uninstalling.
	execStub.mu.Lock()
	execStub.installedRel["vmks/cert-manager"] = &release.Release{
		Name: "cert-manager", Namespace: "vmks", Version: 2,
		Manifest: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: deployed-v2\n",
		Info:     &release.Info{Status: release.StatusDeployed},
	}
	execStub.uninstallOrder = nil
	execStub.installCalls = make(map[string]int)
	execStub.upgradeCalls = make(map[string]int)
	execStub.mu.Unlock()

	upgInst, err := svc.StartStackDeploy(ctx, MarketStackDeployRequest{
		Cluster: "default", Namespace: "vmks", InstanceName: "vmks-stack-2", AppID: appID, ChartVersionID: cvID,
	}, sa, "u1", "admin")
	if err != nil {
		t.Fatalf("StartStackDeploy upgrading deployed release failed: %v", err)
	}
	view2 := waitStackTerminalStatus(t, svc, upgInst.ID, sa, 5*time.Second)
	if view2.Status != "deployed" {
		t.Fatalf("expected deployed status upgrading Rev 2, got %+v", view2)
	}

	execStub.mu.Lock()
	uninstalled2 := append([]string(nil), execStub.uninstallOrder...)
	installCount2 := execStub.installCalls["cert-manager"]
	upgradeCount2 := execStub.upgradeCalls["cert-manager"]
	execStub.mu.Unlock()
	if len(uninstalled2) != 0 || installCount2 != 0 || upgradeCount2 != 1 {
		t.Fatalf("expected UpgradeHelmChart without uninstall for deployed release, got uninstalled=%+v install=%d upgrade=%d", uninstalled2, installCount2, upgradeCount2)
	}
}
