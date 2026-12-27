package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/wonderivan/logger"
	nwv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Ingress Ingress 列表服务（仅新增；service/ingress.go 的 HasIngressResource 保持不变）
var Ingress ingress

type ingress struct{}

// IngressesResp Ingress 列表响应
type IngressesResp struct {
	Items []nwv1.Ingress `json:"items"`
	Total int            `json:"total"`
}

// GetIngresses 获取 ingress 列表，支持按命名空间/过滤/分页
func (i *ingress) GetIngresses(client *kubernetes.Clientset, filterName, namespace string, limit, page int) (*IngressesResp, error) {
	items, err := listIngressesPreferLister("", client, namespace)
	if err != nil {
		logger.Error(errors.New("获取Ingress列表失败, " + err.Error()))
		return nil, errors.New("获取Ingress列表失败, " + err.Error())
	}
	selectableData := &dataSelector{
		GenericDataList: i.toCells(items),
		dataSelectQuery: &DataSelectQuery{
			FilterQuery: &FilterQuery{Name: filterName},
			PaginateQuery: &PaginateQuery{
				Limit: limit,
				Page:  page,
			},
		},
	}
	filtered := selectableData.Filter()
	total := len(filtered.GenericDataList)
	data := filtered.Sort().Paginate()

	return &IngressesResp{
		Items: i.fromCells(data.GenericDataList),
		Total: total,
	}, nil
}

func (i *ingress) toCells(std []nwv1.Ingress) []DataCell {
	cells := make([]DataCell, len(std))
	for idx := range std {
		cells[idx] = ingressCell(std[idx])
	}
	return cells
}

func (i *ingress) fromCells(cells []DataCell) []nwv1.Ingress {
	ingresses := make([]nwv1.Ingress, len(cells))
	for idx := range cells {
		ingresses[idx] = nwv1.Ingress(cells[idx].(ingressCell))
	}
	return ingresses
}

// GetIngressDetail 获取单个 Ingress 详情
func (i *ingress) GetIngressDetail(client kubernetes.Interface, name, namespace string) (*nwv1.Ingress, error) {
	ing, err := getFromListerOrAPI(nil, "", client, InformerIngresses,
		func(l *ClusterListers) (*nwv1.Ingress, error) {
			return l.Ingresses.Ingresses(namespace).Get(name)
		},
		func(v *nwv1.Ingress) *nwv1.Ingress { return v.DeepCopy() },
		func(ctx context.Context) (*nwv1.Ingress, error) {
			return client.NetworkingV1().Ingresses(namespace).Get(ctx, name, metav1.GetOptions{})
		},
	)
	if err != nil {
		logger.Error(fmt.Errorf("获取Ingress详情失败: %w", err))
		return nil, fmt.Errorf("获取Ingress详情失败: %w", err)
	}
	return ing, nil
}

// DeleteIngress 删除指定 Ingress
func (i *ingress) DeleteIngress(client kubernetes.Interface, name, namespace string) error {
	if err := client.NetworkingV1().Ingresses(namespace).Delete(context.TODO(), name, metav1.DeleteOptions{}); err != nil {
		logger.Error(fmt.Errorf("删除Ingress失败: %w", err))
		return fmt.Errorf("删除Ingress失败: %w", err)
	}
	return nil
}
