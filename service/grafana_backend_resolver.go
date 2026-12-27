package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net"
	"net/http"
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

// GrafanaBackendType 集群内 Grafana 后端类型枚举
type GrafanaBackendType string

const (
	// GrafanaBackendProm devtest: kube-prometheus-stack 自带 Grafana (prometheus/prom-grafana:80, v9.4.7)
	GrafanaBackendProm GrafanaBackendType = "prom_grafana"
	// GrafanaBackendVM qatest: victoria-metrics-k8s-stack Grafana (prometheus/vm-grafana:80, v11.1.5)
	GrafanaBackendVM GrafanaBackendType = "vm_grafana"
	// GrafanaBackendVMKS ms: victoria-metrics-k8s-stack Grafana (vmks/vmks-grafana:80, v13.0.1)
	GrafanaBackendVMKS GrafanaBackendType = "vmks_grafana"
	// GrafanaBackendExplicit 显式指定 GRAFANA_ENDPOINT 时的后端类型标记
	GrafanaBackendExplicit GrafanaBackendType = "explicit"
)

// ParseGrafanaBackendType 解析并校验强制指定的 Grafana 后端类型
func ParseGrafanaBackendType(raw string) (GrafanaBackendType, error) {
	switch GrafanaBackendType(strings.ToLower(strings.TrimSpace(raw))) {
	case GrafanaBackendProm:
		return GrafanaBackendProm, nil
	case GrafanaBackendVM:
		return GrafanaBackendVM, nil
	case GrafanaBackendVMKS:
		return GrafanaBackendVMKS, nil
	default:
		return "", fmt.Errorf("未知的强制 Grafana 后端类型: %q（仅支持 prom_grafana | vm_grafana | vmks_grafana）", raw)
	}
}

const (
	defaultGrafanaBackendCacheTTL  = 10 * time.Minute
	defaultGrafanaDiscoveryTimeout = 10 * time.Second
	maxGrafanaResponseBytes        = 32 << 20 // 32 MiB 防御上限
)

type grafanaServiceCandidate struct {
	Backend    GrafanaBackendType
	Namespace  string
	Name       string
	Port       int32
	SecretName string
}

// grafanaBackendServices 三个集群 Grafana Service 固定探测清单（显式排除 qatest 的 deepflow/deepflow-grafana）：
//   - devtest: prometheus/prom-grafana:80 (Secret: prometheus/prom-grafana)
//   - qatest:  prometheus/vm-grafana:80   (Secret: prometheus/vm-grafana)
//   - ms:      vmks/vmks-grafana:80       (Secret: vmks/vmks-grafana)
var grafanaBackendServices = []grafanaServiceCandidate{
	{
		Backend:    GrafanaBackendProm,
		Namespace:  "prometheus",
		Name:       "prom-grafana",
		Port:       80,
		SecretName: "prom-grafana",
	},
	{
		Backend:    GrafanaBackendVM,
		Namespace:  "prometheus",
		Name:       "vm-grafana",
		Port:       80,
		SecretName: "vm-grafana",
	},
	{
		Backend:    GrafanaBackendVMKS,
		Namespace:  "vmks",
		Name:       "vmks-grafana",
		Port:       80,
		SecretName: "vmks-grafana",
	},
}

// GrafanaDatasourceSummary 面向前端暴露的脱敏数据源摘要
type GrafanaDatasourceSummary struct {
	UID       string `json:"uid"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	IsDefault bool   `json:"isDefault"`
}

// GrafanaDatasourceInfo 服务端缓存的数据源元信息（ID 使用 int64 兼容 Grafana 13 64 位存储，代理路由一律用 UID）
type GrafanaDatasourceInfo struct {
	ID        int64  `json:"id"`
	UID       string `json:"uid"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	IsDefault bool   `json:"isDefault"`
	URL       string `json:"-"`
}

// Summary 转换为脱敏的前端数据源摘要
func (d GrafanaDatasourceInfo) Summary() GrafanaDatasourceSummary {
	return GrafanaDatasourceSummary{
		UID:       d.UID,
		Name:      d.Name,
		Type:      d.Type,
		IsDefault: d.IsDefault,
	}
}

// ResolvedGrafanaBackend 已完成探测、版本识别与凭据握手的集群 Grafana 实例。
// 认证凭据严格保存在私有字段中，绝不序列化到 JSON 或打印至日志。
type ResolvedGrafanaBackend struct {
	BackendType GrafanaBackendType
	Service     string
	Detection   string
	BaseURL     string
	ExternalURL string
	Version     string
	Datasources []GrafanaDatasourceInfo
	Timeout     time.Duration

	authScheme     string // "" | "basic" | "bearer"
	username       string
	password       string
	apiToken       string
	autoSecretAuth bool
}

func (b *ResolvedGrafanaBackend) applyAuth(req *http.Request) {
	if b == nil || req == nil {
		return
	}
	switch b.authScheme {
	case "bearer":
		if b.apiToken != "" {
			req.Header.Set("Authorization", "Bearer "+b.apiToken)
		}
	case "basic":
		if b.username != "" || b.password != "" {
			req.SetBasicAuth(b.username, b.password)
		}
	}
}

// DatasourceSummaries 返回面向前端的脱敏数据源摘要切片（永不为 nil）
func (b *ResolvedGrafanaBackend) DatasourceSummaries() []GrafanaDatasourceSummary {
	if b == nil || len(b.Datasources) == 0 {
		return []GrafanaDatasourceSummary{}
	}
	out := make([]GrafanaDatasourceSummary, 0, len(b.Datasources))
	for _, ds := range b.Datasources {
		out = append(out, ds.Summary())
	}
	return out
}

type grafanaBackendCacheEntry struct {
	backend   *ResolvedGrafanaBackend
	configKey string
	expiresAt time.Time
}

// GrafanaBackendResolver 按集群探测 Grafana Service、自动读取同名 Secret 凭据并缓存 10 分钟（失败不缓存）。
type GrafanaBackendResolver struct {
	cfg              config.GrafanaConfig
	getClient        ClusterClientGetter
	getRestHost      func(clusterName string) string
	inCluster        func() bool
	httpClient       *http.Client
	ttl              time.Duration
	discoveryTimeout time.Duration
	now              func() time.Time

	mu    sync.RWMutex
	cache map[string]grafanaBackendCacheEntry
}

// NewGrafanaBackendResolver 创建 Grafana 后端自动识别器
func NewGrafanaBackendResolver(cfg *config.GrafanaConfig, getClient ClusterClientGetter) *GrafanaBackendResolver {
	var normalized config.GrafanaConfig
	if cfg != nil {
		normalized = *cfg
	}
	normalized.ApplyGrafanaDefaults()

	if getClient == nil {
		getClient = func(clusterName string) (kubernetes.Interface, error) {
			return K8s.GetClient(clusterName)
		}
	}

	return &GrafanaBackendResolver{
		cfg:       normalized,
		getClient: getClient,
		getRestHost: func(clusterName string) string {
			rc, err := K8s.GetRestConfig(clusterName)
			if err != nil || rc == nil {
				return ""
			}
			return rc.Host
		},
		inCluster: func() bool {
			return config.InClusterMode
		},
		httpClient: &http.Client{
			Timeout: time.Duration(normalized.TimeoutSeconds) * time.Second,
		},
		ttl:              defaultGrafanaBackendCacheTTL,
		discoveryTimeout: defaultGrafanaDiscoveryTimeout,
		now:              time.Now,
		cache:            make(map[string]grafanaBackendCacheEntry),
	}
}

var (
	grafanaResolverMu sync.RWMutex
	GrafanaResolver   *GrafanaBackendResolver
)

// InitGrafanaBackendResolver 初始化全局 Grafana 后端自动识别器
func InitGrafanaBackendResolver(cfg *config.GrafanaConfig) *GrafanaBackendResolver {
	r := NewGrafanaBackendResolver(cfg, nil)
	grafanaResolverMu.Lock()
	GrafanaResolver = r
	grafanaResolverMu.Unlock()
	return r
}

// GetGrafanaBackendResolver 获取全局 Grafana 后端自动识别器（懒初始化兜底）
func GetGrafanaBackendResolver() *GrafanaBackendResolver {
	grafanaResolverMu.RLock()
	r := GrafanaResolver
	grafanaResolverMu.RUnlock()
	if r != nil {
		return r
	}
	var cfg *config.GrafanaConfig
	if wh := config.GetWebhookConfig(); wh != nil {
		cfg = &wh.Grafana
	}
	return InitGrafanaBackendResolver(cfg)
}

func (r *GrafanaBackendResolver) normalizeCluster(clusterName string) string {
	return K8s.Normalize(strings.TrimSpace(clusterName))
}

func (r *GrafanaBackendResolver) effectiveForceBackend() string {
	if v := strings.TrimSpace(r.cfg.ForceBackend); v != "" {
		return v
	}
	if wh := config.GetWebhookConfig(); wh != nil {
		if v := strings.TrimSpace(wh.Grafana.ForceBackend); v != "" {
			return v
		}
	}
	return strings.TrimSpace(config.GrafanaBackendForce)
}

func (r *GrafanaBackendResolver) effectiveExplicitEndpoint() string {
	if v := strings.TrimSpace(r.cfg.Endpoint); v != "" && !strings.EqualFold(v, config.DefaultAlertmanagerAuto) {
		return strings.TrimRight(v, "/")
	}
	if wh := config.GetWebhookConfig(); wh != nil {
		if v := strings.TrimSpace(wh.Grafana.Endpoint); v != "" && !strings.EqualFold(v, config.DefaultAlertmanagerAuto) {
			return strings.TrimRight(v, "/")
		}
	}
	if config.HasExplicitGrafanaEndpoint() {
		return strings.TrimRight(strings.TrimSpace(config.GrafanaEndpoint), "/")
	}
	return ""
}

func (r *GrafanaBackendResolver) effectiveExternalURL(bt GrafanaBackendType) string {
	if v := strings.TrimSpace(r.cfg.ExternalURL); v != "" {
		return strings.TrimRight(v, "/")
	}
	if wh := config.GetWebhookConfig(); wh != nil {
		if v := strings.TrimSpace(wh.Grafana.ExternalURL); v != "" {
			return strings.TrimRight(v, "/")
		}
	}
	if v := strings.TrimSpace(config.GrafanaExternalURL); v != "" {
		return strings.TrimRight(v, "/")
	}
	switch bt {
	case GrafanaBackendProm:
		return strings.TrimRight(strings.TrimSpace(r.cfg.Backends.PromGrafana.ExternalURL), "/")
	case GrafanaBackendVM:
		return strings.TrimRight(strings.TrimSpace(r.cfg.Backends.VMGrafana.ExternalURL), "/")
	case GrafanaBackendVMKS:
		return strings.TrimRight(strings.TrimSpace(r.cfg.Backends.VMKSGrafana.ExternalURL), "/")
	default:
		return ""
	}
}

func (r *GrafanaBackendResolver) effectiveAPIToken() string {
	if v := strings.TrimSpace(r.cfg.APIToken); v != "" {
		return v
	}
	if wh := config.GetWebhookConfig(); wh != nil {
		return strings.TrimSpace(wh.Grafana.APIToken)
	}
	return ""
}

func (r *GrafanaBackendResolver) effectiveBasicCreds() (string, string) {
	if u := strings.TrimSpace(r.cfg.Username); u != "" {
		return u, r.cfg.Password
	}
	if wh := config.GetWebhookConfig(); wh != nil {
		if u := strings.TrimSpace(wh.Grafana.Username); u != "" {
			return u, wh.Grafana.Password
		}
	}
	return "", ""
}

func (r *GrafanaBackendResolver) endpointConfigForType(bt GrafanaBackendType) (endpoint string, defaultEndpoint string, timeout time.Duration) {
	cfg := r.cfg
	cfg.ApplyGrafanaDefaults()

	var epCfg config.GrafanaBackendEndpointConfig
	switch bt {
	case GrafanaBackendProm:
		epCfg = cfg.Backends.PromGrafana
		defaultEndpoint = config.DefaultPromGrafanaEndpoint
	case GrafanaBackendVM:
		epCfg = cfg.Backends.VMGrafana
		defaultEndpoint = config.DefaultVMGrafanaEndpoint
	default:
		epCfg = cfg.Backends.VMKSGrafana
		defaultEndpoint = config.DefaultVMKSGrafanaEndpoint
	}
	sec := epCfg.Timeout
	if sec <= 0 {
		sec = cfg.TimeoutSeconds
	}
	if sec <= 0 {
		sec = config.DefaultGrafanaTimeout
	}
	return strings.TrimRight(strings.TrimSpace(epCfg.Endpoint), "/"), defaultEndpoint, time.Duration(sec) * time.Second
}

func candidateForBackendType(bt GrafanaBackendType) (grafanaServiceCandidate, bool) {
	for _, c := range grafanaBackendServices {
		if c.Backend == bt {
			return c, true
		}
	}
	return grafanaServiceCandidate{}, false
}

// InvalidateCluster 清除指定集群的 Grafana 探测与凭据缓存
func (r *GrafanaBackendResolver) InvalidateCluster(clusterName string) {
	cluster := r.normalizeCluster(clusterName)
	r.mu.Lock()
	delete(r.cache, cluster)
	r.mu.Unlock()
}

// ResolveForCluster 探测并握手指定集群的 Grafana 后端（成功结果缓存 10m，错误绝不缓存）。
func (r *GrafanaBackendResolver) ResolveForCluster(ctx context.Context, clusterName string) (*ResolvedGrafanaBackend, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	cluster := r.normalizeCluster(clusterName)
	forceRaw := r.effectiveForceBackend()
	explicitEP := r.effectiveExplicitEndpoint()
	cfgKey := forceRaw + "|" + explicitEP
	now := r.now()

	r.mu.RLock()
	if entry, ok := r.cache[cluster]; ok && entry.configKey == cfgKey && now.Before(entry.expiresAt) {
		r.mu.RUnlock()
		return entry.backend, nil
	}
	r.mu.RUnlock()

	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}

	backend, err := r.resolveUncached(baseCtx, cluster, forceRaw, explicitEP)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	if entry, ok := r.cache[cluster]; ok && entry.configKey == cfgKey && r.now().Before(entry.expiresAt) {
		r.mu.Unlock()
		return entry.backend, nil
	}
	r.cache[cluster] = grafanaBackendCacheEntry{
		backend:   backend,
		configKey: cfgKey,
		expiresAt: r.now().Add(r.ttl),
	}
	r.mu.Unlock()

	logger.Info("Grafana 后端已选择: cluster=%s, detection=%s, type=%s, service=%s, version=%s, endpoint=%s, external=%s",
		cluster, backend.Detection, backend.BackendType, backend.Service, backend.Version, backend.BaseURL, backend.ExternalURL)
	return backend, nil
}

func (r *GrafanaBackendResolver) resolveUncached(
	ctx context.Context,
	cluster string,
	forceRaw string,
	explicitEP string,
) (*ResolvedGrafanaBackend, error) {
	var (
		cs         kubernetes.Interface
		cand       grafanaServiceCandidate
		hasCand    bool
		matchedSvc *corev1.Service
		detection  string
		bt         GrafanaBackendType
		baseURL    string
		timeout    = time.Duration(r.cfg.TimeoutSeconds) * time.Second
	)
	if timeout <= 0 {
		timeout = config.DefaultGrafanaTimeout * time.Second
	}

	if forceRaw != "" {
		parsed, err := ParseGrafanaBackendType(forceRaw)
		if err != nil {
			return nil, err
		}
		bt = parsed
		detection = "force"
		cand, hasCand = candidateForBackendType(bt)
		ep, defaultEP, t := r.endpointConfigForType(bt)
		timeout = t

		if r.getClient != nil {
			if client, cErr := r.getClient(cluster); cErr == nil && client != nil {
				cs = client
				dCtx, cancel := context.WithTimeout(ctx, r.discoveryTimeout)
				if svc, sErr := cs.CoreV1().Services(cand.Namespace).Get(dCtx, cand.Name, metav1.GetOptions{}); sErr == nil {
					matchedSvc = svc
				}
				cancel()
			}
		}

		switch {
		case explicitEP != "":
			baseURL = explicitEP
		case ep != defaultEP:
			baseURL = ep
		case !r.isInCluster() && matchedSvc != nil:
			if npURL := r.resolveNodePortURL(ctx, cs, cluster, matchedSvc, cand.Port); npURL != "" {
				baseURL = npURL
			} else {
				baseURL = ep
			}
		default:
			baseURL = ep
		}
	} else if explicitEP != "" {
		bt = GrafanaBackendExplicit
		detection = "explicit"
		baseURL = explicitEP
		// 若未显式配置凭据，仍尝试探测集群内候选 Service 以便在需要时自动获取同名 Secret
		if r.getClient != nil {
			if client, cErr := r.getClient(cluster); cErr == nil && client != nil {
				cs = client
				if w, svc, pErr := r.probeUniqueGrafanaService(ctx, cs, cluster); pErr == nil {
					cand = w
					hasCand = true
					matchedSvc = svc
					bt = w.Backend
				}
			}
		}
	} else {
		detection = "auto"
		if r.getClient == nil {
			return nil, fmt.Errorf("未配置 Kubernetes client 获取器")
		}
		client, err := r.getClient(cluster)
		if err != nil {
			return nil, fmt.Errorf("获取集群 %s client 失败: %w", cluster, err)
		}
		if client == nil {
			return nil, fmt.Errorf("集群 %s kubernetes client 为空", cluster)
		}
		cs = client

		w, svc, err := r.probeUniqueGrafanaService(ctx, cs, cluster)
		if err != nil {
			return nil, err
		}
		cand = w
		hasCand = true
		matchedSvc = svc
		bt = w.Backend

		ep, defaultEP, t := r.endpointConfigForType(bt)
		timeout = t
		switch {
		case ep != defaultEP:
			baseURL = ep
		case !r.isInCluster():
			if npURL := r.resolveNodePortURL(ctx, cs, cluster, matchedSvc, cand.Port); npURL != "" {
				baseURL = npURL
			} else {
				baseURL = ep
			}
		default:
			baseURL = ep
		}
	}

	serviceLabel := "explicit"
	if hasCand {
		serviceLabel = fmt.Sprintf("%s/%s", cand.Namespace, cand.Name)
	}

	externalURL := r.resolveExternalURL(ctx, cs, cluster, bt, cand, hasCand, matchedSvc, explicitEP)

	resolved := &ResolvedGrafanaBackend{
		BackendType: bt,
		Service:     serviceLabel,
		Detection:   detection,
		BaseURL:     strings.TrimRight(baseURL, "/"),
		ExternalURL: externalURL,
		Timeout:     timeout,
	}

	if err := r.handshakeAndPopulate(ctx, cs, cand, hasCand, resolved); err != nil {
		return nil, err
	}
	return resolved, nil
}

func (r *GrafanaBackendResolver) isInCluster() bool {
	if r.inCluster != nil {
		return r.inCluster()
	}
	return config.InClusterMode
}

func (r *GrafanaBackendResolver) probeUniqueGrafanaService(
	ctx context.Context,
	cs kubernetes.Interface,
	clusterName string,
) (grafanaServiceCandidate, *corev1.Service, error) {
	discoverCtx, cancel := context.WithTimeout(ctx, r.discoveryTimeout)
	defer cancel()

	type probeResult struct {
		svc   *corev1.Service
		err   error
		index int
	}
	results := make(chan probeResult, len(grafanaBackendServices))
	for i, cand := range grafanaBackendServices {
		go func(i int, cand grafanaServiceCandidate) {
			svc, err := cs.CoreV1().Services(cand.Namespace).Get(discoverCtx, cand.Name, metav1.GetOptions{})
			results <- probeResult{svc: svc, err: err, index: i}
		}(i, cand)
	}

	responses := make([]probeResult, len(grafanaBackendServices))
	for range grafanaBackendServices {
		select {
		case <-discoverCtx.Done():
			return grafanaServiceCandidate{}, nil, fmt.Errorf("探测集群 %s Grafana Service 超时: %w",
				clusterName, discoverCtx.Err())
		case res := <-results:
			responses[res.index] = res
		}
	}

	type matchedPair struct {
		cand grafanaServiceCandidate
		svc  *corev1.Service
	}
	var matched []matchedPair
	var portMismatches []string
	probedDesc := make([]string, 0, len(grafanaBackendServices))

	for i, cand := range grafanaBackendServices {
		probedDesc = append(probedDesc, fmt.Sprintf("%s/%s:%d", cand.Namespace, cand.Name, cand.Port))
		res := responses[i]
		if res.err != nil {
			if apierrors.IsNotFound(res.err) {
				continue
			}
			return grafanaServiceCandidate{}, nil, fmt.Errorf("探测集群 %s Grafana Service %s/%s 失败: %w",
				clusterName, cand.Namespace, cand.Name, res.err)
		}
		if !serviceHasTCPPort(res.svc, cand.Port) {
			portMismatches = append(portMismatches, fmt.Sprintf("%s(%s/%s 缺少 TCP 端口 %d)",
				cand.Backend, cand.Namespace, cand.Name, cand.Port))
			continue
		}
		matched = append(matched, matchedPair{cand: cand, svc: res.svc})
	}

	if len(matched) == 0 {
		if len(portMismatches) > 0 {
			return grafanaServiceCandidate{}, nil, fmt.Errorf("集群 %s Grafana Service 端口校验未通过: %s",
				clusterName, strings.Join(portMismatches, "; "))
		}
		return grafanaServiceCandidate{}, nil, fmt.Errorf("集群 %s 未发现可用的 Grafana Service（已探测 %s）",
			clusterName, strings.Join(probedDesc, "、"))
	}

	if len(matched) > 1 {
		names := make([]string, 0, len(matched))
		for _, m := range matched {
			names = append(names, fmt.Sprintf("%s(%s/%s:%d)", m.cand.Backend, m.cand.Namespace, m.cand.Name, m.cand.Port))
		}
		return grafanaServiceCandidate{}, nil, fmt.Errorf("集群 %s 同时存在多个 Grafana Service (%s)，请通过 grafana.force_backend 或 GRAFANA_BACKEND_FORCE 显式指定",
			clusterName, strings.Join(names, ", "))
	}

	return matched[0].cand, matched[0].svc, nil
}

func (r *GrafanaBackendResolver) resolveExternalURL(
	ctx context.Context,
	cs kubernetes.Interface,
	clusterName string,
	bt GrafanaBackendType,
	cand grafanaServiceCandidate,
	hasCand bool,
	svc *corev1.Service,
	explicitEP string,
) string {
	if ext := r.effectiveExternalURL(bt); ext != "" {
		return ext
	}
	if cs != nil && hasCand {
		if ingURL := r.findServiceIngressURL(ctx, cs, cand.Namespace, cand.Name); ingURL != "" {
			return ingURL
		}
	}
	if svc != nil && hasCand {
		if npURL := r.resolveNodePortURL(ctx, cs, clusterName, svc, cand.Port); npURL != "" {
			return npURL
		}
	}
	if explicitEP != "" {
		return explicitEP
	}
	return ""
}

func (r *GrafanaBackendResolver) findServiceIngressURL(
	ctx context.Context,
	cs kubernetes.Interface,
	namespace string,
	serviceName string,
) string {
	dCtx, cancel := context.WithTimeout(ctx, r.discoveryTimeout)
	defer cancel()

	ingList, err := cs.NetworkingV1().Ingresses(namespace).List(dCtx, metav1.ListOptions{})
	if err != nil || ingList == nil {
		return ""
	}
	for i := range ingList.Items {
		ing := &ingList.Items[i]
		tlsHosts := make(map[string]bool, len(ing.Spec.TLS))
		for _, tls := range ing.Spec.TLS {
			for _, h := range tls.Hosts {
				tlsHosts[strings.ToLower(strings.TrimSpace(h))] = true
			}
		}
		for _, rule := range ing.Spec.Rules {
			host := strings.TrimSpace(rule.Host)
			if host == "" || rule.HTTP == nil {
				continue
			}
			for _, p := range rule.HTTP.Paths {
				if p.Backend.Service != nil && p.Backend.Service.Name == serviceName {
					scheme := "http"
					if tlsHosts[strings.ToLower(host)] || len(ing.Spec.TLS) > 0 {
						scheme = "https"
					}
					pathPrefix := strings.TrimRight(strings.TrimSpace(p.Path), "/")
					return fmt.Sprintf("%s://%s%s", scheme, host, pathPrefix)
				}
			}
		}
	}
	return ""
}

func (r *GrafanaBackendResolver) resolveNodePortURL(
	ctx context.Context,
	cs kubernetes.Interface,
	clusterName string,
	svc *corev1.Service,
	port int32,
) string {
	nodePort := serviceTCPNodePort(svc, port)
	if nodePort <= 0 {
		return ""
	}
	nodeIP := r.pickClusterNodeIP(ctx, cs, clusterName)
	if nodeIP == "" {
		return ""
	}
	return fmt.Sprintf("http://%s:%d", nodeIP, nodePort)
}

func serviceTCPNodePort(svc *corev1.Service, port int32) int32 {
	if svc == nil {
		return 0
	}
	for _, p := range svc.Spec.Ports {
		if p.Port == port && (p.Protocol == corev1.ProtocolTCP || p.Protocol == "") && p.NodePort > 0 {
			return p.NodePort
		}
	}
	return 0
}

func (r *GrafanaBackendResolver) pickClusterNodeIP(ctx context.Context, cs kubernetes.Interface, clusterName string) string {
	if cs != nil {
		dCtx, cancel := context.WithTimeout(ctx, r.discoveryTimeout)
		nodes, err := cs.CoreV1().Nodes().List(dCtx, metav1.ListOptions{})
		cancel()
		if err == nil && nodes != nil && len(nodes.Items) > 0 {
			var fallbackIP string
			for i := range nodes.Items {
				n := &nodes.Items[i]
				ip := grafanaNodeInternalIP(n)
				if ip == "" {
					continue
				}
				if isNodeReady(n) {
					return ip
				}
				if fallbackIP == "" {
					fallbackIP = ip
				}
			}
			if fallbackIP != "" {
				return fallbackIP
			}
		}
	}
	if r.getRestHost != nil {
		return extractHostIPOrName(r.getRestHost(clusterName))
	}
	return ""
}

func grafanaNodeInternalIP(node *corev1.Node) string {
	if node == nil {
		return ""
	}
	for _, addr := range node.Status.Addresses {
		if addr.Type == corev1.NodeInternalIP && strings.TrimSpace(addr.Address) != "" {
			return strings.TrimSpace(addr.Address)
		}
	}
	return ""
}

func isNodeReady(node *corev1.Node) bool {
	if node == nil {
		return false
	}
	for _, cond := range node.Status.Conditions {
		if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func extractHostIPOrName(rawHost string) string {
	rawHost = strings.TrimSpace(rawHost)
	if rawHost == "" {
		return ""
	}
	if !strings.Contains(rawHost, "://") {
		rawHost = "https://" + rawHost
	}
	u, err := url.Parse(rawHost)
	if err != nil {
		return ""
	}
	h := u.Hostname()
	if h == "" {
		return ""
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.String()
	}
	return h
}

func (r *GrafanaBackendResolver) handshakeAndPopulate(
	ctx context.Context,
	cs kubernetes.Interface,
	cand grafanaServiceCandidate,
	hasCand bool,
	backend *ResolvedGrafanaBackend,
) error {
	// 1. 显式配置了 API Token 或 Basic Auth
	if token := r.effectiveAPIToken(); token != "" {
		backend.authScheme = "bearer"
		backend.apiToken = token
	} else if user, pass := r.effectiveBasicCreds(); user != "" {
		backend.authScheme = "basic"
		backend.username = user
		backend.password = pass
	}

	// 2. 拉取 /api/datasources：未显式配置凭据时先试探匿名，遇 401/403 自动读取同名 Secret
	dsBody, status, err := r.rawHTTP(ctx, backend, http.MethodGet, "/api/datasources", nil, nil, "")
	if err != nil {
		return fmt.Errorf("连接 Grafana (%s) 失败: %w", backend.BaseURL, err)
	}

	if (status == http.StatusUnauthorized || status == http.StatusForbidden) && backend.authScheme == "" {
		if cs == nil || !hasCand || cand.SecretName == "" {
			return fmt.Errorf("Grafana (%s) 需要认证（HTTP %d），且未能定位关联凭据 Secret", backend.BaseURL, status)
		}
		user, pass, sErr := r.readGrafanaSecret(ctx, cs, cand.Namespace, cand.SecretName)
		if sErr != nil {
			return sErr
		}
		backend.authScheme = "basic"
		backend.username = user
		backend.password = pass
		backend.autoSecretAuth = true

		dsBody, status, err = r.rawHTTP(ctx, backend, http.MethodGet, "/api/datasources", nil, nil, "")
		if err != nil {
			return fmt.Errorf("使用 Secret %s/%s 认证连接 Grafana 失败: %w", cand.Namespace, cand.SecretName, err)
		}
	}

	if status != http.StatusOK {
		return fmt.Errorf("Grafana /api/datasources 返回非预期状态码 HTTP %d", status)
	}

	var datasources []GrafanaDatasourceInfo
	if err := json.Unmarshal(dsBody, &datasources); err != nil {
		return fmt.Errorf("解析 Grafana /api/datasources 响应失败: %w", err)
	}
	if datasources == nil {
		datasources = []GrafanaDatasourceInfo{}
	}
	backend.Datasources = datasources

	// 3. 拉取 /api/health 获取精确版本号（如 9.4.7 / 11.1.5 / 13.0.1）
	if healthBody, hStatus, hErr := r.rawHTTP(ctx, backend, http.MethodGet, "/api/health", nil, nil, ""); hErr == nil && hStatus == http.StatusOK {
		var health struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(healthBody, &health) == nil {
			backend.Version = strings.TrimSpace(health.Version)
		}
	}

	return nil
}

func (r *GrafanaBackendResolver) readGrafanaSecret(
	ctx context.Context,
	cs kubernetes.Interface,
	namespace string,
	secretName string,
) (string, string, error) {
	dCtx, cancel := context.WithTimeout(ctx, r.discoveryTimeout)
	defer cancel()

	sec, err := cs.CoreV1().Secrets(namespace).Get(dCtx, secretName, metav1.GetOptions{})
	if err != nil {
		return "", "", fmt.Errorf("读取 Grafana 凭据 Secret %s/%s 失败: %w", namespace, secretName, err)
	}
	user := strings.TrimRight(string(sec.Data["admin-user"]), "\r\n")
	pass := strings.TrimRight(string(sec.Data["admin-password"]), "\r\n")
	if pass == "" {
		return "", "", fmt.Errorf("Grafana Secret %s/%s 缺少 admin-password 字段", namespace, secretName)
	}
	if strings.TrimSpace(user) == "" {
		user = "admin"
	}
	return user, pass, nil
}

// DoRequest 向目标集群 Grafana 发起受控 HTTP 请求，若缓存的自动 Secret 凭据收到 401 则自动失效重刷一次。
func (r *GrafanaBackendResolver) DoRequest(
	ctx context.Context,
	clusterName string,
	method string,
	apiPath string,
	query url.Values,
	bodyBytes []byte,
	contentType string,
) (*ResolvedGrafanaBackend, []byte, int, error) {
	backend, err := r.ResolveForCluster(ctx, clusterName)
	if err != nil {
		return nil, nil, 0, err
	}

	respBody, status, err := r.rawHTTP(ctx, backend, method, apiPath, query, bodyBytes, contentType)
	if err != nil {
		return backend, nil, 0, err
	}

	if status == http.StatusUnauthorized && backend.autoSecretAuth {
		r.InvalidateCluster(clusterName)
		backend, err = r.ResolveForCluster(ctx, clusterName)
		if err != nil {
			return nil, nil, 0, err
		}
		respBody, status, err = r.rawHTTP(ctx, backend, method, apiPath, query, bodyBytes, contentType)
		if err != nil {
			return backend, nil, 0, err
		}
	}

	return backend, respBody, status, nil
}

func (r *GrafanaBackendResolver) rawHTTP(
	ctx context.Context,
	backend *ResolvedGrafanaBackend,
	method string,
	apiPath string,
	query url.Values,
	bodyBytes []byte,
	contentType string,
) ([]byte, int, error) {
	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	timeout := backend.Timeout
	if timeout <= 0 {
		timeout = config.DefaultGrafanaTimeout * time.Second
	}
	reqCtx, cancel := context.WithTimeout(baseCtx, timeout)
	defer cancel()

	if !strings.HasPrefix(apiPath, "/") {
		apiPath = "/" + apiPath
	}
	fullURL := strings.TrimRight(backend.BaseURL, "/") + apiPath
	if len(query) > 0 {
		sep := "?"
		if strings.Contains(fullURL, "?") {
			sep = "&"
		}
		fullURL += sep + query.Encode()
	}

	var bodyReader io.Reader
	if len(bodyBytes) > 0 {
		bodyReader = strings.NewReader(string(bodyBytes))
	}

	req, err := http.NewRequestWithContext(reqCtx, method, fullURL, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	backend.applyAuth(req)

	client := r.httpClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxGrafanaResponseBytes))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return data, resp.StatusCode, nil
}
