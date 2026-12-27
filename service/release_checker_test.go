package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/alertmanager/template"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

var releaseTestNow = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

func releaseTestDeployment(ns, name string, restartedAt *time.Time) *appsv1.Deployment {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
	if restartedAt != nil {
		d.Spec.Template.Annotations = map[string]string{"kubectl.kubernetes.io/restartedAt": restartedAt.Format(time.RFC3339)}
	}
	return d
}

func releaseTestReplicaSet(ns, name, owner, revision, image string, age time.Duration) *appsv1.ReplicaSet {
	return &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			Namespace:         ns,
			CreationTimestamp: metav1.NewTime(releaseTestNow.Add(-age)),
			Annotations:       map[string]string{"deployment.kubernetes.io/revision": revision},
			OwnerReferences:   []metav1.OwnerReference{{Kind: "Deployment", Name: owner}},
		},
		Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "app", Image: image}},
		}}},
	}
}

func newTestReleaseChecker(t *testing.T, cs kubernetes.Interface) *ReleaseChecker {
	t.Helper()
	t.Setenv("KUBEA_APP_NAMESPACE", "")
	c := NewReleaseChecker(nil, func() (kubernetes.Interface, error) { return cs, nil })
	c.nowFunc = func() time.Time { return releaseTestNow }
	return c
}

func assertEmptyReleaseRecords(t *testing.T, res ReleaseCheckResult) {
	t.Helper()
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if res.HasRelease || res.Records == nil || !strings.Contains(string(raw), `"records":[]`) {
		t.Fatalf("expected no release and a non-null empty records array, got %s", raw)
	}
}

func TestReleaseCheckerNewReplicaSetInWindow(t *testing.T) {
	c := newTestReleaseChecker(t, fake.NewSimpleClientset(
		releaseTestDeployment("default", "order-service", nil),
		releaseTestReplicaSet("default", "order-service-7d9c", "order-service", "15", "registry.example.com/shop/order:v1.8.2", 3*time.Hour),
		releaseTestReplicaSet("default", "order-service-old", "order-service", "14", "registry.example.com/shop/order:v1.8.1", 5*24*time.Hour),
		releaseTestReplicaSet("default", "other-service-1a2b", "other-service", "2", "registry.example.com/shop/other:v2", time.Hour),
	))

	res := c.CheckRecentRelease(context.Background(), "order-service", 0)
	if !res.Checked || !res.HasRelease || res.Source != "k8s_deployment" || res.LookbackHours != 24 ||
		res.Namespace != "default" || res.Deployment != "order-service" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(res.Records) != 1 || res.Records[0].Version != "order:v1.8.2" || res.Records[0].Status != "rolled_out" ||
		res.Records[0].TicketID != "rev-15 (order-service-7d9c)" {
		t.Fatalf("only the owned ReplicaSet inside the window counts, got %+v", res.Records)
	}
	if !strings.Contains(res.Summary, "order:v1.8.2") || !strings.Contains(res.Summary, "default/order-service") {
		t.Fatalf("unexpected summary: %s", res.Summary)
	}
}

func TestReleaseCheckerRestartedAtAnnotation(t *testing.T) {
	restartedAt := releaseTestNow.Add(-2 * time.Hour)
	c := newTestReleaseChecker(t, fake.NewSimpleClientset(
		releaseTestDeployment("default", "order-service", &restartedAt),
		releaseTestReplicaSet("default", "order-service-old", "order-service", "14", "registry.example.com/shop/order:v1", 5*24*time.Hour),
	))

	res := c.CheckRecentRelease(context.Background(), "order-service", 24)
	if !res.Checked || !res.HasRelease || res.Source != "k8s_deployment" || len(res.Records) != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Records[0].TicketID != "rollout-restart" || res.Records[0].Status != "restarted" {
		t.Fatalf("unexpected restart record: %+v", res.Records[0])
	}
}

func TestReleaseCheckerNothingInWindow(t *testing.T) {
	restartedAt := releaseTestNow.Add(-72 * time.Hour)
	c := newTestReleaseChecker(t, fake.NewSimpleClientset(
		releaseTestDeployment("default", "stable-service", &restartedAt),
		releaseTestReplicaSet("default", "stable-service-5a1b", "stable-service", "3", "registry.example.com/shop/stable:v1", 5*24*time.Hour),
	))

	res := c.CheckRecentRelease(context.Background(), "stable-service", 24)
	if !res.Checked || res.Source != "k8s_deployment" {
		t.Fatalf("expected a clean k8s_deployment check, got %+v", res)
	}
	assertEmptyReleaseRecords(t, res)
	if res.Summary != "近 24h 无发布记录（工作负载 default/stable-service）" {
		t.Fatalf("unexpected summary: %s", res.Summary)
	}
}

func TestReleaseCheckerUnmatchedWorkload(t *testing.T) {
	c := newTestReleaseChecker(t, fake.NewSimpleClientset(
		releaseTestDeployment("default", "order-service", nil),
	))

	res := c.CheckRecentRelease(context.Background(), "unmatched-service", 24)
	if res.Checked || res.Source != "unconfigured" || !strings.Contains(res.Summary, "未匹配到关联 K8s Deployment") {
		t.Fatalf("unexpected result: %+v", res)
	}
	assertEmptyReleaseRecords(t, res)
}

func TestReleaseCheckerNamespaceHintAndCache(t *testing.T) {
	cs := fake.NewSimpleClientset(
		releaseTestDeployment("tenant-a", "shared-svc", nil),
		releaseTestDeployment("tenant-b", "shared-svc", nil),
	)
	lists := 0
	cs.PrependReactor("list", "replicasets", func(k8stesting.Action) (bool, runtime.Object, error) {
		lists++
		return false, nil, nil
	})
	c := newTestReleaseChecker(t, cs)
	now := releaseTestNow
	c.nowFunc = func() time.Time { return now }

	// 同名工作负载分布在多个非默认命名空间且无提示时，不猜测归属
	if res := c.CheckRecentRelease(context.Background(), "shared-svc", 24); res.Checked || res.Source != "unconfigured" {
		t.Fatalf("ambiguous workload must not be checked: %+v", res)
	}
	check := func() {
		res := c.CheckRecentReleaseWithHint(context.Background(), "shared-svc", "shared-svc", "tenant-b", 24)
		if !res.Checked || res.Namespace != "tenant-b" {
			t.Fatalf("expected hinted namespace to be checked: %+v", res)
		}
	}
	check()
	now = now.Add(30 * time.Second)
	check()
	if lists != 1 {
		t.Fatalf("expected the second call within 60s to be cached, lists=%d", lists)
	}
	now = now.Add(31 * time.Second)
	check()
	if lists != 2 {
		t.Fatalf("expected a re-check after the cache expires, lists=%d", lists)
	}
}

func TestEvaluateSLASnapshotP1ServiceAlertsAttachRelease(t *testing.T) {
	settings := DefaultMonitorSLASettings(nil)
	settings.AlertEnabled = true

	// 同时触发 error_5xx P1（10/100=10% > 5%）与 latency_p95 P1（6.2s vs 2.0s，+210% > 200%）
	input := func(checker *ReleaseChecker) SLAEvaluationInput {
		return SLAEvaluationInput{
			Now:      releaseTestNow,
			Settings: settings,
			ServiceWindows: map[string]*ServiceSLAWindow{"order-service": {
				Service: "order-service", Entrances: []string{"api.example.com"},
				CurTotal: 100, CurSuccess: 90, CurP95: 6.2, BaseTotal: 500, BaseP95: 2.0,
				StatusDetails: SLAWindowStatusDetails{Total5xx: 10, StatusCounts: map[int]uint64{502: 10}},
			}},
			ServiceYdayP95: map[string]float64{"order-service": 2.0},
			ReleaseChecker: checker,
		}
	}
	alertsByName := func(t *testing.T, alerts []template.Alert) map[string]template.Alert {
		t.Helper()
		byName := make(map[string]template.Alert, len(alerts))
		for _, a := range alerts {
			byName[a.Labels["alertname"]] = a
		}
		for _, name := range []string{SLAAlertSvc5xxP1, SLAAlertSvcLatencyP1} {
			if _, ok := byName[name]; !ok || len(alerts) != 2 {
				t.Fatalf("expected the two service P1 alerts, got %+v", alerts)
			}
		}
		return byName
	}
	objects := []runtime.Object{
		releaseTestDeployment("default", "order-service", nil),
		releaseTestReplicaSet("default", "order-service-7d9c", "order-service", "15", "registry.example.com/shop/order:v2.5.0", time.Hour),
	}

	t.Run("release info is attached and memoized per service", func(t *testing.T) {
		cs := fake.NewSimpleClientset(objects...)
		lists := 0
		cs.PrependReactor("list", "replicasets", func(k8stesting.Action) (bool, runtime.Object, error) {
			lists++
			return false, nil, nil
		})
		checker := newTestReleaseChecker(t, cs)
		checker.cacheTTL = 0 // 只验证单次评估内的按服务复用

		alerts, summary := EvaluateSLASnapshot(context.Background(), input(checker))
		if lists != 1 {
			t.Fatalf("expected one release check across both P1 rules, got %d", lists)
		}
		for name, a := range alertsByName(t, alerts) {
			if a.Annotations["has_recent_release"] != "true" || !strings.Contains(a.Annotations["release_summary"], "order:v2.5.0") ||
				!strings.Contains(a.Annotations["description"], a.Annotations["release_summary"]) {
				t.Fatalf("%s missing release details: %+v", name, a.Annotations)
			}
		}
		hits := 0
		for _, rule := range summary.Rules {
			if (rule.RuleID == "error_5xx" || rule.RuleID == "latency_p95") && len(rule.Samples) == 1 &&
				strings.Contains(rule.Samples[0].ReleaseInfo, "order:v2.5.0") {
				hits++
			}
		}
		if hits != 2 {
			t.Fatalf("expected both rule samples to carry ReleaseInfo: %+v", summary.Rules)
		}
	})

	t.Run("apiserver failure never blocks P1 alerts", func(t *testing.T) {
		cs := fake.NewSimpleClientset(objects...)
		cs.PrependReactor("list", "replicasets", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("apiserver unavailable")
		})

		alerts, _ := EvaluateSLASnapshot(context.Background(), input(newTestReleaseChecker(t, cs)))
		for name, a := range alertsByName(t, alerts) {
			if a.Annotations["has_recent_release"] != "false" || a.Annotations["release_summary"] == "" {
				t.Fatalf("%s unexpected annotations: %+v", name, a.Annotations)
			}
		}
	})
}
