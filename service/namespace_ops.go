package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
)

// 本文件仅为 namespace 服务追加创建/删除，不改动 namespace.go 的 GetNamespaces。

// protectedNamespaces 受保护的系统命名空间，禁止通过 API 删除
var protectedNamespaces = map[string]bool{
	"kube-system":     true,
	"kube-public":     true,
	"kube-node-lease": true,
	"default":         true,
}

// ErrInvalidNamespaceName 命名空间名称非法（控制器据此返回 400）
var ErrInvalidNamespaceName = errors.New("命名空间名称非法")

// ErrProtectedNamespace 删除受保护的系统命名空间（控制器据此返回 400）
var ErrProtectedNamespace = errors.New("禁止删除系统命名空间")

// CreateNamespace 创建命名空间：name 必填且须符合 RFC1123 label 规范，labels 可选
func (n *namespace) CreateNamespace(client kubernetes.Interface, name string, labels map[string]string) error {
	if name == "" {
		return fmt.Errorf("%w: 名称不能为空", ErrInvalidNamespaceName)
	}
	if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
		return fmt.Errorf("%w: %q 不符合 RFC1123 label 规范: %s", ErrInvalidNamespaceName, name, strings.Join(errs, "; "))
	}
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: labels,
		},
	}
	if _, err := client.CoreV1().Namespaces().Create(context.TODO(), ns, metav1.CreateOptions{}); err != nil {
		logger.Error(errors.New("创建命名空间失败, " + err.Error()))
		return errors.New("创建命名空间失败, " + err.Error())
	}
	return nil
}

// DeleteNamespace 删除命名空间；系统命名空间与 KubeZhiwei 自身运行命名空间保护性拒绝
func (n *namespace) DeleteNamespace(client kubernetes.Interface, name string) error {
	if protectedNamespaces[name] {
		return fmt.Errorf("%w: %s 是系统保留命名空间", ErrProtectedNamespace, name)
	}
	if selfNS := detectExplicitSelfNamespace(); selfNS != "" && name == selfNS {
		return fmt.Errorf("%w: %s 是 KubeZhiwei 自身运行命名空间", ErrProtectedNamespace, name)
	}
	policy := metav1.DeletePropagationBackground
	if err := client.CoreV1().Namespaces().Delete(context.TODO(), name, metav1.DeleteOptions{PropagationPolicy: &policy}); err != nil {
		logger.Error(errors.New("删除命名空间失败, " + err.Error()))
		return errors.New("删除命名空间失败, " + err.Error())
	}
	return nil
}
