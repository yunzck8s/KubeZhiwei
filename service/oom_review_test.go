package service

import (
	"context"
	"errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"strings"
	"testing"
)

func TestOOMNativeMultiContainerHook(t *testing.T) {
	p := nativeWebhookFixture(t)
	p.Annotations = map[string]string{"kubea.io/oom-native": "java"}
	p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: "second"}, corev1.Container{Name: heapCollector})
	for _, name := range []string{"java", "second", "unknown", "", heapCollector} {
		got := validNativeHookContainer(p, name, selectBusinessContainerName(p, name))
		if got != (name == "java" || name == "second") {
			t.Errorf("name %q accepted=%v", name, got)
		}
	}
}

func TestOOMRestartSurfacesAPIErrors(t *testing.T) {
	for _, verb := range []string{"get", "delete"} {
		p := newWindowTestPod("order-2", "order-7d9f8c6b5", "order:v1")
		p.Status.PodIP = "10.0.0.2"
		c := fake.NewSimpleClientset(p)
		failed := false
		c.PrependReactor(verb, "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			if failed {
				return false, nil, nil
			}
			failed = true
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "pods"}, p.Name, errors.New("changed"))
		})
		if err := restartOOMPod(context.Background(), c, p); err == nil {
			t.Errorf("%s conflict must be returned", verb)
		}
		if _, err := c.CoreV1().Pods(p.Namespace).Get(context.Background(), p.Name, metav1.GetOptions{}); err != nil {
			t.Errorf("%s conflict must leave the Pod in place: %v", verb, err)
		}
	}
}

func TestOOMExecOutputBound(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := &dumpOutput{cancel: cancel}
	if _, err := b.Write(make([]byte, 65537)); err == nil || ctx.Err() == nil || len(b.data) > 65536 {
		t.Fatal("unbounded exec output")
	}
}

func TestOOMClaimReadinessConflict(t *testing.T) {
	for _, scenario := range []string{"readiness", "winner", "replacement", "restart", "sidecar", "terminated", "persistent"} {
		t.Run(scenario, func(t *testing.T) {
			p := newWindowTestPod("order-2", "order-7d9f8c6b5", "order:v1")
			p.UID = "original"
			p.ResourceVersion = "11"
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "order", ContainerID: "abc", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
			p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "helper", ContainerID: "helper-id"}}
			next := p.DeepCopy()
			next.ResourceVersion = "12"
			next.Status.ContainerStatuses[0].Ready = false
			switch scenario {
			case "winner":
				next.Annotations = map[string]string{oomTaskAnnotation: "winner"}
			case "replacement":
				next.UID = "different"
			case "sidecar":
				next.Status.InitContainerStatuses[0].RestartCount++
			case "terminated":
				next.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
			case "restart":
				next.Status.ContainerStatuses[0].RestartCount++
			}
			c := fake.NewSimpleClientset(next)
			calls := 0
			c.PrependReactor("patch", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
				calls++
				if calls == 1 || scenario == "persistent" {
					return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "pods"}, p.Name, errors.New("changed"))
				}
				if !strings.Contains(string(a.(k8stesting.PatchAction).GetPatch()), `"resourceVersion":"12"`) {
					t.Fatal("stale revision")
				}
				return false, nil, nil
			})
			ok, err := claimQuarantine(context.Background(), c, p, "job")
			if scenario == "readiness" {
				if !ok || err != nil || calls != 2 {
					t.Fatalf("expected retry, got %v %v calls=%d", ok, err, calls)
				}
			} else if ok || err == nil || calls > 3 || (scenario != "persistent" && calls != 1) {
				t.Fatalf("unsafe retry %v %v calls=%d", ok, err, calls)
			}
		})
	}
}
