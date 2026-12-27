package service

import (
	"encoding/json"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestNativeSidecarJSONRoundTripPreservesRestartPolicy(t *testing.T) {
	rawDeploy := `{
		"apiVersion": "apps/v1",
		"kind": "Deployment",
		"metadata": {"name": "demo", "namespace": "default"},
		"spec": {
			"template": {
				"spec": {
					"initContainers": [
						{"name": "log-shipper", "image": "vector:0.40", "restartPolicy": "Always"},
						{"name": "migrate", "image": "flyway:10"}
					],
					"containers": [
						{"name": "app", "image": "demo:1.0"}
					]
				}
			}
		}
	}`
	var deploy appsv1.Deployment
	if err := json.Unmarshal([]byte(rawDeploy), &deploy); err != nil {
		t.Fatalf("unmarshal deployment failed: %v", err)
	}
	inits := deploy.Spec.Template.Spec.InitContainers
	if len(inits) != 2 {
		t.Fatalf("expected 2 initContainers, got %d", len(inits))
	}
	if !IsNativeSidecarContainer(&inits[0]) {
		t.Fatalf("expected log-shipper restartPolicy=Always to be preserved, got %+v", inits[0].RestartPolicy)
	}
	if IsNativeSidecarContainer(&inits[1]) {
		t.Fatalf("expected migrate not to be native sidecar")
	}

	outBytes, err := json.Marshal(&deploy)
	if err != nil {
		t.Fatalf("marshal deployment failed: %v", err)
	}
	var roundTrip appsv1.Deployment
	if err := json.Unmarshal(outBytes, &roundTrip); err != nil {
		t.Fatalf("re-unmarshal failed: %v", err)
	}
	if !IsNativeSidecarContainer(&roundTrip.Spec.Template.Spec.InitContainers[0]) {
		t.Fatalf("round-trip dropped restartPolicy=Always")
	}
}

func TestPodSidecarHelpersAndHelmStatus(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	startedTrue := true
	startedFalse := false
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "order-abc",
			Namespace:         "prod",
			CreationTimestamp: metav1.NewTime(now.Add(-10 * time.Minute)),
		},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{
				{
					Name:          "custom-agent",
					Image:         "agent:1",
					RestartPolicy: &always,
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")},
					},
				},
				{
					Name:  "db-migrate",
					Image: "migrate:1",
				},
			},
			Containers: []corev1.Container{
				{
					Name:  "order-svc",
					Image: "order:1",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")},
					},
				},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			InitContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "custom-agent",
					Ready:        true,
					Started:      &startedTrue,
					RestartCount: 2,
					ContainerID:  "containerd://sidecar-1",
					State: corev1.ContainerState{
						Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-9 * time.Minute))},
					},
				},
				{
					Name:         "db-migrate",
					Ready:        false,
					Started:      &startedFalse,
					RestartCount: 1,
					State: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"},
					},
				},
			},
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "order-svc",
					Ready:        true,
					RestartCount: 3,
					ContainerID:  "containerd://app-1",
					State: corev1.ContainerState{
						Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-8 * time.Minute))},
					},
				},
			},
		},
	}

	ready, total := PodReadyAndTotalCounts(pod)
	if ready != 2 || total != 2 {
		t.Fatalf("expected ready=2 total=2, got %d/%d", ready, total)
	}
	if restarts := PodTotalRestarts(pod); restarts != 6 {
		t.Fatalf("expected total restarts=6, got %d", restarts)
	}
	specs := PodRuntimeContainerSpecs(pod)
	if len(specs) != 2 || specs[0].Name != "order-svc" || specs[1].Name != "custom-agent" {
		t.Fatalf("unexpected runtime container specs: %+v", specs)
	}

	// Helm 状态：含已完成一次性 Init + 已启动原生 Sidecar 的健康 Pod 必须显示 Running 而非 Completed / Init:x/y
	item := podToWorkloadItem(*pod, now)
	if item.Status != "Running" {
		t.Fatalf("expected Running status, got %q", item.Status)
	}
	if item.RestartCount != 6 {
		t.Fatalf("expected RestartCount=6, got %d", item.RestartCount)
	}

	// 原生 Sidecar 尚未通过 startupProbe (started=false) 时应显示 Init:0/2
	podStarting := pod.DeepCopy()
	podStarting.Status.InitContainerStatuses[0].Started = &startedFalse
	if got := podStatusString(podStarting); got != "Init:0/2" {
		t.Fatalf("expected Init:0/2 when sidecar started=false, got %q", got)
	}

	// 业务主容器仍在 Running 时，原生 Sidecar 若以 ExitCode=0 退出（正在等待重启），不可误判为已完成初始化
	sidecarExited0 := pod.DeepCopy()
	sidecarExited0.Status.InitContainerStatuses[0].Started = &startedFalse
	sidecarExited0.Status.InitContainerStatuses[0].Ready = false
	sidecarExited0.Status.InitContainerStatuses[0].State = corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"},
	}
	if got := podStatusString(sidecarExited0); got != "Init:ExitCode:0" {
		t.Fatalf("expected Init:ExitCode:0 when sidecar exited 0 while app is Running, got %q", got)
	}

	// Job Pod 主容器 Completed 后原生 Sidecar 因 SIGTERM (143) 退出应显示 Succeeded
	jobPod := pod.DeepCopy()
	jobPod.Status.Phase = corev1.PodSucceeded
	jobPod.Status.InitContainerStatuses[0].State = corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{ExitCode: 143, Signal: 15},
	}
	jobPod.Status.ContainerStatuses[0].State = corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"},
	}
	if got := podStatusString(jobPod); got != "Succeeded" {
		t.Fatalf("expected Succeeded for completed job with SIGTERM sidecar, got %q", got)
	}

	t.Run("sidecar started but not ready", func(t *testing.T) {
		unready := pod.DeepCopy()
		unready.Status.InitContainerStatuses[0].Ready = false
		if got := podStatusString(unready); got != "NotReady" {
			t.Fatalf("expected NotReady when started sidecar is not ready, got %q", got)
		}
	})

	t.Run("job completion before phase catches up", func(t *testing.T) {
		completing := jobPod.DeepCopy()
		completing.Status.Phase = corev1.PodRunning
		if got := podStatusString(completing); got != "Completed" {
			t.Fatalf("expected Completed when app is done and sidecar received SIGTERM, got %q", got)
		}
	})

	t.Run("succeeded phase does not mask sidecar failure", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			terminated *corev1.ContainerStateTerminated
			want       string
		}{
			{name: "error", terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}, want: "Init:Error"},
			{name: "completed reason with failure exit", terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Completed"}, want: "Init:Completed"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				failed := jobPod.DeepCopy()
				failed.Status.InitContainerStatuses[0].State = corev1.ContainerState{Terminated: tc.terminated}
				if got := podStatusString(failed); got != tc.want {
					t.Fatalf("expected %q for abnormal sidecar termination, got %q", tc.want, got)
				}
			})
		}
	})

	t.Run("explicit known native sidecar name", func(t *testing.T) {
		knownSidecar := pod.DeepCopy()
		knownSidecar.Spec.InitContainers[0].Name = "istio-proxy"
		if got := selectBusinessContainerName(knownSidecar, "istio-proxy"); got != "istio-proxy" {
			t.Fatalf("expected explicitly requested native sidecar istio-proxy, got %q", got)
		}
	})

	// OOM 预检查与容器选择：显式指定原生 Sidecar（包括知名基础设施命名）可命中其状态，默认则选主业务容器
	if got := selectBusinessContainerName(pod, "custom-agent"); got != "custom-agent" {
		t.Fatalf("expected custom-agent when explicitly requested, got %q", got)
	}
	if got := selectBusinessContainerName(pod, ""); got != "order-svc" {
		t.Fatalf("expected order-svc by default, got %q", got)
	}
	reason := podNotDumpableReason(pod, &OOMLogEntry{
		Container:       "custom-agent",
		FromHook:        true,
		HookContainerID: "containerd://sidecar-1",
		Timestamp:       now.Add(-1 * time.Minute),
	})
	if reason != "" {
		t.Fatalf("expected empty skip reason for running native sidecar OOM, got %q", reason)
	}

	// AI Agent Pod 裁剪：必须包含 InitContainerStatuses 与 InitContainers 资源配额
	trimmed := trimPodForAgent(pod)
	ctns, ok := trimmed["containers"].([]map[string]any)
	if !ok || len(ctns) != 3 {
		t.Fatalf("expected 3 containers in trimPodForAgent, got %#v", trimmed["containers"])
	}
	if ctns[0]["name"] != "custom-agent" || ctns[0]["isSidecar"] != true || ctns[0]["started"] != true {
		t.Fatalf("unexpected sidecar entry in trimPodForAgent: %#v", ctns[0])
	}
	resMap, ok := trimmed["resources"].(map[string]any)
	if !ok || resMap["custom-agent"] == nil || resMap["order-svc"] == nil {
		t.Fatalf("expected resources to include both sidecar and app container: %#v", trimmed["resources"])
	}
}
