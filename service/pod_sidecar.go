package service

import (
	corev1 "k8s.io/api/core/v1"
)

// IsNativeSidecarContainer 判断容器是否为 K8s 1.28+ (KEP-753) 原生常驻 Sidecar（声明于 spec.initContainers 且 restartPolicy == Always）。
func IsNativeSidecarContainer(c *corev1.Container) bool {
	return c != nil && c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
}

// NativeSidecarNames 返回 Pod spec.initContainers 中所有原生常驻 Sidecar 容器名集合。
func NativeSidecarNames(pod *corev1.Pod) map[string]struct{} {
	names := make(map[string]struct{})
	if pod == nil {
		return names
	}
	for i := range pod.Spec.InitContainers {
		c := &pod.Spec.InitContainers[i]
		if IsNativeSidecarContainer(c) && c.Name != "" {
			names[c.Name] = struct{}{}
		}
	}
	return names
}

// PodReadyAndTotalCounts 按 kubectl printPod 口径统计常驻容器就绪数与总数：
// - total = len(spec.containers) + 原生常驻 Sidecar 数
// - ready = 主容器 Ready 数 + 原生 Sidecar 已 Started 且 Ready 数
func PodReadyAndTotalCounts(pod *corev1.Pod) (ready, total int) {
	if pod == nil {
		return 0, 0
	}
	sidecars := NativeSidecarNames(pod)
	total = len(pod.Spec.Containers) + len(sidecars)
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Ready {
			ready++
		}
	}
	for _, ic := range pod.Status.InitContainerStatuses {
		if _, ok := sidecars[ic.Name]; ok && ic.Started != nil && *ic.Started && ic.Ready {
			ready++
		}
	}
	return ready, total
}

// PodTotalRestarts 汇总 Pod 全部容器（含 InitContainerStatuses / 原生 Sidecar 与业务主容器）的累计重启次数。
func PodTotalRestarts(pod *corev1.Pod) int32 {
	if pod == nil {
		return 0
	}
	var restarts int32
	for _, cs := range pod.Status.InitContainerStatuses {
		restarts += cs.RestartCount
	}
	for _, cs := range pod.Status.ContainerStatuses {
		restarts += cs.RestartCount
	}
	return restarts
}

// FindPodContainerStatus 在 ContainerStatuses 与 InitContainerStatuses 中按名称查找容器状态。
func FindPodContainerStatus(pod *corev1.Pod, name string) (corev1.ContainerStatus, bool) {
	if pod == nil || name == "" {
		return corev1.ContainerStatus{}, false
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name == name {
			return cs, true
		}
	}
	for _, cs := range pod.Status.InitContainerStatuses {
		if cs.Name == name {
			return cs, true
		}
	}
	return corev1.ContainerStatus{}, false
}

// PodRuntimeContainerSpecs 返回 Pod 所有运行期常驻容器规格（业务主容器 + 原生常驻 Sidecar）。
func PodRuntimeContainerSpecs(pod *corev1.Pod) []corev1.Container {
	if pod == nil {
		return nil
	}
	out := make([]corev1.Container, 0, len(pod.Spec.Containers)+len(pod.Spec.InitContainers))
	out = append(out, pod.Spec.Containers...)
	for i := range pod.Spec.InitContainers {
		c := pod.Spec.InitContainers[i]
		if IsNativeSidecarContainer(&c) {
			out = append(out, c)
		}
	}
	return out
}

// selectBusinessContainerName 从 Pod 中选择目标业务容器：
// 显式 requested 优先匹配非边车主容器或任意原生 Sidecar；否则返回首个非边车主容器（兜底 Containers[0]）。
func selectBusinessContainerName(pod *corev1.Pod, requested string) string {
	if pod == nil || len(pod.Spec.Containers) == 0 {
		return ""
	}
	if requested != "" {
		for _, c := range pod.Spec.Containers {
			if c.Name == requested && !isKnownSidecarContainer(c.Name) {
				return c.Name
			}
		}
		for i := range pod.Spec.InitContainers {
			c := &pod.Spec.InitContainers[i]
			if c.Name == requested && c.Name != "kubea-oom-collector" && IsNativeSidecarContainer(c) {
				return c.Name
			}
		}
	}
	for _, c := range pod.Spec.Containers {
		if !isKnownSidecarContainer(c.Name) {
			return c.Name
		}
	}
	for _, c := range pod.Spec.Containers {
		if c.Name != "kubea-oom-collector" {
			return c.Name
		}
	}
	return ""
}
