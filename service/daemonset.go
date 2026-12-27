package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/wonderivan/logger"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"strings"
)

var DaemonSet daemonSet

type daemonSet struct{}

type DaemonSetsResp struct {
	Items []appsv1.DaemonSet `json:"items"`
	Total int                `json:"total"`
}

// 获取daemonset列表，支持过滤、排序、分页
func (d *daemonSet) GetDaemonSets(client *kubernetes.Clientset, filterName, namespace string, limit, page int) (daemonSetsResp *DaemonSetsResp, err error) {
	items, err := listFromListerOrAPI(nil, "", client, InformerDaemonSets,
		func(l *ClusterListers) ([]*appsv1.DaemonSet, error) {
			if namespace == "" {
				return l.DaemonSets.List(labels.Everything())
			}
			return l.DaemonSets.DaemonSets(namespace).List(labels.Everything())
		},
		func(ctx context.Context) ([]appsv1.DaemonSet, error) {
			daemonSetList, err := client.AppsV1().DaemonSets(namespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return daemonSetList.Items, nil
		},
	)
	if err != nil {
		logger.Error(errors.New("获取DaemonSet列表失败, " + err.Error()))
		return nil, errors.New("获取DaemonSet列表失败, " + err.Error())
	}
	//将daemonSetList中的daemonSet列表(Items)，放进dataselector对象中，进行排序
	selectableData := &dataSelector{
		GenericDataList: d.toCells(items),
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

	//将[]DataCell类型的daemonset列表转为v1.daemonset列表
	daemonSets := d.fromCells(data.GenericDataList)

	return &DaemonSetsResp{
		Items: daemonSets,
		Total: total,
	}, nil
}

// 获取daemonset详情
func (d *daemonSet) GetDaemonSetDetail(client *kubernetes.Clientset, daemonSetName, namespace string) (daemonSet *appsv1.DaemonSet, err error) {
	daemonSet, err = getFromListerOrAPI(nil, "", client, InformerDaemonSets,
		func(l *ClusterListers) (*appsv1.DaemonSet, error) {
			return l.DaemonSets.DaemonSets(namespace).Get(daemonSetName)
		},
		func(ds *appsv1.DaemonSet) *appsv1.DaemonSet { return ds.DeepCopy() },
		func(ctx context.Context) (*appsv1.DaemonSet, error) {
			return client.AppsV1().DaemonSets(namespace).Get(ctx, daemonSetName, metav1.GetOptions{})
		},
	)
	if err != nil {
		logger.Error(errors.New("获取DaemonSet详情失败, " + err.Error()))
		return nil, errors.New("获取DaemonSet详情失败, " + err.Error())
	}

	return daemonSet, nil
}

// 获取daemonSet状态
func (d *daemonSet) GetDaemonSetStatus(client *kubernetes.Clientset, daemonSetName, namespace string) (map[string]bool, error) {
	deploysts := make(map[string]bool)
	deploymentNameArray := strings.Split(daemonSetName, ",")
	for _, deploy := range deploymentNameArray {
		deployment, err := getFromListerOrAPI(nil, "", client, InformerDaemonSets,
			func(l *ClusterListers) (*appsv1.DaemonSet, error) {
				return l.DaemonSets.DaemonSets(namespace).Get(deploy)
			},
			func(ds *appsv1.DaemonSet) *appsv1.DaemonSet { return ds.DeepCopy() },
			func(ctx context.Context) (*appsv1.DaemonSet, error) {
				return client.AppsV1().DaemonSets(namespace).Get(ctx, deploy, metav1.GetOptions{})
			},
		)
		if err != nil {
			logger.Error(fmt.Sprintf("获取DaemonSets详情失败, %v\n", err))
			return nil, errors.New(fmt.Sprintf("获取DaemonSets详情失败, %v\n", err))
		}
		availableReplicas := deployment.Status.NumberAvailable
		replicas := deployment.Status.NumberReady
		deploysts[deploy] = availableReplicas == replicas
	}
	return deploysts, nil
}

// 删除daemonset
func (d *daemonSet) DeleteDaemonSet(client *kubernetes.Clientset, daemonSetName, namespace string) (err error) {
	err = client.AppsV1().DaemonSets(namespace).Delete(context.TODO(), daemonSetName, metav1.DeleteOptions{})
	if err != nil {
		logger.Error(errors.New("删除DaemonSet失败, " + err.Error()))
		return errors.New("删除DaemonSet失败, " + err.Error())
	}

	return nil
}

// 更新daemonset
func (d *daemonSet) UpdateDaemonSet(client *kubernetes.Clientset, namespace, content string) (err error) {
	var daemonSet = &appsv1.DaemonSet{}

	err = json.Unmarshal([]byte(content), daemonSet)
	if err != nil {
		logger.Error(errors.New("反序列化失败, " + err.Error()))
		return errors.New("反序列化失败, " + err.Error())
	}

	_, err = client.AppsV1().DaemonSets(namespace).Update(context.TODO(), daemonSet, metav1.UpdateOptions{})
	if err != nil {
		logger.Error(errors.New("更新DaemonSet失败, " + err.Error()))
		return errors.New("更新DaemonSet失败, " + err.Error())
	}
	return nil
}

func (d *daemonSet) toCells(std []appsv1.DaemonSet) []DataCell {
	cells := make([]DataCell, len(std))
	for i := range std {
		cells[i] = daemonSetCell(std[i])
	}
	return cells
}

func (d *daemonSet) fromCells(cells []DataCell) []appsv1.DaemonSet {
	daemonSets := make([]appsv1.DaemonSet, len(cells))
	for i := range cells {
		daemonSets[i] = appsv1.DaemonSet(cells[i].(daemonSetCell))
	}

	return daemonSets
}
