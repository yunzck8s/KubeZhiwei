package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func buildTestFullInspectionSnapshot() *inspectionSnapshotResponse {
	return &inspectionSnapshotResponse{
		Cluster:     "TST-1",
		Window:      "24h",
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Domains: map[string]map[string]any{
			InspectionDomainCluster: {
				"available":     true,
				"k8s_connected": true,
				"k8s_version":   "v1.31.2",
				"nodes": map[string]any{
					"total": 6, "ready": 5, "not_ready": 1, "unschedulable": 0, "pressure_nodes": 1,
					"abnormal_nodes": []map[string]any{
						{"name": "worker-03", "ready": false, "unschedulable": false, "pressures": []string{"DiskPressure"}},
					},
				},
				"node_metrics_top": []NodeMetric{
					{Name: "worker-01", CPUPercent: 88, MemPercent: 76},
					{Name: "worker-02", CPUPercent: 52, MemPercent: 64},
				},
				"disk_usage": map[string]any{
					"total_hosts": 6, "high_disk_hosts": 1,
					"top_hosts": []map[string]any{
						{"ip": "10.0.8.153", "max_pct": 86.5, "top_mount": "/var/lib/containerd", "part_count": 3},
					},
				},
			},
			InspectionDomainWorkloads: {
				"available":     true,
				"k8s_connected": true,
				"pods": map[string]any{
					"total": 120, "running": 112, "succeeded": 4, "pending": 2, "failed": 2, "unhealthy_count": 4,
					"unhealthy_sample": []map[string]any{
						{"namespace": "prod", "name": "order-svc-0", "phase": "Running", "ready": "0/1", "restarts": 7, "reason": "CrashLoopBackOff"},
					},
				},
				"deployments": map[string]any{
					"total": 24, "degraded_count": 1,
					"degraded": []map[string]any{{"namespace": "prod", "name": "order-svc", "desired": 2, "available": 1, "ready": 1}},
				},
				"warning_events": map[string]any{
					"count": 3,
					"items": []map[string]any{
						{"namespace": "prod", "object": "Pod/order-svc-0", "reason": "BackOff", "count": 12, "message": "Back-off restarting failed container"},
					},
				},
				"oom": map[string]any{"total_dumps": 1},
			},
			InspectionDomainAlerts: {
				"available": true, "total": 3, "firing": 2, "silenced": 1, "inhibited": 0, "critical": 1, "warning": 1, "info": 0,
				"items": []map[string]any{
					{"alertname": "KubePodCrashLooping", "severity": "critical", "namespace": "prod", "instance": "order-svc-0", "summary": "Pod 重启过频"},
				},
			},
			InspectionDomainSLAAPM: {
				"available": true,
				"sla": map[string]any{
					"available": true,
					"overview": map[string]any{
						"total_requests": 182400, "availability_pct": 99.82, "error_rate_pct": 0.18,
						"p95_ms": 420.5, "p99_ms": 980.0, "error_budget_remain_pct": 64.2, "burn_rate": 1.25,
					},
					"top_slow_paths": []map[string]any{
						{"path": "/mainApi/app-business-ism/ISM0713/list", "count": 2167, "p95_ms": 1840.0, "error_rate_pct": 0.62},
					},
				},
				"apm": map[string]any{
					"available": true,
					"summary":   CorootAppsSummary{Total: 14, OK: 12, Warning: 1, Critical: 1, LogErrors: 2},
				},
			},
			InspectionDomainBackupHosts: {
				"available": true,
				"backup": map[string]any{
					"available": true, "total_schedules": 2, "paused_schedules": 0, "failed_recent_24h": 0, "last_success_at": "2026-11-30T03:00:00Z",
				},
				"hosts": map[string]any{
					"available": true, "total": 6, "online": 5, "offline": 1, "auth_failed": 0,
					"abnormal_hosts": []map[string]any{
						{"id": "h-3", "name": "worker-03", "ip": "10.0.8.153", "status": "offline", "error": "ssh timeout"},
					},
				},
			},
		},
	}
}

func TestInspectionDashboard_HealthScoringZeroAndFullDomains(t *testing.T) {
	emptySnap := &inspectionSnapshotResponse{
		Window: "24h",
		Domains: map[string]map[string]any{
			InspectionDomainCluster:     {"available": false, "error": "no mcp"},
			InspectionDomainWorkloads:   {"available": false},
			InspectionDomainAlerts:      {"available": false},
			InspectionDomainSLAAPM:      {"available": false},
			InspectionDomainBackupHosts: {"available": false},
		},
	}
	emptyModel := buildInspectionDashboardModel(emptySnap)
	if emptyModel.HasScore || emptyModel.DerivedHealth != ScheduleHealthUnknown {
		t.Fatalf("0 available domains must yield HasScore=false and unknown health, got hasScore=%v score=%d health=%s",
			emptyModel.HasScore, emptyModel.Score, emptyModel.DerivedHealth)
	}
	gauge := renderSVGHealthGauge(emptyModel.Score, emptyModel.HasScore, emptyModel.DerivedHealth)
	if !strings.Contains(gauge, "—") || strings.Contains(gauge, ">100<") {
		t.Fatalf("0-domain gauge must show dash instead of 100: %s", gauge)
	}

	healthySnap := &inspectionSnapshotResponse{
		Window: "24h",
		Domains: map[string]map[string]any{
			InspectionDomainCluster:     {"available": true, "k8s_connected": true, "nodes": map[string]any{"total": 3, "ready": 3}},
			InspectionDomainWorkloads:   {"available": true, "pods": map[string]any{"total": 20, "running": 20}},
			InspectionDomainAlerts:      {"available": true, "total": 0, "firing": 0},
			InspectionDomainSLAAPM:      {"available": true, "sla": map[string]any{"available": true, "overview": map[string]any{"total_requests": 1000, "availability_pct": 99.98, "error_budget_remain_pct": 95.0}}},
			InspectionDomainBackupHosts: {"available": true, "backup": map[string]any{"available": true}, "hosts": map[string]any{"available": true, "total": 3, "online": 3}},
		},
	}
	healthyModel := buildInspectionDashboardModel(healthySnap)
	if !healthyModel.HasScore || healthyModel.Score != 100 || healthyModel.DerivedHealth != ScheduleHealthHealthy {
		t.Fatalf("expected 100/healthy, got hasScore=%v score=%d health=%s", healthyModel.HasScore, healthyModel.Score, healthyModel.DerivedHealth)
	}

	fullModel := buildInspectionDashboardModel(buildTestFullInspectionSnapshot())
	if len(fullModel.Cards) != len(allInspectionDomains) {
		t.Fatalf("expected %d domain cards, got %d", len(allInspectionDomains), len(fullModel.Cards))
	}
	for i, card := range fullModel.Cards {
		if card.ID != allInspectionDomains[i] {
			t.Fatalf("card %d = %q, want %q", i, card.ID, allInspectionDomains[i])
		}
	}
	if !fullModel.HasScore || fullModel.Score >= 60 || fullModel.DerivedHealth != ScheduleHealthCritical {
		t.Fatalf("expected critical (<60) for faulty cluster, got score=%d health=%s", fullModel.Score, fullModel.DerivedHealth)
	}
}

func TestInspectionDashboard_ChartsXSSAndZeroCDN(t *testing.T) {
	snap := buildTestFullInspectionSnapshot()
	snap.Domains[InspectionDomainAlerts]["items"] = []map[string]any{
		{"alertname": `<script>alert("xss")</script>`, "severity": "critical", "instance": `<img src=x onerror=alert(1)>`, "summary": "test"},
	}
	md := `健康等级：异常

【结论】
已确认存在节点与中间件异常。

【证据】
- ` + "`worker-03`" + ` 处于 NotReady。

【建议】
1. 优先排查 ` + "`mq-prod-1`" + ` 与 ` + "`order-svc-0`" + `。`

	out := HTMLReportGenerator.GenerateReportWithMeta(HTMLReportMeta{
		Title:              "集群与业务定时巡检",
		Cluster:            "TST-1",
		GeneratedAt:        "2026-11-30 18:00:00",
		HealthLevel:        "critical",
		DurationText:       "24.5s",
		InspectionSnapshot: snap,
	}, md)

	if count := strings.Count(out, "<script"); count != 1 {
		t.Fatalf("expected exactly 1 <script> tag, got %d", count)
	}
	for _, bad := range []string{"<link ", "<script src=", "@import", "fonts.googleapis.com", `<img src=x`, `alert("xss")`} {
		if strings.Contains(out, bad) {
			t.Fatalf("forbidden substring %q found in HTML report", bad)
		}
	}
	if !strings.Contains(out, `&lt;img src=x onerror=alert(1)&gt;`) {
		t.Fatalf("expected HTML-escaped instance string")
	}

	for _, want := range []string{
		`class="hero-gauge-svg"`,
		`data-dash-jump="cluster"`,
		`data-dash-jump="backup_hosts"`,
		`class="dash-hbar-svg"`,
		`class="dash-donut-svg"`,
		`data-dash-tab="all"`,
		`data-dash-tab="sla_apm"`,
		`href="#sec-overview"`,
		`href="#sec-charts"`,
		`href="#sec-workspace"`,
		`href="#sec-ai-diagnosis"`,
		`class="md-bracket-h2">结论</h2>`,
		`href="#sec-1"`,
		`/mainApi/app-business-ism/ISM0713/list`,
		`ISM0713/list</text>`,
		`降级 Deployment 明细`,
		`主机磁盘高水位排行 (Top 5)`,
		`&lt;script&gt;alert(&#34;xss&#34;)&lt;/script&gt;`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected dashboard HTML substring missing: %q", want)
		}
	}

	if strings.Contains(out, "<p>健康等级：异常</p>") {
		t.Fatalf("duplicate leading health level paragraph should be stripped when Hero badge is present")
	}

	for _, dead := range []string{`href="/nodes"`, `href="/alerts"`, `查看节点`, `查看告警`} {
		if strings.Contains(out, dead) {
			t.Fatalf("offline report with empty ConsoleURL must not emit dead button/link %q", dead)
		}
	}
}

func TestInspectionDashboard_PartialSubDomainsAndColorSanitizer(t *testing.T) {
	if got := sanitizeSVGColor("var(--cds-success);fill:red"); got != "var(--cds-interact)" {
		t.Fatalf("unsafe SVG color token not rejected: %q", got)
	}
	if got := sanitizeSVGColor("var(--cds-series-2)"); got != "var(--cds-series-2)" {
		t.Fatalf("valid CDS token rejected: %q", got)
	}

	partialSnap := &inspectionSnapshotResponse{
		Cluster: "TST-1",
		Window:  "24h",
		Domains: map[string]map[string]any{
			InspectionDomainSLAAPM: {
				"available": true,
				"sla":       map[string]any{"available": false, "error": "ClickHouse 未连接"},
				"apm":       map[string]any{"available": true, "summary": CorootAppsSummary{Total: 5, OK: 5}},
			},
			InspectionDomainBackupHosts: {
				"available": true,
				"backup":    map[string]any{"available": false, "error": "Velero CRD 不存在"},
				"hosts":     map[string]any{"available": true, "total": 3, "online": 3},
			},
		},
	}
	out := HTMLReportGenerator.GenerateReportWithMeta(HTMLReportMeta{
		Title:              "半接入空态测试",
		InspectionSnapshot: partialSnap,
	}, "ok")
	for _, want := range []string{
		"网关 SLA（ClickHouse）未接入",
		"APM 应用全景汇总",
		"Velero 备份未接入",
		"纳管主机资产",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("partial sub-domain output missing %q", want)
		}
	}
	if strings.Contains(out, "近 24h 无失败备份记录") {
		t.Fatalf("unconfigured Velero must not claim 0 failed backups")
	}
}

func TestSchedulerExecuteRun_AttachesInspectionSnapshotToReport(t *testing.T) {
	_, store, sched, _ := newTestScheduleSetup(t)

	var gotSnap *inspectionSnapshotResponse
	sched.collectSnapshot = func(_ context.Context, targetCluster, window string) *inspectionSnapshotResponse {
		s := buildTestFullInspectionSnapshot()
		if targetCluster != "" {
			s.Cluster = targetCluster
		}
		if window != "" {
			s.Window = window
		}
		return s
	}
	sched.chatFn = func(_ context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		emit("message_delta", json.RawMessage(`{"text":"【结论】\nRabbitMQ 节点异常。"}`))
		emit("done", json.RawMessage(`{}`))
		return nil
	}
	origCompile := sched.compileReportHTML
	sched.compileReportHTML = func(in ScheduleHTMLReportInput, md string) string {
		gotSnap = in.InspectionSnapshot
		return origCompile(in, md)
	}
	sched.deliverWeComReport = func(_ context.Context, _ []string, _, _, _, _ string) (string, string) {
		return ScheduleWeComSkipped, "mock"
	}

	s := store.GetSchedule(BuiltinClusterInspectionScheduleID)
	run, err := sched.TriggerNow(s.ID)
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(4 * time.Second)
	var finalRun *AgentScheduleRun
	for time.Now().Before(deadline) {
		r := sched.GetRun(run.ID)
		if r != nil && r.Status != ScheduleRunStatusRunning {
			finalRun = r
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finalRun == nil || finalRun.Status != ScheduleRunStatusSucceeded {
		t.Fatalf("expected succeeded run, got %+v", finalRun)
	}
	if gotSnap == nil {
		t.Fatal("expected InspectionSnapshot attached to ScheduleHTMLReportInput")
	}
	if finalRun.HealthLevel != ScheduleHealthCritical {
		t.Fatalf("expected fallback critical health derived from snapshot, got %s", finalRun.HealthLevel)
	}
	if htmlBytes, err := sched.ReadRunReportHTML(finalRun.ID); err != nil || !strings.Contains(string(htmlBytes), `hero-gauge-svg`) {
		t.Fatalf("expected rendered dashboard HTML report, err=%v", err)
	}
}

func TestInspectionDashboard_WeightedScoringAndScreenshotRegression(t *testing.T) {
	// 1. 复现真实截图 TST-1 场景：不应被重复/无上限扣分压到 0 分
	tstSnap := &inspectionSnapshotResponse{
		Cluster:     "TST-1",
		Window:      "24h",
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Domains: map[string]map[string]any{
			InspectionDomainCluster: {
				"available":     true,
				"k8s_connected": true,
				"nodes":         map[string]any{"total": 16, "ready": 16, "not_ready": 0, "pressure_nodes": 0},
				"node_metrics_top": []NodeMetric{
					{Name: "worker9", CPUPercent: 20, MemPercent: 85},
				},
				"disk_usage": map[string]any{"total_hosts": 16, "high_disk_hosts": 0},
			},
			InspectionDomainWorkloads: {
				"available":     true,
				"k8s_connected": true,
				"pods": map[string]any{
					"total": 289, "running": 289, "succeeded": 0, "pending": 0, "failed": 0,
					"unhealthy_count": 0, "high_restart_count": 28,
				},
				"deployments": map[string]any{"total": 124, "degraded_count": 0},
			},
			InspectionDomainAlerts: {
				"available": true, "total": 4, "firing": 2, "silenced": 2, "critical": 2, "warning": 0,
			},
			InspectionDomainSLAAPM: {
				"available": true,
				"sla": map[string]any{
					"available": true,
					"overview": map[string]any{
						"total_requests": 6251507, "availability_pct": 99.64, "error_rate_pct": 0.36,
						"p95_ms": 168.0, "p99_ms": 664.0, "error_budget_remain_pct": -249.6,
					},
				},
				"apm": map[string]any{
					"available": true,
					"summary":   CorootAppsSummary{Total: 20, OK: 18, Warning: 0, Critical: 2},
				},
			},
			InspectionDomainBackupHosts: {
				"available": true,
				"backup":    map[string]any{"available": true, "failed_recent_24h": 0},
				"hosts":     map[string]any{"available": true, "total": 16, "online": 16, "offline": 0, "auth_failed": 0},
			},
		},
	}
	tstModel := buildInspectionDashboardModel(tstSnap)
	if !tstModel.HasScore || tstModel.Score < 60 || tstModel.Score > 75 || tstModel.DerivedHealth != ScheduleHealthCritical {
		t.Fatalf("expected TST-1 weighted score in [60,75] with critical level, got score=%d health=%s deductions=%+v",
			tstModel.Score, tstModel.DerivedHealth, tstModel.Deductions)
	}
	if len(tstModel.Deductions) != 4 {
		t.Fatalf("expected 4 non-zero domain deductions, got %+v", tstModel.Deductions)
	}
	rendered := HTMLReportGenerator.GenerateReportWithMeta(HTMLReportMeta{
		Title:              "集群与业务定时巡检",
		Cluster:            "TST-1",
		InspectionSnapshot: tstSnap,
	}, "健康等级：异常\n\n## 核心结论\n存在 2 条 Critical 告警。")
	if count := strings.Count(rendered, "<script"); count != 1 {
		t.Fatalf("expected exactly 1 <script>, got %d", count)
	}
	for _, want := range []string{"扣分构成", "已按 5/5 域权重归一化", "活跃告警 -10/15", "网关 SLA &amp; APM -11/20", "工作负载 -3/20", "基础设施 -2/20", "高重启 28"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("expected score breakdown / workload substring %q in HTML", want)
		}
	}

	// 2. 五域全线瘫痪封顶归零
	allDownSnap := &inspectionSnapshotResponse{
		Window: "24h",
		Domains: map[string]map[string]any{
			InspectionDomainCluster:     {"available": true, "k8s_connected": false, "nodes": map[string]any{"total": 3, "not_ready": 3, "pressure_nodes": 3}, "disk_usage": map[string]any{"high_disk_hosts": 3}},
			InspectionDomainWorkloads:   {"available": true, "pods": map[string]any{"total": 20, "unhealthy_count": 20, "failed": 10}, "deployments": map[string]any{"total": 10, "degraded_count": 6}},
			InspectionDomainAlerts:      {"available": true, "critical": 5, "warning": 5},
			InspectionDomainSLAAPM:      {"available": true, "sla": map[string]any{"available": true, "overview": map[string]any{"total_requests": 1000, "availability_pct": 90.0}}, "apm": map[string]any{"available": true, "summary": CorootAppsSummary{Total: 10, Critical: 6}}},
			InspectionDomainBackupHosts: {"available": true, "backup": map[string]any{"available": true, "failed_recent_24h": 3}, "hosts": map[string]any{"available": true, "offline": 4}},
		},
	}
	allDown := buildInspectionDashboardModel(allDownSnap)
	if !allDown.HasScore || allDown.Score != 0 || allDown.DerivedHealth != ScheduleHealthCritical {
		t.Fatalf("expected 0/critical when all 5 domains fail, got score=%d health=%s", allDown.Score, allDown.DerivedHealth)
	}

	// 3. 部分域不可用（3/5 全健康）归一化得 100 分且等级为 warning
	partialSnap := &inspectionSnapshotResponse{
		Window: "24h",
		Domains: map[string]map[string]any{
			InspectionDomainCluster:   {"available": true, "k8s_connected": true, "nodes": map[string]any{"total": 3, "ready": 3}},
			InspectionDomainWorkloads: {"available": true, "pods": map[string]any{"total": 10, "running": 10}},
			InspectionDomainAlerts:    {"available": true, "total": 0, "firing": 0},
		},
	}
	partial := buildInspectionDashboardModel(partialSnap)
	if !partial.HasScore || partial.Score != 100 || partial.DerivedHealth != ScheduleHealthWarning {
		t.Fatalf("expected normalized 100/warning for 3/5 healthy domains, got score=%d health=%s", partial.Score, partial.DerivedHealth)
	}
}

func TestSummarizeInspectionPods_SeparatesHighRestartFromUnhealthy(t *testing.T) {
	pods := []corev1.Pod{
		{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "ready-restarted"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{
					{Name: "app", Ready: true, RestartCount: 5},
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "broken-notready"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{
					{
						Name:         "app",
						Ready:        false,
						RestartCount: 2,
						State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
					},
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "stuck-pending"},
			Status:     corev1.PodStatus{Phase: corev1.PodPending},
		},
	}

	summary := summarizeInspectionPods(pods, newInspectionPeriod("24h", time.Now()))
	if got := summary["unhealthy_count"]; got != 2 {
		t.Fatalf("expected unhealthy_count=2 (notready + pending), got %v", got)
	}
	if got := summary["high_restart_count"]; got != 1 {
		t.Fatalf("expected high_restart_count=1 (ready-restarted), got %v", got)
	}
	samples, ok := summary["unhealthy_sample"].([]map[string]any)
	if !ok || len(samples) != 3 {
		t.Fatalf("expected all 3 issue samples retained, got %+v", summary["unhealthy_sample"])
	}
	if samples[0]["name"] != "stuck-pending" || samples[1]["name"] != "broken-notready" || samples[2]["name"] != "ready-restarted" {
		t.Fatalf("expected real unhealthy pods ranked before high-restart ready pod, got %+v", samples)
	}
	if samples[2]["reason"] != "累计高重启(已就绪)" {
		t.Fatalf("expected annotated reason for ready high-restart pod, got %+v", samples[2])
	}
}

func TestInspectionDashboard_ProdJz404NoiseNotCritical(t *testing.T) {
	snap := &inspectionSnapshotResponse{
		Cluster:     "TST-1",
		Window:      "24h",
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Domains: map[string]map[string]any{
			InspectionDomainCluster: {
				"available": true, "k8s_connected": true,
				"nodes": map[string]any{"total": 16, "ready": 16, "not_ready": 0, "pressure_nodes": 0},
			},
			InspectionDomainWorkloads: {
				"available": true, "k8s_connected": true,
				"pods":        map[string]any{"total": 290, "running": 290, "unhealthy_count": 0},
				"deployments": map[string]any{"total": 125, "degraded_count": 0},
			},
			InspectionDomainAlerts: {
				"available": true, "total": 3, "firing": 0, "silenced": 3, "critical": 0, "warning": 0,
			},
			InspectionDomainSLAAPM: {
				"available": true,
				"sla": map[string]any{
					"available": true,
					"overview": map[string]any{
						"total_requests":              4946627,
						"availability_pct":            99.657,
						"error_rate_pct":              0.343,
						"err_5xx_rate_pct":            0.0004,
						"err_4xx_rate_pct":            0.355,
						"server_5xx_availability_pct": 99.9996,
						"has_5xx_metrics":             true,
						"p95_ms":                      181.0,
						"p99_ms":                      517.0,
						"error_budget_remain_pct":     -268.3,
						"burn_rate":                   3.43,
					},
					"status_breakdown": map[string]any{
						"available":              true,
						"err_5xx_count":          18,
						"err_404_count":          10623,
						"err_499_count":          6941,
						"err_other_4xx_count":    159,
						"err_5xx_rate_pct":       0.0004,
						"err_404_rate_pct":       0.215,
						"err_499_rate_pct":       0.140,
						"err_other_4xx_rate_pct": 0.003,
					},
					"alert_policy": map[string]any{
						"known":                 true,
						"rule_schema_version":   2,
						"alert_enabled":         true,
						"client_4xx_enabled":    true,
						"client_4xx_ignore_404": true,
					},
					"v2_alert_eval": map[string]any{
						"available": true, "total_triggered": 0,
					},
					"top_5xx_paths": []map[string]any{},
					"top_error_paths": []map[string]any{
						{"path": "/mainApi/mobile/Util/getQueryInfo", "count": 8216, "error_count": 8216, "error_rate_pct": 100.0, "dominant_status": 404, "err_5xx_count": 0, "err_404_count": 8216},
					},
				},
				"apm": map[string]any{
					"available": true,
					"summary":   CorootAppsSummary{Total: 205, OK: 205, Warning: 0, Critical: 0},
				},
			},
			InspectionDomainBackupHosts: {
				"available": true,
				"backup":    map[string]any{"available": true, "failed_recent_24h": 0},
				"hosts":     map[string]any{"available": true, "total": 16, "online": 16},
			},
		},
	}

	m := buildInspectionDashboardModel(snap)
	if !m.HasScore || m.DerivedHealth != ScheduleHealthWarning || m.Score < 95 {
		t.Fatalf("expected warning with score>=95 for 404/499 noise when 5xx is 99.9996%%, got score=%d health=%s deductions=%+v",
			m.Score, m.DerivedHealth, m.Deductions)
	}
	if len(m.Deductions) != 1 || m.Deductions[0].Points != 1 || !strings.Contains(m.Deductions[0].Reason, "客户端 404/499 噪声") {
		t.Fatalf("expected 1-point client noise deduction, got %+v", m.Deductions)
	}
	rendered := HTMLReportGenerator.GenerateReportWithMeta(HTMLReportMeta{
		Title:              "集群与业务定时巡检",
		Cluster:            "TST-1",
		InspectionSnapshot: snap,
	}, "健康等级：需关注\n\n## 核心结论\n服务端 5xx 可用率 99.9996%，仅存在移动端 404 噪声。")
	for _, want := range []string{"5xx 可用", "异常状态码分布", "Top 服务端 5xx 错误接口", "观测窗内无服务端 5xx 异常接口", "404 (5xx: 0)"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("expected SLA v2 HTML substring %q missing", want)
		}
	}
}

func TestInspectionDashboard_Real5xxAndBusiness4xx(t *testing.T) {
	baseSnap := func(sla map[string]any) *inspectionSnapshotResponse {
		return &inspectionSnapshotResponse{
			Cluster: "TST-1",
			Window:  "24h",
			Domains: map[string]map[string]any{
				InspectionDomainCluster:   {"available": true, "k8s_connected": true, "nodes": map[string]any{"total": 3, "ready": 3}},
				InspectionDomainWorkloads: {"available": true, "pods": map[string]any{"total": 10, "running": 10}},
				InspectionDomainAlerts:    {"available": true, "total": 0, "firing": 0},
				InspectionDomainSLAAPM: map[string]any{
					"available": true,
					"sla":       sla,
					"apm":       map[string]any{"available": true, "summary": CorootAppsSummary{Total: 5, OK: 5}},
				},
				InspectionDomainBackupHosts: {"available": true, "backup": map[string]any{"available": true}, "hosts": map[string]any{"available": true, "total": 3, "online": 3}},
			},
		}
	}

	// 1. 真实 5xx 跌破 99% -> critical，扣分 >= 10
	m5xx := buildInspectionDashboardModel(baseSnap(map[string]any{
		"available": true,
		"overview": map[string]any{
			"total_requests": 10000, "availability_pct": 98.0, "error_rate_pct": 2.0,
			"err_5xx_rate_pct": 2.0, "server_5xx_availability_pct": 98.0, "has_5xx_metrics": true,
		},
	}))
	if m5xx.DerivedHealth != ScheduleHealthCritical || len(m5xx.Deductions) == 0 || m5xx.Deductions[0].Points < 10 {
		t.Fatalf("real 5xx outage must yield critical with >=10 SLA deduction, got health=%s deductions=%+v", m5xx.DerivedHealth, m5xx.Deductions)
	}

	// 2. 业务其他 4xx (如 400/403) 超 5% -> warning，扣 5 分
	mBiz4xx := buildInspectionDashboardModel(baseSnap(map[string]any{
		"available": true,
		"overview": map[string]any{
			"total_requests": 10000, "availability_pct": 94.5, "error_rate_pct": 5.5,
			"err_5xx_rate_pct": 0.0, "err_4xx_rate_pct": 5.5, "server_5xx_availability_pct": 100.0, "has_5xx_metrics": true,
		},
		"status_breakdown": map[string]any{
			"available": true, "err_other_4xx_count": 550, "err_other_4xx_rate_pct": 5.5,
		},
		"alert_policy": map[string]any{"known": true, "client_4xx_ignore_404": true},
	}))
	if mBiz4xx.DerivedHealth != ScheduleHealthWarning || len(mBiz4xx.Deductions) == 0 || mBiz4xx.Deductions[0].Points != 5 {
		t.Fatalf("business other 4xx >=5%% must yield warning with 5-point deduction, got health=%s deductions=%+v", mBiz4xx.DerivedHealth, mBiz4xx.Deductions)
	}

	// 3. 关闭 client_4xx_ignore_404 时 404 超 5% 计入业务 4xx -> warning，扣 5 分
	m404Enforced := buildInspectionDashboardModel(baseSnap(map[string]any{
		"available": true,
		"overview": map[string]any{
			"total_requests": 10000, "availability_pct": 94.5, "error_rate_pct": 5.5,
			"err_5xx_rate_pct": 0.0, "err_4xx_rate_pct": 5.5, "server_5xx_availability_pct": 100.0, "has_5xx_metrics": true,
		},
		"status_breakdown": map[string]any{
			"available": true, "err_404_count": 550, "err_404_rate_pct": 5.5,
		},
		"alert_policy": map[string]any{"known": true, "client_4xx_ignore_404": false},
	}))
	if m404Enforced.DerivedHealth != ScheduleHealthWarning || len(m404Enforced.Deductions) == 0 || m404Enforced.Deductions[0].Points != 5 {
		t.Fatalf("enforced 404 >=5%% must yield warning with 5-point deduction, got health=%s deductions=%+v", m404Enforced.DerivedHealth, m404Enforced.Deductions)
	}
	var c5Subtext string
	for _, c := range m404Enforced.Cards {
		if c.ID == InspectionDomainSLAAPM {
			c5Subtext = c.Subtext
		}
	}
	if !strings.Contains(c5Subtext, "4xx 5.50%") || !strings.Contains(c5Subtext, "499 0.00%") || strings.Contains(c5Subtext, "404/499") {
		t.Fatalf("enforced 404 domain card must separate 4xx and 499 instead of printing 404/499 0.00%%, got %q", c5Subtext)
	}

	// 4. 关闭 client_4xx_ignore_404 且仅 499 >= 1% -> 扣分文案明确标注「客户端 499 噪声」
	m499Only := buildInspectionDashboardModel(baseSnap(map[string]any{
		"available": true,
		"overview": map[string]any{
			"total_requests": 10000, "availability_pct": 98.5, "error_rate_pct": 1.5,
			"err_5xx_rate_pct": 0.0, "err_4xx_rate_pct": 1.5, "server_5xx_availability_pct": 100.0, "has_5xx_metrics": true,
		},
		"status_breakdown": map[string]any{
			"available": true, "err_499_count": 150, "err_499_rate_pct": 1.5,
		},
		"alert_policy": map[string]any{"known": true, "client_4xx_ignore_404": false},
	}))
	if len(m499Only.Deductions) == 0 || !strings.Contains(m499Only.Deductions[0].Reason, "客户端 499 噪声") {
		t.Fatalf("expected '客户端 499 噪声' deduction reason when client_4xx_ignore_404=false, got %+v", m499Only.Deductions)
	}
}
