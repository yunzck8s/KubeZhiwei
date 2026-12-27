package service

import (
	"context"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// MetricsBackendType 集群内指标监控与配套 Alertmanager 后端类型枚举
type MetricsBackendType string

const (
	// MetricsBackendPrometheus 原生 kube-prometheus-stack（devtest: prometheus/prom-kube-prometheus-stack-prometheus:9090）
	MetricsBackendPrometheus MetricsBackendType = "prometheus"
	// MetricsBackendVMPrometheus VictoriaMetrics k8s stack 部署在 prometheus 命名空间（qatest: prometheus/vmselect-vm-victoria-metrics-k8s-stack:8481）
	MetricsBackendVMPrometheus MetricsBackendType = "vm_prometheus"
	// MetricsBackendVMKS VictoriaMetrics k8s stack 部署在 vmks 命名空间（ms: vmks/vmselect-vmks-victoria-metrics-k8s-stack:8481）
	MetricsBackendVMKS MetricsBackendType = "vm_vmks"
)

// ParseMetricsBackendType 解析并校验指标后端类型字符串
func ParseMetricsBackendType(raw string) (MetricsBackendType, error) {
	switch MetricsBackendType(strings.ToLower(strings.TrimSpace(raw))) {
	case MetricsBackendPrometheus:
		return MetricsBackendPrometheus, nil
	case MetricsBackendVMPrometheus:
		return MetricsBackendVMPrometheus, nil
	case MetricsBackendVMKS:
		return MetricsBackendVMKS, nil
	default:
		return "", fmt.Errorf("未知的强制指标后端类型: %q（仅支持 prometheus | vm_prometheus | vm_vmks）", raw)
	}
}

const (
	defaultMetricsBackendCacheTTL  = 10 * time.Minute
	defaultMetricsDiscoveryTimeout = 10 * time.Second
)

type metricsServiceCandidate struct {
	Backend   MetricsBackendType
	Namespace string
	Name      string
	Port      int32
}

// metricsBackendServices 三个集群指标查询 Service 探测清单：
//   - devtest: prometheus/prom-kube-prometheus-stack-prometheus:9090
//   - qatest:  prometheus/vmselect-vm-victoria-metrics-k8s-stack:8481
//   - ms:      vmks/vmselect-vmks-victoria-metrics-k8s-stack:8481
var metricsBackendServices = []metricsServiceCandidate{
	{
		Backend:   MetricsBackendPrometheus,
		Namespace: "prometheus",
		Name:      "prom-kube-prometheus-stack-prometheus",
		Port:      9090,
	},
	{
		Backend:   MetricsBackendVMPrometheus,
		Namespace: "prometheus",
		Name:      "vmselect-vm-victoria-metrics-k8s-stack",
		Port:      8481,
	},
	{
		Backend:   MetricsBackendVMKS,
		Namespace: "vmks",
		Name:      "vmselect-vmks-victoria-metrics-k8s-stack",
		Port:      8481,
	},
}

// alertmanagerBackendServices 三个集群配套 Alertmanager Service 探测清单：
//   - devtest: prometheus/prom-kube-prometheus-stack-alertmanager:9093
//   - qatest:  prometheus/vmalertmanager-vm-victoria-metrics-k8s-stack:9093
//   - ms:      vmks/vmalertmanager-vmks-victoria-metrics-k8s-stack:9093
var alertmanagerBackendServices = []metricsServiceCandidate{
	{
		Backend:   MetricsBackendPrometheus,
		Namespace: "prometheus",
		Name:      "prom-kube-prometheus-stack-alertmanager",
		Port:      9093,
	},
	{
		Backend:   MetricsBackendVMPrometheus,
		Namespace: "prometheus",
		Name:      "vmalertmanager-vm-victoria-metrics-k8s-stack",
		Port:      9093,
	},
	{
		Backend:   MetricsBackendVMKS,
		Namespace: "vmks",
		Name:      "vmalertmanager-vmks-victoria-metrics-k8s-stack",
		Port:      9093,
	},
}

// ResolvedMetricsBackend 已解析的指标与配套 Alertmanager 后端实例
type ResolvedMetricsBackend struct {
	BackendType     MetricsBackendType
	BaseURL         string
	TenantID        string
	AlertmanagerURL string
	Timeout         time.Duration
}

// Type 返回指标后端类型标识
func (b *ResolvedMetricsBackend) Type() MetricsBackendType {
	if b == nil {
		return ""
	}
	return b.BackendType
}

// IsPrometheus 返回当前后端是否为原生 Prometheus（路径不含 /select/<tenant>/prometheus 前缀）
func (b *ResolvedMetricsBackend) IsPrometheus() bool {
	return b != nil && b.BackendType == MetricsBackendPrometheus
}

func (b *ResolvedMetricsBackend) apiV1BaseURL() string {
	base := strings.TrimRight(strings.TrimSpace(b.BaseURL), "/")
	if strings.HasSuffix(base, "/api/v1") {
		return base
	}
	if b.IsPrometheus() {
		return base + "/api/v1"
	}
	if strings.HasSuffix(base, "/prometheus") && strings.Contains(base, "/select/") {
		return base + "/api/v1"
	}
	tenant := strings.TrimSpace(b.TenantID)
	if tenant == "" {
		tenant = config.DefaultVMSelectTenantID
	}
	return fmt.Sprintf("%s/select/%s/prometheus/api/v1", base, tenant)
}

// QueryURL 构造即时查询 URL（Prometheus: /api/v1/query；VictoriaMetrics: /select/<tenant>/prometheus/api/v1/query）
func (b *ResolvedMetricsBackend) QueryURL(promQL string) string {
	return fmt.Sprintf("%s/query?query=%s", b.apiV1BaseURL(), url.QueryEscape(promQL))
}

// QueryRangeURL 构造区间查询 URL（Prometheus: /api/v1/query_range；VictoriaMetrics: /select/<tenant>/prometheus/api/v1/query_range）
func (b *ResolvedMetricsBackend) QueryRangeURL(promQL string, start, end time.Time, step int) string {
	return fmt.Sprintf("%s/query_range?query=%s&start=%d&end=%d&step=%d",
		b.apiV1BaseURL(), url.QueryEscape(promQL), start.Unix(), end.Unix(), step)
}

type metricsBackendCacheEntry struct {
	backend   *ResolvedMetricsBackend
	expiresAt time.Time
}

type alertmanagerCacheEntry struct {
	url       string
	expiresAt time.Time
}

// ClusterClientGetter 按集群名称获取 Kubernetes client 的函数签名
type ClusterClientGetter func(clusterName string) (kubernetes.Interface, error)

// MetricsBackendResolver 按集群探测 Kubernetes Service 并缓存指标与 Alertmanager 后端实例。
// 遵循与 LogBackendResolver 一致的工程策略：
//   - 单次探测 10s 超时 + TCP 端口校验 + 唯一性判定；
//   - 成功结果缓存 10m，探测失败绝不缓存（下次请求立即重试）；
//   - 支持 force_backend / METRICS_BACKEND_FORCE 强制指定，以及显式 VMSELECT_ENDPOINT / ALERTMANAGER_API_URL 覆盖。
type MetricsBackendResolver struct {
	cfg              config.MetricsBackendConfig
	getClient        ClusterClientGetter
	ttl              time.Duration
	discoveryTimeout time.Duration
	now              func() time.Time

	mu      sync.RWMutex
	cache   map[string]metricsBackendCacheEntry
	amCache map[string]alertmanagerCacheEntry
}

// NewMetricsBackendResolver 创建指标监控与 Alertmanager 后端自动识别器
func NewMetricsBackendResolver(cfg *config.MetricsBackendConfig, getClient ClusterClientGetter) *MetricsBackendResolver {
	var normalized config.MetricsBackendConfig
	if cfg != nil {
		normalized = *cfg
	}
	normalized.ApplyMetricsBackendDefaults()

	if getClient == nil {
		getClient = func(clusterName string) (kubernetes.Interface, error) {
			return K8s.GetClient(clusterName)
		}
	}

	return &MetricsBackendResolver{
		cfg:              normalized,
		getClient:        getClient,
		ttl:              defaultMetricsBackendCacheTTL,
		discoveryTimeout: defaultMetricsDiscoveryTimeout,
		now:              time.Now,
		cache:            make(map[string]metricsBackendCacheEntry),
		amCache:          make(map[string]alertmanagerCacheEntry),
	}
}

var (
	metricsResolverMu sync.RWMutex
	MetricsResolver   *MetricsBackendResolver
)

// InitMetricsBackendResolver 初始化全局指标监控与 Alertmanager 后端自动识别器
func InitMetricsBackendResolver(cfg *config.MetricsBackendConfig) *MetricsBackendResolver {
	r := NewMetricsBackendResolver(cfg, nil)
	metricsResolverMu.Lock()
	MetricsResolver = r
	metricsResolverMu.Unlock()
	return r
}

// GetMetricsBackendResolver 获取全局指标后端自动识别器（懒初始化兜底）
func GetMetricsBackendResolver() *MetricsBackendResolver {
	metricsResolverMu.RLock()
	r := MetricsResolver
	metricsResolverMu.RUnlock()
	if r != nil {
		return r
	}
	var cfg *config.MetricsBackendConfig
	if wh := config.GetWebhookConfig(); wh != nil {
		cfg = &wh.Metrics
	}
	return InitMetricsBackendResolver(cfg)
}

func (r *MetricsBackendResolver) effectiveForceBackend() string {
	if force := strings.TrimSpace(r.cfg.ForceBackend); force != "" {
		return force
	}
	if wh := config.GetWebhookConfig(); wh != nil {
		if force := strings.TrimSpace(wh.Metrics.ForceBackend); force != "" {
			return force
		}
	}
	return strings.TrimSpace(config.MetricsBackendForce)
}

func (r *MetricsBackendResolver) normalizeCluster(clusterName string) string {
	return K8s.Normalize(strings.TrimSpace(clusterName))
}

// ResolveForCluster 解析指定集群的指标监控后端。
// 优先级：
//  1. 显式配置了 force_backend / METRICS_BACKEND_FORCE（若同时显式覆写了 VMSelectEndpoint 则替换 BaseURL）；
//  2. 显式覆写了 config.VMSelectEndpoint（非空、非 "auto"、且非未设环境变量时的历史默认值）；
//  3. 按集群探测 K8s Service（10s 超时 + TCP 端口校验 + 唯一匹配 + 10m 缓存，错误不缓存）。
func (r *MetricsBackendResolver) ResolveForCluster(ctx context.Context, clusterName string) (*ResolvedMetricsBackend, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if forceRaw := r.effectiveForceBackend(); forceRaw != "" {
		bt, err := ParseMetricsBackendType(forceRaw)
		if err != nil {
			return nil, err
		}
		backend := r.buildBackendForType(bt)
		if config.HasExplicitVMSelectEndpoint() {
			backend.BaseURL = strings.TrimRight(strings.TrimSpace(config.VMSelectEndpoint), "/")
		}
		return backend, nil
	}

	if config.HasExplicitVMSelectEndpoint() {
		return r.buildExplicitEndpointBackend(), nil
	}

	cluster := r.normalizeCluster(clusterName)
	now := r.now()

	r.mu.RLock()
	if entry, ok := r.cache[cluster]; ok && now.Before(entry.expiresAt) {
		r.mu.RUnlock()
		return entry.backend, nil
	}
	r.mu.RUnlock()

	winner, err := r.probeUniqueService(ctx, cluster, metricsBackendServices, "指标后端")
	if err != nil {
		return nil, err
	}
	backend := r.buildBackendForType(winner.Backend)

	r.mu.Lock()
	if entry, ok := r.cache[cluster]; ok && r.now().Before(entry.expiresAt) {
		r.mu.Unlock()
		return entry.backend, nil
	}
	r.cache[cluster] = metricsBackendCacheEntry{
		backend:   backend,
		expiresAt: r.now().Add(r.ttl),
	}
	r.mu.Unlock()

	logger.Info("指标后端已选择: cluster=%s, detection=auto, type=%s, service=%s/%s, endpoint=%s",
		cluster, backend.BackendType, winner.Namespace, winner.Name, backend.BaseURL)
	return backend, nil
}

// ResolveAlertmanagerForCluster 解析指定集群的 Alertmanager API 地址。
// 优先级：
//  1. 显式配置了 force_backend / METRICS_BACKEND_FORCE；
//  2. 按集群探测 K8s Alertmanager Service（10s 超时 + TCP 9093 校验 + 唯一匹配 + 10m 缓存，错误不缓存）。
func (r *MetricsBackendResolver) ResolveAlertmanagerForCluster(ctx context.Context, clusterName string) (string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}
	if forceRaw := r.effectiveForceBackend(); forceRaw != "" {
		bt, err := ParseMetricsBackendType(forceRaw)
		if err != nil {
			return "", err
		}
		return r.buildBackendForType(bt).AlertmanagerURL, nil
	}

	cluster := r.normalizeCluster(clusterName)
	now := r.now()

	r.mu.RLock()
	if entry, ok := r.amCache[cluster]; ok && now.Before(entry.expiresAt) {
		r.mu.RUnlock()
		return entry.url, nil
	}
	r.mu.RUnlock()

	winner, err := r.probeUniqueService(ctx, cluster, alertmanagerBackendServices, "Alertmanager")
	if err != nil {
		return "", err
	}
	amURL := r.buildBackendForType(winner.Backend).AlertmanagerURL

	r.mu.Lock()
	if entry, ok := r.amCache[cluster]; ok && r.now().Before(entry.expiresAt) {
		r.mu.Unlock()
		return entry.url, nil
	}
	r.amCache[cluster] = alertmanagerCacheEntry{
		url:       amURL,
		expiresAt: r.now().Add(r.ttl),
	}
	r.mu.Unlock()

	logger.Info("Alertmanager 后端已选择: cluster=%s, detection=auto, type=%s, service=%s/%s, endpoint=%s",
		cluster, winner.Backend, winner.Namespace, winner.Name, amURL)
	return amURL, nil
}

// InvalidateCluster 清除指定集群的指标与 Alertmanager 探测缓存
func (r *MetricsBackendResolver) InvalidateCluster(clusterName string) {
	cluster := r.normalizeCluster(clusterName)
	r.mu.Lock()
	delete(r.cache, cluster)
	delete(r.amCache, cluster)
	r.mu.Unlock()
}

func (r *MetricsBackendResolver) probeUniqueService(
	ctx context.Context,
	clusterName string,
	candidates []metricsServiceCandidate,
	componentLabel string,
) (metricsServiceCandidate, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return metricsServiceCandidate{}, err
		}
	}
	if r.getClient == nil {
		return metricsServiceCandidate{}, fmt.Errorf("未配置 Kubernetes client 获取器")
	}
	cs, err := r.getClient(clusterName)
	if err != nil {
		return metricsServiceCandidate{}, fmt.Errorf("获取集群 %s client 失败: %w", clusterName, err)
	}
	if cs == nil {
		return metricsServiceCandidate{}, fmt.Errorf("集群 %s kubernetes client 为空", clusterName)
	}

	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	discoverCtx, cancel := context.WithTimeout(baseCtx, r.discoveryTimeout)
	defer cancel()

	type probeResult struct {
		svc   *corev1.Service
		err   error
		index int
	}
	results := make(chan probeResult, len(candidates))
	for i, cand := range candidates {
		go func(i int, cand metricsServiceCandidate) {
			svc, err := cs.CoreV1().Services(cand.Namespace).Get(discoverCtx, cand.Name, metav1.GetOptions{})
			results <- probeResult{svc: svc, err: err, index: i}
		}(i, cand)
	}

	// 按固定候选顺序收集并评估结果，错误和匹配顺序不依赖 goroutine 完成先后。
	responses := make([]probeResult, len(candidates))
	for range candidates {
		select {
		case <-discoverCtx.Done():
			return metricsServiceCandidate{}, fmt.Errorf("探测集群 %s %s Service 超时: %w",
				clusterName, componentLabel, discoverCtx.Err())
		case res := <-results:
			responses[res.index] = res
		}
	}

	var matched []metricsServiceCandidate
	var portMismatches []string
	probedDesc := make([]string, 0, len(candidates))

	for i, cand := range candidates {
		probedDesc = append(probedDesc, fmt.Sprintf("%s/%s:%d", cand.Namespace, cand.Name, cand.Port))
		res := responses[i]
		if res.err != nil {
			if apierrors.IsNotFound(res.err) {
				continue
			}
			return metricsServiceCandidate{}, fmt.Errorf("探测集群 %s %s Service %s/%s 失败: %w",
				clusterName, componentLabel, cand.Namespace, cand.Name, res.err)
		}
		if !serviceHasTCPPort(res.svc, cand.Port) {
			portMismatches = append(portMismatches, fmt.Sprintf("%s(%s/%s 缺少 TCP 端口 %d)",
				cand.Backend, cand.Namespace, cand.Name, cand.Port))
			continue
		}
		matched = append(matched, cand)
	}

	if len(matched) == 0 {
		if len(portMismatches) > 0 {
			return metricsServiceCandidate{}, fmt.Errorf("集群 %s %s Service 端口校验未通过: %s",
				clusterName, componentLabel, strings.Join(portMismatches, "; "))
		}
		return metricsServiceCandidate{}, fmt.Errorf("集群 %s 未发现可用的 %s Service（已探测 %s）",
			clusterName, componentLabel, strings.Join(probedDesc, "、"))
	}

	if len(matched) > 1 {
		names := make([]string, 0, len(matched))
		for _, m := range matched {
			names = append(names, fmt.Sprintf("%s(%s/%s:%d)", m.Backend, m.Namespace, m.Name, m.Port))
		}
		return metricsServiceCandidate{}, fmt.Errorf("集群 %s 同时存在多个 %s Service (%s)，请通过 metrics.force_backend 或 METRICS_BACKEND_FORCE 显式指定",
			clusterName, componentLabel, strings.Join(names, ", "))
	}

	return matched[0], nil
}

func serviceHasTCPPort(svc *corev1.Service, port int32) bool {
	if svc == nil {
		return false
	}
	for _, p := range svc.Spec.Ports {
		if p.Port == port && (p.Protocol == corev1.ProtocolTCP || p.Protocol == "") {
			return true
		}
	}
	return false
}

func (r *MetricsBackendResolver) buildBackendForType(bt MetricsBackendType) *ResolvedMetricsBackend {
	cfg := r.cfg
	cfg.ApplyMetricsBackendDefaults()

	var epCfg config.MetricsBackendEndpointConfig
	switch bt {
	case MetricsBackendPrometheus:
		epCfg = cfg.Backends.Prometheus
	case MetricsBackendVMPrometheus:
		epCfg = cfg.Backends.VMPrometheus
	case MetricsBackendVMKS:
		epCfg = cfg.Backends.VMKS
	default:
		epCfg = cfg.Backends.VMKS
	}

	timeoutSec := epCfg.Timeout
	if timeoutSec <= 0 {
		timeoutSec = config.DefaultMetricsBackendTimeout
	}

	tenantID := strings.TrimSpace(epCfg.TenantID)
	if bt != MetricsBackendPrometheus {
		if envTenant := strings.TrimSpace(config.VMSelectTenant); envTenant != "" && envTenant != config.DefaultVMSelectTenantID {
			tenantID = envTenant
		}
		if tenantID == "" {
			tenantID = config.DefaultVMSelectTenantID
		}
	}

	return &ResolvedMetricsBackend{
		BackendType:     bt,
		BaseURL:         strings.TrimRight(strings.TrimSpace(epCfg.Endpoint), "/"),
		TenantID:        tenantID,
		AlertmanagerURL: strings.TrimRight(strings.TrimSpace(epCfg.AlertmanagerURL), "/"),
		Timeout:         time.Duration(timeoutSec) * time.Second,
	}
}

func (r *MetricsBackendResolver) buildExplicitEndpointBackend() *ResolvedMetricsBackend {
	ep := strings.TrimRight(strings.TrimSpace(config.VMSelectEndpoint), "/")
	bt := inferBackendTypeFromEndpoint(ep)
	backend := r.buildBackendForType(bt)
	backend.BaseURL = ep
	if bt != MetricsBackendPrometheus {
		if t := strings.TrimSpace(config.VMSelectTenant); t != "" {
			backend.TenantID = t
		}
	}
	if wh := config.GetWebhookConfig(); wh != nil && config.IsExplicitAlertmanagerURL(wh.Alertmanager.APIURL) {
		backend.AlertmanagerURL = strings.TrimRight(strings.TrimSpace(wh.Alertmanager.APIURL), "/")
	}
	return backend
}

func inferBackendTypeFromEndpoint(ep string) MetricsBackendType {
	lower := strings.ToLower(strings.TrimRight(strings.TrimSpace(ep), "/"))
	isVM := strings.Contains(lower, "vmselect") ||
		strings.Contains(lower, "victoria-metrics") ||
		strings.Contains(lower, "/select/")
	switch {
	case !isVM && (lower == strings.ToLower(config.DefaultPrometheusEndpoint) ||
		strings.Contains(lower, "prom-kube-prometheus-stack-prometheus") ||
		strings.Contains(lower, ":9090") ||
		strings.HasSuffix(lower, "/api/v1") ||
		strings.Contains(lower, "prometheus")):
		return MetricsBackendPrometheus
	case lower == strings.ToLower(config.DefaultVMKSEndpoint) ||
		strings.Contains(lower, "vmselect-vmks-victoria-metrics-k8s-stack") ||
		strings.Contains(lower, ".vmks"):
		return MetricsBackendVMKS
	default:
		return MetricsBackendVMPrometheus
	}
}

// ResolveAlertmanagerAPIURL 解析最终生效的 Alertmanager API 根地址。
// 规则：
//  1. 若传入的 rawAPIURL、appCfg.Alertmanager.APIURL 或全局 GetWebhookConfig().Alertmanager.APIURL 为 "off"，返回 ("", nil) 表示禁用；
//  2. 若上述任一入口存在显式自定义 URL（通过 config.IsExplicitAlertmanagerURL 判定），直接返回该自定义 URL；
//  3. 否则通过 MetricsBackendResolver 自动探测当前集群的 Alertmanager Service（devtest / qatest / ms）。
func ResolveAlertmanagerAPIURL(ctx context.Context, rawAPIURL string, appCfg ...*config.AppConfig) (string, error) {
	raw := strings.TrimSpace(rawAPIURL)
	if strings.EqualFold(raw, "off") {
		return "", nil
	}
	if config.IsExplicitAlertmanagerURL(raw) {
		return strings.TrimRight(raw, "/"), nil
	}

	if len(appCfg) > 0 && appCfg[0] != nil {
		cfgURL := strings.TrimSpace(appCfg[0].Alertmanager.APIURL)
		if strings.EqualFold(cfgURL, "off") {
			return "", nil
		}
		if config.IsExplicitAlertmanagerURL(cfgURL) {
			return strings.TrimRight(cfgURL, "/"), nil
		}
		if force := strings.TrimSpace(appCfg[0].Metrics.ForceBackend); force != "" {
			bt, err := ParseMetricsBackendType(force)
			if err != nil {
				return "", err
			}
			tmpResolver := NewMetricsBackendResolver(&appCfg[0].Metrics, nil)
			return tmpResolver.buildBackendForType(bt).AlertmanagerURL, nil
		}
	}

	if wh := config.GetWebhookConfig(); wh != nil {
		whURL := strings.TrimSpace(wh.Alertmanager.APIURL)
		if strings.EqualFold(whURL, "off") {
			return "", nil
		}
		if config.IsExplicitAlertmanagerURL(whURL) {
			return strings.TrimRight(whURL, "/"), nil
		}
	}

	return GetMetricsBackendResolver().ResolveAlertmanagerForCluster(ctx, "")
}

func resolveMetricsQueryURL(ctx context.Context, promQL string) (string, error) {
	backend, err := GetMetricsBackendResolver().ResolveForCluster(ctx, "")
	if err != nil {
		return "", err
	}
	return backend.QueryURL(promQL), nil
}

func resolveMetricsQueryRangeURL(ctx context.Context, promQL string, start, end time.Time, step int) (string, error) {
	backend, err := GetMetricsBackendResolver().ResolveForCluster(ctx, "")
	if err != nil {
		return "", err
	}
	return backend.QueryRangeURL(promQL, start, end, step), nil
}
