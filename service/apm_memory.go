package service

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
)

// 部分容器未限额时，没有可与 Pod 总用量比较的总限额。仅对有配额的
// 容器逐个计算水位，既避免无上限的主容器触发误报，也不漏掉 sidecar 压力。
func (inst *ApmInstanceSnapshot) setPodMemoryLimits(specs []corev1.Container) {
	var limited int
	for _, c := range specs {
		if n := c.Resources.Limits.Memory().Value(); n > 0 {
			inst.MemLimitBytes += float64(n)
			limited++
		}
	}
	if limited == 0 || limited == len(specs) {
		return
	}
	inst.MemLimitBytes = 0
	inst.partialMemLimits = make(map[string]float64, limited)
	for _, c := range specs {
		if n := c.Resources.Limits.Memory().Value(); n > 0 {
			inst.partialMemLimits[c.Name] = float64(n)
		}
	}
}

func (inst *ApmInstanceSnapshot) applyMemoryLimitFallback(limit float64) {
	// Node Agent 的单个容器限额不能填作多容器 Pod 总限额。
	if inst.PodName != "" && len(inst.Containers) > 1 {
		return
	}
	if inst.MemLimitBytes == 0 && limit > 0 && limit < 1e16 {
		inst.MemLimitBytes = limit
	}
}

type apmMemoryPeak struct {
	pct       float64
	container string
}

func (inst *ApmInstanceSnapshot) addMemoryUsage(container string, used float64) {
	inst.MemRSSBytes += used
	if limit := inst.partialMemLimits[container]; limit > 0 {
		if pct := used / limit * 100; pct > inst.containerPeak.pct {
			inst.containerPeak = apmMemoryPeak{pct, container}
		}
	}
}

func (inst *ApmInstanceSnapshot) memoryPeak() apmMemoryPeak {
	if inst.MemLimitBytes > 0 {
		return apmMemoryPeak{pct: inst.MemRSSBytes / inst.MemLimitBytes * 100}
	}
	return inst.containerPeak
}

func (app *ApmAppSnapshot) memoryPeak() apmMemoryPeak {
	var peak apmMemoryPeak
	for _, inst := range app.Instances {
		if p := inst.memoryPeak(); p.pct > peak.pct {
			peak = p
		}
	}
	return peak
}

func (peak apmMemoryPeak) label() string {
	if peak.container != "" {
		return fmt.Sprintf("%s %.0f%%", peak.container, peak.pct)
	}
	return fmt.Sprintf("%.0f%%", peak.pct)
}
