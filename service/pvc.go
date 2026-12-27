package service

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// PVC PersistentVolumeClaim 列表服务
var PVC pvc

type pvc struct{}

// PVCsResp PVC 列表响应
type PVCsResp struct {
	Items []corev1.PersistentVolumeClaim `json:"items"`
	Total int                            `json:"total"`
}

// PVCDetailResp PVC 详情响应（含当前挂载该 PVC 的同命名空间 Pod 名称列表）
type PVCDetailResp struct {
	PVC         *corev1.PersistentVolumeClaim `json:"pvc"`
	MountedPods []string                      `json:"mountedPods"`
}

// GetPVCs 获取 PersistentVolumeClaim 列表（按命名空间）
func (p *pvc) GetPVCs(client *kubernetes.Clientset, filterName, namespace string, limit, page int) (*PVCsResp, error) {
	pvcList, err := client.CoreV1().PersistentVolumeClaims(namespace).List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		logger.Error(errors.New("获取PVC列表失败, " + err.Error()))
		return nil, errors.New("获取PVC列表失败, " + err.Error())
	}
	selectableData := &dataSelector{
		GenericDataList: p.toCells(pvcList.Items),
		dataSelectQuery: &DataSelectQuery{
			FilterQuery:   &FilterQuery{Name: filterName},
			PaginateQuery: &PaginateQuery{Limit: limit, Page: page},
		},
	}
	filtered := selectableData.Filter()
	total := len(filtered.GenericDataList)
	data := filtered.Sort().Paginate()

	return &PVCsResp{Items: p.fromCells(data.GenericDataList), Total: total}, nil
}

func (p *pvc) toCells(std []corev1.PersistentVolumeClaim) []DataCell {
	cells := make([]DataCell, len(std))
	for i := range std {
		cells[i] = pvcCell(std[i])
	}
	return cells
}

func (p *pvc) fromCells(cells []DataCell) []corev1.PersistentVolumeClaim {
	pvcs := make([]corev1.PersistentVolumeClaim, len(cells))
	for i := range cells {
		pvcs[i] = corev1.PersistentVolumeClaim(cells[i].(pvcCell))
	}
	return pvcs
}

// GetPVCDetail 获取 PVC 详情并反查同命名空间下挂载该 PVC 的 Pod 列表
func (p *pvc) GetPVCDetail(client kubernetes.Interface, name, namespace string) (*PVCDetailResp, error) {
	pvcObj, err := client.CoreV1().PersistentVolumeClaims(namespace).Get(context.TODO(), name, metav1.GetOptions{})
	if err != nil {
		logger.Error(fmt.Errorf("获取PVC详情失败: %w", err))
		return nil, fmt.Errorf("获取PVC详情失败: %w", err)
	}
	mountedPods := []string{}
	if podList, err := client.CoreV1().Pods(namespace).List(context.TODO(), metav1.ListOptions{}); err == nil {
		for _, pod := range podList.Items {
			for _, vol := range pod.Spec.Volumes {
				if vol.PersistentVolumeClaim != nil && vol.PersistentVolumeClaim.ClaimName == name {
					mountedPods = append(mountedPods, pod.Name)
					break
				}
			}
		}
		sort.Strings(mountedPods)
	}
	return &PVCDetailResp{
		PVC:         pvcObj,
		MountedPods: mountedPods,
	}, nil
}

// DeletePVC 删除指定 PVC
func (p *pvc) DeletePVC(client kubernetes.Interface, name, namespace string) error {
	if err := client.CoreV1().PersistentVolumeClaims(namespace).Delete(context.TODO(), name, metav1.DeleteOptions{}); err != nil {
		logger.Error(fmt.Errorf("删除PVC失败: %w", err))
		return fmt.Errorf("删除PVC失败: %w", err)
	}
	return nil
}

// ExpandPVC 扩容 PVC（仅允许增大 spec.resources.requests.storage）
func (p *pvc) ExpandPVC(client kubernetes.Interface, name, namespace, newStorage string) error {
	newQty, err := resource.ParseQuantity(newStorage)
	if err != nil {
		return fmt.Errorf("无效的容量格式 %q: %w", newStorage, err)
	}
	pvcObj, err := client.CoreV1().PersistentVolumeClaims(namespace).Get(context.TODO(), name, metav1.GetOptions{})
	if err != nil {
		logger.Error(fmt.Errorf("获取PVC失败: %w", err))
		return fmt.Errorf("获取PVC失败: %w", err)
	}
	curQty := pvcObj.Spec.Resources.Requests[corev1.ResourceStorage]
	if newQty.Cmp(curQty) <= 0 {
		return errors.New("扩容目标容量必须大于当前申请容量")
	}
	if pvcObj.Spec.Resources.Requests == nil {
		pvcObj.Spec.Resources.Requests = corev1.ResourceList{}
	}
	pvcObj.Spec.Resources.Requests[corev1.ResourceStorage] = newQty
	if _, err := client.CoreV1().PersistentVolumeClaims(namespace).Update(context.TODO(), pvcObj, metav1.UpdateOptions{}); err != nil {
		logger.Error(fmt.Errorf("扩容PVC失败: %w", err))
		return fmt.Errorf("扩容PVC失败: %w", err)
	}
	return nil
}
