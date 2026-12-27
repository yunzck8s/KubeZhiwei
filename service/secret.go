package service

import (
	"context"
	"encoding/base64"
	"errors"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

// Secret Secret 列表服务（脱敏：只返回元数据与键名，不返回 value）
var Secret secret

type secret struct{}

// SecretInfo 脱敏后的 Secret 信息（不含任何 value）
type SecretInfo struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace"`
	Type              string            `json:"type"`
	Keys              []string          `json:"keys"`
	CreationTimestamp string            `json:"creationTimestamp"`
	Labels            map[string]string `json:"labels,omitempty"`
	Annotations       map[string]string `json:"annotations,omitempty"`
}

// SecretsResp Secret 列表响应
type SecretsResp struct {
	Items []SecretInfo `json:"items"`
	Total int          `json:"total"`
}

func secretToInfo(sec *corev1.Secret) SecretInfo {
	keys := make([]string, 0, len(sec.Data))
	for k := range sec.Data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return SecretInfo{
		Name:              sec.Name,
		Namespace:         sec.Namespace,
		Type:              string(sec.Type),
		Keys:              keys,
		CreationTimestamp: sec.CreationTimestamp.Format("2006-01-02T15:04:05Z07:00"),
		Labels:            sec.Labels,
		Annotations:       sec.Annotations,
	}
}

// GetSecrets 获取 secret 列表。出于安全考虑（API 当前无鉴权），只返回键名，绝不返回 value。
func (s *secret) GetSecrets(client *kubernetes.Clientset, filterName, namespace string, limit, page int) (*SecretsResp, error) {
	secretItems, err := listFromListerOrAPI(nil, "", client, InformerSecrets,
		func(l *ClusterListers) ([]*corev1.Secret, error) {
			if namespace == "" {
				return l.Secrets.List(labels.Everything())
			}
			return l.Secrets.Secrets(namespace).List(labels.Everything())
		},
		func(ctx context.Context) ([]corev1.Secret, error) {
			secretList, err := client.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return secretList.Items, nil
		},
	)
	if err != nil {
		logger.Error(errors.New("获取Secret列表失败, " + err.Error()))
		return nil, errors.New("获取Secret列表失败, " + err.Error())
	}

	items := make([]SecretInfo, 0, len(secretItems))
	for i := range secretItems {
		sec := &secretItems[i]
		if filterName != "" && !strings.Contains(sec.Name, filterName) {
			continue
		}
		items = append(items, secretToInfo(sec))
	}

	// 名称排序，保证稳定输出
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	total := len(items)

	// 分页（与现有列表语义一致：page 从 1 开始，limit<=0 表示不分页）
	if limit > 0 {
		start := (page - 1) * limit
		if start < 0 {
			start = 0
		}
		if start >= total {
			return &SecretsResp{Items: []SecretInfo{}, Total: total}, nil
		}
		end := start + limit
		if end > total {
			end = total
		}
		items = items[start:end]
	}

	return &SecretsResp{Items: items, Total: total}, nil
}

// GetSecretDetail 获取 secret 详情。与 GetSecrets 同样的脱敏策略：仅返回元数据与键名，绝不返回 value。
func (s *secret) GetSecretDetail(client *kubernetes.Clientset, secretName, namespace string) (*SecretInfo, error) {
	sec, err := getFromListerOrAPI(nil, "", client, InformerSecrets,
		func(l *ClusterListers) (*corev1.Secret, error) {
			return l.Secrets.Secrets(namespace).Get(secretName)
		},
		func(v *corev1.Secret) *corev1.Secret { return v.DeepCopy() },
		func(ctx context.Context) (*corev1.Secret, error) {
			return client.CoreV1().Secrets(namespace).Get(ctx, secretName, metav1.GetOptions{})
		},
	)
	if err != nil {
		logger.Error(errors.New("获取Secret详情失败, " + err.Error()))
		return nil, errors.New("获取Secret详情失败, " + err.Error())
	}

	info := secretToInfo(sec)
	return &info, nil
}

// GetSecretValue 读取 secret 并将 data 的每个 value base64 解码为明文字符串返回。
// 非合法 UTF-8 的值（二进制）保留 base64 原文，由前端自行处理。
// 参数用 kubernetes.Interface 而非 *Clientset，便于 fake clientset 测试。
func (s *secret) GetSecretValue(client kubernetes.Interface, secretName, namespace string) (map[string]string, error) {
	sec, err := client.CoreV1().Secrets(namespace).Get(context.TODO(), secretName, metav1.GetOptions{})
	if err != nil {
		logger.Error(errors.New("获取Secret明文失败, " + err.Error()))
		return nil, errors.New("获取Secret明文失败, " + err.Error())
	}
	values := make(map[string]string, len(sec.Data))
	for k, v := range sec.Data {
		if utf8.Valid(v) {
			values[k] = string(v)
		} else {
			values[k] = base64.StdEncoding.EncodeToString(v)
		}
	}
	return values, nil
}

// DeleteSecret 删除 secret
func (s *secret) DeleteSecret(client *kubernetes.Clientset, secretName, namespace string) error {
	err := client.CoreV1().Secrets(namespace).Delete(context.TODO(), secretName, metav1.DeleteOptions{})
	if err != nil {
		logger.Error(errors.New("删除Secret失败, " + err.Error()))
		return errors.New("删除Secret失败, " + err.Error())
	}
	return nil
}

// UpdateSecretData 更新 Secret 的键值数据（保留原 Type/Labels/Annotations 以及未改动的非 UTF-8 二进制键）
func (s *secret) UpdateSecretData(client kubernetes.Interface, secretName, namespace string, stringData map[string]string) error {
	sec, err := client.CoreV1().Secrets(namespace).Get(context.TODO(), secretName, metav1.GetOptions{})
	if err != nil {
		logger.Error(errors.New("获取Secret失败, " + err.Error()))
		return errors.New("获取Secret失败, " + err.Error())
	}
	if sec.Immutable != nil && *sec.Immutable {
		return errors.New("该 Secret 为 immutable，禁止修改")
	}
	newData := make(map[string][]byte, len(stringData))
	for k, v := range stringData {
		if orig, ok := sec.Data[k]; ok && !utf8.Valid(orig) && v == base64.StdEncoding.EncodeToString(orig) {
			newData[k] = orig
		} else {
			newData[k] = []byte(v)
		}
	}
	sec.Data = newData
	sec.StringData = nil
	if _, err := client.CoreV1().Secrets(namespace).Update(context.TODO(), sec, metav1.UpdateOptions{}); err != nil {
		logger.Error(errors.New("更新Secret失败, " + err.Error()))
		return errors.New("更新Secret失败, " + err.Error())
	}
	return nil
}
