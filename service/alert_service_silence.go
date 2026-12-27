package service

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
)

const (
	// ServiceSilenceScopeSLAInterface 接口级 Nginx SLA 告警板块（匹配 annotations["service"]）。
	ServiceSilenceScopeSLAInterface = "sla_interface"
	// ServiceSilenceScopeSLAService 服务级 Nginx SLA 告警板块（匹配 service == instance）。
	ServiceSilenceScopeSLAService = "sla_service"
	// ServiceSilenceScopeAppMetrics 应用指标告警板块（匹配 labels["application"]）。
	ServiceSilenceScopeAppMetrics = "app_metrics"
	// ServiceSilenceScopeWorkload 工作负载告警板块（匹配 namespace + deployment/pod）。
	ServiceSilenceScopeWorkload = "workload"
)

const (
	// serviceMatcherName 旧格式：不带 scopes，集群严格相等，仅覆盖服务级 SLA、应用指标与工作负载。
	serviceMatcherName = "@service"
	// serviceMatcherV2Name 按 scopes 选择板块。不识别该名称的副本把它当普通标签匹配器，结果是不静默。
	serviceMatcherV2Name = "@service_v2"
)

var allServiceSilenceScopes = []string{
	ServiceSilenceScopeSLAInterface,
	ServiceSilenceScopeSLAService,
	ServiceSilenceScopeAppMetrics,
	ServiceSilenceScopeWorkload,
}

var (
	deploymentPodSuffix   = regexp.MustCompile(`^-[a-z0-9]{8,10}-[a-z0-9]{5}$`)
	deploymentPodSuffixRe = regexp.MustCompile(`^(.+)-[a-z0-9]{8,10}-[a-z0-9]{5}$`)

	listResolvedServicesForTargets = func(ctx context.Context) ([]string, map[string]ResolvedDeployment) {
		return GlobalSLAServiceResolver().ListResolvedServices(ctx)
	}
)

// 服务范围与 cluster 一起存入原有 matchers，沿用静默 ID、时间窗及 HA 失效通知。
// 仅静默解释 @service 与 @service_v2，普通标签和抑制规则继续使用原有的 AND 语义。
type silenceServiceTarget struct {
	Application       string    `json:"application"`
	Namespace         string    `json:"namespace"`
	Deployment        string    `json:"deployment"`
	Scopes            *[]string `json:"scopes,omitempty"`
	cluster           string
	legacy            bool
	allowSLAInterface bool
	allowSLAService   bool
	allowAppMetrics   bool
	allowWorkload     bool
}

func (t *silenceServiceTarget) matches(labels, annotations map[string]string) bool {
	if t.legacy {
		if labels["cluster"] != t.cluster {
			return false
		}
	} else if !SameRBACCluster(labels["cluster"], t.cluster) {
		return false
	}
	ns := labels["namespace"]
	if ns != "" && t.Namespace != "" && ns != t.Namespace {
		return false
	}
	// 接口级 SLA 告警的动态归属服务存于 annotations["service"]，以保持 alertKey 指纹稳定。
	if t.allowSLAInterface &&
		labels["alert_type"] == "nginx_performance" &&
		labels["level"] == "interface" &&
		t.Application != "" &&
		strings.TrimSpace(annotations["service"]) == t.Application {
		return true
	}
	// buildServiceSLAAlert 将服务名同时写入两个标签，接口告警的 instance 则是域名。
	if t.allowSLAService &&
		t.Application != "" &&
		labels["service"] == t.Application &&
		labels["instance"] == t.Application {
		return true
	}
	// 聚合后的 JVM 告警通常只保留 application。
	if t.allowAppMetrics &&
		t.Application != "" &&
		labels["application"] == t.Application {
		return true
	}
	if t.allowWorkload && ns != "" && t.Namespace != "" && ns == t.Namespace && t.Deployment != "" {
		if deployment := labels["deployment"]; deployment != "" {
			return deployment == t.Deployment
		}
		suffix, ok := strings.CutPrefix(labels["pod"], t.Deployment)
		return ok && deploymentPodSuffix.MatchString(suffix)
	}
	return false
}

// InitMatchers 在预览、写入和恢复静默时统一校验并编译，避免逐条告警解析 JSON。
func (s *Silence) InitMatchers() error {
	s.target = nil
	if len(s.Matchers) == 0 {
		return errors.New("静默至少需要一个匹配器")
	}
	var scope, cluster *LabelMatcher
	for _, m := range s.Matchers {
		if m == nil {
			return errors.New("匹配器不能为空")
		}
		if err := m.Init(); err != nil {
			return err
		}
		switch m.Name {
		case serviceMatcherName, serviceMatcherV2Name:
			scope = m
		case "cluster":
			cluster = m
		}
	}
	if scope == nil {
		return nil
	}
	if len(s.Matchers) != 2 || cluster == nil || cluster.IsRegex || !cluster.IsEqual ||
		scope.IsRegex || !scope.IsEqual || cluster.Value != strings.TrimSpace(cluster.Value) || cluster.Value == "*" {
		return errors.New("服务静默仅允许 " + scope.Name + " 与 cluster 两个精确匹配条件")
	}
	var t silenceServiceTarget
	if json.Unmarshal([]byte(scope.Value), &t) != nil {
		return errors.New("服务静默需要有效的关联信息")
	}
	t.legacy = scope.Name == serviceMatcherName
	if t.legacy {
		if t.Scopes != nil {
			return errors.New("@service 不支持 scopes，请改用 @service_v2 选择静默板块")
		}
		t.allowSLAService = true
		t.allowAppMetrics = true
		t.allowWorkload = true
	} else {
		if t.Scopes == nil || len(*t.Scopes) == 0 {
			return errors.New("服务静默至少需要选择一个静默板块")
		}
		seen := make(map[string]struct{}, len(*t.Scopes))
		for _, sc := range *t.Scopes {
			if _, dup := seen[sc]; dup {
				return errors.New("服务静默板块不能重复: " + sc)
			}
			seen[sc] = struct{}{}
			switch sc {
			case ServiceSilenceScopeSLAInterface:
				t.allowSLAInterface = true
			case ServiceSilenceScopeSLAService:
				t.allowSLAService = true
			case ServiceSilenceScopeAppMetrics:
				t.allowAppMetrics = true
			case ServiceSilenceScopeWorkload:
				t.allowWorkload = true
			default:
				return errors.New("未知的服务静默板块: " + sc)
			}
		}
	}

	needApp := t.allowSLAInterface || t.allowSLAService || t.allowAppMetrics
	needWorkload := t.allowWorkload
	if needApp {
		if t.Application == "" || t.Application != strings.TrimSpace(t.Application) {
			return errors.New("服务静默需要有效的关联信息和非空应用名")
		}
	} else if t.Application != strings.TrimSpace(t.Application) {
		return errors.New("应用名不能包含首尾空白")
	}
	if needWorkload || t.Namespace != "" {
		if len(validation.IsDNS1123Label(t.Namespace)) != 0 {
			return errors.New("命名空间无效，请使用小写字母、数字和连字符，并以字母或数字开头和结尾")
		}
	}
	if needWorkload || t.Deployment != "" {
		if len(validation.IsDNS1123Subdomain(t.Deployment)) != 0 {
			return errors.New("Deployment 名称无效，请使用小写字母、数字、连字符或点，并以字母或数字开头和结尾")
		}
	}
	t.cluster = cluster.Value
	s.target = &t
	return nil
}

// ServiceSilenceTargetOption 服务静默候选目标（聚合 K8s Deployment、Nacos 服务与当前活跃告警）。
type ServiceSilenceTargetOption struct {
	Application      string   `json:"application"`
	Namespace        string   `json:"namespace"`
	Deployment       string   `json:"deployment"`
	Sources          []string `json:"sources"`
	ActiveAlertCount int      `json:"active_alert_count"`
	ActiveScopes     []string `json:"active_scopes"`
}

func stripDeploymentPodSuffix(pod string) string {
	if m := deploymentPodSuffixRe.FindStringSubmatch(pod); len(m) == 2 {
		return m[1]
	}
	return ""
}

// ListServiceSilenceTargets 聚合指定集群下可供服务静默选择的候选目标列表。
// canViewWorkloads 限定 K8s 与 Nacos 来源可见的命名空间（nil 表示不限），活跃告警来源由调用方的 alert.read 覆盖。
func ListServiceSilenceTargets(ctx context.Context, cluster string, canViewWorkloads func(namespace string) bool) (string, []ServiceSilenceTargetOption) {
	if canViewWorkloads == nil {
		canViewWorkloads = func(string) bool { return true }
	}
	resolvedCluster := ResolveExplicitOrDefaultCluster(cluster)

	type targetAcc struct {
		application string
		namespace   string
		deployment  string
		sources     map[string]struct{}
		alertCount  int
		scopes      map[string]struct{}
	}

	items := make([]*targetAcc, 0)
	byDep := make(map[string]*targetAcc)
	byApp := make(map[string][]*targetAcc) // 同名应用按命名空间各占一项
	k8sDepExists := make(map[string]bool)

	addSource := func(acc *targetAcc, src string) {
		if acc.sources == nil {
			acc.sources = make(map[string]struct{})
		}
		acc.sources[src] = struct{}{}
	}
	addScope := func(acc *targetAcc, scope string) {
		if acc.scopes == nil {
			acc.scopes = make(map[string]struct{})
		}
		acc.scopes[scope] = struct{}{}
	}
	indexApp := func(acc *targetAcc) {
		if acc.application != "" && !slices.Contains(byApp[acc.application], acc) {
			byApp[acc.application] = append(byApp[acc.application], acc)
		}
	}
	// findApp 优先取同命名空间项，其次取尚未确定命名空间的项；ns 为空时取首个。
	findApp := func(app, ns string) *targetAcc {
		var unplaced *targetAcc
		for _, cand := range byApp[app] {
			if ns == "" || cand.namespace == ns {
				return cand
			}
			if cand.namespace == "" && unplaced == nil {
				unplaced = cand
			}
		}
		return unplaced
	}
	newAcc := func(app, ns, dep, src string) *targetAcc {
		acc := &targetAcc{
			application: app,
			namespace:   ns,
			deployment:  dep,
			sources:     make(map[string]struct{}),
			scopes:      make(map[string]struct{}),
		}
		if src != "" {
			acc.sources[src] = struct{}{}
		}
		items = append(items, acc)
		indexApp(acc)
		if ns != "" && dep != "" {
			key := ns + "/" + dep
			if _, exists := byDep[key]; !exists {
				byDep[key] = acc
			}
		}
		return acc
	}

	// 1. K8s Deployments（跳过 KubeZhiwei 自身组件；仅查询精确匹配或默认集群的已注册客户端，避免 K8s.GetClient 静默回退泄漏默认集群工作负载）
	var k8sCli *kubernetes.Clientset
	if resolvedCluster != "" {
		k8sCli = K8s.ClientMap[resolvedCluster]
	}
	if k8sCli == nil && SameRBACCluster(cluster, "") {
		if cli, err := K8s.GetClient(cluster); err == nil {
			k8sCli = cli
		}
	}
	if k8sCli != nil {
		if deps, err := listDeploymentsSlicePreferLister(ctx, resolvedCluster, k8sCli, ""); err == nil {
			for _, d := range deps {
				if !canViewWorkloads(d.Namespace) || isKubeaSelfWorkload(d.Name, d.Labels, d.Spec.Template.Labels) {
					continue
				}
				key := d.Namespace + "/" + d.Name
				k8sDepExists[key] = true
				if acc, exists := byDep[key]; exists {
					addSource(acc, "k8s")
					continue
				}
				newAcc("", d.Namespace, d.Name, "k8s")
			}
		}
	}

	// 2. Nacos 服务与 Deployment 映射（仅默认集群；2s 超时保护防止阻塞弹窗）
	if SameRBACCluster(cluster, "") && listResolvedServicesForTargets != nil {
		nacosCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		nacosServices, resolvedDeps := listResolvedServicesForTargets(nacosCtx)
		cancel()
		for _, rawApp := range nacosServices {
			app := strings.TrimSpace(rawApp)
			if app == "" || isKubeaSelfWorkload(app) {
				continue
			}
			dep, hasDep := resolvedDeps[app]
			visibleNS := dep.Namespace
			if visibleNS == "" {
				visibleNS, _ = nacosConfigMapRef()
			}
			if !canViewWorkloads(visibleNS) {
				continue
			}
			if hasDep && dep.Namespace != "" && dep.Deployment != "" && !isKubeaSelfWorkload(dep.Deployment) {
				depKey := dep.Namespace + "/" + dep.Deployment
				if existing := byDep[depKey]; existing != nil {
					if existing.application == "" || existing.application == app {
						existing.application = app
						addSource(existing, "nacos")
						indexApp(existing)
						continue
					}
				}
				if existing := findApp(app, ""); existing != nil {
					if existing.namespace == "" && existing.deployment == "" {
						existing.namespace = dep.Namespace
						existing.deployment = dep.Deployment
						if _, exists := byDep[depKey]; !exists {
							byDep[depKey] = existing
						}
					}
					addSource(existing, "nacos")
					if k8sDepExists[depKey] {
						addSource(existing, "k8s")
					}
					continue
				}
				acc := newAcc(app, dep.Namespace, dep.Deployment, "nacos")
				if k8sDepExists[depKey] {
					addSource(acc, "k8s")
				}
				continue
			}
			if existing := findApp(app, ""); existing != nil {
				addSource(existing, "nacos")
				continue
			}
			newAcc(app, "", "", "nacos")
		}
	}

	// 3. 活跃告警统计与仅告警可见服务补齐
	if AlertPipe != nil {
		for _, act := range AlertPipe.ActiveAlerts() {
			if !SameRBACCluster(ResolveAlertCluster(act.Labels), resolvedCluster) {
				continue
			}
			ns := strings.TrimSpace(act.Labels["namespace"])
			dep := strings.TrimSpace(act.Labels["deployment"])
			if dep == "" && ns != "" {
				dep = stripDeploymentPodSuffix(strings.TrimSpace(act.Labels["pod"]))
			}
			isSLAInterface := act.Labels["alert_type"] == "nginx_performance" &&
				act.Labels["level"] == "interface" &&
				strings.TrimSpace(act.Annotations["service"]) != ""
			isSLAService := act.Labels["service"] != "" && act.Labels["instance"] == act.Labels["service"]
			isAppMetrics := act.Labels["application"] != ""
			isWorkload := ns != "" && dep != ""

			if !isSLAInterface && !isSLAService && !isAppMetrics && !isWorkload {
				continue
			}

			app := strings.TrimSpace(act.Labels["application"])
			if app == "" && isSLAService {
				app = strings.TrimSpace(act.Labels["service"])
			}
			if app == "" && isSLAInterface {
				app = strings.TrimSpace(act.Annotations["service"])
			}

			var target *targetAcc
			// 带工作负载的告警先按 namespace/deployment 归属，同名应用的其他 Deployment 不得吸收它。
			if ns != "" && dep != "" {
				if cand := byDep[ns+"/"+dep]; cand != nil && (app == "" || cand.application == "" || cand.application == app) {
					target = cand
				}
			}
			if target == nil && app != "" {
				if cand := findApp(app, ns); cand != nil && (dep == "" || cand.deployment == "" || cand.deployment == dep) {
					target = cand
				}
			}
			if target == nil && app != "" && ns == "" {
				var matched *targetAcc
				ambiguous := false
				for _, cand := range items {
					if cand.deployment == app {
						if matched != nil {
							ambiguous = true
							break
						}
						matched = cand
					}
				}
				if matched != nil && !ambiguous && (matched.application == "" || matched.application == app) {
					target = matched
				}
			}
			if target == nil {
				target = newAcc(app, ns, dep, "active_alert")
			} else {
				if target.application == "" && app != "" {
					target.application = app
					indexApp(target)
				}
				if target.namespace == "" && ns != "" {
					target.namespace = ns
				}
				if target.deployment == "" && dep != "" {
					target.deployment = dep
				}
				if target.namespace != "" && target.deployment != "" {
					depKey := target.namespace + "/" + target.deployment
					if _, exists := byDep[depKey]; !exists {
						byDep[depKey] = target
					}
				}
				addSource(target, "active_alert")
			}

			target.alertCount++
			if isSLAInterface {
				addScope(target, ServiceSilenceScopeSLAInterface)
			}
			if isSLAService {
				addScope(target, ServiceSilenceScopeSLAService)
			}
			if isAppMetrics {
				addScope(target, ServiceSilenceScopeAppMetrics)
			}
			if isWorkload {
				addScope(target, ServiceSilenceScopeWorkload)
			}
		}
	}

	sourceOrder := []string{"nacos", "k8s", "active_alert"}
	out := make([]ServiceSilenceTargetOption, 0, len(items))
	for _, acc := range items {
		sources := make([]string, 0, len(acc.sources))
		for _, s := range sourceOrder {
			if _, ok := acc.sources[s]; ok {
				sources = append(sources, s)
			}
		}
		scopes := make([]string, 0, len(acc.scopes))
		for _, sc := range allServiceSilenceScopes {
			if _, ok := acc.scopes[sc]; ok {
				scopes = append(scopes, sc)
			}
		}
		out = append(out, ServiceSilenceTargetOption{
			Application:      acc.application,
			Namespace:        acc.namespace,
			Deployment:       acc.deployment,
			Sources:          sources,
			ActiveAlertCount: acc.alertCount,
			ActiveScopes:     scopes,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].ActiveAlertCount != out[j].ActiveAlertCount {
			return out[i].ActiveAlertCount > out[j].ActiveAlertCount
		}
		nameI := out[i].Application
		if nameI == "" {
			nameI = out[i].Deployment
		}
		nameJ := out[j].Application
		if nameJ == "" {
			nameJ = out[j].Deployment
		}
		if nameI != nameJ {
			return nameI < nameJ
		}
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		if out[i].Deployment != out[j].Deployment {
			return out[i].Deployment < out[j].Deployment
		}
		return out[i].Application < out[j].Application
	})
	return resolvedCluster, out
}
