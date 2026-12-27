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

var StatefulSet statefulSet

type statefulSet struct{}

type StatusfulSetsResp struct {
	Items []appsv1.StatefulSet `json:"items"`
	Total int                  `json:"total"`
}

// 获取statefulset列表，支持过滤、排序、分页
func (s *statefulSet) GetStatefulSets(client *kubernetes.Clientset, filterName, namespace string, limit, page int) (statusfulSetsResp *StatusfulSetsResp, err error) {
	items, err := listFromListerOrAPI(nil, "", client, InformerStatefulSets,
		func(l *ClusterListers) ([]*appsv1.StatefulSet, error) {
			if namespace == "" {
				return l.StatefulSets.List(labels.Everything())
			}
			return l.StatefulSets.StatefulSets(namespace).List(labels.Everything())
		},
		func(ctx context.Context) ([]appsv1.StatefulSet, error) {
			statefulSetList, err := client.AppsV1().StatefulSets(namespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return statefulSetList.Items, nil
		},
	)
	if err != nil {
		logger.Error(errors.New("获取StatefulSet列表失败, " + err.Error()))
		return nil, errors.New("获取StatefulSet列表失败, " + err.Error())
	}
	//将statefulSetList中的StatefulSet列表(Items)，放进dataselector对象中，进行排序
	selectableData := &dataSelector{
		GenericDataList: s.toCells(items),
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

	//将[]DataCell类型的statefulset列表转为v1.statefulset列表
	statefulSets := s.fromCells(data.GenericDataList)

	return &StatusfulSetsResp{
		Items: statefulSets,
		Total: total,
	}, nil
}

// 获取statefulset详情
func (s *statefulSet) GetStatefulSetDetail(client *kubernetes.Clientset, statefulSetName, namespace string) (statefulSet *appsv1.StatefulSet, err error) {
	statefulSet, err = getFromListerOrAPI(nil, "", client, InformerStatefulSets,
		func(l *ClusterListers) (*appsv1.StatefulSet, error) {
			return l.StatefulSets.StatefulSets(namespace).Get(statefulSetName)
		},
		func(sts *appsv1.StatefulSet) *appsv1.StatefulSet { return sts.DeepCopy() },
		func(ctx context.Context) (*appsv1.StatefulSet, error) {
			return client.AppsV1().StatefulSets(namespace).Get(ctx, statefulSetName, metav1.GetOptions{})
		},
	)
	if err != nil {
		logger.Error(errors.New("获取StatefulSet详情失败, " + err.Error()))
		return nil, errors.New("获取StatefulSet详情失败, " + err.Error())
	}

	return statefulSet, nil
}

// 获取StatefulSet状态
func (s *statefulSet) GetStatefulSetStatus(client *kubernetes.Clientset, statefulSetName, namespace string) (map[string]bool, error) {
	deploysts := make(map[string]bool)
	deploymentNameArray := strings.Split(statefulSetName, ",")
	for _, deploy := range deploymentNameArray {
		deployment, err := getFromListerOrAPI(nil, "", client, InformerStatefulSets,
			func(l *ClusterListers) (*appsv1.StatefulSet, error) {
				return l.StatefulSets.StatefulSets(namespace).Get(deploy)
			},
			func(sts *appsv1.StatefulSet) *appsv1.StatefulSet { return sts.DeepCopy() },
			func(ctx context.Context) (*appsv1.StatefulSet, error) {
				return client.AppsV1().StatefulSets(namespace).Get(ctx, deploy, metav1.GetOptions{})
			},
		)
		if err != nil {
			logger.Error(fmt.Sprintf("获取StatefulSets详情失败, %v\n", err))
			return nil, errors.New(fmt.Sprintf("获取StatefulSets详情失败, %v\n", err))
		}
		availableReplicas := deployment.Status.AvailableReplicas
		replicas := deployment.Status.Replicas
		deploysts[deploy] = availableReplicas == replicas
	}
	return deploysts, nil
}

// 删除statefulset
func (s *statefulSet) DeleteStatefulSet(client *kubernetes.Clientset, statefulSetName, namespace string) (err error) {
	err = client.AppsV1().StatefulSets(namespace).Delete(context.TODO(), statefulSetName, metav1.DeleteOptions{})
	if err != nil {
		logger.Error(errors.New("删除StatefulSet失败, " + err.Error()))
		return errors.New("删除StatefulSet失败, " + err.Error())
	}

	return nil
}

// 更新statefulset
func (s *statefulSet) UpdateStatefulSet(client *kubernetes.Clientset, namespace, content string) (err error) {
	var statefulSet = &appsv1.StatefulSet{}

	err = json.Unmarshal([]byte(content), statefulSet)
	if err != nil {
		logger.Error(errors.New("反序列化失败, " + err.Error()))
		return errors.New("反序列化失败, " + err.Error())
	}

	_, err = client.AppsV1().StatefulSets(namespace).Update(context.TODO(), statefulSet, metav1.UpdateOptions{})
	if err != nil {
		logger.Error(errors.New("更新StatefulSet失败, " + err.Error()))
		return errors.New("更新StatefulSet失败, " + err.Error())
	}
	return nil
}

func (s *statefulSet) toCells(std []appsv1.StatefulSet) []DataCell {
	cells := make([]DataCell, len(std))
	for i := range std {
		cells[i] = statefulSetCell(std[i])
	}
	return cells
}

func (s *statefulSet) fromCells(cells []DataCell) []appsv1.StatefulSet {
	statefulSets := make([]appsv1.StatefulSet, len(cells))
	for i := range cells {
		statefulSets[i] = appsv1.StatefulSet(cells[i].(statefulSetCell))
	}

	return statefulSets
}
