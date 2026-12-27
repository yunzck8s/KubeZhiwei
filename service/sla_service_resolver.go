package service

import (
	"os"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v2"
	"k8s.io/client-go/kubernetes"
)

// GatewayRouteRule 单条网关路由前缀到微服务的映射规则
type GatewayRouteRule struct {
	PathPrefix string `json:"path_prefix"`
	Service    string `json:"service"`
	RouteID    string `json:"route_id,omitempty"`
}

// ServiceAttribution 单个接口路径归属到微服务的结果
type ServiceAttribution struct {
	Service    string `json:"service"`
	Source     string `json:"source"` // custom / gateway / nacos / prefix
	Deployment string `json:"deployment,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
}

// ResolvedDeployment 微服务反查关联的 K8s 工作负载定位信息
type ResolvedDeployment struct {
	Namespace  string   `json:"namespace"`
	Deployment string   `json:"deployment"`
	Kind       string   `json:"kind"` // Deployment / StatefulSet
	PodIPs     []string `json:"pod_ips,omitempty"`
	Source     string   `json:"source"` // custom / nacos_ip / k8s_name
}

type resolverSnapshot struct {
	fetchedAt       time.Time
	gatewayRoutes   []GatewayRouteRule
	nacosServices   []string
	nacosTokenIndex map[string]string // unambiguous token -> nacos service name
	serviceToIPs    map[string][]string
	deployments     map[string]ResolvedDeployment
	degraded        bool      // 数据源读取失败或超时，结果可能残缺
	builtAt         time.Time // 内容的构建时间；沿用旧快照时只推后 fetchedAt
}

// SLAServiceResolver 负责将 Nginx 请求路径归属为微服务，并通过 Nacos 实例 IP 自动反查 K8s Deployment
type SLAServiceResolver struct {
	mu                sync.RWMutex
	cacheTTL          time.Duration
	snap              *resolverSnapshot
	generation        uint64 // InvalidateCache 递增，丢弃此前发起的构建
	settingsGetter    func() MonitorSLASettings
	nacosProvider     func(ctx context.Context) (*nacosClient, error)
	k8sClientProvider func() (kubernetes.Interface, error)
	gatewayHTTPClient *http.Client
}

var (
	globalSLAResolverOnce sync.Once
	globalSLAResolver     *SLAServiceResolver
)

// GlobalSLAServiceResolver 获取全局微服务路由解析器单例
func GlobalSLAServiceResolver() *SLAServiceResolver {
	globalSLAResolverOnce.Do(func() {
		globalSLAResolver = NewSLAServiceResolver(
			func() MonitorSLASettings { return GlobalSLASettings().Get() },
			defaultNacosProvider,
			func() (kubernetes.Interface, error) { return K8s.GetClient("") },
		)
		GlobalSLASettings().OnChange(func(_ MonitorSLASettings) {
			globalSLAResolver.InvalidateCache()
		})
	})
	return globalSLAResolver
}

func defaultNacosProvider(ctx context.Context) (*nacosClient, error) {
	cfg, err := loadNacosConfig(ctx, "")
	if err != nil {
		return nil, err
	}
	return getNacosClient(cfg), nil
}

// NewSLAServiceResolver 创建微服务归属解析器（支持单测注入 Nacos 与 K8s fake client）
func NewSLAServiceResolver(
	settingsGetter func() MonitorSLASettings,
	nacosProvider func(ctx context.Context) (*nacosClient, error),
	k8sProvider func() (kubernetes.Interface, error),
) *SLAServiceResolver {
	if settingsGetter == nil {
		settingsGetter = func() MonitorSLASettings { return DefaultMonitorSLASettings(nil) }
	}
	return &SLAServiceResolver{
		cacheTTL:          2 * time.Minute,
		settingsGetter:    settingsGetter,
		nacosProvider:     nacosProvider,
		k8sClientProvider: k8sProvider,
		gatewayHTTPClient: &http.Client{Timeout: 1500 * time.Millisecond},
	}
}

// InvalidateCache 清空解析快照缓存（在自定义映射热更新后立即生效）
func (r *SLAServiceResolver) InvalidateCache() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.snap = nil
	r.generation++
	r.mu.Unlock()
}

var (
	staticExtensions = map[string]struct{}{
		".js": {}, ".mjs": {}, ".cjs": {}, ".css": {}, ".less": {}, ".scss": {},
		".png": {}, ".jpg": {}, ".jpeg": {}, ".gif": {}, ".svg": {}, ".ico": {}, ".webp": {}, ".avif": {},
		".woff": {}, ".woff2": {}, ".ttf": {}, ".eot": {}, ".otf": {},
		".map": {}, ".mp4": {}, ".webm": {}, ".mp3": {}, ".wav": {},
		".pdf": {}, ".zip": {}, ".gz": {}, ".tar": {}, ".rar": {},
		".html": {}, ".htm": {}, ".xml": {}, ".txt": {},
		".php": {}, ".asp": {}, ".aspx": {}, ".jsp": {}, ".cgi": {}, ".bak": {}, ".sql": {},
	}
	staticDirPrefixes = []string{
		"/static/", "/assets/", "/public/", "/_next/", "/dist/", "/favicon",
		"/wp-admin", "/wp-content", "/wp-includes", "/phpmyadmin", "/cgi-bin", "/boaform",
	}
	genericAPISegments = map[string]struct{}{
		"api": {}, "rest": {}, "open": {}, "openapi": {}, "rpc": {}, "gw": {}, "gateway": {}, "bn": {},
		"mainapi": {},
		"v1":      {}, "v2": {}, "v3": {}, "v4": {}, "v5": {}, "v6": {},
	}
	validServiceSegmentRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{1,63}$`)
)

// IsStaticOrNoisePath 判断 URL 路径是否为静态资源或外部扫描器探测路径（此类路径不计入微服务级 SLA）
func IsStaticOrNoisePath(rawPath string) bool {
	clean := stripQueryPart(rawPath)
	if clean == "" || clean == "/" {
		return true
	}
	lower := strings.ToLower(clean)
	for _, pref := range staticDirPrefixes {
		if lower == strings.TrimRight(pref, "/") || strings.HasPrefix(lower, pref) {
			return true
		}
	}
	// 排除隐藏文件探测（如 /.env、/.git/config）
	for _, seg := range strings.Split(lower, "/") {
		if strings.HasPrefix(seg, ".") && len(seg) > 1 {
			return true
		}
	}
	ext := path.Ext(lower)
	if ext != "" {
		if _, isStatic := staticExtensions[ext]; isStatic {
			return true
		}
	}
	return false
}

// ResolvePaths 批量将一批路径归属到微服务，返回 map[path]ServiceAttribution（已排除静态资源与 WebSocket）
func (r *SLAServiceResolver) ResolvePaths(ctx context.Context, paths []string) map[string]ServiceAttribution {
	result := make(map[string]ServiceAttribution, len(paths))
	if len(paths) == 0 {
		return result
	}
	settings := r.settingsGetter()
	snap := r.getOrRefreshSnapshot(ctx, settings)

	customRules := make([]config.ServiceRouteMappingConfig, len(settings.ServiceMappings))
	copy(customRules, settings.ServiceMappings)
	sort.Slice(customRules, func(i, j int) bool {
		return len(customRules[i].PathPrefix) > len(customRules[j].PathPrefix)
	})

	for _, p := range paths {
		if settings.IsPathExcluded(p) {
			continue
		}
		if attr, ok := r.resolveOne(p, customRules, snap); ok {
			result[p] = attr
		}
	}
	return result
}

// ResolvePath 解析单条请求路径所属微服务
func (r *SLAServiceResolver) ResolvePath(ctx context.Context, reqPath string) (ServiceAttribution, bool) {
	m := r.ResolvePaths(ctx, []string{reqPath})
	attr, ok := m[reqPath]
	return attr, ok
}

// ResolveDeployment 获取某微服务对应的 K8s Deployment 定位信息
func (r *SLAServiceResolver) ResolveDeployment(ctx context.Context, serviceName string) (ResolvedDeployment, bool) {
	if r == nil || strings.TrimSpace(serviceName) == "" {
		return ResolvedDeployment{}, false
	}
	settings := r.settingsGetter()
	snap := r.getOrRefreshSnapshot(ctx, settings)
	if snap == nil {
		return ResolvedDeployment{}, false
	}
	dep, ok := snap.deployments[serviceName]
	return dep, ok
}

func (r *SLAServiceResolver) resolveOne(reqPath string, customRules []config.ServiceRouteMappingConfig, snap *resolverSnapshot) (ServiceAttribution, bool) {
	clean := stripQueryPart(reqPath)
	if clean == "" || !strings.HasPrefix(clean, "/") {
		return ServiceAttribution{}, false
	}

	// 1. 自定义前缀映射（最高优先级，即使路径带特殊后缀也允许显式覆盖）
	for _, m := range customRules {
		if matchURLPathPrefix(clean, m.PathPrefix) {
			attr := ServiceAttribution{
				Service:    m.Service,
				Source:     "custom",
				Deployment: m.Deployment,
			}
			if snap != nil {
				if dep, ok := snap.deployments[m.Service]; ok {
					if attr.Deployment == "" {
						attr.Deployment = dep.Deployment
					}
					attr.Namespace = dep.Namespace
				}
			}
			return attr, true
		}
	}

	// 排除静态资源与扫描器探测噪声
	if IsStaticOrNoisePath(clean) {
		return ServiceAttribution{}, false
	}

	// 2. 自动发现的 Spring Cloud Gateway / Nacos 网关路由表
	if snap != nil && len(snap.gatewayRoutes) > 0 {
		for _, gr := range snap.gatewayRoutes {
			if matchURLPathPrefix(clean, gr.PathPrefix) {
				attr := ServiceAttribution{
					Service: gr.Service,
					Source:  "gateway",
				}
				if dep, ok := snap.deployments[gr.Service]; ok {
					attr.Deployment = dep.Deployment
					attr.Namespace = dep.Namespace
				}
				return attr, true
			}
		}
	}

	// 提取除去通用版本前缀（/api/v1 等）后的业务路径段
	bizSegs := extractBusinessSegments(clean)
	if len(bizSegs) == 0 {
		return ServiceAttribution{}, false
	}

	// 3. Nacos 已注册微服务名精准/词根匹配
	if snap != nil && len(snap.nacosTokenIndex) > 0 {
		if len(bizSegs) >= 2 {
			twoSeg := strings.ToLower(bizSegs[0] + "-" + bizSegs[1])
			if svc, ok := snap.nacosTokenIndex[twoSeg]; ok {
				attr := ServiceAttribution{Service: svc, Source: "nacos"}
				if dep, ok := snap.deployments[svc]; ok {
					attr.Deployment = dep.Deployment
					attr.Namespace = dep.Namespace
				}
				return attr, true
			}
		}
		firstSeg := strings.ToLower(bizSegs[0])
		if svc, ok := snap.nacosTokenIndex[firstSeg]; ok {
			attr := ServiceAttribution{Service: svc, Source: "nacos"}
			if dep, ok := snap.deployments[svc]; ok {
				attr.Deployment = dep.Deployment
				attr.Namespace = dep.Namespace
			}
			return attr, true
		}
	}

	// 4. URL 业务前缀兜底（要求合法标识符，避免把纯数字 ID 当成微服务）
	candidate := bizSegs[0]
	if !validServiceSegmentRe.MatchString(candidate) {
		return ServiceAttribution{}, false
	}
	svc := strings.ToLower(candidate)
	attr := ServiceAttribution{Service: svc, Source: "prefix"}
	if snap != nil {
		if dep, ok := snap.deployments[svc]; ok {
			attr.Deployment = dep.Deployment
			attr.Namespace = dep.Namespace
		}
	}
	return attr, true
}

func extractBusinessSegments(cleanPath string) []string {
	rawSegs := strings.Split(strings.Trim(cleanPath, "/"), "/")
	out := make([]string, 0, len(rawSegs))
	skippingLeadingGeneric := true
	for _, seg := range rawSegs {
		s := strings.TrimSpace(seg)
		if s == "" {
			continue
		}
		if skippingLeadingGeneric {
			if _, isGeneric := genericAPISegments[strings.ToLower(s)]; isGeneric {
				continue
			}
			skippingLeadingGeneric = false
		}
		out = append(out, s)
	}
	return out
}

func matchURLPathPrefix(reqPath, prefix string) bool {
	if prefix == "" {
		return false
	}
	if prefix == "/" {
		return strings.HasPrefix(reqPath, "/")
	}
	cleanPref := strings.TrimRight(prefix, "/")
	if reqPath == cleanPref {
		return true
	}
	return strings.HasPrefix(reqPath, cleanPref+"/")
}

func (r *SLAServiceResolver) buildSnapshot(ctx context.Context, settings MonitorSLASettings) *resolverSnapshot {
	snap := &resolverSnapshot{
		fetchedAt:       time.Now(),
		builtAt:         time.Now(),
		nacosTokenIndex: make(map[string]string),
		serviceToIPs:    make(map[string][]string),
		deployments:     make(map[string]ResolvedDeployment),
	}

	resolveCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	// 1. 拉取 Nacos 服务列表、实例 IP 与网关路由配置
	if r.nacosProvider != nil {
		cli, err := r.nacosProvider(resolveCtx)
		snap.degraded = err != nil || cli == nil
		if !snap.degraded {
			svcs, err := cli.ListServices(resolveCtx)
			snap.degraded = err != nil
			if err == nil {
				snap.nacosServices = svcs
				snap.nacosTokenIndex = buildNacosServiceTokenIndex(svcs)

				var (
					mu  sync.Mutex
					wg  sync.WaitGroup
					sem = make(chan struct{}, 8)
				)
				for _, svc := range svcs {
					wg.Add(1)
					go func(serviceName string) {
						defer wg.Done()
						select {
						case sem <- struct{}{}:
							defer func() { <-sem }()
						case <-resolveCtx.Done():
							return
						}
						insts, err := cli.ListInstances(resolveCtx, serviceName)
						if err != nil {
							mu.Lock()
							snap.degraded = true
							mu.Unlock()
							return
						}
						var ips []string
						for _, inst := range insts {
							if inst.Healthy && inst.Enabled && inst.IP != "" {
								ips = append(ips, inst.IP)
							}
						}
						if len(ips) > 0 {
							mu.Lock()
							snap.serviceToIPs[serviceName] = ips
							mu.Unlock()
						}
					}(svc)
				}
				wg.Wait()
			}

			// 从 Nacos 配置中心搜索网关路由（*gateway* 与 *route*）
			var routes []GatewayRouteRule
			for _, pattern := range []string{"*gateway*", "*route*"} {
				items, err := cli.SearchConfigs(resolveCtx, pattern)
				if err != nil {
					snap.degraded = true
					continue
				}
				for _, item := range items {
					routes = append(routes, ParseGatewayRoutes(item.Content)...)
				}
			}
			// 若 Nacos 配置中心未存放动态路由，尝试向网关实例 Actuator 拉取只读 /actuator/gateway/routes
			if len(routes) == 0 && r.gatewayHTTPClient != nil {
				for svc, ips := range snap.serviceToIPs {
					if strings.Contains(strings.ToLower(svc), "gateway") && len(ips) > 0 {
						if actRoutes := r.fetchActuatorGatewayRoutes(resolveCtx, ips[0]); len(actRoutes) > 0 {
							routes = append(routes, actRoutes...)
							break
						}
					}
				}
			}
			snap.gatewayRoutes = deduplicateAndSortGatewayRoutes(routes)
		}
	}

	// 2. 结合 K8s Pod IP / OwnerReferences / Deployment 名称建立 service -> Deployment 反查表
	if r.k8sClientProvider != nil {
		if k8sCli, err := r.k8sClientProvider(); err == nil && k8sCli != nil {
			populateServiceDeployments(resolveCtx, k8sCli, settings.ServiceMappings, snap)
		} else {
			snap.degraded = true
		}
	}

	// 即使无 K8s client，也保留自定义映射中的显式 Deployment
	for _, m := range settings.ServiceMappings {
		if m.Service != "" && m.Deployment != "" {
			if _, exists := snap.deployments[m.Service]; !exists {
				snap.deployments[m.Service] = ResolvedDeployment{
					Namespace:  config.AppNamespace(),
					Deployment: m.Deployment,
					Kind:       "Deployment",
					Source:     "custom",
				}
			}
		}
	}

	if resolveCtx.Err() != nil {
		snap.degraded = true
	}
	return snap
}

func (r *SLAServiceResolver) fetchActuatorGatewayRoutes(ctx context.Context, ip string) []GatewayRouteRule {
	reqURL := fmt.Sprintf("http://%s:8080/actuator/gateway/routes", ip)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil
	}
	resp, err := r.gatewayHTTPClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil
	}
	return ParseGatewayRoutes(string(body))
}

func populateServiceDeployments(
	ctx context.Context,
	k8sCli kubernetes.Interface,
	customMappings []config.ServiceRouteMappingConfig,
	snap *resolverSnapshot,
) {
	// 收集集群内业务 Pod 的 IP -> 工作负载归属（优先反查 ReplicaSet 所属 Deployment）
	rsToDeploy := make(map[string]string) // namespace/rsName -> deployName
	if rsItems, err := ListReplicaSetsPreferLister(ctx, "", k8sCli, ""); err == nil {
		for _, rs := range rsItems {
			for _, owner := range rs.OwnerReferences {
				if owner.Kind == "Deployment" && owner.Name != "" {
					rsToDeploy[rs.Namespace+"/"+rs.Name] = owner.Name
					break
				}
			}
		}
	} else {
		snap.degraded = true
	}

	type podOwnerInfo struct {
		namespace string
		workload  string
		kind      string
	}
	ipToOwner := make(map[string]podOwnerInfo)
	if podItems, err := listPodsSlicePreferLister(ctx, "", k8sCli, ""); err == nil {
		for i := range podItems {
			pod := podItems[i]
			if isKubeaSelfWorkload(podAppName(&pod), pod.Labels) {
				continue
			}
			ip := strings.TrimSpace(pod.Status.PodIP)
			if ip == "" || pod.Spec.HostNetwork {
				continue
			}
			var workload, kind string
			for _, owner := range pod.OwnerReferences {
				switch owner.Kind {
				case "ReplicaSet":
					if dep := rsToDeploy[pod.Namespace+"/"+owner.Name]; dep != "" {
						workload = dep
						kind = "Deployment"
					} else if idx := strings.LastIndex(owner.Name, "-"); idx > 0 {
						workload = owner.Name[:idx]
						kind = "Deployment"
					}
				case "StatefulSet":
					workload = owner.Name
					kind = "StatefulSet"
				}
				if workload != "" {
					break
				}
			}
			if workload == "" && pod.Labels["app"] != "" {
				workload = pod.Labels["app"]
				kind = "Deployment"
			}
			if workload != "" {
				ipToOwner[ip] = podOwnerInfo{
					namespace: pod.Namespace,
					workload:  workload,
					kind:      kind,
				}
			}
		}
	} else {
		snap.degraded = true
	}

	// 建立现有 Deployment 名称索引作为无 Nacos 时的名称兜底
	deployByName := make(map[string]ResolvedDeployment)
	if depItems, err := listDeploymentsSlicePreferLister(ctx, "", k8sCli, ""); err == nil {
		for _, d := range depItems {
			if isKubeaSelfWorkload(d.Name, d.Labels, d.Spec.Template.Labels) {
				continue
			}
			key := strings.ToLower(d.Name)
			existing, exists := deployByName[key]
			// 同名时优先选默认业务命名空间
			if !exists || d.Namespace == config.AppNamespace() || existing.Namespace == "" {
				deployByName[key] = ResolvedDeployment{
					Namespace:  d.Namespace,
					Deployment: d.Name,
					Kind:       "Deployment",
					Source:     "k8s_name",
				}
			}
			if appLbl := strings.ToLower(strings.TrimSpace(d.Labels["app"])); appLbl != "" && appLbl != key {
				if _, ok := deployByName[appLbl]; !ok || d.Namespace == config.AppNamespace() {
					deployByName[appLbl] = ResolvedDeployment{
						Namespace:  d.Namespace,
						Deployment: d.Name,
						Kind:       "Deployment",
						Source:     "k8s_name",
					}
				}
			}
		}
	} else {
		snap.degraded = true
	}

	// 1. Nacos 实例 IP -> Pod -> Deployment 精准映射（支持 1 Pod 多 Nacos Service）
	for svc, ips := range snap.serviceToIPs {
		for _, ip := range ips {
			if owner, ok := ipToOwner[ip]; ok {
				snap.deployments[svc] = ResolvedDeployment{
					Namespace:  owner.namespace,
					Deployment: owner.workload,
					Kind:       owner.kind,
					PodIPs:     ips,
					Source:     "nacos_ip",
				}
				break
			}
		}
	}

	// 2. 为已知网关/Nacos 服务补齐 K8s 同名 Deployment 兜底
	candidates := make(map[string]struct{})
	for _, svc := range snap.nacosServices {
		candidates[svc] = struct{}{}
	}
	for _, gr := range snap.gatewayRoutes {
		candidates[gr.Service] = struct{}{}
	}
	for depKey, depInfo := range deployByName {
		if _, exists := snap.deployments[depInfo.Deployment]; !exists {
			snap.deployments[depInfo.Deployment] = depInfo
		}
		if _, exists := snap.deployments[depKey]; !exists {
			snap.deployments[depKey] = depInfo
		}
	}
	for svc := range candidates {
		if _, exists := snap.deployments[svc]; exists {
			continue
		}
		lower := strings.ToLower(svc)
		if dep, ok := deployByName[lower]; ok {
			snap.deployments[svc] = dep
		}
	}

	// 3. 自定义映射显式指定了 Deployment 时最高优先
	for _, m := range customMappings {
		if m.Service == "" || m.Deployment == "" {
			continue
		}
		ns := config.AppNamespace()
		if dep, ok := deployByName[strings.ToLower(m.Deployment)]; ok {
			ns = dep.Namespace
		}
		snap.deployments[m.Service] = ResolvedDeployment{
			Namespace:  ns,
			Deployment: m.Deployment,
			Kind:       "Deployment",
			Source:     "custom",
		}
	}
}

func buildNacosServiceTokenIndex(services []string) map[string]string {
	exact := make(map[string]string, len(services))
	aliasCandidates := make(map[string][]string)

	addAlias := func(alias, svc string) {
		a := strings.ToLower(strings.TrimSpace(alias))
		if a == "" || len(a) < 2 {
			return
		}
		if _, isGeneric := genericAPISegments[a]; isGeneric || a == "gateway" || a == "common" || a == "system" {
			return
		}
		for _, existing := range aliasCandidates[a] {
			if existing == svc {
				return
			}
		}
		aliasCandidates[a] = append(aliasCandidates[a], svc)
	}

	for _, raw := range services {
		svc := strings.TrimSpace(raw)
		if svc == "" {
			continue
		}
		lower := strings.ToLower(svc)
		if strings.Contains(lower, "gateway") || lower == "kubea" || strings.HasPrefix(lower, "kubea-") {
			continue
		}
		exact[lower] = svc

		trimmed := lower
		for _, suf := range []string{"-service", "-svc", "-server", "-backend", "-api"} {
			if strings.HasSuffix(trimmed, suf) && len(trimmed) > len(suf) {
				trimmed = strings.TrimSuffix(trimmed, suf)
				addAlias(trimmed, svc)
			}
		}
		for _, pref := range serviceNamePrefixes() {
			if strings.HasPrefix(trimmed, pref) && len(trimmed) > len(pref) {
				addAlias(strings.TrimPrefix(trimmed, pref), svc)
			}
		}
	}

	// 仅保留无歧义的别名，杜绝多服务同尾词误匹配
	for alias, owners := range aliasCandidates {
		if _, hasExact := exact[alias]; !hasExact && len(owners) == 1 {
			exact[alias] = owners[0]
		}
	}
	return exact
}

// ParseGatewayRoutes 解析 Spring Cloud Gateway 配置文本（兼容 YAML、Nacos 动态路由 JSON、Actuator /gateway/routes JSON）
func ParseGatewayRoutes(content string) []GatewayRouteRule {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return nil
	}

	var rules []GatewayRouteRule
	if strings.HasPrefix(trimmed, "[") {
		rules = append(rules, parseJSONGatewayRoutes(trimmed)...)
	} else {
		rules = append(rules, parseYAMLGatewayRoutes(trimmed)...)
	}
	return deduplicateAndSortGatewayRoutes(rules)
}

func parseJSONGatewayRoutes(raw string) []GatewayRouteRule {
	var items []map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil
	}
	var out []GatewayRouteRule
	for _, item := range items {
		uri, _ := item["uri"].(string)
		svc, ok := extractLBService(uri)
		if !ok {
			continue
		}
		routeID, _ := item["id"].(string)
		if routeID == "" {
			routeID, _ = item["route_id"].(string)
		}
		// 格式 B: Nacos JSON predicates 数组
		if preds, ok := item["predicates"]; ok {
			for _, p := range extractPathPrefixesFromPredicates(preds) {
				out = append(out, GatewayRouteRule{PathPrefix: p, Service: svc, RouteID: routeID})
			}
		}
		// 格式 C: Actuator predicate 字符串，如 "Paths: [/auth/**, /oauth/**], match trailing slash: true"
		if predStr, ok := item["predicate"].(string); ok && predStr != "" {
			for _, p := range extractPathPrefixesFromActuatorString(predStr) {
				out = append(out, GatewayRouteRule{PathPrefix: p, Service: svc, RouteID: routeID})
			}
		}
	}
	return out
}

func parseYAMLGatewayRoutes(raw string) []GatewayRouteRule {
	var root map[interface{}]interface{}
	if err := yaml.Unmarshal([]byte(raw), &root); err != nil || len(root) == 0 {
		return nil
	}

	var routeNodes []interface{}
	// 嵌套结构 spring -> cloud -> gateway -> routes
	if sp, ok := lookupYAMLMap(root, "spring"); ok {
		if cl, ok := lookupYAMLMap(sp, "cloud"); ok {
			if gw, ok := lookupYAMLMap(cl, "gateway"); ok {
				if rList, ok := gw["routes"].([]interface{}); ok {
					routeNodes = append(routeNodes, rList...)
				}
			}
		}
	}
	// 顶层 routes 兜底
	if rList, ok := root["routes"].([]interface{}); ok {
		routeNodes = append(routeNodes, rList...)
	}

	var out []GatewayRouteRule
	for _, node := range routeNodes {
		m, ok := node.(map[interface{}]interface{})
		if !ok {
			continue
		}
		uri := fmt.Sprint(m["uri"])
		svc, ok := extractLBService(uri)
		if !ok {
			continue
		}
		routeID := ""
		if m["id"] != nil {
			routeID = fmt.Sprint(m["id"])
		}
		for _, p := range extractPathPrefixesFromPredicates(m["predicates"]) {
			out = append(out, GatewayRouteRule{PathPrefix: p, Service: svc, RouteID: routeID})
		}
	}
	return out
}

func lookupYAMLMap(m map[interface{}]interface{}, key string) (map[interface{}]interface{}, bool) {
	v, ok := m[key]
	if !ok {
		return nil, false
	}
	sub, ok := v.(map[interface{}]interface{})
	return sub, ok
}

func extractLBService(uri string) (string, bool) {
	u := strings.TrimSpace(uri)
	lower := strings.ToLower(u)
	// 明确忽略 lb:ws:// 与 ws:// / wss:// WebSocket 路由
	if strings.HasPrefix(lower, "lb:ws://") || strings.HasPrefix(lower, "lb:wss://") ||
		strings.HasPrefix(lower, "ws://") || strings.HasPrefix(lower, "wss://") {
		return "", false
	}
	for _, scheme := range []string{"lb://", "lb:http://", "lb:https://"} {
		if strings.HasPrefix(lower, scheme) {
			svc := strings.TrimSpace(u[len(scheme):])
			if idx := strings.IndexByte(svc, '/'); idx >= 0 {
				svc = svc[:idx]
			}
			if svc != "" {
				return svc, true
			}
		}
	}
	return "", false
}

func extractPathPrefixesFromPredicates(preds interface{}) []string {
	list, ok := preds.([]interface{})
	if !ok {
		return nil
	}
	var out []string
	for _, item := range list {
		switch v := item.(type) {
		case string:
			// Shortcut: "Path=/api/auth/**,/oauth/**"
			trimmed := strings.TrimSpace(v)
			if strings.HasPrefix(strings.ToLower(trimmed), "path=") {
				rawPatterns := trimmed[len("path="):]
				for _, part := range strings.Split(rawPatterns, ",") {
					if pref := normalizeGatewayPathPattern(part); pref != "" {
						out = append(out, pref)
					}
				}
			}
		case map[string]interface{}:
			name, _ := v["name"].(string)
			if !strings.EqualFold(strings.TrimSpace(name), "Path") {
				continue
			}
			if args, ok := v["args"].(map[string]interface{}); ok {
				for _, argVal := range args {
					for _, part := range strings.Split(fmt.Sprint(argVal), ",") {
						if pref := normalizeGatewayPathPattern(part); pref != "" {
							out = append(out, pref)
						}
					}
				}
			}
		case map[interface{}]interface{}:
			name := fmt.Sprint(v["name"])
			if !strings.EqualFold(strings.TrimSpace(name), "Path") {
				continue
			}
			if args, ok := v["args"].(map[interface{}]interface{}); ok {
				for _, argVal := range args {
					for _, part := range strings.Split(fmt.Sprint(argVal), ",") {
						if pref := normalizeGatewayPathPattern(part); pref != "" {
							out = append(out, pref)
						}
					}
				}
			}
		}
	}
	return out
}

var actuatorPathsRe = regexp.MustCompile(`Paths:\s*\[([^\]]+)\]`)

func extractPathPrefixesFromActuatorString(pred string) []string {
	m := actuatorPathsRe.FindStringSubmatch(pred)
	if len(m) < 2 {
		return nil
	}
	var out []string
	for _, part := range strings.Split(m[1], ",") {
		if pref := normalizeGatewayPathPattern(part); pref != "" {
			out = append(out, pref)
		}
	}
	return out
}

func normalizeGatewayPathPattern(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" || !strings.HasPrefix(p, "/") {
		return ""
	}
	// 截断通配符 /**、/* 或路径变量 /{id} 之前的前缀段
	for _, marker := range []string{"/**", "/*", "/{", "*"} {
		if idx := strings.Index(p, marker); idx >= 0 {
			p = p[:idx]
		}
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	if p == "" || p == "/" {
		return ""
	}
	// 若截断后仅剩 /api、/api/v1、/gw 等纯通用网关前缀（如 /api/{version}/order/** 被截断为 /api），
	// 严禁作为单一服务的路由前缀，以免吞噬整个集群 /api/* 的其他微服务流量；交由后续 Nacos/业务词根层精准归属。
	if len(extractBusinessSegments(p)) == 0 {
		return ""
	}
	return p
}

func deduplicateAndSortGatewayRoutes(routes []GatewayRouteRule) []GatewayRouteRule {
	if len(routes) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(routes))
	out := make([]GatewayRouteRule, 0, len(routes))
	for _, r := range routes {
		if r.PathPrefix == "" || r.Service == "" {
			continue
		}
		key := r.PathPrefix + "->" + r.Service
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].PathPrefix) != len(out[j].PathPrefix) {
			return len(out[i].PathPrefix) > len(out[j].PathPrefix)
		}
		return out[i].PathPrefix < out[j].PathPrefix
	})
	return out
}


// serviceNamePrefixes 返回做服务别名时可省略的公共前缀，由 KUBEA_SERVICE_NAME_PREFIXES（逗号分隔）配置。
func serviceNamePrefixes() []string {
	var out []string
	for _, p := range strings.Split(os.Getenv("KUBEA_SERVICE_NAME_PREFIXES"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
