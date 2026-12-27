package service

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// TestCreateNamespace 创建成功且 labels 落盘
func TestCreateNamespace(t *testing.T) {
	client := fake.NewSimpleClientset()
	labels := map[string]string{"env": "dev", "team": "infra"}
	if err := Namespace.CreateNamespace(client, "team-a", labels); err != nil {
		t.Fatalf("CreateNamespace 失败: %v", err)
	}
	ns, err := client.CoreV1().Namespaces().Get(context.TODO(), "team-a", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("创建后查询失败: %v", err)
	}
	if ns.Labels["env"] != "dev" || ns.Labels["team"] != "infra" {
		t.Errorf("labels 未落盘: %v", ns.Labels)
	}
}

// TestCreateNamespace_InvalidName 空名与非法名（非 RFC1123）返回 ErrInvalidNamespaceName
func TestCreateNamespace_InvalidName(t *testing.T) {
	client := fake.NewSimpleClientset()
	if err := Namespace.CreateNamespace(client, "", nil); !errors.Is(err, ErrInvalidNamespaceName) {
		t.Errorf("空名称应返回 ErrInvalidNamespaceName, got %v", err)
	}
	if err := Namespace.CreateNamespace(client, "Invalid_Name", nil); !errors.Is(err, ErrInvalidNamespaceName) {
		t.Errorf("非法名称应返回 ErrInvalidNamespaceName, got %v", err)
	}
}

// TestDeleteNamespace_Protected 四个系统命名空间保护性拒绝
func TestDeleteNamespace_Protected(t *testing.T) {
	client := fake.NewSimpleClientset()
	for _, name := range []string{"kube-system", "kube-public", "kube-node-lease", "default"} {
		if err := Namespace.DeleteNamespace(client, name); !errors.Is(err, ErrProtectedNamespace) {
			t.Errorf("删除 %s 应返回 ErrProtectedNamespace, got %v", name, err)
		}
	}
}

// TestDeleteNamespace_Normal 普通命名空间可删除
func TestDeleteNamespace_Normal(t *testing.T) {
	client := fake.NewSimpleClientset()
	if err := Namespace.CreateNamespace(client, "team-b", nil); err != nil {
		t.Fatalf("CreateNamespace 失败: %v", err)
	}
	if err := Namespace.DeleteNamespace(client, "team-b"); err != nil {
		t.Fatalf("DeleteNamespace 失败: %v", err)
	}
	if _, err := client.CoreV1().Namespaces().Get(context.TODO(), "team-b", metav1.GetOptions{}); err == nil {
		t.Error("删除后仍查询到命名空间")
	}
}

// TestDeleteNamespace_SelfProtected 独立运行命名空间 POD_NAMESPACE 保护性拒绝删除
func TestDeleteNamespace_SelfProtected(t *testing.T) {
	client := fake.NewSimpleClientset()
	if err := Namespace.CreateNamespace(client, "kubea-system", nil); err != nil {
		t.Fatalf("CreateNamespace 失败: %v", err)
	}
	t.Setenv("POD_NAMESPACE", "kubea-system")
	if err := Namespace.DeleteNamespace(client, "kubea-system"); !errors.Is(err, ErrProtectedNamespace) {
		t.Fatalf("删除 POD_NAMESPACE 自身命名空间应返回 ErrProtectedNamespace, got %v", err)
	}
	if _, err := client.CoreV1().Namespaces().Get(context.TODO(), "kubea-system", metav1.GetOptions{}); err != nil {
		t.Fatalf("自保护触发后 kubea-system 不应被删除: %v", err)
	}
}
