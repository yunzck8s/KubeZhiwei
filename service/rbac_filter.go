package service

import (
	"encoding/json"
	"net/url"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// HasAnyClusterGrant 判断主体是否拥有任意集群级或命名空间级权限
func HasAnyClusterGrant(p *store.Principal) bool {
	if p == nil {
		return false
	}
	if p.AllClustersAllowed() {
		return true
	}
	return len(p.AllowedClusters("")) > 0
}

// HasAnyAgentChatPerm 判断主体是否在平台、任意集群或任意命名空间具备 agent.chat 权限。
func HasAnyAgentChatPerm(p *store.Principal) bool {
	if p == nil {
		return false
	}
	return p.HasAnyAgentChatPerm()
}

// HasExplicitClusterOrScopedAgentChatPerm 校验主体对显式集群标识是否具备平台/集群/命名空间任一层级的 agent.chat 权限
// （保留显式集群隔离语义：禁止将未授权集群静默映射为默认集群）。
func HasExplicitClusterOrScopedAgentChatPerm(p *store.Principal, cluster string) bool {
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return true
	}
	if p.HasPlatformPerm("agent.chat") {
		return true
	}
	trimmed := strings.TrimSpace(cluster)
	if trimmed == "" {
		return p.HasAnyAgentChatPerm()
	}
	if p.HasAgentChatInCluster(trimmed) {
		return true
	}
	if trimmed == K8s.Normalize(trimmed) {
		return PrincipalHasClusterPerm(p, trimmed, "agent.chat") ||
			PrincipalAllNamespacesAllowed(p, trimmed, "agent.chat") ||
			len(PrincipalAllowedNamespaces(p, trimmed, "agent.chat")) > 0
	}
	return false
}

// HasClusterScopeGrant 判断主体在指定集群（或当未指定且允许任意集群时在任意集群）是否拥有 clusterPerm 或任意命名空间授权
func HasClusterScopeGrant(p *store.Principal, cluster, clusterPerm string, allowAnyCluster bool) bool {
	if p == nil {
		return false
	}
	if p.AllClustersAllowed() {
		return true
	}
	c := strings.TrimSpace(cluster)
	if c == "" && allowAnyCluster {
		return HasAnyClusterGrant(p)
	}
	if c == "" {
		for _, cl := range p.AllowedClusters("") {
			if p.HasClusterPerm(cl, clusterPerm) || p.AllNamespacesAllowed(cl, "") || len(p.AllowedNamespaces(cl, "")) > 0 {
				return true
			}
		}
		return false
	}
	return p.HasClusterPerm(c, clusterPerm) || p.AllNamespacesAllowed(c, "") || len(p.AllowedNamespaces(c, "")) > 0
}

// HasClusterOrAnyPerm 判断主体是否在目标集群（或任意集群，当 cluster 为空且允许跨集群时）具备指定集群权限
func HasClusterOrAnyPerm(p *store.Principal, cluster, perm string, allowAnyCluster bool) bool {
	if p == nil || strings.TrimSpace(perm) == "" {
		return false
	}
	if p.AllClustersAllowed() {
		return true
	}
	c := strings.TrimSpace(cluster)
	if c != "" {
		return p.HasClusterPerm(c, perm)
	}
	if !allowAnyCluster && K8s.Normalize("") != "" {
		return p.HasClusterPerm(K8s.Normalize(""), perm)
	}
	for _, grantedCluster := range p.AllowedClusters(perm) {
		if p.HasClusterPerm(grantedCluster, perm) {
			return true
		}
	}
	return false
}

// HasNamespaceOrAnyPerm 判断主体是否在 (cluster, ns) 上具备指定命名空间权限；
// 当 ns 为空且 allowAnyNS 为 true 时，要求在目标集群上具备全命名空间授权或至少一个显式命名空间授权。
func HasNamespaceOrAnyPerm(p *store.Principal, cluster, ns, perm string, allowAnyCluster, allowAnyNS bool) bool {
	if p == nil || strings.TrimSpace(perm) == "" {
		return false
	}
	if p.AllClustersAllowed() {
		return true
	}
	c := strings.TrimSpace(cluster)
	cleanNS := strings.TrimSpace(ns)

	checkCluster := func(targetCluster string) bool {
		if cleanNS != "" {
			return p.HasNamespacePerm(targetCluster, cleanNS, perm)
		}
		if p.AllNamespacesAllowed(targetCluster, perm) {
			return true
		}
		if len(p.AllowedNamespaces(targetCluster, perm)) > 0 {
			// allowAnyNS=true 表示列表/多 NS 接口；即使单个详情接口未传 ns（将由 handler 报 400），
			// 也仅放行在该集群下拥有该权限的主体，平台级/无权限用户直接 403。
			_ = allowAnyNS
			return true
		}
		return false
	}

	if c != "" {
		return checkCluster(c)
	}
	if !allowAnyCluster && K8s.Normalize("") != "" {
		return checkCluster(K8s.Normalize(""))
	}
	for _, grantedCluster := range p.AllowedClusters(perm) {
		if checkCluster(grantedCluster) {
			return true
		}
	}
	return false
}

// ExtractClusterAndNamespace 从 Query 与 JSON 请求体快照提取 cluster 与 namespace（含 app_id 与大小写兼容）
func ExtractClusterAndNamespace(query url.Values, bodySnapshot []byte) (cluster, namespace string) {
	if query != nil {
		cluster = firstNonEmpty(strings.TrimSpace(query.Get("cluster")), strings.TrimSpace(query.Get("Cluster")))
		namespace = firstNonEmpty(
			strings.TrimSpace(query.Get("namespace")),
			strings.TrimSpace(query.Get("Namespace")),
			strings.TrimSpace(query.Get("ns")),
		)
		if appID := strings.TrimSpace(query.Get("app_id")); appID != "" {
			parts := strings.Split(appID, ":")
			if len(parts) >= 2 {
				if cluster == "" {
					cluster = strings.TrimSpace(parts[0])
				}
				if namespace == "" {
					namespace = strings.TrimSpace(parts[1])
				}
			}
		}
	}
	if len(bodySnapshot) > 0 && (cluster == "" || namespace == "") {
		var payload map[string]any
		if json.Unmarshal(bodySnapshot, &payload) == nil && payload != nil {
			if cluster == "" {
				cluster = pickStringCI(payload, "cluster")
				if cluster == "" {
					if ctxMap, ok := payload["context"].(map[string]any); ok {
						cluster = pickStringCI(ctxMap, "cluster")
					}
				}
			}
			if namespace == "" {
				namespace = pickStringCI(payload, "namespace", "ns")
				if namespace == "" {
					if ctxMap, ok := payload["context"].(map[string]any); ok {
						namespace = pickStringCI(ctxMap, "namespace", "ns")
					}
				}
			}
		}
	}
	return cluster, namespace
}

// ExtractJSONFieldString 从 JSON 请求体快照中大小写不敏感地读取指定字符串字段
func ExtractJSONFieldString(bodySnapshot []byte, keys ...string) string {
	if len(bodySnapshot) == 0 {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal(bodySnapshot, &payload) != nil || payload == nil {
		return ""
	}
	return pickStringCI(payload, keys...)
}

func pickStringCI(m map[string]any, keys ...string) string {
	for _, want := range keys {
		if v, ok := m[want].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		for k, raw := range m {
			if strings.EqualFold(k, want) {
				if v, ok := raw.(string); ok && strings.TrimSpace(v) != "" {
					return strings.TrimSpace(v)
				}
			}
		}
	}
	return ""
}
