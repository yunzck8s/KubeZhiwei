package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

// NodeMetrics 节点实时指标服务（经 metrics.k8s.io，需集群安装 metrics-server）
var NodeMetrics nodeMetrics

type nodeMetrics struct{}

// NodeMetric 单节点的资源用量与百分比
type NodeMetric struct {
	Timestamp     string `json:"timestamp,omitempty"` // metrics-server 原始采样时间，不用缓存读取时间代替
	Name          string `json:"name"`
	CPUUsageMilli int64  `json:"cpuUsageMilli"` // 已用 CPU（毫核）
	CPUCapMilli   int64  `json:"cpuCapMilli"`   // CPU 容量（毫核）
	CPUPercent    int    `json:"cpuPercent"`    // CPU 使用率 %
	MemUsageBytes int64  `json:"memUsageBytes"` // 已用内存（字节）
	MemCapBytes   int64  `json:"memCapBytes"`   // 内存容量（字节）
	MemPercent    int    `json:"memPercent"`    // 内存使用率 %
}

// metrics.k8s.io/v1beta1 NodeMetricsList 的最小解析结构
type rawNodeMetricsList struct {
	Items []struct {
		Timestamp string `json:"timestamp"`
		Metadata  struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Usage struct {
			CPU    string `json:"cpu"`
			Memory string `json:"memory"`
		} `json:"usage"`
	} `json:"items"`
}

// GetNodeMetrics 返回各节点的 CPU/内存用量与百分比。
// 若集群未安装 metrics-server，metrics.k8s.io 不可用，将返回错误（前端据此降级为空态）。
func (m *nodeMetrics) GetNodeMetrics(client *kubernetes.Clientset) ([]NodeMetric, error) {
	if isNilK8sClient(client) {
		return nil, errors.New("集群客户端为空")
	}
	return m.GetNodeMetricsContext(context.Background(), client)
}

// GetNodeMetricsContext 在调用方提供的上下文边界内返回各节点的 CPU/内存用量与百分比（优先命中 Valkey 12s 快照，容量优先走 Nodes Lister）。
func (m *nodeMetrics) GetNodeMetricsContext(ctx context.Context, client kubernetes.Interface) ([]NodeMetric, error) {
	if isNilK8sClient(client) {
		return nil, errors.New("集群客户端为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var (
		out []NodeMetric
		err error
	)
	if cluster := resolveClusterNameFromClient(client); cluster != "" {
		normCluster := K8s.Normalize(cluster)
		cacheKey := store.RedisKeyK8sNodeMetrics(normCluster)
		lockKey := store.RedisKeyQueryCacheLock("k8s_metrics", HashQueryParts("nodes", normCluster))
		out, err = fetchRawValkeyCache(ctx, cacheKey, lockKey, "raw:node_metrics:"+normCluster, metricsSnapshotCacheTTL, func(workCtx context.Context) ([]NodeMetric, error) {
			return m.fetchNodeMetricsUncached(workCtx, normCluster, client)
		})
	} else {
		out, err = m.fetchNodeMetricsUncached(ctx, "", client)
	}
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []NodeMetric{}
	}
	return out, nil
}

func (m *nodeMetrics) fetchNodeMetricsUncached(ctx context.Context, cluster string, client kubernetes.Interface) ([]NodeMetric, error) {
	callCtx, cancel := boundedShortContext(ctx)
	defer cancel()

	var statusCode int
	result := client.Discovery().RESTClient().
		Get().
		AbsPath("/apis/metrics.k8s.io/v1beta1/nodes").
		Do(callCtx)
	raw, err := result.StatusCode(&statusCode).Raw()
	if err != nil {
		wrapped := fmt.Errorf("获取节点指标失败（HTTP %d）: %w", statusCode, err)
		logger.Error(wrapped)
		return nil, wrapped
	}

	var ml rawNodeMetricsList
	if err := json.Unmarshal(raw, &ml); err != nil {
		return nil, errors.New("解析节点指标失败, " + err.Error())
	}

	// 取节点容量用于计算百分比（优先复用已同步的 Nodes Informer Lister）
	nodes, err := listFromListerOrAPI(ctx, cluster, client, InformerNodes,
		func(l *ClusterListers) ([]*corev1.Node, error) {
			return l.Nodes.List(labels.Everything())
		},
		func(apiCtx context.Context) ([]corev1.Node, error) {
			list, listErr := client.CoreV1().Nodes().List(apiCtx, metav1.ListOptions{})
			if listErr != nil {
				return nil, listErr
			}
			return list.Items, nil
		},
	)
	if err != nil {
		return nil, errors.New("获取节点容量失败, " + err.Error())
	}
	type cap struct{ cpuMilli, memBytes int64 }
	capByName := make(map[string]cap, len(nodes))
	for _, n := range nodes {
		c := cap{}
		if q, ok := n.Status.Capacity["cpu"]; ok {
			c.cpuMilli = q.MilliValue()
		}
		if q, ok := n.Status.Capacity["memory"]; ok {
			c.memBytes = q.Value()
		}
		capByName[n.Name] = c
	}

	out := make([]NodeMetric, 0, len(ml.Items))
	for _, it := range ml.Items {
		cpuQ, _ := resource.ParseQuantity(it.Usage.CPU)
		memQ, _ := resource.ParseQuantity(it.Usage.Memory)
		usageCPU := cpuQ.MilliValue()
		usageMem := memQ.Value()
		c := capByName[it.Metadata.Name]

		nm := NodeMetric{
			Timestamp:     it.Timestamp,
			Name:          it.Metadata.Name,
			CPUUsageMilli: usageCPU,
			CPUCapMilli:   c.cpuMilli,
			MemUsageBytes: usageMem,
			MemCapBytes:   c.memBytes,
		}
		if c.cpuMilli > 0 {
			nm.CPUPercent = int(usageCPU * 100 / c.cpuMilli)
		}
		if c.memBytes > 0 {
			nm.MemPercent = int(usageMem * 100 / c.memBytes)
		}
		out = append(out, nm)
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("metrics.k8s.io 未返回节点指标")
	}
	return out, nil
}
