package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"
)

var phase4K8sWriteMCPToolPerms = map[string]string{
	"k8s_delete_resource": "", // 动态按资源类型校验：service.write / configmap.write / workload.write / pvc.write / apply.yaml / cluster.crd.write
	"k8s_node_operate":    "cluster.node.write",
	"k8s_helm_rollback":   "helm.write",
	"k8s_velero_backup":   "velero.write",
}

var phase4DeleteAnyWritePerms = []string{
	"service.write",
	"configmap.write",
	"workload.write",
	"pvc.write",
	"apply.yaml",
	"cluster.crd.write",
}

func isPhase4K8sWriteMCPTool(toolName string) bool {
	_, ok := phase4K8sWriteMCPToolPerms[stripMCPToolPrefix(toolName)]
	return ok
}

func addPhase4ReadonlySuperAdminMCPTools(add func(...string)) {
	add(
		"list_namespaces",
		"query_namespace_metrics",
		"k8s_helm_list",
		"k8s_velero_list",
	)
}

func addPhase4WriteSuperAdminMCPTools(add func(...string)) {
	add(
		"k8s_delete_resource",
		"k8s_node_operate",
		"k8s_helm_rollback",
		"k8s_velero_backup",
	)
}

func principalHasAnyClusterOrNSAccessAcross(p *store.Principal, scopeClusters []string) bool {
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return true
	}
	if p.AllClustersAllowed() {
		return true
	}
	if len(scopeClusters) == 0 {
		return len(p.ClusterGrants) > 0
	}
	for _, cl := range scopeClusters {
		if cl == "*" && len(p.ClusterGrants) > 0 {
			return true
		}
		if PrincipalHasAnyClusterGrant(p, cl) {
			return true
		}
	}
	return false
}

func addPhase4AllowedMCPTools(p *store.Principal, scopeClusters []string, add func(...string)) {
	if p == nil {
		return
	}
	if principalHasAnyClusterOrNSAccessAcross(p, scopeClusters) {
		add("list_namespaces")
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "workload.read") ||
		principalHasClusterOrNSPermAcross(p, scopeClusters, "pod.read") {
		add("query_namespace_metrics")
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "helm.read") {
		add("k8s_helm_list")
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "velero.read") {
		add("k8s_velero_list")
	}
	for _, perm := range phase4DeleteAnyWritePerms {
		if principalHasClusterOrNSPermAcross(p, scopeClusters, perm) {
			add("k8s_delete_resource")
			break
		}
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "cluster.node.write") {
		add("k8s_node_operate")
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "helm.write") {
		add("k8s_helm_rollback")
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "velero.write") {
		add("k8s_velero_backup")
	}
}

func checkPhase4MCPToolPolicy(_ context.Context, dec *mcpAuthzDecision, toolName, reqNS string) (bool, error) {
	if dec == nil || dec.Scope == nil {
		return false, nil
	}
	p := dec.Principal
	c := dec.EffCluster

	switch toolName {
	case "list_namespaces":
		if p == nil || dec.IsSuperAdmin {
			return true, nil
		}
		if PrincipalHasClusterPerm(p, c, "cluster.read") || PrincipalHasAnyClusterGrant(p, c) {
			return true, nil
		}
		return true, fmt.Errorf("权限不足: 工具 %s 缺少集群 %s 的访问授权", toolName, c)

	case "query_namespace_metrics":
		targetNS := strings.TrimSpace(reqNS)
		if targetNS == "" {
			return true, errors.New("参数缺失: query_namespace_metrics 必须指定 namespace")
		}
		if !dec.CanNamespacePerm(targetNS, "workload.read") && !dec.CanNamespacePerm(targetNS, "pod.read") {
			return true, fmt.Errorf("权限不足: 工具 %s 需要集群 %s 命名空间 %s 的 workload.read 或 pod.read 权限", toolName, c, targetNS)
		}
		return true, nil

	case "k8s_helm_list":
		return true, requireNamespaceOrAnyMCPPerm(dec, reqNS, "helm.read", toolName)

	case "k8s_velero_list":
		return true, requireNamespaceOrAnyMCPPerm(dec, reqNS, "velero.read", toolName)

	case "k8s_delete_resource":
		if dec.isSystem() {
			return true, fmt.Errorf("权限不足: 系统会话(%s)禁止调用交互式 K8s 写工具 %s", dec.SystemKind, toolName)
		}
		if reqNS != "" {
			for _, perm := range phase4DeleteAnyWritePerms {
				if perm == "cluster.crd.write" {
					if dec.CanClusterPerm(perm) {
						return true, nil
					}
					continue
				}
				if dec.CanNamespacePerm(reqNS, perm) {
					return true, nil
				}
			}
			return true, fmt.Errorf("权限不足: 工具 %s 缺少集群 %s 命名空间 %s 的资源删除写权限", toolName, c, reqNS)
		}
		for _, perm := range phase4DeleteAnyWritePerms {
			if PrincipalHasClusterPerm(p, c, perm) || principalHasClusterOrNSPerm(p, c, perm) {
				return true, nil
			}
		}
		return true, fmt.Errorf("权限不足: 工具 %s 缺少集群 %s 的资源删除写权限", toolName, c)

	case "k8s_node_operate":
		if dec.isSystem() {
			return true, fmt.Errorf("权限不足: 系统会话(%s)禁止调用交互式 K8s 写工具 %s", dec.SystemKind, toolName)
		}
		if !PrincipalHasClusterPerm(p, c, "cluster.node.write") {
			return true, fmt.Errorf("权限不足: 工具 %s 需要集群 %s 的 cluster.node.write 权限", toolName, c)
		}
		return true, nil

	case "k8s_helm_rollback":
		if dec.isSystem() {
			return true, fmt.Errorf("权限不足: 系统会话(%s)禁止调用交互式 K8s 写工具 %s", dec.SystemKind, toolName)
		}
		targetNS := strings.TrimSpace(reqNS)
		if targetNS == "" {
			targetNS = "default"
		}
		if !dec.CanNamespacePerm(targetNS, "helm.write") {
			return true, fmt.Errorf("权限不足: 工具 %s 需要集群 %s 命名空间 %s 的 helm.write 权限", toolName, c, targetNS)
		}
		return true, nil

	case "k8s_velero_backup":
		if dec.isSystem() {
			return true, fmt.Errorf("权限不足: 系统会话(%s)禁止调用交互式 K8s 写工具 %s", dec.SystemKind, toolName)
		}
		return true, requireNamespaceOrAnyMCPPerm(dec, reqNS, "velero.write", toolName)
	}
	return false, nil
}

func checkPhase4MCPToolScopeOnly(dec *mcpAuthzDecision, toolName, reqNS string) (bool, error) {
	if dec == nil || dec.Scope == nil {
		return false, nil
	}
	switch toolName {
	case "list_namespaces":
		return true, nil
	case "query_namespace_metrics":
		targetNS := strings.TrimSpace(reqNS)
		if targetNS == "" {
			return true, errors.New("参数缺失: query_namespace_metrics 必须指定 namespace")
		}
		if !dec.Scope.AllNamespaces && !stringSliceContains(dec.Scope.AllowedNamespaces, targetNS) {
			return true, fmt.Errorf("权限不足: 当前作用域未授权访问命名空间 %s", targetNS)
		}
		return true, nil
	case "k8s_helm_list", "k8s_velero_list":
		if reqNS != "" && !dec.Scope.AllNamespaces && !stringSliceContains(dec.Scope.AllowedNamespaces, reqNS) {
			return true, fmt.Errorf("权限不足: 当前作用域未授权访问命名空间 %s", reqNS)
		}
		return true, nil
	case "k8s_delete_resource", "k8s_node_operate", "k8s_helm_rollback", "k8s_velero_backup":
		if dec.isSystem() {
			return true, fmt.Errorf("权限不足: 系统会话(%s)禁止调用交互式 K8s 写工具 %s", dec.SystemKind, toolName)
		}
		if toolName == "k8s_helm_rollback" {
			targetNS := strings.TrimSpace(reqNS)
			if targetNS == "" {
				targetNS = "default"
			}
			if !dec.Scope.AllNamespaces && !stringSliceContains(dec.Scope.AllowedNamespaces, targetNS) {
				return true, fmt.Errorf("权限不足: 当前作用域未授权访问命名空间 %s", targetNS)
			}
			return true, nil
		}
		if reqNS != "" && !dec.Scope.AllNamespaces && !stringSliceContains(dec.Scope.AllowedNamespaces, reqNS) {
			return true, fmt.Errorf("权限不足: 当前作用域未授权访问命名空间 %s", reqNS)
		}
		return true, nil
	}
	return false, nil
}

func isMemoryMCPTool(toolName string) bool {
	switch strings.TrimSpace(toolName) {
	case "personal_memory_list", "personal_memory_read", "search_troubleshooting_experience",
		"personal_memory_write", "personal_memory_delete", "propose_troubleshooting_experience":
		return true
	}
	return false
}

func isPersonalMemoryWriteMCPTool(name string) bool {
	switch stripMCPToolPrefix(name) {
	case "personal_memory_write", "personal_memory_delete":
		return true
	}
	return false
}

func appendInteractivePersonalMemoryTools(tools map[string]struct{}, p *store.Principal) {
	if p == nil || strings.TrimSpace(p.User.ID) == "" {
		return
	}
	tools[mcpToolPrefix+"personal_memory_write"] = struct{}{}
	tools[mcpToolPrefix+"personal_memory_delete"] = struct{}{}
}

func isMemoryWriteMCPTool(toolName string) bool {
	switch strings.TrimSpace(toolName) {
	case "personal_memory_write", "personal_memory_delete", "propose_troubleshooting_experience":
		return true
	}
	return false
}

func checkPlanModeMemoryWrite(scope *AgentExecutionScope, toolName string) error {
	if scope != nil &&
		strings.TrimSpace(scope.PermissionMode) == "plan" &&
		isMemoryWriteMCPTool(stripMCPToolPrefix(toolName)) {
		return fmt.Errorf("权限不足: plan 模式禁止调用记忆/经验写工具 %s", toolName)
	}
	return nil
}

// principalHasAgentChatInCluster 判断主体在指定集群（集群级或任一命名空间级，或具备平台级 agent.chat 且拥有该集群授权）是否具备 AI 对话权限。
func principalHasAgentChatInCluster(p *store.Principal, cluster string) bool {
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return true
	}
	if principalHasClusterOrNSPerm(p, cluster, "agent.chat") {
		return true
	}
	if p.HasPlatformPerm("agent.chat") && (strings.TrimSpace(cluster) == "" || p.AllClustersAllowed() || PrincipalHasAnyClusterGrant(p, cluster)) {
		return true
	}
	return false
}
