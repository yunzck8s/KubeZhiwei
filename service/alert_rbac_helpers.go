package service

import (
	"sort"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// ResolveExplicitOrDefaultCluster 保留非空显式集群名（避免未注册集群被 K8s.Normalize 静默折叠为默认集群），
// 仅在空串时回退至当前默认集群归一化结果。
func ResolveExplicitOrDefaultCluster(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return NormalizeClusterForRBAC("")
	}
	if _, ok := K8s.ClientMap[trimmed]; ok {
		return trimmed
	}
	if _, ok := K8s.KubeConfMap[trimmed]; ok {
		return trimmed
	}
	if len(K8s.ClientMap) == 0 && len(K8s.KubeConfMap) == 0 {
		if norm := NormalizeClusterForRBAC(trimmed); norm != "" {
			return norm
		}
	}
	return trimmed
}

// SameRBACCluster 判断两个集群标识在归一化后是否指向同一集群。
func SameRBACCluster(a, b string) bool {
	return ResolveExplicitOrDefaultCluster(a) == ResolveExplicitOrDefaultCluster(b)
}

// PrincipalHasExactClusterPerm 在不把未知显式集群折叠为默认集群的前提下校验集群级权限；p == nil 时兼容放行。
func PrincipalHasExactClusterPerm(p *store.Principal, cluster, perm string) bool {
	if p == nil {
		return true
	}
	target := ResolveExplicitOrDefaultCluster(cluster)
	if target != "" && target != NormalizeClusterForRBAC(target) {
		return p.HasClusterPerm(target, perm)
	}
	return PrincipalHasClusterPerm(p, target, perm)
}

// PrincipalHasExactNamespacePerm 在不把未知显式集群折叠为默认集群的前提下校验命名空间级权限；p == nil 时兼容放行。
func PrincipalHasExactNamespacePerm(p *store.Principal, cluster, ns, perm string) bool {
	if p == nil {
		return true
	}
	target := ResolveExplicitOrDefaultCluster(cluster)
	if target != "" && target != NormalizeClusterForRBAC(target) {
		return p.HasNamespacePerm(target, strings.TrimSpace(ns), perm)
	}
	return PrincipalHasNamespacePerm(p, target, ns, perm)
}

// PrincipalAllNamespacesAllowedExact 在不把未知显式集群折叠为默认集群的前提下判断是否授权全命名空间。
func PrincipalAllNamespacesAllowedExact(p *store.Principal, cluster, perm string) bool {
	if p == nil {
		return true
	}
	target := ResolveExplicitOrDefaultCluster(cluster)
	if target != "" && target != NormalizeClusterForRBAC(target) {
		return p.AllNamespacesAllowed(target, perm)
	}
	return PrincipalAllNamespacesAllowed(p, target, perm)
}

// PrincipalAllowedNamespacesExact 返回主体在目标集群持有指定权限的命名空间列表（不折叠未知集群）。
func PrincipalAllowedNamespacesExact(p *store.Principal, cluster, perm string) []string {
	if p == nil {
		return nil
	}
	target := ResolveExplicitOrDefaultCluster(cluster)
	if target != "" && target != NormalizeClusterForRBAC(target) {
		return p.AllowedNamespaces(target, perm)
	}
	return PrincipalAllowedNamespaces(p, target, perm)
}

// PrincipalAllowedClustersForPerm 返回主体在指定集群级权限下允许访问的集群集合与是否允许空集群标识。
// 覆盖默认集群回退（ClusterGrants[""] 或显式默认集群授权）与精确未注册集群授权，同时兼容 session 与 alert report 判定。
func PrincipalAllowedClustersForPerm(p *store.Principal, perm string) (allAllowed bool, clusters []string, includeEmpty bool) {
	if p == nil || p.AllClustersAllowed() || p.HasClusterPerm("*", perm) {
		return true, nil, true
	}
	seen := make(map[string]struct{})
	for _, raw := range p.AllowedClusters(perm) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed == "*" {
			continue
		}
		norm := ResolveExplicitOrDefaultCluster(trimmed)
		if norm == "" || norm == "*" {
			continue
		}
		if PrincipalHasExactClusterPerm(p, norm, perm) || PrincipalHasClusterPerm(p, norm, perm) {
			seen[norm] = struct{}{}
		}
	}
	defCluster := ResolveExplicitOrDefaultCluster("")
	if PrincipalHasClusterPerm(p, "", perm) || PrincipalHasExactClusterPerm(p, defCluster, perm) {
		includeEmpty = true
		if defCluster != "" && defCluster != "*" {
			seen[defCluster] = struct{}{}
		}
	}
	clusters = make([]string, 0, len(seen))
	for c := range seen {
		clusters = append(clusters, c)
	}
	sort.Strings(clusters)
	return false, clusters, includeEmpty
}

// ResolveAlertCluster 从告警标签解析真实归属集群；未携带 cluster 标签时回退至默认集群。
func ResolveAlertCluster(labels map[string]string) string {
	raw := ""
	if labels != nil {
		raw = strings.TrimSpace(labels["cluster"])
	}
	return ResolveExplicitOrDefaultCluster(raw)
}

// ResolveSilenceCluster 检查静默匹配器是否包含精确的 `cluster=<name>` 约束；
// 正则、非等值、空值或互相矛盾的多个 cluster 匹配器均视为通配静默（hasExact=false）。
func ResolveSilenceCluster(matchers []*LabelMatcher) (cluster string, hasExact bool) {
	found := ""
	for _, m := range matchers {
		if m == nil {
			continue
		}
		if strings.TrimSpace(m.Name) != "cluster" {
			continue
		}
		if !m.IsEqual || m.IsRegex {
			return "", false
		}
		val := strings.TrimSpace(m.Value)
		if val == "" {
			return "", false
		}
		norm := ResolveExplicitOrDefaultCluster(val)
		if found != "" && found != norm {
			return "", false
		}
		found = norm
	}
	if found == "" {
		return "", false
	}
	return found, true
}
