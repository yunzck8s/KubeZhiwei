package service

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func newTestDeploymentClient() *fake.Clientset {
	return fake.NewSimpleClientset(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
		},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: "demo",
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("250m"),
									corev1.ResourceMemory: resource.MustParse("256Mi"),
								},
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("500m"),
									corev1.ResourceMemory: resource.MustParse("512Mi"),
								},
							},
						},
					},
				},
			},
		},
	})
}

func TestBatchUpdateDeploymentDeletesEmptyMemoryResourceFields(t *testing.T) {
	client := newTestDeploymentClient()

	updates := map[string]interface{}{
		"resources": map[string]interface{}{
			"rmem": "",
			"lmem": "",
		},
	}
	if err := Deployment.BatchUpdateDeployment(client, "demo", "default", updates); err != nil {
		t.Fatalf("BatchUpdateDeployment() error = %v", err)
	}

	got, err := client.AppsV1().Deployments("default").Get(context.TODO(), "demo", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get updated deployment error = %v", err)
	}
	resources := got.Spec.Template.Spec.Containers[0].Resources

	if _, ok := resources.Requests[corev1.ResourceMemory]; ok {
		t.Fatal("memory request was not deleted")
	}
	if _, ok := resources.Limits[corev1.ResourceMemory]; ok {
		t.Fatal("memory limit was not deleted")
	}
	if _, ok := resources.Requests[corev1.ResourceCPU]; !ok {
		t.Fatal("cpu request should be preserved")
	}
	if _, ok := resources.Limits[corev1.ResourceCPU]; !ok {
		t.Fatal("cpu limit should be preserved")
	}
}

// 契约：缺省 = 不变，空串 = 删除。本用例守住「缺省」这一侧。
func TestBatchUpdateDeploymentOmittedResourceFieldsUnchanged(t *testing.T) {
	client := newTestDeploymentClient()

	updates := map[string]interface{}{
		"resources": map[string]interface{}{
			"rcpu": "300m",
		},
	}
	if err := Deployment.BatchUpdateDeployment(client, "demo", "default", updates); err != nil {
		t.Fatalf("BatchUpdateDeployment() error = %v", err)
	}

	got, err := client.AppsV1().Deployments("default").Get(context.TODO(), "demo", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get updated deployment error = %v", err)
	}
	resources := got.Spec.Template.Spec.Containers[0].Resources

	if q := resources.Requests[corev1.ResourceCPU]; q.String() != "300m" {
		t.Fatalf("cpu request = %s, want 300m", q.String())
	}
	if q := resources.Requests[corev1.ResourceMemory]; q.String() != "256Mi" {
		t.Fatalf("memory request = %s, want unchanged 256Mi", q.String())
	}
	if q := resources.Limits[corev1.ResourceCPU]; q.String() != "500m" {
		t.Fatalf("cpu limit = %s, want unchanged 500m", q.String())
	}
	if q := resources.Limits[corev1.ResourceMemory]; q.String() != "512Mi" {
		t.Fatalf("memory limit = %s, want unchanged 512Mi", q.String())
	}
}

func TestGetSchedulableNodes_FiltersTaintedAndUnschedulable(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-ready-1"},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-tainted"},
			Spec: corev1.NodeSpec{
				Taints: []corev1.Taint{
					{Key: "kubea.io/retired", Value: "true", Effect: corev1.TaintEffectNoSchedule},
				},
			},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-cordoned"},
			Spec: corev1.NodeSpec{
				Unschedulable: true,
			},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-ready-2"},
		},
	)

	got, err := Deployment.GetSchedulableNodes(client)
	if err != nil {
		t.Fatalf("GetSchedulableNodes() error = %v", err)
	}
	want := []string{"node-ready-1", "node-ready-2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("GetSchedulableNodes() = %v, want %v", got, want)
	}
}

func TestSetDeploymentNodeAffinity_MultiNodeAndPreservesPodAffinity(t *testing.T) {
	existingPodAntiAffinity := &corev1.PodAntiAffinity{
		PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{
			{
				Weight: 100,
				PodAffinityTerm: corev1.PodAffinityTerm{
					TopologyKey: corev1.LabelHostname,
				},
			},
		},
	}
	existingPreferred := []corev1.PreferredSchedulingTerm{
		{
			Weight: 50,
			Preference: corev1.NodeSelectorTerm{
				MatchExpressions: []corev1.NodeSelectorRequirement{
					{
						Key:      "zone",
						Operator: corev1.NodeSelectorOpIn,
						Values:   []string{"az1"},
					},
				},
			},
		},
	}

	client := fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-a"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-b"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-c"}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default"},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Affinity: &corev1.Affinity{
							PodAntiAffinity: existingPodAntiAffinity,
							NodeAffinity: &corev1.NodeAffinity{
								PreferredDuringSchedulingIgnoredDuringExecution: existingPreferred,
							},
						},
					},
				},
			},
		},
	)

	applied, err := Deployment.SetDeploymentNodeAffinity(client, "demo", "default", []string{"node-a, node-b", "node-a", "node-c"})
	if err != nil {
		t.Fatalf("SetDeploymentNodeAffinity() error = %v", err)
	}
	wantNodes := []string{"node-a", "node-b", "node-c"}
	if !reflect.DeepEqual(applied, wantNodes) {
		t.Fatalf("applied = %v, want %v", applied, wantNodes)
	}

	dep, err := client.AppsV1().Deployments("default").Get(context.TODO(), "demo", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment error = %v", err)
	}
	aff := dep.Spec.Template.Spec.Affinity
	if aff == nil || aff.NodeAffinity == nil || aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		t.Fatal("RequiredDuringSchedulingIgnoredDuringExecution was not set")
	}
	terms := aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	if len(terms) != 1 || len(terms[0].MatchExpressions) != 1 {
		t.Fatalf("unexpected NodeSelectorTerms: %+v", terms)
	}
	expr := terms[0].MatchExpressions[0]
	if expr.Key != corev1.LabelHostname || expr.Operator != corev1.NodeSelectorOpIn || !reflect.DeepEqual(expr.Values, wantNodes) {
		t.Fatalf("unexpected MatchExpression: %+v", expr)
	}
	if aff.PodAntiAffinity == nil || len(aff.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution) != 1 {
		t.Fatal("existing PodAntiAffinity was overwritten")
	}
	if len(aff.NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution) != 1 {
		t.Fatal("existing PreferredDuringSchedulingIgnoredDuringExecution was overwritten")
	}

	// 再次设置应全量覆盖为 [node-b]
	applied2, err := Deployment.SetDeploymentNodeAffinity(client, "demo", "default", []string{"node-b"})
	if err != nil {
		t.Fatalf("second SetDeploymentNodeAffinity() error = %v", err)
	}
	if !reflect.DeepEqual(applied2, []string{"node-b"}) {
		t.Fatalf("applied2 = %v, want [node-b]", applied2)
	}
	dep2, err := client.AppsV1().Deployments("default").Get(context.TODO(), "demo", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment error = %v", err)
	}
	gotValues := dep2.Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0].Values
	if !reflect.DeepEqual(gotValues, []string{"node-b"}) {
		t.Fatalf("updated values = %v, want [node-b]", gotValues)
	}
}

func TestSetDeploymentNodeAffinity_RejectsInvalidNodesAtomically(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-ok"}},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-taint"},
			Spec: corev1.NodeSpec{
				Taints: []corev1.Taint{
					{Key: "dedicated", Value: "gpu", Effect: corev1.TaintEffectNoSchedule},
				},
			},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-unsched"},
			Spec: corev1.NodeSpec{
				Unschedulable: true,
			},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default"},
		},
	)

	// 空节点列表校验
	if _, err := Deployment.SetDeploymentNodeAffinity(client, "demo", "default", []string{" , "}); err == nil {
		t.Fatal("expected error for empty node list, got nil")
	} else {
		var valErr *AffinityValidationError
		if !errors.As(err, &valErr) {
			t.Fatalf("expected *AffinityValidationError, got %T: %v", err, err)
		}
	}

	// 包含合法节点与非法节点时原子拒绝，不修改 Deployment
	_, err := Deployment.SetDeploymentNodeAffinity(client, "demo", "default", []string{"node-ok", "node-missing", "node-taint", "node-unsched"})
	if err == nil {
		t.Fatal("expected error for invalid target nodes, got nil")
	}
	var valErr *AffinityValidationError
	if !errors.As(err, &valErr) {
		t.Fatalf("expected *AffinityValidationError, got %T: %v", err, err)
	}
	for _, substr := range []string{"node-missing", "node-taint", "node-unsched"} {
		if !strings.Contains(valErr.Error(), substr) {
			t.Fatalf("error message %q does not contain %q", valErr.Error(), substr)
		}
	}

	dep, err := client.AppsV1().Deployments("default").Get(context.TODO(), "demo", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment error = %v", err)
	}
	if dep.Spec.Template.Spec.Affinity != nil {
		t.Fatalf("Deployment Affinity should remain nil on validation failure, got %+v", dep.Spec.Template.Spec.Affinity)
	}
}

func TestRemoveDeploymentNodeAffinity_PartialAndFull(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-a"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-b"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-c"}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default"},
		},
	)

	if _, err := Deployment.SetDeploymentNodeAffinity(client, "demo", "default", []string{"node-a", "node-b", "node-c"}); err != nil {
		t.Fatalf("SetDeploymentNodeAffinity() error = %v", err)
	}

	// 1. 移除单个节点 node-b，保留 [node-a, node-c]
	remaining, err := Deployment.RemoveDeploymentNodeAffinity(client, "demo", "default", []string{"node-b"})
	if err != nil {
		t.Fatalf("RemoveDeploymentNodeAffinity(partial) error = %v", err)
	}
	wantRemaining := []string{"node-a", "node-c"}
	if !reflect.DeepEqual(remaining, wantRemaining) {
		t.Fatalf("remaining = %v, want %v", remaining, wantRemaining)
	}

	dep, err := client.AppsV1().Deployments("default").Get(context.TODO(), "demo", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment error = %v", err)
	}
	gotValues := dep.Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0].Values
	if !reflect.DeepEqual(gotValues, wantRemaining) {
		t.Fatalf("persisted values = %v, want %v", gotValues, wantRemaining)
	}

	// 2. 移除剩余全部节点 [node-a, node-c]，Affinity 应自动收敛为 nil
	remaining2, err := Deployment.RemoveDeploymentNodeAffinity(client, "demo", "default", []string{"node-a, node-c"})
	if err != nil {
		t.Fatalf("RemoveDeploymentNodeAffinity(all remaining) error = %v", err)
	}
	if len(remaining2) != 0 {
		t.Fatalf("remaining2 = %v, want empty", remaining2)
	}
	dep2, err := client.AppsV1().Deployments("default").Get(context.TODO(), "demo", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment error = %v", err)
	}
	if dep2.Spec.Template.Spec.Affinity != nil {
		t.Fatalf("Affinity should be nil when all rules are removed, got %+v", dep2.Spec.Template.Spec.Affinity)
	}

	// 3. 当存在 PodAntiAffinity 时不传节点全量取消 NodeAffinity，应保留 PodAntiAffinity
	dep2.Spec.Template.Spec.Affinity = &corev1.Affinity{
		PodAntiAffinity: &corev1.PodAntiAffinity{},
	}
	if _, err := client.AppsV1().Deployments("default").Update(context.TODO(), dep2, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("Update deployment error = %v", err)
	}
	if _, err := Deployment.SetDeploymentNodeAffinity(client, "demo", "default", []string{"node-a"}); err != nil {
		t.Fatalf("SetDeploymentNodeAffinity() error = %v", err)
	}
	remaining3, err := Deployment.RemoveDeploymentNodeAffinity(client, "demo", "default", nil)
	if err != nil {
		t.Fatalf("RemoveDeploymentNodeAffinity(nil) error = %v", err)
	}
	if len(remaining3) != 0 {
		t.Fatalf("remaining3 = %v, want empty", remaining3)
	}
	dep3, err := client.AppsV1().Deployments("default").Get(context.TODO(), "demo", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment error = %v", err)
	}
	if dep3.Spec.Template.Spec.Affinity == nil || dep3.Spec.Template.Spec.Affinity.PodAntiAffinity == nil {
		t.Fatal("PodAntiAffinity should be preserved when removing NodeAffinity")
	}
	if dep3.Spec.Template.Spec.Affinity.NodeAffinity != nil {
		t.Fatalf("NodeAffinity should be nil, got %+v", dep3.Spec.Template.Spec.Affinity.NodeAffinity)
	}
}

func TestCreateDeployment_ContainerPortAndHostNetworkDNSPolicy(t *testing.T) {
	client := fake.NewSimpleClientset()

	// 1. 自定义端口 8080 + HostNetwork=true 且未指定 DNSPolicy -> 自动设为 ClusterFirstWithHostNet
	err := Deployment.CreateDeployment(client, &DeployCreate{
		Name:          "web-hostnet",
		Namespace:     "default",
		Replicas:      2,
		Image:         "nginx:1.25",
		Label:         map[string]string{"app": "web-hostnet"},
		Cpu:           "500m",
		Memory:        "512Mi",
		ContainerPort: 8080,
		HealthCheck:   true,
		HealthPath:    "/healthz",
		HostNetwork:   true,
	})
	if err != nil {
		t.Fatalf("CreateDeployment(web-hostnet) error = %v", err)
	}

	got, err := client.AppsV1().Deployments("default").Get(context.TODO(), "web-hostnet", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get(web-hostnet) error = %v", err)
	}
	podSpec := got.Spec.Template.Spec
	if !podSpec.HostNetwork {
		t.Fatal("want HostNetwork = true, got false")
	}
	if podSpec.DNSPolicy != corev1.DNSClusterFirstWithHostNet {
		t.Fatalf("DNSPolicy = %q, want %q", podSpec.DNSPolicy, corev1.DNSClusterFirstWithHostNet)
	}
	if len(podSpec.Containers) != 1 || len(podSpec.Containers[0].Ports) != 1 {
		t.Fatalf("unexpected containers/ports: %+v", podSpec.Containers)
	}
	if gotPort := podSpec.Containers[0].Ports[0].ContainerPort; gotPort != 8080 {
		t.Fatalf("ContainerPort = %d, want 8080", gotPort)
	}
	if gotProbePort := podSpec.Containers[0].ReadinessProbe.HTTPGet.Port.IntVal; gotProbePort != 8080 {
		t.Fatalf("ReadinessProbe Port = %d, want 8080", gotProbePort)
	}

	// 2. ContainerPort <= 0 回退为 80，显式指定 DNSPolicy=Default
	err = Deployment.CreateDeployment(client, &DeployCreate{
		Name:          "web-default",
		Namespace:     "default",
		Replicas:      1,
		Image:         "nginx:1.25",
		Label:         map[string]string{"app": "web-default"},
		Cpu:           "250m",
		Memory:        "256Mi",
		ContainerPort: 0,
		HostNetwork:   false,
		DNSPolicy:     "Default",
	})
	if err != nil {
		t.Fatalf("CreateDeployment(web-default) error = %v", err)
	}

	got2, err := client.AppsV1().Deployments("default").Get(context.TODO(), "web-default", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get(web-default) error = %v", err)
	}
	if got2.Spec.Template.Spec.HostNetwork {
		t.Fatal("want HostNetwork = false, got true")
	}
	if got2.Spec.Template.Spec.DNSPolicy != corev1.DNSDefault {
		t.Fatalf("DNSPolicy = %q, want %q", got2.Spec.Template.Spec.DNSPolicy, corev1.DNSDefault)
	}
	if gotPort := got2.Spec.Template.Spec.Containers[0].Ports[0].ContainerPort; gotPort != 80 {
		t.Fatalf("fallback ContainerPort = %d, want 80", gotPort)
	}
}

func TestCreateDeployment_HostPortGatedByHostNetwork(t *testing.T) {
	client := fake.NewSimpleClientset()

	cases := []struct {
		name              string
		containerPort     int32
		hostNetwork       bool
		hostPort          bool
		wantContainerPort int32
		wantHostPort      int32
	}{
		{
			name:              "hostnet-with-hostport",
			containerPort:     18080,
			hostNetwork:       true,
			hostPort:          true,
			wantContainerPort: 18080,
			wantHostPort:      18080,
		},
		{
			name:              "hostnet-without-hostport",
			containerPort:     18080,
			hostNetwork:       true,
			hostPort:          false,
			wantContainerPort: 18080,
			wantHostPort:      0,
		},
		{
			name:              "no-hostnet-ignores-hostport",
			containerPort:     18080,
			hostNetwork:       false,
			hostPort:          true,
			wantContainerPort: 18080,
			wantHostPort:      0,
		},
		{
			name:              "hostnet-default-port-80-syncs-hostport",
			containerPort:     0,
			hostNetwork:       true,
			hostPort:          true,
			wantContainerPort: 80,
			wantHostPort:      80,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Deployment.CreateDeployment(client, &DeployCreate{
				Name:          tc.name,
				Namespace:     "default",
				Replicas:      1,
				Image:         "nginx:1.25",
				Label:         map[string]string{"app": tc.name},
				Cpu:           "100m",
				Memory:        "128Mi",
				ContainerPort: tc.containerPort,
				HostNetwork:   tc.hostNetwork,
				HostPort:      tc.hostPort,
			})
			if err != nil {
				t.Fatalf("CreateDeployment(%s) error = %v", tc.name, err)
			}
			got, err := client.AppsV1().Deployments("default").Get(context.TODO(), tc.name, metav1.GetOptions{})
			if err != nil {
				t.Fatalf("Get(%s) error = %v", tc.name, err)
			}
			port := got.Spec.Template.Spec.Containers[0].Ports[0]
			if port.ContainerPort != tc.wantContainerPort {
				t.Fatalf("ContainerPort = %d, want %d", port.ContainerPort, tc.wantContainerPort)
			}
			if port.HostPort != tc.wantHostPort {
				t.Fatalf("HostPort = %d, want %d", port.HostPort, tc.wantHostPort)
			}
		})
	}
}
