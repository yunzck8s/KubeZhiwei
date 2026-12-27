package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	k8sResourceListLimit   = 50
	configMapEntryMaxBytes = 1536
)

var inlineSecretLineRe = regexp.MustCompile(`(?i)^(\s*["']?(?:[a-z0-9_.-]*(?:password|passwd|secret|token|api[-_]?key|access[-_]?key|private[-_]?key|client[-_]?secret|app[-_]?secret|webhook|dsn|connection[-_]?string))["']?\s*[:=]\s*)(.+)$`)
var inlineURLCredRe = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^:/@\s]*:)([^@\s/]+)(@)`)
var inlineQuerySecretRe = regexp.MustCompile(`(?i)((?:password|passwd|secret|token|key)=)([^&\s"']+)`)

func normalizeAgentK8sKind(raw string) (normKind, perm string, namespaced bool, err error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "secret", "secrets":
		return "", "", true, errors.New("安全策略禁止通过本工具读取 Secret 明文")
	case "deployment", "deployments", "deploy":
		return "deployment", "workload.read", true, nil
	case "statefulset", "statefulsets", "sts":
		return "statefulset", "workload.read", true, nil
	case "daemonset", "daemonsets", "ds":
		return "daemonset", "workload.read", true, nil
	case "replicaset", "replicasets", "rs":
		return "replicaset", "workload.read", true, nil
	case "job", "jobs":
		return "job", "workload.read", true, nil
	case "cronjob", "cronjobs", "cj":
		return "cronjob", "workload.read", true, nil
	case "hpa", "horizontalpodautoscaler", "horizontalpodautoscalers":
		return "hpa", "workload.read", true, nil
	case "service", "services", "svc":
		return "service", "service.read", true, nil
	case "endpoint", "endpoints", "ep":
		return "endpoints", "service.read", true, nil
	case "endpointslice", "endpointslices":
		return "endpointslice", "service.read", true, nil
	case "ingress", "ingresses", "ing":
		return "ingress", "service.read", true, nil
	case "configmap", "configmaps", "cm":
		return "configmap", "configmap.read", true, nil
	case "pvc", "persistentvolumeclaim", "persistentvolumeclaims":
		return "pvc", "pvc.read", true, nil
	case "pod", "pods", "po":
		return "pod", "pod.read", true, nil
	case "node", "nodes", "no":
		return "node", "cluster.node.read", false, nil
	case "namespace", "namespaces", "ns":
		return "namespace", "cluster.read", false, nil
	case "pv", "persistentvolume", "persistentvolumes":
		return "pv", "cluster.storage.read", false, nil
	case "storageclass", "storageclasses", "sc":
		return "storageclass", "cluster.storage.read", false, nil
	case "pdb", "poddisruptionbudget", "poddisruptionbudgets":
		return "pdb", "workload.read", true, nil
	case "networkpolicy", "networkpolicies", "netpol":
		return "networkpolicy", "service.read", true, nil
	default:
		return "", "", true, fmt.Errorf("不支持的资源类型 %q（支持 deployment/statefulset/daemonset/replicaset/job/cronjob/hpa/pdb/service/endpoints/endpointslice/ingress/networkpolicy/configmap/pvc/pv/storageclass/pod/node/namespace）", raw)
	}
}

func (s *AgentService) toolGetK8sResource(ctx context.Context, _ *mcp.CallToolRequest, in agentGetK8sResourceInput) (*mcp.CallToolResult, any, error) {
	normKind, perm, namespaced, kErr := normalizeAgentK8sKind(in.Kind)
	if kErr != nil {
		return agentToolError("%s", kErr.Error())
	}
	ns := strings.TrimSpace(in.Namespace)
	if !namespaced {
		ns = ""
	}
	name := strings.TrimSpace(in.Name)
	if namespaced && name != "" && ns == "" {
		return agentToolError("参数缺失：查询单个 %s 详情时必须指定 namespace", normKind)
	}

	dec, authErr := authorizeMCPTool(ctx, "get_k8s_resource", in.Cluster, ns)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if err := requireExactK8sResourcePerm(dec, normKind, perm, namespaced, ns); err != nil {
		return agentToolError("%s", err.Error())
	}

	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}
	qCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	if name == "" {
		items, lErr := listK8sResourceSummaries(qCtx, client, dec, normKind, perm, namespaced, ns, strings.TrimSpace(in.LabelSelector))
		if lErr != nil {
			return agentToolError("列出 %s 失败: %v", normKind, lErr)
		}
		return s.toolResult(map[string]any{
			"kind":  normKind,
			"total": len(items),
			"items": items,
		})
	}

	detail, dErr := getK8sResourceDetail(qCtx, client, dec, normKind, ns, name)
	if dErr != nil {
		return agentToolError("查询 %s %s/%s 失败: %v", normKind, ns, name, dErr)
	}
	s.captureMemoryObservation(ctx, dec, normKind, ns, name, detail)
	return s.toolResult(detail)
}

func requireExactK8sResourcePerm(dec *mcpAuthzDecision, normKind, perm string, namespaced bool, ns string) error {
	if dec == nil || dec.Scope == nil || dec.IsSuperAdmin || dec.isSystem() {
		return nil
	}
	if !namespaced {
		if !dec.CanClusterPerm(perm) {
			return fmt.Errorf("权限不足: 查询 %s 需要集群 %s 的 %s 权限", normKind, dec.EffCluster, perm)
		}
		return nil
	}
	if ns != "" {
		if !dec.CanNamespacePerm(ns, perm) {
			return fmt.Errorf("权限不足: 查询命名空间 %s 的 %s 需要 %s 权限", ns, normKind, perm)
		}
		return nil
	}
	if allNS, allowed := dec.FilterNamespacesByPerm(perm); !allNS && len(allowed) == 0 {
		return fmt.Errorf("权限不足: 缺少集群 %s 的 %s 权限", dec.EffCluster, perm)
	}
	return nil
}

func listK8sResourceSummaries(ctx context.Context, client kubernetes.Interface, dec *mcpAuthzDecision, kind, perm string, namespaced bool, ns, selector string) ([]map[string]any, error) {
	opts := metav1.ListOptions{LabelSelector: selector}
	allowNS := func(itemNS string) bool {
		if !namespaced || ns != "" || dec == nil || dec.IsSuperAdmin || dec.isSystem() {
			return true
		}
		return dec.CanNamespacePerm(itemNS, perm)
	}
	appendCap := func(out []map[string]any, item map[string]any) ([]map[string]any, bool) {
		out = append(out, item)
		return out, len(out) >= k8sResourceListLimit
	}

	out := make([]map[string]any, 0)
	switch kind {
	case "deployment":
		list, err := client.AppsV1().Deployments(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, d := range list.Items {
			if !allowNS(d.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, map[string]any{
				"name": d.Name, "namespace": d.Namespace,
				"desired": ptrInt32Val(d.Spec.Replicas, 1), "ready": d.Status.ReadyReplicas,
				"updated": d.Status.UpdatedReplicas, "available": d.Status.AvailableReplicas,
				"images": summarizeContainerImages(d.Spec.Template.Spec.Containers),
			}); full {
				break
			}
		}
	case "statefulset":
		list, err := client.AppsV1().StatefulSets(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, st := range list.Items {
			if !allowNS(st.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, map[string]any{
				"name": st.Name, "namespace": st.Namespace,
				"desired": ptrInt32Val(st.Spec.Replicas, 1), "ready": st.Status.ReadyReplicas,
				"images": summarizeContainerImages(st.Spec.Template.Spec.Containers),
			}); full {
				break
			}
		}
	case "daemonset":
		list, err := client.AppsV1().DaemonSets(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, ds := range list.Items {
			if !allowNS(ds.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, map[string]any{
				"name": ds.Name, "namespace": ds.Namespace,
				"desired": ds.Status.DesiredNumberScheduled, "ready": ds.Status.NumberReady,
				"images": summarizeContainerImages(ds.Spec.Template.Spec.Containers),
			}); full {
				break
			}
		}
	case "replicaset":
		list, err := client.AppsV1().ReplicaSets(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, rs := range list.Items {
			if !allowNS(rs.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, summarizeReplicaSet(rs)); full {
				break
			}
		}
	case "job":
		list, err := client.BatchV1().Jobs(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, j := range list.Items {
			if !allowNS(j.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, map[string]any{
				"name": j.Name, "namespace": j.Namespace,
				"active": j.Status.Active, "succeeded": j.Status.Succeeded, "failed": j.Status.Failed,
			}); full {
				break
			}
		}
	case "cronjob":
		list, err := client.BatchV1().CronJobs(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, cj := range list.Items {
			if !allowNS(cj.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, map[string]any{
				"name": cj.Name, "namespace": cj.Namespace,
				"schedule": cj.Spec.Schedule, "suspend": ptrBoolVal(cj.Spec.Suspend),
				"active": len(cj.Status.Active),
			}); full {
				break
			}
		}
	case "hpa":
		list, err := client.AutoscalingV2().HorizontalPodAutoscalers(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, h := range list.Items {
			if !allowNS(h.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, map[string]any{
				"name": h.Name, "namespace": h.Namespace,
				"target": fmt.Sprintf("%s/%s", h.Spec.ScaleTargetRef.Kind, h.Spec.ScaleTargetRef.Name),
				"min":    ptrInt32Val(h.Spec.MinReplicas, 1), "max": h.Spec.MaxReplicas,
				"current": h.Status.CurrentReplicas, "desired": h.Status.DesiredReplicas,
			}); full {
				break
			}
		}
	case "service":
		list, err := client.CoreV1().Services(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, svc := range list.Items {
			if !allowNS(svc.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, map[string]any{
				"name": svc.Name, "namespace": svc.Namespace,
				"type": string(svc.Spec.Type), "clusterIP": svc.Spec.ClusterIP,
				"ports": formatServicePorts(svc.Spec.Ports),
			}); full {
				break
			}
		}
	case "endpoints":
		list, err := client.CoreV1().Endpoints(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, ep := range list.Items {
			if !allowNS(ep.Namespace) {
				continue
			}
			readyCnt, notReadyCnt := countEndpointAddrs(ep)
			var full bool
			if out, full = appendCap(out, map[string]any{
				"name": ep.Name, "namespace": ep.Namespace,
				"ready_addresses": readyCnt, "not_ready_addresses": notReadyCnt,
			}); full {
				break
			}
		}
	case "endpointslice":
		list, err := client.DiscoveryV1().EndpointSlices(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, es := range list.Items {
			if !allowNS(es.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, summarizeEndpointSlice(&es, false)); full {
				break
			}
		}
	case "ingress":
		list, err := client.NetworkingV1().Ingresses(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, ing := range list.Items {
			if !allowNS(ing.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, map[string]any{
				"name": ing.Name, "namespace": ing.Namespace,
				"class": strPtrVal(ing.Spec.IngressClassName), "hosts": summarizeIngressHosts(ing),
			}); full {
				break
			}
		}
	case "configmap":
		list, err := client.CoreV1().ConfigMaps(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, cm := range list.Items {
			if !allowNS(cm.Namespace) {
				continue
			}
			keys := make([]string, 0, len(cm.Data)+len(cm.BinaryData))
			for k := range cm.Data {
				keys = append(keys, k)
			}
			for k := range cm.BinaryData {
				keys = append(keys, k+"(binary)")
			}
			sort.Strings(keys)
			var full bool
			if out, full = appendCap(out, map[string]any{
				"name": cm.Name, "namespace": cm.Namespace, "keys": keys,
			}); full {
				break
			}
		}
	case "pvc":
		list, err := client.CoreV1().PersistentVolumeClaims(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, p := range list.Items {
			if !allowNS(p.Namespace) {
				continue
			}
			var full bool
			if out, full = appendCap(out, map[string]any{
				"name": p.Name, "namespace": p.Namespace,
				"phase": string(p.Status.Phase), "storageClass": strPtrVal(p.Spec.StorageClassName),
				"volume": p.Spec.VolumeName,
			}); full {
				break
			}
		}
	case "pod":
		list, err := client.CoreV1().Pods(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, p := range list.Items {
			if !allowNS(p.Namespace) {
				continue
			}
			readyCnt, totalCnt, restarts, waitReason := summarizePodHealth(&p)
			var full bool
			if out, full = appendCap(out, map[string]any{
				"name": p.Name, "namespace": p.Namespace, "phase": string(p.Status.Phase),
				"ready": fmt.Sprintf("%d/%d", readyCnt, totalCnt), "restarts": restarts,
				"node": p.Spec.NodeName, "waiting_reason": waitReason,
			}); full {
				break
			}
		}
	case "node":
		list, err := client.CoreV1().Nodes().List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, n := range list.Items {
			var full bool
			if out, full = appendCap(out, summarizeNode(&n)); full {
				break
			}
		}
	default:
		if p4Out, handled, err := listPhase4K8sResourceSummaries(ctx, client, dec.queryCluster(), kind, ns, opts, allowNS, appendCap); handled {
			return p4Out, err
		}
	}
	return out, nil
}

func getK8sResourceDetail(ctx context.Context, client kubernetes.Interface, dec *mcpAuthzDecision, kind, ns, name string) (map[string]any, error) {
	// AI MCP 输出对所有角色（含超级管理员）统一脱敏 ConfigMap 与容器敏感 Env，防止明文密钥发往外部大模型。
	const canReadSecrets = false
	switch kind {
	case "deployment":
		d, err := client.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		rsHistory := listOwnedReplicaSets(ctx, client, ns, d.UID)
		return map[string]any{
			"kind": "Deployment", "name": d.Name, "namespace": d.Namespace,
			"annotations":      redactAnnotationsMap(d.Annotations),
			"replicas":         ptrInt32Val(d.Spec.Replicas, 1),
			"ready_replicas":   d.Status.ReadyReplicas,
			"updated_replicas": d.Status.UpdatedReplicas,
			"paused":           d.Spec.Paused,
			"strategy":         string(d.Spec.Strategy.Type),
			"conditions":       summarizeDeployConditions(d.Status.Conditions),
			"containers":       summarizePodSpecContainers(d.Spec.Template.Spec, canReadSecrets),
			"replica_sets":     rsHistory,
		}, nil
	case "statefulset":
		st, err := client.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"kind": "StatefulSet", "name": st.Name, "namespace": st.Namespace,
			"annotations":    redactAnnotationsMap(st.Annotations),
			"replicas":       ptrInt32Val(st.Spec.Replicas, 1),
			"ready_replicas": st.Status.ReadyReplicas,
			"service_name":   st.Spec.ServiceName,
			"containers":     summarizePodSpecContainers(st.Spec.Template.Spec, canReadSecrets),
		}, nil
	case "daemonset":
		ds, err := client.AppsV1().DaemonSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"kind": "DaemonSet", "name": ds.Name, "namespace": ds.Namespace,
			"annotations": redactAnnotationsMap(ds.Annotations),
			"desired":     ds.Status.DesiredNumberScheduled, "ready": ds.Status.NumberReady,
			"containers": summarizePodSpecContainers(ds.Spec.Template.Spec, canReadSecrets),
		}, nil
	case "replicaset":
		rs, err := client.AppsV1().ReplicaSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		out := summarizeReplicaSet(*rs)
		out["kind"] = "ReplicaSet"
		out["annotations"] = redactAnnotationsMap(rs.Annotations)
		out["containers"] = summarizePodSpecContainers(rs.Spec.Template.Spec, canReadSecrets)
		return out, nil
	case "job":
		j, err := client.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return summarizeJobDetail(j, canReadSecrets), nil
	case "cronjob":
		cj, err := client.BatchV1().CronJobs(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"kind": "CronJob", "name": cj.Name, "namespace": cj.Namespace,
			"schedule": cj.Spec.Schedule, "suspend": ptrBoolVal(cj.Spec.Suspend),
			"active":     len(cj.Status.Active),
			"containers": summarizePodSpecContainers(cj.Spec.JobTemplate.Spec.Template.Spec, canReadSecrets),
		}, nil
	case "hpa":
		h, err := client.AutoscalingV2().HorizontalPodAutoscalers(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return summarizeHPADetail(h), nil
	case "service":
		svc, err := client.CoreV1().Services(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"kind": "Service", "name": svc.Name, "namespace": svc.Namespace, "uid": string(svc.UID),
			"annotations": redactAnnotationsMap(svc.Annotations),
			"type":        string(svc.Spec.Type), "clusterIP": svc.Spec.ClusterIP,
			"selector": svc.Spec.Selector, "ports": formatServicePorts(svc.Spec.Ports),
		}, nil
	case "endpoints":
		ep, err := client.CoreV1().Endpoints(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return summarizeEndpointsDetail(ep), nil
	case "endpointslice":
		es, err := client.DiscoveryV1().EndpointSlices(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return summarizeEndpointSlice(es, true), nil
	case "ingress":
		ing, err := client.NetworkingV1().Ingresses(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return summarizeIngressDetail(ing), nil
	case "configmap":
		cm, err := client.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"kind": "ConfigMap", "name": cm.Name, "namespace": cm.Namespace,
			"annotations": redactAnnotationsMap(cm.Annotations),
			"data":        redactConfigMapData(cm.Data, canReadSecrets),
			"binary_keys": mapKeysSorted(cm.BinaryData),
		}, nil
	case "pvc":
		p, err := client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"kind": "PersistentVolumeClaim", "name": p.Name, "namespace": p.Namespace,
			"phase": string(p.Status.Phase), "storageClass": strPtrVal(p.Spec.StorageClassName),
			"accessModes": p.Spec.AccessModes, "volume": p.Spec.VolumeName,
			"requested": p.Spec.Resources.Requests, "capacity": p.Status.Capacity,
		}, nil
	case "pod":
		p, err := Pod.GetPodDetail(client, name, ns)
		if err != nil {
			return nil, err
		}
		return trimPodForAgent(p), nil
	case "node":
		n, err := client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		out := summarizeNode(n)
		out["annotations"] = redactAnnotationsMap(n.Annotations)
		out["capacity"] = n.Status.Capacity
		out["allocatable"] = n.Status.Allocatable
		out["node_info"] = n.Status.NodeInfo
		return out, nil
	default:
		if p4Detail, handled, err := getPhase4K8sResourceDetail(ctx, client, dec.queryCluster(), kind, ns, name); handled {
			return p4Detail, err
		}
		return nil, fmt.Errorf("不支持的资源类型 %s", kind)
	}
}

func summarizePodSpecContainers(spec corev1.PodSpec, canReadSecrets bool) []map[string]any {
	out := make([]map[string]any, 0, len(spec.Containers))
	for _, c := range spec.Containers {
		envs := make([]map[string]any, 0, len(c.Env))
		for _, e := range c.Env {
			item := map[string]any{"name": e.Name}
			if e.ValueFrom != nil {
				if e.ValueFrom.SecretKeyRef != nil {
					item["secretKeyRef"] = e.ValueFrom.SecretKeyRef.Name + "." + e.ValueFrom.SecretKeyRef.Key
				} else if e.ValueFrom.ConfigMapKeyRef != nil {
					item["configMapKeyRef"] = e.ValueFrom.ConfigMapKeyRef.Name + "." + e.ValueFrom.ConfigMapKeyRef.Key
				} else if e.ValueFrom.FieldRef != nil {
					item["fieldRef"] = e.ValueFrom.FieldRef.FieldPath
				}
			} else if !canReadSecrets && isSensitiveAnnotationKey(e.Name) && strings.TrimSpace(e.Value) != "" {
				item["value"] = RedactedSecretPlaceholder
			} else {
				item["value"] = redactInlineSecretValue(e.Value)
			}
			envs = append(envs, item)
		}
		out = append(out, map[string]any{
			"name":            c.Name,
			"image":           c.Image,
			"resources":       map[string]any{"requests": c.Resources.Requests, "limits": c.Resources.Limits},
			"liveness_probe":  c.LivenessProbe != nil,
			"readiness_probe": c.ReadinessProbe != nil,
			"env":             envs,
		})
	}
	return out
}

func redactInlineSecretValue(v string) string {
	v = inlineURLCredRe.ReplaceAllString(v, "${1}"+RedactedSecretPlaceholder+"${3}")
	v = inlineQuerySecretRe.ReplaceAllString(v, "${1}"+RedactedSecretPlaceholder)
	return v
}

func redactConfigMapData(data map[string]string, canReadSecrets bool) map[string]string {
	out := make(map[string]string, len(data))
	for k, v := range data {
		if !canReadSecrets {
			if isSensitiveAnnotationKey(k) && strings.TrimSpace(v) != "" {
				out[k] = RedactedSecretPlaceholder
				continue
			}
			lines := strings.Split(v, "\n")
			inPEM := false
			for i, ln := range lines {
				if strings.Contains(ln, "PRIVATE KEY-----") {
					if strings.Contains(ln, "BEGIN ") {
						inPEM = true
						lines[i] = RedactedSecretPlaceholder
					} else {
						inPEM = false
						lines[i] = RedactedSecretPlaceholder
					}
					continue
				}
				if inPEM {
					lines[i] = RedactedSecretPlaceholder
					continue
				}
				ln = inlineSecretLineRe.ReplaceAllString(ln, "${1}"+RedactedSecretPlaceholder)
				lines[i] = redactInlineSecretValue(ln)
			}
			v = strings.Join(lines, "\n")
		}
		if len(v) > configMapEntryMaxBytes {
			v = v[:configMapEntryMaxBytes] + fmt.Sprintf("...[已截断，总长 %d 字节]", len(v))
		}
		out[k] = v
	}
	return out
}

func listOwnedReplicaSets(ctx context.Context, client kubernetes.Interface, ns string, ownerUID interface{}) []map[string]any {
	list, err := client.AppsV1().ReplicaSets(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return []map[string]any{}
	}
	owned := make([]appsv1.ReplicaSet, 0)
	for _, rs := range list.Items {
		for _, ref := range rs.OwnerReferences {
			if ref.UID == ownerUID {
				owned = append(owned, rs)
				break
			}
		}
	}
	sort.Slice(owned, func(i, j int) bool {
		ri, _ := strconv.Atoi(owned[i].Annotations["deployment.kubernetes.io/revision"])
		rj, _ := strconv.Atoi(owned[j].Annotations["deployment.kubernetes.io/revision"])
		if ri != rj {
			return ri > rj
		}
		return owned[i].CreationTimestamp.After(owned[j].CreationTimestamp.Time)
	})
	if len(owned) > 5 {
		owned = owned[:5]
	}
	out := make([]map[string]any, 0, len(owned))
	for _, rs := range owned {
		out = append(out, summarizeReplicaSet(rs))
	}
	return out
}

func summarizeReplicaSet(rs appsv1.ReplicaSet) map[string]any {
	return map[string]any{
		"name":       rs.Name,
		"namespace":  rs.Namespace,
		"revision":   rs.Annotations["deployment.kubernetes.io/revision"],
		"desired":    ptrInt32Val(rs.Spec.Replicas, 0),
		"ready":      rs.Status.ReadyReplicas,
		"images":     summarizeContainerImages(rs.Spec.Template.Spec.Containers),
		"created_at": rs.CreationTimestamp.UTC().Format(time.RFC3339),
	}
}

func summarizeContainerImages(cs []corev1.Container) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Image)
	}
	return out
}

func summarizeDeployConditions(conds []appsv1.DeploymentCondition) []map[string]any {
	out := make([]map[string]any, 0, len(conds))
	for _, c := range conds {
		out = append(out, map[string]any{"type": string(c.Type), "status": string(c.Status), "reason": c.Reason, "message": c.Message})
	}
	return out
}

func summarizeJobDetail(j *batchv1.Job, canReadSecrets bool) map[string]any {
	conds := make([]map[string]any, 0, len(j.Status.Conditions))
	for _, c := range j.Status.Conditions {
		conds = append(conds, map[string]any{"type": string(c.Type), "status": string(c.Status), "reason": c.Reason, "message": c.Message})
	}
	return map[string]any{
		"kind": "Job", "name": j.Name, "namespace": j.Namespace,
		"active": j.Status.Active, "succeeded": j.Status.Succeeded, "failed": j.Status.Failed,
		"conditions": conds,
		"containers": summarizePodSpecContainers(j.Spec.Template.Spec, canReadSecrets),
	}
}

func summarizeHPADetail(h *autoscalingv2.HorizontalPodAutoscaler) map[string]any {
	conds := make([]map[string]any, 0, len(h.Status.Conditions))
	for _, c := range h.Status.Conditions {
		conds = append(conds, map[string]any{"type": string(c.Type), "status": string(c.Status), "reason": c.Reason, "message": c.Message})
	}
	return map[string]any{
		"kind": "HorizontalPodAutoscaler", "name": h.Name, "namespace": h.Namespace,
		"target": fmt.Sprintf("%s/%s", h.Spec.ScaleTargetRef.Kind, h.Spec.ScaleTargetRef.Name),
		"min":    ptrInt32Val(h.Spec.MinReplicas, 1), "max": h.Spec.MaxReplicas,
		"current": h.Status.CurrentReplicas, "desired": h.Status.DesiredReplicas,
		"conditions": conds,
	}
}

func summarizeEndpointsDetail(ep *corev1.Endpoints) map[string]any {
	ready, notReady := make([]string, 0), make([]string, 0)
	for _, sub := range ep.Subsets {
		for _, a := range sub.Addresses {
			target := a.IP
			if a.TargetRef != nil {
				target += "(" + a.TargetRef.Name + ")"
			}
			ready = append(ready, target)
		}
		for _, a := range sub.NotReadyAddresses {
			target := a.IP
			if a.TargetRef != nil {
				target += "(" + a.TargetRef.Name + ")"
			}
			notReady = append(notReady, target)
		}
	}
	return map[string]any{
		"kind": "Endpoints", "name": ep.Name, "namespace": ep.Namespace,
		"ready": ready, "not_ready": notReady,
	}
}

func summarizeEndpointSlice(es *discoveryv1.EndpointSlice, detail bool) map[string]any {
	var ready, notReady, terminating int
	eps := make([]string, 0, len(es.Endpoints))
	for _, ep := range es.Endpoints {
		isReady := ep.Conditions.Ready == nil || *ep.Conditions.Ready
		isTerm := ptrBoolVal(ep.Conditions.Terminating)
		if isReady {
			ready++
		} else {
			notReady++
		}
		if isTerm {
			terminating++
		}
		if !detail && len(eps) >= 10 {
			continue
		}
		addr := strings.Join(ep.Addresses, ",")
		if ep.TargetRef != nil && ep.TargetRef.Name != "" {
			addr += "(" + ep.TargetRef.Name + ")"
		}
		if isTerm {
			addr += "[terminating]"
		} else if !isReady {
			addr += "[not-ready]"
		}
		eps = append(eps, addr)
	}
	ports := make([]string, 0, len(es.Ports))
	for _, p := range es.Ports {
		proto := corev1.ProtocolTCP
		if p.Protocol != nil {
			proto = *p.Protocol
		}
		ports = append(ports, fmt.Sprintf("%s:%d/%s", strPtrVal(p.Name), ptrInt32Val(p.Port, 0), proto))
	}
	age := ""
	if !es.CreationTimestamp.IsZero() {
		age = time.Since(es.CreationTimestamp.Time).Round(time.Second).String()
	}
	out := map[string]any{
		"name": es.Name, "namespace": es.Namespace,
		"address_type": string(es.AddressType),
		"service":      es.Labels[discoveryv1.LabelServiceName],
		"ready_count":  ready, "not_ready_count": notReady, "terminating_count": terminating,
		"endpoints": eps, "ports": ports, "age": age,
	}
	if detail {
		out["kind"] = "EndpointSlice"
	}
	return out
}

func summarizeIngressDetail(ing *networkingv1.Ingress) map[string]any {
	rules := make([]map[string]any, 0, len(ing.Spec.Rules))
	for _, r := range ing.Spec.Rules {
		paths := make([]map[string]any, 0)
		if r.HTTP != nil {
			for _, p := range r.HTTP.Paths {
				be := ""
				if p.Backend.Service != nil {
					be = p.Backend.Service.Name
					if p.Backend.Service.Port.Number > 0 {
						be += fmt.Sprintf(":%d", p.Backend.Service.Port.Number)
					} else if p.Backend.Service.Port.Name != "" {
						be += ":" + p.Backend.Service.Port.Name
					}
				}
				paths = append(paths, map[string]any{"path": p.Path, "pathType": p.PathType, "backend": be})
			}
		}
		rules = append(rules, map[string]any{"host": r.Host, "paths": paths})
	}
	tls := make([]map[string]any, 0, len(ing.Spec.TLS))
	for _, t := range ing.Spec.TLS {
		tls = append(tls, map[string]any{"hosts": t.Hosts, "secretName": t.SecretName})
	}
	return map[string]any{
		"kind": "Ingress", "name": ing.Name, "namespace": ing.Namespace,
		"class": strPtrVal(ing.Spec.IngressClassName), "rules": rules, "tls": tls,
		"annotations": redactAnnotationsMap(ing.Annotations),
	}
}

func summarizeNode(n *corev1.Node) map[string]any {
	conds := make([]string, 0, len(n.Status.Conditions))
	for _, c := range n.Status.Conditions {
		if c.Status == corev1.ConditionTrue || (c.Type == corev1.NodeReady && c.Status != corev1.ConditionTrue) {
			conds = append(conds, fmt.Sprintf("%s=%s(%s)", c.Type, c.Status, c.Reason))
		}
	}
	taints := make([]string, 0, len(n.Spec.Taints))
	for _, t := range n.Spec.Taints {
		taints = append(taints, fmt.Sprintf("%s=%s:%s", t.Key, t.Value, t.Effect))
	}
	return map[string]any{
		"name": n.Name, "unschedulable": n.Spec.Unschedulable,
		"conditions": conds, "taints": taints,
	}
}

func summarizePodHealth(p *corev1.Pod) (ready, total, restarts int, waitReason string) {
	for _, cs := range p.Status.ContainerStatuses {
		total++
		if cs.Ready {
			ready++
		}
		restarts += int(cs.RestartCount)
		if waitReason == "" && cs.State.Waiting != nil {
			waitReason = cs.State.Waiting.Reason
		}
	}
	return
}

func formatServicePorts(ports []corev1.ServicePort) []string {
	out := make([]string, 0, len(ports))
	for _, p := range ports {
		out = append(out, fmt.Sprintf("%s:%d->%s/%s", p.Name, p.Port, p.TargetPort.String(), p.Protocol))
	}
	return out
}

func countEndpointAddrs(ep corev1.Endpoints) (ready, notReady int) {
	for _, s := range ep.Subsets {
		ready += len(s.Addresses)
		notReady += len(s.NotReadyAddresses)
	}
	return
}

func summarizeIngressHosts(ing networkingv1.Ingress) []string {
	out := make([]string, 0, len(ing.Spec.Rules))
	for _, r := range ing.Spec.Rules {
		if r.Host != "" {
			out = append(out, r.Host)
		}
	}
	return out
}

func mapKeysSorted(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func ptrInt32Val(p *int32, def int32) int32 {
	if p == nil {
		return def
	}
	return *p
}

func ptrBoolVal(p *bool) bool {
	return p != nil && *p
}

func strPtrVal(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
