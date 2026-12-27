package service

import (
	corev1 "k8s.io/api/core/v1"
	"math"
	"strings"
)

func clampInt(v, minV, maxV int) int {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func clampFloat(v, minV, maxV float64) float64 {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

// sanitizeFloat 将 NaN / Inf 浮点数清洗为 0，防止 JSON 序列化报错。
func sanitizeFloat(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstNonEmptyTrimmed(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func appendUniqueString(list *[]string, val string) {
	for _, item := range *list {
		if item == val {
			return
		}
	}
	*list = append(*list, val)
}

// isPodReady 检查Pod是否就绪
func isPodReady(pod *corev1.Pod) bool {
	if pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

// podAppName 提取Pod的应用名（优先 app 标签，退化到 app.kubernetes.io/name）
func podAppName(pod *corev1.Pod) string {
	appName := pod.Labels["app"]
	if appName == "" {
		appName = pod.Labels["app.kubernetes.io/name"]
	}
	return appName
}
