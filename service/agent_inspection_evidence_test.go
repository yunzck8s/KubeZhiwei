package service

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestInspectionRecoveredOOMAndCumulativeRestarts(t *testing.T) {
	now := time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)
	period := newInspectionPeriod("24h", now)
	pod := func(name string, n int32, age time.Duration) corev1.Pod {
		return corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "coroot"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "node-agent"}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
				Name: "node-agent", Ready: true, RestartCount: n,
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					Reason: "OOMKilled", ExitCode: 137, FinishedAt: metav1.NewTime(now.Add(-age)),
				}},
			}}},
		}
	}
	recovered := pod("recovered", 36, 5*time.Hour)
	recovered.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "init", LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1, FinishedAt: metav1.NewTime(now.Add(-time.Hour))}}}}
	pods := []corev1.Pod{pod("historic", 500, 25*time.Hour), recovered, pod("once", 1, 24*time.Hour)}
	got := summarizeInspectionPods(pods, period)
	if got["unhealthy_count"] != 0 || got["high_restart_count"] != 2 || got["recent_oom_pods"] != 2 || got["recent_termination_pods"] != 2 {
		t.Fatalf("counts: %v", got)
	}
	rows := got["unhealthy_sample"].([]map[string]any)
	if len(rows) != 3 || rows[0]["name"] != "recovered" || rows[0]["restarts"] != int32(36) || rows[1]["name"] != "once" || rows[2]["recent_termination"] != false {
		t.Fatalf("unexpected priority or timing: %v", rows)
	}
	last := rows[0]["last_termination"].(*inspectionTermination)
	if last.Container != "node-agent" || last.Reason != "OOMKilled" || last.ExitCode != 137 || last.FinishedAt != "2026-12-21T01:00:00Z" || !last.InWindow {
		t.Fatalf("missing OOM: %+v", last)
	}
	if got := summarizeInspectionPods(pods, newInspectionPeriod("1h", now)); got["recent_oom_pods"] != 0 || got["recent_termination_pods"] != 1 {
		t.Fatalf("incorrect short window: %v", got)
	}
}

func TestInspectionEventWindow(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, w := range []string{"1h", "6h", "24h", "7d", "30d"} {
		p := newInspectionPeriod(w, now)
		var events []EventItem
		for _, ts := range []time.Time{p.start.Add(-time.Second), p.start, now, now.Add(time.Second)} {
			events = append(events, EventItem{Type: "Warning", LastTimestamp: ts.Format(time.RFC3339)})
		}
		if got := summarizeInspectionWarningEvents(events, p); got["count"] != 2 {
			t.Errorf("%s: %v", w, got)
		}
	}
}

func TestInspectionAPMCriticalEvidenceBeforeWarnings(t *testing.T) {
	var apps []CorootApplicationItem
	for range 10 {
		apps = append(apps, CorootApplicationItem{Status: "warning"})
	}
	critical := func(value string) CorootMetricCell {
		return CorootMetricCell{Value: value, Status: "critical", Chart: []*float64{nil}}
	}
	apps = append(apps,
		CorootApplicationItem{Name: "watchdog", Status: "critical", Metrics: CorootAppMetrics{Upstreams: critical("1/1 异常"), Latency: CorootMetricCell{Status: "ok", Value: "4.8ms"}}},
		CorootApplicationItem{Name: "registry", Status: "critical", Metrics: CorootAppMetrics{Latency: critical("9.02s")}},
		CorootApplicationItem{Name: "exporter", Status: "critical", Metrics: CorootAppMetrics{Memory: critical("74 MiB"), Restarts: CorootMetricCell{Status: "warning", Value: "10 次"}}},
	)
	got := inspectionAbnormalApps(apps, CorootServiceMapResponse{})
	if len(got) != 8 || apps[0].Status != "warning" {
		t.Fatalf("sample budget or source altered: %+v", got)
	}
	for i, key := range []string{"upstreams", "latency", "memory"} {
		causes := got[i]["triggers"].(map[string]CorootMetricCell)
		if c := causes[key]; c.Status != "critical" || c.Value == "" || c.Chart != nil {
			t.Errorf("%s missing evidence: %v", key, causes)
		}
		if i == 0 && len(causes) != 1 || i == 2 && causes["restarts"].Status != "warning" {
			t.Errorf("incorrect warning or OK selection: %v", causes)
		}
	}
}

func TestInspectionUpstreamEvidenceScoped(t *testing.T) {
	pct := 9.36
	apps := []CorootApplicationItem{{ID: "w", Name: "watchdog", Status: "critical",
		Metrics: CorootAppMetrics{Upstreams: CorootMetricCell{Status: "critical", Value: "2/3 异常"}}}}
	graph := CorootServiceMapResponse{
		Nodes: []CorootMapNode{
			{ID: "w", Name: "watchdog", Namespace: "monitor"},
			{ID: "a", Name: "api", Namespace: "monitor"},
			{ID: "b", Name: "hidden", Namespace: "other"},
			{ID: "c", Name: "healthy", Namespace: "monitor"},
		},
		Edges: []CorootMapEdge{
			{Source: "w", Target: "b", Status: "critical"},
			{Source: "w", Target: "a", Status: "critical", ErrorRatePct: &pct},
			{Source: "w", Target: "c", Status: "ok"},
			{Source: "c", Target: "w", Status: "critical"},
		},
	}
	scoped := FilterApmServiceMapByNamespaces(graph, []string{"monitor"})
	peers := inspectionAbnormalApps(apps, scoped)[0]["critical_upstreams"].([]map[string]any)
	if len(peers) != 1 || peers[0]["target"] != "monitor/api" || peers[0]["error_rate_pct"] != pct {
		t.Fatalf("wrong dependency evidence: %v", peers)
	}
	if _, ok := inspectionAbnormalApps(apps, CorootServiceMapResponse{})[0]["critical_upstreams"]; ok {
		t.Fatal("empty map must not imply a known dependency")
	}
}
