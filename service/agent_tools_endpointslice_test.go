package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

func TestEndpointSliceNormalizeListAndGet(t *testing.T) {
	for _, raw := range []string{"endpointslice", "EndpointSlices"} {
		kind, perm, namespaced, err := normalizeAgentK8sKind(raw)
		if err != nil || kind != "endpointslice" || perm != "service.read" || !namespaced {
			t.Fatalf("normalizeAgentK8sKind(%q) = (%q, %q, %v, %v)", raw, kind, perm, namespaced, err)
		}
	}

	readyTrue, readyFalse, termTrue := true, false, true
	portName, portNum, proto := "http", int32(8080), corev1.ProtocolTCP
	created := metav1.NewTime(time.Now().Add(-5 * time.Minute))

	objs := make([]runtime.Object, 0, 56)
	objs = append(objs, &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "api-abcde",
			Namespace:         "prod",
			Labels:            map[string]string{discoveryv1.LabelServiceName: "api"},
			CreationTimestamp: created,
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Ports:       []discoveryv1.EndpointPort{{Name: &portName, Port: &portNum, Protocol: &proto}},
		Endpoints: []discoveryv1.Endpoint{
			{
				Addresses:  []string{"10.0.0.1"},
				Conditions: discoveryv1.EndpointConditions{Ready: &readyTrue},
				TargetRef:  &corev1.ObjectReference{Name: "api-pod-1"},
			},
			{
				Addresses:  []string{"10.0.0.2"},
				Conditions: discoveryv1.EndpointConditions{Ready: &readyFalse},
				TargetRef:  &corev1.ObjectReference{Name: "api-pod-2"},
			},
			{
				Addresses:  []string{"10.0.0.3"},
				Conditions: discoveryv1.EndpointConditions{Ready: &readyFalse, Terminating: &termTrue},
				TargetRef:  &corev1.ObjectReference{Name: "api-pod-3"},
			},
		},
	})
	for i := 0; i < 55; i++ {
		objs = append(objs, &discoveryv1.EndpointSlice{
			ObjectMeta: metav1.ObjectMeta{
				Name:      fmt.Sprintf("svc-%02d", i),
				Namespace: "default",
				Labels:    map[string]string{discoveryv1.LabelServiceName: "other"},
			},
			AddressType: discoveryv1.AddressTypeIPv4,
		})
	}
	client := fake.NewSimpleClientset(objs...)
	ctx := context.Background()

	// List filtered by service label
	items, err := listK8sResourceSummaries(ctx, client, nil, "endpointslice", "service.read", true, "prod", "kubernetes.io/service-name=api")
	if err != nil {
		t.Fatalf("list endpointslice failed: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	got := items[0]
	if got["name"] != "api-abcde" || got["namespace"] != "prod" || got["address_type"] != "IPv4" || got["service"] != "api" {
		t.Fatalf("unexpected metadata: %+v", got)
	}
	if got["ready_count"] != 1 || got["not_ready_count"] != 2 || got["terminating_count"] != 1 {
		t.Fatalf("unexpected counts: %+v", got)
	}
	if got["age"] == "" {
		t.Fatalf("expected non-empty age: %+v", got)
	}
	if ports, ok := got["ports"].([]string); !ok || len(ports) != 1 || ports[0] != "http:8080/TCP" {
		t.Fatalf("unexpected ports: %#v", got["ports"])
	}
	if eps, ok := got["endpoints"].([]string); !ok || len(eps) != 3 {
		t.Fatalf("unexpected endpoints: %#v", got["endpoints"])
	}

	// List cap at 50 items
	capped, err := listK8sResourceSummaries(ctx, client, nil, "endpointslice", "service.read", true, "", "")
	if err != nil {
		t.Fatalf("list all endpointslices failed: %v", err)
	}
	if len(capped) != k8sResourceListLimit {
		t.Fatalf("expected cap %d, got %d", k8sResourceListLimit, len(capped))
	}

	// Detail get
	detail, err := getK8sResourceDetail(ctx, client, nil, "endpointslice", "prod", "api-abcde")
	if err != nil {
		t.Fatalf("get endpointslice failed: %v", err)
	}
	if detail["kind"] != "EndpointSlice" || detail["service"] != "api" || detail["ready_count"] != 1 {
		t.Fatalf("unexpected detail: %+v", detail)
	}
}
