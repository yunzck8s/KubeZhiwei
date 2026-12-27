package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

var (
	marketReleaseTaskHeartbeatInterval = 30 * time.Second
	marketReleaseTaskReapInterval      = 1 * time.Minute
	marketReleaseTaskPersistTimeout    = 15 * time.Second
)

// MarketAppSummary 应用目录摘要 DTO
type MarketAppSummary struct {
	ID                 string   `json:"id"`
	AppID              string   `json:"app_id"`
	Slug               string   `json:"slug"`
	Name               string   `json:"name"`
	DisplayName        string   `json:"display_name"`
	Category           string   `json:"category"`
	AppType            string   `json:"app_type"`
	RuntimeType        string   `json:"runtime_type"`
	LatestPackageKind  string   `json:"package_kind,omitempty"`
	Description        string   `json:"description"`
	IconURL            string   `json:"icon_url,omitempty"`
	HomeURL            string   `json:"home_url,omitempty"`
	LatestChartVersion string   `json:"latest_chart_version"`
	LatestVersion      string   `json:"latest_version"`
	LatestAppVersion   string   `json:"latest_app_version"`
	DefaultNamespace   string   `json:"default_namespace,omitempty"`
	ChartCount         int      `json:"chart_count"`
	ImageCount         int      `json:"image_count"`
	ReleaseCount       int      `json:"release_count"`
	StackInstanceCount int      `json:"stack_instance_count,omitempty"`
	StorageBytes       int64    `json:"storage_bytes,omitempty"`
	ImageArchiveCount  int      `json:"image_archive_count,omitempty"`
	SoonestExpireAt    string   `json:"soonest_expire_at,omitempty"`
	EvictedImageCount  int      `json:"evicted_image_count,omitempty"`
	PinnedArchiveCount int      `json:"pinned_archive_count,omitempty"`
	StepCount          int      `json:"step_count,omitempty"`
	VariantCount       int      `json:"variant_count,omitempty"`
	Labels             []string `json:"labels"`
	Status             string   `json:"status"`
	CreatedAt          string   `json:"created_at"`
	UpdatedAt          string   `json:"updated_at"`
}

var (
	marketSvcMu      sync.Mutex
	marketSvcDefault *MarketService
)

// MarketService 应用市场领域服务编排器
type MarketService struct {
	repoOverride store.MarketRepository
	kvOverride   store.KVConfigRepository
	s3Override   *MarketS3Service
	registry     *MarketRegistryService
	engine       *MarketHelmEngine

	maintMu     sync.Mutex
	maintCancel context.CancelFunc
	maintDone   chan struct{}
}

// InitMarketService 获取全局应用市场服务实例并启动后台过期分片清理与僵尸任务回收循环。
func InitMarketService() *MarketService {
	svc := GetMarketService()
	svc.StartBackgroundMaintenance(context.Background())
	return svc
}

// GetMarketService 返回全局单例 MarketService。
func GetMarketService() *MarketService {
	marketSvcMu.Lock()
	defer marketSvcMu.Unlock()
	if marketSvcDefault == nil {
		marketSvcDefault = &MarketService{}
	}
	return marketSvcDefault
}

// SetMarketServiceForTest 替换全局 MarketService 单例并返回恢复函数。
func SetMarketServiceForTest(s *MarketService) func() {
	marketSvcMu.Lock()
	prev := marketSvcDefault
	marketSvcDefault = s
	marketSvcMu.Unlock()
	return func() { marketSvcMu.Lock(); marketSvcDefault = prev; marketSvcMu.Unlock() }
}

// NewMarketServiceWithDeps 使用显式注入依赖构建 MarketService 实例。
func NewMarketServiceWithDeps(repo store.MarketRepository, s3 *MarketS3Service, reg *MarketRegistryService, eng *MarketHelmEngine) *MarketService {
	if reg == nil {
		reg = NewMarketRegistryService(repo, s3)
	}
	if eng == nil {
		eng = NewMarketHelmEngine(repo, s3, reg)
	}
	return &MarketService{repoOverride: repo, s3Override: s3, registry: reg, engine: eng}
}

func newMarketID(prefix string, n int) string { return prefix + strings.ReplaceAll(uuid.NewString(), "-", "")[:n] }

func wrapMarketNotFound(err error, msg string) error {
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: %s", ErrMarketNotFound, msg)
	}
	return err
}

func (s *MarketService) repo() store.MarketRepository {
	if s != nil && s.repoOverride != nil { return s.repoOverride }
	if rt := GetHARuntime(); rt != nil { return rt.Market }
	return nil
}

func (s *MarketService) s3() *MarketS3Service {
	if s != nil && s.s3Override != nil { return s.s3Override }
	return GetMarketS3Service()
}

// RegSvc 返回集群镜像仓库服务实例。
func (s *MarketService) RegSvc() *MarketRegistryService {
	if s != nil && s.registry != nil { return s.registry }
	return NewMarketRegistryService(s.repo(), s.s3())
}

func (s *MarketService) helmEngine() *MarketHelmEngine {
	if s != nil && s.engine != nil { return s.engine }
	return NewMarketHelmEngine(s.repo(), s.s3(), s.RegSvc())
}

func (s *MarketService) readyRepo() (store.MarketRepository, error) {
	if st := s.GetStatus(context.Background()); !st.Ready {
		return nil, fmt.Errorf("%w: %s", ErrMarketNotReady, st.Reason)
	}
	return s.repo(), nil
}

// CheckReady 校验应用市场 PostgreSQL 与 S3 依赖是否均已就绪。
func (s *MarketService) CheckReady() error { _, err := s.readyRepo(); return err }

// GetStatus 返回应用市场当前仓储与对象存储就绪状态。
func (s *MarketService) GetStatus(_ context.Context) MarketStatusResp {
	pgReady, s3Svc := s.repo() != nil, s.s3()
	s3Ready, bucket := s3Svc != nil && s3Svc.IsConfigured(), ""
	if s3Svc != nil {
		bucket = s3Svc.BucketName()
	}
	var reasons []string
	if !pgReady {
		reasons = append(reasons, "PostgreSQL 仓储未初始化")
	}
	if !s3Ready {
		reasons = append(reasons, "对象存储 (S3) 未配置或不可用")
	}
	return MarketStatusResp{Ready: pgReady && s3Ready, PostgresReady: pgReady, S3Ready: s3Ready, Bucket: bucket, Reason: strings.Join(reasons, "；")}
}

// RunReleaseTaskReapOnce 回收心跳超时的僵尸发布任务，释放并发占位锁。
func (s *MarketService) RunReleaseTaskReapOnce(ctx context.Context) (int64, error) {
	repo := s.repo()
	if repo == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rCtx, cancel := context.WithTimeout(ctx, marketReleaseTaskPersistTimeout)
	defer cancel()
	staleBefore := time.Now().UTC().Add(-config.DefaultMarketReleaseTaskStaleTTL)
	n, err := repo.ReclaimStaleReleaseTasks(rCtx, staleBefore, "发布任务心跳超时，已被回收标记为失败")
	if err != nil {
		logger.Warn("[Market] 回收超时发布任务失败: %v", err)
		return 0, err
	}
	if n > 0 {
		logger.Warn("[Market] 已回收 %d 条心跳超时僵尸发布任务", n)
	}
	sn, serr := repo.ReclaimStaleUninstallingStacks(rCtx, staleBefore, "Stack 卸载超时，已被回收标记为失败")
	if serr != nil {
		logger.Warn("[Market] 回收超时卸载中 Stack 实例失败: %v", serr)
		return n, serr
	}
	if sn > 0 {
		logger.Warn("[Market] 已回收 %d 条超时卸载中 Stack 实例", sn)
	}
	return n + sn, nil
}

func (s *MarketService) resolveApp(ctx context.Context, appIDOrSlug string) (*store.MarketApp, error) {
	key := strings.TrimSpace(appIDOrSlug)
	if key == "" {
		return nil, fmt.Errorf("%w: app_id 不能为空", ErrBadRequest)
	}
	if app, err := s.repo().GetApp(ctx, key); err == nil && app != nil {
		return app, nil
	}
	if app, err := s.repo().GetAppBySlug(ctx, key); err == nil && app != nil {
		return app, nil
	}
	return nil, fmt.Errorf("%w: 应用 %s 不存在", ErrMarketNotFound, key)
}

func (s *MarketService) buildImageViewsForChart(ctx context.Context, cv store.MarketChartVersion) []MarketImageArtifactView {
	arts, _ := s.repo().ListImageArtifacts(ctx, cv.ID)
	return s.buildImageViewsForChartWithArts(ctx, cv, arts)
}

func buildAppSummary(a store.MarketApp, cvs []store.MarketChartVersion, imgCount, relCount int) MarketAppSummary {
	latestCV, latestAppVer, metaType := pickLatestChartVersion(cvs), "", "helm"
	runtimeType := firstNonEmpty(strings.TrimSpace(a.RuntimeType), "k8s")
	if latestCV != nil {
		latestAppVer = latestCV.AppVersion
		var cm ChartStoredMeta
		if len(latestCV.ChartMeta) > 0 {
			_ = json.Unmarshal(latestCV.ChartMeta, &cm)
		}
		metaType = firstNonEmpty(cm.AppType, metaType)
	}
	if runtimeType == "binary" {
		metaType = "binary"
	} else if runtimeType == "tool_image" {
		metaType = "tool_image"
	} else if imgCount > 0 && metaType == "helm" {
		metaType = "bundle"
	}
	return MarketAppSummary{
		ID: a.ID, AppID: a.ID, Slug: a.Slug, Name: a.Name, DisplayName: firstNonEmpty(a.DisplayName, a.Name),
		Category: firstNonEmpty(a.Category, "中间件"), AppType: metaType, RuntimeType: runtimeType, Description: a.Description,
		IconURL: a.IconURL, HomeURL: a.HomeURL, LatestChartVersion: a.LatestVersion, LatestVersion: a.LatestVersion,
		LatestAppVersion: latestAppVer, DefaultNamespace: a.DefaultNamespace, ChartCount: len(cvs), ImageCount: imgCount,
		ReleaseCount: relCount, Labels: nonNilStrings(a.Labels), Status: a.Status,
		CreatedAt: a.CreatedAt.UTC().Format(time.RFC3339), UpdatedAt: a.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

func (s *MarketService) listAppChartsAndImages(ctx context.Context, appID string) ([]store.MarketChartVersion, []store.MarketImageArtifact) {
	cvs, _ := s.repo().ListChartVersions(ctx, appID)
	var allImgs []store.MarketImageArtifact
	for _, cv := range cvs {
		imgs, _ := s.repo().ListImageArtifacts(ctx, cv.ID)
		allImgs = append(allImgs, imgs...)
	}
	return cvs, allImgs
}

// ListApps 查询应用市场应用目录列表。
func (s *MarketService) ListApps(ctx context.Context, keyword, category, appType string) ([]MarketAppSummary, int, error) {
	repo, err := s.readyRepo()
	if err != nil { return []MarketAppSummary{}, 0, err }
	apps, _, err := repo.ListApps(ctx, store.MarketAppFilter{Keyword: keyword, Category: category, Page: 1, PageSize: 200})
	if err != nil { return []MarketAppSummary{}, 0, err }
	bindings, _ := repo.ListReleaseBindings(ctx, "", "")
	relCounts, stackCounts := make(map[string]int), make(map[string]int)
	for _, b := range bindings {
		relCounts[b.AppID]++
	}
	if stacks, serr := repo.ListStackInstances(ctx, "", "", ""); serr == nil {
		for _, st := range stacks {
			if !strings.EqualFold(strings.TrimSpace(st.Status), "uninstalled") {
				stackCounts[st.AppID]++
			}
		}
	}
	settings := s.GetEffectiveMarketStorageSettings(ctx)
	out, filterType := make([]MarketAppSummary, 0, len(apps)), strings.TrimSpace(appType)
	for _, a := range apps {
		cvs, imgs := s.listAppChartsAndImages(ctx, a.ID)
		sum := buildAppSummary(a, cvs, len(imgs), relCounts[a.ID])
		s.enrichAppSummary(&sum, a, cvs, imgs, stackCounts[a.ID], settings)
		if filterType == "" || strings.EqualFold(sum.AppType, filterType) {
			out = append(out, sum)
		}
	}
	return out, len(out), nil
}

// GetAppDetail 获取应用详情（包含 Chart 版本、镜像制品与实例摘要；列表摘要剥离敏感 values_yaml 供控制器按集群/命名空间裁剪）。
func (s *MarketService) GetAppDetail(ctx context.Context, appIDOrSlug string) (map[string]interface{}, error) {
	return s.buildAppDetail(ctx, appIDOrSlug, "", "", nil, false)
}

// GetAppDetailScoped 按目标集群、命名空间与主体权限获取裁剪后的应用详情（仅对有权限的实例保留 values_yaml）。
func (s *MarketService) GetAppDetailScoped(ctx context.Context, appIDOrSlug, cluster, namespace string, principal *store.Principal) (map[string]interface{}, error) {
	return s.buildAppDetail(ctx, appIDOrSlug, cluster, namespace, principal, true)
}

func (s *MarketService) buildAppDetail(ctx context.Context, appIDOrSlug, cluster, namespace string, principal *store.Principal, enforceScope bool) (map[string]interface{}, error) {
	repo, err := s.readyRepo()
	if err != nil { return nil, err }
	app, err := s.resolveApp(ctx, appIDOrSlug)
	if err != nil { return nil, err }
	cvs, err := repo.ListChartVersions(ctx, app.ID)
	if err != nil { return nil, err }
	sortChartVersionsDesc(cvs)
	chartViews, imageViews, readmeMD := make([]MarketChartVersionView, 0, len(cvs)), make([]MarketImageArtifactView, 0), ""
	var allArts []store.MarketImageArtifact
	for i, cv := range cvs {
		chartViews = append(chartViews, toChartVersionView(cv))
		if i == 0 {
			readmeMD = cv.ReadmeMD
		}
		arts, _ := repo.ListImageArtifacts(ctx, cv.ID)
		allArts = append(allArts, arts...)
		imageViews = append(imageViews, s.buildImageViewsForChartWithArts(ctx, cv, arts)...)
	}
	bindings, err := repo.ListReleaseBindings(ctx, normalizeMarketClusterFilter(cluster), strings.TrimSpace(namespace))
	if err != nil { return nil, err }
	releases, latestCV := make([]MarketReleaseItem, 0), pickLatestChartVersion(cvs)
	for _, b := range bindings {
		if b.AppID != app.ID {
			continue
		}
		if strings.TrimSpace(b.Cluster) == "" {
			b.Cluster = NormalizeClusterForRBAC("")
		}
		if enforceScope && !principalCanReadRelease(principal, b.Cluster, b.Namespace) {
			continue
		}
		item := buildReleaseItemDTO(b, app, latestCV, nil)
		// 非作用域化全量详情汇总禁止回传全集群明文 ValuesYAML；按主体作用域裁剪且具备读权限时才允许回传。
		if !enforceScope {
			item.ValuesYAML = ""
		}
		releases = append(releases, item)
	}
	stackCnt := 0
	if stacks, serr := repo.ListStackInstances(ctx, "", "", app.ID); serr == nil {
		for _, st := range stacks {
			if !strings.EqualFold(strings.TrimSpace(st.Status), "uninstalled") {
				stackCnt++
			}
		}
	}
	appSum := buildAppSummary(*app, cvs, len(imageViews), len(releases))
	s.enrichAppSummary(&appSum, *app, cvs, allArts, stackCnt, s.GetEffectiveMarketStorageSettings(ctx))
	return map[string]interface{}{"app": appSum, "charts": chartViews, "images": imageViews, "releases": releases, "readme_md": readmeMD}, nil
}

// DeleteApp 删除应用及其 S3 制品；存在绑定实例或非 uninstalled Stack 实例时须传 force=true，S3 批量删除失败时先聚合报错并保留数据库记录以便重试。
func (s *MarketService) DeleteApp(ctx context.Context, appIDOrSlug string, force bool) error {
	repo, err := s.readyRepo()
	if err != nil { return err }
	app, err := s.resolveApp(ctx, appIDOrSlug)
	if err != nil { return err }
	return s.deleteAppCascade(ctx, repo, app, force)
}

func (s *MarketService) resolveAppAndChart(ctx context.Context, appIDOrSlug, version, variant string) (*store.MarketApp, *store.MarketChartVersion, error) {
	repo, err := s.readyRepo()
	if err != nil { return nil, nil, err }
	app, err := s.resolveApp(ctx, appIDOrSlug)
	if err != nil { return nil, nil, err }
	var cv *store.MarketChartVersion
	if v := strings.TrimSpace(variant); v != "" {
		cv, err = repo.GetChartVersionByAppVersionVariant(ctx, app.ID, strings.TrimSpace(version), v)
	} else {
		cv, err = repo.GetChartVersionByAppAndVersion(ctx, app.ID, strings.TrimSpace(version))
	}
	return app, cv, wrapMarketNotFound(err, fmt.Sprintf("Chart 版本 %s 不存在", version))
}

// GetChartDetail 获取指定 Chart 版本详情。
func (s *MarketService) GetChartDetail(ctx context.Context, appIDOrSlug, version string) (map[string]interface{}, error) {
	return s.GetChartDetailWithVariant(ctx, appIDOrSlug, version, "")
}

// GetChartDetailWithVariant 获取指定 Chart 版本与变体详情。
func (s *MarketService) GetChartDetailWithVariant(ctx context.Context, appIDOrSlug, version, variant string) (map[string]interface{}, error) {
	_, cv, err := s.resolveAppAndChart(ctx, appIDOrSlug, version, variant)
	if err != nil { return nil, err }
	view := toChartVersionView(*cv)
	arts := s.listImageArtifactsForChartVersion(ctx, cv)
	return map[string]interface{}{
		"chart": view, "default_values_yaml": view.DefaultValuesYAML, "values_schema_json": view.ValuesSchemaJSON,
		"questions_yaml": view.QuestionsYAML, "readme_md": view.ReadmeMD,
		"images": s.buildImageViewsForChartWithArts(ctx, *cv, arts), "deploy_defaults": view.DeployDefaults,
	}, nil
}

// UpdateChartStatus 更新指定 Chart 版本状态。
func (s *MarketService) UpdateChartStatus(ctx context.Context, appIDOrSlug, version, status string) (*MarketChartVersionView, error) {
	return s.UpdateChartStatusWithVariant(ctx, appIDOrSlug, version, "", status)
}

// UpdateChartStatusWithVariant 更新指定 Chart 版本及变体状态。
func (s *MarketService) UpdateChartStatusWithVariant(ctx context.Context, appIDOrSlug, version, variant, status string) (*MarketChartVersionView, error) {
	st := strings.TrimSpace(status)
	if st != "active" && st != "deprecated" && st != "ready" {
		return nil, fmt.Errorf("%w: 非法的 Chart 状态 %q", ErrBadRequest, status)
	}
	_, cv, err := s.resolveAppAndChart(ctx, appIDOrSlug, version, variant)
	if err != nil { return nil, err }
	cv.Status = st
	if err := s.repo().UpsertChartVersion(ctx, cv); err != nil { return nil, err }
	view := toChartVersionView(*cv)
	return &view, nil
}

// ListAppImages 列出应用全部 Chart 版本关联的离线镜像制品。
func (s *MarketService) ListAppImages(ctx context.Context, appIDOrSlug string) ([]MarketImageArtifactView, error) {
	repo, err := s.readyRepo()
	if err != nil { return []MarketImageArtifactView{}, err }
	app, err := s.resolveApp(ctx, appIDOrSlug)
	if err != nil { return []MarketImageArtifactView{}, err }
	cvs, err := repo.ListChartVersions(ctx, app.ID)
	if err != nil { return []MarketImageArtifactView{}, err }
	out := make([]MarketImageArtifactView, 0)
	for _, cv := range cvs {
		out = append(out, s.buildImageViewsForChart(ctx, cv)...)
	}
	return out, nil
}

// SyncImageByID 将指定镜像制品同步推送至目标集群默认镜像仓库。
func (s *MarketService) SyncImageByID(ctx context.Context, imageID, cluster string) (*store.MarketImageSyncRecord, error) {
	if err := s.CheckReady(); err != nil { return nil, err }
	art, err := s.findImageArtifactByID(ctx, imageID)
	if err != nil { return nil, err }
	return s.RegSvc().SyncImageToClusterRegistry(ctx, cluster, *art)
}

func (s *MarketService) findImageArtifactByID(ctx context.Context, imageID string) (*store.MarketImageArtifact, error) {
	targetID := strings.TrimSpace(imageID)
	if targetID == "" {
		return nil, fmt.Errorf("%w: image_id 不能为空", ErrBadRequest)
	}
	art, err := s.repo().GetImageArtifact(ctx, targetID)
	if err != nil {
		return nil, wrapMarketNotFound(err, fmt.Sprintf("镜像制品 %s 不存在", targetID))
	}
	return art, nil
}

func normalizeMarketClusterFilter(cluster string) string {
	return strings.TrimSpace(cluster)
}

func normalizeMarketClusterForReleaseList(cluster string) string {
	trimmed := strings.TrimSpace(cluster)
	if trimmed == "" {
		return NormalizeClusterForRBAC("")
	}
	return trimmed
}

func principalCanReadRelease(principal *store.Principal, cluster, namespace string) bool {
	if principal == nil {
		if rt := GetHARuntime(); rt != nil && rt.IAM != nil { return false }
		return true
	}
	if principal.IsSuperAdmin || principal.Breakglass {
		return true
	}
	return PrincipalHasNamespacePerm(principal, cluster, namespace, "helm.read")
}

// ListMarketReleases 查询已纳管的市场发布实例与未纳管的现存 Helm Release。
func (s *MarketService) ListMarketReleases(ctx context.Context, cluster, namespace, appID string) ([]MarketReleaseItem, []AdoptableHelmRelease, error) {
	repo, err := s.readyRepo()
	if err != nil { return []MarketReleaseItem{}, []AdoptableHelmRelease{}, err }
	normCluster := normalizeMarketClusterForReleaseList(cluster)
	ns, targetApp := strings.TrimSpace(namespace), strings.TrimSpace(appID)
	bindings, err := repo.ListReleaseBindings(ctx, normCluster, ns)
	if err != nil { return []MarketReleaseItem{}, []AdoptableHelmRelease{}, err }
	apps, _, _ := repo.ListApps(ctx, store.MarketAppFilter{Page: 1, PageSize: 200})
	appMap, latestCVByApp := make(map[string]store.MarketApp, len(apps)), make(map[string]*store.MarketChartVersion, len(apps))
	for _, a := range apps {
		appMap[a.ID] = a
		cvs, _ := repo.ListChartVersions(ctx, a.ID)
		latestCVByApp[a.ID] = pickLatestChartVersion(cvs)
	}
	var liveReleases []HelmReleaseSummary
	if client, cerr := K8s.GetClient(normCluster); cerr == nil && client != nil {
		liveReleases, _ = Helm.ListReleases(client, ns, "")
	}
	liveByKey := make(map[string]HelmReleaseSummary, len(liveReleases))
	for _, lr := range liveReleases {
		liveByKey[lr.Namespace+"/"+lr.Name] = lr
	}
	stackOwners := s.buildStackStepReleaseOwnerMap(ctx, repo, normCluster)
	managedKeys, items := make(map[string]bool, len(bindings)), make([]MarketReleaseItem, 0, len(bindings))
	for _, b := range bindings {
		managedKeys[b.Namespace+"/"+b.ReleaseName] = true
		if targetApp != "" && b.AppID != targetApp {
			continue
		}
		var appPtr *store.MarketApp
		if a, ok := appMap[b.AppID]; ok {
			appPtr = &a
		}
		var livePtr *HelmReleaseSummary
		if lr, ok := liveByKey[b.Namespace+"/"+b.ReleaseName]; ok {
			livePtr = &lr
		}
		item := buildReleaseItemDTO(b, appPtr, latestCVByApp[b.AppID], livePtr)
		if owner, ok := stackOwners[b.Namespace+"/"+b.ReleaseName]; ok {
			item.OwnerStackInstanceID, item.OwnerStackName = owner.instanceID, owner.instanceName
		}
		items = append(items, item)
	}
	adoptable := make([]AdoptableHelmRelease, 0)
	for _, lr := range liveReleases {
		key := lr.Namespace + "/" + lr.Name
		if managedKeys[key] || stackOwners[key].instanceID != "" {
			continue
		}
		suggested := ""
		for _, a := range apps {
			if strings.EqualFold(a.Name, lr.Chart) || strings.EqualFold(a.Slug, lr.Chart) || strings.EqualFold(a.Slug, lr.Name) {
				suggested = a.ID
				break
			}
		}
		if targetApp == "" || suggested == targetApp {
			adoptable = append(adoptable, AdoptableHelmRelease{Cluster: normCluster, Namespace: lr.Namespace, ReleaseName: lr.Name, Chart: lr.Chart, ChartVersion: lr.ChartVersion, AppVersion: lr.AppVersion, Revision: lr.Revision, Status: lr.Status, SuggestedAppID: suggested, Updated: lr.Updated})
		}
	}
	return items, adoptable, nil
}

// AdoptRelease 纳管集群中现存 Helm Release 为应用市场实例。
func (s *MarketService) AdoptRelease(ctx context.Context, cluster, namespace, releaseName, appIDOrSlug, operator string) (*MarketReleaseItem, error) {
	repo, err := s.readyRepo()
	if err != nil { return nil, err }
	normCluster := normalizeMarketClusterForReleaseList(cluster)
	ns, relName := strings.TrimSpace(namespace), strings.TrimSpace(releaseName)
	if ns == "" || relName == "" { return nil, fmt.Errorf("%w: namespace 与 release_name 不能为空", ErrBadRequest) }
	app, err := s.resolveApp(ctx, appIDOrSlug)
	if err != nil { return nil, err }
	client, err := K8s.GetClient(normCluster)
	if err != nil || client == nil { return nil, fmt.Errorf("获取集群客户端失败: %v", err) }
	detail, err := Helm.GetReleaseDetail(client, ns, relName)
	if err != nil { return nil, err }
	cvID := ""
	if cv, cerr := repo.GetChartVersionByAppAndVersion(ctx, app.ID, detail.ChartVersion); cerr == nil && cv != nil { cvID = cv.ID }
	binding := &store.MarketReleaseBinding{Cluster: normCluster, Namespace: ns, ReleaseName: relName, AppID: app.ID, ChartVersionID: cvID, ChartName: firstNonEmpty(detail.Chart, app.Name), ChartVersion: detail.ChartVersion, ValuesYAML: marshalYAMLOrEmpty(detail.Config), Revision: detail.Revision, Status: firstNonEmpty(detail.Status, "deployed"), CreatedBy: operator}
	if prev, gerr := repo.GetReleaseBindingByKey(ctx, normCluster, ns, relName); gerr == nil && prev != nil { binding.ID = prev.ID }
	if err := repo.UpsertReleaseBinding(ctx, binding); err != nil { return nil, err }
	cvs, _ := repo.ListChartVersions(ctx, app.ID)
	dto := buildReleaseItemDTO(*binding, app, pickLatestChartVersion(cvs), &detail.HelmReleaseSummary)
	return &dto, nil
}

func (s *MarketService) prepareDeployInputs(ctx context.Context, appID, chartVersion, variant, imageID, imageTag string) (*store.MarketApp, *store.MarketChartVersion, *chart.Chart, *store.MarketImageArtifact, []store.MarketImageArtifact, *ChartStoredMeta, error) {
	app, err := s.resolveApp(ctx, appID)
	if err != nil { return nil, nil, nil, nil, nil, nil, err }
	cv, ch, err := s.loadChartForRequest(ctx, app, chartVersion, variant)
	if err != nil { return nil, nil, nil, nil, nil, nil, err }
	arts := s.listImageArtifactsForChartVersion(ctx, cv)
	art, err := s.resolveArtifactFromList(ctx, arts, imageID, imageTag)
	var cm *ChartStoredMeta
	if len(cv.ChartMeta) > 0 {
		var parsed ChartStoredMeta
		if json.Unmarshal(cv.ChartMeta, &parsed) == nil {
			cm = &parsed
		}
	}
	return app, cv, ch, art, arts, cm, err
}

// PreviewRelease 执行 Helm Dry-Run 变更预览（保留 Principal 与 ExpectedRevision）。
func (s *MarketService) PreviewRelease(ctx context.Context, req MarketPreviewRequest) (*MarketPreviewResponse, error) {
	repo, err := s.readyRepo()
	if err != nil { return nil, err }
	normCluster := normalizeMarketClusterForReleaseList(req.Cluster)
	ns, relName := strings.TrimSpace(req.Namespace), strings.TrimSpace(req.ReleaseName)
	targetVer, targetApp, targetVariant := strings.TrimSpace(req.ChartVersion), strings.TrimSpace(req.AppID), strings.TrimSpace(req.Variant)
	if (req.Mode == "upgrade_image" || req.Mode == "patch_values") && ns != "" && relName != "" {
		if b, berr := repo.GetReleaseBindingByKey(ctx, normCluster, ns, relName); berr == nil && b != nil {
			if targetVer == "" { targetVer = b.ChartVersion }
			if targetApp == "" { targetApp = b.AppID }
			if targetVariant == "" { targetVariant = b.Variant }
		}
	}
	req.Cluster, req.AppID, req.ChartVersion, req.Variant = normCluster, targetApp, targetVer, targetVariant
	_, _, ch, art, arts, cm, err := s.prepareDeployInputs(ctx, targetApp, targetVer, targetVariant, req.ImageID, req.ImageTag)
	if err != nil { return nil, err }
	req.Artifacts, req.ChartStoredMeta = arts, cm
	return s.helmEngine().PreviewRelease(ctx, req, ch, art)
}

// StartDeployTask 创建并异步调度安装、镜像升级、Chart 升级或配置补丁发布任务。
func (s *MarketService) StartDeployTask(ctx context.Context, mode string, req MarketDeployRequest, operatorID, operatorName string) (*MarketReleaseTaskView, error) {
	repo, err := s.readyRepo()
	if err != nil { return nil, err }
	normCluster := normalizeMarketClusterForReleaseList(req.Cluster)
	ns, relName := strings.TrimSpace(req.Namespace), strings.TrimSpace(req.ReleaseName)
	if ns == "" || relName == "" {
		return nil, fmt.Errorf("%w: namespace 与 release_name 不能为空", ErrBadRequest)
	}
	if req.Principal == nil {
		if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
			return nil, fmt.Errorf("%w: 未认证主体禁止执行 Helm 发布操作", ErrMarketForbidden)
		}
	} else if !req.Principal.IsSuperAdmin && !req.Principal.Breakglass && !PrincipalHasNamespacePerm(req.Principal, normCluster, ns, "helm.write") {
		return nil, fmt.Errorf("%w: 缺少命名空间 %s 的 helm.write 权限", ErrMarketForbidden, ns)
	}

	targetVer, targetApp, targetVariant, bindingID := strings.TrimSpace(req.ChartVersion), strings.TrimSpace(req.AppID), strings.TrimSpace(req.Variant), ""
	var existingBinding *store.MarketReleaseBinding
	if b, berr := repo.GetReleaseBindingByKey(ctx, normCluster, ns, relName); berr == nil && b != nil {
		existingBinding, bindingID = b, b.ID
		if (mode == "upgrade_image" || mode == "patch_values") && targetVer == "" { targetVer = b.ChartVersion }
		if targetApp == "" { targetApp = b.AppID }
		if (mode == "upgrade_image" || mode == "patch_values") && targetVariant == "" { targetVariant = b.Variant }
	}
	req.Cluster, req.Namespace, req.ReleaseName, req.AppID, req.ChartVersion, req.Variant = normCluster, ns, relName, targetApp, targetVer, targetVariant
	app, cv, ch, art, arts, cm, err := s.prepareDeployInputs(ctx, targetApp, targetVer, targetVariant, req.ImageID, req.ImageTag)
	if err != nil { return nil, err }
	req.Artifacts, req.ChartStoredMeta = arts, cm

	now, ownerPod := time.Now().UTC(), currentPodName()
	task := &store.MarketReleaseTask{
		ID: newMarketID("mrt_", 12), BindingID: bindingID, Cluster: normCluster, Namespace: ns, ReleaseName: relName,
		AppID: app.ID, ChartVersionID: cv.ID, TargetVersion: cv.Version, Action: mode, Status: "running",
		ValuesYAML: req.ValuesYAML, LogText: fmt.Sprintf("[%s] 开始执行 %s (%s/%s)", now.Format(time.RFC3339), mode, ns, relName),
		OperatorID: operatorID, OperatorName: operatorName, OwnerPod: ownerPod, HeartbeatAt: &now, StartedAt: &now,
	}
	if err := repo.CreateReleaseTask(ctx, task); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, fmt.Errorf("%w: Release %s/%s 已有正在运行的发布任务", ErrMarketConflict, ns, relName)
		}
		return nil, err
	}
	view := toReleaseTaskView(*task)
	go s.runDeployTaskAsync(task, existingBinding, app, cv, ch, art, req, mode, operatorName)
	return &view, nil
}

type marketTaskRunner struct {
	mu       sync.Mutex
	repo     store.MarketRepository
	task     *store.MarketReleaseTask
	ownerPod string
}

func newMarketTaskRunner(repo store.MarketRepository, task *store.MarketReleaseTask, ownerPod string) *marketTaskRunner {
	return &marketTaskRunner{repo: repo, task: task, ownerPod: ownerPod}
}

func (r *marketTaskRunner) appendLog(line string) {
	r.mu.Lock()
	r.task.LogText += "\n" + fmt.Sprintf("[%s] %s", time.Now().UTC().Format("15:04:05"), line)
	snap := *r.task
	r.mu.Unlock()
	r.persistSnapshot(&snap)
}

func (r *marketTaskRunner) fail(prefix string, cause error) {
	msg := ""
	if cause != nil { msg = cause.Error() }
	fin := time.Now().UTC()
	r.mu.Lock()
	r.task.Status, r.task.ErrorText, r.task.FinishedAt = "failed", msg, &fin
	r.task.LogText += "\n" + fmt.Sprintf("[%s] %s%s", fin.Format("15:04:05"), prefix, msg)
	snap := *r.task
	r.mu.Unlock()
	r.persistSnapshot(&snap)
}

func (r *marketTaskRunner) succeed(bindingID string, rev int) {
	fin := time.Now().UTC()
	r.mu.Lock()
	r.task.BindingID, r.task.Status, r.task.Revision, r.task.FinishedAt = bindingID, "succeeded", rev, &fin
	r.task.LogText += "\n" + fmt.Sprintf("[%s] 发布完成 (revision=v%d)", fin.Format("15:04:05"), rev)
	snap := *r.task
	r.mu.Unlock()
	r.persistSnapshot(&snap)
}

func (r *marketTaskRunner) finalizeIfNonTerminal(cause string) {
	r.mu.Lock()
	if st := r.task.Status; st != "pending" && st != "queued" && st != "running" {
		r.mu.Unlock()
		return
	}
	fin := time.Now().UTC()
	r.task.Status, r.task.ErrorText, r.task.FinishedAt = "failed", cause, &fin
	r.task.LogText += "\n" + fmt.Sprintf("[%s] %s", fin.Format("15:04:05"), cause)
	snap := *r.task
	r.mu.Unlock()
	r.persistSnapshot(&snap)
}

func (r *marketTaskRunner) persistSnapshot(snap *store.MarketReleaseTask) {
	if r.repo == nil || snap == nil { return }
	uCtx, cancel := context.WithTimeout(context.Background(), marketReleaseTaskPersistTimeout)
	defer cancel()
	if err := r.repo.UpdateReleaseTask(uCtx, snap); err != nil {
		logger.Warn("[Market] 持久化发布任务 %s 状态 (%s) 失败: %v", snap.ID, snap.Status, err)
	}
}

func sanitizeMarketPanicReason(r interface{}) string {
	raw := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(fmt.Sprintf("%v", r), "\r", " "), "\n", " "))
	if len(raw) > 256 { raw = raw[:256] + "..." }
	if raw == "" { return "发布任务执行异常终止" }
	return "发布任务执行异常终止: " + raw
}

func (s *MarketService) runDeployTaskAsync(
	task *store.MarketReleaseTask,
	existingBinding *store.MarketReleaseBinding,
	app *store.MarketApp,
	cv *store.MarketChartVersion,
	ch *chart.Chart,
	art *store.MarketImageArtifact,
	req MarketDeployRequest,
	mode, operatorName string,
) {
	repo := s.repo()
	if task == nil || repo == nil { return }
	runner := newMarketTaskRunner(repo, task, task.OwnerPod)

	hbCtx, hbCancel := context.WithCancel(context.Background())
	hbDone := make(chan struct{})
	hbInterval := marketReleaseTaskHeartbeatInterval
	if hbInterval <= 0 { hbInterval = 30 * time.Second }
	go func() {
		defer close(hbDone)
		ticker := time.NewTicker(hbInterval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				tCtx, tCancel := context.WithTimeout(context.Background(), 5*time.Second)
				if err := repo.TouchReleaseTaskHeartbeat(tCtx, task.ID, task.OwnerPod); err != nil && !errors.Is(err, store.ErrNotFound) {
					logger.Warn("[Market] 续期发布任务心跳失败 (%s): %v", task.ID, err)
				}
				tCancel()
			}
		}
	}()

	runCtx, cancel := context.WithTimeout(context.Background(), marketHelmTimeout+2*time.Minute)
	defer func() {
		if r := recover(); r != nil {
			sanitized := sanitizeMarketPanicReason(r)
			logger.Error("[Market] 发布任务协程 panic (task=%s): %s", task.ID, sanitized)
			hbCancel(); <-hbDone; cancel()
			runner.finalizeIfNonTerminal(sanitized)
			return
		}
		hbCancel(); <-hbDone; cancel()
		runner.finalizeIfNonTerminal("发布任务未正常收敛，已自动标记为失败")
	}()

	if mode == "install" || mode == "upgrade_image" || (mode == "upgrade_chart" && req.UpdateImageOnChartUpgrade) {
		autoSyncAll := req.AutoSyncAllImages == nil || *req.AutoSyncAllImages
		var syncTargets []store.MarketImageArtifact
		if autoSyncAll && len(req.Artifacts) > 0 {
			syncTargets = append(syncTargets, req.Artifacts...)
			if art != nil {
				found := false
				for _, t := range syncTargets {
					if t.ID == art.ID {
						found = true
						break
					}
				}
				if !found {
					syncTargets = append(syncTargets, *art)
				}
			}
		} else if art != nil {
			syncTargets = []store.MarketImageArtifact{*art}
		}
		if len(syncTargets) > 0 {
			runner.appendLog(fmt.Sprintf("正在同步 %d 个镜像到目标集群仓库...", len(syncTargets)))
			batchRes, serr := s.RegSvc().SyncChartImagesBatch(runCtx, req.Cluster, syncTargets)
			if serr != nil || (batchRes != nil && batchRes.Failed > 0) {
				if serr == nil {
					serr = fmt.Errorf("%d 个镜像同步失败", batchRes.Failed)
				}
				runner.fail("镜像同步失败: ", serr)
				return
			}
			if batchRes != nil {
				runner.appendLog(fmt.Sprintf("镜像全部就绪 (%d/%d)", batchRes.Synced, batchRes.Total))
			}
		}
	}

	if hookErr := s.executeDeployPreHooks(runCtx, req, cv, task.ID, runner.appendLog); hookErr != nil {
		runner.fail("前置初始化 Hook 执行失败: ", hookErr)
		return
	}

	runner.appendLog("正在执行 Helm " + mode + " ...")
	eng := s.helmEngine()
	opMap := map[string]func(context.Context, MarketDeployRequest, *chart.Chart, *store.MarketImageArtifact, func(string)) (*release.Release, error){
		"install": eng.InstallRelease, "upgrade_image": eng.UpgradeImageOnly, "upgrade_chart": eng.UpgradeChart,
		"patch_values": func(c context.Context, r MarketDeployRequest, _ *chart.Chart, _ *store.MarketImageArtifact, lg func(string)) (*release.Release, error) {
			return eng.ApplyValuesPatch(c, r, nil, lg)
		},
	}
	fn, ok := opMap[mode]
	if !ok {
		runner.fail("执行失败: ", fmt.Errorf("不支持的发布动作: %s", mode))
		return
	}
	rel, opErr := fn(runCtx, req, ch, art, runner.appendLog)
	if opErr != nil {
		runner.fail("执行失败: ", opErr)
		return
	}

	binding, rev := s.buildUpdatedReleaseBinding(runCtx, repo, task.BindingID, task.ID, existingBinding, app, cv, req, mode, operatorName, rel)
	bCtx, bCancel := context.WithTimeout(context.Background(), marketReleaseTaskPersistTimeout)
	err := repo.UpsertReleaseBinding(bCtx, binding)
	bCancel()
	if err != nil {
		logger.Warn("[Market] 更新发布绑定记录失败 (task=%s): %v", task.ID, err)
	}
	runner.succeed(binding.ID, rev)
}

func (s *MarketService) buildUpdatedReleaseBinding(
	ctx context.Context,
	repo store.MarketRepository,
	bindingID, taskID string,
	existing *store.MarketReleaseBinding,
	app *store.MarketApp,
	cv *store.MarketChartVersion,
	req MarketDeployRequest,
	mode, operatorName string,
	rel *release.Release,
) (*store.MarketReleaseBinding, int) {
	rev, relStatus, valsYAML := 1, "deployed", req.ValuesYAML
	chartName, chartVer, chartVerID, chartVariant, registryID, createdBy := app.Name, cv.Version, cv.ID, firstNonEmpty(cv.Variant, req.Variant, "default"), "", operatorName
	if existing != nil {
		bindingID = firstNonEmpty(bindingID, existing.ID)
		registryID = firstNonEmpty(existing.RegistryID, registryID)
		createdBy = firstNonEmpty(existing.CreatedBy, createdBy)
		if mode == "patch_values" || mode == "upgrade_image" {
			chartName, chartVer, chartVerID = firstNonEmpty(existing.ChartName, chartName), firstNonEmpty(existing.ChartVersion, chartVer), firstNonEmpty(existing.ChartVersionID, chartVerID)
			chartVariant = firstNonEmpty(existing.Variant, chartVariant)
		}
	}
	if rel != nil {
		rev = rel.Version
		if rel.Info != nil && rel.Info.Status != "" { relStatus = rel.Info.Status.String() }
		if rel.Chart != nil && rel.Chart.Metadata != nil {
			if v := strings.TrimSpace(rel.Chart.Metadata.Version); v != "" {
				chartVer = v
				if existing == nil || existing.ChartVersion != v {
					if cv != nil && cv.Version == v {
						chartVerID = cv.ID
					} else if matched, cerr := repo.GetChartVersionByAppAndVersion(ctx, app.ID, v); cerr == nil && matched != nil {
						chartVerID = matched.ID
					}
				}
			}
			chartName = firstNonEmpty(strings.TrimSpace(rel.Chart.Metadata.Name), chartName)
		}
		if len(rel.Config) > 0 { valsYAML = marshalYAMLOrEmpty(rel.Config) }
	}
	if rel == nil || len(rel.Config) == 0 {
		if mode == "patch_values" {
			var prevYAML string
			if existing != nil { prevYAML = existing.ValuesYAML }
			prevMap, _ := parseYAMLValuesMap(prevYAML)
			patchMap, _ := parseYAMLValuesMap(req.ValuesYAML)
			if len(prevMap) > 0 || len(patchMap) > 0 { valsYAML = marshalYAMLOrEmpty(mergeMaps(prevMap, patchMap)) }
		} else if mode == "upgrade_image" && strings.TrimSpace(valsYAML) == "" && existing != nil {
			valsYAML = existing.ValuesYAML
		}
	}
	return &store.MarketReleaseBinding{
		ID: bindingID, Cluster: req.Cluster, Namespace: req.Namespace, ReleaseName: req.ReleaseName,
		AppID: app.ID, ChartVersionID: chartVerID, ChartName: chartName, ChartVersion: chartVer, Variant: chartVariant,
		RegistryID: registryID, ValuesYAML: valsYAML, Revision: rev, Status: relStatus, LastTaskID: taskID, CreatedBy: createdBy,
	}, rev
}

// ListTasks 查询发布任务历史列表。
func (s *MarketService) ListTasks(ctx context.Context, cluster, namespace, releaseName string, limit int) ([]MarketReleaseTaskView, error) {
	return s.ListTasksScoped(ctx, cluster, namespace, releaseName, limit, nil, false)
}

// ListTasksScoped 按主体命名空间权限过滤查询发布任务历史列表。
func (s *MarketService) ListTasksScoped(ctx context.Context, cluster, namespace, releaseName string, limit int, principal *store.Principal, enforceScope bool) ([]MarketReleaseTaskView, error) {
	repo, err := s.readyRepo()
	if err != nil { return []MarketReleaseTaskView{}, err }
	tasks, err := repo.ListReleaseTasks(ctx, normalizeMarketClusterFilter(cluster), strings.TrimSpace(namespace), strings.TrimSpace(releaseName), limit)
	if err != nil { return []MarketReleaseTaskView{}, err }
	out := make([]MarketReleaseTaskView, 0, len(tasks))
	for _, t := range tasks {
		if strings.TrimSpace(t.Cluster) == "" { t.Cluster = NormalizeClusterForRBAC("") }
		if enforceScope && !principalCanReadRelease(principal, t.Cluster, t.Namespace) { continue }
		out = append(out, toReleaseTaskView(t))
	}
	return out, nil
}

// GetTask 查询单个发布任务详情。
func (s *MarketService) GetTask(ctx context.Context, taskID string) (*MarketReleaseTaskView, error) {
	repo, err := s.readyRepo()
	if err != nil { return nil, err }
	t, err := repo.GetReleaseTask(ctx, strings.TrimSpace(taskID))
	if err != nil { return nil, wrapMarketNotFound(err, fmt.Sprintf("任务 %s 不存在", taskID)) }
	v := toReleaseTaskView(*t)
	return &v, nil
}

func (s *MarketService) loadChartForRequest(ctx context.Context, app *store.MarketApp, version, variant string) (*store.MarketChartVersion, *chart.Chart, error) {
	repo, ver := s.repo(), firstNonEmpty(strings.TrimSpace(version), app.LatestVersion)
	var cv *store.MarketChartVersion
	var err error
	if ver != "" {
		if strings.TrimSpace(variant) != "" {
			cv, err = repo.GetChartVersionByAppVersionVariant(ctx, app.ID, ver, variant)
		} else {
			cv, err = repo.GetChartVersionByAppAndVersion(ctx, app.ID, ver)
		}
	} else if cvs, lerr := repo.ListChartVersions(ctx, app.ID); lerr != nil {
		return nil, nil, lerr
	} else {
		cv = pickLatestChartVersion(cvs)
	}
	if err != nil || cv == nil {
		return nil, nil, fmt.Errorf("%w: 未找到应用 %s 对应的 Chart 版本 %s", ErrMarketNotFound, app.Slug, ver)
	}
	if strings.TrimSpace(cv.ChartObjectKey) == "" {
		return nil, nil, fmt.Errorf("%w: 当前应用运行时 (%s) 不支持直接执行 Helm 部署", ErrBadRequest, firstNonEmpty(app.RuntimeType, "non-helm"))
	}
	rc, _, err := s.s3().GetObject(ctx, cv.ChartObjectKey)
	if err != nil { return nil, nil, fmt.Errorf("从 S3 读取 Chart 包失败: %w", err) }
	defer rc.Close()
	maxChart := config.DefaultMarketMaxChartUncompressedBytes
	tgz, err := io.ReadAll(io.LimitReader(rc, maxChart+1))
	if err != nil { return nil, nil, err }
	if int64(len(tgz)) > maxChart {
		return nil, nil, fmt.Errorf("%w: Chart 包大小超出上限 (%d MiB)", ErrBadRequest, maxChart>>20)
	}
	ch, err := LoadChartFromTGZBytes(tgz)
	return cv, ch, err
}

func (s *MarketService) resolveArtifactFromList(ctx context.Context, arts []store.MarketImageArtifact, imageID, imageTag string) (*store.MarketImageArtifact, error) {
	if id := strings.TrimSpace(imageID); id != "" {
		for i := range arts {
			if arts[i].ID == id { return &arts[i], nil }
		}
		if found, ferr := s.findImageArtifactByID(ctx, id); ferr == nil { return found, nil }
		return nil, fmt.Errorf("%w: 镜像制品 %s 不存在", ErrMarketNotFound, id)
	}
	if tag := strings.TrimSpace(imageTag); tag != "" {
		for i := range arts {
			if arts[i].ImageTag == tag { return &arts[i], nil }
		}
	}
	if len(arts) > 0 { return &arts[0], nil }
	return nil, nil
}
