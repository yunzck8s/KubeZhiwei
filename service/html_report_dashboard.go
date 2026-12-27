package service

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// ===== 全集群五域巡检共享采集与可视化仪表盘编译器 =====

// collectInspectionSnapshotData 并发采集全集群与业务五大领域快照数据（未做 MCP 8KB 裁剪），
// 供 MCP 工具裁剪返回与定时巡检可视化离线 HTML 仪表盘共同复用。
func collectInspectionSnapshotData(ctx context.Context, in agentGetInspectionSnapshotInput, deps inspectionDeps) (*inspectionSnapshotResponse, error) {
	window, err := normalizeInspectionWindow(in.Window)
	if err != nil {
		return nil, err
	}
	selected, unknown := resolveInspectionDomains(in.Domains)
	if len(selected) == 0 {
		return nil, errString("未指定有效巡检域（可选值：cluster, workloads, alerts, sla_apm, backup_hosts）")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	snapCtx, cancel := context.WithTimeout(ctx, inspectionSnapshotTimeout)
	defer cancel()

	type domainSlot struct {
		name string
		ch   chan map[string]any
	}
	slots := make([]domainSlot, 0, len(selected))
	var wg sync.WaitGroup
	for _, dom := range selected {
		fn := deps.collectors[dom]
		if fn == nil {
			continue
		}
		slot := domainSlot{name: dom, ch: make(chan map[string]any, 1)}
		slots = append(slots, slot)
		wg.Add(1)
		go func(sl domainSlot, collect func(context.Context, string) map[string]any) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					sl.ch <- map[string]any{"available": false, "error": fmt.Sprintf("域采集发生异常: %v", r)}
				}
			}()
			res := collect(snapCtx, window)
			if res == nil {
				res = map[string]any{"available": false, "error": "采集结果为空"}
			}
			sl.ch <- res
		}(slot, fn)
	}
	waitWithBudgetOrCtx(snapCtx, &wg, inspectionSnapshotTimeout)

	warnings := make([]string, 0, len(unknown))
	for _, u := range unknown {
		warnings = append(warnings, fmt.Sprintf("已忽略未知巡检域: %s", u))
	}
	domainsOut := make(map[string]map[string]any, len(slots))
	for _, slot := range slots {
		select {
		case res := <-slot.ch:
			domainsOut[slot.name] = res
		default:
			domainsOut[slot.name] = map[string]any{"available": false, "error": "采集超时（超过 15s 预算）"}
		}
	}

	clusterName := strings.TrimSpace(in.Cluster)
	if clusterName == "" {
		clusterName = currentScheduleClusterName()
	}
	if dec := mcpAuthzDecisionFromContext(ctx); dec != nil && dec.Scope != nil && dec.EffCluster != "" {
		clusterName = dec.EffCluster
	}
	return &inspectionSnapshotResponse{
		Cluster:     clusterName,
		Window:      window,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Domains:     domainsOut,
		Warnings:    warnings,
	}, nil
}

func shouldAttachInspectionSnapshot(sched *AgentSchedule) bool {
	if sched == nil {
		return false
	}
	if sched.ID == BuiltinClusterInspectionScheduleID {
		return true
	}
	lowerPrompt := strings.ToLower(sched.Prompt)
	return strings.Contains(lowerPrompt, "get_inspection_snapshot") ||
		strings.Contains(lowerPrompt, "cluster-inspection") ||
		strings.Contains(sched.Prompt, "集群巡检") ||
		strings.Contains(sched.Prompt, "五域")
}

// ----- 归一化快照数据结构（统一兼容内存结构体与 JSON Map） -----

type dashClusterDomain struct {
	Available    bool           `json:"available"`
	Error        string         `json:"error"`
	K8sConnected bool           `json:"k8s_connected"`
	K8sError     string         `json:"k8s_error"`
	K8sVersion   string         `json:"k8s_version"`
	Resources    map[string]int `json:"resources"`
	Nodes        struct {
		Total         int `json:"total"`
		Ready         int `json:"ready"`
		NotReady      int `json:"not_ready"`
		Unschedulable int `json:"unschedulable"`
		PressureNodes int `json:"pressure_nodes"`
		AbnormalNodes []struct {
			Name          string   `json:"name"`
			Ready         bool     `json:"ready"`
			Unschedulable bool     `json:"unschedulable"`
			Pressures     []string `json:"pressures"`
		} `json:"abnormal_nodes"`
	} `json:"nodes"`
	NodeMetricsTop []NodeMetric `json:"node_metrics_top"`
	VMNodeUsageTop []NodeUsage  `json:"vm_node_usage_top"`
	DiskUsage      struct {
		TotalHosts    int `json:"total_hosts"`
		HighDiskHosts int `json:"high_disk_hosts"`
		TopHosts      []struct {
			IP        string  `json:"ip"`
			MaxPct    float64 `json:"max_pct"`
			TopMount  string  `json:"top_mount"`
			PartCount int     `json:"part_count"`
		} `json:"top_hosts"`
	} `json:"disk_usage"`
}

type dashWorkloadsDomain struct {
	Available    bool   `json:"available"`
	Error        string `json:"error"`
	K8sConnected bool   `json:"k8s_connected"`
	Pods         struct {
		Total            int `json:"total"`
		Running          int `json:"running"`
		Succeeded        int `json:"succeeded"`
		Pending          int `json:"pending"`
		Failed           int `json:"failed"`
		UnhealthyCount   int `json:"unhealthy_count"`
		HighRestartCount int `json:"high_restart_count"`
		UnhealthySample  []struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
			Phase     string `json:"phase"`
			Ready     string `json:"ready"`
			Restarts  int    `json:"restarts"`
			Reason    string `json:"reason"`
		} `json:"unhealthy_sample"`
	} `json:"pods"`
	Deployments struct {
		Total         int `json:"total"`
		DegradedCount int `json:"degraded_count"`
		Degraded      []struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
			Desired   int    `json:"desired"`
			Available int    `json:"available"`
			Ready     int    `json:"ready"`
		} `json:"degraded"`
	} `json:"deployments"`
	WarningEvents struct {
		Count int `json:"count"`
		Items []struct {
			Namespace string `json:"namespace"`
			Object    string `json:"object"`
			Reason    string `json:"reason"`
			Count     int    `json:"count"`
			Message   string `json:"message"`
			LastTS    string `json:"last_ts"`
		} `json:"items"`
	} `json:"warning_events"`
	OOM struct {
		TotalDumps      int  `json:"total_dumps"`
		AutoDumpEnabled bool `json:"auto_dump_enabled"`
		AutoDumpRunning bool `json:"auto_dump_running"`
		OOMFound        int  `json:"oom_found"`
		Triggered       int  `json:"triggered"`
		RecentDumps     []struct {
			ID         string `json:"id"`
			Namespace  string `json:"namespace"`
			Pod        string `json:"pod"`
			Service    string `json:"service"`
			DumpType   string `json:"dump_type"`
			Status     string `json:"status"`
			OccurredAt string `json:"occurred_at"`
		} `json:"recent_dumps"`
	} `json:"oom"`
}

type dashAlertsDomain struct {
	Available bool   `json:"available"`
	Error     string `json:"error"`
	Total     int    `json:"total"`
	Firing    int    `json:"firing"`
	Silenced  int    `json:"silenced"`
	Inhibited int    `json:"inhibited"`
	Critical  int    `json:"critical"`
	Warning   int    `json:"warning"`
	Info      int    `json:"info"`
	Items     []struct {
		Alertname string `json:"alertname"`
		Severity  string `json:"severity"`
		Namespace string `json:"namespace"`
		Instance  string `json:"instance"`
		StartsAt  string `json:"starts_at"`
		Summary   string `json:"summary"`
	} `json:"items"`
}

type dashSLASection struct {
	Available bool   `json:"available"`
	Error     string `json:"error"`
	Overview  struct {
		TotalRequests            int64   `json:"total_requests"`
		AvailabilityPct          float64 `json:"availability_pct"`
		ErrorRatePct             float64 `json:"error_rate_pct"`
		Err5xxRatePct            float64 `json:"err_5xx_rate_pct"`
		Err4xxRatePct            float64 `json:"err_4xx_rate_pct"`
		Server5xxAvailabilityPct float64 `json:"server_5xx_availability_pct"`
		Has5xxMetrics            bool    `json:"has_5xx_metrics"`
		P95Ms                    float64 `json:"p95_ms"`
		P99Ms                    float64 `json:"p99_ms"`
		ErrorBudgetRemainPct     float64 `json:"error_budget_remain_pct"`
		BurnRate                 float64 `json:"burn_rate"`
	} `json:"overview"`
	StatusBreakdown InspectionSLAStatusBreakdown `json:"status_breakdown"`
	AlertPolicy     struct {
		Known              bool `json:"known"`
		RuleSchemaVersion  int  `json:"rule_schema_version"`
		AlertEnabled       bool `json:"alert_enabled"`
		Client4xxEnabled   bool `json:"client_4xx_enabled"`
		Client4xxIgnore404 bool `json:"client_4xx_ignore_404"`
		IgnoredPathsCount  int  `json:"ignored_paths_count"`
	} `json:"alert_policy"`
	V2AlertEval struct {
		Available      bool   `json:"available"`
		EvaluatedAt    string `json:"evaluated_at"`
		TotalTriggered int    `json:"total_triggered"`
		Rules          []struct {
			RuleID    string `json:"rule_id"`
			Enabled   bool   `json:"enabled"`
			Triggered int    `json:"triggered"`
		} `json:"rules"`
	} `json:"v2_alert_eval"`
	TopSlowPaths []struct {
		Path         string  `json:"path"`
		Count        int64   `json:"count"`
		P95Ms        float64 `json:"p95_ms"`
		ErrorRatePct float64 `json:"error_rate_pct"`
	} `json:"top_slow_paths"`
	Top5xxPaths   []InspectionSLA5xxPath `json:"top_5xx_paths"`
	TopErrorPaths []struct {
		Path           string  `json:"path"`
		Count          int64   `json:"count"`
		ErrorCount     int64   `json:"error_count"`
		ErrorRatePct   float64 `json:"error_rate_pct"`
		Err5xxCount    uint64  `json:"err_5xx_count"`
		Err404Count    uint64  `json:"err_404_count"`
		Err499Count    uint64  `json:"err_499_count"`
		DominantStatus int     `json:"dominant_status"`
	} `json:"top_error_paths"`
	DomainCount int `json:"domain_count"`
}

type dashSLAAPMDomain struct {
	Available bool           `json:"available"`
	Error     string         `json:"error"`
	SLA       dashSLASection `json:"sla"`
	APM       struct {
		Available       bool              `json:"available"`
		Error           string            `json:"error"`
		MetricsReady    bool              `json:"metrics_ready"`
		ClickhouseReady bool              `json:"clickhouse_ready"`
		Summary         CorootAppsSummary `json:"summary"`
		AbnormalApps    []struct {
			Namespace    string `json:"namespace"`
			Name         string `json:"name"`
			Kind         string `json:"kind"`
			Status       string `json:"status"`
			HasLogErrors bool   `json:"has_log_errors"`
			Latency      string `json:"latency"`
			Errors       string `json:"errors"`
		} `json:"abnormal_apps"`
	} `json:"apm"`
}

type dashBackupHostsDomain struct {
	Available bool   `json:"available"`
	Error     string `json:"error"`
	Backup    struct {
		Available          bool     `json:"available"`
		Error              string   `json:"error"`
		TotalSchedules     int      `json:"total_schedules"`
		PausedSchedules    int      `json:"paused_schedules"`
		TotalBackups       int      `json:"total_backups"`
		FailedRecent24h    int      `json:"failed_recent_24h"`
		LastSuccessAt      string   `json:"last_success_at"`
		UnhealthyLocations []string `json:"unhealthy_locations"`
		FailedRecentItems  []struct {
			Name      string `json:"name"`
			Schedule  string `json:"schedule"`
			Phase     string `json:"phase"`
			Errors    int    `json:"errors"`
			CreatedAt string `json:"created_at"`
		} `json:"failed_recent_items"`
	} `json:"backup"`
	Hosts struct {
		Available     bool   `json:"available"`
		Error         string `json:"error"`
		Total         int    `json:"total"`
		Online        int    `json:"online"`
		Offline       int    `json:"offline"`
		AuthFailed    int    `json:"auth_failed"`
		Unknown       int    `json:"unknown"`
		AbnormalHosts []struct {
			ID      string  `json:"id"`
			Name    string  `json:"name"`
			IP      string  `json:"ip"`
			Group   string  `json:"group"`
			Status  string  `json:"status"`
			CPUPct  float64 `json:"cpu_pct"`
			MemPct  float64 `json:"mem_pct"`
			DiskPct float64 `json:"disk_pct"`
			Error   string  `json:"error"`
		} `json:"abnormal_hosts"`
	} `json:"hosts"`
}

type dashDomainCard struct {
	ID       string
	TabID    string
	Title    string
	Status   string // ok | warning | error | unknown
	Badge    string
	KPI      string
	Subtext  string
	Pct      float64
	HasPct   bool
	BadCount int
}

type dashScoreDeduction struct {
	Domain string
	Points int
	Weight int
	Reason string
}

type inspectionDashboardModel struct {
	Window         string
	AvailableCount int
	HasScore       bool
	Score          int
	DerivedHealth  string
	Deductions     []dashScoreDeduction
	Cluster        dashClusterDomain
	Workloads      dashWorkloadsDomain
	Alerts         dashAlertsDomain
	SLAAPM         dashSLAAPMDomain
	BackupHosts    dashBackupHostsDomain
	Cards          []dashDomainCard
	TotalAbnormals int
}

func decodeDomainInto(domains map[string]map[string]any, key string, dst any) {
	raw, ok := domains[key]
	if !ok || raw == nil {
		return
	}
	if b, err := json.Marshal(raw); err == nil {
		_ = json.Unmarshal(b, dst)
	}
}

func buildInspectionDashboardModel(snap *inspectionSnapshotResponse) *inspectionDashboardModel {
	if snap == nil {
		return nil
	}
	m := &inspectionDashboardModel{
		Window: firstNonEmptyTrimmed(snap.Window, defaultInspectionWindow),
	}
	decodeDomainInto(snap.Domains, InspectionDomainCluster, &m.Cluster)
	decodeDomainInto(snap.Domains, InspectionDomainWorkloads, &m.Workloads)
	decodeDomainInto(snap.Domains, InspectionDomainAlerts, &m.Alerts)
	decodeDomainInto(snap.Domains, InspectionDomainSLAAPM, &m.SLAAPM)
	decodeDomainInto(snap.Domains, InspectionDomainBackupHosts, &m.BackupHosts)

	for _, ok := range []bool{m.Cluster.Available, m.Workloads.Available, m.Alerts.Available, m.SLAAPM.Available, m.BackupHosts.Available} {
		if ok {
			m.AvailableCount++
		}
	}
	m.Score, m.HasScore, m.DerivedHealth, m.Deductions = computeInspectionHealthScore(m)
	m.Cards = buildDashDomainCards(m)
	for _, c := range m.Cards {
		m.TotalAbnormals += c.BadCount
	}
	return m
}

func deriveScheduleHealthFromSnapshot(snap *inspectionSnapshotResponse) string {
	m := buildInspectionDashboardModel(snap)
	if m == nil {
		return ""
	}
	return m.DerivedHealth
}

const (
	scoreWeightCluster     = 20
	scoreWeightWorkloads   = 20
	scoreWeightAlerts      = 15
	scoreWeightSLAAPM      = 20
	scoreWeightBackupHosts = 10
)

// computeInspectionHealthScore 按五域分权（20/20/15/20/10=85）计算健康评分、健康等级与各域封顶扣分明细；
// 得分按可用域权重之和归一化到 0-100。
func computeInspectionHealthScore(m *inspectionDashboardModel) (score int, hasScore bool, level string, deductions []dashScoreDeduction) {
	if m == nil || m.AvailableCount == 0 {
		return 0, false, ScheduleHealthUnknown, nil
	}
	availWeight, totalDeduct := 0, 0
	hasCritical := false
	hasWarning := m.AvailableCount < len(allInspectionDomains)

	addDomain := func(domain string, weight, rawDeduct int, reasons []string) {
		availWeight += weight
		if rawDeduct <= 0 {
			return
		}
		capped := minInt(weight, rawDeduct)
		totalDeduct += capped
		deductions = append(deductions, dashScoreDeduction{
			Domain: domain, Points: capped, Weight: weight, Reason: strings.Join(reasons, "；"),
		})
	}

	if m.Cluster.Available {
		deduct, reasons := 0, make([]string, 0, 4)
		if !m.Cluster.K8sConnected {
			deduct += 20
			hasCritical = true
			reasons = append(reasons, "K8s 集群未连通")
		}
		if m.Cluster.Nodes.NotReady > 0 {
			ratioPen := 0
			if m.Cluster.Nodes.Total > 0 {
				ratioPen = int(math.Ceil(float64(m.Cluster.Nodes.NotReady) * 20.0 / float64(m.Cluster.Nodes.Total)))
			}
			deduct += minInt(16, maxInt(ratioPen, m.Cluster.Nodes.NotReady*6))
			hasCritical = true
			reasons = append(reasons, fmt.Sprintf("NotReady 节点 %d", m.Cluster.Nodes.NotReady))
		}
		if m.Cluster.Nodes.PressureNodes > 0 {
			deduct += minInt(8, m.Cluster.Nodes.PressureNodes*3)
			hasWarning = true
			reasons = append(reasons, fmt.Sprintf("压力节点 %d", m.Cluster.Nodes.PressureNodes))
		}
		if m.Cluster.DiskUsage.HighDiskHosts > 0 {
			deduct += minInt(6, m.Cluster.DiskUsage.HighDiskHosts*2)
			hasWarning = true
			reasons = append(reasons, fmt.Sprintf("高磁盘主机 %d", m.Cluster.DiskUsage.HighDiskHosts))
		}
		if maxPct := peakClusterNodeUsagePct(m); maxPct >= 92 {
			deduct += 4
			hasWarning = true
			reasons = append(reasons, fmt.Sprintf("节点资源峰值 %.0f%% (>=92%%)", maxPct))
		} else if maxPct >= 85 {
			deduct += 2
			hasWarning = true
			reasons = append(reasons, fmt.Sprintf("节点资源峰值 %.0f%% (>=85%%)", maxPct))
		}
		addDomain("基础设施", scoreWeightCluster, deduct, reasons)
	}

	if m.Workloads.Available {
		deduct, reasons := 0, make([]string, 0, 4)
		p := m.Workloads.Pods
		if dc := m.Workloads.Deployments.DegradedCount; dc > 0 {
			deduct += minInt(12, dc*3)
			hasWarning = true
			if dc >= 3 {
				hasCritical = true
			}
			reasons = append(reasons, fmt.Sprintf("降级 Deploy %d", dc))
		}
		if p.UnhealthyCount > 0 {
			ratioPen := 0
			if p.Total > 0 {
				ratioPen = int(math.Ceil(float64(p.UnhealthyCount) * 16.0 / float64(p.Total)))
			}
			deduct += minInt(12, maxInt(ratioPen, p.UnhealthyCount*2))
			hasWarning = true
			reasons = append(reasons, fmt.Sprintf("异常 Pod %d", p.UnhealthyCount))
		}
		if p.Failed > 0 {
			deduct += minInt(4, p.Failed)
			hasWarning = true
			if p.Failed >= 3 {
				hasCritical = true
			}
			reasons = append(reasons, fmt.Sprintf("Failed Pod %d", p.Failed))
		}
		if p.HighRestartCount > 0 {
			deduct += minInt(3, (p.HighRestartCount+4)/5)
			hasWarning = true
			reasons = append(reasons, fmt.Sprintf("高重启已就绪 Pod %d", p.HighRestartCount))
		}
		addDomain("工作负载", scoreWeightWorkloads, deduct, reasons)
	}

	if m.Alerts.Available {
		deduct, reasons := 0, make([]string, 0, 2)
		if m.Alerts.Critical > 0 {
			deduct += minInt(12, m.Alerts.Critical*5)
			hasCritical = true
			reasons = append(reasons, fmt.Sprintf("Critical 告警 %d", m.Alerts.Critical))
		}
		if m.Alerts.Warning > 0 {
			deduct += minInt(6, m.Alerts.Warning*2)
			hasWarning = true
			reasons = append(reasons, fmt.Sprintf("Warning 告警 %d", m.Alerts.Warning))
		}
		addDomain("活跃告警", scoreWeightAlerts, deduct, reasons)
	}

	if m.SLAAPM.Available {
		deduct, reasons := 0, make([]string, 0, 3)
		if m.SLAAPM.SLA.Available && m.SLAAPM.SLA.Overview.TotalRequests > 0 {
			slaPen, slaCrit, slaWarn, slaReasons := scoreInspectionSLASection(m.SLAAPM.SLA)
			deduct += slaPen
			if slaCrit {
				hasCritical = true
			}
			if slaWarn {
				hasWarning = true
			}
			reasons = append(reasons, slaReasons...)
		}
		if m.SLAAPM.APM.Available {
			if c := m.SLAAPM.APM.Summary.Critical; c > 0 {
				deduct += minInt(8, 3+c)
				hasCritical = true
				reasons = append(reasons, fmt.Sprintf("APM 严重应用 %d", c))
			} else if w := m.SLAAPM.APM.Summary.Warning; w > 0 {
				deduct += minInt(4, w)
				hasWarning = true
				reasons = append(reasons, fmt.Sprintf("APM 警告应用 %d", w))
			}
		}
		addDomain("网关 SLA & APM", scoreWeightSLAAPM, deduct, reasons)
	}

	if m.BackupHosts.Available {
		deduct, reasons := 0, make([]string, 0, 3)
		if m.BackupHosts.Backup.Available && m.BackupHosts.Backup.FailedRecent24h > 0 {
			deduct += minInt(6, m.BackupHosts.Backup.FailedRecent24h*3)
			hasCritical = true
			reasons = append(reasons, fmt.Sprintf("24h 失败备份 %d", m.BackupHosts.Backup.FailedRecent24h))
		}
		if m.BackupHosts.Backup.Available && len(m.BackupHosts.Backup.UnhealthyLocations) > 0 {
			deduct += minInt(3, len(m.BackupHosts.Backup.UnhealthyLocations)*2)
			hasWarning = true
			reasons = append(reasons, fmt.Sprintf("异常存储位置 %d", len(m.BackupHosts.Backup.UnhealthyLocations)))
		}
		downHosts := m.BackupHosts.Hosts.Offline + m.BackupHosts.Hosts.AuthFailed
		if m.BackupHosts.Hosts.Available && downHosts > 0 {
			deduct += minInt(6, downHosts*2)
			hasWarning = true
			reasons = append(reasons, fmt.Sprintf("异常主机 %d", downHosts))
		}
		addDomain("备份与主机", scoreWeightBackupHosts, deduct, reasons)
	}

	if availWeight == 0 {
		return 0, false, ScheduleHealthUnknown, nil
	}
	earned := maxInt(0, availWeight-totalDeduct)
	score = int(math.Round(float64(earned) * 100.0 / float64(availWeight)))
	if score < 0 {
		score = 0
	} else if score > 100 {
		score = 100
	}
	sort.SliceStable(deductions, func(i, j int) bool {
		if deductions[i].Points != deductions[j].Points {
			return deductions[i].Points > deductions[j].Points
		}
		return deductions[i].Domain < deductions[j].Domain
	})
	switch {
	case hasCritical || score < 60:
		level = ScheduleHealthCritical
	case hasWarning || score < 85:
		level = ScheduleHealthWarning
	default:
		level = ScheduleHealthHealthy
	}
	return score, true, level, deductions
}

func peakClusterNodeUsagePct(m *inspectionDashboardModel) float64 {
	peak := 0.0
	for _, n := range m.Cluster.NodeMetricsTop {
		if v := float64(maxInt(n.CPUPercent, n.MemPercent)); v > peak {
			peak = v
		}
	}
	if peak == 0 {
		for _, vm := range m.Cluster.VMNodeUsageTop {
			if v := math.Max(vm.CPUPercent, vm.MemPercent); v > peak {
				peak = v
			}
		}
	}
	return peak
}

func renderHeroScoreBreakdownHTML(m *inspectionDashboardModel) string {
	if m == nil || !m.HasScore || len(m.Deductions) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<div class="hero-score-breakdown tabular-nums"><span class="hero-score-breakdown-label">扣分构成</span>`)
	for _, d := range m.Deductions {
		tip := fmt.Sprintf("%s（权重 %d 分）：%s", d.Domain, d.Weight, d.Reason)
		fmt.Fprintf(&b, `<span class="hero-score-chip" title="%s">%s -%d/%d</span>`,
			html.EscapeString(tip), html.EscapeString(d.Domain), d.Points, d.Weight)
	}
	// 域权重之和不足 100，扣分项之和与总分差值不直接相等，须始终注明归一化口径。
	fmt.Fprintf(&b, `<span class="hero-score-note">已按 %d/%d 域权重归一化</span>`, m.AvailableCount, len(allInspectionDomains))
	b.WriteString(`</div>`)
	return b.String()
}

func buildDashDomainCards(m *inspectionDashboardModel) []dashDomainCard {
	cards := make([]dashDomainCard, 0, 5)

	// 1. 集群基础设施
	c1 := dashDomainCard{ID: InspectionDomainCluster, TabID: "cluster", Title: "集群基础设施", Status: "unknown", Badge: "未接入", KPI: "—", Subtext: firstNonEmptyTrimmed(m.Cluster.K8sError, m.Cluster.Error, "数据源不可用")}
	if m.Cluster.Available {
		n := m.Cluster.Nodes
		bad := n.NotReady + n.PressureNodes + m.Cluster.DiskUsage.HighDiskHosts
		c1.BadCount = bad
		c1.KPI = fmt.Sprintf("%d / %d Ready", n.Ready, n.Total)
		c1.Subtext = fmt.Sprintf("压力节点 %d · 高磁盘主机 %d", n.PressureNodes, m.Cluster.DiskUsage.HighDiskHosts)
		if n.Total > 0 {
			c1.Pct = float64(n.Ready) * 100.0 / float64(n.Total)
			c1.HasPct = true
		}
		switch {
		case !m.Cluster.K8sConnected || n.NotReady > 0:
			c1.Status, c1.Badge = "error", "异常"
		case bad > 0:
			c1.Status, c1.Badge = "warning", "关注"
		default:
			c1.Status, c1.Badge = "ok", "正常"
		}
	}
	cards = append(cards, c1)

	// 2. 工作负载
	c2 := dashDomainCard{ID: InspectionDomainWorkloads, TabID: "workloads", Title: "工作负载", Status: "unknown", Badge: "未接入", KPI: "—", Subtext: firstNonEmptyTrimmed(m.Workloads.Error, "数据源不可用")}
	if m.Workloads.Available {
		p := m.Workloads.Pods
		bad := p.UnhealthyCount + p.HighRestartCount + m.Workloads.Deployments.DegradedCount
		c2.BadCount = bad
		c2.KPI = fmt.Sprintf("%d / %d 正常", p.Running+p.Succeeded, p.Total)
		if p.HighRestartCount > 0 {
			c2.Subtext = fmt.Sprintf("异常 Pod %d · 高重启 %d · 降级 Deploy %d · OOM %d", p.UnhealthyCount, p.HighRestartCount, m.Workloads.Deployments.DegradedCount, m.Workloads.OOM.TotalDumps)
		} else {
			c2.Subtext = fmt.Sprintf("异常 Pod %d · 降级 Deploy %d · OOM %d", p.UnhealthyCount, m.Workloads.Deployments.DegradedCount, m.Workloads.OOM.TotalDumps)
		}
		if p.Total > 0 {
			c2.Pct = math.Max(0, float64(p.Total-p.UnhealthyCount)*100.0/float64(p.Total))
			c2.HasPct = true
		}
		switch {
		case p.Failed > 0 || m.Workloads.Deployments.DegradedCount > 0:
			c2.Status, c2.Badge = "warning", "关注"
			if m.Workloads.Deployments.DegradedCount >= 3 || p.Failed >= 3 {
				c2.Status, c2.Badge = "error", "异常"
			}
		case p.UnhealthyCount > 0 || p.HighRestartCount > 0:
			c2.Status, c2.Badge = "warning", "关注"
		default:
			c2.Status, c2.Badge = "ok", "正常"
		}
	}
	cards = append(cards, c2)

	// 3. 活跃告警
	c3 := dashDomainCard{ID: InspectionDomainAlerts, TabID: "alerts", Title: "活跃告警", Status: "unknown", Badge: "未接入", KPI: "—", Subtext: firstNonEmptyTrimmed(m.Alerts.Error, "数据源不可用")}
	if m.Alerts.Available {
		c3.BadCount = m.Alerts.Firing
		c3.KPI = fmt.Sprintf("%d 条 Firing", m.Alerts.Firing)
		c3.Subtext = fmt.Sprintf("Critical %d · Warning %d · 静默 %d", m.Alerts.Critical, m.Alerts.Warning, m.Alerts.Silenced)
		switch {
		case m.Alerts.Critical > 0:
			c3.Status, c3.Badge = "error", "严重"
		case m.Alerts.Firing > 0:
			c3.Status, c3.Badge = "warning", "告警"
		default:
			c3.Status, c3.Badge = "ok", "零告警"
		}
	}
	cards = append(cards, c3)

	// 4. 网关 SLA & APM
	c4 := dashDomainCard{ID: InspectionDomainSLAAPM, TabID: "sla_apm", Title: "网关 SLA & APM", Status: "unknown", Badge: "未接入", KPI: "—", Subtext: "ClickHouse / APM 未接入"}
	if m.SLAAPM.Available {
		sla := m.SLAAPM.SLA
		apm := m.SLAAPM.APM
		if sla.Available && sla.Overview.TotalRequests > 0 && sla.Overview.Has5xxMetrics {
			av5xx := effectiveSLA5xxAvailPct(sla)
			c4.BadCount = len(sla.Top5xxPaths) + apm.Summary.Critical + apm.Summary.Warning
			c4.KPI = fmt.Sprintf("%.2f%% 5xx 可用", av5xx)
			c4.Pct, c4.HasPct = av5xx, true
			if sla.StatusBreakdown.Available {
				biz4xxPct, noisePct := effectiveSLAClientRates(sla)
				if slaIgnore404(sla) {
					c4.Subtext = fmt.Sprintf("P95 %.0fms · 5xx %.3f%% · 404/499 %.2f%%", sla.Overview.P95Ms, sla.Overview.Err5xxRatePct, noisePct)
				} else {
					c4.Subtext = fmt.Sprintf("P95 %.0fms · 5xx %.3f%% · 4xx %.2f%% · 499 %.2f%%", sla.Overview.P95Ms, sla.Overview.Err5xxRatePct, biz4xxPct, noisePct)
				}
			} else {
				c4.Subtext = fmt.Sprintf("P95 %.0fms · 5xx %.3f%% · 4xx %.2f%%", sla.Overview.P95Ms, sla.Overview.Err5xxRatePct, sla.Overview.Err4xxRatePct)
			}
			slaPen, slaCrit, slaWarn, _ := scoreInspectionSLASection(sla)
			switch {
			case slaCrit || av5xx < 99.0 || apm.Summary.Critical > 0:
				c4.Status, c4.Badge = "error", "异常"
			case slaWarn || slaPen > 0 || av5xx < 99.9 || apm.Summary.Warning > 0:
				c4.Status, c4.Badge = "warning", "关注"
			default:
				c4.Status, c4.Badge = "ok", "正常"
			}
		} else {
			c4.BadCount = len(sla.TopErrorPaths) + apm.Summary.Critical + apm.Summary.Warning
			if sla.Available && sla.Overview.TotalRequests > 0 {
				c4.KPI = fmt.Sprintf("%.2f%% 可用", sla.Overview.AvailabilityPct)
				c4.Pct, c4.HasPct = sla.Overview.AvailabilityPct, true
				c4.Subtext = fmt.Sprintf("P95 %.0fms · 错误率 %.2f%% · 预算余 %.1f%%", sla.Overview.P95Ms, sla.Overview.ErrorRatePct, sla.Overview.ErrorBudgetRemainPct)
			} else if apm.Available {
				c4.KPI = fmt.Sprintf("%d / %d 应用正常", apm.Summary.OK, apm.Summary.Total)
				c4.Subtext = fmt.Sprintf("Critical %d · Warning %d · 日志错 %d", apm.Summary.Critical, apm.Summary.Warning, apm.Summary.LogErrors)
			} else {
				c4.KPI = "无流量样本"
				c4.Subtext = firstNonEmptyTrimmed(sla.Error, apm.Error, "观测窗内暂无请求")
			}
			switch {
			case (sla.Available && sla.Overview.TotalRequests > 0 && sla.Overview.AvailabilityPct < 99.0) || apm.Summary.Critical > 0:
				c4.Status, c4.Badge = "error", "异常"
			case (sla.Available && sla.Overview.TotalRequests > 0 && sla.Overview.AvailabilityPct < 99.9) || apm.Summary.Warning > 0:
				c4.Status, c4.Badge = "warning", "关注"
			default:
				c4.Status, c4.Badge = "ok", "正常"
			}
		}
	}
	cards = append(cards, c4)

	// 5. 备份与纳管主机
	c5 := dashDomainCard{ID: InspectionDomainBackupHosts, TabID: "backup_hosts", Title: "备份与纳管主机", Status: "unknown", Badge: "未接入", KPI: "—", Subtext: "Velero / 主机资产未接入"}
	if m.BackupHosts.Available {
		bk := m.BackupHosts.Backup
		hs := m.BackupHosts.Hosts
		bad := bk.FailedRecent24h + len(bk.UnhealthyLocations) + hs.Offline + hs.AuthFailed
		c5.BadCount = bad
		if hs.Available {
			c5.KPI = fmt.Sprintf("%d / %d 主机在线", hs.Online, hs.Total)
			if hs.Total > 0 {
				c5.Pct = float64(hs.Online) * 100.0 / float64(hs.Total)
				c5.HasPct = true
			}
		} else if bk.Available {
			c5.KPI = fmt.Sprintf("24h 失败 %d", bk.FailedRecent24h)
		}
		if bk.Available {
			c5.Subtext = fmt.Sprintf("24h 失败备份 %d · 计划 %d · 主机离线 %d", bk.FailedRecent24h, bk.TotalSchedules, hs.Offline+hs.AuthFailed)
		} else {
			c5.Subtext = fmt.Sprintf("离线 %d · 认证失败 %d · Velero 未启用", hs.Offline, hs.AuthFailed)
		}
		switch {
		case bk.FailedRecent24h > 0 || hs.Offline > 0 || hs.AuthFailed > 0:
			c5.Status, c5.Badge = "warning", "关注"
			if bk.FailedRecent24h > 0 {
				c5.Status, c5.Badge = "error", "异常"
			}
		case len(bk.UnhealthyLocations) > 0:
			c5.Status, c5.Badge = "warning", "关注"
		default:
			c5.Status, c5.Badge = "ok", "正常"
		}
	}
	cards = append(cards, c5)

	return cards
}

func inspectionDashboardTOCItems() []htmlTocItem {
	return []htmlTocItem{
		{ID: "sec-overview", Level: 2, Text: "报告总览与健康评分"},
		{ID: "sec-domains", Level: 2, Text: "五域健康态势矩阵"},
		{ID: "sec-charts", Level: 2, Text: "核心指标可视化图表"},
		{ID: "sec-workspace", Level: 2, Text: "五域分区明细工作台"},
		{ID: "sec-ai-diagnosis", Level: 2, Text: "AI 诊断与处置建议"},
	}
}

func dashToneMeta(status string) (glyph, badgeCls, fillCls string) {
	switch status {
	case "ok":
		return "●", "badge-healthy", "tone-bg-ok"
	case "warning":
		return "▲", "badge-warning", "tone-bg-warning"
	case "error":
		return "◆", "badge-critical", "tone-bg-error"
	default:
		return "◌", "badge-unknown", "tone-bg-neutral"
	}
}

func renderInspectionDashboardHTML(m *inspectionDashboardModel) string {
	if m == nil {
		return ""
	}
	var out strings.Builder

	// 一区：五域健康矩阵
	out.WriteString(`<section id="sec-domains" class="dash-section" aria-label="五域健康态势矩阵">`)
	out.WriteString(`<div class="dash-section-head"><h2 class="dash-section-title">五域健康态势矩阵</h2><span class="dash-section-note">点击任意领域卡片可直接定位到下方对应明细页签</span></div>`)
	out.WriteString(`<div class="dash-domain-grid">`)
	for _, card := range m.Cards {
		glyph, badgeCls, fillCls := dashToneMeta(card.Status)
		fmt.Fprintf(&out, `<button type="button" class="dash-domain-card" data-dash-jump="%s" title="点击跳转至%s明细">`,
			html.EscapeString(card.TabID), html.EscapeString(card.Title))
		fmt.Fprintf(&out, `<div class="dash-domain-top"><span class="dash-domain-name">%s</span><span class="dash-domain-badge %s"><span class="status-mark" aria-hidden="true">%s</span><span>%s</span></span></div>`,
			html.EscapeString(card.Title), badgeCls, glyph, html.EscapeString(card.Badge))
		fmt.Fprintf(&out, `<div class="dash-domain-kpi tabular-nums">%s</div>`, html.EscapeString(card.KPI))
		if card.HasPct {
			fmt.Fprintf(&out, `<div class="dash-mini-track"><div class="dash-mini-fill %s" style="width:%.1f%%"></div></div>`, fillCls, math.Max(0, math.Min(100, card.Pct)))
		}
		fmt.Fprintf(&out, `<div class="dash-domain-sub tabular-nums" title="%s">%s</div></button>`,
			html.EscapeString(card.Subtext), html.EscapeString(card.Subtext))
	}
	out.WriteString(`</div></section>`)

	// 二区：核心可视化图表（2x2）
	out.WriteString(`<section id="sec-charts" class="dash-section" aria-label="核心指标可视化图表">`)
	out.WriteString(`<div class="dash-section-head"><h2 class="dash-section-title">核心指标可视化图表</h2><span class="dash-section-note">基于五域实时快照确定性绘制（观测窗 ` + html.EscapeString(m.Window) + `）</span></div>`)
	out.WriteString(`<div class="dash-charts-grid">`)
	out.WriteString(renderInfraBarChartCard(m))
	out.WriteString(renderWorkloadsDonutCard(m))
	out.WriteString(renderAlertsChartCard(m))
	out.WriteString(renderSLAAPMChartCard(m))
	out.WriteString(`</div></section>`)

	// 三区：六页签分区明细工作台
	out.WriteString(renderWorkspaceTabsSection(m))
	return out.String()
}
