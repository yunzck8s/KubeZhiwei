package middle

import (
	"bytes"
	"io"
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

// PolicyScope 定义路由权限策略的作用域层级
type PolicyScope string

const (
	PolicyScopeAuthenticated PolicyScope = "authenticated"
	PolicyScopePlatform      PolicyScope = "platform"
	PolicyScopeCluster       PolicyScope = "cluster"
	PolicyScopeNamespace     PolicyScope = "namespace"
)

// RoutePolicy 描述单条路由的最小充分 RBAC 权限策略
type RoutePolicy struct {
	Method            string
	Path              string
	Scope             PolicyScope
	Perm              string
	AltPlatformPerm   string
	AltPlatformPerms  []string
	AltClusterPerms   []string
	AltNamespacePerms []string
	AllowAnyCluster   bool
	AllowAnyNS        bool
	AllowAnyNSGrant   bool
}

var (
	routePolicyList  = buildRoutePolicies()
	routePolicyIndex = indexRoutePolicies(routePolicyList)
)

// RoutePolicies 返回全部受保护路由的 RBAC 策略清单（只读拷贝，供契约单测断言 100% 覆盖）
func RoutePolicies() []RoutePolicy {
	out := make([]RoutePolicy, len(routePolicyList))
	copy(out, routePolicyList)
	return out
}

// LookupRoutePolicy 按 HTTP 方法与路由模板检索权限策略
func LookupRoutePolicy(method, routePath string) (RoutePolicy, bool) {
	m := strings.ToUpper(strings.TrimSpace(method))
	p := strings.TrimSpace(routePath)
	if rp, ok := routePolicyIndex[m+" "+p]; ok {
		return rp, true
	}
	if rp, ok := routePolicyIndex["* "+p]; ok {
		return rp, true
	}
	return RoutePolicy{}, false
}

// AuthorizeRoute 按 RoutePolicy 校验当前请求主体权限
func AuthorizeRoute(c *gin.Context, p *store.Principal) bool {
	if c == nil || p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	routePath := c.FullPath()
	if routePath == "" {
		routePath = c.Request.URL.Path
	}
	policy, ok := LookupRoutePolicy(c.Request.Method, routePath)
	if !ok {
		// 未命中任何已注册路由（c.FullPath() == ""）交由 Gin 返回 404，避免误将 404 变为 403
		return c.FullPath() == ""
	}
	if policy.Scope == PolicyScopeAuthenticated {
		return true
	}
	if policy.AltPlatformPerm != "" && p.HasPlatformPerm(policy.AltPlatformPerm) {
		return true
	}
	for _, altPlat := range policy.AltPlatformPerms {
		if altPlat != "" && p.HasPlatformPerm(altPlat) {
			return true
		}
	}
	if policy.Scope == PolicyScopePlatform {
		return p.HasPlatformPerm(policy.Perm)
	}

	rawCluster, rawNS := peekClusterAndNamespace(c)
	cluster := ""
	if !policy.AllowAnyCluster || strings.TrimSpace(rawCluster) != "" {
		cluster = service.NormalizeClusterForRBAC(rawCluster)
	}

	for _, altPerm := range policy.AltClusterPerms {
		if service.HasClusterOrAnyPerm(p, cluster, altPerm, policy.AllowAnyCluster) {
			return true
		}
	}
	if policy.AllowAnyNSGrant && service.HasClusterScopeGrant(p, cluster, policy.Perm, policy.AllowAnyCluster) {
		return true
	}
	if policy.Scope == PolicyScopeCluster {
		if service.HasClusterOrAnyPerm(p, cluster, policy.Perm, policy.AllowAnyCluster) {
			return true
		}
		for _, altNSPerm := range policy.AltNamespacePerms {
			if service.HasNamespaceOrAnyPerm(p, cluster, rawNS, altNSPerm, policy.AllowAnyCluster, policy.AllowAnyNS) {
				return true
			}
		}
		return false
	}
	if service.HasNamespaceOrAnyPerm(p, cluster, rawNS, policy.Perm, policy.AllowAnyCluster, policy.AllowAnyNS) {
		return true
	}
	for _, altNSPerm := range policy.AltNamespacePerms {
		if service.HasNamespaceOrAnyPerm(p, cluster, rawNS, altNSPerm, policy.AllowAnyCluster, policy.AllowAnyNS) {
			return true
		}
	}
	return false
}

func peekClusterAndNamespace(c *gin.Context) (string, string) {
	var snapshot []byte
	ct := strings.ToLower(strings.TrimSpace(c.GetHeader("Content-Type")))
	if c.Request.Body != nil && !strings.HasPrefix(ct, "multipart/form-data") &&
		!strings.HasPrefix(ct, "application/octet-stream") &&
		(c.Request.Method == http.MethodPost || c.Request.Method == http.MethodPut || c.Request.Method == http.MethodDelete) {
		origBody := c.Request.Body
		raw, err := io.ReadAll(io.LimitReader(origBody, auditBodySnapshotLimit))
		if err == nil {
			snapshot = raw
			c.Request.Body = limitedBodyReader{
				Reader: io.MultiReader(bytes.NewReader(raw), origBody),
				Closer: origBody,
			}
		}
	}
	return service.ExtractClusterAndNamespace(c.Request.URL.Query(), snapshot)
}

func indexRoutePolicies(policies []RoutePolicy) map[string]RoutePolicy {
	idx := make(map[string]RoutePolicy, len(policies))
	for _, rp := range policies {
		idx[strings.ToUpper(rp.Method)+" "+rp.Path] = rp
	}
	return idx
}

func rpAuth(method, path string) RoutePolicy {
	return RoutePolicy{Method: method, Path: path, Scope: PolicyScopeAuthenticated}
}

func rpPlat(method, path, perm string) RoutePolicy {
	return RoutePolicy{Method: method, Path: path, Scope: PolicyScopePlatform, Perm: perm}
}

func rpClus(method, path, perm string, anyCluster bool) RoutePolicy {
	return RoutePolicy{Method: method, Path: path, Scope: PolicyScopeCluster, Perm: perm, AllowAnyCluster: anyCluster}
}

func rpNS(method, path, perm string, anyCluster, anyNS bool) RoutePolicy {
	return RoutePolicy{Method: method, Path: path, Scope: PolicyScopeNamespace, Perm: perm, AllowAnyCluster: anyCluster, AllowAnyNS: anyNS}
}

func rpAgentChat(method, path string, extraPlatformPerms ...string) RoutePolicy {
	altPlat := make([]string, 0, 1+len(extraPlatformPerms))
	altPlat = append(altPlat, "agent.chat")
	altPlat = append(altPlat, extraPlatformPerms...)
	return RoutePolicy{
		Method:            method,
		Path:              path,
		Scope:             PolicyScopeCluster,
		Perm:              "agent.chat",
		AltPlatformPerms:  altPlat,
		AltNamespacePerms: []string{"agent.chat"},
		AllowAnyCluster:   true,
		AllowAnyNS:        true,
	}
}

func buildRoutePolicies() []RoutePolicy {
	const (
		GET    = http.MethodGet
		POST   = http.MethodPost
		PUT    = http.MethodPut
		DELETE = http.MethodDelete
	)

	policies := []RoutePolicy{
		// ===== 自服务认证（所有已登录主体） =====
		rpAuth(POST, "/api/auth/logout"),
		rpAuth(GET, "/api/auth/me"),
		rpAuth(PUT, "/api/auth/password"),
		rpAuth(POST, "/api/auth/ticket"),
		rpAuth(GET, "/api/auth/sessions"),
		rpAuth(DELETE, "/api/auth/sessions/:id"),
		rpAuth(GET, "/api/auth/tokens"),
		rpAuth(POST, "/api/auth/tokens"),
		rpAuth(DELETE, "/api/auth/tokens/:id"),

		// ===== IAM 管理（平台级） =====
		rpPlat(GET, "/api/iam/permissions", "iam.read"),
		rpPlat(GET, "/api/iam/clusters", "iam.read"),
		rpPlat(GET, "/api/iam/namespaces", "iam.read"),
		rpPlat(GET, "/api/iam/roles", "iam.read"),
		rpPlat(POST, "/api/iam/roles", "iam.write"),
		rpPlat(PUT, "/api/iam/roles/:id", "iam.write"),
		rpPlat(DELETE, "/api/iam/roles/:id", "iam.write"),
		rpPlat(GET, "/api/iam/users", "iam.read"),
		rpPlat(POST, "/api/iam/users", "iam.write"),
		rpPlat(PUT, "/api/iam/users/:id", "iam.write"),
		rpPlat(DELETE, "/api/iam/users/:id", "iam.write"),
		rpPlat(POST, "/api/iam/users/:id/status", "iam.write"),
		rpPlat(POST, "/api/iam/users/:id/reset-password", "iam.write"),
		rpPlat(POST, "/api/iam/users/:id/kick", "iam.write"),
		rpPlat(GET, "/api/iam/users/:id/bindings", "iam.read"),
		rpPlat(PUT, "/api/iam/users/:id/bindings", "iam.write"),

		// ===== 集群与总览 =====
		rpAuth(GET, "/api/k8s/clusters"),
		{Method: GET, Path: "/api/k8s/version", Scope: PolicyScopeCluster, Perm: "cluster.read", AllowAnyCluster: true, AllowAnyNSGrant: true},
		{Method: GET, Path: "/api/k8s/overview/summary", Scope: PolicyScopeCluster, Perm: "cluster.read", AllowAnyCluster: true, AllowAnyNSGrant: true},
		{Method: GET, Path: "/api/k8s/allres", Scope: PolicyScopeCluster, Perm: "cluster.read", AllowAnyCluster: true, AllowAnyNSGrant: true},
		{Method: GET, Path: "/api/k8s/namespaces", Scope: PolicyScopeCluster, Perm: "cluster.read", AllowAnyNSGrant: true},
		rpClus(POST, "/api/k8s/namespace/create", "cluster.namespace.write", false),
		rpClus(DELETE, "/api/k8s/namespace/del", "cluster.namespace.write", false),

		// ===== 节点与退役 =====
		rpClus(GET, "/api/k8s/node/list", "cluster.node.read", false),
		rpClus(GET, "/api/k8s/node/all", "cluster.node.read", false),
		rpClus(GET, "/api/k8s/node/detail", "cluster.node.read", false),
		rpClus(GET, "/api/k8s/node/metrics", "cluster.node.read", false),
		rpClus(GET, "/api/k8s/node/taints", "cluster.node.read", false),
		rpClus(GET, "/api/k8s/node/retire/status", "cluster.node.read", false),
		rpClus(POST, "/api/k8s/node/taint/remove", "cluster.node.write", false),
		rpClus(POST, "/api/k8s/node/cordon", "cluster.node.write", false),
		rpClus(POST, "/api/k8s/node/drain", "cluster.node.write", false),
		rpClus(POST, "/api/k8s/node/labels", "cluster.node.write", false),
		rpClus(POST, "/api/k8s/node/taints/set", "cluster.node.write", false),
		rpClus(POST, "/api/k8s/node/yaml", "cluster.node.write", false),
		rpClus(POST, "/api/k8s/node/retire/preview", "cluster.node.write", false),
		rpClus(POST, "/api/k8s/node/retire/execute", "cluster.node.write", false),

		// ===== 集群存储（StorageClass / PV）与 PVC =====
		rpClus(GET, "/api/k8s/storageclasses", "cluster.storage.read", false),
		rpClus(GET, "/api/k8s/storageclasses/default", "cluster.storage.read", false),
		rpClus(GET, "/api/k8s/storageclasses/name", "cluster.storage.read", false),
		rpClus(POST, "/api/k8s/storageclasses/default", "cluster.storage.write", false),
		rpClus(GET, "/api/k8s/pv", "cluster.storage.read", false),
		rpClus(GET, "/api/k8s/pv/detail", "cluster.storage.read", false),
		rpClus(DELETE, "/api/k8s/pv/del", "cluster.storage.write", false),
		rpNS(GET, "/api/k8s/pvc", "pvc.read", false, true),
		rpNS(GET, "/api/k8s/pvc/detail", "pvc.read", false, false),
		rpNS(DELETE, "/api/k8s/pvc/del", "pvc.write", false, false),
		rpNS(POST, "/api/k8s/pvc/expand", "pvc.write", false, false),

		// ===== CRD / CR 与通用 Apply =====
		{Method: GET, Path: "/api/k8s/crds", Scope: PolicyScopeNamespace, Perm: "apply.yaml", AltClusterPerms: []string{"cluster.crd.read"}, AllowAnyNS: true},
		{Method: GET, Path: "/api/k8s/crds/detail", Scope: PolicyScopeNamespace, Perm: "apply.yaml", AltClusterPerms: []string{"cluster.crd.read"}, AllowAnyNS: true},
		{Method: GET, Path: "/api/k8s/crds/items", Scope: PolicyScopeNamespace, Perm: "apply.yaml", AltClusterPerms: []string{"cluster.crd.read"}, AllowAnyNS: true},
		{Method: GET, Path: "/api/k8s/crds/item/detail", Scope: PolicyScopeNamespace, Perm: "apply.yaml", AltClusterPerms: []string{"cluster.crd.read"}, AllowAnyNS: false},
		{Method: POST, Path: "/api/k8s/crds/item/create", Scope: PolicyScopeNamespace, Perm: "apply.yaml", AltClusterPerms: []string{"cluster.crd.write"}, AllowAnyNS: true},
		{Method: PUT, Path: "/api/k8s/crds/item/update", Scope: PolicyScopeNamespace, Perm: "apply.yaml", AltClusterPerms: []string{"cluster.crd.write"}, AllowAnyNS: true},
		{Method: POST, Path: "/api/k8s/crds/item/metadata", Scope: PolicyScopeNamespace, Perm: "apply.yaml", AltClusterPerms: []string{"cluster.crd.write"}, AllowAnyNS: true},
		{Method: DELETE, Path: "/api/k8s/crds/item/del", Scope: PolicyScopeNamespace, Perm: "apply.yaml", AltClusterPerms: []string{"cluster.crd.write"}, AllowAnyNS: true},
		{Method: POST, Path: "/api/k8s/apply", Scope: PolicyScopeNamespace, Perm: "apply.yaml", AltClusterPerms: []string{"cluster.crd.write", "cluster.node.write"}, AllowAnyNS: true},

		// ===== Pod / 终端 / Arthas / 优雅发布 Pod 粒度 =====
		rpNS(GET, "/api/k8s/pods", "pod.read", false, true),
		rpNS(GET, "/api/k8s/overview/pods-summary", "pod.read", false, true),
		rpNS(GET, "/api/k8s/pod/metrics", "pod.read", false, false),
		rpNS(GET, "/api/k8s/pod/detail", "pod.read", false, false),
		rpNS(GET, "/api/k8s/pod/container", "pod.read", false, false),
		rpNS(POST, "/api/k8s/pod/del", "pod.write", false, false),
		rpNS(POST, "/api/k8s/pod/update", "pod.write", false, false),
		rpNS(GET, "/api/k8s/pod/log", "pod.log.read", false, false),
		rpNS(GET, "/ws/log", "pod.log.read", false, false),
		rpNS(GET, "/ws", "pod.exec", false, false),
		rpNS(GET, "/api/k8s/pod/arthas/versions", "pod.exec", true, true),
		rpNS(GET, "/api/k8s/pod/arthas/upload", "pod.exec", false, false),

		// ===== 工作负载（Deployment / StatefulSet / DaemonSet / Job / CronJob） =====
		rpNS(GET, "/api/k8s/deployments", "workload.read", false, true),
		rpNS(GET, "/api/k8s/deployment/detail", "workload.read", false, false),
		rpNS(GET, "/api/k8s/deployment/status", "workload.read", false, false),
		rpNS(GET, "/api/k8s/deployment/tag-status", "workload.read", false, false),
		rpNS(GET, "/api/k8s/deployment/revisions", "workload.read", false, false),
		rpNS(GET, "/api/k8s/deployment/hpa", "workload.read", false, false),
		rpNS(POST, "/api/k8s/deployment/del", "workload.write", false, false),
		rpNS(PUT, "/api/k8s/deployment/update", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/scale", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/restart", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/create", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/affinity", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/affinity/remove", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/updateenv", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/deleteresource", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/UpdateDeploymentHostAlias", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/updateimage", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/updatehealthcheck", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/batchupdate", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/rollback", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/hpa", "workload.write", false, false),
		rpNS(POST, "/api/k8s/deployment/hpa/delete", "workload.write", false, false),
		rpNS(POST, "/api/k8s/workload/yaml", "workload.write", false, false),
		rpNS(POST, "/api/k8s/workload/scale", "workload.write", false, false),
		rpNS(POST, "/api/k8s/workload/restart", "workload.write", false, false),
		rpNS(GET, "/api/k8s/statefulsets", "workload.read", false, true),
		rpNS(GET, "/api/k8s/statefulset/detail", "workload.read", false, false),
		rpNS(GET, "/api/k8s/statefulset/status", "workload.read", false, false),
		rpNS(DELETE, "/api/k8s/statefulset/del", "workload.write", false, false),
		rpNS(PUT, "/api/k8s/statefulset/update", "workload.write", false, false),
		rpNS(GET, "/api/k8s/daemonsets", "workload.read", false, true),
		rpNS(GET, "/api/k8s/daemonset/detail", "workload.read", false, false),
		rpNS(GET, "/api/k8s/daemonset/status", "workload.read", false, false),
		rpNS(DELETE, "/api/k8s/daemonset/del", "workload.write", false, false),
		rpNS(PUT, "/api/k8s/daemonset/update", "workload.write", false, false),
		rpNS(GET, "/api/k8s/jobs", "workload.read", false, true),
		rpNS(GET, "/api/k8s/job/detail", "workload.read", false, false),
		rpNS(POST, "/api/k8s/job/trigger", "workload.write", false, false),
		rpNS(DELETE, "/api/k8s/job/del", "workload.write", false, false),
		rpNS(GET, "/api/k8s/cronjobs", "workload.read", false, true),
		rpNS(POST, "/api/k8s/cronjob/suspend", "workload.write", false, false),
		rpNS(POST, "/api/k8s/cronjob/trigger", "workload.write", false, false),
		rpNS(DELETE, "/api/k8s/cronjob/del", "workload.write", false, false),

		// ===== 服务与路由 / ConfigMap / Secret / Event / Helm =====
		rpNS(GET, "/api/k8s/services", "service.read", false, true),
		rpNS(GET, "/api/k8s/service/detail", "service.read", false, false),
		rpNS(POST, "/api/k8s/service/create", "service.write", false, false),
		rpNS(DELETE, "/api/k8s/service/del", "service.write", false, false),
		rpNS(GET, "/api/k8s/ingress", "service.read", false, true),
		rpNS(GET, "/api/k8s/ingresses", "service.read", false, true),
		rpNS(GET, "/api/k8s/ingress/detail", "service.read", false, false),
		rpNS(DELETE, "/api/k8s/ingress/del", "service.write", false, false),
		rpNS(GET, "/api/k8s/configmaps", "configmap.read", false, true),
		rpNS(GET, "/api/k8s/configmap/detail", "configmap.read", false, false),
		rpNS(PUT, "/api/k8s/configmap/update", "configmap.write", false, false),
		rpNS(DELETE, "/api/k8s/configmap/del", "configmap.write", false, false),
		rpNS(GET, "/api/k8s/secrets", "secret.read", false, true),
		rpNS(GET, "/api/k8s/secret/detail", "secret.read", false, false),
		rpNS(GET, "/api/k8s/secret/value", "secret.value.read", false, false),
		rpNS(PUT, "/api/k8s/secret/update", "secret.write", false, false),
		rpNS(DELETE, "/api/k8s/secret/del", "secret.write", false, false),
		rpNS(GET, "/api/k8s/events", "event.read", false, true),
		rpNS(GET, "/api/k8s/helm/releases", "helm.read", false, true),
		rpNS(GET, "/api/k8s/helm/release/detail", "helm.read", false, true),
		rpNS(GET, "/api/k8s/helm/release/controllers", "helm.read", false, true),
		rpNS(GET, "/api/k8s/helm/workload/pods", "helm.read", false, true),
		rpNS(POST, "/api/k8s/helm/release/rollback", "helm.write", false, true),
		rpNS(DELETE, "/api/k8s/helm/release/uninstall", "helm.write", false, true),

		// ===== 日志与 OOM Dump =====
		rpNS(GET, "/api/k8s/logs/query", "log.read", true, true),
		rpNS(GET, "/api/k8s/logs/context", "log.read", true, true),
		rpNS(GET, "/api/k8s/logs/meta", "log.read", true, true),
		rpNS(GET, "/api/k8s/logs/export", "log.read", true, true),
		rpNS(GET, "/api/k8s/logs/unified/query", "log.read", true, true),
		rpNS(GET, "/api/k8s/logs/unified/histogram", "log.read", true, true),
		rpNS(GET, "/api/k8s/logs/unified/facets", "log.read", true, true),
		rpNS(GET, "/api/k8s/logs/unified/fields", "log.read", true, true),
		rpNS(GET, "/api/k8s/logs/unified/patterns", "log.read", true, true),
		rpNS(GET, "/api/k8s/logs/unified/analytics", "log.read", true, true),
		rpNS(POST, "/api/k8s/logs/nlq", "log.read", true, true),
		rpNS(POST, "/api/k8s/logs/summarize", "log.read", true, true),
		rpNS(GET, "/ws/logs/tail", "log.read", true, true),
		rpNS(GET, "/api/k8s/logs/views", "log.read", true, true),
		rpNS(POST, "/api/k8s/logs/views", "log.view.write", true, true),
		rpNS(PUT, "/api/k8s/logs/views/:id", "log.view.write", true, true),
		rpNS(DELETE, "/api/k8s/logs/views/:id", "log.view.write", true, true),
		rpNS(POST, "/api/k8s/dump/trigger", "oom.manage", false, false),
		rpNS(GET, "/api/k8s/dump/status", "oom.read", true, true),
		rpNS(GET, "/api/k8s/dump/list", "oom.read", true, true),
		rpNS(GET, "/api/k8s/dump/download", "oom.download", true, true),
		rpNS(GET, "/api/k8s/dump/url", "oom.download", true, true),
		rpNS(POST, "/api/k8s/dump/callback", "oom.manage", true, true),
		rpNS(GET, "/api/k8s/dump/config", "oom.read", true, true),
		rpNS(PUT, "/api/k8s/dump/config", "oom.manage", true, true),
		rpNS(GET, "/api/k8s/dump/test", "oom.manage", true, true),
		rpNS(DELETE, "/api/k8s/dump/delete", "oom.manage", true, true),
		rpNS(POST, "/api/k8s/dump/cleanup", "oom.manage", true, true),
		rpNS(GET, "/api/k8s/dump/records", "oom.read", true, true),
		rpNS(GET, "/api/k8s/dump/namespaces", "oom.read", true, true),
		rpNS(GET, "/api/k8s/dump/pods", "oom.read", false, false),
		rpNS(GET, "/api/k8s/dump/containers", "oom.read", false, false),
		rpNS(GET, "/api/k8s/dump/autodump/status", "oom.read", true, true),
		rpNS(GET, "/api/k8s/dump/autodump/stats", "oom.read", true, true),
		rpNS(POST, "/api/k8s/dump/autodump/start", "oom.manage", true, true),
		rpNS(POST, "/api/k8s/dump/autodump/stop", "oom.manage", true, true),
		rpNS(POST, "/api/k8s/dump/autodump/test-loki", "oom.manage", true, true),
		rpNS(GET, "/api/k8s/dump/autodump/labels", "oom.read", true, true),

		// ===== 网关 SLA / Nginx 流量 / 通知 / 告警 =====
		rpClus(GET, "/api/k8s/monitor/overview", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/trend", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/top", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/domains", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/domains/summary", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/slo-config", "monitor.sla.read", true),
		rpClus(PUT, "/api/k8s/monitor/slo-config", "monitor.sla.write", true),
		rpClus(GET, "/api/k8s/monitor/paths", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/interfaces", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/burnrate", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/sla-settings", "monitor.sla.read", true),
		rpClus(PUT, "/api/k8s/monitor/sla-settings", "monitor.sla.write", true),
		rpClus(GET, "/api/k8s/monitor/services", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/service-release", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/alert-eval", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/requests", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/nginx-analytics/options", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/nginx-analytics/overview", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/nginx-analytics/upstreams", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/nginx-analytics/uris", "monitor.sla.read", true),
		rpClus(GET, "/api/k8s/monitor/nginx-analytics/clients", "monitor.sla.read", true),
		rpClus(GET, "/api/alerts/active", "alert.read", true),
		rpClus(POST, "/api/alerts/resolve", "alert.write", true),
		rpClus(GET, "/api/alerts/silences", "alert.read", true),
		rpClus(GET, "/api/alerts/silences/service-targets", "alert.read", true),
		rpClus(POST, "/api/alerts/silences", "alert.write", true),
		rpClus(PUT, "/api/alerts/silences/:id", "alert.write", true),
		rpClus(POST, "/api/alerts/silences/preview", "alert.write", true),
		rpClus(DELETE, "/api/alerts/silences/:id", "alert.write", true),
		rpClus(GET, "/api/alerts/reports", "alert.read", true),
		rpClus(GET, "/api/alerts/reports/lookup", "alert.read", true),
		rpClus(GET, "/api/alerts/reports/:id", "alert.read", true),
		rpClus(GET, "/api/alerts/reports/:id/pdf", "alert.read", true),
		rpClus(POST, "/api/alerts/reports", "alert.write", true),
		rpClus(POST, "/api/alerts/reports/:id/push", "alert.write", true),
		rpClus(POST, "/api/alerts/reports/:id/actions/:actionId/approve", "alert.remediate.approve", true),
		rpClus(POST, "/api/alerts/reports/:id/actions/:actionId/reject", "alert.remediate.approve", true),
		rpClus(DELETE, "/api/alerts/reports/:id", "alert.write", true),
		rpClus(DELETE, "/api/alerts/reports", "alert.write", true),
		rpPlat(GET, "/api/notifiers", "platform.notifier.read"),
		rpPlat(POST, "/api/notifiers", "platform.notifier.write"),
		rpPlat(DELETE, "/api/notifiers/:id", "platform.notifier.write"),
		rpPlat(POST, "/api/notify/wecom", "platform.notifier.write"),
		rpPlat(GET, "/api/audit/platform", "platform.audit.read"),

		// ===== VM / Grafana / 原生 APM (+ coroot 兼容别名) =====
		rpClus(GET, "/api/k8s/vm/getmemory", "monitor.observability.read", true),
		rpClus(GET, "/api/k8s/vm/getcpu", "monitor.observability.read", true),
		rpClus(GET, "/api/k8s/vm/getdisk", "monitor.observability.read", true),
		rpClus(GET, "/api/k8s/vm/node_range", "monitor.observability.read", true),
		rpClus(GET, "/api/k8s/vm/node_usage", "monitor.observability.read", true),
		{Method: GET, Path: "/api/k8s/vm/workload_range", Scope: PolicyScopeNamespace, Perm: "workload.read", AltClusterPerms: []string{"monitor.observability.read"}, AllowAnyCluster: true, AllowAnyNS: false},
		rpClus(GET, "/api/k8s/grafana/status", "monitor.observability.read", false),
		rpClus(GET, "/api/k8s/grafana/dashboards", "monitor.observability.read", false),
		rpClus(GET, "/api/k8s/grafana/dashboard", "monitor.observability.read", false),
		rpClus(GET, "/api/k8s/grafana/var-values", "monitor.observability.read", false),
		rpClus(GET, "/api/k8s/grafana/panel-query", "monitor.observability.read", false),

		// ===== Velero 备份 =====
		rpNS(GET, "/api/k8s/velero/locations", "velero.read", false, true),
		rpNS(GET, "/api/k8s/velero/schedules", "velero.read", false, true),
		rpNS(GET, "/api/k8s/velero/schedule/detail", "velero.read", false, true),
		rpNS(POST, "/api/k8s/velero/schedule/create", "velero.write", false, true),
		rpNS(POST, "/api/k8s/velero/schedule/pause", "velero.write", false, true),
		rpNS(DELETE, "/api/k8s/velero/schedule/del", "velero.write", false, true),
		rpNS(GET, "/api/k8s/velero/backups", "velero.read", false, true),
		rpNS(GET, "/api/k8s/velero/backup/detail", "velero.read", false, true),
		rpNS(GET, "/api/k8s/velero/backup/log", "velero.read", false, true),
		rpNS(GET, "/api/k8s/velero/backup/contents", "velero.read", false, true),
		rpNS(POST, "/api/k8s/velero/backup/create", "velero.write", false, true),
		rpNS(DELETE, "/api/k8s/velero/backup/del", "velero.write", false, true),
		rpNS(GET, "/api/k8s/velero/restores", "velero.read", false, true),
		rpNS(POST, "/api/k8s/velero/restore/create", "velero.write", false, true),
		rpNS(DELETE, "/api/k8s/velero/restore/del", "velero.write", false, true),

		// ===== AI Agent（对话 / 设置 / 技能 / 记忆 / 巡检 / 工作区） =====
		rpAgentChat(GET, "/api/agent/providers", "agent.settings.manage"),
		rpAgentChat(POST, "/api/agent/providers", "agent.settings.manage"),
		rpAgentChat(PUT, "/api/agent/providers", "agent.settings.manage"),
		rpAgentChat(DELETE, "/api/agent/providers", "agent.settings.manage"),
		rpAgentChat(POST, "/api/agent/providers/fetch-models", "agent.settings.manage"),
		rpAgentChat(GET, "/api/agent/providers/share-candidates", "agent.settings.manage"),
		rpAgentChat(GET, "/api/agent/providers/:id/sharing", "agent.settings.manage"),
		rpAgentChat(PUT, "/api/agent/providers/:id/sharing", "agent.settings.manage"),
		rpAgentChat(GET, "/api/agent/providers/:id/usage", "agent.settings.manage"),
		rpAgentChat(GET, "/api/agent/preferences"),
		rpAgentChat(PUT, "/api/agent/preferences"),
		rpAgentChat(GET, "/api/agent/events"),
		rpAgentChat(GET, "/api/agent/settings", "agent.settings.manage"),
		rpPlat(PUT, "/api/agent/settings", "agent.settings.manage"),
		rpPlat(GET, "/api/agent/sidecar-settings", "agent.settings.manage"),
		rpPlat(PUT, "/api/agent/sidecar-settings", "agent.settings.manage"),
		rpPlat(GET, "/api/agent/plugins", "agent.settings.manage"),
		rpPlat(PUT, "/api/agent/plugins/:id", "agent.settings.manage"),
		rpPlat(GET, "/api/agent/external-mcp-servers", "agent.settings.manage"),
		rpPlat(POST, "/api/agent/external-mcp-servers", "agent.settings.manage"),
		rpPlat(PUT, "/api/agent/external-mcp-servers/:id", "agent.settings.manage"),
		rpAgentChat(GET, "/api/agent/capabilities"),
		rpAgentChat(GET, "/api/agent/sessions/:id/capabilities"),
		rpAgentChat(POST, "/api/agent/sessions/:id/commands"),
		rpAgentChat(POST, "/api/agent/sessions/:id/archives/recall"),
		rpAgentChat(GET, "/api/agent/sessions/:id/log-exports/:refId/download"),
		rpAgentChat(GET, "/api/agent/sessions/:id/tasks"),
		rpAgentChat(GET, "/api/agent/sessions/:id/reviews"),
		rpAgentChat(GET, "/api/agent/sessions/:id/tree"),
		rpAgentChat(POST, "/api/agent/sessions/:id/branch"),
		rpAgentChat(GET, "/api/agent/sessions/:id/checkpoints"),
		rpAgentChat(POST, "/api/agent/sessions/:id/checkpoints"),
		rpAgentChat(POST, "/api/agent/sessions/:id/checkpoints/:cid/diff"),
		rpAgentChat(POST, "/api/agent/sessions/:id/checkpoints/:cid/restore"),
		rpAgentChat(GET, "/api/agent/sessions/:id/watches"),
		rpAgentChat(POST, "/api/agent/sessions/:id/watches"),
		rpAgentChat(POST, "/api/agent/sessions/:id/watches/:wid/cancel"),
		rpAgentChat(POST, "/api/agent/chat"),
		rpAgentChat(GET, "/api/agent/chat/attach"),
		rpAgentChat(POST, "/api/agent/chat/stop"),
		rpAgentChat(POST, "/api/agent/chat/steer"),
		rpAgentChat(GET, "/api/agent/chat/running"),
		rpAgentChat(POST, "/api/agent/chat/confirm"),
		rpAgentChat(POST, "/api/agent/k8s/preview"),
		rpAgentChat(POST, "/api/agent/k8s/secret-changes/prepare"),
		rpAgentChat(POST, "/api/agent/k8s/secret-changes/:ticketId/commit"),
		rpAgentChat(POST, "/api/agent/sessions"),
		rpAgentChat(GET, "/api/agent/sessions"),
		rpAgentChat(GET, "/api/agent/session/detail"),
		rpAgentChat(DELETE, "/api/agent/sessions"),
		rpAgentChat(PUT, "/api/agent/sessions/title"),
		rpAgentChat(POST, "/api/agent/sessions/summarize"),
		rpAgentChat(POST, "/api/agent/sessions/:id/fork"),
		rpAgentChat(GET, "/api/agent/files/list"),
		rpAgentChat(GET, "/api/agent/files/read"),
		rpAgentChat(GET, "/api/agent/files/download"),
		rpAgentChat(GET, "/api/agent/files/raw"),
		rpAgentChat(POST, "/api/agent/files/rename"),
		rpAgentChat(POST, "/api/agent/files/write"),
		rpAgentChat(POST, "/api/agent/files/upload"),
		rpAgentChat(POST, "/api/agent/files/mkdir"),
		rpAgentChat(DELETE, "/api/agent/files"),
		rpPlat(GET, "/api/agent/skills", "agent.skill.manage"),
		rpPlat(GET, "/api/agent/skills/file", "agent.skill.manage"),
		rpPlat(PUT, "/api/agent/skills/file", "agent.skill.manage"),
		rpPlat(PUT, "/api/agent/skills/enabled", "agent.skill.manage"),
		rpPlat(DELETE, "/api/agent/skills", "agent.skill.manage"),
		rpPlat(POST, "/api/agent/skills/upload", "agent.skill.manage"),
		rpPlat(POST, "/api/agent/skills/install", "agent.skill.manage"),
		rpAgentChat(GET, "/api/agent/memory", "agent.skill.manage", "agent.settings.manage"),
		{Method: PUT, Path: "/api/agent/memory/claude-md", Scope: PolicyScopePlatform, Perm: "agent.settings.manage", AltPlatformPerm: "agent.skill.manage"},
		{Method: GET, Path: "/api/agent/memory/file", Scope: PolicyScopePlatform, Perm: "agent.skill.manage", AltPlatformPerm: "agent.settings.manage"},
		{Method: PUT, Path: "/api/agent/memory/file", Scope: PolicyScopePlatform, Perm: "agent.skill.manage", AltPlatformPerm: "agent.settings.manage"},
		{Method: DELETE, Path: "/api/agent/memory/file", Scope: PolicyScopePlatform, Perm: "agent.skill.manage", AltPlatformPerm: "agent.settings.manage"},
		rpAgentChat(GET, "/api/agent/memories/personal"),
		rpAgentChat(POST, "/api/agent/memories/personal"),
		rpAgentChat(PUT, "/api/agent/memories/personal/:id"),
		rpAgentChat(DELETE, "/api/agent/memories/personal/:id"),
		rpAgentChat(POST, "/api/agent/memories/undo"),
		rpAgentChat(PUT, "/api/agent/sessions/:id/memory"),
		rpAgentChat(GET, "/api/agent/memories/personal/:id/revisions"),
		rpAgentChat(POST, "/api/agent/memories/personal/:id/restore"),
		rpAgentChat(POST, "/api/agent/memories/personal/:id/resolve-conflict"),
		rpAgentChat(POST, "/api/agent/memories/personal/:id/rollback"),
		rpAgentChat(GET, "/api/agent/experiences", "agent.settings.manage"),
		rpAgentChat(POST, "/api/agent/experiences", "agent.settings.manage"),
		rpAgentChat(PUT, "/api/agent/experiences/:id", "agent.settings.manage"),
		rpAgentChat(DELETE, "/api/agent/experiences/:id", "agent.settings.manage"),
		rpPlat(POST, "/api/agent/experiences/:id/publish", "agent.settings.manage"),
		rpPlat(POST, "/api/agent/experiences/:id/deprecate", "agent.settings.manage"),
		rpPlat(POST, "/api/agent/experiences/:id/quarantine", "agent.settings.manage"),

		rpAgentChat(GET, "/api/agent/memories/dream/preference"),
		rpAgentChat(PUT, "/api/agent/memories/dream/preference"),

		rpAgentChat(POST, "/api/agent/experiences/:id/reference"),
		rpAgentChat(POST, "/api/agent/memories/dream/run", "agent.settings.manage"),
		rpAgentChat(GET, "/api/agent/memories/dream/runs", "agent.settings.manage"),
		{Method: GET, Path: "/api/agent/audit", Scope: PolicyScopePlatform, Perm: "platform.audit.read", AltPlatformPerm: "agent.settings.manage"},
		rpPlat(GET, "/api/agent/schedules", "agent.schedule.read"),
		rpPlat(POST, "/api/agent/schedules", "agent.schedule.write"),
		rpPlat(POST, "/api/agent/schedules/preview-cron", "agent.schedule.write"),
		rpPlat(GET, "/api/agent/schedules/runs", "agent.schedule.read"),
		rpPlat(POST, "/api/agent/schedules/runs/:runId/cancel", "agent.schedule.write"),
		rpPlat(POST, "/api/agent/schedules/runs/:runId/push", "agent.schedule.write"),
		rpPlat(GET, "/api/agent/schedules/runs/:runId/report", "agent.schedule.read"),
		rpPlat(PUT, "/api/agent/schedules/:id", "agent.schedule.write"),
		rpPlat(DELETE, "/api/agent/schedules/:id", "agent.schedule.write"),
		rpPlat(POST, "/api/agent/schedules/:id/toggle", "agent.schedule.write"),
		rpPlat(POST, "/api/agent/schedules/:id/run", "agent.schedule.write"),
		rpPlat(POST, "/api/agent/schedules/:id/reset", "agent.schedule.write"),

		// ===== 纳管主机与 Web SSH / SFTP =====
		rpPlat(GET, "/api/k8s/hosts", "host.read"),
		rpPlat(POST, "/api/k8s/hosts", "host.write"),
		rpPlat(POST, "/api/k8s/hosts/probe-all", "host.write"),
		rpPlat(POST, "/api/k8s/hosts/import-k8s", "host.write"),
		rpPlat(POST, "/api/k8s/hosts/import-k8s-nodes", "host.write"),
		rpPlat(POST, "/api/k8s/hosts/test-connection", "host.write"),
		rpPlat(GET, "/api/k8s/hosts/credentials", "host.read"),
		rpPlat(POST, "/api/k8s/hosts/credentials", "host.write"),
		rpPlat(PUT, "/api/k8s/hosts/credentials/:id", "host.write"),
		rpPlat(DELETE, "/api/k8s/hosts/credentials/:id", "host.write"),
		rpPlat(GET, "/api/k8s/hosts/quick-commands", "host.read"),
		rpPlat(POST, "/api/k8s/hosts/quick-commands", "host.write"),
		rpPlat(PUT, "/api/k8s/hosts/quick-commands/:id", "host.write"),
		rpPlat(DELETE, "/api/k8s/hosts/quick-commands/:id", "host.write"),
		rpPlat(GET, "/api/k8s/hosts/audit", "platform.audit.read"),
		rpPlat(PUT, "/api/k8s/hosts/:id", "host.write"),
		rpPlat(DELETE, "/api/k8s/hosts/:id", "host.write"),
		rpPlat(POST, "/api/k8s/hosts/:id/probe", "host.write"),
		rpPlat(GET, "/api/k8s/hosts/:id/sftp/list", "host.sftp.read"),
		rpPlat(GET, "/api/k8s/hosts/:id/sftp/read", "host.sftp.read"),
		rpPlat(GET, "/api/k8s/hosts/:id/sftp/download", "host.sftp.read"),
		rpPlat(POST, "/api/k8s/hosts/:id/sftp/write", "host.sftp.write"),
		rpPlat(PUT, "/api/k8s/hosts/:id/sftp/write", "host.sftp.write"),
		rpPlat(POST, "/api/k8s/hosts/:id/sftp/upload", "host.sftp.write"),
		rpPlat(POST, "/api/k8s/hosts/:id/sftp/mkdir", "host.sftp.write"),
		rpPlat(POST, "/api/k8s/hosts/:id/sftp/rename", "host.sftp.write"),
		rpPlat(DELETE, "/api/k8s/hosts/:id/sftp/remove", "host.sftp.write"),
		rpPlat(GET, "/ws/ssh", "host.ssh.exec"),

		// ===== 应用市场（App Market） =====
		rpPlat(GET, "/api/market/status", "market.read"),
		rpPlat(GET, "/api/market/settings/storage", "market.read"),
		rpPlat(PUT, "/api/market/settings/storage", "market.write"),
		rpPlat(POST, "/api/market/settings/storage/cleanup", "market.write"),
		rpPlat(GET, "/api/market/apps", "market.read"),
		rpPlat(GET, "/api/market/apps/:appId", "market.read"),
		rpPlat(DELETE, "/api/market/apps/:appId", "market.write"),
		rpPlat(GET, "/api/market/apps/:appId/charts/:version", "market.read"),
		rpPlat(PUT, "/api/market/apps/:appId/charts/:version/status", "market.write"),
		rpPlat(DELETE, "/api/market/apps/:appId/charts/:version", "market.write"),
		rpPlat(GET, "/api/market/apps/:appId/images", "market.read"),
		rpPlat(POST, "/api/market/apps/:appId/images/sync-all", "market.write"),
		rpPlat(POST, "/api/market/images/:imageId/sync", "market.write"),
		rpPlat(PUT, "/api/market/images/:imageId/pin", "market.write"),
		rpPlat(GET, "/api/market/clusters/env-hints", "market.read"),
		rpPlat(POST, "/api/market/packages/upload", "market.write"),
		rpPlat(POST, "/api/market/packages/uploads/init", "market.write"),
		rpPlat(GET, "/api/market/packages/uploads/:uploadId", "market.read"),
		rpPlat(PUT, "/api/market/packages/uploads/:uploadId/parts/:partNum", "market.write"),
		rpPlat(POST, "/api/market/packages/uploads/:uploadId/complete", "market.write"),
		rpPlat(DELETE, "/api/market/packages/uploads/:uploadId", "market.write"),
		rpPlat(GET, "/api/market/packages/:bundleId", "market.read"),
		rpNS(GET, "/api/market/stacks", "helm.read", false, true),
		rpNS(GET, "/api/market/stacks/:instanceId", "helm.read", true, true),
		rpNS(POST, "/api/market/stacks/preview", "helm.write", false, false),
		rpNS(POST, "/api/market/stacks/install", "helm.write", false, false),
		rpNS(POST, "/api/market/stacks/conflicts/cleanup", "helm.write", false, false),
		rpNS(POST, "/api/market/stacks/:instanceId/upgrade", "helm.write", true, false),
		rpNS(POST, "/api/market/stacks/:instanceId/retry", "helm.write", true, false),
		rpNS(DELETE, "/api/market/stacks/:instanceId", "helm.write", true, false),
		rpPlat(GET, "/api/market/registries", "market.read"),
		rpPlat(PUT, "/api/market/registries", "market.write"),
		rpPlat(POST, "/api/market/registries/test", "market.write"),
		rpNS(GET, "/api/market/releases", "helm.read", false, true),
		rpNS(POST, "/api/market/releases/adopt", "helm.write", false, false),
		rpNS(POST, "/api/market/releases/preview", "helm.write", false, false),
		rpNS(POST, "/api/market/releases/install", "helm.write", false, false),
		rpNS(POST, "/api/market/releases/upgrade-image", "helm.write", false, false),
		rpNS(POST, "/api/market/releases/upgrade-chart", "helm.write", false, false),
		rpNS(POST, "/api/market/releases/patch-values", "helm.write", false, false),
		rpNS(GET, "/api/market/tasks", "helm.read", false, true),
		rpNS(GET, "/api/market/tasks/:taskId", "helm.read", true, true),

		// ===== Nginx 网关全生命周期与 TLS 证书管理 =====
		rpNS(GET, "/api/k8s/nginx-gateway/instances", "helm.read", false, true),
		rpNS(GET, "/api/k8s/nginx-gateway/detail", "helm.read", false, false),
		rpNS(POST, "/api/k8s/nginx-gateway/preview", "helm.write", false, false),
		rpNS(POST, "/api/k8s/nginx-gateway/apply", "helm.write", false, false),
		rpNS(GET, "/api/k8s/nginx-gateway/history", "helm.read", false, false),
		rpNS(POST, "/api/k8s/nginx-gateway/rollback", "helm.write", false, false),
		{Method: POST, Path: "/api/k8s/nginx-gateway/reload", Scope: PolicyScopeNamespace, Perm: "helm.write", AltNamespacePerms: []string{"workload.write"}, AllowAnyCluster: false, AllowAnyNS: false},
		{Method: PUT, Path: "/api/k8s/nginx-gateway/auto-reload", Scope: PolicyScopeNamespace, Perm: "helm.write", AltNamespacePerms: []string{"workload.write"}, AllowAnyCluster: false, AllowAnyNS: false},
		rpNS(GET, "/api/k8s/nginx-gateway/certificates", "helm.read", false, true),
		rpNS(GET, "/api/k8s/nginx-gateway/cert-issuers", "helm.read", false, false),
		rpNS(POST, "/api/k8s/nginx-gateway/certificates", "secret.write", false, false),
		rpNS(POST, "/api/k8s/nginx-gateway/certificates/renew", "secret.write", false, false),
		rpNS(DELETE, "/api/k8s/nginx-gateway/certificates", "secret.write", false, false),
	}

	// 批量注册 /api/k8s/apm/* 与兼容别名 /api/k8s/coroot/*
	for _, prefix := range []string{"/api/k8s/apm", "/api/k8s/coroot"} {
		policies = append(policies,
			RoutePolicy{Method: GET, Path: prefix + "/settings", Scope: PolicyScopeCluster, Perm: "monitor.observability.read", AltPlatformPerms: []string{"agent.settings.manage"}, AllowAnyCluster: false},
			RoutePolicy{Method: PUT, Path: prefix + "/settings", Scope: PolicyScopeCluster, Perm: "monitor.observability.write", AltPlatformPerms: []string{"agent.settings.manage"}, AllowAnyCluster: true},
			RoutePolicy{Method: DELETE, Path: prefix + "/settings", Scope: PolicyScopeCluster, Perm: "monitor.observability.write", AltPlatformPerms: []string{"agent.settings.manage"}, AllowAnyCluster: true},
			RoutePolicy{Method: POST, Path: prefix + "/settings/test", Scope: PolicyScopeCluster, Perm: "monitor.observability.write", AltPlatformPerms: []string{"agent.settings.manage"}, AllowAnyCluster: true},
			rpClus(GET, prefix+"/status", "monitor.observability.read", false),
			RoutePolicy{Method: GET, Path: prefix + "/applications", Scope: PolicyScopeNamespace, Perm: "workload.read", AltClusterPerms: []string{"monitor.observability.read"}, AllowAnyNS: true},
			RoutePolicy{Method: GET, Path: prefix + "/application", Scope: PolicyScopeNamespace, Perm: "workload.read", AltClusterPerms: []string{"monitor.observability.read"}, AllowAnyCluster: true, AllowAnyNS: false},
			RoutePolicy{Method: GET, Path: prefix + "/application/profiling", Scope: PolicyScopeNamespace, Perm: "workload.read", AltClusterPerms: []string{"monitor.observability.read"}, AllowAnyCluster: true, AllowAnyNS: false},
			RoutePolicy{Method: GET, Path: prefix + "/application/tracing", Scope: PolicyScopeNamespace, Perm: "workload.read", AltClusterPerms: []string{"monitor.observability.read"}, AllowAnyCluster: true, AllowAnyNS: false},
			RoutePolicy{Method: GET, Path: prefix + "/application/tracing/detail", Scope: PolicyScopeNamespace, Perm: "workload.read", AltClusterPerms: []string{"monitor.observability.read"}, AllowAnyCluster: true, AllowAnyNS: false},
			RoutePolicy{Method: GET, Path: prefix + "/map", Scope: PolicyScopeNamespace, Perm: "workload.read", AltClusterPerms: []string{"monitor.observability.read"}, AllowAnyNS: true},
			rpClus(GET, prefix+"/traces/overview", "monitor.observability.read", false),
			rpClus(GET, prefix+"/traces/list", "monitor.observability.read", false),
			rpClus(GET, prefix+"/traces/detail", "monitor.observability.read", false),
		)
	}
	return policies
}
