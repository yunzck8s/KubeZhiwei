package service

import (
	"testing"

	nwv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestIngressDetailAndDelete(t *testing.T) {
	className := "nginx"
	ing := &nwv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web-ing",
			Namespace: "prod",
		},
		Spec: nwv1.IngressSpec{
			IngressClassName: &className,
		},
	}
	client := fake.NewSimpleClientset(ing)

	got, err := Ingress.GetIngressDetail(client, "web-ing", "prod")
	if err != nil {
		t.Fatalf("GetIngressDetail unexpected error: %v", err)
	}
	if got.Name != "web-ing" || got.Namespace != "prod" {
		t.Fatalf("unexpected ingress: %+v", got)
	}

	if _, err := Ingress.GetIngressDetail(client, "non-existent", "prod"); err == nil {
		t.Fatal("expected error for non-existent ingress, got nil")
	}

	if err := Ingress.DeleteIngress(client, "web-ing", "prod"); err != nil {
		t.Fatalf("DeleteIngress unexpected error: %v", err)
	}

	if _, err := Ingress.GetIngressDetail(client, "web-ing", "prod"); err == nil {
		t.Fatal("expected ingress to be deleted")
	}

	if err := Ingress.DeleteIngress(client, "web-ing", "prod"); err == nil {
		t.Fatal("expected error when deleting non-existent ingress, got nil")
	}
}
