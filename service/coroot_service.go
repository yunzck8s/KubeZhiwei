package service

import (
	"context"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const apmQueryCacheTTL = 30 * time.Second

type apmNoCacheCtxKey struct{}

// WithApmNoCache 在 context 中注入强刷标记（?nocache=1 时跳过 Valkey QueryCache 读取并回填）。
func WithApmNoCache(ctx context.Context, noCache bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if !noCache {
		return ctx
	}
	return context.WithValue(ctx, apmNoCacheCtxKey{}, true)
}

func apmNoCacheFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(apmNoCacheCtxKey{}).(bool)
	return v
}

// CorootProjectInfo 兼容项目标识条目
type CorootProjectInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ApmStatusResponse 原生 APM 多集群数据源状态（Metrics + ClickHouse + eBPF 节点探针）
type ApmStatusResponse struct {
	Cluster             string              `json:"cluster"`
	Connected           bool                `json:"connected"`
	MetricsReady        bool                `json:"metricsReady"`
	MetricsBackend      string              `json:"metricsBackend,omitempty"`
	MetricsDetection    string              `json:"metricsDetection,omitempty"`
	MetricsError        string              `json:"metricsError,omitempty"`
	ClickhouseReady     bool                `json:"clickhouseReady"`
	ClickhouseAddr      string              `json:"clickhouseAddr,omitempty"`
	ClickhouseDatabase  string              `json:"clickhouseDatabase,omitempty"`
	ClickhouseDetection string              `json:"clickhouseDetection,omitempty"`
	ClickhouseError     string              `json:"clickhouseError,omitempty"`
	TraceIngestURL      string              `json:"traceIngestUrl"`
	ProfileIngestURL    string              `json:"profileIngestUrl"`
	NodeAgentNodes      int                 `json:"nodeAgentNodes"`
	ApplicationsCount   int                 `json:"applicationsCount"`
	Projects            []CorootProjectInfo `json:"projects"`
	Error               string              `json:"error,omitempty"`
}

// CorootStatusResponse 兼容历史类型别名
type CorootStatusResponse = ApmStatusResponse

// ApmSettingsResponse 平台设置页返回的脱敏 APM 数据源配置与实时连通状态
type ApmSettingsResponse struct {
	SecretNamespace   string              `json:"secretNamespace"`
	SecretName        string              `json:"secretName"`
	PersistedInSecret bool                `json:"persistedInSecret"`
	EnvFallback       ApmDatasourceView   `json:"envFallback"`
	Default           ApmDatasourceView   `json:"default"`
	Clusters          []ApmDatasourceView `json:"clusters"`
	EffectiveSource   string              `json:"effectiveSource"`
	Status            ApmStatusResponse   `json:"status"`
}

// CorootSettingsResponse 兼容历史类型别名
type CorootSettingsResponse = ApmSettingsResponse

// ApmService 原生多集群可观测性引擎（直连 VictoriaMetrics/Prometheus + ClickHouse + K8s API + 原生 OTLP Trace / pprof 接收）
type ApmService struct {
	baseCfg         *config.ApmConfig
	store           *ApmDatasourceStore
	metricsResolver *ApmMetricsResolver
	chResolver      *ApmClickHouseResolver
	worldBuilder    *ApmWorldBuilder
	tracesEngine    *ApmTracesEngine
	traceIngester   *ApmTraceIngester
	ingester        *ApmProfileIngester
	cacheGen        atomic.Uint64
}

// CorootService 兼容历史类型别名
type CorootService = ApmService

var (
	apmSvcMu  sync.RWMutex
	ApmSvc    *ApmService
	CorootSvc *ApmService
)

// NewApmService 组装原生 ApmService 实例（供生产初始化与单元测试无网络注入共用）
func NewApmService(
	baseCfg *config.ApmConfig,
	dsStore *ApmDatasourceStore,
	metricsResolver *ApmMetricsResolver,
	chResolver *ApmClickHouseResolver,
	worldBuilder *ApmWorldBuilder,
) *ApmService {
	var cfgCopy config.ApmConfig
	if baseCfg != nil {
		cfgCopy = *baseCfg
	}
	cfgCopy.ApplyApmDefaults()

	if dsStore == nil {
		dsStore = NewApmDatasourceStore(DefaultHomeK8sClient, "", "")
	}
	if metricsResolver == nil {
		metricsResolver = NewApmMetricsResolver(&cfgCopy, dsStore, nil)
	}
	if chResolver == nil {
		chResolver = NewApmClickHouseResolver(&cfgCopy, dsStore, nil, nil)
	}
	if worldBuilder == nil {
		worldBuilder = NewApmWorldBuilder(metricsResolver, nil)
	}
	svc := &ApmService{
		baseCfg:         &cfgCopy,
		store:           dsStore,
		metricsResolver: metricsResolver,
		chResolver:      chResolver,
		worldBuilder:    worldBuilder,
		tracesEngine:    NewApmTracesEngine(chResolver),
		traceIngester:   NewApmTraceIngester(chResolver, &cfgCopy),
		ingester:        NewApmProfileIngester(chResolver, &cfgCopy),
	}
	dsStore.OnChange(func() {
		svc.cacheGen.Add(1)
		worldBuilder.InvalidateAll()
		BumpQueryCacheDomainVersion(context.Background(), store.RedisQueryCacheDomainApm)
	})
	return svc
}

// Close 刷盘并释放 APM 链路/剖析缓存与 ClickHouse 连接池（用于优雅停机）
func (s *ApmService) Close() {
	if s == nil {
		return
	}
	if s.traceIngester != nil {
		s.traceIngester.Close()
	}
	if s.ingester != nil {
		s.ingester.Close()
	}
	if s.chResolver != nil {
		s.chResolver.InvalidateAll()
	}
}

// InitApmService 初始化全局原生 ApmService 单例
func InitApmService(cfg *config.ApmConfig) *ApmService {
	svc := NewApmService(cfg, nil, nil, nil, nil)
	apmSvcMu.Lock()
	if ApmSvc != nil {
		if ApmSvc.traceIngester != nil {
			ApmSvc.traceIngester.Close()
		}
		if ApmSvc.ingester != nil {
			ApmSvc.ingester.Close()
		}
	}
	ApmSvc = svc
	CorootSvc = svc
	apmSvcMu.Unlock()
	return svc
}

// InitCorootService 兼容旧启动入口（转发至 InitApmService）
func InitCorootService(cfg *config.ApmConfig) *ApmService {
	if cfg == nil {
		if wh := config.GetWebhookConfig(); wh != nil {
			cfg = &wh.Apm
		}
	}
	return InitApmService(cfg)
}

// GetApmService 获取全局 ApmService（懒初始化兜底）
func GetApmService() *ApmService {
	apmSvcMu.RLock()
	svc := ApmSvc
	if svc == nil {
		svc = CorootSvc
	}
	apmSvcMu.RUnlock()
	if svc != nil {
		return svc
	}
	var cfg *config.ApmConfig
	if wh := config.GetWebhookConfig(); wh != nil {
		cfg = &wh.Apm
	}
	return InitApmService(cfg)
}

// GetCorootService 兼容旧全局获取器
func GetCorootService() *ApmService {
	return GetApmService()
}

func normalizeApmCluster(cluster string) string {
	s := strings.TrimSpace(cluster)
	if norm := K8s.Normalize(s); norm != "" {
		return norm
	}
	return config.DefaultAutoTriggerCluster
}

func (s *ApmService) checkClickHouseReady(ctx context.Context, cluster string) bool {
	if s == nil || s.chResolver == nil {
		return false
	}
	qCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ch, err := s.chResolver.ResolveReadOnly(qCtx, cluster)
	return err == nil && ch != nil && ch.Conn != nil
}

const (
	DefaultApmTraceIngestURL   = "http://kubea-service.default.svc:19191/v1/traces"
	DefaultApmProfileIngestURL = "http://kubea-service.default.svc:19191/v1/profiles"
)

func resolveApmIngestURLs() (traceURL, profileURL string) {
	svc := strings.TrimSpace(os.Getenv("KUBEA_SERVICE_NAME"))
	if svc == "" {
		svc = config.DefaultOOMServiceName
	}
	ns := detectKubeaSelfNamespace()
	port := config.EffectiveWebhookHTTPPort()
	base := fmt.Sprintf("http://%s.%s.svc:%d", svc, ns, port)
	return base + "/v1/traces", base + "/v1/profiles"
}

// GetStatus 探测目标集群的指标源与 ClickHouse 连通态势（任一不可用也不抛 5xx，归入状态字段）
func (s *ApmService) GetStatus(ctx context.Context, cluster string) ApmStatusResponse {
	norm := normalizeApmCluster(cluster)
	traceURL, profileURL := resolveApmIngestURLs()
	out := ApmStatusResponse{
		Cluster:          norm,
		TraceIngestURL:   traceURL,
		ProfileIngestURL: profileURL,
		Projects:         []CorootProjectInfo{},
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if s.metricsResolver == nil {
			out.MetricsError = "指标解析器未初始化"
			return
		}
		mRes, err := s.metricsResolver.Resolve(ctx, norm)
		if err != nil {
			out.MetricsError = err.Error()
			return
		}
		out.MetricsReady = true
		out.MetricsBackend = mRes.EndpointLabel
		out.MetricsDetection = mRes.Detection
		out.NodeAgentNodes = mRes.NodeAgentNodes
	}()
	go func() {
		defer wg.Done()
		if s.chResolver == nil {
			out.ClickhouseError = "ClickHouse 解析器未初始化"
			return
		}
		chRes, err := s.chResolver.Resolve(ctx, norm)
		if err != nil {
			out.ClickhouseError = err.Error()
			return
		}
		out.ClickhouseReady = true
		out.ClickhouseAddr = chRes.Service
		out.ClickhouseDatabase = chRes.Database
		out.ClickhouseDetection = chRes.TransportTier
	}()
	wg.Wait()

	out.Connected = out.MetricsReady || out.ClickhouseReady
	if out.Connected {
		out.Projects = []CorootProjectInfo{{ID: norm, Name: norm}}
	}
	var errs []string
	if out.MetricsError != "" {
		errs = append(errs, "Metrics: "+out.MetricsError)
	}
	if out.ClickhouseError != "" {
		errs = append(errs, "ClickHouse: "+out.ClickhouseError)
	}
	if !out.Connected && len(errs) > 0 {
		out.Error = strings.Join(errs, " | ")
	}
	return out
}

// GetSettings 获取平台设置页脱敏的 APM 数据源覆盖配置与目标集群实时状态
func (s *ApmService) GetSettings(ctx context.Context, cluster string) ApmSettingsResponse {
	norm := normalizeApmCluster(cluster)
	snap := s.store.Snapshot(norm, s.baseCfg)
	return ApmSettingsResponse{
		SecretNamespace:   snap.SecretNamespace,
		SecretName:        snap.SecretName,
		PersistedInSecret: snap.PersistedInSecret,
		EnvFallback:       snap.EnvFallback,
		Default:           snap.Default,
		Clusters:          snap.Clusters,
		EffectiveSource:   snap.EffectiveSource,
		Status:            s.GetStatus(ctx, norm),
	}
}

// UpsertSettings 保存或更新 APM 数据源配置（Secret + 本地兜底）并自动清空探测缓存
func (s *ApmService) UpsertSettings(ctx context.Context, req UpsertApmDatasourceInput, statusCluster string) (ApmSettingsResponse, error) {
	if err := s.store.Upsert(req); err != nil {
		return ApmSettingsResponse{}, err
	}
	target := strings.TrimSpace(statusCluster)
	if target == "" && strings.EqualFold(strings.TrimSpace(req.Scope), "cluster") {
		target = req.Cluster
	}
	return s.GetSettings(ctx, target), nil
}

// DeleteSettings 删除全局默认或单集群数据源覆盖并清空缓存
func (s *ApmService) DeleteSettings(ctx context.Context, scope, cluster, statusCluster string) (ApmSettingsResponse, error) {
	if err := s.store.Delete(scope, cluster); err != nil {
		return ApmSettingsResponse{}, err
	}
	target := strings.TrimSpace(statusCluster)
	if target == "" {
		target = cluster
	}
	return s.GetSettings(ctx, target), nil
}

// TestSettings 在线测试候选 APM 数据源（不落盘、不污染缓存）
func (s *ApmService) TestSettings(ctx context.Context, req TestApmDatasourceInput) (ApmStatusResponse, error) {
	normScope, err := NormalizeApmScope(req.Scope)
	if err != nil {
		return ApmStatusResponse{}, err
	}
	req.Scope = normScope
	target := strings.TrimSpace(req.TargetCluster)
	if target == "" {
		target = strings.TrimSpace(req.Cluster)
	}
	norm := normalizeApmCluster(target)
	candidate := s.store.BuildCandidateEntry(req, s.baseCfg)

	traceURL, profileURL := resolveApmIngestURLs()
	out := ApmStatusResponse{
		Cluster:          norm,
		TraceIngestURL:   traceURL,
		ProfileIngestURL: profileURL,
		Projects:         []CorootProjectInfo{},
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if s.metricsResolver == nil {
			return
		}
		mRes, err := s.metricsResolver.ProbeWithOverride(ctx, norm, candidate)
		if err != nil {
			out.MetricsError = err.Error()
			return
		}
		out.MetricsReady = true
		out.MetricsBackend = mRes.EndpointLabel
		out.MetricsDetection = mRes.Detection
		out.NodeAgentNodes = mRes.NodeAgentNodes
	}()
	go func() {
		defer wg.Done()
		if s.chResolver == nil {
			return
		}
		chRes, err := s.chResolver.ProbeWithOverride(ctx, norm, candidate)
		if err != nil {
			out.ClickhouseError = err.Error()
			return
		}
		out.ClickhouseReady = true
		out.ClickhouseAddr = chRes.Service
		out.ClickhouseDatabase = chRes.Database
		out.ClickhouseDetection = chRes.TransportTier
	}()
	wg.Wait()

	out.Connected = out.MetricsReady || out.ClickhouseReady
	if out.Connected {
		out.Projects = []CorootProjectInfo{{ID: norm, Name: norm}}
	}
	if !out.Connected {
		var errs []string
		if out.MetricsError != "" {
			errs = append(errs, "Metrics: "+out.MetricsError)
		}
		if out.ClickhouseError != "" {
			errs = append(errs, "ClickHouse: "+out.ClickhouseError)
		}
		out.Error = strings.Join(errs, " | ")
	}
	return out, nil
}

func apmQueryCacheKeyParts(norm, fromRaw, toRaw string) []string {
	now := time.Now()
	from, to, _ := ParseApmTimeWindow(fromRaw, toRaw, now)
	promRange := promRangeLiteral(from, to)
	timeBucket := "live"
	if now.Sub(to) > 2*time.Minute {
		timeBucket = strconv.FormatInt(to.Unix()/60, 10)
	}
	return []string{norm, promRange, timeBucket, "v2"}
}

func (s *ApmService) buildWorldAndCheckCH(ctx context.Context, norm, from, to string, force, lite bool) (*ApmWorld, bool, error) {
	var (
		w       *ApmWorld
		wErr    error
		chReady bool
		wg      sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		if lite {
			w, wErr = s.worldBuilder.BuildWorldLite(ctx, norm, from, to, force)
		} else {
			w, wErr = s.worldBuilder.BuildWorld(ctx, norm, from, to, force)
		}
	}()
	go func() {
		defer wg.Done()
		chReady = s.checkClickHouseReady(ctx, norm)
	}()
	wg.Wait()
	return w, chReady, wErr
}

// GetApplications 原生构建集群 12 维应用健康巡检全景（30s Valkey QueryCache + 轻量 PromQL + 并发 ClickHouse 探测）
func (s *ApmService) GetApplications(ctx context.Context, cluster, from, to string, refresh ...bool) (CorootApplicationsResponse, error) {
	norm := normalizeApmCluster(cluster)
	force := len(refresh) > 0 && refresh[0]
	noCache := force || apmNoCacheFromContext(ctx)
	return QueryCacheGetOrCompute(ctx, QueryCacheOpts{
		Domain:   store.RedisQueryCacheDomainApm,
		Name:     "applications",
		KeyParts: apmQueryCacheKeyParts(norm, from, to),
		TTL:      apmQueryCacheTTL,
		NoCache:  noCache,
		LocalGen: s.cacheGen.Load(),
		MaxBytes: 2 << 20,
	}, func(qCtx context.Context) (CorootApplicationsResponse, error) {
		w, chReady, err := s.buildWorldAndCheckCH(qCtx, norm, from, to, noCache, true)
		if err != nil {
			return CorootApplicationsResponse{}, err
		}
		return AuditWorldApplications(w, chReady), nil
	})
}

// GetServiceMap 原生构建集群服务拓扑地图（30s Valkey QueryCache + 轻量 PromQL + 并发 ClickHouse 探测）
func (s *ApmService) GetServiceMap(ctx context.Context, cluster, from, to string, refresh ...bool) (CorootServiceMapResponse, error) {
	norm := normalizeApmCluster(cluster)
	force := len(refresh) > 0 && refresh[0]
	noCache := force || apmNoCacheFromContext(ctx)
	return QueryCacheGetOrCompute(ctx, QueryCacheOpts{
		Domain:   store.RedisQueryCacheDomainApm,
		Name:     "service_map",
		KeyParts: apmQueryCacheKeyParts(norm, from, to),
		TTL:      apmQueryCacheTTL,
		NoCache:  noCache,
		LocalGen: s.cacheGen.Load(),
		MaxBytes: 2 << 20,
	}, func(qCtx context.Context) (CorootServiceMapResponse, error) {
		w, chReady, err := s.buildWorldAndCheckCH(qCtx, norm, from, to, noCache, true)
		if err != nil {
			return CorootServiceMapResponse{}, err
		}
		return AuditWorldServiceMap(w, chReady), nil
	})
}

// GetApplicationDetail 原生构建单应用诊断详情（顶部三列微拓扑 + 7 大巡检页签 + Tracing/Profiling 真实可用状态）
func (s *ApmService) GetApplicationDetail(ctx context.Context, cluster, appID, fromRaw, toRaw string, refresh ...bool) (CorootAppDetailResponse, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" || strings.Contains(appID, "..") {
		return CorootAppDetailResponse{}, fmt.Errorf("非法的 app_id 参数: %q", appID)
	}
	norm := normalizeApmCluster(cluster)
	force := len(refresh) > 0 && refresh[0]
	w, chReady, err := s.buildWorldAndCheckCH(ctx, norm, fromRaw, toRaw, force, false)
	if err != nil {
		return CorootAppDetailResponse{}, err
	}
	from, to, step := ParseApmTimeWindow(fromRaw, toRaw, time.Now())

	tracingStatus := "unknown"
	profilingStatus := "unknown"
	var probeWG sync.WaitGroup
	if chReady && s.chResolver != nil {
		if app := FindAppInWorld(w, appID); app != nil {
			if ch, chErr := s.chResolver.ResolveReadOnly(ctx, norm); chErr == nil && ch != nil {
				probeCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
				defer cancel()
				probeWG.Add(2)
				go func() {
					defer probeWG.Done()
					if s.tracesEngine != nil && s.tracesEngine.HasApplicationTraces(probeCtx, ch, app, w, from, to) {
						tracingStatus = "ok"
					}
				}()
				go func() {
					defer probeWG.Done()
					target := buildProfileTargetFromApp(app)
					if HasApplicationProfilingData(probeCtx, ch, target, from, to) {
						profilingStatus = "ok"
					}
				}()
			}
		}
	}

	resp, err := BuildApplicationDetail(ctx, w, s.metricsResolver, appID, from, to, step, chReady)
	probeWG.Wait()
	if err != nil {
		return CorootAppDetailResponse{}, err
	}
	resp.TracingStatus = tracingStatus
	resp.ProfilingStatus = profilingStatus
	return resp, nil
}

// GetTracesOverview 原生直连 ClickHouse 查询双通道热力图、RED 排行、错误根因与属性差分
func (s *ApmService) GetTracesOverview(ctx context.Context, cluster string, opts CorootTraceQueryOptions) (CorootTracesOverviewResponse, error) {
	norm := normalizeApmCluster(cluster)
	w := s.worldBuilder.GetCachedWorldOrLight(ctx, norm, opts.From, opts.To)
	return s.tracesEngine.GetTracesOverview(ctx, norm, opts, w)
}

// GetTracesList 原生直连 ClickHouse 查询双通道调用链 / eBPF 协议请求分页列表
func (s *ApmService) GetTracesList(ctx context.Context, cluster string, opts CorootTraceQueryOptions) (CorootTracesListResponse, error) {
	norm := normalizeApmCluster(cluster)
	w := s.worldBuilder.GetCachedWorldOrLight(ctx, norm, opts.From, opts.To)
	return s.tracesEngine.GetTracesList(ctx, norm, opts, w)
}

// GetTraceDetail 原生直连 ClickHouse 查询单条调用链完整瀑布树
func (s *ApmService) GetTraceDetail(ctx context.Context, cluster, traceID, from, to string) (CorootTraceDetailResponse, error) {
	norm := normalizeApmCluster(cluster)
	w := s.worldBuilder.GetCachedWorldOrLight(ctx, norm, from, to)
	return s.tracesEngine.GetTraceDetail(ctx, norm, traceID, from, to, w)
}

// GetApplicationTracing 原生直连 ClickHouse 查询单应用双通道（OTel / eBPF）链路列表
func (s *ApmService) GetApplicationTracing(ctx context.Context, cluster, appID string, opts CorootTraceQueryOptions) (CorootAppTracingResponse, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" || strings.Contains(appID, "..") {
		return CorootAppTracingResponse{}, fmt.Errorf("非法的 app_id 参数: %q", appID)
	}
	norm := normalizeApmCluster(cluster)
	w, _ := s.worldBuilder.BuildWorld(ctx, norm, opts.From, opts.To, false)
	var app *ApmAppSnapshot
	if w != nil {
		app = FindAppInWorld(w, appID)
	}
	if app == nil {
		app = parseFallbackAppFromID(norm, appID)
	}
	return s.tracesEngine.GetApplicationTracing(ctx, norm, app, opts, w)
}

// GetApplicationProfiling 原生直连 ClickHouse 查询单应用火焰图、实例采样时间线与 Diff 对比火焰图
func (s *ApmService) GetApplicationProfiling(
	ctx context.Context,
	cluster, appID, profileType, instance, fromRaw, toRaw string,
	zoomFromMs, zoomToMs int64,
	diff bool,
) (*ApmApplicationProfileResponse, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" || strings.Contains(appID, "..") {
		return nil, fmt.Errorf("非法的 app_id 参数: %q", appID)
	}
	norm := normalizeApmCluster(cluster)
	from, to, _ := ParseApmTimeWindow(fromRaw, toRaw, time.Now())

	var zoomFrom, zoomTo time.Time
	if zoomFromMs > 0 {
		zoomFrom = time.UnixMilli(zoomFromMs)
	}
	if zoomToMs > 0 {
		zoomTo = time.UnixMilli(zoomToMs)
	}

	w, _ := s.worldBuilder.BuildWorld(ctx, norm, fromRaw, toRaw, false)
	var app *ApmAppSnapshot
	if w != nil {
		app = FindAppInWorld(w, appID)
	}
	if app == nil {
		app = parseFallbackAppFromID(norm, appID)
	}

	target := buildProfileTargetFromApp(app)
	ch, err := s.chResolver.ResolveReadOnly(ctx, norm)
	if err != nil {
		return &ApmApplicationProfileResponse{
			ClickHouseReady: false,
			Profiles:        []ApmProfileTypeOption{},
			Instances:       []string{},
			Diff:            diff,
		}, nil
	}

	return QueryApplicationProfiling(ctx, ch, ApmProfileQuery{
		Target:      target,
		ProfileType: strings.TrimSpace(profileType),
		Instance:    strings.TrimSpace(instance),
		From:        from,
		To:          to,
		ZoomFrom:    zoomFrom,
		ZoomTo:      zoomTo,
		Diff:        diff,
	})
}

func parseFallbackAppFromID(cluster, appID string) *ApmAppSnapshot {
	parts := strings.SplitN(appID, ":", 4)
	if len(parts) == 4 {
		return &ApmAppSnapshot{
			ID:        appID,
			Cluster:   cluster,
			Namespace: parts[1],
			Kind:      parts[2],
			Name:      parts[3],
		}
	}
	return &ApmAppSnapshot{
		ID:        appID,
		Cluster:   cluster,
		Namespace: "_",
		Kind:      "Application",
		Name:      appID,
	}
}

func buildProfileTargetFromApp(app *ApmAppSnapshot) ApmProfileTarget {
	if app == nil {
		return ApmProfileTarget{}
	}
	var podNames []string
	containerSet := make(map[string]struct{})
	c2i := make(map[string]string)
	i2c := make(map[string][]string)

	for _, inst := range app.Instances {
		instLabel := inst.PodName
		if instLabel == "" {
			instLabel = inst.Name
		}
		if inst.PodName != "" {
			podNames = appendUniqueStr(podNames, inst.PodName)
		}
		for _, cn := range inst.Containers {
			containerSet[cn] = struct{}{}
			if app.Namespace != "" && app.Namespace != "_" && inst.PodName != "" {
				cid := fmt.Sprintf("/k8s/%s/%s/%s", app.Namespace, inst.PodName, cn)
				c2i[cid] = instLabel
				i2c[instLabel] = appendUniqueStr(i2c[instLabel], cid)
			} else if app.Kind == "HostService" {
				cid := fmt.Sprintf("/system.slice/%s.service", app.Name)
				c2i[cid] = instLabel
				i2c[instLabel] = appendUniqueStr(i2c[instLabel], cid)
			}
		}
	}
	containerNames := sortedKeys(containerSet)
	return ApmProfileTarget{
		Namespace:            app.Namespace,
		Kind:                 app.Kind,
		Name:                 app.Name,
		ServiceCandidates:    BuildProfileServiceCandidates(app.Namespace, app.Kind, app.Name, podNames, containerNames),
		ContainerToInstance:  c2i,
		InstanceToContainers: i2c,
	}
}


func buildNamespaceAllowSet(allowedNS []string) map[string]bool {
	set := make(map[string]bool, len(allowedNS))
	for _, ns := range allowedNS {
		trimmed := strings.TrimSpace(ns)
		if trimmed != "" {
			set[trimmed] = true
		}
	}
	return set
}

func collectSortedSetKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// FilterApmApplicationsByNamespaces 按允许命名空间过滤 APM 应用列表并重算摘要与筛选维度。
func FilterApmApplicationsByNamespaces(resp CorootApplicationsResponse, allowedNS []string) CorootApplicationsResponse {
	allow := buildNamespaceAllowSet(allowedNS)
	filtered := make([]CorootApplicationItem, 0, len(resp.Items))
	nsSet := make(map[string]bool)
	catSet := make(map[string]bool)
	var sum CorootAppsSummary
	for _, item := range resp.Items {
		if !allow[strings.TrimSpace(item.Namespace)] {
			continue
		}
		filtered = append(filtered, item)
		if item.Namespace != "" {
			nsSet[item.Namespace] = true
		}
		if item.Category != "" {
			catSet[item.Category] = true
		}
		sum.Total++
		switch strings.ToLower(item.Status) {
		case "critical":
			sum.Critical++
		case "warning":
			sum.Warning++
		case "ok":
			sum.OK++
		case "info":
			sum.Info++
		default:
			sum.Unknown++
		}
	}
	resp.Items = filtered
	resp.Summary = sum
	resp.Namespaces = collectSortedSetKeys(nsSet)
	resp.Categories = collectSortedSetKeys(catSet)
	return resp
}

// FilterApmServiceMapByNamespaces 按允许命名空间过滤 APM 服务地图节点、关联边并重算摘要与维度。
func FilterApmServiceMapByNamespaces(resp CorootServiceMapResponse, allowedNS []string) CorootServiceMapResponse {
	allow := buildNamespaceAllowSet(allowedNS)
	nodes := make([]CorootMapNode, 0, len(resp.Nodes))
	keptIDs := make(map[string]bool, len(resp.Nodes))
	nsSet := make(map[string]bool)
	catSet := make(map[string]bool)
	var sum CorootServiceMapSummary
	for _, node := range resp.Nodes {
		if !allow[strings.TrimSpace(node.Namespace)] {
			continue
		}
		nodes = append(nodes, node)
		keptIDs[node.ID] = true
		if node.Namespace != "" {
			nsSet[node.Namespace] = true
		}
		if node.Category != "" {
			catSet[node.Category] = true
		}
		sum.NodeCount++
		switch strings.ToLower(node.Status) {
		case "critical":
			sum.CriticalNodes++
		case "warning":
			sum.WarningNodes++
		}
	}
	edges := make([]CorootMapEdge, 0, len(resp.Edges))
	for _, edge := range resp.Edges {
		if !keptIDs[edge.Source] || !keptIDs[edge.Target] {
			continue
		}
		edges = append(edges, edge)
		sum.EdgeCount++
		switch strings.ToLower(edge.Status) {
		case "critical", "error":
			sum.ErrorEdges++
		}
	}
	resp.Nodes = nodes
	resp.Edges = edges
	resp.Summary = sum
	resp.Namespaces = collectSortedSetKeys(nsSet)
	resp.Categories = collectSortedSetKeys(catSet)
	return resp
}
