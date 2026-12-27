package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

var OverviewPods overviewPods

type overviewPods struct{}

// OverviewPodsStatusCounts 按 Overview 甜甜圈口径统计 Pod 运行状态分布。
type OverviewPodsStatusCounts struct {
	Running   int `json:"running"`
	NotReady  int `json:"notReady"`
	Pending   int `json:"pending"`
	Failed    int `json:"failed"`
	Succeeded int `json:"succeeded"`
	Unknown   int `json:"unknown"`
}

// OverviewPodsQosCounts 按 K8s QoS 等级统计 Pod 分布。
type OverviewPodsQosCounts struct {
	Guaranteed int `json:"guaranteed"`
	Burstable  int `json:"burstable"`
	BestEffort int `json:"bestEffort"`
}

// OverviewClusterQuota 非终止态 Pod 的集群总 Requests / Limits 配额汇总。
type OverviewClusterQuota struct {
	ReqCpuMilli int64 `json:"reqCpuMilli"`
	LimCpuMilli int64 `json:"limCpuMilli"`
	ReqMemBytes int64 `json:"reqMemBytes"`
	LimMemBytes int64 `json:"limMemBytes"`
}

// OverviewNamespacePodStat 命名空间三维资源分布（Pod 数 / 活跃 Pod 数 / CPU 配额 / 内存配额）。
type OverviewNamespacePodStat struct {
	Name       string `json:"name"`
	Pods       int    `json:"pods"`
	ActivePods int    `json:"activePods"`
	CpuMilli   int64  `json:"cpuMilli"`
	MemBytes   int64  `json:"memBytes"`
}

// OverviewPodsSummary 服务端聚合的总览 Pod 统计 DTO（替代前端拉取 2000 个完整 Pod 对象）。
type OverviewPodsSummary struct {
	Total          int                        `json:"total"`
	ActivePods     int                        `json:"activePods"`
	Status         OverviewPodsStatusCounts   `json:"status"`
	Qos            OverviewPodsQosCounts      `json:"qos"`
	TotalRestarts  int64                      `json:"totalRestarts"`
	RestartingPods int                        `json:"restartingPods"`
	UnboundedPods  int                        `json:"unboundedPods"`
	ClusterQuota   OverviewClusterQuota       `json:"clusterQuota"`
	Namespaces     []OverviewNamespacePodStat `json:"namespaces"`
}

// GetSummary 聚合指定集群（及可选命名空间白名单）下全部 Pod 的健康、QoS、配额与命名空间分布。
//
// 优先从 InformerMgr Pod Lister 内存读取；Informer 未同步时回退到 apiserver List。
// 当 restrict=true 时先按 allowedNS 过滤再聚合，确保命名空间受限角色不泄漏跨命名空间统计。
func (o *overviewPods) GetSummary(
	ctx context.Context,
	client kubernetes.Interface,
	cluster string,
	allowedNS []string,
	restrict bool,
) (*OverviewPodsSummary, error) {
	if restrict && len(allowedNS) == 0 {
		return emptyOverviewPodsSummary(), nil
	}
	if client == nil {
		return nil, errors.New("获取Pod总览统计失败: K8s客户端未初始化")
	}

	var allowSet map[string]bool
	if restrict {
		allowSet = make(map[string]bool, len(allowedNS))
		for _, ns := range allowedNS {
			if trimmed := strings.TrimSpace(ns); trimmed != "" {
				allowSet[trimmed] = true
			}
		}
		if len(allowSet) == 0 {
			return emptyOverviewPodsSummary(), nil
		}
	}

	clusterName := K8s.Normalize(strings.TrimSpace(cluster))
	if clusterName == "" {
		if cs, ok := client.(*kubernetes.Clientset); ok && cs != nil {
			clusterName = GetClusterNameFromClient(cs)
		}
	}

	if clusterName != "" && InformerMgr.IsResourceSynced(clusterName, InformerPods) {
		listers, err := InformerMgr.GetListers(clusterName)
		if err == nil && listers != nil && listers.Pods != nil {
			var podPtrs []*corev1.Pod
			if restrict && len(allowedNS) == 1 {
				podPtrs, err = listers.Pods.Pods(strings.TrimSpace(allowedNS[0])).List(labels.Everything())
			} else {
				podPtrs, err = listers.Pods.List(labels.Everything())
			}
			if err == nil {
				return aggregateOverviewPodPtrs(podPtrs, allowSet, restrict), nil
			}
			logger.Warn(fmt.Sprintf("从 Lister 获取 Pod 总览失败，回退到 API: %v", err))
		}
	}

	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := ContextHelper.FromParent(ctx, DefaultTimeout)
	defer cancel()

	queryNS := ""
	if restrict && len(allowedNS) == 1 {
		queryNS = strings.TrimSpace(allowedNS[0])
	}
	podList, err := client.CoreV1().Pods(queryNS).List(callCtx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取Pod列表失败, %w", err)
	}
	podPtrs := make([]*corev1.Pod, 0, len(podList.Items))
	for i := range podList.Items {
		podPtrs = append(podPtrs, &podList.Items[i])
	}
	return aggregateOverviewPodPtrs(podPtrs, allowSet, restrict), nil
}

func emptyOverviewPodsSummary() *OverviewPodsSummary {
	return &OverviewPodsSummary{
		Namespaces: make([]OverviewNamespacePodStat, 0),
	}
}

func aggregateOverviewPodPtrs(pods []*corev1.Pod, allowSet map[string]bool, restrict bool) *OverviewPodsSummary {
	summary := emptyOverviewPodsSummary()
	nsAgg := make(map[string]*OverviewNamespacePodStat)

	for _, pod := range pods {
		if pod == nil {
			continue
		}
		ns := pod.Namespace
		if ns == "" {
			ns = "default"
		}
		if restrict && !allowSet[ns] {
			continue
		}

		summary.Total++

		phase := pod.Status.Phase
		switch phase {
		case corev1.PodRunning:
			if isOverviewPodRunningReady(pod) {
				summary.Status.Running++
			} else {
				summary.Status.NotReady++
			}
		case corev1.PodPending:
			summary.Status.Pending++
		case corev1.PodFailed:
			summary.Status.Failed++
		case corev1.PodSucceeded:
			summary.Status.Succeeded++
		default:
			summary.Status.Unknown++
		}

		switch resolveOverviewPodQos(pod) {
		case corev1.PodQOSGuaranteed:
			summary.Qos.Guaranteed++
		case corev1.PodQOSBurstable:
			summary.Qos.Burstable++
		default:
			summary.Qos.BestEffort++
		}

		podRestarts := PodTotalRestarts(pod)
		summary.TotalRestarts += int64(podRestarts)
		if podRestarts > 0 {
			summary.RestartingPods++
		}

		nsEntry := nsAgg[ns]
		if nsEntry == nil {
			nsEntry = &OverviewNamespacePodStat{Name: ns}
			nsAgg[ns] = nsEntry
		}
		nsEntry.Pods++

		isTerminal := phase == corev1.PodSucceeded || phase == corev1.PodFailed
		if !isTerminal {
			summary.ActivePods++
			nsEntry.ActivePods++

			containers := PodRuntimeContainerSpecs(pod)
			missingLimit := len(containers) == 0
			for i := range containers {
				ctn := &containers[i]
				rCpu := resourceCPUMilli(ctn.Resources.Requests)
				lCpu := resourceCPUMilli(ctn.Resources.Limits)
				rMem := resourceMemBytes(ctn.Resources.Requests)
				lMem := resourceMemBytes(ctn.Resources.Limits)

				// K8s 语义：若只设 limit 未显式设 request，默认 request = limit
				effReqCpu := rCpu
				if effReqCpu <= 0 {
					effReqCpu = lCpu
				}
				effReqMem := rMem
				if effReqMem <= 0 {
					effReqMem = lMem
				}

				summary.ClusterQuota.ReqCpuMilli += effReqCpu
				summary.ClusterQuota.LimCpuMilli += lCpu
				summary.ClusterQuota.ReqMemBytes += effReqMem
				summary.ClusterQuota.LimMemBytes += lMem

				nsEntry.CpuMilli += effReqCpu
				nsEntry.MemBytes += effReqMem

				if lCpu <= 0 || lMem <= 0 {
					missingLimit = true
				}
			}
			if missingLimit {
				summary.UnboundedPods++
			}
		}
	}

	if len(nsAgg) > 0 {
		summary.Namespaces = make([]OverviewNamespacePodStat, 0, len(nsAgg))
		for _, entry := range nsAgg {
			summary.Namespaces = append(summary.Namespaces, *entry)
		}
		sort.Slice(summary.Namespaces, func(i, j int) bool {
			return summary.Namespaces[i].Name < summary.Namespaces[j].Name
		})
	}
	return summary
}

// isOverviewPodRunningReady 与前端 web/src/lib/pod.ts 的 podStatus(p).ok 在 Running 阶段保持完全一致。
func isOverviewPodRunningReady(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	if pod.DeletionTimestamp != nil || pod.Status.Reason != "" {
		return false
	}
	sidecars := NativeSidecarNames(pod)
	cs := pod.Status.ContainerStatuses
	ics := pod.Status.InitContainerStatuses

	allAppCompleted := pod.Status.Phase == corev1.PodSucceeded
	if !allAppCompleted && len(cs) > 0 {
		allAppCompleted = true
		for i := range cs {
			t := cs[i].State.Terminated
			if t == nil || t.ExitCode != 0 || (t.Reason != "" && t.Reason != "Completed") {
				allAppCompleted = false
				break
			}
		}
	}

	for i := range ics {
		ic := &ics[i]
		_, isSidecar := sidecars[ic.Name]
		if term := ic.State.Terminated; term != nil {
			normalInitDone := !isSidecar && term.ExitCode == 0 && (term.Reason == "" || term.Reason == "Completed")
			isGracefulSidecarStop := isSidecar && isGracefulNativeSidecarStop(term, allAppCompleted)
			if normalInitDone || isGracefulSidecarStop {
				continue
			}
			return false
		}
		if ic.State.Waiting != nil {
			return false
		}
		if ic.State.Running != nil {
			if isSidecar && ic.Started != nil && *ic.Started {
				continue
			}
			return false
		}
	}

	completedCount := 0
	for i := range cs {
		c := &cs[i]
		if c.State.Waiting != nil && c.State.Waiting.Reason != "" {
			return false
		}
		if term := c.State.Terminated; term != nil {
			if term.ExitCode != 0 {
				return false
			}
			if term.Reason != "" && term.Reason != "Completed" {
				return false
			}
			completedCount++
		}
	}

	if len(cs) > 0 && completedCount == len(cs) {
		return true
	}

	for i := range ics {
		ic := &ics[i]
		if _, isSidecar := sidecars[ic.Name]; isSidecar {
			if ic.Started == nil || !*ic.Started || !ic.Ready {
				return false
			}
		}
	}
	if pod.Status.Phase == corev1.PodRunning && len(cs) > 0 {
		for i := range cs {
			if !cs[i].Ready {
				return false
			}
		}
	}
	return pod.Status.Phase == corev1.PodRunning || pod.Status.Phase == corev1.PodSucceeded
}

// resolveOverviewPodQos 读取 status.qosClass，缺省时按 K8s 规范从容器资源声明回退推导。
func resolveOverviewPodQos(pod *corev1.Pod) corev1.PodQOSClass {
	if pod == nil {
		return corev1.PodQOSBestEffort
	}
	switch pod.Status.QOSClass {
	case corev1.PodQOSGuaranteed, corev1.PodQOSBurstable, corev1.PodQOSBestEffort:
		return pod.Status.QOSClass
	}

	totalContainers := len(pod.Spec.InitContainers) + len(pod.Spec.Containers)
	if totalContainers == 0 {
		return corev1.PodQOSBestEffort
	}

	allGuaranteed := true
	anyResource := false
	checkContainer := func(c *corev1.Container) {
		reqCpu := resourceCPUMilli(c.Resources.Requests)
		limCpu := resourceCPUMilli(c.Resources.Limits)
		reqMem := resourceMemBytes(c.Resources.Requests)
		limMem := resourceMemBytes(c.Resources.Limits)
		if reqCpu > 0 || limCpu > 0 || reqMem > 0 || limMem > 0 {
			anyResource = true
		}
		cpuEq := limCpu > 0 && (reqCpu == limCpu || reqCpu == 0)
		memEq := limMem > 0 && (reqMem == limMem || reqMem == 0)
		if !cpuEq || !memEq {
			allGuaranteed = false
		}
	}

	for i := range pod.Spec.InitContainers {
		checkContainer(&pod.Spec.InitContainers[i])
	}
	for i := range pod.Spec.Containers {
		checkContainer(&pod.Spec.Containers[i])
	}

	if allGuaranteed {
		return corev1.PodQOSGuaranteed
	}
	if anyResource {
		return corev1.PodQOSBurstable
	}
	return corev1.PodQOSBestEffort
}

func resourceCPUMilli(rl corev1.ResourceList) int64 {
	if rl == nil {
		return 0
	}
	q, ok := rl[corev1.ResourceCPU]
	if !ok {
		return 0
	}
	v := q.MilliValue()
	if v <= 0 {
		return 0
	}
	return v
}

func resourceMemBytes(rl corev1.ResourceList) int64 {
	if rl == nil {
		return 0
	}
	q, ok := rl[corev1.ResourceMemory]
	if !ok {
		return 0
	}
	v := q.Value()
	if v <= 0 {
		return 0
	}
	return v
}
