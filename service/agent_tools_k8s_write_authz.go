package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/utils/pointer"
	syaml "sigs.k8s.io/yaml"
)

var k8sWriteMCPToolPerms = map[string]string{
	"k8s_rollout_restart":       "workload.write",
	"k8s_scale_workload":        "workload.write",
	"k8s_rollback_workload":     "workload.write",
	"k8s_delete_pod":            "pod.write",
	"k8s_patch_configmap":       "configmap.write",
	"k8s_apply_yaml":            "apply.yaml",
	"k8s_prepare_secret_update": "secret.write",
}

func stripMCPToolPrefix(toolName string) string {
	return strings.TrimPrefix(strings.TrimSpace(toolName), mcpToolPrefix)
}

func isInteractiveK8sWriteMCPTool(toolName string) bool {
	clean := stripMCPToolPrefix(toolName)
	_, ok := k8sWriteMCPToolPerms[clean]
	return ok || isPhase4K8sWriteMCPTool(clean)
}

func addK8sWriteSuperAdminMCPTools(add func(...string)) {
	add(
		"get_secret_metadata",
		"k8s_rollout_restart",
		"k8s_scale_workload",
		"k8s_rollback_workload",
		"k8s_delete_pod",
		"k8s_patch_configmap",
		"k8s_apply_yaml",
		"k8s_prepare_secret_update",
	)
	addPhase4WriteSuperAdminMCPTools(add)
}

func addK8sWriteAllowedMCPTools(p *store.Principal, scopeClusters []string, add func(...string)) {
	if p == nil {
		return
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "secret.read") {
		add("get_secret_metadata")
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "workload.write") {
		add("k8s_rollout_restart", "k8s_scale_workload", "k8s_rollback_workload")
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "pod.write") {
		add("k8s_delete_pod")
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "configmap.write") {
		add("k8s_patch_configmap")
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "apply.yaml") ||
		principalHasClusterOrNSPermAcross(p, scopeClusters, "cluster.crd.write") {
		add("k8s_apply_yaml")
	}
	if principalHasClusterOrNSPermAcross(p, scopeClusters, "secret.write") {
		add("k8s_prepare_secret_update")
	}
}

func checkK8sWriteMCPToolPolicy(_ context.Context, dec *mcpAuthzDecision, toolName, reqNS string) error {
	if dec == nil || dec.Scope == nil {
		return errors.New("权限不足: 缺少执行作用域")
	}
	if dec.isSystem() {
		return fmt.Errorf("权限不足: 系统会话(%s)禁止调用交互式 K8s 写工具 %s", dec.SystemKind, toolName)
	}
	if dec.IsSuperAdmin {
		return nil
	}
	p := dec.Principal
	c := dec.EffCluster
	if toolName == "k8s_apply_yaml" {
		if reqNS != "" {
			if !dec.CanNamespacePerm(reqNS, "apply.yaml") && !dec.CanClusterPerm("cluster.crd.write") {
				return fmt.Errorf("权限不足: 工具 %s 需要集群 %s 命名空间 %s 的 apply.yaml 或 cluster.crd.write 权限", toolName, c, reqNS)
			}
			return nil
		}
		if !principalHasClusterOrNSPerm(p, c, "apply.yaml") && !PrincipalHasClusterPerm(p, c, "cluster.crd.write") {
			return fmt.Errorf("权限不足: 工具 %s 缺少集群 %s 的 apply.yaml 或 cluster.crd.write 权限", toolName, c)
		}
		return nil
	}
	perm, ok := k8sWriteMCPToolPerms[toolName]
	if !ok {
		return fmt.Errorf("权限不足: 未识别的 K8s 写工具 %s", toolName)
	}
	targetNS := strings.TrimSpace(reqNS)
	if targetNS == "" {
		targetNS = "default"
	}
	if !dec.CanNamespacePerm(targetNS, perm) {
		return fmt.Errorf("权限不足: 工具 %s 需要集群 %s 命名空间 %s 的 %s 权限", toolName, c, targetNS, perm)
	}
	return nil
}

func checkK8sWriteMCPToolScopeOnly(dec *mcpAuthzDecision, toolName, reqNS string) error {
	if dec == nil || dec.Scope == nil {
		return errors.New("权限不足: 缺少执行作用域")
	}
	if dec.isSystem() {
		return fmt.Errorf("权限不足: 系统会话(%s)禁止调用交互式 K8s 写工具 %s", dec.SystemKind, toolName)
	}
	if dec.IsSuperAdmin {
		return nil
	}
	if toolName == "k8s_apply_yaml" {
		if reqNS != "" && !dec.Scope.AllNamespaces && !stringSliceContains(dec.Scope.AllowedNamespaces, reqNS) {
			return fmt.Errorf("权限不足: 当前作用域未授权访问命名空间 %s", reqNS)
		}
		return nil
	}
	targetNS := strings.TrimSpace(reqNS)
	if targetNS == "" {
		targetNS = "default"
	}
	if !dec.Scope.AllNamespaces && !stringSliceContains(dec.Scope.AllowedNamespaces, targetNS) {
		return fmt.Errorf("权限不足: 当前作用域未授权访问命名空间 %s", targetNS)
	}
	return nil
}

func authorizeK8sApplyDocsForDecision(dec *mcpAuthzDecision, docs []*unstructured.Unstructured, mapper meta.RESTMapper, defaultNS string) error {
	if dec == nil || dec.Scope == nil {
		return nil
	}
	if dec.isSystem() {
		return fmt.Errorf("权限不足: 系统会话(%s)禁止调用 k8s_apply_yaml", dec.SystemKind)
	}
	if dec.IsSuperAdmin {
		return nil
	}
	fallbackNS := strings.TrimSpace(defaultNS)
	if fallbackNS == "" {
		fallbackNS = "default"
	}
	for idx, obj := range docs {
		if obj == nil {
			continue
		}
		gvk := obj.GroupVersionKind()
		if isApplyDocClusterScoped(obj, mapper) || strings.EqualFold(strings.TrimSpace(gvk.Group), "apiextensions.k8s.io") {
			if dec.Principal != nil {
				if !dec.CanClusterPerm("cluster.crd.write") {
					return fmt.Errorf("权限不足: 第 %d 个集群级/CRD 资源 (%s/%s) 需要集群 %s 的 cluster.crd.write 权限",
						idx+1, obj.GetKind(), obj.GetName(), dec.EffCluster)
				}
			} else if !dec.Scope.AllNamespaces {
				return fmt.Errorf("权限不足: 第 %d 个集群级/CRD 资源 (%s/%s) 超出当前命名空间作用域", idx+1, obj.GetKind(), obj.GetName())
			}
			continue
		}
		targetNS := strings.TrimSpace(obj.GetNamespace())
		if targetNS == "" {
			targetNS = fallbackNS
		}
		if dec.Principal != nil {
			if !dec.CanNamespacePerm(targetNS, "apply.yaml") {
				return fmt.Errorf("权限不足: 第 %d 个资源 (%s/%s) 目标命名空间 %s 需要集群 %s 的 apply.yaml 权限",
					idx+1, obj.GetKind(), obj.GetName(), targetNS, dec.EffCluster)
			}
		} else if !dec.Scope.AllNamespaces && !stringSliceContains(dec.Scope.AllowedNamespaces, targetNS) {
			return fmt.Errorf("权限不足: 第 %d 个资源 (%s/%s) 目标命名空间 %s 未在作用域中授权", idx+1, obj.GetKind(), obj.GetName(), targetNS)
		}
	}
	return nil
}

func authorizeK8sApplyDocsForPrincipal(p *store.Principal, cluster string, docs []*unstructured.Unstructured, mapper meta.RESTMapper, defaultNS string) error {
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return nil
	}
	norm := NormalizeClusterForRBAC(cluster)
	fallbackNS := strings.TrimSpace(defaultNS)
	if fallbackNS == "" {
		fallbackNS = "default"
	}
	for idx, obj := range docs {
		if obj == nil {
			continue
		}
		gvk := obj.GroupVersionKind()
		if isApplyDocClusterScoped(obj, mapper) || strings.EqualFold(strings.TrimSpace(gvk.Group), "apiextensions.k8s.io") {
			if !PrincipalHasClusterPerm(p, norm, "cluster.crd.write") {
				return fmt.Errorf("权限不足: 第 %d 个集群级/CRD 资源 (%s/%s) 需要 cluster.crd.write 权限",
					idx+1, obj.GetKind(), obj.GetName())
			}
			continue
		}
		targetNS := strings.TrimSpace(obj.GetNamespace())
		if targetNS == "" {
			targetNS = fallbackNS
		}
		if !PrincipalHasNamespacePerm(p, norm, targetNS, "apply.yaml") {
			return fmt.Errorf("权限不足: 第 %d 个资源 (%s/%s) 目标命名空间 %s 需要 apply.yaml 权限",
				idx+1, obj.GetKind(), obj.GetName(), targetNS)
		}
	}
	return nil
}

// ----- 共用护栏、YAML 多文档预检与 UI Dry-Run 预览引擎 -----

func isInteractiveHighRiskNamespace(ns string) bool {
	return IsSystemProtectedNamespace(ns)
}

func detectManagedByDrift(meta metav1.ObjectMeta) *K8sManagedByInfo {
	labels := meta.Labels
	ann := meta.Annotations
	if strings.EqualFold(strings.TrimSpace(labels["app.kubernetes.io/managed-by"]), "Helm") ||
		strings.TrimSpace(ann["meta.helm.sh/release-name"]) != "" {
		rel := firstNonEmptyTrimmed(ann["meta.helm.sh/release-name"], labels["helm.sh/chart"], labels["app.kubernetes.io/instance"], meta.Name)
		return &K8sManagedByInfo{
			Tool:    "Helm",
			Release: rel,
			Warning: fmt.Sprintf("该资源由 Helm Release(%s) 托管，直接变更可能在下次 Helm upgrade 时产生配置漂移", rel),
		}
	}
	if inst := strings.TrimSpace(labels["argocd.argoproj.io/instance"]); inst != "" || strings.TrimSpace(ann["argocd.argoproj.io/tracking-id"]) != "" {
		rel := firstNonEmptyTrimmed(inst, ann["argocd.argoproj.io/tracking-id"], meta.Name)
		return &K8sManagedByInfo{
			Tool:    "ArgoCD",
			Release: rel,
			Warning: fmt.Sprintf("该资源由 ArgoCD(%s) 托管，直接变更可能触发 OutOfSync 或被自动同步覆盖", rel),
		}
	}
	if fluxName := firstNonEmptyTrimmed(labels["helm.toolkit.fluxcd.io/name"], labels["kustomize.toolkit.fluxcd.io/name"]); fluxName != "" {
		return &K8sManagedByInfo{
			Tool:    "Flux",
			Release: fluxName,
			Warning: fmt.Sprintf("该资源由 Flux(%s) 托管，直接变更可能被控制器 Reconcile 覆盖", fluxName),
		}
	}
	return nil
}

func isProtectedKubeaObjectMeta(labels ...map[string]string) bool {
	for _, lbl := range labels {
		if isProtectedKubeaLabels(lbl) {
			return true
		}
	}
	return false
}

func truncatePreviewDiff(diff string) string {
	if len(diff) <= maxPreviewDiffBytes {
		return diff
	}
	const marker = "\n... [diff truncated]"
	limit := maxPreviewDiffBytes - len(marker)
	if limit < 0 {
		limit = 0
	}
	for limit > 0 && (diff[limit]&0xC0) == 0x80 {
		limit--
	}
	return diff[:limit] + marker
}

func normalizeK8sWorkloadKind(raw string, allowDaemonSet bool) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "deployment", "deployments", "deploy":
		return "Deployment", nil
	case "statefulset", "statefulsets", "sts":
		return "StatefulSet", nil
	case "daemonset", "daemonsets", "ds":
		if allowDaemonSet {
			return "DaemonSet", nil
		}
		return "", fmt.Errorf("DaemonSet 不支持扩缩容副本数")
	default:
		if allowDaemonSet {
			return "", fmt.Errorf("不支持的工作负载类型 %q（支持 Deployment / StatefulSet / DaemonSet）", raw)
		}
		return "", fmt.Errorf("不支持的工作负载类型 %q（支持 Deployment / StatefulSet）", raw)
	}
}

func buildInteractiveWarnings(ns string, managedBy *K8sManagedByInfo, extra ...string) []string {
	warnings := make([]string, 0, 2+len(extra))
	if isInteractiveHighRiskNamespace(ns) {
		warnings = append(warnings, fmt.Sprintf("目标命名空间 %s 属于系统关键命名空间，请谨慎确认影响范围", ns))
	}
	if managedBy != nil {
		warnings = append(warnings, managedBy.Warning)
	}
	for _, w := range extra {
		if strings.TrimSpace(w) != "" {
			warnings = append(warnings, w)
		}
	}
	return warnings
}

type preparedApplyDoc struct {
	Obj        *unstructured.Unstructured
	RI         dynamic.ResourceInterface
	Kind       string
	Namespace  string
	PatchBytes []byte
	Exists     bool
}

type preparedAgentApplyBatch struct {
	Docs            []preparedApplyDoc
	Diff            string
	SystemNamespace bool
	ManagedBy       *K8sManagedByInfo
	Warnings        []string
	DryRunOK        bool
	DryRunError     string
}

func parseAgentApplyDocs(yamlText string) ([]*unstructured.Unstructured, error) {
	reader := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(yamlText)))
	docs := make([]*unstructured.Unstructured, 0)
	for {
		doc, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取 YAML 文档失败: %v", err)
		}
		trimmed := bytes.TrimSpace(doc)
		if len(trimmed) == 0 {
			continue
		}
		jsonBytes, err := syaml.YAMLToJSON(trimmed)
		if err != nil {
			return nil, fmt.Errorf("解析 YAML 失败: %v", err)
		}
		if string(jsonBytes) == "null" {
			continue
		}
		obj := &unstructured.Unstructured{}
		if err := obj.UnmarshalJSON(jsonBytes); err != nil {
			return nil, fmt.Errorf("解析 YAML 对象失败: %v", err)
		}
		docs = append(docs, obj)
	}
	if len(docs) == 0 {
		return nil, fmt.Errorf("YAML 内容为空，未包含有效 K8s 资源文档")
	}
	return docs, nil
}

func prepareAgentApplyDocs(
	ctx context.Context,
	dyn dynamic.Interface,
	mapper meta.RESTMapper,
	dec *mcpAuthzDecision,
	p *store.Principal,
	cluster, yamlText, defaultNS string,
) (*preparedAgentApplyBatch, error) {
	objs, err := parseAgentApplyDocs(yamlText)
	if err != nil {
		return nil, err
	}
	fallbackNS := strings.TrimSpace(defaultNS)
	if fallbackNS == "" {
		fallbackNS = "default"
	}

	for _, obj := range objs {
		gvk := obj.GroupVersionKind()
		if gvk.Kind == "" || gvk.Version == "" {
			return nil, fmt.Errorf("无法解析资源的 apiVersion/kind")
		}
		if strings.TrimSpace(obj.GetName()) == "" {
			return nil, fmt.Errorf("资源 %s 的 metadata.name 不能为空", gvk.Kind)
		}
		if strings.EqualFold(gvk.Kind, "Secret") {
			return nil, fmt.Errorf("安全策略拦截: 禁止通过 k8s_apply_yaml 写入 Secret (%s)，请改用带外安全表单工具 k8s_prepare_secret_update", obj.GetName())
		}
		if isForbiddenApplyGVK(gvk) {
			return nil, fmt.Errorf("安全策略拦截: 禁止通过通用 YAML 接口操作 %s 资源", gvk.String())
		}
		if isSelfProtectedKubeaObject(obj) {
			return nil, fmt.Errorf("安全策略拦截: 不允许操作带 kubea 自保护标签的平台对象 (%s/%s)", gvk.Kind, obj.GetName())
		}
	}

	if dec != nil {
		if err := authorizeK8sApplyDocsForDecision(dec, objs, mapper, fallbackNS); err != nil {
			return nil, err
		}
	} else if p != nil {
		if err := authorizeK8sApplyDocsForPrincipal(p, cluster, objs, mapper, fallbackNS); err != nil {
			return nil, err
		}
	}

	prepared := make([]preparedApplyDoc, 0, len(objs))
	warnings := make([]string, 0)
	var firstManaged *K8sManagedByInfo
	sysNS := false
	var diffBuilder strings.Builder
	dryRunOK := true
	dryRunErr := ""

	for _, obj := range objs {
		gvk := obj.GroupVersionKind()
		mapping, merr := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if merr != nil {
			return nil, fmt.Errorf("无法映射资源类型 %s: %v", gvk.String(), merr)
		}
		namespaced := mapping.Scope.Name() != meta.RESTScopeNameRoot
		targetNS := ""
		if namespaced {
			if strings.TrimSpace(obj.GetNamespace()) == "" {
				obj.SetNamespace(fallbackNS)
			}
			targetNS = obj.GetNamespace()
			if isInteractiveHighRiskNamespace(targetNS) {
				sysNS = true
				warnings = append(warnings, fmt.Sprintf("文档 %s/%s 目标命名空间 %s 属于系统关键命名空间", gvk.Kind, obj.GetName(), targetNS))
			}
		}

		patchBytes, merr := obj.MarshalJSON()
		if merr != nil {
			return nil, fmt.Errorf("序列化 %s/%s 失败: %v", gvk.Kind, obj.GetName(), merr)
		}
		var ri dynamic.ResourceInterface
		if namespaced {
			ri = dyn.Resource(mapping.Resource).Namespace(targetNS)
		} else {
			ri = dyn.Resource(mapping.Resource)
		}

		existing, getErr := ri.Get(ctx, obj.GetName(), metav1.GetOptions{})
		exists := getErr == nil
		if exists {
			if isSelfProtectedKubeaObject(existing) {
				return nil, fmt.Errorf("安全策略拦截: 不允许修改带 kubea 自保护标签的现存平台对象 (%s/%s)", gvk.Kind, obj.GetName())
			}
			metaObj := metav1.ObjectMeta{Name: existing.GetName(), Namespace: existing.GetNamespace(), Labels: existing.GetLabels(), Annotations: existing.GetAnnotations()}
			if mb := detectManagedByDrift(metaObj); mb != nil {
				if firstManaged == nil {
					firstManaged = mb
				}
				warnings = append(warnings, mb.Warning)
			}
		}

		beforeText := marshalUnstructuredForDiff(existing)
		dryObj, derr := ri.Patch(ctx, obj.GetName(), types.ApplyPatchType, patchBytes,
			metav1.PatchOptions{FieldManager: k8sAgentFieldManager, Force: pointer.Bool(true), DryRun: []string{metav1.DryRunAll}})
		var afterText string
		if derr != nil {
			dryRunOK = false
			if dryRunErr == "" {
				dryRunErr = fmt.Sprintf("%s/%s: %v", gvk.Kind, obj.GetName(), derr)
			}
			afterText = marshalUnstructuredForDiff(obj)
		} else if dryObj != nil {
			afterText = marshalUnstructuredForDiff(dryObj)
		} else {
			afterText = marshalUnstructuredForDiff(obj)
		}

		if docDiff := UnifiedTextDiff(fmt.Sprintf("%s/%s (before)", gvk.Kind, obj.GetName()), fmt.Sprintf("%s/%s (after)", gvk.Kind, obj.GetName()), beforeText, afterText); docDiff != "" {
			if diffBuilder.Len() > 0 {
				diffBuilder.WriteByte('\n')
			}
			diffBuilder.WriteString(docDiff)
		}

		prepared = append(prepared, preparedApplyDoc{
			Obj: obj, RI: ri, Kind: gvk.Kind, Namespace: targetNS, PatchBytes: patchBytes, Exists: exists,
		})
	}

	return &preparedAgentApplyBatch{
		Docs: prepared, Diff: truncatePreviewDiff(diffBuilder.String()),
		SystemNamespace: sysNS, ManagedBy: firstManaged, Warnings: warnings,
		DryRunOK: dryRunOK, DryRunError: dryRunErr,
	}, nil
}

func marshalUnstructuredForDiff(obj *unstructured.Unstructured) string {
	if obj == nil {
		return ""
	}
	clean := obj.DeepCopy()
	unstructured.RemoveNestedField(clean.Object, "metadata", "managedFields")
	unstructured.RemoveNestedField(clean.Object, "metadata", "resourceVersion")
	unstructured.RemoveNestedField(clean.Object, "metadata", "uid")
	unstructured.RemoveNestedField(clean.Object, "status")
	b, _ := syaml.Marshal(clean.Object)
	return string(b)
}

// K8sToolPreviewRequest 决策卡片预检请求
type K8sToolPreviewRequest struct {
	SessionID string         `json:"session_id"`
	ToolName  string         `json:"tool_name"`
	ToolInput map[string]any `json:"tool_input"`
	Cluster   string         `json:"cluster"`
}

// HostExecPreviewTarget 描述 host_exec 决策卡预检解析出的规范主机资产与拨号账号。
type HostExecPreviewTarget struct {
	HostID      string `json:"host_id,omitempty"`
	HostName    string `json:"host_name,omitempty"`
	IP          string `json:"ip,omitempty"`
	SSHUser     string `json:"ssh_user,omitempty"`
	Sensitivity string `json:"sensitivity,omitempty"`
	ClusterName string `json:"cluster_name,omitempty"`
}

// K8sToolPreviewResponse 决策卡片预检响应（所有切片字段保证非 nil）
type K8sToolPreviewResponse struct {
	Supported          bool                   `json:"supported"`
	RiskLevel          string                 `json:"risk_level"`
	RiskReasons        []string               `json:"risk_reasons"`
	Warnings           []string               `json:"warnings"`
	Blocked            bool                   `json:"blocked"`
	BlockReason        string                 `json:"block_reason"`
	SystemNamespace    bool                   `json:"system_namespace"`
	SingleApprovalOnly bool                   `json:"single_approval_only"`
	Cluster            string                 `json:"cluster"`
	Namespace          string                 `json:"namespace"`
	Kind               string                 `json:"kind"`
	Name               string                 `json:"name"`
	Summary            string                 `json:"summary"`
	ManagedBy          *K8sManagedByInfo      `json:"managed_by,omitempty"`
	DryRunOK           bool                   `json:"dry_run_ok"` // 仅实际预演通过时为 true，为 false 且无错误表示未执行。
	DryRunError        string                 `json:"dry_run_error"`
	Diff               string                 `json:"diff"`
	HostTarget         *HostExecPreviewTarget `json:"host_target,omitempty"`
	ShellInspection    *ShellInspectionReport `json:"shell_inspection,omitempty"`
}

func (resp *K8sToolPreviewResponse) setDryRunResult(err error) {
	resp.DryRunOK = err == nil
	if err != nil {
		resp.DryRunError = err.Error()
	}
}

func getInputString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprintf("%v", v))
}

func getInputInt64(m map[string]any, key string) (int64, bool) {
	if m == nil {
		return 0, false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case json.Number:
		parsed, err := n.Int64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

func getInputStringMap(m map[string]any, key string) map[string]string {
	out := make(map[string]string)
	if m == nil {
		return out
	}
	raw, ok := m[key].(map[string]any)
	if !ok {
		return out
	}
	for k, v := range raw {
		out[k] = fmt.Sprintf("%v", v)
	}
	return out
}

func getInputStringSlice(m map[string]any, key string) []string {
	out := make([]string, 0)
	if m == nil {
		return out
	}
	raw, ok := m[key].([]any)
	if !ok {
		return out
	}
	for _, item := range raw {
		if s := strings.TrimSpace(fmt.Sprintf("%v", item)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// BuildK8sToolPreview 为待确认的交互式工具生成结构化风险评级、Dry-Run 校验、Unified Diff 与 Drift 告警。
func BuildK8sToolPreview(ctx context.Context, p *store.Principal, req K8sToolPreviewRequest) (*K8sToolPreviewResponse, error) {
	bareTool := stripMCPToolPrefix(req.ToolName)
	resp := &K8sToolPreviewResponse{
		Supported:   false,
		RiskLevel:   "low",
		RiskReasons: []string{},
		Warnings:    []string{},
	}

	if bareTool == "host_exec" {
		return buildHostExecToolPreview(p, req.ToolInput, resp), nil
	}

	if !isInteractiveK8sWriteMCPTool(bareTool) {
		return resp, nil
	}

	explicitCluster := firstNonEmptyTrimmed(req.Cluster, getInputString(req.ToolInput, "cluster"))
	cluster, err := resolveK8sOpsCluster(p, explicitCluster, req.SessionID)
	if err != nil {
		return nil, err
	}

	ns := firstNonEmptyTrimmed(getInputString(req.ToolInput, "namespace"), getInputString(req.ToolInput, "default_namespace"))
	name := getInputString(req.ToolInput, "name")
	kind := getInputString(req.ToolInput, "kind")

	resp.Supported = true
	resp.SingleApprovalOnly = true
	resp.Cluster = cluster
	resp.Namespace = ns
	resp.Kind = kind
	resp.Name = name
	resp.RiskLevel = "medium"

	if isInteractiveHighRiskNamespace(ns) {
		resp.SystemNamespace = true
		resp.RiskLevel = "high"
		resp.RiskReasons = append(resp.RiskReasons, fmt.Sprintf("目标位于系统受保护命名空间 %s", ns))
	}

	if p != nil && !p.IsSuperAdmin && !p.Breakglass && bareTool != "k8s_apply_yaml" && !isPhase4K8sWriteMCPTool(bareTool) {
		perm := k8sWriteMCPToolPerms[bareTool]
		targetNS := ns
		if targetNS == "" {
			targetNS = "default"
		}
		if !PrincipalHasNamespacePerm(p, cluster, targetNS, perm) {
			resp.Blocked = true
			resp.BlockReason = fmt.Sprintf("权限不足: 需要集群 %s 命名空间 %s 的 %s 权限", cluster, targetNS, perm)
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, resp.BlockReason)
			return resp, nil
		}
	}

	kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	switch bareTool {
	case "k8s_apply_yaml":
		yamlText := getInputString(req.ToolInput, "yaml")
		resp.Kind = "YAML"
		resp.Summary = "多文档 YAML Server-Side Apply（Dry-Run 预览）"
		if yamlText == "" {
			resp.Blocked = true
			resp.BlockReason = "yaml 内容不能为空"
			return resp, nil
		}
		dyn, mapper, derr := k8sApplyClientFactory(cluster)
		if derr != nil {
			resp.DryRunError = derr.Error()
			return resp, nil
		}
		batch, berr := prepareAgentApplyDocs(kctx, dyn, mapper, nil, p, cluster, yamlText, ns)
		if berr != nil {
			resp.Blocked = true
			resp.BlockReason = berr.Error()
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, berr.Error())
			return resp, nil
		}
		resp.DryRunOK = batch.DryRunOK
		resp.DryRunError = batch.DryRunError
		resp.Diff = batch.Diff
		resp.ManagedBy = batch.ManagedBy
		if batch.SystemNamespace {
			resp.SystemNamespace = true
			resp.RiskLevel = "high"
		}
		resp.Warnings = append(resp.Warnings, batch.Warnings...)
		if len(batch.Docs) == 1 {
			resp.Kind = batch.Docs[0].Kind
			resp.Name = batch.Docs[0].Obj.GetName()
			resp.Namespace = batch.Docs[0].Namespace
		} else {
			resp.Name = fmt.Sprintf("%d 个资源文档", len(batch.Docs))
		}
		return resp, nil

	case "k8s_prepare_secret_update":
		resp.Kind = "Secret"
		resp.Summary = fmt.Sprintf("带外零明文更新 Secret %s/%s", ns, name)
		return resp, nil
	}

	if p4Resp, handled := buildPhase4K8sToolPreview(kctx, p, bareTool, cluster, ns, req.ToolInput, resp); handled {
		if p4Resp.ManagedBy != nil && p4Resp.RiskLevel == "low" {
			p4Resp.RiskLevel = "medium"
		}
		return p4Resp, nil
	}

	client, cerr := K8s.GetClient(cluster)
	if cerr != nil || client == nil {
		resp.DryRunError = fmt.Sprintf("获取集群客户端失败: %v", cerr)
		return resp, nil
	}

	switch bareTool {
	case "k8s_rollout_restart":
		normKind, kerr := normalizeK8sWorkloadKind(kind, true)
		if kerr != nil {
			resp.Blocked = true
			resp.BlockReason = kerr.Error()
			return resp, nil
		}
		resp.Kind = normKind
		resp.Summary = fmt.Sprintf("滚动重启 %s %s/%s", normKind, ns, name)
		objMeta, perr := checkWorkloadSelfProtectedAndMeta(kctx, client, normKind, ns, name)
		if perr != nil {
			resp.Blocked = true
			resp.BlockReason = perr.Error()
			resp.RiskLevel = "high"
			return resp, nil
		}
		resp.ManagedBy = detectManagedByDrift(objMeta)
		resp.Warnings = buildInteractiveWarnings(ns, resp.ManagedBy)
		patchBytes, _ := json.Marshal(map[string]any{
			"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
				"annotations": map[string]string{"kubectl.kubernetes.io/restartedAt": time.Now().UTC().Format(time.RFC3339)},
			}}},
		})
		resp.setDryRunResult(patchWorkloadRaw(kctx, client, normKind, ns, name, patchBytes, true))

	case "k8s_scale_workload":
		normKind, kerr := normalizeK8sWorkloadKind(kind, false)
		if kerr != nil {
			resp.Blocked = true
			resp.BlockReason = kerr.Error()
			return resp, nil
		}
		targetRep, hasRep := getInputInt64(req.ToolInput, "replicas")
		resp.Kind = normKind
		resp.Summary = fmt.Sprintf("调整 %s %s/%s 副本数为 %d", normKind, ns, name, targetRep)
		if !hasRep || targetRep < 0 {
			resp.Blocked = true
			resp.BlockReason = "replicas 参数无效（必须 >= 0）"
			return resp, nil
		}
		objMeta, curRep, hpaWarn, perr := inspectScaleTarget(kctx, client, normKind, ns, name)
		if perr != nil {
			resp.Blocked = true
			resp.BlockReason = perr.Error()
			resp.RiskLevel = "high"
			return resp, nil
		}
		resp.Summary = fmt.Sprintf("调整 %s %s/%s 副本数（%d → %d）", normKind, ns, name, curRep, targetRep)
		resp.ManagedBy = detectManagedByDrift(objMeta)
		resp.Warnings = buildInteractiveWarnings(ns, resp.ManagedBy, hpaWarn)
		if targetRep == 0 {
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, "目标副本数为 0，将中断该工作负载全部服务实例")
		}
		resp.Diff = truncatePreviewDiff(UnifiedTextDiff(
			fmt.Sprintf("%s/%s (current)", normKind, name),
			fmt.Sprintf("%s/%s (desired)", normKind, name),
			fmt.Sprintf("replicas: %d\n", curRep),
			fmt.Sprintf("replicas: %d\n", targetRep),
		))
		patchBytes, _ := json.Marshal(map[string]any{"spec": map[string]any{"replicas": int32(targetRep)}})
		resp.setDryRunResult(patchWorkloadRaw(kctx, client, normKind, ns, name, patchBytes, true))

	case "k8s_rollback_workload":
		resp.Kind = "Deployment"
		wantRev, _ := getInputInt64(req.ToolInput, "target_revision")
		deploy, _, fromRev, toRev, fromImg, toImg, diffText, rerr := prepareDeploymentRollback(kctx, client, ns, name, wantRev)
		if rerr != nil {
			resp.Blocked = true
			resp.BlockReason = rerr.Error()
			resp.RiskLevel = "high"
			return resp, nil
		}
		resp.Summary = fmt.Sprintf("回滚 Deployment %s/%s（#%d → #%d：%s → %s）", ns, name, fromRev, toRev, fromImg, toImg)
		resp.Diff = diffText
		resp.ManagedBy = detectManagedByDrift(deploy.ObjectMeta)
		resp.Warnings = buildInteractiveWarnings(ns, resp.ManagedBy)

	case "k8s_delete_pod":
		resp.Kind = "Pod"
		resp.Summary = fmt.Sprintf("删除 Pod %s/%s", ns, name)
		pod, barePod, _, extraWarn, perr := inspectDeletePodTarget(kctx, client, ns, name)
		if perr != nil {
			resp.Blocked = true
			resp.BlockReason = perr.Error()
			resp.RiskLevel = "high"
			return resp, nil
		}
		if barePod {
			resp.RiskLevel = "high"
			resp.RiskReasons = append(resp.RiskReasons, extraWarn)
		}
		resp.ManagedBy = detectManagedByDrift(pod.ObjectMeta)
		resp.Warnings = buildInteractiveWarnings(ns, resp.ManagedBy, extraWarn)

	case "k8s_patch_configmap":
		resp.Kind = "ConfigMap"
		resp.Summary = fmt.Sprintf("增量更新 ConfigMap %s/%s", ns, name)
		setKeys := getInputStringMap(req.ToolInput, "set_keys")
		delKeys := getInputStringSlice(req.ToolInput, "delete_keys")
		if len(setKeys) == 0 && len(delKeys) == 0 {
			resp.Blocked = true
			resp.BlockReason = "set_keys 与 delete_keys 不能同时为空"
			return resp, nil
		}
		prep, perr := prepareConfigMapPatch(kctx, client, ns, name, setKeys, delKeys)
		if perr != nil {
			resp.Blocked = true
			resp.BlockReason = perr.Error()
			resp.RiskLevel = "high"
			return resp, nil
		}
		resp.Diff = prep.Diff
		resp.ManagedBy = prep.ManagedBy
		resp.DryRunOK = prep.DryRunOK
		resp.DryRunError = prep.DryRunError
		resp.Warnings = buildInteractiveWarnings(ns, prep.ManagedBy)
	}

	if resp.ManagedBy != nil && resp.RiskLevel == "low" {
		resp.RiskLevel = "medium"
	}
	return resp, nil
}

