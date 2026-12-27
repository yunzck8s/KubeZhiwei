package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"helm.sh/helm/v3/pkg/postrender"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	memory "k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/yaml"

	"github.com/yunzck8s/KubeZhiwei/store"
)

const marketHelmTimeout = 5 * time.Minute

// MarketPreviewRequest 预览安装/升级/值变更请求
type MarketPreviewRequest struct {
	Mode                      string                      `json:"mode"` // install | upgrade_image | upgrade_chart | patch_values
	Cluster                   string                      `json:"cluster"`
	Namespace                 string                      `json:"namespace"`
	ReleaseName               string                      `json:"release_name"`
	AppID                     string                      `json:"app_id"`
	ChartVersion              string                      `json:"chart_version"`
	Variant                   string                      `json:"variant"`
	ImageID                   string                      `json:"image_id"`
	ImageTag                  string                      `json:"image_tag"`
	ImageOverrides            map[string]string           `json:"image_overrides,omitempty"`
	RewriteValuesRegistry     *bool                       `json:"rewrite_values_registry,omitempty"`
	Hooks                     *MarketDeployHooksInput     `json:"hooks,omitempty"`
	ValuesYAML                string                      `json:"values_yaml"`
	UpdateImageOnChartUpgrade bool                        `json:"update_image_on_chart_upgrade"`
	UpgradeCRDs               bool                        `json:"upgrade_crds"`
	ExpectedRevision          int                         `json:"expected_revision"`
	Principal                 *store.Principal            `json:"-"`
	Artifacts                 []store.MarketImageArtifact `json:"-"`
	ChartStoredMeta           *ChartStoredMeta            `json:"-"`
}

// MarketPreflightCheck 部署前预检项
type MarketPreflightCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // pass | warn | fail
	Message string `json:"message"`
}

// MarketCrdDiff CRD 变更差异项
type MarketCrdDiff struct {
	Name   string `json:"name"`
	Action string `json:"action"` // create | update | unchanged
	Diff   string `json:"diff,omitempty"`
}

// MarketPreviewResponse Dry-Run 预览结果（所有切片字段保证非 nil）
type MarketPreviewResponse struct {
	ValuesDiff            string                 `json:"values_diff"`
	ManifestDiff          string                 `json:"manifest_diff"`
	EffectiveValuesYAML   string                 `json:"effective_values_yaml"`
	DriftWarnings         []string               `json:"drift_warnings"`
	PreflightChecks       []MarketPreflightCheck `json:"preflight_checks"`
	CrdDiffs              []MarketCrdDiff        `json:"crd_diffs"`
	SchemaErrors          []string               `json:"schema_errors"`
	TargetImageRef        string                 `json:"target_image_ref"`
	ResolvedImages        []MarketResolvedImage  `json:"resolved_images"`
	RewrittenImageCount   int                    `json:"rewritten_image_count"`
	RequiredRBACResources []string               `json:"required_rbac_resources"`
	HookPreview           *MarketHooksPreview    `json:"hook_preview"`
}

// MarketDeployRequest 安装/升级/值补丁执行请求
type MarketDeployRequest struct {
	Cluster                   string                      `json:"cluster"`
	Namespace                 string                      `json:"namespace"`
	ReleaseName               string                      `json:"release_name"`
	AppID                     string                      `json:"app_id"`
	ChartVersion              string                      `json:"chart_version"`
	Variant                   string                      `json:"variant"`
	ImageID                   string                      `json:"image_id"`
	ImageTag                  string                      `json:"image_tag"`
	ImageOverrides            map[string]string           `json:"image_overrides,omitempty"`
	RewriteValuesRegistry     *bool                       `json:"rewrite_values_registry,omitempty"`
	AutoSyncAllImages         *bool                       `json:"auto_sync_all_images,omitempty"`
	Hooks                     *MarketDeployHooksInput     `json:"hooks,omitempty"`
	ValuesYAML                string                      `json:"values_yaml"`
	UpdateImageOnChartUpgrade bool                        `json:"update_image_on_chart_upgrade"`
	UpgradeCRDs               bool                        `json:"upgrade_crds"`
	Atomic                    bool                        `json:"atomic"`
	ExpectedRevision          int                         `json:"expected_revision"`
	Principal                 *store.Principal            `json:"-"`
	Artifacts                 []store.MarketImageArtifact `json:"-"`
	ChartStoredMeta           *ChartStoredMeta            `json:"-"`
}

// MarketReleaseItem 已纳管发布实例对外 DTO
type MarketReleaseItem struct {
	ID                 string `json:"id"`
	Cluster            string `json:"cluster"`
	Namespace          string `json:"namespace"`
	ReleaseName        string `json:"release_name"`
	AppID              string `json:"app_id"`
	AppDisplayName     string `json:"app_display_name,omitempty"`
	ChartName          string `json:"chart_name"`
	ChartVersion       string `json:"chart_version"`
	Variant            string `json:"variant"`
	AppVersion         string `json:"app_version,omitempty"`
	LatestChartVersion string `json:"latest_chart_version,omitempty"`
	LatestAppVersion   string `json:"latest_app_version,omitempty"`
	HasChartUpdate     bool   `json:"has_chart_update"`
	HasImageUpdate     bool   `json:"has_image_update"`
	CurrentImageRef    string `json:"current_image_ref,omitempty"`
	Revision           int    `json:"revision"`
	Status             string `json:"status"`
	ValuesYAML           string `json:"values_yaml,omitempty"`
	OwnerStackInstanceID string `json:"owner_stack_instance_id,omitempty"`
	OwnerStackName       string `json:"owner_stack_name,omitempty"`
	LastTaskID           string `json:"last_task_id,omitempty"`
	LastError          string `json:"last_error,omitempty"`
	UpdatedAt          string `json:"updated_at"`
}

// AdoptableHelmRelease 未纳管的现存 Helm Release 候选项
type AdoptableHelmRelease struct {
	Cluster        string `json:"cluster"`
	Namespace      string `json:"namespace"`
	ReleaseName    string `json:"release_name"`
	Chart          string `json:"chart"`
	ChartVersion   string `json:"chart_version"`
	AppVersion     string `json:"app_version,omitempty"`
	Revision       int    `json:"revision"`
	Status         string `json:"status"`
	SuggestedAppID string `json:"suggested_app_id,omitempty"`
	Updated        string `json:"updated,omitempty"`
}

// MarketReleaseTaskView 任务进度对外 DTO
type MarketReleaseTaskView struct {
	ID            string   `json:"id"`
	TaskID        string   `json:"task_id"`
	Cluster       string   `json:"cluster"`
	Namespace     string   `json:"namespace"`
	ReleaseName   string   `json:"release_name"`
	AppID         string   `json:"app_id"`
	ChartVersion  string   `json:"chart_version,omitempty"`
	TargetVersion string   `json:"target_version,omitempty"`
	Action        string   `json:"action"`
	Mode          string   `json:"mode,omitempty"`
	Status        string   `json:"status"`
	Stage         string   `json:"stage"`
	ProgressPct   int      `json:"progress_pct"`
	Logs          []string `json:"logs"`
	Message       string   `json:"message,omitempty"`
	ErrorText     string   `json:"error_text,omitempty"`
	Revision      int      `json:"revision"`
	StartedAt     string   `json:"started_at,omitempty"`
	FinishedAt    string   `json:"finished_at,omitempty"`
	CreatedAt     string   `json:"created_at"`
	UpdatedAt     string   `json:"updated_at"`
}

type memoryRESTClientGetter struct {
	restConfig *rest.Config
	namespace  string
}

func newMemoryRESTClientGetter(cfg *rest.Config, ns string) *memoryRESTClientGetter {
	return &memoryRESTClientGetter{restConfig: rest.CopyConfig(cfg), namespace: strings.TrimSpace(ns)}
}
func (g *memoryRESTClientGetter) ToRESTConfig() (*rest.Config, error) {
	if g.restConfig == nil {
		return nil, errors.New("rest.Config 不能为空")
	}
	return rest.CopyConfig(g.restConfig), nil
}
func (g *memoryRESTClientGetter) ToDiscoveryClient() (discovery.CachedDiscoveryInterface, error) {
	cfg, err := g.ToRESTConfig()
	if err != nil {
		return nil, err
	}
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return memory.NewMemCacheClient(dc), nil
}
func (g *memoryRESTClientGetter) ToRESTMapper() (meta.RESTMapper, error) {
	dc, err := g.ToDiscoveryClient()
	if err != nil {
		return nil, err
	}
	return restmapper.NewShortcutExpander(restmapper.NewDeferredDiscoveryRESTMapper(dc), dc, nil), nil
}
func (g *memoryRESTClientGetter) ToRawKubeConfigLoader() clientcmd.ClientConfig {
	return &memoryClientConfig{restConfig: g.restConfig, namespace: g.namespace}
}

type memoryClientConfig struct {
	restConfig *rest.Config
	namespace  string
}

func (m *memoryClientConfig) RawConfig() (clientcmdapi.Config, error) { return clientcmdapi.Config{}, nil }
func (m *memoryClientConfig) ClientConfig() (*rest.Config, error)     { return rest.CopyConfig(m.restConfig), nil }
func (m *memoryClientConfig) Namespace() (string, bool, error) {
	if ns := strings.TrimSpace(m.namespace); ns != "" {
		return ns, true, nil
	}
	return "default", false, nil
}
func (m *memoryClientConfig) ConfigAccess() clientcmd.ConfigAccess {
	return clientcmd.NewDefaultClientConfigLoadingRules()
}

// NewHelmActionConfigForCluster 基于 K8s.GetRestConfig 初始化 Helm v3 action.Configuration。
func NewHelmActionConfigForCluster(cluster, namespace string, logFn func(string, ...interface{})) (*action.Configuration, error) {
	conf, err := K8s.GetRestConfig(cluster)
	if err != nil {
		return nil, err
	}
	return newHelmActionConfigFromRestConfig(conf, namespace, logFn)
}

func newHelmActionConfigFromRestConfig(conf *rest.Config, namespace string, logFn func(string, ...interface{})) (*action.Configuration, error) {
	if conf == nil {
		return nil, errors.New("rest.Config 不能为空")
	}
	if logFn == nil {
		logFn = func(string, ...interface{}) {}
	}
	cfg := new(action.Configuration)
	if err := cfg.Init(newMemoryRESTClientGetter(conf, namespace), namespace, "secret", logFn); err != nil {
		return nil, fmt.Errorf("初始化 Helm action 配置失败: %w", err)
	}
	return cfg, nil
}

// 以 SDK 本次创建的存储键为准，避免锁外重查 latest 时归因到其他版本。
type rollbackStorage struct {
	driver.Driver
	createdKey string
}

func (s *rollbackStorage) Create(key string, rel *release.Release) error {
	if err := s.Driver.Create(key, rel); err != nil {
		return err
	}
	s.createdKey = key
	return nil
}

func helmSDKRollbackWithConfig(conf *rest.Config, namespace, releaseName string, targetRevision int) error {
	_, err := runHelmSDKRollback(conf, namespace, releaseName, targetRevision)
	return err
}

func runHelmSDKRollback(conf *rest.Config, namespace, releaseName string, targetRevision int) (string, error) {
	cfg, err := newHelmActionConfigFromRestConfig(conf, namespace, nil)
	if err != nil {
		return "", err
	}
	backend := &rollbackStorage{Driver: cfg.Releases.Driver}
	cfg.Releases.Driver = backend
	rb := action.NewRollback(cfg)
	rb.Version, rb.Timeout = targetRevision, marketHelmTimeout
	if err := rb.Run(releaseName); err != nil {
		return "", err
	}
	return backend.createdKey, nil
}

func helmSDKUninstallWithConfig(conf *rest.Config, namespace, releaseName string) (int, error) {
	cfg, err := newHelmActionConfigFromRestConfig(conf, namespace, nil)
	if err != nil {
		return 0, err
	}
	uninst := action.NewUninstall(cfg)
	uninst.Timeout = marketHelmTimeout
	resp, err := uninst.Run(releaseName)
	if err != nil {
		if errors.Is(err, driver.ErrReleaseNotFound) {
			return 0, ErrHelmReleaseNotFound
		}
		return 0, err
	}
	if resp != nil && resp.Release != nil {
		if docs := splitYAMLDocuments(resp.Release.Manifest); len(docs) > 0 {
			return len(docs), nil
		}
	}
	return 1, nil
}

// MarketHelmEngine 封装基于 Helm v3 SDK 的 Dry-Run 预览、安装、升级与补丁操作。
type MarketHelmEngine struct {
	repo     store.MarketRepository
	s3       *MarketS3Service
	registry *MarketRegistryService
}

// NewMarketHelmEngine 构造 Helm 引擎实例
func NewMarketHelmEngine(repo store.MarketRepository, s3 *MarketS3Service, reg *MarketRegistryService) *MarketHelmEngine {
	return &MarketHelmEngine{repo: repo, s3: s3, registry: reg}
}

// PreviewRelease 执行 Dry-Run 预览，输出 values/manifest unified diff、实时 Drift 检测、镜像解析、扩展预检、Hook 预检与 CRD diff。
func (e *MarketHelmEngine) PreviewRelease(ctx context.Context, req MarketPreviewRequest, ch *chart.Chart, targetArt *store.MarketImageArtifact) (*MarketPreviewResponse, error) {
	resp := &MarketPreviewResponse{
		DriftWarnings:         []string{},
		PreflightChecks:       []MarketPreflightCheck{},
		CrdDiffs:              []MarketCrdDiff{},
		SchemaErrors:          []string{},
		ResolvedImages:        []MarketResolvedImage{},
		RequiredRBACResources: []string{},
	}
	if ch == nil {
		return nil, fmt.Errorf("%w: 目标 Chart 不能为空", ErrBadRequest)
	}
	normCluster := K8s.Normalize(strings.TrimSpace(req.Cluster))
	ns, relName := strings.TrimSpace(req.Namespace), strings.TrimSpace(req.ReleaseName)
	if ns == "" || relName == "" {
		return nil, fmt.Errorf("%w: namespace 与 release_name 不能为空", ErrBadRequest)
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = "install"
	}
	actionCfg, _ := NewHelmActionConfigForCluster(normCluster, ns, nil)
	var existingRel *release.Release
	if actionCfg != nil && mode != "install" {
		if r, err := action.NewGet(actionCfg).Run(relName); err == nil {
			existingRel = r
		}
		if err := checkExpectedRevision(existingRel, req.ExpectedRevision, ns, relName); err != nil {
			return nil, err
		}
	}
	renderCh := ch
	if (mode == "upgrade_image" || mode == "patch_values") && existingRel != nil && existingRel.Chart != nil {
		renderCh = existingRel.Chart
	}
	targetRepo, targetTag, targetFullRef := e.resolveTargetImageRef(ctx, normCluster, targetArt, req.ImageTag)
	resp.TargetImageRef = targetFullRef

	userVals, err := parseYAMLValuesMap(req.ValuesYAML)
	if err != nil {
		return nil, fmt.Errorf("%w: values_yaml 解析失败: %v", ErrBadRequest, err)
	}
	var prevConfig map[string]interface{}
	var prevManifest string
	if existingRel != nil {
		prevConfig, prevManifest = deepCopyMap(existingRel.Config), existingRel.Manifest
	}
	effectiveVals := computeEffectiveValuesWithDefaults(mode, prevConfig, renderCh.Values, userVals, targetRepo, targetTag, req.UpdateImageOnChartUpgrade)
	effectiveVals, _ = e.alignChartValuesForCluster(ctx, normCluster, ns, renderCh, req.ChartStoredMeta, effectiveVals, req.RewriteValuesRegistry)
	if effBytes, err := yaml.Marshal(effectiveVals); err == nil {
		resp.EffectiveValuesYAML = string(effBytes)
	}
	if len(renderCh.Schema) > 0 {
		if err := chartutil.ValidateAgainstSingleSchema(coalesceMapsForSchema(renderCh.Values, effectiveVals), renderCh.Schema); err != nil {
			resp.SchemaErrors = append(resp.SchemaErrors, err.Error())
		}
	}
	resp.ValuesDiff = UnifiedTextDiff("current-values.yaml", "target-values.yaml", marshalYAMLOrEmpty(prevConfig), resp.EffectiveValuesYAML)

	rewritePR := e.buildImageRewritePostRenderer(ctx, normCluster, renderCh, req.ChartStoredMeta, req.Artifacts, targetArt, req.ImageOverrides, nil)
	renderedManifest, renderedWithHooks, dryErr := e.renderDryRunManifestWithHooks(actionCfg, normCluster, mode, ns, relName, renderCh, effectiveVals, rewritePR)
	if rewritePR != nil && rewritePR.Resolved != nil {
		resp.ResolvedImages = rewritePR.Resolved
		resp.RewrittenImageCount = rewritePR.RewrittenCount
	}
	if dryErr != nil {
		resp.PreflightChecks = append(resp.PreflightChecks, MarketPreflightCheck{Name: "helm_dry_run", Status: "fail", Message: dryErr.Error()})
	} else {
		resp.PreflightChecks = append(resp.PreflightChecks, MarketPreflightCheck{Name: "helm_dry_run", Status: "pass", Message: "Helm 模板渲染与预演通过"})
	}
	if err := validateHelmChartAndManifestWithOptions(ctx, normCluster, req.Principal, ns, renderCh, renderedWithHooks, mode == "install", req.UpgradeCRDs); err != nil {
		return nil, err
	}
	resp.ManifestDiff = UnifiedTextDiff("current-manifest.yaml", "target-manifest.yaml", RedactManifestSecrets(prevManifest), RedactManifestSecrets(renderedManifest))

	var kubeClient kubernetes.Interface
	if cs, kerr := K8s.GetClient(normCluster); kerr == nil && cs != nil {
		kubeClient = cs
	}
	dyn, mapper, _ := Helm.GetDynamicAndMapper(normCluster)
	if prevManifest != "" && dyn != nil && mapper != nil {
		resp.DriftWarnings = detectManifestLiveDrift(ctx, dyn, mapper, ns, prevManifest)
	}
	resp.PreflightChecks = append(resp.PreflightChecks, e.runPreflightChecks(ctx, ns, relName, kubeClient, renderedManifest, targetArt)...)
	extRes := RunExtendedPreflightChecks(ctx, kubeClient, ns, relName, renderedWithHooks, extractRequiredNodeLabels(req.ChartStoredMeta))
	resp.PreflightChecks = append(resp.PreflightChecks, extRes.Checks...)
	resp.RequiredRBACResources = extRes.RequiredRBACResources
	if resp.RequiredRBACResources == nil {
		resp.RequiredRBACResources = []string{}
	}
	var hooksSpec *MarketBundleHooksSpec
	if req.ChartStoredMeta != nil {
		hooksSpec = req.ChartStoredMeta.HooksSpec
	}
	hp := BuildMarketHooksPreview(hooksSpec, req.Hooks)
	resp.HookPreview = &hp
	resp.CrdDiffs = computeChartCRDDiffs(ctx, dyn, mapper, renderCh)
	if dryErr == nil {
		if ownChk, _ := checkHelmManifestOwnershipConflicts(ctx, kubeClient, dyn, mapper, mode, ns, relName, renderedManifest, renderCh); ownChk != nil {
			resp.PreflightChecks = append(resp.PreflightChecks, *ownChk)
		}
	}
	if mode == "install" || mode == "upgrade_chart" {
		if crdChk := buildStaleCRDPreflightCheck(resp.CrdDiffs, req.UpgradeCRDs); crdChk != nil {
			resp.PreflightChecks = append(resp.PreflightChecks, *crdChk)
		}
	}
	return resp, nil
}

func (e *MarketHelmEngine) resolveTargetImageRef(ctx context.Context, cluster string, art *store.MarketImageArtifact, explicitTag string) (repo, tag, fullRef string) {
	if art == nil {
		return "", strings.TrimSpace(explicitTag), ""
	}
	eff := *art
	if strings.TrimSpace(explicitTag) != "" {
		eff.ImageTag = strings.TrimSpace(explicitTag)
	}
	if e.registry != nil {
		if reg, err := e.registry.ResolveRegistry(ctx, cluster); err == nil && reg != nil {
			_, pullRef, _ := BuildTargetImageRef(reg, eff)
			r, _, t := SplitImageRef(pullRef)
			return r, t, pullRef
		}
	}
	r, _, t := SplitImageRef(eff.SourceImage)
	if eff.ImageTag != "" {
		t = eff.ImageTag
	}
	return r, t, r + ":" + t
}

func computeEffectiveValues(mode string, prevConfig, userVals map[string]interface{}, imageRepo, imageTag string, updateImage bool) map[string]interface{} {
	return computeEffectiveValuesWithDefaults(mode, prevConfig, nil, userVals, imageRepo, imageTag, updateImage)
}

func computeEffectiveValuesWithDefaults(mode string, prevConfig, chartDefaults, userVals map[string]interface{}, imageRepo, imageTag string, updateImage bool) map[string]interface{} {
	switch mode {
	case "upgrade_image":
		base := nonNilValuesMap(deepCopyMap(prevConfig))
		if imageRepo != "" || imageTag != "" {
			patchEffectiveImageRef(base, chartDefaults, imageRepo, imageTag)
		}
		return base
	case "patch_values":
		return mergeMaps(nonNilValuesMap(deepCopyMap(prevConfig)), deepCopyMap(userVals))
	case "upgrade_chart":
		base := mergeMaps(nonNilValuesMap(deepCopyMap(prevConfig)), deepCopyMap(userVals))
		if updateImage {
			if imageRepo != "" || imageTag != "" {
				patchEffectiveImageRef(base, chartDefaults, imageRepo, imageTag)
			}
		} else if prevConfig != nil {
			if prevRepo, prevTag := extractEffectiveImageRef(prevConfig, chartDefaults); prevRepo != "" || prevTag != "" {
				patchEffectiveImageRef(base, chartDefaults, prevRepo, prevTag)
			}
		}
		return base
	default:
		base := nonNilValuesMap(deepCopyMap(userVals))
		if imageRepo != "" || imageTag != "" {
			patchEffectiveImageRef(base, chartDefaults, imageRepo, imageTag)
		}
		return base
	}
}

func checkExpectedRevision(existingRel *release.Release, expected int, ns, relName string) error {
	if expected <= 0 {
		return nil
	}
	if existingRel == nil {
		return fmt.Errorf("%w: Release %s/%s 当前不存在，与期望修订号 v%d 不一致", ErrMarketConflict, ns, relName, expected)
	}
	if existingRel.Version != expected {
		return fmt.Errorf("%w: Release %s/%s 当前修订号为 v%d，与期望 v%d 不一致", ErrMarketConflict, ns, relName, existingRel.Version, expected)
	}
	return nil
}

func configureInstallAction(inst *action.Install, ns, relName string, createNS, atomic bool, pr postrender.PostRenderer) {
	if inst == nil {
		return
	}
	inst.Namespace = ns
	inst.ReleaseName = relName
	// IncludeCRDs 仅限 ClientOnly 预览导出；真实安装由 Helm installCRDs 自动安装 crds/，开启会导致带归属标签重复创建并自撞。
	inst.IncludeCRDs = false
	inst.SkipCRDs = false
	inst.Timeout = marketHelmTimeout
	inst.CreateNamespace = createNS
	if pr != nil {
		inst.PostRenderer = pr
	}
	if atomic {
		inst.Atomic, inst.Wait = true, true
	}
}

func configureUpgradeAction(upg *action.Upgrade, mode, ns string, atomic bool, pr postrender.PostRenderer) {
	upg.Namespace = ns
	upg.Timeout = marketHelmTimeout
	upg.ResetValues = false
	upg.ReuseValues = false
	upg.ResetThenReuseValues = false
	switch mode {
	case "upgrade_chart":
		upg.ResetThenReuseValues = true
	default:
		upg.ReuseValues = true
	}
	if atomic {
		upg.Atomic, upg.Wait = true, true
	}
	if pr != nil {
		upg.PostRenderer = pr
	}
}

func (e *MarketHelmEngine) renderDryRunManifestWithHooks(cfg *action.Configuration, cluster, mode, ns, relName string, ch *chart.Chart, vals map[string]interface{}, pr postrender.PostRenderer) (manifest string, fullWithHooks string, err error) {
	if cfg != nil && mode != "install" {
		upg := action.NewUpgrade(cfg)
		upg.DryRun, upg.DryRunOption = true, "client"
		configureUpgradeAction(upg, mode, ns, false, pr)
		if rel, uerr := upg.Run(relName, ch, vals); uerr == nil && rel != nil {
			return rel.Manifest, combineManifestAndHooks(rel.Manifest, rel.Hooks), nil
		} else if uerr != nil && !errors.Is(uerr, driver.ErrReleaseNotFound) {
			return "", "", uerr
		}
	}
	// ClientOnly=true 会就地改写 actionCfg.Capabilities/KubeClient/Releases，必须使用隔离的内存配置，避免污染调用方既有 cfg。
	dryCfg := &action.Configuration{
		Releases:   storage.Init(driver.NewMemory()),
		KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		Log:        func(string, ...interface{}) {},
	}
	caps := resolveClusterHelmCapabilities(cluster, cfg)
	inst := action.NewInstall(dryCfg)
	inst.Namespace, inst.ReleaseName, inst.DryRun, inst.DryRunOption, inst.ClientOnly, inst.IncludeCRDs, inst.PostRenderer = ns, relName, true, "client", true, true, pr
	if caps != nil {
		kv := caps.KubeVersion
		inst.KubeVersion = &kv
		if len(caps.APIVersions) > 0 {
			inst.APIVersions = append(chartutil.VersionSet(nil), caps.APIVersions...)
		}
	}
	rel, ierr := inst.Run(ch, vals)
	if ierr != nil {
		return "", "", ierr
	}
	return rel.Manifest, combineManifestAndHooks(rel.Manifest, rel.Hooks), nil
}

// InstallRelease 执行 Helm Chart 安装并保持 Release 分布式锁。
func (e *MarketHelmEngine) InstallRelease(ctx context.Context, req MarketDeployRequest, ch *chart.Chart, targetArt *store.MarketImageArtifact, logFn func(string)) (*release.Release, error) {
	normCluster, ns, relName := K8s.Normalize(strings.TrimSpace(req.Cluster)), strings.TrimSpace(req.Namespace), strings.TrimSpace(req.ReleaseName)
	return e.withReleaseLock(ctx, normCluster, ns, relName, func() (*release.Release, error) {
		cfg, err := NewHelmActionConfigForCluster(normCluster, ns, wrapHelmLog(logFn))
		if err != nil {
			return nil, err
		}
		userVals, err := parseYAMLValuesMap(req.ValuesYAML)
		if err != nil {
			return nil, fmt.Errorf("%w: values_yaml 解析失败: %v", ErrBadRequest, err)
		}
		targetRepo, targetTag, _ := e.resolveTargetImageRef(ctx, normCluster, targetArt, req.ImageTag)
		effVals := computeEffectiveValuesWithDefaults("install", nil, ch.Values, userVals, targetRepo, targetTag, true)
		effVals, _ = e.alignChartValuesForCluster(ctx, normCluster, ns, ch, req.ChartStoredMeta, effVals, req.RewriteValuesRegistry)
		dryPR := e.buildImageRewritePostRenderer(ctx, normCluster, ch, req.ChartStoredMeta, req.Artifacts, targetArt, req.ImageOverrides, nil)
		_, fullRendered, dryErr := e.renderDryRunManifestWithHooks(cfg, normCluster, "install", ns, relName, ch, effVals, dryPR)
		if dryErr != nil {
			return nil, dryErr
		}
		if err := validateHelmChartAndManifestWithOptions(ctx, normCluster, req.Principal, ns, ch, fullRendered, true, req.UpgradeCRDs); err != nil {
			return nil, err
		}
		crdApplied := false
		if req.UpgradeCRDs && len(ch.CRDObjects()) > 0 {
			if err := applyChartCRDsSSA(ctx, normCluster, ch, logFn); err != nil {
				return nil, fmt.Errorf("同步应用 Chart CRDs 失败: %w", err)
			}
			crdApplied = true
			if refreshedCfg, rerr := NewHelmActionConfigForCluster(normCluster, ns, wrapHelmLog(logFn)); rerr != nil {
				if logFn != nil {
					logFn(fmt.Sprintf("刷新 Helm 客户端缓存失败，沿用既有配置: %v", rerr))
				}
			} else if refreshedCfg != nil {
				cfg = refreshedCfg
			}
		}
		inst := action.NewInstall(cfg)
		guardPR := &helmGuardPostRenderer{ctx: ctx, cluster: normCluster, principal: req.Principal, targetNS: ns}
		pr := e.buildImageRewritePostRenderer(ctx, normCluster, ch, req.ChartStoredMeta, req.Artifacts, targetArt, req.ImageOverrides, guardPR)
		configureInstallAction(inst, ns, relName, shouldCreateNamespaceForInstall(normCluster, req.Principal, ns), req.Atomic, pr)
		if crdApplied {
			// CRD 已通过 SSA 应用并等待 Established=True，跳过 Helm 重复创建以避免冲突或 Skipping 噪声。
			inst.SkipCRDs = true
		}
		return inst.RunWithContext(ctx, ch, effVals)
	})
}

// UpgradeImageOnly 锁定当前 Chart 版本并保留既有 Config，仅替换镜像 repo/tag 并以 ReuseValues=true 升级。
func (e *MarketHelmEngine) UpgradeImageOnly(ctx context.Context, req MarketDeployRequest, currentChart *chart.Chart, targetArt *store.MarketImageArtifact, logFn func(string)) (*release.Release, error) {
	normCluster, ns, relName := K8s.Normalize(strings.TrimSpace(req.Cluster)), strings.TrimSpace(req.Namespace), strings.TrimSpace(req.ReleaseName)
	return e.withReleaseLock(ctx, normCluster, ns, relName, func() (*release.Release, error) {
		cfg, err := NewHelmActionConfigForCluster(normCluster, ns, wrapHelmLog(logFn))
		if err != nil {
			return nil, err
		}
		existingRel, err := action.NewGet(cfg).Run(relName)
		if err != nil {
			return nil, fmt.Errorf("获取现有 Helm Release 失败: %w", err)
		}
		if err := checkExpectedRevision(existingRel, req.ExpectedRevision, ns, relName); err != nil {
			return nil, err
		}
		ch := existingRel.Chart
		if ch == nil {
			ch = currentChart
		}
		if ch == nil {
			return nil, errors.New("无法加载当前 Release 对应的 Chart")
		}
		targetRepo, targetTag, _ := e.resolveTargetImageRef(ctx, normCluster, targetArt, req.ImageTag)
		if targetRepo == "" && targetTag == "" {
			return nil, fmt.Errorf("%w: 未解析出目标镜像地址", ErrBadRequest)
		}
		effVals := computeEffectiveValuesWithDefaults("upgrade_image", existingRel.Config, ch.Values, nil, targetRepo, targetTag, true)
		effVals, _ = e.alignChartValuesForCluster(ctx, normCluster, ns, ch, req.ChartStoredMeta, effVals, req.RewriteValuesRegistry)
		dryPR := e.buildImageRewritePostRenderer(ctx, normCluster, ch, req.ChartStoredMeta, req.Artifacts, targetArt, req.ImageOverrides, nil)
		_, fullRendered, dryErr := e.renderDryRunManifestWithHooks(cfg, normCluster, "upgrade_image", ns, relName, ch, effVals, dryPR)
		if dryErr != nil {
			return nil, dryErr
		}
		if err := validateHelmChartAndManifestWithOptions(ctx, normCluster, req.Principal, ns, ch, fullRendered, false, false); err != nil {
			return nil, err
		}
		upg := action.NewUpgrade(cfg)
		guardPR := &helmGuardPostRenderer{ctx: ctx, cluster: normCluster, principal: req.Principal, targetNS: ns}
		pr := e.buildImageRewritePostRenderer(ctx, normCluster, ch, req.ChartStoredMeta, req.Artifacts, targetArt, req.ImageOverrides, guardPR)
		configureUpgradeAction(upg, "upgrade_image", ns, req.Atomic, pr)
		return upg.RunWithContext(ctx, relName, ch, effVals)
	})
}

// UpgradeChart 执行 Chart 版本升级（ResetThenReuseValues=true，显式控制 update_image_on_chart_upgrade 与可选 CRD SSA）。
func (e *MarketHelmEngine) UpgradeChart(ctx context.Context, req MarketDeployRequest, targetChart *chart.Chart, targetArt *store.MarketImageArtifact, logFn func(string)) (*release.Release, error) {
	normCluster, ns, relName := K8s.Normalize(strings.TrimSpace(req.Cluster)), strings.TrimSpace(req.Namespace), strings.TrimSpace(req.ReleaseName)
	return e.withReleaseLock(ctx, normCluster, ns, relName, func() (*release.Release, error) {
		cfg, err := NewHelmActionConfigForCluster(normCluster, ns, wrapHelmLog(logFn))
		if err != nil {
			return nil, err
		}
		existingRel, err := action.NewGet(cfg).Run(relName)
		if err != nil {
			return nil, fmt.Errorf("获取现有 Helm Release 失败: %w", err)
		}
		if err := checkExpectedRevision(existingRel, req.ExpectedRevision, ns, relName); err != nil {
			return nil, err
		}
		userVals, err := parseYAMLValuesMap(req.ValuesYAML)
		if err != nil {
			return nil, fmt.Errorf("%w: values_yaml 解析失败: %v", ErrBadRequest, err)
		}
		targetRepo, targetTag, _ := e.resolveTargetImageRef(ctx, normCluster, targetArt, req.ImageTag)
		effVals := computeEffectiveValuesWithDefaults("upgrade_chart", existingRel.Config, targetChart.Values, userVals, targetRepo, targetTag, req.UpdateImageOnChartUpgrade)
		effVals, _ = e.alignChartValuesForCluster(ctx, normCluster, ns, targetChart, req.ChartStoredMeta, effVals, req.RewriteValuesRegistry)
		dryPR := e.buildImageRewritePostRenderer(ctx, normCluster, targetChart, req.ChartStoredMeta, req.Artifacts, targetArt, req.ImageOverrides, nil)
		_, fullRendered, dryErr := e.renderDryRunManifestWithHooks(cfg, normCluster, "upgrade_chart", ns, relName, targetChart, effVals, dryPR)
		if dryErr != nil {
			return nil, dryErr
		}
		if err := validateHelmChartAndManifestWithOptions(ctx, normCluster, req.Principal, ns, targetChart, fullRendered, false, req.UpgradeCRDs); err != nil {
			return nil, err
		}
		if req.UpgradeCRDs {
			if err := applyChartCRDsSSA(ctx, normCluster, targetChart, logFn); err != nil {
				return nil, fmt.Errorf("升级 Chart CRDs 失败: %w", err)
			}
			if len(targetChart.CRDObjects()) > 0 {
				if refreshedCfg, rerr := NewHelmActionConfigForCluster(normCluster, ns, wrapHelmLog(logFn)); rerr != nil {
					if logFn != nil {
						logFn(fmt.Sprintf("刷新 Helm 客户端缓存失败，沿用既有配置: %v", rerr))
					}
				} else if refreshedCfg != nil {
					cfg = refreshedCfg
				}
			}
		}
		upg := action.NewUpgrade(cfg)
		guardPR := &helmGuardPostRenderer{ctx: ctx, cluster: normCluster, principal: req.Principal, targetNS: ns}
		pr := e.buildImageRewritePostRenderer(ctx, normCluster, targetChart, req.ChartStoredMeta, req.Artifacts, targetArt, req.ImageOverrides, guardPR)
		configureUpgradeAction(upg, "upgrade_chart", ns, req.Atomic, pr)
		return upg.RunWithContext(ctx, relName, targetChart, effVals)
	})
}

// ApplyValuesPatch 对既有 Release 执行增量 Values 补丁（含 expected_revision 乐观锁与 Valkey 锁）。
func (e *MarketHelmEngine) ApplyValuesPatch(ctx context.Context, req MarketDeployRequest, patchValues map[string]interface{}, logFn func(string)) (*release.Release, error) {
	normCluster, ns, relName := K8s.Normalize(strings.TrimSpace(req.Cluster)), strings.TrimSpace(req.Namespace), strings.TrimSpace(req.ReleaseName)
	return e.withReleaseLock(ctx, normCluster, ns, relName, func() (*release.Release, error) {
		cfg, err := NewHelmActionConfigForCluster(normCluster, ns, wrapHelmLog(logFn))
		if err != nil {
			return nil, err
		}
		existingRel, err := action.NewGet(cfg).Run(relName)
		if err != nil {
			return nil, fmt.Errorf("获取现有 Helm Release 失败: %w", err)
		}
		if err := checkExpectedRevision(existingRel, req.ExpectedRevision, ns, relName); err != nil {
			return nil, err
		}
		if existingRel.Chart == nil {
			return nil, errors.New("现有 Helm Release 缺少 Chart 快照")
		}
		vals := deepCopyMap(patchValues)
		if len(vals) == 0 && strings.TrimSpace(req.ValuesYAML) != "" {
			if vals, err = parseYAMLValuesMap(req.ValuesYAML); err != nil {
				return nil, fmt.Errorf("%w: values_yaml 解析失败: %v", ErrBadRequest, err)
			}
		}
		effVals := computeEffectiveValuesWithDefaults("patch_values", existingRel.Config, existingRel.Chart.Values, vals, "", "", false)
		effVals, _ = e.alignChartValuesForCluster(ctx, normCluster, ns, existingRel.Chart, req.ChartStoredMeta, effVals, req.RewriteValuesRegistry)
		dryPR := e.buildImageRewritePostRenderer(ctx, normCluster, existingRel.Chart, req.ChartStoredMeta, req.Artifacts, nil, req.ImageOverrides, nil)
		_, fullRendered, dryErr := e.renderDryRunManifestWithHooks(cfg, normCluster, "patch_values", ns, relName, existingRel.Chart, effVals, dryPR)
		if dryErr != nil {
			return nil, dryErr
		}
		if err := validateHelmChartAndManifestWithOptions(ctx, normCluster, req.Principal, ns, existingRel.Chart, fullRendered, false, false); err != nil {
			return nil, err
		}
		upg := action.NewUpgrade(cfg)
		guardPR := &helmGuardPostRenderer{ctx: ctx, cluster: normCluster, principal: req.Principal, targetNS: ns}
		pr := e.buildImageRewritePostRenderer(ctx, normCluster, existingRel.Chart, req.ChartStoredMeta, req.Artifacts, nil, req.ImageOverrides, guardPR)
		configureUpgradeAction(upg, "patch_values", ns, req.Atomic, pr)
		return upg.RunWithContext(ctx, relName, existingRel.Chart, effVals)
	})
}

func (e *MarketHelmEngine) withReleaseLock(ctx context.Context, cluster, ns, releaseName string, fn func() (*release.Release, error)) (*release.Release, error) {
	return withMarketReleaseLock(ctx, cluster, ns, releaseName, fn)
}
func wrapHelmLog(fn func(string)) func(string, ...interface{}) {
	if fn == nil {
		return func(string, ...interface{}) {}
	}
	return func(format string, args ...interface{}) { fn(fmt.Sprintf(format, args...)) }
}

func (e *MarketHelmEngine) runPreflightChecks(ctx context.Context, ns, releaseName string, client kubernetes.Interface, renderedManifest string, targetArt *store.MarketImageArtifact) []MarketPreflightCheck {
	checks := make([]MarketPreflightCheck, 0, 4)
	desiredNodePorts, manifestSecrets := make(map[int32]string), make(map[string]bool)
	var desiredTLSSecrets []string
	for _, doc := range splitYAMLDocuments(renderedManifest) {
		var u unstructured.Unstructured
		if jb, err := yaml.YAMLToJSON([]byte(doc)); err == nil && len(jb) > 0 && u.UnmarshalJSON(jb) == nil {
			switch u.GetKind() {
			case "Secret":
				if u.GetName() != "" {
					manifestSecrets[u.GetName()] = true
				}
			case "Service":
				if t, _, _ := unstructured.NestedString(u.Object, "spec", "type"); strings.EqualFold(t, "NodePort") {
					ports, _, _ := unstructured.NestedSlice(u.Object, "spec", "ports")
					for _, pr := range ports {
						if pm, ok := pr.(map[string]interface{}); ok {
							if np, ok := toInt32(pm["nodePort"]); ok && np > 0 {
								desiredNodePorts[np] = u.GetName()
							}
						}
					}
				}
			case "Ingress":
				tlsList, _, _ := unstructured.NestedSlice(u.Object, "spec", "tls")
				for _, tr := range tlsList {
					if tm, ok := tr.(map[string]interface{}); ok {
						if sn, ok := tm["secretName"].(string); ok && strings.TrimSpace(sn) != "" {
							desiredTLSSecrets = append(desiredTLSSecrets, strings.TrimSpace(sn))
						}
					}
				}
			}
		}
	}
	if client != nil && len(desiredNodePorts) > 0 {
		pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		svcList, err := client.CoreV1().Services("").List(pCtx, metav1.ListOptions{})
		cancel()
		if err == nil {
			var conflicts []string
			for _, svc := range svcList.Items {
				if svc.Labels["app.kubernetes.io/instance"] == releaseName && svc.Namespace == ns {
					continue
				}
				for _, p := range svc.Spec.Ports {
					if targetSvc, used := desiredNodePorts[p.NodePort]; used && !(svc.Namespace == ns && svc.Name == targetSvc) {
						conflicts = append(conflicts, fmt.Sprintf("NodePort %d 已被 %s/%s 占用", p.NodePort, svc.Namespace, svc.Name))
					}
				}
			}
			st, msg := "pass", "NodePort 端口无冲突"
			if len(conflicts) > 0 {
				st, msg = "fail", strings.Join(conflicts, "; ")
			}
			checks = append(checks, MarketPreflightCheck{Name: "nodeport_conflict", Status: st, Message: msg})
		}
	}
	if client != nil && len(desiredTLSSecrets) > 0 {
		sCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		var missing []string
		for _, sn := range desiredTLSSecrets {
			if !manifestSecrets[sn] {
				if _, err := client.CoreV1().Secrets(ns).Get(sCtx, sn, metav1.GetOptions{}); apierrors.IsNotFound(err) {
					missing = append(missing, sn)
				}
			}
		}
		cancel()
		st, msg := "pass", "Ingress TLS Secret 就绪"
		if len(missing) > 0 {
			st, msg = "warn", "Ingress 引用的 TLS Secret 尚不存在: "+strings.Join(missing, ", ")
		}
		checks = append(checks, MarketPreflightCheck{Name: "tls_secrets", Status: st, Message: msg})
	}
	if client != nil && targetArt != nil && targetArt.Arch != "" && e.registry != nil {
		if archs := e.registry.ClusterNodeArchs(ctx, client); len(archs) > 0 {
			st, msg := "pass", fmt.Sprintf("节点架构兼容 (%s)", targetArt.Arch)
			if !containsStringCI(archs, targetArt.Arch) {
				st, msg = "warn", fmt.Sprintf("镜像架构 (%s) 与集群节点架构 (%s) 不一致", targetArt.Arch, strings.Join(archs, ","))
			}
			checks = append(checks, MarketPreflightCheck{Name: "node_arch", Status: st, Message: msg})
		}
	}
	return checks
}

func computeChartCRDDiffs(ctx context.Context, dyn dynamic.Interface, mapper meta.RESTMapper, ch *chart.Chart) []MarketCrdDiff {
	crds := ch.CRDObjects()
	diffs := make([]MarketCrdDiff, 0, len(crds))
	if len(crds) == 0 {
		return diffs
	}
	crdGVR := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	if mapper != nil {
		if m, err := mapper.RESTMapping(schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}, "v1"); err == nil {
			crdGVR = m.Resource
		}
	}
	cCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, c := range crds {
		if c.File == nil {
			continue
		}
		for _, doc := range splitYAMLDocuments(string(c.File.Data)) {
			jb, err := yaml.YAMLToJSON([]byte(doc))
			var obj unstructured.Unstructured
			if err != nil || string(jb) == "null" || obj.UnmarshalJSON(jb) != nil || obj.GetName() == "" {
				continue
			}
			if dyn == nil {
				diffs = append(diffs, MarketCrdDiff{Name: obj.GetName(), Action: "create", Diff: UnifiedTextDiff("live", "target", "", doc)})
				continue
			}
			live, err := dyn.Resource(crdGVR).Get(cCtx, obj.GetName(), metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				diffs = append(diffs, MarketCrdDiff{Name: obj.GetName(), Action: "create", Diff: UnifiedTextDiff("live", "target", "", doc)})
				continue
			}
			if err != nil || live == nil {
				continue
			}
			liveSpec, _ := yaml.Marshal(live.Object["spec"])
			wantSpec, _ := yaml.Marshal(obj.Object["spec"])
			d := UnifiedTextDiff("live-spec.yaml", "target-spec.yaml", string(liveSpec), string(wantSpec))
			act := "unchanged"
			if strings.TrimSpace(d) != "" {
				act = "update"
			}
			diffs = append(diffs, MarketCrdDiff{Name: obj.GetName(), Action: act, Diff: d})
		}
	}
	sort.Slice(diffs, func(i, j int) bool { return diffs[i].Name < diffs[j].Name })
	return diffs
}
func LoadChartFromTGZBytes(tgz []byte) (*chart.Chart, error) {
	if len(tgz) == 0 {
		return nil, errors.New("chart archive bytes empty")
	}
	return loader.LoadArchive(bytes.NewReader(tgz))
}
func buildReleaseItemDTO(b store.MarketReleaseBinding, app *store.MarketApp, latestCV *store.MarketChartVersion, live *HelmReleaseSummary) MarketReleaseItem {
	item := MarketReleaseItem{
		ID: b.ID, Cluster: b.Cluster, Namespace: b.Namespace, ReleaseName: b.ReleaseName, AppID: b.AppID,
		ChartName: b.ChartName, ChartVersion: b.ChartVersion, Variant: firstNonEmpty(b.Variant, "default"),
		Revision: b.Revision, Status: b.Status,
		ValuesYAML: b.ValuesYAML, LastTaskID: b.LastTaskID, LastError: b.LastError, UpdatedAt: b.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if app != nil {
		item.AppDisplayName = firstNonEmpty(app.DisplayName, app.Name)
	}
	if live != nil {
		item.ChartVersion, item.AppVersion, item.Revision = firstNonEmpty(live.ChartVersion, item.ChartVersion), live.AppVersion, live.Revision
		item.Status = firstNonEmpty(live.Status, item.Status)
	}
	valuesInSync := live == nil || b.Revision == 0 || live.Revision == 0 || live.Revision == b.Revision
	if valuesInSync {
		if vals, err := parseYAMLValuesMap(b.ValuesYAML); err == nil {
			if r, t := ExtractValuesImageRef(vals); r != "" || t != "" {
				if r != "" && t != "" {
					item.CurrentImageRef = r + ":" + t
				}
				if t != "" {
					item.AppVersion = t
				}
			}
		}
	}
	if latestCV != nil {
		item.LatestChartVersion, item.LatestAppVersion = latestCV.Version, latestCV.AppVersion
		item.HasChartUpdate = item.ChartVersion != "" && compareSemVerDesc(latestCV.Version, item.ChartVersion) < 0
		item.HasImageUpdate = latestCV.AppVersion != "" && item.AppVersion != "" && latestCV.AppVersion != item.AppVersion
	}
	return item
}
func toReleaseTaskView(t store.MarketReleaseTask) MarketReleaseTaskView {
	logs := []string{}
	if s := strings.TrimSpace(t.LogText); s != "" {
		logs = strings.Split(s, "\n")
	}
	lastMsg, pct, stage := "", 10, t.Status
	if len(logs) > 0 {
		lastMsg = logs[len(logs)-1]
	}
	switch t.Status {
	case "running":
		pct, stage = 50, "executing"
	case "succeeded":
		pct, stage = 100, "completed"
	case "failed", "cancelled":
		pct = 100
	}
	view := MarketReleaseTaskView{
		ID: t.ID, TaskID: t.ID, Cluster: t.Cluster, Namespace: t.Namespace, ReleaseName: t.ReleaseName, AppID: t.AppID,
		ChartVersion: t.TargetVersion, TargetVersion: t.TargetVersion, Action: t.Action, Mode: t.Action, Status: t.Status,
		Stage: stage, ProgressPct: pct, Logs: logs, Message: lastMsg, ErrorText: t.ErrorText, Revision: t.Revision,
		CreatedAt: t.CreatedAt.UTC().Format(time.RFC3339), UpdatedAt: t.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if t.StartedAt != nil {
		view.StartedAt = t.StartedAt.UTC().Format(time.RFC3339)
	}
	if t.FinishedAt != nil {
		view.FinishedAt = t.FinishedAt.UTC().Format(time.RFC3339)
	}
	return view
}
