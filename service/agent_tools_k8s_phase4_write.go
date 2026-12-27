package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	syaml "sigs.k8s.io/yaml"
)

// ===== 交互式 K8s 写工具实现与 Dry-Run 预览 =====

// builtinK8sDeleteAPIGroups 列出全部内置 Kubernetes API 组；严禁回落至通用 CR 删除路径。
var builtinK8sDeleteAPIGroups = map[string]bool{
	"":                             true,
	"apps":                         true,
	"batch":                        true,
	"networking.k8s.io":            true,
	"storage.k8s.io":               true,
	"policy":                       true,
	"autoscaling":                  true,
	"discovery.k8s.io":             true,
	"events.k8s.io":                true,
	"coordination.k8s.io":          true,
	"node.k8s.io":                  true,
	"scheduling.k8s.io":            true,
	"flowcontrol.apiserver.k8s.io": true,
	"certificates.k8s.io":          true,
	"authentication.k8s.io":        true,
	"authorization.k8s.io":         true,
	"admissionregistration.k8s.io": true,
	"apiextensions.k8s.io":         true,
	"apiregistration.k8s.io":       true,
	"rbac.authorization.k8s.io":    true,
	"extensions":                   true,
}

var helmRollbackClientsFactory = func(cluster string) (dynamic.Interface, meta.RESTMapper, error) {
	return Helm.GetDynamicAndMapper(cluster)
}

type phase4DeleteTargetSpec struct {
	Kind       string
	APIVersion string
	Perm       string
	Namespaced bool
	IsCR       bool
}

// 同一个资源表同时约束省略和显式 api_version 的内置资源。
func builtinDeleteSpec(kind string) (phase4DeleteTargetSpec, string, bool) {
	var name, group, perm string
	switch kind {
	case "service", "services", "svc":
		name, perm = "Service", "service.write"
	case "ingress", "ingresses", "ing":
		name, group, perm = "Ingress", "networking.k8s.io", "service.write"
	case "configmap", "configmaps", "cm":
		name, perm = "ConfigMap", "configmap.write"
	case "job", "jobs":
		name, group, perm = "Job", "batch", "workload.write"
	case "cronjob", "cronjobs", "cj":
		name, group, perm = "CronJob", "batch", "workload.write"
	case "pvc", "persistentvolumeclaim", "persistentvolumeclaims":
		name, perm = "PersistentVolumeClaim", "pvc.write"
	default:
		return phase4DeleteTargetSpec{}, "", false
	}
	return phase4DeleteTargetSpec{Kind: name, Perm: perm, Namespaced: true}, group, true
}

func resolvePhase4DeleteSpec(rawKind, rawAPIVersion string) (phase4DeleteTargetSpec, error) {
	kLower := strings.ToLower(strings.TrimSpace(rawKind))
	apiVer := strings.TrimSpace(rawAPIVersion)
	if kLower == "" {
		return phase4DeleteTargetSpec{}, fmt.Errorf("参数缺失：kind 不能为空")
	}

	switch kLower {
	case "secret", "secrets":
		return phase4DeleteTargetSpec{}, fmt.Errorf("安全策略拦截: 禁止通过 k8s_delete_resource 删除 Secret")
	case "node", "nodes", "no":
		return phase4DeleteTargetSpec{}, fmt.Errorf("安全策略拦截: 禁止通过 k8s_delete_resource 删除 Node")
	case "namespace", "namespaces", "ns":
		return phase4DeleteTargetSpec{}, fmt.Errorf("安全策略拦截: 禁止通过 k8s_delete_resource 删除 Namespace")
	case "pod", "pods", "po":
		return phase4DeleteTargetSpec{}, fmt.Errorf("请改用专用工具 k8s_delete_pod 删除 Pod（含 OOM 隔离与静态 Pod 保护）")
	}

	builtin, group, known := builtinDeleteSpec(kLower)
	if apiVer == "" {
		if known {
			return builtin, nil
		}
		return phase4DeleteTargetSpec{}, fmt.Errorf("不支持的内置资源类型 %q（支持 service/ingress/configmap/job/cronjob/pvc；删除自定义资源 CR 请显式传入 api_version）", rawKind)
	}
	gv, err := schema.ParseGroupVersion(apiVer)
	if err != nil || gv.Version == "" {
		return phase4DeleteTargetSpec{}, fmt.Errorf("参数非法：api_version %q 格式无效", apiVer)
	}
	grp := strings.ToLower(strings.TrimSpace(gv.Group))
	gvk := schema.GroupVersionKind{Group: grp, Version: gv.Version, Kind: strings.TrimSpace(rawKind)}
	if isForbiddenApplyGVK(gvk) {
		return phase4DeleteTargetSpec{}, fmt.Errorf("安全策略拦截: 禁止通过 k8s_delete_resource 删除受保护组资源 %s", gvk.String())
	}
	if builtinK8sDeleteAPIGroups[grp] {
		if known && grp == group {
			builtin.APIVersion = apiVer
			return builtin, nil
		}
		return phase4DeleteTargetSpec{}, fmt.Errorf("安全策略拦截: 不允许通过 k8s_delete_resource 删除内置 K8s 资源 %s/%s（仅支持 service/ingress/configmap/job/cronjob/pvc 及自定义资源 CR）", apiVer, strings.TrimSpace(rawKind))
	}
	return phase4DeleteTargetSpec{
		Kind:       strings.TrimSpace(rawKind),
		APIVersion: apiVer,
		IsCR:       true,
	}, nil
}

type inspectedPhase4Delete struct {
	Spec       phase4DeleteTargetSpec
	Cluster    string
	Namespace  string
	Name       string
	UID        types.UID
	Meta       metav1.ObjectMeta
	CRResource dynamic.ResourceInterface
}

func extractUnstructuredPodTemplateLabels(obj *unstructured.Unstructured) []map[string]string {
	if obj == nil || obj.Object == nil {
		return nil
	}
	var out []map[string]string
	for _, path := range [][]string{
		{"spec", "template", "metadata", "labels"},
		{"spec", "jobTemplate", "spec", "template", "metadata", "labels"},
	} {
		if lbls, found, err := unstructured.NestedStringMap(obj.Object, path...); err == nil && found && len(lbls) > 0 {
			out = append(out, lbls)
		}
	}
	return out
}

func isSelfProtectedKubeaObjectWithTemplates(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	if isProtectedKubeaLabels(obj.GetLabels()) {
		return true
	}
	for _, tplLabels := range extractUnstructuredPodTemplateLabels(obj) {
		if isProtectedKubeaLabels(tplLabels) {
			return true
		}
	}
	return false
}

func checkPhase4ObjectDeleteSafety(kind, ns, name string, labelSets ...map[string]string) error {
	if isProtectedKubeaObjectMeta(labelSets...) {
		return fmt.Errorf("安全策略拦截: 禁止删除带 kubea 自保护标签的 %s (%s/%s)", kind, ns, name)
	}
	for _, lbl := range labelSets {
		if lbl != nil && lbl[oomDumpQuarantineLabel] == oomDumpQuarantineValue {
			return fmt.Errorf("安全策略拦截: %s (%s/%s) 处于 OOM 隔离抓包保护态（%s=%s），禁止删除",
				kind, ns, name, oomDumpQuarantineLabel, oomDumpQuarantineValue)
		}
	}
	return nil
}

func authorizePhase4DeletePerm(dec *mcpAuthzDecision, p *store.Principal, cluster string, spec phase4DeleteTargetSpec, ns string) error {
	if dec != nil {
		if dec.IsSuperAdmin {
			return nil
		}
		if dec.Principal != nil {
			if spec.Namespaced {
				if !dec.CanNamespacePerm(ns, spec.Perm) {
					return fmt.Errorf("权限不足: 删除 %s/%s 需要集群 %s 命名空间 %s 的 %s 权限", spec.Kind, ns, dec.EffCluster, ns, spec.Perm)
				}
				return nil
			}
			if !dec.CanClusterPerm(spec.Perm) {
				return fmt.Errorf("权限不足: 删除集群级 %s 需要集群 %s 的 %s 权限", spec.Kind, dec.EffCluster, spec.Perm)
			}
			return nil
		}
		if dec.Scope != nil && !dec.Scope.AllNamespaces {
			if !spec.Namespaced {
				return fmt.Errorf("权限不足: 当前命名空间作用域禁止删除集群级 %s", spec.Kind)
			}
			if !stringSliceContains(dec.Scope.AllowedNamespaces, ns) {
				return fmt.Errorf("权限不足: 当前作用域未授权访问命名空间 %s", ns)
			}
		}
		return nil
	}
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return nil
	}
	norm := NormalizeClusterForRBAC(cluster)
	if spec.Namespaced {
		if !PrincipalHasNamespacePerm(p, norm, ns, spec.Perm) {
			return fmt.Errorf("权限不足: 删除 %s 需要集群 %s 命名空间 %s 的 %s 权限", spec.Kind, norm, ns, spec.Perm)
		}
		return nil
	}
	if !PrincipalHasClusterPerm(p, norm, spec.Perm) {
		return fmt.Errorf("权限不足: 删除集群级 %s 需要集群 %s 的 %s 权限", spec.Kind, norm, spec.Perm)
	}
	return nil
}

func inspectPhase4DeleteTarget(
	ctx context.Context,
	client kubernetes.Interface,
	dec *mcpAuthzDecision,
	p *store.Principal,
	cluster, rawKind, rawAPIVersion, ns, name string,
) (*inspectedPhase4Delete, error) {
	spec, err := resolvePhase4DeleteSpec(rawKind, rawAPIVersion)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	ns = strings.TrimSpace(ns)
	if name == "" {
		return nil, fmt.Errorf("参数缺失：name 不能为空")
	}

	if spec.IsCR {
		dyn, mapper, derr := k8sApplyClientFactory(cluster)
		if derr != nil {
			return nil, fmt.Errorf("初始化动态客户端失败: %v", derr)
		}
		gv, _ := schema.ParseGroupVersion(spec.APIVersion)
		gvk := schema.GroupVersionKind{Group: gv.Group, Version: gv.Version, Kind: spec.Kind}
		if isForbiddenApplyGVK(gvk) {
			return nil, fmt.Errorf("安全策略拦截: 禁止删除受保护组资源 %s", gvk.String())
		}
		mapping, merr := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if merr != nil {
			return nil, fmt.Errorf("无法映射自定义资源 %s: %v", gvk.String(), merr)
		}
		spec.Namespaced = mapping.Scope.Name() != meta.RESTScopeNameRoot
		var ri dynamic.ResourceInterface
		if spec.Namespaced {
			if ns == "" {
				return nil, fmt.Errorf("参数缺失：命名空间级自定义资源 %s 必须指定 namespace", spec.Kind)
			}
			spec.Perm = "apply.yaml"
			ri = dyn.Resource(mapping.Resource).Namespace(ns)
		} else {
			ns = ""
			spec.Perm = "cluster.crd.write"
			ri = dyn.Resource(mapping.Resource)
		}
		if err := authorizePhase4DeletePerm(dec, p, cluster, spec, ns); err != nil {
			return nil, err
		}
		obj, gerr := ri.Get(ctx, name, metav1.GetOptions{})
		if gerr != nil {
			return nil, fmt.Errorf("获取 %s %s/%s 失败: %w", spec.Kind, ns, name, gerr)
		}
		if isSelfProtectedKubeaObject(obj) {
			return nil, fmt.Errorf("安全策略拦截: 禁止删除带 kubea 自保护标签的 %s (%s/%s)", spec.Kind, ns, name)
		}
		allCRLabels := append([]map[string]string{obj.GetLabels()}, extractUnstructuredPodTemplateLabels(obj)...)
		if err := checkPhase4ObjectDeleteSafety(spec.Kind, ns, name, allCRLabels...); err != nil {
			return nil, err
		}
		return &inspectedPhase4Delete{
			Spec:       spec,
			Cluster:    cluster,
			Namespace:  ns,
			Name:       name,
			UID:        obj.GetUID(),
			Meta:       metav1.ObjectMeta{Name: obj.GetName(), Namespace: obj.GetNamespace(), Labels: obj.GetLabels(), Annotations: obj.GetAnnotations()},
			CRResource: ri,
		}, nil
	}

	if ns == "" {
		return nil, fmt.Errorf("参数缺失：删除 %s 必须指定 namespace", spec.Kind)
	}
	if err := authorizePhase4DeletePerm(dec, p, cluster, spec, ns); err != nil {
		return nil, err
	}
	if client == nil {
		return nil, fmt.Errorf("集群客户端未初始化")
	}

	var objMeta metav1.ObjectMeta
	var extraLabels map[string]string
	switch spec.Kind {
	case "Service":
		obj, gerr := client.CoreV1().Services(ns).Get(ctx, name, metav1.GetOptions{})
		if gerr != nil {
			return nil, fmt.Errorf("获取 Service %s/%s 失败: %w", ns, name, gerr)
		}
		objMeta = obj.ObjectMeta
	case "Ingress":
		obj, gerr := client.NetworkingV1().Ingresses(ns).Get(ctx, name, metav1.GetOptions{})
		if gerr != nil {
			return nil, fmt.Errorf("获取 Ingress %s/%s 失败: %w", ns, name, gerr)
		}
		objMeta = obj.ObjectMeta
	case "ConfigMap":
		obj, gerr := client.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
		if gerr != nil {
			return nil, fmt.Errorf("获取 ConfigMap %s/%s 失败: %w", ns, name, gerr)
		}
		objMeta = obj.ObjectMeta
	case "Job":
		obj, gerr := client.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
		if gerr != nil {
			return nil, fmt.Errorf("获取 Job %s/%s 失败: %w", ns, name, gerr)
		}
		objMeta, extraLabels = obj.ObjectMeta, obj.Spec.Template.Labels
	case "CronJob":
		obj, gerr := client.BatchV1().CronJobs(ns).Get(ctx, name, metav1.GetOptions{})
		if gerr != nil {
			return nil, fmt.Errorf("获取 CronJob %s/%s 失败: %w", ns, name, gerr)
		}
		objMeta, extraLabels = obj.ObjectMeta, obj.Spec.JobTemplate.Spec.Template.Labels
	case "PersistentVolumeClaim":
		obj, gerr := client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name, metav1.GetOptions{})
		if gerr != nil {
			return nil, fmt.Errorf("获取 PVC %s/%s 失败: %w", ns, name, gerr)
		}
		objMeta = obj.ObjectMeta
	default:
		return nil, fmt.Errorf("不支持的资源类型 %s", spec.Kind)
	}

	if err := checkPhase4ObjectDeleteSafety(spec.Kind, ns, name, objMeta.Labels, extraLabels); err != nil {
		return nil, err
	}
	return &inspectedPhase4Delete{
		Spec:      spec,
		Cluster:   cluster,
		Namespace: ns,
		Name:      name,
		UID:       objMeta.UID,
		Meta:      objMeta,
	}, nil
}

func executePhase4Delete(ctx context.Context, client kubernetes.Interface, target *inspectedPhase4Delete, dryRun bool) error {
	opts := metav1.DeleteOptions{}
	if target.UID != "" {
		uid := target.UID
		opts.Preconditions = &metav1.Preconditions{UID: &uid}
	}
	if dryRun {
		opts.DryRun = []string{metav1.DryRunAll}
	}
	if target.Spec.IsCR {
		return target.CRResource.Delete(ctx, target.Name, opts)
	}
	switch target.Spec.Kind {
	case "Service":
		return client.CoreV1().Services(target.Namespace).Delete(ctx, target.Name, opts)
	case "Ingress":
		return client.NetworkingV1().Ingresses(target.Namespace).Delete(ctx, target.Name, opts)
	case "ConfigMap":
		return client.CoreV1().ConfigMaps(target.Namespace).Delete(ctx, target.Name, opts)
	case "Job":
		prop := metav1.DeletePropagationBackground
		opts.PropagationPolicy = &prop
		return client.BatchV1().Jobs(target.Namespace).Delete(ctx, target.Name, opts)
	case "CronJob":
		return client.BatchV1().CronJobs(target.Namespace).Delete(ctx, target.Name, opts)
	case "PersistentVolumeClaim":
		return client.CoreV1().PersistentVolumeClaims(target.Namespace).Delete(ctx, target.Name, opts)
	default:
		return fmt.Errorf("不支持的资源类型 %s", target.Spec.Kind)
	}
}

// ----- 5. k8s_delete_resource -----

func (s *AgentService) toolK8sDeleteResource(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sDeleteResourceInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "k8s_delete_resource", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	spec, specErr := resolvePhase4DeleteSpec(in.Kind, in.APIVersion)
	if specErr != nil {
		return agentToolError("%s", specErr.Error())
	}
	var client kubernetes.Interface
	if !spec.IsCR {
		c, err := dec.k8sClient()
		if err != nil || c == nil {
			return agentToolError("获取集群客户端失败: %v", err)
		}
		client = c
	}

	kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	target, err := inspectPhase4DeleteTarget(kctx, client, dec, nil, dec.queryCluster(), in.Kind, in.APIVersion, in.Namespace, in.Name)
	if err != nil {
		return agentToolError("%s", err.Error())
	}

	startedAt := time.Now()
	if err := verifyInteractiveWriteTurnLease(kctx, dec.Scope, "k8s_delete_resource"); err != nil {
		return agentToolError("%s", err.Error())
	}
	if err := s.runToolWrite(kctx, dec, ActionKindK8sWrite, "k8s_delete_resource", []string{target.Spec.Kind, target.Namespace, target.Name}, func() error {
		return executePhase4Delete(kctx, client, target, false)
	}); err != nil {
		recordMCPToolPlatformAudit(ctx, dec, "k8s_delete_resource", "DELETE", "AI 删除 "+target.Spec.Kind, target.Spec.Kind, target.Namespace, target.Name, 500, startedAt)
		return agentToolError("删除 %s %s/%s 失败: %v", target.Spec.Kind, target.Namespace, target.Name, err)
	}
	recordMCPToolPlatformAudit(ctx, dec, "k8s_delete_resource", "DELETE", "AI 删除 "+target.Spec.Kind, target.Spec.Kind, target.Namespace, target.Name, 200, startedAt)

	managedBy := detectManagedByDrift(target.Meta)
	return s.toolResult(map[string]any{
		"cluster":          dec.EffCluster,
		"kind":             target.Spec.Kind,
		"namespace":        target.Namespace,
		"name":             target.Name,
		"deleted":          true,
		"system_namespace": isInteractiveHighRiskNamespace(target.Namespace),
		"managed_by":       managedBy,
		"warnings":         buildInteractiveWarnings(target.Namespace, managedBy),
	})
}

// ----- 6. k8s_node_operate -----

type preparedNodeOp struct {
	Node           *corev1.Node
	Updated        *corev1.Node
	Operation      string
	Summary        string
	Diff           string
	IsControlPlane bool
}

func isPhase4ControlPlaneNode(node *corev1.Node) bool {
	if node == nil || node.Labels == nil {
		return false
	}
	_, hasCP := node.Labels["node-role.kubernetes.io/control-plane"]
	_, hasMaster := node.Labels["node-role.kubernetes.io/master"]
	return hasCP || hasMaster
}

func preparePhase4NodeOperation(ctx context.Context, client kubernetes.Interface, in agentK8sNodeOperateInput, attrAnn map[string]string) (*preparedNodeOp, error) {
	nodeName := strings.TrimSpace(in.Node)
	op := strings.ToLower(strings.TrimSpace(in.Operation))
	if nodeName == "" {
		return nil, fmt.Errorf("参数缺失：node 不能为空")
	}
	switch op {
	case "cordon", "uncordon", "taint", "label":
	default:
		return nil, fmt.Errorf("不支持的节点操作 %q（仅支持 cordon / uncordon / taint / label，严禁删除节点）", in.Operation)
	}

	node, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取节点 %s 失败: %w", nodeName, err)
	}
	updated := node.DeepCopy()
	if len(attrAnn) > 0 {
		updated.Annotations = mergeK8sAnnotations(updated.Annotations, attrAnn)
	}

	var summary, beforeStr, afterStr string
	switch op {
	case "cordon":
		beforeStr = fmt.Sprintf("unschedulable: %t\n", node.Spec.Unschedulable)
		updated.Spec.Unschedulable = true
		afterStr = "unschedulable: true\n"
		summary = fmt.Sprintf("禁止节点 %s 调度新 Pod (cordon)", nodeName)
	case "uncordon":
		beforeStr = fmt.Sprintf("unschedulable: %t\n", node.Spec.Unschedulable)
		updated.Spec.Unschedulable = false
		afterStr = "unschedulable: false\n"
		summary = fmt.Sprintf("恢复节点 %s 调度 (uncordon)", nodeName)
	case "taint":
		key := strings.TrimSpace(in.TaintKey)
		val := strings.TrimSpace(in.TaintValue)
		eff := strings.TrimSpace(in.TaintEffect)
		if key == "" {
			return nil, fmt.Errorf("参数缺失：taint_key 不能为空")
		}
		if IsProtectedTaintKey(key) {
			return nil, fmt.Errorf("安全策略拦截: 禁止修改受保护的系统节点污点 %s", key)
		}
		if errs := validation.IsQualifiedName(key); len(errs) > 0 {
			return nil, fmt.Errorf("参数非法：taint_key %q 无效: %s", key, strings.Join(errs, "; "))
		}
		if val != "" {
			if errs := validation.IsValidLabelValue(val); len(errs) > 0 {
				return nil, fmt.Errorf("参数非法：taint_value %q 无效: %s", val, strings.Join(errs, "; "))
			}
		}
		if strings.EqualFold(eff, string(corev1.TaintEffectNoExecute)) {
			return nil, fmt.Errorf("安全策略拦截: k8s_node_operate 严禁设置或操作 NoExecute 污点（会导致在线 Pod 立即被驱逐）")
		}
		if !in.Remove {
			switch corev1.TaintEffect(eff) {
			case corev1.TaintEffectNoSchedule, corev1.TaintEffectPreferNoSchedule:
			default:
				return nil, fmt.Errorf("参数非法：taint_effect 仅支持 NoSchedule 或 PreferNoSchedule（严禁 NoExecute）")
			}
		} else if eff != "" && eff != string(corev1.TaintEffectNoSchedule) && eff != string(corev1.TaintEffectPreferNoSchedule) {
			return nil, fmt.Errorf("参数非法：taint_effect 仅支持 NoSchedule 或 PreferNoSchedule（严禁 NoExecute）")
		}

		beforeYAML, _ := syaml.Marshal(node.Spec.Taints)
		beforeStr = string(beforeYAML)
		next := make([]corev1.Taint, 0, len(node.Spec.Taints)+1)
		if in.Remove {
			for _, t := range node.Spec.Taints {
				if t.Key == key && (eff == "" || string(t.Effect) == eff) {
					if t.Effect == corev1.TaintEffectNoExecute {
						return nil, fmt.Errorf("安全策略拦截: 严禁通过 k8s_node_operate 移除 NoExecute 污点")
					}
					continue
				}
				next = append(next, t)
			}
			summary = fmt.Sprintf("移除节点 %s 污点 %s", nodeName, key)
		} else {
			replaced := false
			for _, t := range node.Spec.Taints {
				if t.Key == key && string(t.Effect) == eff {
					t.Value = val
					replaced = true
				}
				next = append(next, t)
			}
			if !replaced {
				next = append(next, corev1.Taint{Key: key, Value: val, Effect: corev1.TaintEffect(eff)})
			}
			summary = fmt.Sprintf("为节点 %s 设置污点 %s=%s:%s", nodeName, key, val, eff)
		}
		updated.Spec.Taints = next
		afterYAML, _ := syaml.Marshal(updated.Spec.Taints)
		afterStr = string(afterYAML)

	case "label":
		if len(in.Labels) == 0 && len(in.RemoveLabels) == 0 {
			return nil, fmt.Errorf("参数缺失：labels 与 remove_labels 不能同时为空")
		}
		if err := ValidateUserNodeLabels(in.Labels); err != nil {
			return nil, err
		}
		for k := range in.Labels {
			cleanK := strings.TrimSpace(k)
			if IsProtectedSystemLabelKey(cleanK) || isProtectedKubeaLabelKey(cleanK) {
				return nil, fmt.Errorf("安全策略拦截: 禁止修改受保护的节点标签 %s", cleanK)
			}
		}
		for _, k := range in.RemoveLabels {
			cleanK := strings.TrimSpace(k)
			if cleanK == "" {
				continue
			}
			if IsProtectedSystemLabelKey(cleanK) || isProtectedKubeaLabelKey(cleanK) {
				return nil, fmt.Errorf("安全策略拦截: 禁止移除受保护的节点标签 %s", cleanK)
			}
		}
		beforeYAML, _ := syaml.Marshal(node.Labels)
		beforeStr = string(beforeYAML)
		if updated.Labels == nil {
			updated.Labels = make(map[string]string)
		}
		for k, v := range in.Labels {
			if cleanK := strings.TrimSpace(k); cleanK != "" {
				updated.Labels[cleanK] = strings.TrimSpace(v)
			}
		}
		for _, k := range in.RemoveLabels {
			if cleanK := strings.TrimSpace(k); cleanK != "" {
				delete(updated.Labels, cleanK)
			}
		}
		afterYAML, _ := syaml.Marshal(updated.Labels)
		afterStr = string(afterYAML)
		summary = fmt.Sprintf("更新节点 %s 标签", nodeName)
	}

	diffText := truncatePreviewDiff(UnifiedTextDiff(
		fmt.Sprintf("node/%s (before)", nodeName),
		fmt.Sprintf("node/%s (after)", nodeName),
		beforeStr,
		afterStr,
	))
	return &preparedNodeOp{
		Node:           node,
		Updated:        updated,
		Operation:      op,
		Summary:        summary,
		Diff:           diffText,
		IsControlPlane: isPhase4ControlPlaneNode(node),
	}, nil
}

func isProtectedKubeaLabelKey(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "app", "app.kubernetes.io/name", "app.kubernetes.io/part-of":
		return true
	}
	return false
}

func (s *AgentService) toolK8sNodeOperate(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sNodeOperateInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "k8s_node_operate", in.Cluster, "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}

	kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	prep, err := preparePhase4NodeOperation(kctx, client, in, buildAgentK8sAttributionAnnotations(dec))
	if err != nil {
		return agentToolError("%s", err.Error())
	}

	startedAt := time.Now()
	if err := verifyInteractiveWriteTurnLease(kctx, dec.Scope, "k8s_node_operate"); err != nil {
		return agentToolError("%s", err.Error())
	}
	if err := s.runToolWrite(kctx, dec, ActionKindK8sWrite, "k8s_node_operate", []string{prep.Operation, prep.Node.Name}, func() error {
		_, uErr := client.CoreV1().Nodes().Update(kctx, prep.Updated, metav1.UpdateOptions{FieldManager: k8sAgentFieldManager})
		return uErr
	}); err != nil {
		recordMCPToolPlatformAudit(ctx, dec, "k8s_node_operate", "POST", "AI 节点操作 "+prep.Operation, "Node", "", prep.Node.Name, 500, startedAt)
		return agentToolError("节点操作失败 (%s %s): %v", prep.Operation, prep.Node.Name, err)
	}
	recordMCPToolPlatformAudit(ctx, dec, "k8s_node_operate", "POST", "AI 节点操作 "+prep.Operation, "Node", "", prep.Node.Name, 200, startedAt)

	warnings := make([]string, 0, 1)
	if prep.IsControlPlane {
		warnings = append(warnings, "目标节点为 K8s 控制面节点")
	}
	return s.toolResult(map[string]any{
		"cluster":       dec.EffCluster,
		"node":          prep.Node.Name,
		"operation":     prep.Operation,
		"unschedulable": prep.Updated.Spec.Unschedulable,
		"summary":       prep.Summary,
		"diff":          prep.Diff,
		"warnings":      warnings,
	})
}

// ----- 7. k8s_helm_rollback -----

func isKubeaSelfProtectedHelmRelease(ns, releaseName string, detail *HelmReleaseDetail) bool {
	lowNS := strings.ToLower(strings.TrimSpace(ns))
	lowRel := strings.ToLower(strings.TrimSpace(releaseName))
	if lowNS == "kubea-system" {
		return true
	}
	if podNS := strings.ToLower(strings.TrimSpace(os.Getenv("POD_NAMESPACE"))); podNS != "" && lowNS == podNS {
		if lowRel == "kubea" || strings.HasPrefix(lowRel, "kubea-") {
			return true
		}
	}
	if lowRel == "kubea" || strings.HasPrefix(lowRel, "kubea-") {
		return true
	}
	if detail != nil && strings.Contains(strings.ToLower(detail.Chart), "kubea") {
		return true
	}
	return false
}

func (s *AgentService) toolK8sHelmRollback(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sHelmRollbackInput) (*mcp.CallToolResult, any, error) {
	ns := strings.TrimSpace(in.Namespace)
	relName := strings.TrimSpace(in.ReleaseName)
	if ns == "" || relName == "" || in.Revision <= 0 {
		return agentToolError("参数缺失：namespace、release_name 必填且 revision 必须大于 0")
	}
	dec, authErr := authorizeMCPTool(ctx, "k8s_helm_rollback", in.Cluster, ns)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if isKubeaSelfProtectedHelmRelease(ns, relName, nil) {
		return agentToolError("安全策略拦截: 禁止回滚 KubeZhiwei 控制面自身或 kubea-system 命名空间的 Helm Release (%s/%s)", ns, relName)
	}
	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}

	detail, err := Helm.GetReleaseDetail(client, ns, relName)
	if err != nil {
		return agentToolError("查询 Helm Release %s/%s 失败: %v", ns, relName, err)
	}
	if isKubeaSelfProtectedHelmRelease(ns, relName, detail) {
		return agentToolError("安全策略拦截: 禁止回滚 KubeZhiwei 自身管理的 Helm Release (%s/%s)", ns, relName)
	}
	foundRev := false
	for _, h := range detail.History {
		if h.Revision == in.Revision {
			foundRev = true
			break
		}
	}
	if !foundRev {
		return agentToolError("未找到 Release %s/%s 的历史版本 revision %d", ns, relName, in.Revision)
	}
	if detail.Revision == in.Revision {
		return agentToolError("目标版本 revision %d 已是 Release %s/%s 当前激活版本", in.Revision, ns, relName)
	}

	dyn, mapper, err := helmRollbackClientsFactory(dec.queryCluster())
	if err != nil {
		return agentToolError("初始化 Helm 回滚客户端失败: %v", err)
	}
	if dyn == nil || mapper == nil {
		return agentToolError("初始化 Helm 回滚客户端失败: 缺少动态客户端或 RESTMapper")
	}
	kctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	startedAt := time.Now()
	if err := verifyInteractiveWriteTurnLease(kctx, dec.Scope, "k8s_helm_rollback"); err != nil {
		return agentToolError("%s", err.Error())
	}
	var stampErr error
	if err := s.runToolWrite(kctx, dec, ActionKindK8sWrite, "k8s_helm_rollback", []any{ns, relName, in.Revision}, func() error {
		return Helm.rollbackRelease(kctx, client, dyn, mapper, dec.queryCluster(), ns, relName, in.Revision, func(ctx context.Context, secretName string) {
			// 归因失败不能把已经生效的回滚标为未执行，避免诱导用户重试。
			stampErr = stampHelmReleaseAttribution(ctx, client, ns, secretName, buildAgentK8sAttributionAnnotations(dec))
		})
	}); err != nil {
		recordMCPToolPlatformAudit(ctx, dec, "k8s_helm_rollback", "POST", "AI 回滚 Helm Release", "HelmRelease", ns, relName, 500, startedAt)
		return agentToolError("回滚 Helm Release %s/%s 至 v%d 失败: %v", ns, relName, in.Revision, err)
	}
	if stampErr != nil {
		recordMCPToolPlatformAudit(ctx, dec, "k8s_helm_rollback", "POST", "AI 已回滚 Helm Release，归因注解写入失败", "HelmRelease", ns, relName, 500, startedAt)
		return agentToolError("Helm Release %s/%s 已回滚至 v%d，但归因注解写入失败，请核对新版本，勿重复回滚：%v", ns, relName, in.Revision, stampErr)
	}
	recordMCPToolPlatformAudit(ctx, dec, "k8s_helm_rollback", "POST", "AI 回滚 Helm Release", "HelmRelease", ns, relName, 200, startedAt)

	return s.toolResult(map[string]any{
		"cluster":          dec.EffCluster,
		"namespace":        ns,
		"release_name":     relName,
		"from_revision":    detail.Revision,
		"to_revision":      in.Revision,
		"chart":            detail.Chart,
		"system_namespace": isInteractiveHighRiskNamespace(ns),
		"warnings":         buildInteractiveWarnings(ns, nil),
	})
}

func stampHelmReleaseAttribution(ctx context.Context, client kubernetes.Interface, ns, secretName string, ann map[string]string) error {
	if secretName == "" || len(ann) == 0 {
		return fmt.Errorf("缺少本次回滚版本或归因信息")
	}
	patchBytes, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": ann}})
	if err != nil {
		return err
	}
	_, err = client.CoreV1().Secrets(ns).Patch(ctx, secretName, types.MergePatchType, patchBytes, metav1.PatchOptions{FieldManager: k8sAgentFieldManager})
	return err
}

// ----- 8. k8s_velero_backup -----

func normalizeAndAuthorizeVeleroBackupNamespaces(dec *mcpAuthzDecision, p *store.Principal, cluster string, rawNS []string) ([]string, error) {
	seen := make(map[string]bool, len(rawNS))
	out := make([]string, 0, len(rawNS))
	for _, n := range rawNS {
		clean := strings.TrimSpace(n)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("参数缺失：included_namespaces 不能为空")
	}
	sort.Strings(out)

	isSuper := false
	allNSAllowed := false
	if dec != nil {
		isSuper = dec.IsSuperAdmin
		if !isSuper {
			allNSAllowed, _ = dec.FilterNamespacesByPerm("velero.write")
		}
	} else if p != nil {
		isSuper = p.IsSuperAdmin || p.Breakglass
		if !isSuper {
			allNSAllowed = PrincipalAllNamespacesAllowed(p, NormalizeClusterForRBAC(cluster), "velero.write")
		}
	} else {
		isSuper = true
	}

	for _, ns := range out {
		if ns == "*" {
			if !isSuper && !allNSAllowed {
				return nil, fmt.Errorf("权限不足: 备份全集群（*）需要全命名空间的 velero.write 权限")
			}
			continue
		}
		if !isSafePromIdent(ns) {
			return nil, fmt.Errorf("参数非法：命名空间 %q 格式无效", ns)
		}
		if isSuper || allNSAllowed {
			continue
		}
		if dec != nil {
			if !dec.CanNamespacePerm(ns, "velero.write") {
				return nil, fmt.Errorf("权限不足: 缺少集群 %s 命名空间 %s 的 velero.write 权限", dec.EffCluster, ns)
			}
		} else if p != nil {
			if !PrincipalHasNamespacePerm(p, NormalizeClusterForRBAC(cluster), ns, "velero.write") {
				return nil, fmt.Errorf("权限不足: 缺少集群 %s 命名空间 %s 的 velero.write 权限", NormalizeClusterForRBAC(cluster), ns)
			}
		}
	}
	return out, nil
}

func normalizeVeleroBackupTTLHours(hours int) (int, error) {
	if hours < 0 {
		return 0, fmt.Errorf("参数非法：ttl_hours 不能小于 0")
	}
	return min(hours, 8760), nil
}

func (s *AgentService) toolK8sVeleroBackup(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sVeleroBackupInput) (*mcp.CallToolResult, any, error) {
	firstNS := ""
	if len(in.IncludedNamespaces) == 1 && strings.TrimSpace(in.IncludedNamespaces[0]) != "*" {
		firstNS = strings.TrimSpace(in.IncludedNamespaces[0])
	}
	dec, authErr := authorizeMCPTool(ctx, "k8s_velero_backup", in.Cluster, firstNS)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	namespaces, err := normalizeAndAuthorizeVeleroBackupNamespaces(dec, nil, dec.EffCluster, in.IncludedNamespaces)
	if err != nil {
		return agentToolError("%s", err.Error())
	}
	ttlHours, err := normalizeVeleroBackupTTLHours(in.TTLHours)
	if err != nil {
		return agentToolError("%s", err.Error())
	}

	dyn, err := veleroDynClientFactory(dec.queryCluster())
	if err != nil || dyn == nil {
		return agentToolError("初始化 Velero 客户端失败: %v", err)
	}

	backupName := "ai-backup-" + time.Now().UTC().Format("20060102150405")
	spec := buildBackupSpecMap(namespaces, ttlHours, in.FsBackup, strings.TrimSpace(in.StorageLocation))
	attrAnn := buildAgentK8sAttributionAnnotations(dec)
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "velero.io/v1",
		"kind":       "Backup",
		"metadata": map[string]interface{}{
			"name":        backupName,
			"namespace":   config.VeleroNamespace,
			"annotations": toAnyStringMap(attrAnn),
		},
		"spec": spec,
	}}

	kctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	startedAt := time.Now()
	nsAuditLabel := strings.Join(namespaces, ",")
	if err := verifyInteractiveWriteTurnLease(kctx, dec.Scope, "k8s_velero_backup"); err != nil {
		return agentToolError("%s", err.Error())
	}
	if err := s.runToolWrite(kctx, dec, ActionKindK8sWrite, "k8s_velero_backup", []any{namespaces, backupName}, func() error {
		_, cErr := dyn.Resource(veleroBackupGVR).Namespace(config.VeleroNamespace).
			Create(kctx, obj, metav1.CreateOptions{FieldManager: k8sAgentFieldManager})
		return cErr
	}); err != nil {
		recordMCPToolPlatformAudit(ctx, dec, "k8s_velero_backup", "POST", "AI 触发 Velero 备份", "VeleroBackup", nsAuditLabel, backupName, 500, startedAt)
		return agentToolError("创建 Velero 备份失败: %v", err)
	}
	recordMCPToolPlatformAudit(ctx, dec, "k8s_velero_backup", "POST", "AI 触发 Velero 备份", "VeleroBackup", nsAuditLabel, backupName, 200, startedAt)

	return s.toolResult(map[string]any{
		"cluster":             dec.EffCluster,
		"backup_name":         backupName,
		"velero_namespace":    config.VeleroNamespace,
		"included_namespaces": namespaces,
		"ttl_hours":           ttlHours,
		"fs_backup":           in.FsBackup,
		"storage_location":    strings.TrimSpace(in.StorageLocation),
	})
}

func toAnyStringMap(in map[string]string) map[string]interface{} {
	out := make(map[string]interface{}, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
