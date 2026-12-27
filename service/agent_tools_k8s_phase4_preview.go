package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
)

// buildPhase4K8sToolPreview 为交互式 K8s 写工具（资源删除、节点运维、Helm 回滚、Velero 备份）生成结构化风险评估、DryRun 校验与 Diff 预览。
func buildPhase4K8sToolPreview(ctx context.Context, p *store.Principal, bareTool, cluster, ns string, toolInput map[string]any, resp *K8sToolPreviewResponse) (*K8sToolPreviewResponse, bool) {
	switch bareTool {
	case "k8s_delete_resource":
		kind := getInputString(toolInput, "kind")
		apiVer := getInputString(toolInput, "api_version")
		name := getInputString(toolInput, "name")
		resp.Kind = firstNonEmptyTrimmed(kind, "Resource")
		resp.Name = name
		resp.Summary = fmt.Sprintf("删除 %s %s/%s", resp.Kind, ns, name)
		spec, specErr := resolvePhase4DeleteSpec(kind, apiVer)
		if specErr != nil {
			resp.Blocked = true
			resp.BlockReason = specErr.Error()
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, specErr.Error())
			return resp, true
		}
		var client kubernetes.Interface
		if !spec.IsCR {
			c, cerr := K8s.GetClient(cluster)
			if cerr != nil || c == nil {
				resp.DryRunError = fmt.Sprintf("获取集群客户端失败: %v", cerr)
				return resp, true
			}
			client = c
		}
		target, err := inspectPhase4DeleteTarget(ctx, client, nil, p, cluster, kind, apiVer, ns, name)
		if err != nil {
			resp.Blocked = true
			resp.BlockReason = err.Error()
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, err.Error())
			return resp, true
		}
		resp.Kind = target.Spec.Kind
		resp.Namespace = target.Namespace
		resp.Name = target.Name
		resp.Summary = fmt.Sprintf("删除 %s %s", target.Spec.Kind, firstNonEmptyTrimmed(target.Namespace+"/"+target.Name, target.Name))
		if target.Namespace == "" {
			resp.Summary = fmt.Sprintf("删除集群级 %s %s", target.Spec.Kind, target.Name)
			resp.RiskLevel = "high"
		}
		if target.Spec.Kind == "PersistentVolumeClaim" {
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, "删除 PVC 可能导致持久化存储数据丢失")
		}
		resp.ManagedBy = detectManagedByDrift(target.Meta)
		resp.Warnings = buildInteractiveWarnings(target.Namespace, resp.ManagedBy)
		resp.setDryRunResult(executePhase4Delete(ctx, client, target, true))
		return resp, true

	case "k8s_node_operate":
		nodeName := getInputString(toolInput, "node")
		op := strings.ToLower(getInputString(toolInput, "operation"))
		resp.Kind = "Node"
		resp.Namespace = ""
		resp.Name = nodeName
		resp.Summary = fmt.Sprintf("节点操作 %s (%s)", op, nodeName)
		if p != nil && !p.IsSuperAdmin && !p.Breakglass && !PrincipalHasClusterPerm(p, NormalizeClusterForRBAC(cluster), "cluster.node.write") {
			resp.Blocked = true
			resp.BlockReason = fmt.Sprintf("权限不足: 需要集群 %s 的 cluster.node.write 权限", cluster)
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, resp.BlockReason)
			return resp, true
		}
		client, cerr := K8s.GetClient(cluster)
		if cerr != nil || client == nil {
			resp.DryRunError = fmt.Sprintf("获取集群客户端失败: %v", cerr)
			return resp, true
		}
		rmBool, _ := toolInput["remove"].(bool)
		in := agentK8sNodeOperateInput{
			Node:         nodeName,
			Operation:    op,
			TaintKey:     getInputString(toolInput, "taint_key"),
			TaintValue:   getInputString(toolInput, "taint_value"),
			TaintEffect:  getInputString(toolInput, "taint_effect"),
			Remove:       rmBool,
			Labels:       getInputStringMap(toolInput, "labels"),
			RemoveLabels: getInputStringSlice(toolInput, "remove_labels"),
		}
		prep, err := preparePhase4NodeOperation(ctx, client, in, nil)
		if err != nil {
			resp.Blocked = true
			resp.BlockReason = err.Error()
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, err.Error())
			return resp, true
		}
		resp.Summary = prep.Summary
		resp.Diff = prep.Diff
		if op == "cordon" || op == "taint" || prep.IsControlPlane {
			resp.RiskLevel = "high"
		}
		if prep.IsControlPlane {
			resp.Warnings = append(resp.Warnings, "目标节点为 K8s 控制面节点，请谨慎确认")
		}
		_, err = client.CoreV1().Nodes().Update(ctx, prep.Updated, metav1.UpdateOptions{DryRun: []string{metav1.DryRunAll}})
		resp.setDryRunResult(err)
		return resp, true

	case "k8s_helm_rollback":
		relName := getInputString(toolInput, "release_name")
		rev, hasRev := getInputInt64(toolInput, "revision")
		resp.Kind = "HelmRelease"
		resp.Name = relName
		resp.Summary = fmt.Sprintf("回滚 Helm Release %s/%s 至 v%d", ns, relName, rev)
		if ns == "" || relName == "" || !hasRev || rev <= 0 {
			resp.Blocked = true
			resp.BlockReason = "namespace、release_name 必填且 revision 必须大于 0"
			resp.RiskLevel = "high"
			return resp, true
		}
		if p != nil && !p.IsSuperAdmin && !p.Breakglass && !PrincipalHasNamespacePerm(p, NormalizeClusterForRBAC(cluster), ns, "helm.write") {
			resp.Blocked = true
			resp.BlockReason = fmt.Sprintf("权限不足: 需要集群 %s 命名空间 %s 的 helm.write 权限", cluster, ns)
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, resp.BlockReason)
			return resp, true
		}
		if isKubeaSelfProtectedHelmRelease(ns, relName, nil) {
			resp.Blocked = true
			resp.BlockReason = fmt.Sprintf("安全策略拦截: 禁止回滚 KubeZhiwei 控制面或 kubea-system Release (%s/%s)", ns, relName)
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, resp.BlockReason)
			return resp, true
		}
		client, cerr := K8s.GetClient(cluster)
		if cerr != nil || client == nil {
			resp.DryRunError = fmt.Sprintf("获取集群客户端失败: %v", cerr)
			return resp, true
		}
		detail, err := Helm.GetReleaseDetail(client, ns, relName)
		if err != nil {
			resp.Blocked = true
			resp.BlockReason = err.Error()
			resp.RiskLevel = "high"
			return resp, true
		}
		if isKubeaSelfProtectedHelmRelease(ns, relName, detail) {
			resp.Blocked = true
			resp.BlockReason = fmt.Sprintf("安全策略拦截: 禁止回滚 KubeZhiwei 自身管理的 Helm Release (%s/%s)", ns, relName)
			resp.RiskLevel = "high"
			return resp, true
		}
		var targetSummary *HelmReleaseSummary
		for i := range detail.History {
			if int64(detail.History[i].Revision) == rev {
				targetSummary = &detail.History[i]
				break
			}
		}
		if targetSummary == nil {
			resp.Blocked = true
			resp.BlockReason = fmt.Sprintf("未找到 Release %s/%s 的历史版本 revision %d", ns, relName, rev)
			resp.RiskLevel = "high"
			return resp, true
		}
		resp.Summary = fmt.Sprintf("回滚 Helm Release %s/%s（v%d → v%d）", ns, relName, detail.Revision, rev)
		resp.Diff = truncatePreviewDiff(UnifiedTextDiff(
			fmt.Sprintf("%s (v%d)", relName, detail.Revision),
			fmt.Sprintf("%s (v%d)", relName, rev),
			fmt.Sprintf("revision: %d\nchart: %s:%s\nappVersion: %s\n", detail.Revision, detail.Chart, detail.ChartVersion, detail.AppVersion),
			fmt.Sprintf("revision: %d\nchart: %s:%s\nappVersion: %s\n", targetSummary.Revision, targetSummary.Chart, targetSummary.ChartVersion, targetSummary.AppVersion),
		))
		resp.Warnings = buildInteractiveWarnings(ns, nil, "仅比较 Helm 历史版本，未对集群资源执行 Dry-Run。")
		return resp, true

	case "k8s_velero_backup":
		rawNS := getInputStringSlice(toolInput, "included_namespaces")
		resp.Kind = "VeleroBackup"
		resp.Name = strings.Join(rawNS, ",")
		resp.Summary = fmt.Sprintf("创建 Velero 按需备份（命名空间: %s）", strings.Join(rawNS, ", "))
		namespaces, err := normalizeAndAuthorizeVeleroBackupNamespaces(nil, p, cluster, rawNS)
		if err != nil {
			resp.Blocked = true
			resp.BlockReason = err.Error()
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, err.Error())
			return resp, true
		}
		resp.Name = strings.Join(namespaces, ",")
		for _, item := range namespaces {
			if item == "*" {
				resp.RiskLevel = "high"
				resp.Warnings = append(resp.Warnings, "将备份集群全部命名空间 (*)")
			} else if isInteractiveHighRiskNamespace(item) {
				resp.SystemNamespace = true
				resp.RiskLevel = "high"
			}
		}
		ttlVal, _ := getInputInt64(toolInput, "ttl_hours")
		ttlHours, err := normalizeVeleroBackupTTLHours(int(ttlVal))
		if err != nil {
			resp.Blocked = true
			resp.BlockReason = err.Error()
			return resp, true
		}
		fsVal, _ := toolInput["fs_backup"].(bool)
		loc := getInputString(toolInput, "storage_location")
		dyn, err := veleroDynClientFactory(cluster)
		if err != nil {
			resp.DryRunError = fmt.Sprintf("初始化 Velero 客户端失败: %v", err)
			return resp, true
		}
		if dyn == nil {
			resp.DryRunError = "Velero 客户端不可用"
			return resp, true
		}
		obj := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "velero.io/v1",
			"kind":       "Backup",
			"metadata":   map[string]interface{}{"name": "ai-backup-dryrun", "namespace": config.VeleroNamespace},
			"spec":       buildBackupSpecMap(namespaces, ttlHours, fsVal, loc),
		}}
		_, err = dyn.Resource(veleroBackupGVR).Namespace(config.VeleroNamespace).Create(ctx, obj, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
		resp.setDryRunResult(err)
		return resp, true
	}
	return resp, false
}
