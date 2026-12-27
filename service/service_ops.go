package service

import (
	"context"
	"errors"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// 本文件仅为 servicev1 服务追加详情/删除，不改动 service.go 的 CreateService 与 service_list.go 的 GetServices。

// ServiceDetailResp Service 详情响应：原始 Service 对象 + 同名 Endpoints（不存在时为 null）
type ServiceDetailResp struct {
	Service   *corev1.Service   `json:"service"`
	Endpoints *corev1.Endpoints `json:"endpoints"`
}

// GetServiceDetail 获取 Service 详情；同名 Endpoints NotFound 时按 null 返回，不视为错误
func (s *servicev1) GetServiceDetail(client kubernetes.Interface, namespace, serviceName string) (*ServiceDetailResp, error) {
	svc, err := client.CoreV1().Services(namespace).Get(context.TODO(), serviceName, metav1.GetOptions{})
	if err != nil {
		logger.Error(errors.New("获取Service详情失败, " + err.Error()))
		return nil, errors.New("获取Service详情失败, " + err.Error())
	}
	ep, err := client.CoreV1().Endpoints(namespace).Get(context.TODO(), serviceName, metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			logger.Error(errors.New("获取Endpoints失败, " + err.Error()))
			return nil, errors.New("获取Endpoints失败, " + err.Error())
		}
		ep = nil
	}
	return &ServiceDetailResp{Service: svc, Endpoints: ep}, nil
}

// DeleteService 删除 Service
func (s *servicev1) DeleteService(client kubernetes.Interface, namespace, serviceName string) error {
	policy := metav1.DeletePropagationBackground
	if err := client.CoreV1().Services(namespace).Delete(context.TODO(), serviceName, metav1.DeleteOptions{PropagationPolicy: &policy}); err != nil {
		logger.Error(errors.New("删除Service失败, " + err.Error()))
		return errors.New("删除Service失败, " + err.Error())
	}
	return nil
}
