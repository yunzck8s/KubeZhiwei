package service

import (
	"time"

	corev1 "k8s.io/api/core/v1"
)

type inspectionPeriod struct {
	start, end time.Time
	window     string
}

// Window 已通过 normalizeInspectionWindow 校验。各类工作负载证据共用同一时刻。
func newInspectionPeriod(window string, end time.Time) inspectionPeriod {
	return inspectionPeriod{end.Add(-slaTimeRangeDuration(window)), end, window}
}

func (p inspectionPeriod) contains(ts time.Time) bool {
	return !ts.IsZero() && !ts.Before(p.start) && !ts.After(p.end)
}

var inspectionBeijing = time.FixedZone("UTC+08:00", 8*60*60)

// 统计已就绪且累计重启 >= 3 的 Pod。每个 Pod 只计一次，不能用优先展示的
// OOM 样本替代最近时间，也不能把正常结束的一次性 init 容器当作重启。
type highRestartStats struct {
	Total        int            `json:"total"`
	Recent       int            `json:"recent"`
	Older        int            `json:"older"`
	Unknown      int            `json:"unknown"`
	Partial      int            `json:"partial_timestamp_pods,omitempty"`
	Window       string         `json:"window"`
	Zone         string         `json:"timezone"`
	Dates        map[string]int `json:"last_termination_date_distribution,omitempty"`
	DatesOmitted bool           `json:"date_distribution_omitted,omitempty"`
}

func (s *highRestartStats) add(pod *corev1.Pod, period inspectionPeriod) {
	s.Total++
	var latest time.Time
	partial := false
	for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for _, cs := range statuses {
			if cs.RestartCount == 0 {
				continue
			}
			t := cs.LastTerminationState.Terminated
			if t == nil || t.FinishedAt.IsZero() || t.FinishedAt.Time.After(period.end) {
				partial = true
				continue
			}
			if t.FinishedAt.Time.After(latest) {
				latest = t.FinishedAt.Time
			}
		}
	}
	if latest.IsZero() {
		s.Unknown++
		return
	}
	// 仅使用实际观测到的上次终止时间。其他容器缺失记录时显式保留此限制。
	if partial {
		s.Partial++
	}
	if period.contains(latest) {
		s.Recent++
	} else {
		s.Older++
	}
	s.Dates[latest.In(inspectionBeijing).Format(time.DateOnly)]++
}

type inspectionTermination struct {
	Container  string `json:"container"`
	Reason     string `json:"reason"`
	ExitCode   int32  `json:"exit_code"`
	FinishedAt string `json:"finished_at,omitempty"`
	InWindow   bool   `json:"-"`
}

// 每个容器只保留最近一次终止记录，不能从 RestartCount 推导窗口内次数。
// 每 Pod 只展示一条证据，优先保留窗口内 OOM，避免被其他容器后续重启覆盖。
func lastInspectionTermination(pod *corev1.Pod, period inspectionPeriod) *inspectionTermination {
	var best *inspectionTermination
	var latest time.Time
	for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for _, cs := range statuses {
			for _, term := range []*corev1.ContainerStateTerminated{cs.LastTerminationState.Terminated, cs.State.Terminated} {
				if term == nil || (term == cs.State.Terminated && term.ExitCode == 0 && term.Reason != "OOMKilled") {
					continue
				}
				ts := term.FinishedAt.Time
				if ts.After(period.end) {
					continue
				}
				recent := period.contains(ts)
				if best != nil {
					oom := recent && term.Reason == "OOMKilled"
					bestOOM := best.InWindow && best.Reason == "OOMKilled"
					if (bestOOM && !oom) || (bestOOM == oom && !ts.After(latest)) {
						continue
					}
				}
				latest = ts
				best = &inspectionTermination{Container: cs.Name, Reason: term.Reason, ExitCode: term.ExitCode, InWindow: recent}
				if !ts.IsZero() {
					best.FinishedAt = ts.UTC().Format(time.RFC3339)
				}
			}
		}
	}
	return best
}

func inspectionAPMTriggers(m CorootAppMetrics) map[string]CorootMetricCell {
	cells := map[string]CorootMetricCell{
		"instances": m.Instances, "latency": m.Latency, "errors": m.Errors, "upstreams": m.Upstreams,
		"restarts": m.Restarts, "cpu": m.CPU, "memory": m.Memory, "diskIoLoad": m.DiskIOLoad,
		"diskUsage": m.DiskUsage, "network": m.Network, "dns": m.DNS, "logs": m.Logs,
	}
	for key, cell := range cells {
		if cell.Status != "critical" && cell.Status != "warning" {
			delete(cells, key)
			continue
		}
		cells[key] = CorootMetricCell{Value: cell.Value, Status: cell.Status}
	}
	return cells
}

// 在快照裁剪之前优先输出 critical，不改变缓存中的原始应用顺序。
func inspectionAbnormalApps(items []CorootApplicationItem, graph CorootServiceMapResponse) []map[string]any {
	targets := make(map[string]string, len(graph.Nodes))
	for _, n := range graph.Nodes {
		if !n.External && n.Name != "" {
			targets[n.ID] = n.Namespace + "/" + n.Name
		}
	}
	out := make([]map[string]any, 0, 8)
	for _, critical := range []bool{true, false} {
		for i := range items {
			a := &items[i]
			if (a.Status == "critical") != critical || (!critical && a.Status != "warning" && !a.HasLogErrors) {
				continue
			}
			row := map[string]any{
				"namespace": a.Namespace, "name": a.Name, "kind": a.Kind, "status": a.Status,
				"has_log_errors": a.HasLogErrors, "latency": a.Metrics.Latency.Value, "errors": a.Metrics.Errors.Value,
				"triggers": inspectionAPMTriggers(a.Metrics),
			}
			if a.Metrics.Upstreams.Status == "critical" {
				var peers []map[string]any
				total := 0
				for _, e := range graph.Edges {
					if e.Source != a.ID || e.Status != "critical" || targets[e.Target] == "" {
						continue
					}
					total++
					if len(peers) >= 3 {
						continue
					}
					peer := map[string]any{"target": targets[e.Target]}
					if e.ErrorRatePct != nil {
						peer["error_rate_pct"] = *e.ErrorRatePct
					}
					peers = append(peers, peer)
				}
				if len(peers) > 0 {
					row["critical_upstreams"] = peers
					row["critical_upstreams_coverage"] = evidenceCoverage(total, len(peers), "visible_internal_critical")
				}
			}
			out = append(out, row)
			if len(out) == cap(out) {
				return out
			}
		}
	}
	return out
}

func collectInspectionHostsSection(period inspectionPeriod) map[string]any {
	if Hosts == nil {
		return map[string]any{"available": false, "error": "主机资产存储未初始化"}
	}
	return summarizeInspectionHosts(Hosts.ListHostsFresh(), period)
}

func summarizeInspectionHosts(list []HostAsset, period inspectionPeriod) map[string]any {
	var stale int
	var oldest, newest time.Time

	var online, offline, authFailed, unknown, abnormalCount int
	abnormal := make([]map[string]any, 0)
	for _, h := range list {
		checked, err := time.Parse(time.RFC3339, h.LastCheckedAt)
		if err != nil || !period.contains(checked) || !hostProbeFresh(checked, period.end) {
			stale++
			unknown++
			abnormalCount++
			if len(abnormal) < 8 {
				abnormal = append(abnormal, map[string]any{"name": h.Name, "status": "unknown", "last_checked_at": h.LastCheckedAt, "stale": true})
			}
			continue
		}

		if oldest.IsZero() || checked.Before(oldest) {
			oldest = checked
		}
		if checked.After(newest) {
			newest = checked
		}
		switch h.Status {
		case "online":
			online++
		case "offline":
			offline++
		case "auth_failed":
			authFailed++
		default:
			unknown++
		}
		highLoad := h.SystemInfo.CPUUsagePct >= 80 || h.SystemInfo.MemUsagePct >= 85 || h.SystemInfo.DiskUsagePct >= 85
		if h.Status != "online" || highLoad {
			abnormalCount++
			if len(abnormal) >= 8 {
				continue
			}
			row := map[string]any{
				"last_checked_at": h.LastCheckedAt, "id": h.ID, "name": h.Name, "ip": h.IP, "group": h.Group, "status": h.Status,
			}
			if h.Status == "online" {
				row["cpu_pct"], row["mem_pct"], row["disk_pct"] = h.SystemInfo.CPUUsagePct, h.SystemInfo.MemUsagePct, h.SystemInfo.DiskUsagePct
			}
			abnormal = append(abnormal, row)
		}
	}
	result := map[string]any{
		"max_age_seconds": int(hostProbeMaxAge.Seconds()),
		"available":       true, "source": "last_host_probe", "window": period.window, "stale_or_unchecked": stale, "total": len(list), "online": online, "offline": offline,
		"auth_failed": authFailed, "unknown": unknown, "abnormal_hosts": abnormal,
		"abnormal_hosts_coverage": evidenceCoverage(abnormalCount, len(abnormal), "abnormal"),
	}
	if !newest.IsZero() {
		result["oldest_checked_at"], result["newest_checked_at"] = oldest, newest
	}
	return result
}
