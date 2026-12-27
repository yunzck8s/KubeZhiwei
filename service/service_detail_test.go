package service

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// TestGetServiceDetail_WithEndpoints 有同名 Endpoints：两者都返回
func TestGetServiceDetail_WithEndpoints(t *testing.T) {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "ops"},
		Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}},
	}
	ep := &corev1.Endpoints{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "ops"},
		Subsets: []corev1.EndpointSubset{{
			Addresses: []corev1.EndpointAddress{{IP: "10.0.0.1"}},
			Ports:     []corev1.EndpointPort{{Port: 8080}},
		}},
	}
	client := fake.NewSimpleClientset(svc, ep)

	data, err := Servicev1.GetServiceDetail(client, "ops", "web")
	if err != nil {
		t.Fatalf("GetServiceDetail 失败: %v", err)
	}
	if data.Service == nil || data.Service.Name != "web" {
		t.Fatalf("Service 返回异常: %+v", data.Service)
	}
	if data.Endpoints == nil {
		t.Fatal("Endpoints 不应为 null")
	}
	if len(data.Endpoints.Subsets) != 1 || data.Endpoints.Subsets[0].Addresses[0].IP != "10.0.0.1" {
		t.Errorf("Endpoints 内容异常: %+v", data.Endpoints)
	}
}

// TestGetServiceDetail_NoEndpoints 无同名 Endpoints：endpoints 为 null 且不报错
func TestGetServiceDetail_NoEndpoints(t *testing.T) {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "ops"},
		Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}},
	}
	client := fake.NewSimpleClientset(svc)

	data, err := Servicev1.GetServiceDetail(client, "ops", "web")
	if err != nil {
		t.Fatalf("无 Endpoints 不应报错: %v", err)
	}
	if data.Service == nil || data.Service.Name != "web" {
		t.Fatalf("Service 返回异常: %+v", data.Service)
	}
	if data.Endpoints != nil {
		t.Errorf("Endpoints 应为 null, got %+v", data.Endpoints)
	}
}

// TestGetServiceDetail_NotFound Service 不存在返回错误
func TestGetServiceDetail_NotFound(t *testing.T) {
	client := fake.NewSimpleClientset()
	if _, err := Servicev1.GetServiceDetail(client, "ops", "no-such"); err == nil {
		t.Fatal("Service 不存在应返回错误")
	}
}
