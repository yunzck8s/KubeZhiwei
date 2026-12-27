package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func overviewBoolPtr(v bool) *bool { return &v }
func overviewRestartAlways() *corev1.ContainerRestartPolicy {
	p := corev1.ContainerRestartPolicyAlways
	return &p
}

func TestOverviewPodsGetSummaryAggregationAndRBACFilter(t *testing.T) {
	// Pod 1: Running & Ready with native sidecar, Guaranteed QoS (derived), restarts=3, has limits
	podReady := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "app-ready", Namespace: "prod"},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{
				{
					Name:          "one-shot-init",
					Resources:     corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi")}},
				},
				{
					Name:          "envoy-sidecar",
					RestartPolicy: overviewRestartAlways(),
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
						Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
					},
				},
			},
			Containers: []corev1.Container{
				{
					Name: "app",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("512Mi")},
						Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("512Mi")},
					},
				},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "one-shot-init", RestartCount: 1, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}},
				{Name: "envoy-sidecar", Ready: true, Started: overviewBoolPtr(true), RestartCount: 0, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
			},
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "app", Ready: true, RestartCount: 2, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
			},
		},
	}

	// Pod 2: Running but sidecar NOT ready -> NotReady, limit-only container (effReq = limit), missing mem limit -> unbounded
	podNotReady := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "app-notready", Namespace: "prod"},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{
				{
					Name:          "sidecar",
					RestartPolicy: overviewRestartAlways(),
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("200m"), corev1.ResourceMemory: resource.MustParse("256Mi")},
					},
				},
			},
			Containers: []corev1.Container{
				{
					Name: "worker",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m")},
					},
				},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "sidecar", Ready: false, Started: overviewBoolPtr(true), State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
			},
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "worker", Ready: true},
			},
		},
	}

	// Pod 3: Succeeded (terminal) in "jobs" ns -> does NOT add to clusterQuota, activePods, or unboundedPods
	podSucceeded := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "job-done", Namespace: "jobs"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "job",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
					},
				},
			},
		},
		Status: corev1.PodStatus{
			Phase:    corev1.PodSucceeded,
			QOSClass: corev1.PodQOSBurstable,
		},
	}

	// Pod 4: Failed in restricted "kube-system" ns -> filtered out when restrict=true for ["prod","jobs"]
	podForbiddenNS := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "sys-fail", Namespace: "kube-system"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "sys"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodFailed,
		},
	}

	cs := fake.NewSimpleClientset(podReady, podNotReady, podSucceeded, podForbiddenNS)

	// Unfiltered check
	allSummary, err := OverviewPods.GetSummary(context.Background(), cs, "test-unregistered", nil, false)
	if err != nil {
		t.Fatalf("GetSummary failed: %v", err)
	}
	if allSummary.Total != 4 || allSummary.ActivePods != 2 {
		t.Fatalf("unexpected totals: %+v", allSummary)
	}
	if allSummary.Status.Running != 1 || allSummary.Status.NotReady != 1 || allSummary.Status.Succeeded != 1 || allSummary.Status.Failed != 1 {
		t.Fatalf("unexpected status counts: %+v", allSummary.Status)
	}
	if allSummary.Qos.Guaranteed != 1 || allSummary.Qos.Burstable != 2 || allSummary.Qos.BestEffort != 1 {
		t.Fatalf("unexpected QoS counts: %+v", allSummary.Qos)
	}
	if allSummary.TotalRestarts != 3 || allSummary.RestartingPods != 1 || allSummary.UnboundedPods != 1 {
		t.Fatalf("unexpected restarts/unbounded: restarts=%d restartingPods=%d unbounded=%d",
			allSummary.TotalRestarts, allSummary.RestartingPods, allSummary.UnboundedPods)
	}

	// Expected cluster quota across podReady + podNotReady (podSucceeded is terminal):
	// reqCpu = (100+500) + (200+250) = 1050m
	// limCpu = (100+500) + (200+0) = 800m
	// reqMem = (128+512)Mi + (256+0)Mi = 896Mi
	// limMem = (128+512)Mi + (256+0)Mi = 896Mi
	const mib = int64(1024 * 1024)
	if allSummary.ClusterQuota.ReqCpuMilli != 1050 || allSummary.ClusterQuota.LimCpuMilli != 800 ||
		allSummary.ClusterQuota.ReqMemBytes != 896*mib || allSummary.ClusterQuota.LimMemBytes != 896*mib {
		t.Fatalf("unexpected clusterQuota: %+v", allSummary.ClusterQuota)
	}

	// Filtered RBAC check (only prod + jobs)
	filtered, err := OverviewPods.GetSummary(context.Background(), cs, "test-unregistered", []string{"prod", "jobs"}, true)
	if err != nil {
		t.Fatalf("filtered GetSummary failed: %v", err)
	}
	if filtered.Total != 3 || filtered.Status.Failed != 0 {
		t.Fatalf("expected kube-system pod filtered out, got %+v", filtered)
	}
	if len(filtered.Namespaces) != 2 || filtered.Namespaces[0].Name != "jobs" || filtered.Namespaces[1].Name != "prod" {
		t.Fatalf("unexpected namespaces slice: %+v", filtered.Namespaces)
	}
	if filtered.Namespaces[1].Pods != 2 || filtered.Namespaces[1].ActivePods != 2 || filtered.Namespaces[1].CpuMilli != 1050 {
		t.Fatalf("unexpected prod ns stats: %+v", filtered.Namespaces[1])
	}
}

func TestOverviewPodsSummaryJSONNamespacesNeverNil(t *testing.T) {
	cs := fake.NewSimpleClientset()
	summary, err := OverviewPods.GetSummary(context.Background(), cs, "test-empty", nil, false)
	if err != nil {
		t.Fatalf("GetSummary empty cluster failed: %v", err)
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	if strings.Contains(string(raw), `"namespaces":null`) || !strings.Contains(string(raw), `"namespaces":[]`) {
		t.Fatalf("expected namespaces to marshal as [], got %s", raw)
	}
}
