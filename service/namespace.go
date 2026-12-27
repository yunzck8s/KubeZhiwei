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

// Namespace 命名空间列表服务
var Namespace namespace

type namespace struct{}

// NamespacesResp 命名空间列表响应
type NamespacesResp struct {
	Items []corev1.Namespace `json:"items"`
	Total int                `json:"total"`
}

// GetNamespaces 获取命名空间列表
func (n *namespace) GetNamespaces(client *kubernetes.Clientset, filterName string, limit, page int) (*NamespacesResp, error) {
	items, err := listFromListerOrAPI(nil, "", client, InformerNamespaces,
		func(l *ClusterListers) ([]*corev1.Namespace, error) {
			return l.Namespaces.List(labels.Everything())
		},
		func(ctx context.Context) ([]corev1.Namespace, error) {
			nsList, err := client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return nsList.Items, nil
		},
	)
	if err != nil {
		logger.Error(errors.New("获取命名空间列表失败, " + err.Error()))
		return nil, errors.New("获取命名空间列表失败, " + err.Error())
	}
	selectableData := &dataSelector{
		GenericDataList: n.toCells(items),
		dataSelectQuery: &DataSelectQuery{
			FilterQuery:   &FilterQuery{Name: filterName},
			PaginateQuery: &PaginateQuery{Limit: limit, Page: page},
		},
	}
	filtered := selectableData.Filter()
	total := len(filtered.GenericDataList)
	data := filtered.Sort().Paginate()

	return &NamespacesResp{Items: n.fromCells(data.GenericDataList), Total: total}, nil
}

func (n *namespace) toCells(std []corev1.Namespace) []DataCell {
	cells := make([]DataCell, len(std))
	for i := range std {
		cells[i] = namespaceCell(std[i])
	}
	return cells
}

func (n *namespace) fromCells(cells []DataCell) []corev1.Namespace {
	nss := make([]corev1.Namespace, len(cells))
	for i := range cells {
		nss[i] = corev1.Namespace(cells[i].(namespaceCell))
	}
	return nss
}
