package service

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/alertmanager/template"
)

const (
	// defaultNginxResolveCycles 默认连续未触发周期数达到 5 轮才判定恢复，抑制短时波动导致刚恢复即复发。
	defaultNginxResolveCycles = 5
	slaFlapCooldownWindow     = 15 * time.Minute
	slaFlapMaxExtraSustain    = 2
	slaFlapMaxResolveCycles   = 10
	slaFlapStateMaxAge        = time.Hour
	latencyMixAt              = "latency_mix_at" // 最后一次实际降级的评估窗右边界，随管道快照预热，不参与指纹
	latencyMixCycles          = "latency_mix_cycles"
)

type slaFlapRecord struct {
	resolvedAt time.Time
	flapCount  int
}

func serviceLatencyP1Key(svc, project string) string {
	return alertKey(buildServiceSLAAlert(SLAAlertSvcLatencyP1, "critical", "P1", svc, "", ReleaseCheckResult{}, project, "", "", time.Time{}))
}

// 备用副本没有运行中的评估器，只读取共享周期指纹，不在请求链路上预热或改写告警状态。
func filterFollowerLatencyMix(ctx context.Context, in SLAEvaluationInput) bool {
	rt := GetHARuntime()
	if rt == nil || rt.Alerts == nil {
		return false
	}
	qctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	sets, err := rt.Alerts.ListCycleSets(qctx)
	if err != nil || qctx.Err() != nil {
		return false
	}
	for _, set := range sets {
		if set.SourceKey == "nginx" {
			for svc := range in.latencyMix {
				if slices.Contains(set.Fingerprints, serviceLatencyP1Key(svc, in.ProjectName)) {
					delete(in.latencyMix, svc)
				}
			}
			break
		}
	}
	// buildHASnapshotLocked 省略空集合，成功读取但没有 nginx 行表示无活动指纹。
	return true
}

// 定时评估和手动刷新均保护活动 P1。只读查询不改变计数，也不提前完成主备预热。
func (n *NginxMonitorAlertService) keepPendingLatencyP1(in SLAEvaluationInput) {
	if len(in.latencyMix) == 0 {
		return
	}
	n.evalMu.Lock()
	defer n.evalMu.Unlock()
	var persisted map[string]template.Alert
	if !n.seededFromPipe {
		persisted = AlertPipe.CycleAlerts("nginx")
	}
	for svc := range in.latencyMix {
		key := serviceLatencyP1Key(svc, in.ProjectName)
		_, restored := persisted[key]
		if _, active := n.activeFiring[key]; active || restored || n.sustainCounters[key] > 0 {
			delete(in.latencyMix, svc)
		}
	}
}

// P2 和 P1 指纹不同。仅接续由流量占比降级的原始 P1 轮次，普通 P2 与中断的轮次不计入。
// 在 reconcileCycleAlerts 之前调用，沿用其触发、恢复及震荡退避门槛。调用方持有 evalMu。
func (n *NginxMonitorAlertService) carryLatencyMixCycles(in SLAEvaluationInput, candidates []template.Alert) {
	var next map[string]int
	for _, a := range candidates {
		switch a.Labels["alertname"] {
		case SLAAlertSvcLatencyP2:
			svc := a.Labels["service"]
			if a.Annotations[latencyMixAt] != "" {
				if next == nil {
					next = make(map[string]int)
				}
				key := serviceLatencyP1Key(svc, in.ProjectName)
				next[key] = n.previousMixCycles(in, key, alertKey(a)) + 1
				a.Annotations[latencyMixCycles] = strconv.Itoa(next[key])
			}
		case SLAAlertSvcLatencyP1:
			key := alertKey(a)
			p2 := buildServiceSLAAlert(SLAAlertSvcLatencyP2, "warning", "P2", a.Labels["service"], "", ReleaseCheckResult{}, in.ProjectName, "", "", time.Time{})
			if count := n.previousMixCycles(in, key, alertKey(p2)); count > 0 {
				n.sustainCounters[key] = count
			}
		}
	}
	n.mixStreak = next
}

// 普通 P2 可能先于降级 P2 触发。切主后只能接续相邻窗口记录的实际降级轮数。
func (n *NginxMonitorAlertService) previousMixCycles(in SLAEvaluationInput, p1Key, p2Key string) int {
	if count := n.mixStreak[p1Key]; count > 0 {
		return count
	}
	prev, ok := n.activeFiring[p2Key]
	if !ok || n.missingCycles[p2Key] != 0 {
		return 0
	}
	at, err := time.Parse(time.RFC3339, prev.Annotations[latencyMixAt])
	interval := n.effectiveCheckInterval(in.Settings)
	gap := (interval + time.Minute - 1).Truncate(time.Minute)
	if err != nil || at.After(in.Now) || in.Now.Sub(at) > gap {
		return 0
	}
	count, err := strconv.Atoi(prev.Annotations[latencyMixCycles])
	if err != nil || count <= 0 {
		return 0
	}
	return count
}

// seedFromPipelineLocked 在重启或主备切换后的首个评估周期从 AlertPipeline 预热仍处于 firing 的周期告警，
// 防止滞回状态机从空启动将存量告警重过 sustainCycles 而触发误恢复与持续时间归零。调用方须持有 n.evalMu。
func (n *NginxMonitorAlertService) seedFromPipelineLocked(pipe *AlertPipeline, resolveCycles int) int {
	if n == nil || n.seededFromPipe {
		return 0
	}
	n.seededFromPipe = true
	if pipe == nil {
		return 0
	}
	existing := pipe.CycleAlerts("nginx")
	if len(existing) == 0 {
		return 0
	}
	if n.activeFiring == nil {
		n.activeFiring = make(map[string]template.Alert, len(existing))
	}
	if n.activeResolveTargets == nil {
		n.activeResolveTargets = make(map[string]int, len(existing))
	}
	if resolveCycles < 1 {
		resolveCycles = defaultNginxResolveCycles
	}
	seeded := 0
	for k, a := range existing {
		if _, exists := n.activeFiring[k]; exists {
			continue
		}
		n.activeFiring[k] = a
		if n.activeResolveTargets[k] < resolveCycles {
			n.activeResolveTargets[k] = resolveCycles
		}
		seeded++
	}
	return seeded
}

// reconcileCycleAlerts 以单一滞回状态机协调连续触发（sustainCycles）、恢复确认（resolveCycles）
// 与震荡自适应退避：已处于 firing 的告警只要重新命中原始 candidates 即直接清零缺失计数并维持 firing，
// 无需重新经历 sustainCycles 门槛，避免缺席 1 轮后误恢复再立刻重发。
func (n *NginxMonitorAlertService) reconcileCycleAlerts(
	candidates []template.Alert,
	sustainCycles, resolveCycles int,
	now time.Time,
) []template.Alert {
	if n == nil {
		return candidates
	}
	if sustainCycles < 1 {
		sustainCycles = 1
	}
	if resolveCycles < 1 {
		resolveCycles = 1
	}
	if now.IsZero() {
		now = time.Now()
	}

	if n.sustainCounters == nil {
		n.sustainCounters = make(map[string]int)
	}
	if n.activeFiring == nil {
		n.activeFiring = make(map[string]template.Alert)
	}
	if n.missingCycles == nil {
		n.missingCycles = make(map[string]int)
	}
	if n.activeResolveTargets == nil {
		n.activeResolveTargets = make(map[string]int)
	}
	if n.recentResolved == nil {
		n.recentResolved = make(map[string]slaFlapRecord)
	}

	for k, rec := range n.recentResolved {
		if now.Sub(rec.resolvedAt) > slaFlapStateMaxAge {
			if _, firing := n.activeFiring[k]; !firing {
				if _, pending := n.sustainCounters[k]; !pending {
					delete(n.recentResolved, k)
				}
			}
		}
	}

	candMap := make(map[string]struct{}, len(candidates))
	out := make([]template.Alert, 0, len(candidates)+len(n.activeFiring))

	for _, a := range candidates {
		k := alertKey(a)
		if _, dup := candMap[k]; dup {
			continue
		}
		candMap[k] = struct{}{}

		if prev, firing := n.activeFiring[k]; firing {
			if !prev.StartsAt.IsZero() && (a.StartsAt.IsZero() || prev.StartsAt.Before(a.StartsAt)) {
				a.StartsAt = prev.StartsAt
			}
			n.activeFiring[k] = a
			delete(n.missingCycles, k)
			delete(n.sustainCounters, k)
			if n.activeResolveTargets[k] < resolveCycles {
				n.activeResolveTargets[k] = resolveCycles
			}
			out = append(out, a)
			continue
		}

		effSustain := sustainCycles
		effResolve := resolveCycles
		if rec, ok := n.recentResolved[k]; ok && !now.Before(rec.resolvedAt) && now.Sub(rec.resolvedAt) <= slaFlapCooldownWindow {
			effSustain = sustainCycles + min(rec.flapCount, slaFlapMaxExtraSustain)
			effResolve = min(resolveCycles*(1+rec.flapCount), max(resolveCycles, slaFlapMaxResolveCycles))
		}

		n.sustainCounters[k]++
		if n.sustainCounters[k] >= effSustain {
			n.activeFiring[k] = a
			n.activeResolveTargets[k] = effResolve
			delete(n.missingCycles, k)
			delete(n.sustainCounters, k)
			out = append(out, a)
		}
	}

	for k := range n.sustainCounters {
		if _, ok := candMap[k]; !ok {
			delete(n.sustainCounters, k)
		}
	}

	activeKeys := make([]string, 0, len(n.activeFiring))
	for k := range n.activeFiring {
		activeKeys = append(activeKeys, k)
	}
	sort.Strings(activeKeys)

	for _, k := range activeKeys {
		if _, ok := candMap[k]; ok {
			continue
		}
		prevAlert := n.activeFiring[k]
		n.missingCycles[k]++
		target := max(n.activeResolveTargets[k], resolveCycles)
		if n.missingCycles[k] < target {
			out = append(out, prevAlert)
			continue
		}
		delete(n.activeFiring, k)
		delete(n.missingCycles, k)
		delete(n.activeResolveTargets, k)
		delete(n.sustainCounters, k)

		flapCount := 1
		if prev, ok := n.recentResolved[k]; ok && !now.Before(prev.resolvedAt) && now.Sub(prev.resolvedAt) <= slaFlapCooldownWindow*2 {
			flapCount = min(prev.flapCount+1, 3)
		}
		n.recentResolved[k] = slaFlapRecord{
			resolvedAt: now,
			flapCount:  flapCount,
		}
	}

	return out
}

// formatSLACycleAlertsBrief 格式化 SLA 周期推送日志摘要，便于直接从日志回溯每轮触发或恢复的具体对象。
func formatSLACycleAlertsBrief(alerts []template.Alert, maxItems int) string {
	if len(alerts) == 0 {
		return ""
	}
	if maxItems <= 0 {
		maxItems = len(alerts)
	}
	limit := min(len(alerts), maxItems)
	items := make([]string, 0, limit+1)
	for i := 0; i < limit; i++ {
		a := alerts[i]
		target := strings.TrimSpace(a.Annotations["interface_url"])
		if target == "" {
			target = strings.TrimSpace(a.Labels["service"])
		}
		if target == "" {
			target = strings.TrimSpace(a.Labels["instance"])
		}
		parts := make([]string, 0, 3)
		if p := strings.TrimSpace(a.Labels["priority"]); p != "" {
			parts = append(parts, p)
		}
		if name := strings.TrimSpace(a.Labels["alertname"]); name != "" {
			parts = append(parts, name)
		}
		if target != "" {
			parts = append(parts, target)
		}
		items = append(items, strings.Join(parts, " "))
	}
	if len(alerts) > limit {
		items = append(items, fmt.Sprintf("...共 %d 条", len(alerts)))
	}
	return " [" + strings.Join(items, "; ") + "]"
}
