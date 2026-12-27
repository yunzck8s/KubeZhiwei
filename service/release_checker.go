package service

import (
	"context"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"sort"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const defaultReleaseLookbackHours = 24

// ReleaseRecord 单条 K8s Deployment 发布变更记录
type ReleaseRecord struct {
	TicketID   string `json:"ticket_id,omitempty"`
	Title      string `json:"title,omitempty"`
	Version    string `json:"version,omitempty"`
	Status     string `json:"status,omitempty"`
	ReleasedAt string `json:"released_at,omitempty"`
	Source     string `json:"source"` // k8s_deployment
}

// ReleaseCheckResult 服务近 N 小时（默认 24h）发布变更核查结果
type ReleaseCheckResult struct {
	Service       string          `json:"service"`
	Checked       bool            `json:"checked"`
	HasRelease    bool            `json:"has_release"`
	Source        string          `json:"source"` // k8s_deployment / unconfigured
	LookbackHours int             `json:"lookback_hours"`
	Namespace     string          `json:"namespace,omitempty"`
	Deployment    string          `json:"deployment,omitempty"`
	Records       []ReleaseRecord `json:"records"`
	Summary       string          `json:"summary"`
	Error         string          `json:"error,omitempty"`
}

type cachedReleaseCheck struct {
	at  time.Time
	res ReleaseCheckResult
}

// ReleaseChecker 按 K8s Deployment 滚动变更核查服务近期是否发布过。
// 查询失败在内部消化，不阻塞服务级 P1 告警投递。
type ReleaseChecker struct {
	resolver          *SLAServiceResolver
	k8sClientProvider func() (kubernetes.Interface, error)

	mu       sync.Mutex
	cache    map[string]cachedReleaseCheck
	cacheTTL time.Duration
	nowFunc  func() time.Time
}

var (
	globalReleaseCheckerOnce sync.Once
	globalReleaseChecker     *ReleaseChecker
)

// GlobalReleaseChecker 返回全局发布核查器单例
func GlobalReleaseChecker() *ReleaseChecker {
	globalReleaseCheckerOnce.Do(func() {
		globalReleaseChecker = NewReleaseChecker(
			GlobalSLAServiceResolver(),
			func() (kubernetes.Interface, error) {
				cli, err := K8s.GetClient("")
				if err != nil || cli == nil {
					return nil, err
				}
				return cli, nil
			},
		)
	})
	return globalReleaseChecker
}

// NewReleaseChecker 创建发布核查器（便于单元测试注入 fake K8s client）
func NewReleaseChecker(resolver *SLAServiceResolver, k8sProvider func() (kubernetes.Interface, error)) *ReleaseChecker {
	return &ReleaseChecker{
		resolver:          resolver,
		k8sClientProvider: k8sProvider,
		cache:             make(map[string]cachedReleaseCheck),
		cacheTTL:          60 * time.Second,
		nowFunc:           time.Now,
	}
}

// CheckRecentRelease 查询指定微服务在最近 lookbackHours（<=0 时取默认 24h）内是否有发布记录
func (c *ReleaseChecker) CheckRecentRelease(ctx context.Context, serviceName string, lookbackHours int) ReleaseCheckResult {
	return c.CheckRecentReleaseWithHint(ctx, serviceName, "", "", lookbackHours)
}

// CheckRecentReleaseWithHint 带可选工作负载与命名空间提示查询服务近 N 小时发布记录
func (c *ReleaseChecker) CheckRecentReleaseWithHint(
	ctx context.Context,
	serviceName, deploymentHint, namespaceHint string,
	lookbackHours int,
) ReleaseCheckResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if lookbackHours <= 0 {
		lookbackHours = defaultReleaseLookbackHours
	}
	serviceName = strings.TrimSpace(serviceName)
	deploymentHint = strings.TrimSpace(deploymentHint)
	namespaceHint = strings.TrimSpace(namespaceHint)
	unconfigured := func(summary string) ReleaseCheckResult {
		return ReleaseCheckResult{
			Service:       serviceName,
			LookbackHours: lookbackHours,
			Source:        "unconfigured",
			Records:       make([]ReleaseRecord, 0),
			Summary:       fmt.Sprintf("近 %dh 发布核查：%s", lookbackHours, summary),
		}
	}
	if serviceName == "" {
		return unconfigured("未识别服务名")
	}
	if c == nil {
		return unconfigured("未配置发布核查器")
	}

	now := time.Now()
	if c.nowFunc != nil {
		now = c.nowFunc()
	}

	cacheKey := fmt.Sprintf("%s|%s|%s|%d", serviceName, deploymentHint, namespaceHint, lookbackHours)
	if c.cacheTTL > 0 {
		c.mu.Lock()
		hit, ok := c.cache[cacheKey]
		c.mu.Unlock()
		if ok && now.Sub(hit.at) < c.cacheTTL {
			return hit.res
		}
	}

	res := c.doCheck(ctx, serviceName, deploymentHint, namespaceHint, lookbackHours, now)

	if c.cacheTTL > 0 {
		c.mu.Lock()
		if c.cache == nil {
			c.cache = make(map[string]cachedReleaseCheck)
		}
		c.cache[cacheKey] = cachedReleaseCheck{at: now, res: res}
		c.mu.Unlock()
	}
	return res
}

// doCheck 仅新创建的 ReplicaSet（镜像/环境变量/模板变更或 rollout restart）算作发布，HPA 扩缩容与 Pod 崩溃重启不计。
func (c *ReleaseChecker) doCheck(
	ctx context.Context,
	serviceName, deploymentHint, namespaceHint string,
	lookbackHours int,
	now time.Time,
) ReleaseCheckResult {
	resolved, hasDep := c.resolveTargetWorkload(ctx, serviceName, deploymentHint, namespaceHint)
	res := ReleaseCheckResult{
		Service:       serviceName,
		LookbackHours: lookbackHours,
		Namespace:     resolved.Namespace,
		Deployment:    resolved.Deployment,
		Records:       make([]ReleaseRecord, 0),
	}

	if c.k8sClientProvider != nil {
		if records, ns, depName, checked := c.checkK8sDeploymentRollout(ctx, serviceName, resolved, hasDep, lookbackHours, now); checked {
			if res.Namespace == "" {
				res.Namespace = ns
			}
			if res.Deployment == "" {
				res.Deployment = depName
			}
			if records != nil {
				res.Records = records
			}
			res.Source = "k8s_deployment"
			res.Checked = true
			res.HasRelease = len(res.Records) > 0
			res.Summary = formatReleaseSummary(res)
			return res
		}
	}

	res.Source = "unconfigured"
	res.Summary = fmt.Sprintf("近 %dh 发布核查：未匹配到关联 K8s Deployment", lookbackHours)
	return res
}

func (c *ReleaseChecker) resolveTargetWorkload(
	ctx context.Context,
	serviceName, deploymentHint, namespaceHint string,
) (ResolvedDeployment, bool) {
	depName := strings.TrimSpace(deploymentHint)
	ns := strings.TrimSpace(namespaceHint)

	if c.resolver != nil {
		if depName == "" && ns == "" {
			if rDep, ok := c.resolver.ResolveDeployment(ctx, serviceName); ok {
				depName = strings.TrimSpace(rDep.Deployment)
				ns = strings.TrimSpace(rDep.Namespace)
			}
		} else if depName == "" && ns != "" {
			if rDep, ok := c.resolver.ResolveDeployment(ctx, serviceName); ok &&
				(rDep.Namespace == "" || strings.EqualFold(strings.TrimSpace(rDep.Namespace), ns)) {
				depName = strings.TrimSpace(rDep.Deployment)
			}
		} else if depName != "" && ns == "" {
			if rDep, ok := c.resolver.ResolveDeployment(ctx, serviceName); ok &&
				strings.EqualFold(strings.TrimSpace(rDep.Deployment), depName) {
				ns = strings.TrimSpace(rDep.Namespace)
			}
		}
	}

	if (depName == "" || ns == "") && c.k8sClientProvider != nil {
		if k8sCli, err := c.k8sClientProvider(); err == nil && k8sCli != nil {
			k8sCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()

			target := depName
			if target == "" {
				target = serviceName
			}

			if ns != "" {
				if d, err := k8sCli.AppsV1().Deployments(ns).Get(k8sCtx, target, metav1.GetOptions{}); err == nil && d != nil {
					depName = d.Name
				} else if depList, err := k8sCli.AppsV1().Deployments(ns).List(k8sCtx, metav1.ListOptions{}); err == nil && depList != nil {
					matches := matchDeploymentsByNameOrApp(depList.Items, target)
					if len(matches) == 1 {
						depName = matches[0].Name
					}
				}
			} else {
				if d, err := k8sCli.AppsV1().Deployments(config.AppNamespace()).Get(k8sCtx, target, metav1.GetOptions{}); err == nil && d != nil {
					ns = d.Namespace
					if ns == "" {
						ns = config.AppNamespace()
					}
					depName = d.Name
				} else if depList, err := k8sCli.AppsV1().Deployments("").List(k8sCtx, metav1.ListOptions{}); err == nil && depList != nil {
					matches := matchDeploymentsByNameOrApp(depList.Items, target)
					if len(matches) == 1 {
						ns = matches[0].Namespace
						depName = matches[0].Name
					} else if len(matches) > 1 {
						for _, m := range matches {
							if m.Namespace == config.AppNamespace() {
								ns = m.Namespace
								depName = m.Name
								break
							}
						}
						if ns == "" && depName == "" {
							allSameName := true
							for _, m := range matches[1:] {
								if m.Name != matches[0].Name {
									allSameName = false
									break
								}
							}
							if allSameName {
								depName = matches[0].Name
							}
						}
					}
				}
			}
		}
	}

	resolved := ResolvedDeployment{
		Namespace:  ns,
		Deployment: depName,
	}
	return resolved, depName != "" && ns != ""
}

func matchDeploymentsByNameOrApp(items []appsv1.Deployment, target string) []appsv1.Deployment {
	var matches []appsv1.Deployment
	for _, d := range items {
		appLabel := strings.TrimSpace(d.Labels["app"])
		if strings.EqualFold(d.Name, target) || (appLabel != "" && strings.EqualFold(appLabel, target)) {
			matches = append(matches, d)
		}
	}
	return matches
}

func (c *ReleaseChecker) checkK8sDeploymentRollout(
	ctx context.Context,
	serviceName string,
	resolved ResolvedDeployment,
	hasResolved bool,
	lookbackHours int,
	now time.Time,
) (records []ReleaseRecord, namespace string, deployName string, checked bool) {
	k8sCli, err := c.k8sClientProvider()
	if err != nil || k8sCli == nil {
		return make([]ReleaseRecord, 0), "", "", false
	}
	k8sCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	ns := resolved.Namespace
	depName := resolved.Deployment
	if !hasResolved || depName == "" {
		target := depName
		if target == "" {
			target = serviceName
		}
		if d, err := k8sCli.AppsV1().Deployments(config.AppNamespace()).Get(k8sCtx, target, metav1.GetOptions{}); err == nil && d != nil {
			ns = d.Namespace
			if ns == "" {
				ns = config.AppNamespace()
			}
			depName = d.Name
		} else {
			return make([]ReleaseRecord, 0), "", "", false
		}
	}
	if ns == "" {
		ns = config.AppNamespace()
	}

	dep, err := k8sCli.AppsV1().Deployments(ns).Get(k8sCtx, depName, metav1.GetOptions{})
	if err != nil || dep == nil {
		return make([]ReleaseRecord, 0), ns, depName, false
	}

	cutoff := now.Add(-time.Duration(lookbackHours) * time.Hour)
	rsList, err := k8sCli.AppsV1().ReplicaSets(ns).List(k8sCtx, metav1.ListOptions{})
	if err != nil {
		return make([]ReleaseRecord, 0), ns, depName, false
	}

	matched := make([]ReleaseRecord, 0)
	for _, rs := range rsList.Items {
		owned := false
		for _, owner := range rs.OwnerReferences {
			if owner.Kind == "Deployment" && owner.Name == depName {
				owned = true
				break
			}
		}
		if !owned {
			continue
		}
		if rs.CreationTimestamp.Time.Before(cutoff) {
			continue
		}
		var img string
		if len(rs.Spec.Template.Spec.Containers) > 0 {
			img = rs.Spec.Template.Spec.Containers[0].Image
			if idx := strings.LastIndex(img, "/"); idx >= 0 && idx+1 < len(img) {
				img = img[idx+1:]
			}
		}
		rev := rs.Annotations["deployment.kubernetes.io/revision"]
		ticket := rs.Name
		if rev != "" {
			ticket = fmt.Sprintf("rev-%s (%s)", rev, rs.Name)
		}
		matched = append(matched, ReleaseRecord{
			TicketID:   ticket,
			Title:      fmt.Sprintf("K8s Deployment %s/%s 滚动发布", ns, depName),
			Version:    img,
			Status:     "rolled_out",
			ReleasedAt: rs.CreationTimestamp.Time.Local().Format("2006-01-02 15:04:05"),
			Source:     "k8s_deployment",
		})
	}

	// 若未产生新 ReplicaSet，但存在 restartedAt 注解在窗口内
	if len(matched) == 0 {
		if restartedAt := strings.TrimSpace(dep.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"]); restartedAt != "" {
			if ts, err := time.Parse(time.RFC3339, restartedAt); err == nil && !ts.Before(cutoff) {
				matched = append(matched, ReleaseRecord{
					TicketID:   "rollout-restart",
					Title:      fmt.Sprintf("K8s Deployment %s/%s 滚动重启", ns, depName),
					Status:     "restarted",
					ReleasedAt: ts.Local().Format("2006-01-02 15:04:05"),
					Source:     "k8s_deployment",
				})
			}
		}
	}

	sort.Slice(matched, func(i, j int) bool {
		return matched[i].ReleasedAt > matched[j].ReleasedAt
	})
	return matched, ns, depName, true
}

func formatReleaseSummary(res ReleaseCheckResult) string {
	locTag := ""
	if res.Deployment != "" {
		if res.Namespace != "" {
			locTag = fmt.Sprintf("（工作负载 %s/%s）", res.Namespace, res.Deployment)
		} else {
			locTag = fmt.Sprintf("（工作负载 %s）", res.Deployment)
		}
	}
	if !res.HasRelease || len(res.Records) == 0 {
		return fmt.Sprintf("近 %dh 无发布记录%s", res.LookbackHours, locTag)
	}

	top := res.Records[0]
	var parts []string
	if top.TicketID != "" {
		parts = append(parts, "批次 "+top.TicketID)
	}
	if top.Version != "" {
		parts = append(parts, "版本 "+top.Version)
	}
	if top.ReleasedAt != "" {
		parts = append(parts, "时间 "+top.ReleasedAt)
	}
	detail := strings.Join(parts, "，")
	if detail == "" {
		detail = top.Title
	}
	return fmt.Sprintf("⚠️ 近 %dh 内检测到 %d 次发布%s：%s", res.LookbackHours, len(res.Records), locTag, detail)
}

func truncateStr(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "..."
}
