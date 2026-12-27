package service

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

var ConfigMap configMap

type configMap struct{}

type ConfigMapsResp struct {
	Items []corev1.ConfigMap `json:"items"`
	Total int                `json:"total"`
}

// 获取configmap列表，支持过滤、排序、分页
func (c *configMap) GetConfigMaps(client *kubernetes.Clientset, filterName, namespace string, limit, page int) (configMapsResp *ConfigMapsResp, err error) {
	items, err := listFromListerOrAPI(nil, "", client, InformerConfigMaps,
		func(l *ClusterListers) ([]*corev1.ConfigMap, error) {
			if namespace == "" {
				return l.ConfigMaps.List(labels.Everything())
			}
			return l.ConfigMaps.ConfigMaps(namespace).List(labels.Everything())
		},
		func(ctx context.Context) ([]corev1.ConfigMap, error) {
			configMapList, err := client.CoreV1().ConfigMaps(namespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return configMapList.Items, nil
		},
	)
	if err != nil {
		logger.Error(errors.New("获取ConfigMap列表失败, " + err.Error()))
		return nil, errors.New("获取ConfigMap列表失败, " + err.Error())
	}
	//将configMapList中的configMap列表(Items)，放进dataselector对象中，进行排序
	selectableData := &dataSelector{
		GenericDataList: c.toCells(items),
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

	//将[]DataCell类型的configmap列表转为v1.configmap列表
	configMaps := c.fromCells(data.GenericDataList)

	return &ConfigMapsResp{
		Items: configMaps,
		Total: total,
	}, nil
}

// 获取configmap详情
func (c *configMap) GetConfigMapDetail(client *kubernetes.Clientset, configMapName, namespace string) (configMap *corev1.ConfigMap, err error) {
	configMap, err = getConfigMapPreferLister(nil, "", client, namespace, configMapName)
	if err != nil {
		logger.Error(errors.New("获取ConfigMap详情失败, " + err.Error()))
		return nil, errors.New("获取ConfigMap详情失败, " + err.Error())
	}

	return configMap, nil
}

// 删除configmap
func (c *configMap) DeleteConfigMap(client *kubernetes.Clientset, configMapName, namespace string) (err error) {
	err = client.CoreV1().ConfigMaps(namespace).Delete(context.TODO(), configMapName, metav1.DeleteOptions{})
	if err != nil {
		logger.Error(errors.New("删除ConfigMap失败, " + err.Error()))
		return errors.New("删除ConfigMap失败, " + err.Error())
	}

	return nil
}

// 更新configmap
func (c *configMap) UpdateConfigMap(client *kubernetes.Clientset, namespace, content string) (err error) {
	var configMap = &corev1.ConfigMap{}

	err = json.Unmarshal([]byte(content), configMap)
	if err != nil {
		logger.Error(errors.New("反序列化失败, " + err.Error()))
		return errors.New("反序列化失败, " + err.Error())
	}

	_, err = client.CoreV1().ConfigMaps(namespace).Update(context.TODO(), configMap, metav1.UpdateOptions{})
	if err != nil {
		logger.Error(errors.New("更新ConfigMap失败, " + err.Error()))
		return errors.New("更新ConfigMap失败, " + err.Error())
	}
	return nil
}

func (c *configMap) toCells(std []corev1.ConfigMap) []DataCell {
	cells := make([]DataCell, len(std))
	for i := range std {
		cells[i] = configMapCell(std[i])
	}
	return cells
}

func (c *configMap) fromCells(cells []DataCell) []corev1.ConfigMap {
	configMaps := make([]corev1.ConfigMap, len(cells))
	for i := range cells {
		configMaps[i] = corev1.ConfigMap(cells[i].(configMapCell))
	}

	return configMaps
}
