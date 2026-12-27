package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// PromVectorSample PromQL 瞬时向量查询结果项
type PromVectorSample struct {
	Metric    map[string]string
	Value     float64
	Timestamp int64
}

// PromMatrixSeries PromQL 范围矩阵查询结果序列
type PromMatrixSeries struct {
	Metric map[string]string
	Values []PromTimeValue
}

// PromTimeValue 单个时间点采样值
type PromTimeValue struct {
	TimestampMs int64
	Value       float64
}

type promAPIEnvelope struct {
	Status string `json:"status"`
	Error  string `json:"error"`
	Data   struct {
		ResultType string          `json:"resultType"`
		Result     json.RawMessage `json:"result"`
	} `json:"data"`
}

type promRawVectorItem struct {
	Metric map[string]string `json:"metric"`
	Value  [2]any            `json:"value"`
}

type promRawMatrixItem struct {
	Metric map[string]string `json:"metric"`
	Values [][2]any          `json:"values"`
}

// ResolvedApmMetrics 已解析的集群 APM PromQL 查询入口（支持直连 HTTP 或 K8s Apiserver Service Proxy）
type ResolvedApmMetrics struct {
	Cluster        string
	EndpointLabel  string // 用于设置页展示的来源标识（如 "vmks/vmselect-vmks-victoria-metrics-k8s-stack:8481"）
	Detection      string // "override" | "metrics_resolver" | "k8s_service_proxy" | "fallback_prometheus"
	HasNodeAgent   bool
	NodeAgentNodes int

	directAPIV1URL string
	proxySvc       *apmMetricsProxyTarget
	resolvedAt     time.Time
}

type apmMetricsProxyTarget struct {
	Namespace  string
	Name       string
	Port       int
	PathPrefix string // 如 "/api/v1" 或 "/select/0/prometheus/api/v1"
}

const apmMetricNamesCacheTTL = 5 * time.Minute

type apmMetricNamesCacheEntry struct {
	names     map[string]struct{}
	expiresAt time.Time
}

// ApmMetricsResolver 按集群探测并执行 PromQL 瞬时/范围查询（优先复用 MetricsBackendResolver + 兼容 K8s Service Proxy 与备用 Prometheus）
type ApmMetricsResolver struct {
	baseCfg      *config.ApmConfig
	store        *ApmDatasourceStore
	getK8sClient func(cluster string) (kubernetes.Interface, error)
	httpClient   *http.Client
	cacheTTL     time.Duration

	mu    sync.RWMutex
	cache map[string]*ResolvedApmMetrics

	metricNamesMu    sync.RWMutex
	metricNamesCache map[string]apmMetricNamesCacheEntry
	metricNamesSF    singleflight.Group
}

// NewApmMetricsResolver 创建原生 APM 指标查询解析器
func NewApmMetricsResolver(
	baseCfg *config.ApmConfig,
	store *ApmDatasourceStore,
	getK8sClient func(cluster string) (kubernetes.Interface, error),
) *ApmMetricsResolver {
	var cfgCopy config.ApmConfig
	if baseCfg != nil {
		cfgCopy = *baseCfg
	}
	cfgCopy.ApplyApmDefaults()

	if getK8sClient == nil {
		getK8sClient = func(cluster string) (kubernetes.Interface, error) {
			cs, err := K8s.GetClient(cluster)
			if err != nil || cs == nil {
				return nil, err
			}
			return cs, nil
		}
	}

	var transport http.RoundTripper
	if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
		tr := dt.Clone()
		tr.MaxIdleConnsPerHost = 4
		tr.IdleConnTimeout = 30 * time.Second
		transport = tr
	}

	r := &ApmMetricsResolver{
		baseCfg:      &cfgCopy,
		store:        store,
		getK8sClient: getK8sClient,
		httpClient: &http.Client{
			Timeout:   time.Duration(cfgCopy.TimeoutSeconds) * time.Second,
			Transport: transport,
		},
		cacheTTL:         defaultApmClickHouseCacheTTL,
		cache:            make(map[string]*ResolvedApmMetrics),
		metricNamesCache: make(map[string]apmMetricNamesCacheEntry),
	}
	if store != nil {
		store.OnChange(r.InvalidateAll)
	}
	return r
}

// SetHTTPClientForTest 仅供单测注入无端口 RoundTripper
func (r *ApmMetricsResolver) SetHTTPClientForTest(client *http.Client) {
	if r == nil || client == nil {
		return
	}
	r.mu.Lock()
	r.httpClient = client
	r.mu.Unlock()
	r.InvalidateAll()
}

// PeekCached 无网络副作用地读取当前已缓存的指标后端信息（仅供世界构建器元数据填充）
func (r *ApmMetricsResolver) PeekCached(cluster string) (*ResolvedApmMetrics, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	cached, ok := r.cache[cluster]
	r.mu.RUnlock()
	if !ok || cached == nil {
		return nil, false
	}
	return cached, true
}

// InvalidateAll 清空指标后端探测缓存与指标目录缓存
func (r *ApmMetricsResolver) InvalidateAll() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.cache = make(map[string]*ResolvedApmMetrics)
	r.mu.Unlock()
	r.metricNamesMu.Lock()
	r.metricNamesCache = make(map[string]apmMetricNamesCacheEntry)
	r.metricNamesMu.Unlock()
}

func normalizePromAPIV1URL(raw string) string {
	u := strings.TrimRight(strings.TrimSpace(raw), "/")
	if u == "" {
		return ""
	}
	if strings.HasSuffix(u, "/api/v1") {
		return u
	}
	if strings.HasSuffix(u, "/prometheus") && strings.Contains(u, "/select/") {
		return u + "/api/v1"
	}
	if strings.Contains(u, ":8481") && !strings.Contains(u, "/select/") {
		tenant := strings.TrimSpace(config.VMSelectTenant)
		if tenant == "" {
			tenant = config.DefaultVMSelectTenantID
		}
		return fmt.Sprintf("%s/select/%s/prometheus/api/v1", u, tenant)
	}
	return u + "/api/v1"
}

func parseClusterLocalServiceURL(apiV1URL string) *apmMetricsProxyTarget {
	u, err := url.Parse(apiV1URL)
	if err != nil || u.Host == "" {
		return nil
	}
	host := u.Hostname()
	portStr := u.Port()
	port := 80
	if portStr != "" {
		if p, pErr := strconv.Atoi(portStr); pErr == nil && p > 0 {
			port = p
		}
	} else if strings.EqualFold(u.Scheme, "https") {
		port = 443
	}

	parts := strings.Split(host, ".")
	// 匹配 <svc>.<ns> 或 <svc>.<ns>.svc(.cluster.local)
	if len(parts) == 2 || (len(parts) >= 3 && parts[2] == "svc") {
		if net.ParseIP(host) == nil && parts[0] != "localhost" {
			return &apmMetricsProxyTarget{
				Name:       parts[0],
				Namespace:  parts[1],
				Port:       port,
				PathPrefix: strings.TrimRight(u.Path, "/"),
			}
		}
	}
	return nil
}

// Resolve 解析并缓存指定集群的 APM PromQL 查询入口
func (r *ApmMetricsResolver) Resolve(ctx context.Context, cluster string) (*ResolvedApmMetrics, error) {
	if r == nil {
		return nil, errors.New("APM Metrics 解析器未初始化")
	}
	key := normalizeClusterKey(cluster)

	r.mu.RLock()
	cached := r.cache[key]
	r.mu.RUnlock()
	if cached != nil && time.Since(cached.resolvedAt) < r.cacheTTL {
		return cached, nil
	}

	var dsEntry ApmDatasourceEntry
	if r.store != nil {
		dsEntry = r.store.Resolve(key, r.baseCfg).Entry
	} else {
		dsEntry = envDatasourceFallback(r.baseCfg)
	}

	resolved, err := r.probeClusterMetrics(ctx, key, dsEntry)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	r.cache[key] = resolved
	r.mu.Unlock()
	return resolved, nil
}

// ProbeWithOverride 在线测试候选指标源连通性（不污染缓存）
func (r *ApmMetricsResolver) ProbeWithOverride(ctx context.Context, cluster string, entry ApmDatasourceEntry) (*ResolvedApmMetrics, error) {
	if r == nil {
		return nil, errors.New("APM Metrics 解析器未初始化")
	}
	return r.probeClusterMetrics(ctx, normalizeClusterKey(cluster), entry)
}

func (r *ApmMetricsResolver) probeClusterMetrics(ctx context.Context, cluster string, entry ApmDatasourceEntry) (*ResolvedApmMetrics, error) {
	var cs kubernetes.Interface
	if r.getK8sClient != nil {
		cs, _ = r.getK8sClient(cluster)
	}

	type candidate struct {
		label      string
		detection  string
		directURL  string
		proxyTarget *apmMetricsProxyTarget
	}
	var cands []candidate

	explicit := strings.TrimSpace(entry.MetricsEndpoint)
	if explicit != "" && !strings.EqualFold(explicit, config.DefaultAlertmanagerAuto) {
		apiURL := normalizePromAPIV1URL(explicit)
		cands = append(cands, candidate{
			label:       explicit,
			detection:   "override",
			directURL:   apiURL,
			proxyTarget: parseClusterLocalServiceURL(apiURL),
		})
	} else {
		// 1. 优先复用全局 MetricsBackendResolver（vmks / vm_prometheus / prometheus）
		if MetricsResolver != nil {
			if mb, err := MetricsResolver.ResolveForCluster(ctx, cluster); err == nil && mb != nil {
				apiURL := mb.apiV1BaseURL()
				pt := parseClusterLocalServiceURL(apiURL)
				lbl := mb.BaseURL
				if pt != nil {
					lbl = fmt.Sprintf("%s/%s:%d", pt.Namespace, pt.Name, pt.Port)
				}
				cands = append(cands, candidate{
					label:       lbl,
					detection:   "metrics_resolver",
					directURL:   apiURL,
					proxyTarget: pt,
				})
			}
		} else if config.HasExplicitVMSelectEndpoint() {
			apiURL := normalizePromAPIV1URL(config.VMSelectEndpoint)
			cands = append(cands, candidate{
				label:       config.VMSelectEndpoint,
				detection:   "vmselect_env",
				directURL:   apiURL,
				proxyTarget: parseClusterLocalServiceURL(apiURL),
			})
		}

		// 2. 切换过渡期兜底：若集群内尚存备用 Prometheus（如 coroot/coroot-prometheus:9090），加入备选
		if cs != nil {
			for _, backup := range []struct {
				ns   string
				name string
				port int
			}{
				{ns: "coroot", name: "coroot-prometheus", port: 9090},
				{ns: "monitoring", name: "prometheus-k8s", port: 9090},
			} {
				pCtx, cancel := context.WithTimeout(ctx, apmK8sProbeTimeout)
				svc, sErr := cs.CoreV1().Services(backup.ns).Get(pCtx, backup.name, metav1.GetOptions{})
				cancel()
				if sErr == nil && svc != nil {
					port := backup.port
					for _, sp := range svc.Spec.Ports {
						if sp.Protocol == "" || sp.Protocol == corev1.ProtocolTCP {
							port = int(sp.Port)
							break
						}
					}
					apiURL := fmt.Sprintf("http://%s.%s.svc:%d/api/v1", backup.name, backup.ns, port)
					cands = append(cands, candidate{
						label:     fmt.Sprintf("%s/%s:%d", backup.ns, backup.name, port),
						detection: "fallback_prometheus",
						directURL: apiURL,
						proxyTarget: &apmMetricsProxyTarget{
							Namespace:  backup.ns,
							Name:       backup.name,
							Port:       port,
							PathPrefix: "/api/v1",
						},
					})
				}
			}
		}
	}

	if len(cands) == 0 {
		return nil, fmt.Errorf("未在集群 %s 发现可用的 Prometheus / VictoriaMetrics 指标源", cluster)
	}

	var firstWorking *ResolvedApmMetrics
	var errs []string

	for _, c := range cands {
		tryTargets := []*ResolvedApmMetrics{
			{
				Cluster:        cluster,
				EndpointLabel:  c.label,
				Detection:      c.detection,
				directAPIV1URL: c.directURL,
				resolvedAt:     time.Now(),
			},
		}
		if c.proxyTarget != nil && hasUsableRESTClient(cs) {
			proxyEntry := &ResolvedApmMetrics{
				Cluster:       cluster,
				EndpointLabel: c.label,
				Detection:     "k8s_service_proxy",
				proxySvc:      c.proxyTarget,
				resolvedAt:    time.Now(),
			}
			// 非 In-Cluster 模式（如 Windows 本地调试）优先走 K8s Service Proxy，避免 DNS 超时等待
			if !config.InClusterMode {
				tryTargets = []*ResolvedApmMetrics{proxyEntry, tryTargets[0]}
			} else {
				tryTargets = append(tryTargets, proxyEntry)
			}
		}

		for _, target := range tryTargets {
			// 先探活基础 PromQL 引擎且检测是否存在 coroot-node-agent 指标
			vec, qErr := r.queryInstantWithTarget(ctx, cs, target, `count(node_info) or count(container_info) or vector(0)`, time.Now())
			if qErr != nil {
				errs = append(errs, fmt.Sprintf("%s(%s): %v", c.label, target.Detection, qErr))
				continue
			}

			// 检查是否采集到了 eBPF container_info / node_info
			ebpfVec, _ := r.queryInstantWithTarget(ctx, cs, target, `count(container_info)`, time.Now())
			if len(ebpfVec) > 0 && ebpfVec[0].Value > 0 {
				target.HasNodeAgent = true
				nodeVec, _ := r.queryInstantWithTarget(ctx, cs, target, `count(node_info)`, time.Now())
				if len(nodeVec) > 0 && nodeVec[0].Value > 0 {
					target.NodeAgentNodes = int(nodeVec[0].Value)
				}
				return target, nil
			}
			if len(vec) >= 0 && firstWorking == nil {
				firstWorking = target
			}
			break
		}
	}

	if firstWorking != nil {
		return firstWorking, nil
	}
	return nil, fmt.Errorf("探测集群 %s 指标源失败: %s", cluster, strings.Join(errs, "; "))
}

// ListMetricNames 查询并缓存集群内匹配选择器的指标名称集合（5m TTL）；后端不支持或失败时 fail-open 返回 nil
func (r *ApmMetricsResolver) ListMetricNames(ctx context.Context, cluster, matchSelector string) map[string]struct{} {
	if r == nil || ctx.Err() != nil {
		return nil
	}
	resolveCtx, resolveCancel := context.WithTimeout(ctx, 5*time.Second)
	target, err := r.Resolve(resolveCtx, cluster)
	resolveCancel()
	if err != nil || target == nil {
		return nil
	}
	sel := strings.TrimSpace(matchSelector)
	cacheKey := target.Cluster + "|" + target.EndpointLabel + "|" + sel

	r.metricNamesMu.RLock()
	ent, ok := r.metricNamesCache[cacheKey]
	r.metricNamesMu.RUnlock()
	if ok && time.Now().Before(ent.expiresAt) && len(ent.names) > 0 {
		return ent.names
	}

	ch := r.metricNamesSF.DoChan(cacheKey, func() (any, error) {
		r.metricNamesMu.RLock()
		ent2, ok2 := r.metricNamesCache[cacheKey]
		r.metricNamesMu.RUnlock()
		if ok2 && time.Now().Before(ent2.expiresAt) && len(ent2.names) > 0 {
			return ent2.names, nil
		}

		var cs kubernetes.Interface
		if target.proxySvc != nil && r.getK8sClient != nil {
			cs, _ = r.getK8sClient(target.Cluster)
		}
		// 脱离首个调用方 ctx，防止单请求取消级联中断同 key 并发等待方
		qCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()

		params := map[string]string{}
		if sel != "" {
			params["match[]"] = sel
		}
		raw, qErr := r.doPromGet(qCtx, cs, target, "/label/__name__/values", params)
		if qErr != nil {
			return map[string]struct{}(nil), nil
		}
		var res struct {
			Status string   `json:"status"`
			Data   []string `json:"data"`
		}
		if uErr := json.Unmarshal(raw, &res); uErr != nil || res.Status != "success" || len(res.Data) == 0 {
			return map[string]struct{}(nil), nil
		}
		names := make(map[string]struct{}, len(res.Data))
		for _, n := range res.Data {
			if n = strings.TrimSpace(n); n != "" {
				names[n] = struct{}{}
			}
		}
		if len(names) == 0 {
			return map[string]struct{}(nil), nil
		}
		r.metricNamesMu.Lock()
		if r.metricNamesCache == nil {
			r.metricNamesCache = make(map[string]apmMetricNamesCacheEntry)
		}
		r.metricNamesCache[cacheKey] = apmMetricNamesCacheEntry{
			names:     names,
			expiresAt: time.Now().Add(apmMetricNamesCacheTTL),
		}
		r.metricNamesMu.Unlock()
		return names, nil
	})
	select {
	case <-ctx.Done():
		return nil
	case res := <-ch:
		if names, ok := res.Val.(map[string]struct{}); ok && len(names) > 0 {
			return names
		}
		return nil
	}
}

// QueryInstant 执行瞬时 PromQL 查询 (`/api/v1/query`)
func (r *ApmMetricsResolver) QueryInstant(ctx context.Context, cluster, promQL string, evalTime time.Time) ([]PromVectorSample, error) {
	target, err := r.Resolve(ctx, cluster)
	if err != nil {
		return nil, err
	}
	var cs kubernetes.Interface
	if target.proxySvc != nil && r.getK8sClient != nil {
		cs, _ = r.getK8sClient(target.Cluster)
	}
	return r.queryInstantWithTarget(ctx, cs, target, promQL, evalTime)
}

// QueryRange 执行范围 PromQL 查询 (`/api/v1/query_range`)
func (r *ApmMetricsResolver) QueryRange(ctx context.Context, cluster, promQL string, start, end time.Time, step time.Duration) ([]PromMatrixSeries, error) {
	target, err := r.Resolve(ctx, cluster)
	if err != nil {
		return nil, err
	}
	var cs kubernetes.Interface
	if target.proxySvc != nil && r.getK8sClient != nil {
		cs, _ = r.getK8sClient(target.Cluster)
	}
	return r.queryRangeWithTarget(ctx, cs, target, promQL, start, end, step)
}

func hasUsableRESTClient(cs kubernetes.Interface) bool {
	if cs == nil {
		return false
	}
	rc := cs.CoreV1().RESTClient()
	if rc == nil {
		return false
	}
	rv := reflect.ValueOf(rc)
	return rv.Kind() != reflect.Ptr || !rv.IsNil()
}

func (r *ApmMetricsResolver) doPromGet(ctx context.Context, cs kubernetes.Interface, target *ResolvedApmMetrics, endpointSuffix string, params map[string]string) ([]byte, error) {
	if target.proxySvc != nil && hasUsableRESTClient(cs) {
		subPath := strings.TrimLeft(target.proxySvc.PathPrefix+endpointSuffix, "/")
		raw, err := cs.CoreV1().Services(target.proxySvc.Namespace).
			ProxyGet("http", target.proxySvc.Name, strconv.Itoa(target.proxySvc.Port), subPath, params).
			DoRaw(ctx)
		if err != nil {
			return nil, err
		}
		return raw, nil
	}

	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	fullURL := target.directAPIV1URL + endpointSuffix + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}

	r.mu.RLock()
	hc := r.httpClient
	r.mu.RUnlock()

	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 240 {
			msg = msg[:240]
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	return body, nil
}

func parsePromFloatValue(pair [2]any) (int64, float64, bool) {
	var tsMs int64
	switch tv := pair[0].(type) {
	case float64:
		tsMs = int64(tv * 1000)
	case json.Number:
		if f, err := tv.Float64(); err == nil {
			tsMs = int64(f * 1000)
		}
	}
	strVal, ok := pair[1].(string)
	if !ok {
		return tsMs, 0, false
	}
	f, err := strconv.ParseFloat(strVal, 64)
	if err != nil {
		return tsMs, 0, false
	}
	return tsMs, sanitizeFloat(f), true
}

func (r *ApmMetricsResolver) queryInstantWithTarget(ctx context.Context, cs kubernetes.Interface, target *ResolvedApmMetrics, promQL string, evalTime time.Time) ([]PromVectorSample, error) {
	if evalTime.IsZero() {
		evalTime = time.Now()
	}
	params := map[string]string{
		"query": promQL,
		"time":  strconv.FormatFloat(float64(evalTime.UnixMilli())/1000.0, 'f', 3, 64),
	}
	raw, err := r.doPromGet(ctx, cs, target, "/query", params)
	if err != nil {
		return nil, err
	}
	var env promAPIEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("解析 PromQL JSON 失败: %w", err)
	}
	if env.Status != "success" {
		return nil, fmt.Errorf("PromQL 执行报错: %s", env.Error)
	}

	var items []promRawVectorItem
	if len(env.Data.Result) > 0 {
		if err := json.Unmarshal(env.Data.Result, &items); err != nil {
			return nil, fmt.Errorf("解析 PromQL vector 结果失败: %w", err)
		}
	}
	out := make([]PromVectorSample, 0, len(items))
	for _, it := range items {
		tsMs, val, ok := parsePromFloatValue(it.Value)
		if !ok {
			continue
		}
		if it.Metric == nil {
			it.Metric = map[string]string{}
		}
		out = append(out, PromVectorSample{
			Metric:    it.Metric,
			Value:     val,
			Timestamp: tsMs,
		})
	}
	return out, nil
}

func (r *ApmMetricsResolver) queryRangeWithTarget(ctx context.Context, cs kubernetes.Interface, target *ResolvedApmMetrics, promQL string, start, end time.Time, step time.Duration) ([]PromMatrixSeries, error) {
	if step < 15*time.Second {
		step = 15 * time.Second
	}
	params := map[string]string{
		"query": promQL,
		"start": strconv.FormatFloat(float64(start.UnixMilli())/1000.0, 'f', 3, 64),
		"end":   strconv.FormatFloat(float64(end.UnixMilli())/1000.0, 'f', 3, 64),
		"step":  strconv.Itoa(int(step.Seconds())),
	}
	raw, err := r.doPromGet(ctx, cs, target, "/query_range", params)
	if err != nil {
		return nil, err
	}
	var env promAPIEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("解析 PromQL range JSON 失败: %w", err)
	}
	if env.Status != "success" {
		return nil, fmt.Errorf("PromQL range 执行报错: %s", env.Error)
	}

	var items []promRawMatrixItem
	if len(env.Data.Result) > 0 {
		if err := json.Unmarshal(env.Data.Result, &items); err != nil {
			return nil, fmt.Errorf("解析 PromQL matrix 结果失败: %w", err)
		}
	}
	out := make([]PromMatrixSeries, 0, len(items))
	for _, it := range items {
		pts := make([]PromTimeValue, 0, len(it.Values))
		for _, pair := range it.Values {
			if tsMs, val, ok := parsePromFloatValue(pair); ok {
				pts = append(pts, PromTimeValue{TimestampMs: tsMs, Value: val})
			}
		}
		if it.Metric == nil {
			it.Metric = map[string]string{}
		}
		out = append(out, PromMatrixSeries{
			Metric: it.Metric,
			Values: pts,
		})
	}
	return out, nil
}
