package service

import (
	"context"
	"strings"
	"time"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	runtimeStateConfigMapName = "kubea-runtime-state"

	RuntimeStateKeySilences           = "silences.json"
	RuntimeStateKeyMonitorSLO         = "monitor_slo.json"
	RuntimeStateKeyMonitorSLASettings = "monitor_sla_settings.json"
	RuntimeStateKeyLogSavedViews      = "log_saved_views.json"
	RuntimeStateKeyHosts              = "hosts.json"
	RuntimeStateKeyHostMasterKey      = "host_master_key"
)

func resolveRuntimeStateNamespace() string {
	return detectKubeaSelfNamespace()
}

func resolveRuntimeStateClient(client kubernetes.Interface) kubernetes.Interface {
	if client != nil {
		return client
	}
	if cs, err := K8s.GetClient(""); err == nil && cs != nil {
		return cs
	}
	return nil
}

// readRuntimeStateFromConfigMap 从 <self-ns>/kubea-runtime-state ConfigMap 中读取指定 key 的 JSON 内容。
// 这样即使 kubea-server Pod 重启或触发滚动升级（容器本地文件丢失），用户配置的告警静默规则与 SLO 目标依然持久保留。
func readRuntimeStateFromConfigMap(client kubernetes.Interface, key string) ([]byte, bool) {
	cli := resolveRuntimeStateClient(client)
	if cli == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ns := resolveRuntimeStateNamespace()
	cm, err := cli.CoreV1().ConfigMaps(ns).Get(ctx, runtimeStateConfigMapName, metav1.GetOptions{})
	if err != nil {
		return nil, false
	}
	raw, ok := cm.Data[key]
	if !ok || strings.TrimSpace(raw) == "" {
		return nil, false
	}
	return []byte(raw), true
}

// writeRuntimeStateToConfigMap 将指定 key 的 JSON 状态同步写入 <self-ns>/kubea-runtime-state ConfigMap。
func writeRuntimeStateToConfigMap(client kubernetes.Interface, key string, data []byte) error {
	cli := resolveRuntimeStateClient(client)
	if cli == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ns := resolveRuntimeStateNamespace()
	cmClient := cli.CoreV1().ConfigMaps(ns)
	for attempt := 0; attempt < 2; attempt++ {
		cm, err := cmClient.Get(ctx, runtimeStateConfigMapName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			newCM := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      runtimeStateConfigMapName,
					Namespace: ns,
					Labels: map[string]string{
						"app.kubernetes.io/managed-by": "kubea",
					},
				},
				Data: map[string]string{
					key: string(data),
				},
			}
			_, createErr := cmClient.Create(ctx, newCM, metav1.CreateOptions{})
			if createErr == nil {
				return nil
			}
			if apierrors.IsAlreadyExists(createErr) {
				continue
			}
			logger.Warn("[RuntimeState] 创建 ConfigMap %s/%s (%s) 失败: %v", ns, runtimeStateConfigMapName, key, createErr)
			return createErr
		}
		if err != nil {
			logger.Warn("[RuntimeState] 读取 ConfigMap %s/%s (%s) 失败: %v", ns, runtimeStateConfigMapName, key, err)
			return err
		}
		if cm.Data == nil {
			cm.Data = make(map[string]string)
		}
		cm.Data[key] = string(data)
		_, updateErr := cmClient.Update(ctx, cm, metav1.UpdateOptions{})
		if updateErr == nil {
			return nil
		}
		if apierrors.IsConflict(updateErr) {
			continue
		}
		logger.Warn("[RuntimeState] 更新 ConfigMap %s/%s (%s) 失败: %v", ns, runtimeStateConfigMapName, key, updateErr)
		return updateErr
	}
	return nil
}
