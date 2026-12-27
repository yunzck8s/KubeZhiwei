package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/wonderivan/logger"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

var StorageClass storageClass

type storageClass struct{}

// StorageClassInfo 存储类信息
type StorageClassInfo struct {
	Name          string `json:"name"`           // StorageClass名称
	ReclaimPolicy string `json:"reclaim_policy"` // 回收策略
	Provisioner   string `json:"provisioner"`    // 存储供应者
	IsDefault     bool   `json:"is_default"`     // 是否为默认存储类
}

// GetStorageClassesInfo 获取所有StorageClass的信息
func (s *storageClass) GetStorageClassesInfo(client *kubernetes.Clientset) ([]StorageClassInfo, error) {
	// 获取所有StorageClass
	scList, err := client.StorageV1().StorageClasses().List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		logger.Error("获取StorageClass列表失败: " + err.Error())
		return nil, errors.New("获取StorageClass列表失败: " + err.Error())
	}

	// 提取每个StorageClass的信息
	var scInfos []StorageClassInfo
	for _, sc := range scList.Items {
		// 判断是否为默认存储类
		isDefault := false
		for _, annotation := range []string{
			"storageclass.kubernetes.io/is-default-class",
			"storageclass.beta.kubernetes.io/is-default-class", // 兼容旧版本
		} {
			if value, exists := sc.Annotations[annotation]; exists && value == "true" {
				isDefault = true
				break
			}
		}

		scInfo := StorageClassInfo{
			Name:          sc.Name,
			ReclaimPolicy: string(*sc.ReclaimPolicy),
			Provisioner:   sc.Provisioner,
			IsDefault:     isDefault,
		}
		scInfos = append(scInfos, scInfo)
	}

	return scInfos, nil
}

// GetDefaultStorageClass 获取默认StorageClass
func (s *storageClass) GetDefaultStorageClass(client *kubernetes.Clientset) (*StorageClassInfo, error) {
	scInfos, err := s.GetStorageClassesInfo(client)
	if err != nil {
		return nil, err
	}

	// 查找默认存储类
	for _, info := range scInfos {
		if info.IsDefault {
			return &info, nil
		}
	}

	return nil, errors.New("未找到默认StorageClass")
}

// GetStorageClassByName 根据名称获取特定StorageClass的信息
func (s *storageClass) GetStorageClassByName(client *kubernetes.Clientset, name string) (*StorageClassInfo, error) {
	// 获取指定的StorageClass
	sc, err := client.StorageV1().StorageClasses().Get(context.TODO(), name, metav1.GetOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("获取StorageClass %s失败: %v", name, err))
		return nil, fmt.Errorf("获取StorageClass %s失败: %v", name, err)
	}

	// 判断是否为默认存储类
	isDefault := false
	for _, annotation := range []string{
		"storageclass.kubernetes.io/is-default-class",
		"storageclass.beta.kubernetes.io/is-default-class",
	} {
		if value, exists := sc.Annotations[annotation]; exists && value == "true" {
			isDefault = true
			break
		}
	}

	return &StorageClassInfo{
		Name:          sc.Name,
		ReclaimPolicy: string(*sc.ReclaimPolicy),
		Provisioner:   sc.Provisioner,
		IsDefault:     isDefault,
	}, nil
}

// SetDefaultStorageClass 将指定 StorageClass 设为唯一默认类（自动取消其余默认类标记）
func (s *storageClass) SetDefaultStorageClass(client kubernetes.Interface, name string) error {
	scList, err := client.StorageV1().StorageClasses().List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		logger.Error("获取StorageClass列表失败: " + err.Error())
		return fmt.Errorf("获取StorageClass列表失败: %w", err)
	}
	found := false
	for i := range scList.Items {
		if scList.Items[i].Name == name {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("未找到 StorageClass %s", name)
	}

	const (
		annV1   = "storageclass.kubernetes.io/is-default-class"
		annBeta = "storageclass.beta.kubernetes.io/is-default-class"
	)
	for i := range scList.Items {
		sc := scList.Items[i].DeepCopy()
		if sc.Name == name {
			if sc.Annotations == nil {
				sc.Annotations = map[string]string{}
			}
			sc.Annotations[annV1] = "true"
			if _, ok := sc.Annotations[annBeta]; ok {
				sc.Annotations[annBeta] = "true"
			}
			if _, err := client.StorageV1().StorageClasses().Update(context.TODO(), sc, metav1.UpdateOptions{}); err != nil {
				return fmt.Errorf("设置默认StorageClass %s 失败: %w", name, err)
			}
			continue
		}
		isDef := sc.Annotations[annV1] == "true" || sc.Annotations[annBeta] == "true"
		if isDef {
			if sc.Annotations == nil {
				sc.Annotations = map[string]string{}
			}
			if _, ok := sc.Annotations[annV1]; ok {
				sc.Annotations[annV1] = "false"
			}
			if _, ok := sc.Annotations[annBeta]; ok {
				sc.Annotations[annBeta] = "false"
			}
			if _, err := client.StorageV1().StorageClasses().Update(context.TODO(), sc, metav1.UpdateOptions{}); err != nil {
				return fmt.Errorf("取消原默认StorageClass %s 失败: %w", sc.Name, err)
			}
		}
	}
	return nil
}
