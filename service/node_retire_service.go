package service

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

// 节点退役：给节点打永久 NoSchedule 污点（kubea.io/retired=true），业务 Pod 按名单驱逐
// 或等其自然重建后离开；hostpath 等钉死负载通过给 Owner 模板补容忍留在本节点。
// 安全不变量：本文件只更新 Node 的 Spec.Taints，绝不删除 Node 对象本身。

const (
	// RetireTaintKey 退役污点 key，固定约定，status 接口据此识别退役节点
	RetireTaintKey   = "kubea.io/retired"
	retireTaintValue = "true"
)

var (
	retireTaint      = corev1.Taint{Key: RetireTaintKey, Value: retireTaintValue, Effect: corev1.TaintEffectNoSchedule}
	retireToleration = corev1.Toleration{Key: RetireTaintKey, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}
)

// 钉死 Pod 的可选动作
const (
	RetireActionAddToleration = "add_toleration" // 给 Owner 模板补容忍（触发一次滚动重启，Pod 重建回本节点）
	RetireActionEvict         = "evict"          // 驱逐（钉死 Pod 重建会 Pending，需业务自行迁移数据）
	RetireActionSkip          = "skip"           // 本次不动
)

// RetirePodItem 计划/状态中单个 Pod 的分组结果
type RetirePodItem struct {
	Namespace         string   `json:"namespace"`
	Name              string   `json:"name"`
	Reason            string   `json:"reason,omitempty"`
	OwnerKind         string   `json:"owner_kind,omitempty"`
	OwnerName         string   `json:"owner_name,omitempty"`
	TolerationPresent bool     `json:"toleration_present,omitempty"`
	DefaultAction     string   `json:"default_action,omitempty"`
	Warnings          []string `json:"warnings,omitempty"`
}

// RetirePlan preview 返回的退役计划
type RetirePlan struct {
	NodeName     string          `json:"node_name"`
	TaintPresent bool            `json:"taint_present"`
	Evict        []RetirePodItem `json:"evict"`
	Keep         []RetirePodItem `json:"keep"`
	Pinned       []RetirePodItem `json:"pinned"`
	Manual       []RetirePodItem `json:"manual"`
	Warnings     []string        `json:"warnings"`
}

// RetirePinnedOverride 执行时对钉死 Pod 默认动作的覆盖
type RetirePinnedOverride struct {
	Namespace string `json:"namespace"`
	Pod       string `json:"pod"`
	Action    string `json:"action"`
}

// RetireFailure 驱逐失败项
type RetireFailure struct {
	Pod    string `json:"pod"`
	Reason string `json:"reason"`
}

// RetireExecuteResult execute 返回的执行结果
type RetireExecuteResult struct {
	NodeName         string          `json:"node_name"`
	TaintEnsured     bool            `json:"taint_ensured"`
	TolerationsAdded []string        `json:"tolerations_added"`
	Evicted          []string        `json:"evicted"`
	Failed           []RetireFailure `json:"failed"`
	Skipped          []string        `json:"skipped"`
}

// RetireStatus status 返回的派生状态（无状态实时计算，不做持久化）
type RetireStatus struct {
	NodeName           string          `json:"node_name"`
	TaintPresent       bool            `json:"taint_present"`
	RemainingEvictable []RetirePodItem `json:"remaining_evictable"`
	Pinned             []RetirePodItem `json:"pinned"`
	Manual             []RetirePodItem `json:"manual"`
}

// 默认保留命名空间（集群组件/监控/存储/KubeZhiwei 独立命名空间），可用 KUBEA_RETIRE_KEEP_NAMESPACES 逗号分隔覆盖
var defaultRetireKeepNamespaces = []string{"kube-system", "vmks", "openebs", "kubea-system"}

func retireKeepNamespaces() map[string]bool {
	names := defaultRetireKeepNamespaces
	explicitEnv := false
	if raw := strings.TrimSpace(os.Getenv("KUBEA_RETIRE_KEEP_NAMESPACES")); raw != "" {
		names = strings.Split(raw, ",")
		explicitEnv = true
	}
	set := make(map[string]bool, len(names)+1)
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			set[n] = true
		}
	}
	if !explicitEnv {
		if selfNS := detectExplicitSelfNamespace(); selfNS != "" && selfNS != "default" {
			set[selfNS] = true
		}
	}
	return set
}

// BuildRetirePlan 生成节点退役计划（preview）：分类节点上全部 Pod
func BuildRetirePlan(client kubernetes.Interface, nodeName string) (*RetirePlan, error) {
	ctx := context.TODO()
	node, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	pods, err := client.CoreV1().Pods("").List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + nodeName})
	if err != nil {
		return nil, fmt.Errorf("列出节点 Pod 失败: %v", err)
	}
	pvcList, err := client.CoreV1().PersistentVolumeClaims("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("列出 PVC 失败: %v", err)
	}
	pvList, err := client.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("列出 PV 失败: %v", err)
	}
	pdbList, err := client.PolicyV1().PodDisruptionBudgets("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("列出 PDB 失败: %v", err)
	}

	pvcs := make(map[string]*corev1.PersistentVolumeClaim, len(pvcList.Items))
	for i := range pvcList.Items {
		p := &pvcList.Items[i]
		pvcs[p.Namespace+"/"+p.Name] = p
	}
	pvs := make(map[string]*corev1.PersistentVolume, len(pvList.Items))
	for i := range pvList.Items {
		pvs[pvList.Items[i].Name] = &pvList.Items[i]
	}

	plan := &RetirePlan{NodeName: nodeName, TaintPresent: nodeTaintPresent(node)}
	keepNS := retireKeepNamespaces()
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.Spec.NodeName != nodeName {
			// fake clientset 不过滤 fieldSelector，防御性再过滤一次
			continue
		}
		item, group := classifyRetirePod(client, pod, node, pvcs, pvs, pdbList.Items, keepNS)
		switch group {
		case "evict":
			plan.Evict = append(plan.Evict, item)
		case "keep":
			plan.Keep = append(plan.Keep, item)
		case "pinned":
			plan.Pinned = append(plan.Pinned, item)
		default:
			plan.Manual = append(plan.Manual, item)
		}
	}
	// 计划级预警：kubea 自身在节点上（操作期间需从其他入口访问）、manual 组需人工介入
	for _, item := range plan.Keep {
		if item.Reason == "kubea 自身组件" {
			plan.Warnings = append(plan.Warnings, "kubea 自身运行在该节点，将被跳过；驱逐期间请确认能从其他入口访问 kubea")
			break
		}
	}
	if len(plan.Manual) > 0 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("%d 个钉死 Pod 无支持的 Owner（裸 Pod 或非常规控制器），不会被自动处理，需人工介入", len(plan.Manual)))
	}
	return plan, nil
}

// classifyRetirePod 把单个 Pod 归入 evict/keep/pinned/manual 四组之一
func classifyRetirePod(client kubernetes.Interface, pod *corev1.Pod, node *corev1.Node,
	pvcs map[string]*corev1.PersistentVolumeClaim, pvs map[string]*corev1.PersistentVolume,
	pdbs []policyv1.PodDisruptionBudget, keepNS map[string]bool) (RetirePodItem, string) {

	item := RetirePodItem{Namespace: pod.Namespace, Name: pod.Name}

	if _, ok := pod.Annotations["kubernetes.io/config.mirror"]; ok {
		item.Reason = "镜像 Pod（静态 Pod）"
		return item, "keep"
	}
	for _, o := range pod.OwnerReferences {
		if o.Kind == "DaemonSet" {
			item.Reason = "DaemonSet（节点代理类组件）"
			return item, "keep"
		}
	}
	if isKubeaSelfWorkload(podAppName(pod), pod.Labels) {
		item.Reason = "kubea 自身组件"
		return item, "keep"
	}
	if keepNS[pod.Namespace] {
		item.Reason = "命名空间白名单（集群/监控/存储组件）"
		return item, "keep"
	}
	if pod.DeletionTimestamp != nil {
		item.Reason = "正在删除中"
		return item, "keep"
	}
	if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		item.Reason = "已结束（" + string(pod.Status.Phase) + "）"
		return item, "keep"
	}

	if pdbNames := pdbProtecting(pod, pdbs); len(pdbNames) > 0 {
		item.Warnings = append(item.Warnings, "受 PDB "+strings.Join(pdbNames, ",")+" 保护，驱逐可能被阻塞")
	}

	pinned, reason := podPinnedToNode(pod, node, pvcs, pvs)
	if !pinned {
		if hasRawHostPath(pod) {
			item.Warnings = append(item.Warnings, "使用 hostPath 但无亲和约束，重建到其他节点后读不到本机数据")
		}
		return item, "evict"
	}

	item.Reason = reason
	kind, name, tolerations, replicas, err := resolvePinnedOwner(client, pod)
	if err != nil || kind == "" {
		item.Reason = reason + "；无支持的 Owner（裸 Pod 或非常规控制器），需人工处理"
		return item, "manual"
	}
	item.OwnerKind, item.OwnerName = kind, name
	item.TolerationPresent = tolerationCoversRetire(tolerations)
	item.DefaultAction = RetireActionAddToleration
	if replicas <= 1 {
		item.Warnings = append(item.Warnings, "单副本，补容忍触发滚动重启会短暂中断服务")
	}
	return item, "pinned"
}

// ExecuteRetire 执行退役：1) 幂等合入污点 2) 钉死 Pod 按动作处理（默认补容忍）3) evict=true 时串行驱逐
func ExecuteRetire(client kubernetes.Interface, nodeName string, evict, force bool, overrides []RetirePinnedOverride) (*RetireExecuteResult, error) {
	ctx := context.TODO()
	result := &RetireExecuteResult{NodeName: nodeName}

	// 1) 幂等合入污点——只追加本约定污点，不动节点上其他污点，更不删除节点
	node, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if !nodeTaintPresent(node) {
		node.Spec.Taints = append(node.Spec.Taints, retireTaint)
		if _, err := client.CoreV1().Nodes().Update(ctx, node, metav1.UpdateOptions{}); err != nil {
			return nil, fmt.Errorf("打退役污点失败: %v", err)
		}
		logger.Info(fmt.Sprintf("节点 %s 已打退役污点 %s=%s:%s", nodeName, retireTaint.Key, retireTaint.Value, retireTaint.Effect))
	}
	result.TaintEnsured = true

	// 2) 基于最新集群状态重建计划，避免 preview 与 execute 之间的漂移
	plan, err := BuildRetirePlan(client, nodeName)
	if err != nil {
		return nil, err
	}
	overrideMap := make(map[string]string, len(overrides))
	for _, o := range overrides {
		overrideMap[o.Namespace+"/"+o.Pod] = o.Action
	}

	evictTargets := make([]RetirePodItem, 0, len(plan.Evict))
	if evict {
		evictTargets = append(evictTargets, plan.Evict...)
	}

	// 3) 钉死 Pod 按动作处理
	patchedOwners := make(map[string]bool)
	for _, item := range plan.Pinned {
		action := item.DefaultAction
		if a, ok := overrideMap[item.Namespace+"/"+item.Name]; ok {
			action = a
		}
		key := item.Namespace + "/" + item.Name
		switch action {
		case RetireActionAddToleration:
			if item.TolerationPresent {
				result.Skipped = append(result.Skipped, key+"（已有容忍）")
				continue
			}
			ownerRef := item.OwnerKind + "/" + item.OwnerName
			ownerKey := item.Namespace + "/" + ownerRef
			// 同一 Owner 的多个 Pod（如 nacos-0/1/2）只补一次容忍
			if patchedOwners[ownerKey] {
				result.Skipped = append(result.Skipped, key+"（Owner 已处理）")
				continue
			}
			if err := addRetireToleration(client, item); err != nil {
				result.Failed = append(result.Failed, RetireFailure{Pod: key, Reason: fmt.Sprintf("给 %s 补容忍失败: %v", ownerRef, err)})
				continue
			}
			patchedOwners[ownerKey] = true
			result.TolerationsAdded = append(result.TolerationsAdded, ownerKey)
			logger.Info(fmt.Sprintf("节点 %s 退役：已为 %s 补退役容忍（将滚动重启）", nodeName, ownerKey))
		case RetireActionEvict:
			evictTargets = append(evictTargets, item)
		default:
			result.Skipped = append(result.Skipped, key)
		}
	}

	// 4) 串行驱逐：Eviction API 尊重 PDB，force 时退化为直接 Delete
	for _, t := range evictTargets {
		key := t.Namespace + "/" + t.Name
		err := client.PolicyV1().Evictions(t.Namespace).Evict(ctx, &policyv1.Eviction{
			ObjectMeta: metav1.ObjectMeta{Name: t.Name, Namespace: t.Namespace},
		})
		if err == nil {
			result.Evicted = append(result.Evicted, key)
			continue
		}
		if !force {
			result.Failed = append(result.Failed, RetireFailure{Pod: key, Reason: err.Error()})
			continue
		}
		if derr := client.CoreV1().Pods(t.Namespace).Delete(ctx, t.Name, metav1.DeleteOptions{}); derr != nil {
			result.Failed = append(result.Failed, RetireFailure{Pod: key, Reason: fmt.Sprintf("Eviction 失败(%v)，强制删除也失败: %v", err, derr)})
			continue
		}
		result.Evicted = append(result.Evicted, key+"（强制删除）")
	}
	logger.Info(fmt.Sprintf("节点 %s 退役执行完成：驱逐 %d，补容忍 %d，失败 %d，跳过 %d",
		nodeName, len(result.Evicted), len(result.TolerationsAdded), len(result.Failed), len(result.Skipped)))
	return result, nil
}

// GetRetireStatus 派生节点退役状态：污点在位情况 + 残留业务 Pod + 钉死 Pod 容忍覆盖度
func GetRetireStatus(client kubernetes.Interface, nodeName string) (*RetireStatus, error) {
	plan, err := BuildRetirePlan(client, nodeName)
	if err != nil {
		return nil, err
	}
	return &RetireStatus{
		NodeName:           plan.NodeName,
		TaintPresent:       plan.TaintPresent,
		RemainingEvictable: plan.Evict,
		Pinned:             plan.Pinned,
		Manual:             plan.Manual,
	}, nil
}

// addRetireToleration 给钉死 Pod 的 Owner（Deployment/StatefulSet）Pod 模板补退役容忍。
// 模板变更必然触发一次滚动更新，Pod 因亲和性重建回本节点。
func addRetireToleration(client kubernetes.Interface, item RetirePodItem) error {
	ctx := context.TODO()
	switch item.OwnerKind {
	case "Deployment":
		dep, err := client.AppsV1().Deployments(item.Namespace).Get(ctx, item.OwnerName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if tolerationCoversRetire(dep.Spec.Template.Spec.Tolerations) {
			return nil
		}
		dep.Spec.Template.Spec.Tolerations = append(dep.Spec.Template.Spec.Tolerations, retireToleration)
		_, err = client.AppsV1().Deployments(item.Namespace).Update(ctx, dep, metav1.UpdateOptions{})
		return err
	case "StatefulSet":
		sts, err := client.AppsV1().StatefulSets(item.Namespace).Get(ctx, item.OwnerName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if tolerationCoversRetire(sts.Spec.Template.Spec.Tolerations) {
			return nil
		}
		sts.Spec.Template.Spec.Tolerations = append(sts.Spec.Template.Spec.Tolerations, retireToleration)
		_, err = client.AppsV1().StatefulSets(item.Namespace).Update(ctx, sts, metav1.UpdateOptions{})
		return err
	default:
		return fmt.Errorf("不支持的 Owner 类型 %q", item.OwnerKind)
	}
}

// resolvePinnedOwner 解析钉死 Pod 的控制器：StatefulSet 直连，ReplicaSet 向上找 Deployment。
// 返回 Owner 类型/名称、Pod 模板现有容忍、副本数。
func resolvePinnedOwner(client kubernetes.Interface, pod *corev1.Pod) (kind, name string, tolerations []corev1.Toleration, replicas int32, err error) {
	ctx := context.TODO()
	for _, o := range pod.OwnerReferences {
		if o.Controller == nil || !*o.Controller {
			continue
		}
		switch o.Kind {
		case "StatefulSet":
			sts, gerr := client.AppsV1().StatefulSets(pod.Namespace).Get(ctx, o.Name, metav1.GetOptions{})
			if gerr != nil {
				return "", "", nil, 0, gerr
			}
			return "StatefulSet", o.Name, sts.Spec.Template.Spec.Tolerations, derefReplicas(sts.Spec.Replicas), nil
		case "ReplicaSet":
			rs, gerr := client.AppsV1().ReplicaSets(pod.Namespace).Get(ctx, o.Name, metav1.GetOptions{})
			if gerr != nil {
				return "", "", nil, 0, gerr
			}
			for _, ro := range rs.OwnerReferences {
				if ro.Kind == "Deployment" && ro.Controller != nil && *ro.Controller {
					dep, derr := client.AppsV1().Deployments(pod.Namespace).Get(ctx, ro.Name, metav1.GetOptions{})
					if derr != nil {
						return "", "", nil, 0, derr
					}
					return "Deployment", ro.Name, dep.Spec.Template.Spec.Tolerations, derefReplicas(dep.Spec.Replicas), nil
				}
			}
		}
	}
	return "", "", nil, 0, nil
}

func derefReplicas(p *int32) int32 {
	if p == nil {
		return 1
	}
	return *p
}

// podPinnedToNode 判定 Pod 是否被钉死在本节点：PVC→PV nodeAffinity 链（OpenEBS hostpath）
// 或 Pod 自身 nodeSelector/nodeAffinity
func podPinnedToNode(pod *corev1.Pod, node *corev1.Node,
	pvcs map[string]*corev1.PersistentVolumeClaim, pvs map[string]*corev1.PersistentVolume) (bool, string) {
	for _, vol := range pod.Spec.Volumes {
		if vol.PersistentVolumeClaim == nil {
			continue
		}
		pvc := pvcs[pod.Namespace+"/"+vol.PersistentVolumeClaim.ClaimName]
		if pvc == nil {
			continue
		}
		pv := pvs[pvc.Spec.VolumeName]
		if pv == nil {
			continue
		}
		if pv.Spec.NodeAffinity != nil && nodeSelectorPinsNode(pv.Spec.NodeAffinity.Required, node) {
			return true, fmt.Sprintf("PVC %s 的 PV %s 亲和钉住本节点（local/hostpath）", pvc.Name, pv.Name)
		}
	}
	if v, ok := pod.Spec.NodeSelector[corev1.LabelHostname]; ok && (v == node.Name || v == node.Labels[corev1.LabelHostname]) {
		return true, "Pod nodeSelector 钉住本节点"
	}
	if na := pod.Spec.Affinity; na != nil && na.NodeAffinity != nil &&
		nodeSelectorPinsNode(na.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution, node) {
		return true, "Pod nodeAffinity 钉住本节点"
	}
	return false, ""
}

// nodeSelectorPinsNode NodeSelector 的 required 条款中是否存在指向本节点的
// hostname / metadata.name In 约束（存在即视为钉死——Pod 只能调度到列出的节点集合）
func nodeSelectorPinsNode(req *corev1.NodeSelector, node *corev1.Node) bool {
	if req == nil {
		return false
	}
	for _, term := range req.NodeSelectorTerms {
		for _, expr := range term.MatchExpressions {
			if expr.Operator != corev1.NodeSelectorOpIn {
				continue
			}
			if expr.Key != corev1.LabelHostname && expr.Key != "metadata.name" {
				continue
			}
			for _, v := range expr.Values {
				if v == node.Name || v == node.Labels[corev1.LabelHostname] {
					return true
				}
			}
		}
	}
	return false
}

// tolerationCoversRetire 现有容忍是否已覆盖退役污点（含通配容忍）
func tolerationCoversRetire(tolerations []corev1.Toleration) bool {
	for _, t := range tolerations {
		if t.Effect != "" && t.Effect != corev1.TaintEffectNoSchedule {
			continue
		}
		if t.Operator == corev1.TolerationOpExists && t.Key == "" {
			return true
		}
		if t.Key == RetireTaintKey && (t.Operator == corev1.TolerationOpExists || t.Value == retireTaintValue) {
			return true
		}
	}
	return false
}

// pdbProtecting 返回保护该 Pod 的 PDB 名称列表
func pdbProtecting(pod *corev1.Pod, pdbs []policyv1.PodDisruptionBudget) []string {
	var names []string
	for _, pdb := range pdbs {
		if pdb.Namespace != pod.Namespace || pdb.Spec.Selector == nil {
			continue
		}
		sel, err := metav1.LabelSelectorAsSelector(pdb.Spec.Selector)
		if err != nil {
			continue
		}
		if sel.Matches(labels.Set(pod.Labels)) {
			names = append(names, pdb.Name)
		}
	}
	return names
}

func hasRawHostPath(pod *corev1.Pod) bool {
	for _, vol := range pod.Spec.Volumes {
		if vol.HostPath != nil {
			return true
		}
	}
	return false
}

func nodeTaintPresent(node *corev1.Node) bool {
	for _, t := range node.Spec.Taints {
		if t.Key == RetireTaintKey && t.Effect == corev1.TaintEffectNoSchedule {
			return true
		}
	}
	return false
}
