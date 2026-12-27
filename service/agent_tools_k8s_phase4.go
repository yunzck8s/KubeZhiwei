package service

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// ===== 零 RBAC Sidecar K8s 扩展 MCP 工具集（4 只读 + 4 交互写）=====
// 注册入口统一置于本文件，保障跨栈 52 工具契约测试单一扫描。

type agentInstantMetricPoint struct {
	Metric map[string]string `json:"metric"`
	Value  []interface{}     `json:"value"`
}

var (
	promSafeIdentRe = regexp.MustCompile(`^[a-zA-Z0-9]([-a-zA-Z0-9._]*[a-zA-Z0-9])?$`)

	nsMetricsInstantQueryFn = func(cluster, promQL string) ([]agentInstantMetricPoint, error) {
		raw, err := executePromQueryForCluster(cluster, promQL)
		if err != nil {
			return nil, err
		}
		out := make([]agentInstantMetricPoint, 0, len(raw))
		for _, r := range raw {
			out = append(out, agentInstantMetricPoint{Metric: r.Metric, Value: r.Value})
		}
		return out, nil
	}

	nsMetricsRangeQueryFn = queryPromRangeLabeledForCluster

	veleroDynClientFactory = func(cluster string) (dynamic.Interface, error) {
		return Velero.GetDyn(cluster)
	}
)

func (s *AgentService) registerPhase4K8sTools() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "list_namespaces",
		Description: "列出当前集群中用户已授权访问的命名空间列表（含阶段、标签与创建时间）。" +
			"持有 cluster.read 且全命名空间授权时返回全部命名空间，否则严格过滤为当前用户授权命名空间集合。",
	}, s.toolListNamespaces)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "query_namespace_metrics",
		Description: "按结构化预设指标查询单个已授权命名空间内的工作负载与 Pod 指标（cpu / memory / restarts / network_rx / network_tx / pod_status），" +
			"支持按 pod 或 workload 名称前缀过滤及瞬时或区间查询。适用于无集群级 monitor.observability.read 权限的命名空间用户，严禁传入任意裸 PromQL。",
	}, s.toolQueryNamespaceMetrics)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "k8s_helm_list",
		Description: "只读列出集群或指定命名空间下已部署的 Helm Release 摘要（名称、命名空间、版本、状态、Chart 与更新时间），按 helm.read 命名空间权限过滤。",
	}, s.toolK8sHelmList)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "k8s_velero_list",
		Description: "只读列出 Velero 备份记录（backups）、定时备份策略（schedules）与备份存储位置（locations），按 velero.read 权限与授权命名空间范围过滤。",
	}, s.toolK8sVeleroList)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "k8s_delete_resource",
		Description: "交互式单次审批安全删除指定 K8s 资源（支持 service / ingress / configmap / job / cronjob / pvc 或显式 api_version 的自定义资源 CR）。" +
			"硬拦截 Secret、Node、KubeZhiwei 自保护对象、OOM 隔离抓包对象及高危控制面/RBAC/CRD 组资源。",
	}, s.toolK8sDeleteResource)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "k8s_node_operate",
		Description: "交互式单次审批执行节点受控运维操作（cordon 禁止调度 / uncordon 恢复调度 / taint 污点增删 / label 标签增删）。" +
			"严格禁止删除节点，严禁添加或修改 NoExecute 污点，禁止修改受保护的系统节点标签或污点。",
	}, s.toolK8sNodeOperate)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "k8s_helm_rollback",
		Description: "交互式单次审批将指定命名空间下的 Helm Release 回滚至目标历史 revision。" +
			"硬拦截 KubeZhiwei 自身控制面 Release 与 kubea-system 命名空间回滚。",
	}, s.toolK8sHelmRollback)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "k8s_velero_backup",
		Description: "交互式单次审批触发一次按需 Velero 备份，严格校验 included_namespaces 与当前用户的 velero.write 命名空间授权范围，" +
			"自动写入操作人归因注解与平台审计。",
	}, s.toolK8sVeleroBackup)
}

// ----- 输入结构（严禁在 jsonschema 标签中使用 WORD= 前缀）-----

type agentListNamespacesInput struct {
	Cluster       string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Keyword       string `json:"keyword,omitempty" jsonschema:"可选：按命名空间名称子串过滤"`
	LabelSelector string `json:"label_selector,omitempty" jsonschema:"可选：K8s 标签选择器"`
}

type agentQueryNamespaceMetricsInput struct {
	Cluster   string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace string `json:"namespace" jsonschema:"目标命名空间，必填"`
	Metric    string `json:"metric" jsonschema:"结构化预设指标：cpu / memory / restarts / network_rx / network_tx / pod_status，必填"`
	Pod       string `json:"pod,omitempty" jsonschema:"可选：精确 Pod 名称过滤"`
	Workload  string `json:"workload,omitempty" jsonschema:"可选：工作负载名称前缀过滤（匹配该工作负载下属 Pod）"`
	Start     string `json:"start,omitempty" jsonschema:"可选：区间查询起始时间（RFC3339 或相对时长如 1h）；留空为瞬时查询"`
	End       string `json:"end,omitempty" jsonschema:"可选：区间查询结束时间（RFC3339 或相对时长）；默认当前时间"`
	Step      int    `json:"step,omitempty" jsonschema:"可选：区间查询步长（秒），默认 60，范围 15 到 300"`
	TopK      int    `json:"top_k,omitempty" jsonschema:"可选：返回序列数上限，默认 20，最大 50"`
}

type agentK8sHelmListInput struct {
	Cluster   string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace string `json:"namespace,omitempty" jsonschema:"可选：指定命名空间；留空则按当前账号授权范围列出"`
	Keyword   string `json:"keyword,omitempty" jsonschema:"可选：按 Release 名称子串过滤"`
}

type agentK8sVeleroListInput struct {
	Cluster      string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Resource     string `json:"resource,omitempty" jsonschema:"可选：查询类型，支持 all（默认）/ backups / schedules / locations"`
	ScheduleName string `json:"schedule_name,omitempty" jsonschema:"可选：按来源备份策略名过滤 backups"`
	Namespace    string `json:"namespace,omitempty" jsonschema:"可选：按包含的命名空间过滤 backups 与 schedules"`
}

type agentK8sDeleteResourceInput struct {
	Cluster    string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Kind       string `json:"kind" jsonschema:"资源类型：service / ingress / configmap / job / cronjob / pvc，或配合 api_version 指定自定义资源 Kind，必填"`
	APIVersion string `json:"api_version,omitempty" jsonschema:"可选：删除自定义资源 CR 时必填（如 monitoring.coreos.com/v1）"`
	Namespace  string `json:"namespace,omitempty" jsonschema:"命名空间级资源必填；集群级自定义资源留空"`
	Name       string `json:"name" jsonschema:"目标资源名称，必填"`
	Reason     string `json:"reason,omitempty" jsonschema:"删除原因说明"`
}

type agentK8sNodeOperateInput struct {
	Cluster      string            `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Node         string            `json:"node" jsonschema:"目标节点名称，必填"`
	Operation    string            `json:"operation" jsonschema:"节点操作类型：cordon / uncordon / taint / label，必填"`
	TaintKey     string            `json:"taint_key,omitempty" jsonschema:"operation 为 taint 时必填：污点键名"`
	TaintValue   string            `json:"taint_value,omitempty" jsonschema:"operation 为 taint 时可选：污点值"`
	TaintEffect  string            `json:"taint_effect,omitempty" jsonschema:"operation 为 taint 时必填：仅允许 NoSchedule 或 PreferNoSchedule，禁止 NoExecute"`
	Remove       bool              `json:"remove,omitempty" jsonschema:"operation 为 taint 时设为 true 表示移除匹配的污点"`
	Labels       map[string]string `json:"labels,omitempty" jsonschema:"operation 为 label 时要设置或更新的标签键值对"`
	RemoveLabels []string          `json:"remove_labels,omitempty" jsonschema:"operation 为 label 时要移除的标签键名列表"`
	Reason       string            `json:"reason,omitempty" jsonschema:"节点操作原因说明"`
}

type agentK8sHelmRollbackInput struct {
	Cluster     string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace   string `json:"namespace" jsonschema:"Release 所在命名空间，必填"`
	ReleaseName string `json:"release_name" jsonschema:"Helm Release 名称，必填"`
	Revision    int    `json:"revision" jsonschema:"目标历史版本号（正整数），必填"`
	Reason      string `json:"reason,omitempty" jsonschema:"回滚原因说明"`
}

type agentK8sVeleroBackupInput struct {
	Cluster            string   `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	IncludedNamespaces []string `json:"included_namespaces" jsonschema:"要备份的命名空间列表（全集群备份仅限拥有全命名空间 velero.write 权限的用户传星号），必填"`
	TTLHours           int      `json:"ttl_hours,omitempty" jsonschema:"可选：备份保留时长（小时），默认 720，上限 8760"`
	FsBackup           bool     `json:"fs_backup,omitempty" jsonschema:"可选：是否启用文件系统卷备份，默认 false"`
	StorageLocation    string   `json:"storage_location,omitempty" jsonschema:"可选：指定 BackupStorageLocation 名称，留空使用默认存储位置"`
	Reason             string   `json:"reason,omitempty" jsonschema:"触发备份原因说明"`
}

// ----- get_k8s_resource 扩展的 5 种资源类型（namespace / pv / storageclass / pdb / networkpolicy）-----

func listAgentNamespaces(ctx context.Context, client kubernetes.Interface, cluster string, opts metav1.ListOptions) ([]corev1.Namespace, error) {
	selector, err := labels.Parse(opts.LabelSelector)
	if err != nil {
		return nil, err
	}
	return listFromListerOrAPI(ctx, cluster, client, InformerNamespaces,
		func(l *ClusterListers) ([]*corev1.Namespace, error) { return l.Namespaces.List(selector) },
		func(ctx context.Context) ([]corev1.Namespace, error) {
			list, err := client.CoreV1().Namespaces().List(ctx, opts)
			if err != nil {
				return nil, err
			}
			return list.Items, nil
		},
	)
}

func listPhase4K8sResourceSummaries(
	ctx context.Context,
	client kubernetes.Interface,
	cluster, kind, ns string,
	opts metav1.ListOptions,
	allowNS func(string) bool,
	appendCap func([]map[string]any, map[string]any) ([]map[string]any, bool),
) ([]map[string]any, bool, error) {
	out := make([]map[string]any, 0)
	switch kind {
	case "namespace":
		items, err := listAgentNamespaces(ctx, client, cluster, opts)
		if err != nil {
			return nil, true, err
		}
		// Indexer 不保证返回顺序，先按名称排序以保持截断范围稳定。
		sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
		for _, item := range items {
			var full bool
			if out, full = appendCap(out, summarizeNamespaceSummary(&item)); full {
				break
			}
		}
		return out, true, nil
	case "pv":
		selector, err := labels.Parse(opts.LabelSelector)
		if err != nil {
			return nil, true, err
		}
		items, err := listFromListerOrAPI(ctx, cluster, client, InformerPVs,
			func(l *ClusterListers) ([]*corev1.PersistentVolume, error) { return l.PVs.List(selector) },
			func(ctx context.Context) ([]corev1.PersistentVolume, error) {
				list, err := client.CoreV1().PersistentVolumes().List(ctx, opts)
				if err != nil {
					return nil, err
				}
				return list.Items, nil
			},
		)
		if err != nil {
			return nil, true, err
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
		for _, item := range items {
			var full bool
			if out, full = appendCap(out, summarizePV(&item, false)); full {
				break
			}
		}
		return out, true, nil
	case "storageclass":
		list, err := client.StorageV1().StorageClasses().List(ctx, opts)
		if err != nil {
			return nil, true, err
		}
		for _, item := range list.Items {
			var full bool
			if out, full = appendCap(out, summarizeStorageClass(&item, false)); full {
				break
			}
		}
		return out, true, nil
	case "pdb":
		list, err := client.PolicyV1().PodDisruptionBudgets(ns).List(ctx, opts)
		if err != nil {
			return nil, true, err
		}
		for _, item := range list.Items {
			if !allowNS(item.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, summarizePDB(&item, false)); full {
				break
			}
		}
		return out, true, nil
	case "networkpolicy":
		list, err := client.NetworkingV1().NetworkPolicies(ns).List(ctx, opts)
		if err != nil {
			return nil, true, err
		}
		for _, item := range list.Items {
			if !allowNS(item.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, summarizeNetworkPolicy(&item, false)); full {
				break
			}
		}
		return out, true, nil
	}
	return nil, false, nil
}

func getPhase4K8sResourceDetail(ctx context.Context, client kubernetes.Interface, cluster, kind, ns, name string) (map[string]any, bool, error) {
	switch kind {
	case "namespace":
		item, err := getFromListerOrAPI(ctx, cluster, client, InformerNamespaces,
			func(l *ClusterListers) (*corev1.Namespace, error) { return l.Namespaces.Get(name) },
			(*corev1.Namespace).DeepCopy,
			func(ctx context.Context) (*corev1.Namespace, error) {
				return client.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
			},
		)
		if err != nil {
			return nil, true, err
		}
		out := summarizeNamespaceSummary(item)
		out["kind"] = "Namespace"
		out["annotations"] = redactAnnotationsMap(item.Annotations)
		return out, true, nil
	case "pv":
		item, err := getFromListerOrAPI(ctx, cluster, client, InformerPVs,
			func(l *ClusterListers) (*corev1.PersistentVolume, error) { return l.PVs.Get(name) },
			(*corev1.PersistentVolume).DeepCopy,
			func(ctx context.Context) (*corev1.PersistentVolume, error) {
				return client.CoreV1().PersistentVolumes().Get(ctx, name, metav1.GetOptions{})
			},
		)
		if err != nil {
			return nil, true, err
		}
		return summarizePV(item, true), true, nil
	case "storageclass":
		item, err := client.StorageV1().StorageClasses().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, true, err
		}
		return summarizeStorageClass(item, true), true, nil
	case "pdb":
		item, err := client.PolicyV1().PodDisruptionBudgets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, true, err
		}
		return summarizePDB(item, true), true, nil
	case "networkpolicy":
		item, err := client.NetworkingV1().NetworkPolicies(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, true, err
		}
		return summarizeNetworkPolicy(item, true), true, nil
	}
	return nil, false, nil
}

func summarizeNamespaceSummary(item *corev1.Namespace) map[string]any {
	created := ""
	if !item.CreationTimestamp.IsZero() {
		created = item.CreationTimestamp.UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"name":       item.Name,
		"phase":      string(item.Status.Phase),
		"labels":     item.Labels,
		"created_at": created,
	}
}

func summarizePV(pv *corev1.PersistentVolume, detail bool) map[string]any {
	claimRef := ""
	if pv.Spec.ClaimRef != nil {
		claimRef = pv.Spec.ClaimRef.Namespace + "/" + pv.Spec.ClaimRef.Name
	}
	out := map[string]any{
		"name":           pv.Name,
		"phase":          string(pv.Status.Phase),
		"storage_class":  pv.Spec.StorageClassName,
		"reclaim_policy": string(pv.Spec.PersistentVolumeReclaimPolicy),
		"access_modes":   pv.Spec.AccessModes,
		"capacity":       pv.Spec.Capacity,
		"claim":          claimRef,
	}
	if detail {
		out["kind"] = "PersistentVolume"
		out["labels"] = pv.Labels
		out["annotations"] = redactAnnotationsMap(pv.Annotations)
		out["volume_mode"] = pv.Spec.VolumeMode
	}
	return out
}

func summarizeStorageClass(sc *storagev1.StorageClass, detail bool) map[string]any {
	isDefault := sc.Annotations["storageclass.kubernetes.io/is-default-class"] == "true" ||
		sc.Annotations["storageclass.beta.kubernetes.io/is-default-class"] == "true"
	reclaim := ""
	if sc.ReclaimPolicy != nil {
		reclaim = string(*sc.ReclaimPolicy)
	}
	bindMode := ""
	if sc.VolumeBindingMode != nil {
		bindMode = string(*sc.VolumeBindingMode)
	}
	out := map[string]any{
		"name":                  sc.Name,
		"provisioner":           sc.Provisioner,
		"is_default":            isDefault,
		"reclaim_policy":        reclaim,
		"volume_binding_mode":   bindMode,
		"allow_volume_expansion": ptrBoolVal(sc.AllowVolumeExpansion),
	}
	if detail {
		out["kind"] = "StorageClass"
		out["labels"] = sc.Labels
		out["annotations"] = redactAnnotationsMap(sc.Annotations)
		out["parameters"] = redactConfigMapData(sc.Parameters, false)
		out["mount_options"] = nonNilStrings(sc.MountOptions)
	}
	return out
}

func summarizePDB(pdb *policyv1.PodDisruptionBudget, detail bool) map[string]any {
	out := map[string]any{
		"name":                pdb.Name,
		"namespace":           pdb.Namespace,
		"current_healthy":     pdb.Status.CurrentHealthy,
		"desired_healthy":     pdb.Status.DesiredHealthy,
		"disruptions_allowed": pdb.Status.DisruptionsAllowed,
		"expected_pods":       pdb.Status.ExpectedPods,
	}
	if pdb.Spec.MinAvailable != nil {
		out["min_available"] = pdb.Spec.MinAvailable.String()
	}
	if pdb.Spec.MaxUnavailable != nil {
		out["max_unavailable"] = pdb.Spec.MaxUnavailable.String()
	}
	if detail {
		out["kind"] = "PodDisruptionBudget"
		out["labels"] = pdb.Labels
		out["annotations"] = redactAnnotationsMap(pdb.Annotations)
		if pdb.Spec.Selector != nil {
			out["selector"] = pdb.Spec.Selector.MatchLabels
		}
	}
	return out
}

func summarizeNetworkPolicy(np *networkingv1.NetworkPolicy, detail bool) map[string]any {
	policyTypes := make([]string, 0, len(np.Spec.PolicyTypes))
	for _, pt := range np.Spec.PolicyTypes {
		policyTypes = append(policyTypes, string(pt))
	}
	out := map[string]any{
		"name":          np.Name,
		"namespace":     np.Namespace,
		"pod_selector":  np.Spec.PodSelector.MatchLabels,
		"policy_types":  policyTypes,
		"ingress_rules": len(np.Spec.Ingress),
		"egress_rules":  len(np.Spec.Egress),
	}
	if detail {
		out["kind"] = "NetworkPolicy"
		out["labels"] = np.Labels
		out["annotations"] = redactAnnotationsMap(np.Annotations)
		out["ingress"] = append([]networkingv1.NetworkPolicyIngressRule{}, np.Spec.Ingress...)
		out["egress"] = append([]networkingv1.NetworkPolicyEgressRule{}, np.Spec.Egress...)
	}
	return out
}

// ----- 1. list_namespaces -----

func (s *AgentService) toolListNamespaces(ctx context.Context, _ *mcp.CallToolRequest, in agentListNamespacesInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "list_namespaces", in.Cluster, "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}

	canSeeAll := false
	var allowedSet map[string]bool
	switch {
	case dec.IsSuperAdmin || dec.isSystem():
		canSeeAll = true
	case dec.Principal != nil:
		if PrincipalHasClusterPerm(dec.Principal, dec.EffCluster, "cluster.read") &&
			PrincipalAllNamespacesAllowed(dec.Principal, dec.EffCluster, "") {
			canSeeAll = true
		} else {
			allowed := PrincipalAllowedNamespaces(dec.Principal, dec.EffCluster, "")
			allowedSet = make(map[string]bool, len(allowed))
			for _, ns := range allowed {
				allowedSet[ns] = true
			}
		}
	case dec.Scope != nil && dec.Scope.AllNamespaces:
		canSeeAll = true
	case dec.Scope != nil:
		allowedSet = make(map[string]bool, len(dec.Scope.AllowedNamespaces))
		for _, ns := range dec.Scope.AllowedNamespaces {
			allowedSet[ns] = true
		}
	default:
		canSeeAll = true
	}

	qCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	list, err := listAgentNamespaces(qCtx, client, dec.queryCluster(), metav1.ListOptions{
		LabelSelector: strings.TrimSpace(in.LabelSelector),
	})
	if err != nil {
		return agentToolError("查询命名空间列表失败: %v", err)
	}

	kw := strings.ToLower(strings.TrimSpace(in.Keyword))
	items := make([]map[string]any, 0, len(list))
	for i := range list {
		nsObj := &list[i]
		if !canSeeAll && !allowedSet[nsObj.Name] {
			continue
		}
		if kw != "" && !strings.Contains(strings.ToLower(nsObj.Name), kw) {
			continue
		}
		items = append(items, summarizeNamespaceSummary(nsObj))
	}
	sort.Slice(items, func(i, j int) bool {
		ni, _ := items[i]["name"].(string)
		nj, _ := items[j]["name"].(string)
		return ni < nj
	})
	return s.toolResult(map[string]any{
		"cluster":  dec.EffCluster,
		"all_ns":   canSeeAll,
		"total":    len(items),
		"items":    items,
	})
}

// ----- 2. query_namespace_metrics -----

func isSafePromIdent(val string) bool {
	if val == "" || len(val) > 253 {
		return false
	}
	return promSafeIdentRe.MatchString(val)
}

func buildScopedNamespacePromQL(metric, ns, pod, workload string, topK int) (string, error) {
	if !isSafePromIdent(ns) {
		return "", fmt.Errorf("参数非法：namespace %q 包含不允许的字符", ns)
	}
	podFilter := ""
	if pod != "" {
		if !isSafePromIdent(pod) {
			return "", fmt.Errorf("参数非法：pod %q 包含不允许的字符", pod)
		}
		podFilter = fmt.Sprintf(`,pod="%s"`, pod)
	} else if workload != "" {
		if !isSafePromIdent(workload) {
			return "", fmt.Errorf("参数非法：workload %q 包含不允许的字符", workload)
		}
		escaped := strings.ReplaceAll(workload, ".", `\\.`)
		podFilter = fmt.Sprintf(`,pod=~"%s-.*"`, escaped)
	}

	switch strings.ToLower(strings.TrimSpace(metric)) {
	case "cpu":
		return fmt.Sprintf(`topk(%d, sum by (pod) (rate(container_cpu_usage_seconds_total{namespace="%s",container!="",container!="POD"%s}[5m])))`, topK, ns, podFilter), nil
	case "memory":
		return fmt.Sprintf(`topk(%d, sum by (pod) (container_memory_working_set_bytes{namespace="%s",container!="",container!="POD"%s}))`, topK, ns, podFilter), nil
	case "restarts":
		return fmt.Sprintf(`topk(%d, sum by (pod) (increase(kube_pod_container_status_restarts_total{namespace="%s"%s}[1h])))`, topK, ns, podFilter), nil
	case "network_rx":
		return fmt.Sprintf(`topk(%d, sum by (pod) (rate(container_network_receive_bytes_total{namespace="%s"%s}[5m])))`, topK, ns, podFilter), nil
	case "network_tx":
		return fmt.Sprintf(`topk(%d, sum by (pod) (rate(container_network_transmit_bytes_total{namespace="%s"%s}[5m])))`, topK, ns, podFilter), nil
	case "pod_status":
		return fmt.Sprintf(`sum by (pod, phase) (kube_pod_status_phase{namespace="%s"%s} > 0)`, ns, podFilter), nil
	default:
		return "", fmt.Errorf("不支持的指标预设 %q（仅支持 cpu / memory / restarts / network_rx / network_tx / pod_status）", metric)
	}
}

func (s *AgentService) toolQueryNamespaceMetrics(ctx context.Context, _ *mcp.CallToolRequest, in agentQueryNamespaceMetricsInput) (*mcp.CallToolResult, any, error) {
	ns := strings.TrimSpace(in.Namespace)
	if ns == "" {
		return agentToolError("参数缺失：namespace 不能为空")
	}
	dec, authErr := authorizeMCPTool(ctx, "query_namespace_metrics", in.Cluster, ns)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}

	topK := in.TopK
	if topK <= 0 {
		topK = 20
	}
	if topK > 50 {
		topK = 50
	}

	promQL, err := buildScopedNamespacePromQL(in.Metric, ns, strings.TrimSpace(in.Pod), strings.TrimSpace(in.Workload), topK)
	if err != nil {
		return agentToolError("%s", err.Error())
	}

	if strings.TrimSpace(in.Start) == "" && strings.TrimSpace(in.End) == "" {
		results, qErr := nsMetricsInstantQueryFn(dec.queryCluster(), promQL)
		if qErr != nil {
			return agentToolError("命名空间指标瞬时查询失败: %v", qErr)
		}
		return agentMetricResult(s, promQL, results)
	}

	start, end, tErr := agentParseTimeRange(strings.TrimSpace(in.Start), strings.TrimSpace(in.End), time.Hour)
	if tErr != nil {
		return agentToolError("时间参数错误: %v（支持 RFC3339 或相对时长如 1h/30m）", tErr)
	}
	step := in.Step
	if step <= 0 {
		step = 60
	}
	if step < 15 {
		step = 15
	}
	if step > 300 {
		step = 300
	}
	series, qErr := nsMetricsRangeQueryFn(dec.queryCluster(), promQL, start, end, step)
	if qErr != nil {
		return agentToolError("命名空间指标区间查询失败: %v", qErr)
	}
	return agentMetricResult(s, promQL, series)
}

// ----- 3. k8s_helm_list -----

func (s *AgentService) toolK8sHelmList(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sHelmListInput) (*mcp.CallToolResult, any, error) {
	ns := strings.TrimSpace(in.Namespace)
	dec, authErr := authorizeMCPTool(ctx, "k8s_helm_list", in.Cluster, ns)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}

	releases, err := Helm.ListReleases(client, ns, strings.TrimSpace(in.Keyword))
	if err != nil {
		return agentToolError("列出 Helm Release 失败: %v", err)
	}
	if ns == "" {
		if allNS, allowed := dec.FilterNamespacesByPerm("helm.read"); !allNS {
			filtered := make([]HelmReleaseSummary, 0, len(releases))
			for _, r := range releases {
				if stringSliceContains(allowed, r.Namespace) {
					filtered = append(filtered, r)
				}
			}
			releases = filtered
		}
	}
	return s.toolResult(map[string]any{
		"cluster":   dec.EffCluster,
		"namespace": ns,
		"total":     len(releases),
		"items":     releases,
	})
}

// ----- 4. k8s_velero_list -----

func veleroNamespacesAllowedForDecision(dec *mcpAuthzDecision, included []string, filterNS string) bool {
	if filterNS != "" {
		matched := false
		for _, item := range included {
			if item == "*" || item == filterNS {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	allNS, allowed := dec.FilterNamespacesByPerm("velero.read")
	if allNS {
		return true
	}
	if len(included) == 0 {
		return false
	}
	for _, item := range included {
		if item == "*" || !stringSliceContains(allowed, item) {
			return false
		}
	}
	return true
}

func (s *AgentService) toolK8sVeleroList(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sVeleroListInput) (*mcp.CallToolResult, any, error) {
	filterNS := strings.TrimSpace(in.Namespace)
	dec, authErr := authorizeMCPTool(ctx, "k8s_velero_list", in.Cluster, filterNS)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	resType := strings.ToLower(strings.TrimSpace(in.Resource))
	if resType == "" {
		resType = "all"
	}
	switch resType {
	case "all", "backups", "schedules", "locations":
	default:
		return agentToolError("不支持的 resource 参数 %q（仅支持 all / backups / schedules / locations）", in.Resource)
	}

	dyn, err := veleroDynClientFactory(dec.queryCluster())
	if err != nil || dyn == nil {
		return agentToolError("初始化 Velero 客户端失败: %v", err)
	}
	qCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	out := map[string]any{
		"cluster":  dec.EffCluster,
		"resource": resType,
	}
	if resType == "all" || resType == "backups" {
		backups, bErr := Velero.ListBackupsContext(qCtx, dyn, strings.TrimSpace(in.ScheduleName))
		if bErr != nil {
			return agentToolError("%s", bErr.Error())
		}
		filtered := make([]VeleroBackupSummary, 0, len(backups))
		for _, b := range backups {
			if veleroNamespacesAllowedForDecision(dec, b.IncludedNamespaces, filterNS) {
				filtered = append(filtered, b)
			}
		}
		out["backups"] = filtered
	}
	if resType == "all" || resType == "schedules" {
		schedules, sErr := Velero.ListSchedulesContext(qCtx, dyn)
		if sErr != nil {
			return agentToolError("%s", sErr.Error())
		}
		filtered := make([]VeleroScheduleSummary, 0, len(schedules))
		for _, sc := range schedules {
			if veleroNamespacesAllowedForDecision(dec, sc.IncludedNamespaces, filterNS) {
				filtered = append(filtered, sc)
			}
		}
		out["schedules"] = filtered
	}
	if resType == "all" || resType == "locations" {
		locs, lErr := Velero.ListStorageLocationsContext(qCtx, dyn)
		if lErr != nil {
			return agentToolError("%s", lErr.Error())
		}
		out["locations"] = locs
	}
	return s.toolResult(out)
}
