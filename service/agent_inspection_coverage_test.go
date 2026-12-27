package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestInspectionHighRestartFullPopulationAfterBudget(t *testing.T) {
	now := time.Date(2026, 12, 21, 7, 0, 0, 0, time.UTC)
	var pods []corev1.Pod
	for i := 0; i < 42; i++ {
		ts := time.Date(2026, 11, 8, 16, 0, 0, 0, time.UTC)
		switch i {
		case 39:
			ts = now.Add(-16 * 24 * time.Hour)
		case 40:
			ts = now.Add(-3 * 24 * time.Hour)
		case 41:
			ts = now.Add(-6 * time.Hour)
		}
		pods = append(pods, corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("p%02d", i), Namespace: "demo"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
				Name: "app", Ready: true, RestartCount: int32(45 - i),
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137, FinishedAt: metav1.NewTime(ts)}},
			}}},
		})
	}
	for i := 0; i < 6; i++ {
		pods[i].Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "init", RestartCount: 5, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed", FinishedAt: metav1.NewTime(now)}}}}
	}
	w := summarizeInspectionPods(pods, newInspectionPeriod("24h", now))
	stats := w["high_restart"].(*highRestartStats)
	if stats.Partial != 6 {
		t.Fatalf("partial time evidence: %+v", stats)
	}
	if stats.Total != 42 || stats.Recent != 1 || stats.Older != 41 || stats.Unknown != 0 || stats.Window != "24h" || stats.Dates["2026-11-09"] != 39 || stats.Dates["2026-12-05"] != 1 || stats.Dates["2026-12-18"] != 1 || stats.Dates["2026-12-21"] != 1 {
		t.Fatalf("unexpected population %+v", stats)
	}
	// 制造一次实际 8KiB 裁剪，最多保留五条明细。
	resp := &inspectionSnapshotResponse{Domains: map[string]map[string]any{"workloads": {"pods": w, "other": strings.Repeat("x", 5700)}}}
	if !trimInspectionSnapshotToBudget(resp, 8192) {
		t.Fatal("unexpected fallback")
	}
	raw, err := json.Marshal(resp)
	sample := w["unhealthy_sample"].([]map[string]any)
	cov := w["unhealthy_sample_coverage"].(map[string]any)
	if err != nil || len(raw) > 8192 || len(sample) != 5 || cov["total"] != 42 || cov["shown"] != 5 || cov["omitted"] != 37 || cov["is_complete"] != false || stats.Dates["2026-11-09"] != 39 || sample[0]["name"] != "p41" {
		t.Fatalf("size=%d sample=%d metadata=%+v stats=%+v", len(raw), len(sample), cov, stats)
	}
	pods[0].Status.ContainerStatuses[0].LastTerminationState = corev1.ContainerState{}
	pods[1].Status.ContainerStatuses[0].LastTerminationState.Terminated.FinishedAt = metav1.NewTime(now.Add(time.Minute))
	shorter := summarizeInspectionPods(pods, newInspectionPeriod("1h", now))["high_restart"].(*highRestartStats)
	if shorter.Unknown != 2 || shorter.Recent != 0 || shorter.Older != 40 {
		t.Fatalf("unknown must stay unknown: %+v", shorter)
	}
}

func TestInspectionDateUsesLatestNotRepresentativeOOM(t *testing.T) {
	now := time.Date(2026, 12, 21, 7, 0, 0, 0, time.UTC)
	pod := corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	for _, reason := range []string{"OOMKilled", "Error"} {
		ts := now.Add(-18 * time.Hour)
		if reason == "Error" {
			ts = now.Add(-time.Hour)
		}
		pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{Name: reason, Ready: true, RestartCount: 2, LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: reason, FinishedAt: metav1.NewTime(ts)}}})
	}
	summary := summarizeInspectionPods([]corev1.Pod{pod}, newInspectionPeriod("24h", now))
	stats := summary["high_restart"].(*highRestartStats)
	if stats.Dates["2026-12-21"] != 1 || summary["recent_oom_pods"] != 1 {
		t.Fatalf("one recent Pod, retain prior OOM: %v / %+v", summary, stats)
	}
}

func TestInspectionPreservesRecentTimestampOverClockSkew(t *testing.T) {
	now := time.Now()
	p := corev1.Pod{}
	for _, age := range []time.Duration{-time.Hour, time.Minute} {
		p.Status.ContainerStatuses = append(p.Status.ContainerStatuses, corev1.ContainerStatus{
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", FinishedAt: metav1.NewTime(now.Add(age))}},
		})
	}
	if t0 := lastInspectionTermination(&p, newInspectionPeriod("24h", now)); t0 == nil || !t0.InWindow {
		t.Fatal("future timestamp displaced valid evidence")
	}
}

func TestInspectionEventSeriesUsesLatestObservation(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	evs := []*corev1.Event{{
		Type: "Warning", ObjectMeta: metav1.ObjectMeta{Namespace: "prod"},
		EventTime: metav1.NewMicroTime(now.Add(-30 * time.Hour)), Series: &corev1.EventSeries{Count: 6, LastObservedTime: metav1.NewMicroTime(now.Add(-5 * time.Minute))},
	}}
	for range 85 {
		evs = append(evs, &corev1.Event{Type: "Normal", ObjectMeta: metav1.ObjectMeta{Namespace: "prod"}, LastTimestamp: metav1.NewTime(now)})
	}
	rows := buildEventsRespFromPtrs(evs, EventListFilter{Type: "Warning", AllowedNamespaces: []string{"prod"}})
	got := summarizeInspectionWarningEvents(rows.Items, newInspectionPeriod("24h", now))
	if got["count"] != 1 || rows.Items[0].Count != 6 {
		t.Fatalf("missed event series: %v", got)
	}
}

func TestInspectionHostAssetIsNotLiveProbe(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	h := summarizeInspectionHosts([]HostAsset{
		{Status: "online", LastCheckedAt: now.Add(-30 * time.Hour).Format(time.RFC3339)},
		{Status: "online", LastCheckedAt: now.Add(-time.Minute).Format(time.RFC3339)},
		{Status: "offline"},
	}, newInspectionPeriod("24h", now))
	if h["online"] != 1 || h["offline"] != 0 || h["unknown"] != 2 || h["stale_or_unchecked"] != 2 {
		t.Fatalf("stale status counted as current: %v", h)
	}
}

func TestInspectionSampleGroupsRetainOriginalTotal(t *testing.T) {
	section := map[string]any{}
	for key, n := range map[string]int{"abnormal_apps": 100, "items": 90, "recent_dumps": 13, "top_slow_paths": -1} {
		rows := make([]map[string]any, 8)
		section[key] = rows
		section[key+"_coverage"] = evidenceCoverage(n, len(rows), "ranked")
	}
	for _, limit := range []int{5, 3, 1, 0} {
		trimDomainMapSlices(section, limit)
		for key, n := range map[string]int{"abnormal_apps": 100, "items": 90, "recent_dumps": 13, "top_slow_paths": -1} {
			c := section[key+"_coverage"].(map[string]any)
			if c["shown"] != limit || c["selection"] != "ranked" || c["is_complete"] != false || len(section[key].([]map[string]any)) != limit {
				t.Fatalf("bad coverage %s %v", key, c)
			}
			if n < 0 {
				if c["total"] != nil || c["omitted"] != nil {
					t.Fatalf("top n promoted: %v", c)
				}
			} else if c["total"] != n || c["omitted"] != n-limit {
				t.Fatalf("wrong original total: %v", c)
			}
		}
	}
}
