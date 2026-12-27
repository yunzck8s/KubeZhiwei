package controller

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestWorkloadScale(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"},
		Spec:       appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
	}
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod"},
		Spec:       appsv1.StatefulSetSpec{Replicas: int32Ptr(2)},
	}
	client := fake.NewSimpleClientset(dep, sts)

	if err := scaleWorkloadByKind(client, "deployment", "prod", "web", 4); err != nil {
		t.Fatalf("scaleWorkloadByKind deployment failed: %v", err)
	}
	gotDep, _ := client.AppsV1().Deployments("prod").Get(t.Context(), "web", metav1.GetOptions{})
	if gotDep.Spec.Replicas == nil || *gotDep.Spec.Replicas != 4 {
		t.Errorf("deployment replicas = %v, want 4", gotDep.Spec.Replicas)
	}

	if err := scaleWorkloadByKind(client, "statefulset", "prod", "db", 0); err != nil {
		t.Fatalf("scaleWorkloadByKind statefulset failed: %v", err)
	}
	gotSts, _ := client.AppsV1().StatefulSets("prod").Get(t.Context(), "db", metav1.GetOptions{})
	if gotSts.Spec.Replicas == nil || *gotSts.Spec.Replicas != 0 {
		t.Errorf("statefulset replicas = %v, want 0", gotSts.Spec.Replicas)
	}

	if err := scaleWorkloadByKind(client, "daemonset", "prod", "agent", 2); err == nil {
		t.Fatal("expected error for unsupported daemonset scale")
	}
}

func TestWorkloadRestart(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"},
	}
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod"},
	}
	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "prod"},
	}
	client := fake.NewSimpleClientset(dep, sts, ds)

	for _, tc := range []struct {
		kind string
		name string
	}{
		{"deployment", "web"},
		{"statefulset", "db"},
		{"daemonset", "agent"},
	} {
		if err := restartWorkloadByKind(client, tc.kind, "prod", tc.name); err != nil {
			t.Fatalf("restartWorkloadByKind(%s, %s) failed: %v", tc.kind, tc.name, err)
		}
	}

	gotDep, _ := client.AppsV1().Deployments("prod").Get(t.Context(), "web", metav1.GetOptions{})
	if gotDep.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] == "" {
		t.Error("deployment missing restartedAt annotation")
	}
	gotSts, _ := client.AppsV1().StatefulSets("prod").Get(t.Context(), "db", metav1.GetOptions{})
	if gotSts.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] == "" {
		t.Error("statefulset missing restartedAt annotation")
	}
	gotDs, _ := client.AppsV1().DaemonSets("prod").Get(t.Context(), "agent", metav1.GetOptions{})
	if gotDs.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] == "" {
		t.Error("daemonset missing restartedAt annotation")
	}
}
