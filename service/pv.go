package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

// PV PersistentVolume 列表服务（集群级，无命名空间）
var PV pv

type pv struct{}

// PVsResp PV 列表响应
type PVsResp struct {
	Items []corev1.PersistentVolume `json:"items"`
	Total int                       `json:"total"`
}

// GetPVs 获取 PersistentVolume 列表
func (p *pv) GetPVs(client *kubernetes.Clientset, filterName string, limit, page int) (*PVsResp, error) {
	items, err := listFromListerOrAPI(nil, "", client, InformerPVs,
		func(l *ClusterListers) ([]*corev1.PersistentVolume, error) {
			return l.PVs.List(labels.Everything())
		},
		func(ctx context.Context) ([]corev1.PersistentVolume, error) {
			pvList, err := client.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return pvList.Items, nil
		},
	)
	if err != nil {
		logger.Error(errors.New("获取PV列表失败, " + err.Error()))
		return nil, errors.New("获取PV列表失败, " + err.Error())
	}
	selectableData := &dataSelector{
		GenericDataList: p.toCells(items),
		dataSelectQuery: &DataSelectQuery{
			FilterQuery:   &FilterQuery{Name: filterName},
			PaginateQuery: &PaginateQuery{Limit: limit, Page: page},
		},
	}
	filtered := selectableData.Filter()
	total := len(filtered.GenericDataList)
	data := filtered.Sort().Paginate()

	return &PVsResp{Items: p.fromCells(data.GenericDataList), Total: total}, nil
}

func (p *pv) toCells(std []corev1.PersistentVolume) []DataCell {
	cells := make([]DataCell, len(std))
	for i := range std {
		cells[i] = pvCell(std[i])
	}
	return cells
}

func (p *pv) fromCells(cells []DataCell) []corev1.PersistentVolume {
	pvs := make([]corev1.PersistentVolume, len(cells))
	for i := range cells {
		pvs[i] = corev1.PersistentVolume(cells[i].(pvCell))
	}
	return pvs
}

// GetPVDetail 获取单个 PV 详情
func (p *pv) GetPVDetail(client kubernetes.Interface, name string) (*corev1.PersistentVolume, error) {
	pvObj, err := getFromListerOrAPI(nil, "", client, InformerPVs,
		func(l *ClusterListers) (*corev1.PersistentVolume, error) {
			return l.PVs.Get(name)
		},
		func(v *corev1.PersistentVolume) *corev1.PersistentVolume { return v.DeepCopy() },
		func(ctx context.Context) (*corev1.PersistentVolume, error) {
			return client.CoreV1().PersistentVolumes().Get(ctx, name, metav1.GetOptions{})
		},
	)
	if err != nil {
		logger.Error(fmt.Errorf("获取PV详情失败: %w", err))
		return nil, fmt.Errorf("获取PV详情失败: %w", err)
	}
	return pvObj, nil
}

// DeletePV 删除指定 PV（Bound 已绑定状态禁止直接删除）
func (p *pv) DeletePV(client kubernetes.Interface, name string) error {
	pvObj, err := client.CoreV1().PersistentVolumes().Get(context.TODO(), name, metav1.GetOptions{})
	if err != nil {
		logger.Error(fmt.Errorf("获取PV失败: %w", err))
		return fmt.Errorf("获取PV失败: %w", err)
	}
	if pvObj.Status.Phase == corev1.VolumeBound {
		return errors.New("PV 处于 Bound 已绑定状态，禁止直接删除")
	}
	if err := client.CoreV1().PersistentVolumes().Delete(context.TODO(), name, metav1.DeleteOptions{}); err != nil {
		logger.Error(fmt.Errorf("删除PV失败: %w", err))
		return fmt.Errorf("删除PV失败: %w", err)
	}
	return nil
}
