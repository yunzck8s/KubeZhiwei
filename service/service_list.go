package service

import (
	"context"
	"errors"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

// 本文件仅为 servicev1 追加只读列表能力，不改动 service/service.go 的 CreateService。

// ServicesResp Service 列表响应
type ServicesResp struct {
	Items []corev1.Service `json:"items"`
	Total int              `json:"total"`
}

// GetServices 获取 service 列表，支持过滤、排序、分页
func (s *servicev1) GetServices(client *kubernetes.Clientset, filterName, namespace string, limit, page int) (*ServicesResp, error) {
	items, err := listFromListerOrAPI(nil, "", client, InformerServices,
		func(l *ClusterListers) ([]*corev1.Service, error) {
			if namespace == "" {
				return l.Services.List(labels.Everything())
			}
			return l.Services.Services(namespace).List(labels.Everything())
		},
		func(ctx context.Context) ([]corev1.Service, error) {
			serviceList, err := client.CoreV1().Services(namespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return serviceList.Items, nil
		},
	)
	if err != nil {
		logger.Error(errors.New("获取Service列表失败, " + err.Error()))
		return nil, errors.New("获取Service列表失败, " + err.Error())
	}
	selectableData := &dataSelector{
		GenericDataList: s.toCells(items),
		dataSelectQuery: &DataSelectQuery{
			FilterQuery:   &FilterQuery{Name: filterName},
			PaginateQuery: &PaginateQuery{Limit: limit, Page: page},
		},
	}
	filtered := selectableData.Filter()
	total := len(filtered.GenericDataList)
	data := filtered.Sort().Paginate()

	return &ServicesResp{Items: s.fromCells(data.GenericDataList), Total: total}, nil
}

func (s *servicev1) toCells(std []corev1.Service) []DataCell {
	cells := make([]DataCell, len(std))
	for i := range std {
		cells[i] = serviceCell(std[i])
	}
	return cells
}

func (s *servicev1) fromCells(cells []DataCell) []corev1.Service {
	services := make([]corev1.Service, len(cells))
	for i := range cells {
		services[i] = corev1.Service(cells[i].(serviceCell))
	}
	return services
}
