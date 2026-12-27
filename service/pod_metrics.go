package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/kubernetes"
)

const metricsSnapshotCacheTTL = 12 * time.Second

// PodMetrics Pod 实时指标服务（经 metrics.k8s.io，需集群安装 metrics-server）
var PodMetrics podMetrics

type podMetrics struct{}

// PodMetric 单 Pod 的资源用量（该 Pod 所有容器用量之和）
type PodMetric struct {
	Name          string `json:"name"`
	Namespace     string `json:"namespace"`
	CPUUsageMilli int64  `json:"cpuUsageMilli"` // 已用 CPU（毫核）
	MemUsageBytes int64  `json:"memUsageBytes"` // 已用内存（字节）
}

// metrics.k8s.io/v1beta1 PodMetricsList 的最小解析结构
type rawPodMetricsList struct {
	Items []struct {
		Metadata struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		Containers []struct {
			Usage struct {
				CPU    string `json:"cpu"`
				Memory string `json:"memory"`
			} `json:"usage"`
		} `json:"containers"`
	} `json:"items"`
}

// fetchRawValkeyCache 在指定固定 Valkey 键上执行「进程内 singleflight + 跨副本 SET NX 防击穿 + gzip JSON 读写」。
// Caller 取消仅中止当前等待，后台计算使用 context.WithoutCancel(ctx) 完成并回填缓存。
func fetchRawValkeyCache[T any](
	ctx context.Context,
	cacheKey string,
	lockKey string,
	sfKey string,
	ttl time.Duration,
	computeFn func(context.Context) (T, error),
) (T, error) {
	var zero T
	if computeFn == nil {
		return zero, errors.New("raw cache computeFn 不能为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}

	if ttl > 0 && strings.TrimSpace(cacheKey) != "" {
		if cached, ok := QueryCacheReadRaw[T](ctx, cacheKey); ok {
			return cached.Data, nil
		}
	}

	if strings.TrimSpace(sfKey) == "" {
		sfKey = cacheKey
	}

	ch := queryCacheSF.DoChan(sfKey, func() (any, error) {
		workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultQueryCacheComputeTimeout)
		defer cancel()

		computeAndCache := func() (T, error) {
			data, err := computeFn(workCtx)
			if err != nil {
				return zero, err
			}
			if ttl > 0 && strings.TrimSpace(cacheKey) != "" {
				QueryCacheWriteRaw(workCtx, cacheKey, ttl, defaultQueryCacheMaxBytes, data)
			}
			return data, nil
		}

		if ttl <= 0 || strings.TrimSpace(cacheKey) == "" {
			return computeAndCache()
		}

		rt := GetHARuntime()
		if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
			return computeAndCache()
		}

		if cached, ok := QueryCacheReadRaw[T](workCtx, cacheKey); ok {
			return cached.Data, nil
		}

		if strings.TrimSpace(lockKey) == "" {
			return computeAndCache()
		}

		lockToken := uuid.NewString()
		acquired, lockErr := rt.Redis.AcquireLock(workCtx, lockKey, lockToken, defaultQueryCacheLockTTL)
		if lockErr != nil {
			return computeAndCache()
		}
		if acquired {
			defer func() {
				relCtx, relCancel := context.WithTimeout(context.Background(), queryCacheRedisOpTimeout)
				defer relCancel()
				_, _ = rt.Redis.ReleaseLock(relCtx, lockKey, lockToken)
			}()
			if cached, ok := QueryCacheReadRaw[T](workCtx, cacheKey); ok {
				return cached.Data, nil
			}
			return computeAndCache()
		}

		if cached, ok := pollQueryCacheUntilReady[T](workCtx, cacheKey); ok {
			return cached.Data, nil
		}
		if err := workCtx.Err(); err != nil {
			return zero, err
		}
		return computeAndCache()
	})

	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return zero, res.Err
		}
		typed, ok := res.Val.(T)
		if !ok {
			return zero, fmt.Errorf("raw cache unexpected result type %T", res.Val)
		}
		return typed, nil
	}
}

// GetPodMetrics 返回各 Pod 的 CPU/内存用量；namespace 为空时返回全集群，非空时基于全集群快照按命名空间过滤。
// 若集群未安装 metrics-server，metrics.k8s.io 不可用，将返回错误（前端据此降级为 —）。
func (m *podMetrics) GetPodMetrics(client *kubernetes.Clientset, namespace string) ([]PodMetric, error) {
	return m.GetPodMetricsContext(context.Background(), client, namespace)
}

type podMetricsHTTPError struct {
	statusCode int
	err        error
}

func (e *podMetricsHTTPError) Error() string {
	return fmt.Sprintf("获取Pod指标失败（HTTP %d）: %v", e.statusCode, e.err)
}

func (e *podMetricsHTTPError) Unwrap() error {
	return e.err
}

func isPodMetricsForbiddenError(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *podMetricsHTTPError
	if errors.As(err, &httpErr) && httpErr.statusCode == http.StatusForbidden {
		return true
	}
	return apierrors.IsForbidden(err)
}

// GetPodMetricsContext 在调用方上下文内读取或共享缓存的全集群 Pod 指标快照，并在内存中按命名空间过滤；
// 当集群级 metrics.k8s.io 返回 403 且指定了 namespace 时，回退到命名空间作用域端点。
func (m *podMetrics) GetPodMetricsContext(ctx context.Context, client kubernetes.Interface, namespace string) ([]PodMetric, error) {
	if isNilK8sClient(client) {
		return nil, errors.New("集群客户端为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	ns := strings.TrimSpace(namespace)
	cluster := resolveClusterNameFromClient(client)
	normCluster := ""
	var (
		all []PodMetric
		err error
	)
	if cluster != "" {
		normCluster = K8s.Normalize(cluster)
		cacheKey := store.RedisKeyK8sPodMetrics(normCluster)
		lockKey := store.RedisKeyQueryCacheLock("k8s_metrics", HashQueryParts("pods", normCluster))
		all, err = fetchRawValkeyCache(ctx, cacheKey, lockKey, "raw:pod_metrics:"+normCluster, metricsSnapshotCacheTTL, func(workCtx context.Context) ([]PodMetric, error) {
			return m.fetchClusterPodMetrics(workCtx, client, ns != "")
		})
	} else {
		all, err = m.fetchClusterPodMetrics(ctx, client, ns != "")
	}
	if err != nil {
		if isPodMetricsForbiddenError(err) && ns != "" {
			var nsMetrics []PodMetric
			var nsErr error
			if normCluster != "" {
				cacheKey := store.RedisKeyK8sPodMetrics(normCluster + ":ns:" + ns)
				lockKey := store.RedisKeyQueryCacheLock("k8s_metrics", HashQueryParts("pods", normCluster, ns))
				nsMetrics, nsErr = fetchRawValkeyCache(ctx, cacheKey, lockKey, "raw:pod_metrics:"+normCluster+":ns:"+ns, metricsSnapshotCacheTTL, func(workCtx context.Context) ([]PodMetric, error) {
					return m.fetchNamespacePodMetrics(workCtx, client, ns)
				})
			} else {
				nsMetrics, nsErr = m.fetchNamespacePodMetrics(ctx, client, ns)
			}
			if nsErr != nil {
				return nil, nsErr
			}
			if nsMetrics == nil {
				return []PodMetric{}, nil
			}
			return nsMetrics, nil
		}
		return nil, err
	}
	if all == nil {
		all = []PodMetric{}
	}

	if ns == "" {
		return all, nil
	}
	filtered := make([]PodMetric, 0, len(all))
	for _, item := range all {
		if item.Namespace == ns {
			filtered = append(filtered, item)
		}
	}
	return filtered, nil
}

func (m *podMetrics) fetchClusterPodMetrics(ctx context.Context, client kubernetes.Interface, quietOnForbidden bool) ([]PodMetric, error) {
	return m.fetchPodMetricsAtPath(ctx, client, "/apis/metrics.k8s.io/v1beta1/pods", quietOnForbidden)
}

func (m *podMetrics) fetchNamespacePodMetrics(ctx context.Context, client kubernetes.Interface, namespace string) ([]PodMetric, error) {
	path := fmt.Sprintf("/apis/metrics.k8s.io/v1beta1/namespaces/%s/pods", url.PathEscape(namespace))
	return m.fetchPodMetricsAtPath(ctx, client, path, false)
}

func (m *podMetrics) fetchPodMetricsAtPath(ctx context.Context, client kubernetes.Interface, path string, quietOnForbidden bool) ([]PodMetric, error) {
	callCtx, cancel := boundedShortContext(ctx)
	defer cancel()

	var statusCode int
	result := client.Discovery().RESTClient().
		Get().
		AbsPath(path).
		Do(callCtx)
	raw, err := result.StatusCode(&statusCode).Raw()
	if err != nil {
		wrapped := &podMetricsHTTPError{statusCode: statusCode, err: err}
		if !(quietOnForbidden && (statusCode == http.StatusForbidden || apierrors.IsForbidden(err))) {
			logger.Error(wrapped)
		}
		return nil, wrapped
	}

	var ml rawPodMetricsList
	if err := json.Unmarshal(raw, &ml); err != nil {
		return nil, errors.New("解析Pod指标失败, " + err.Error())
	}

	out := make([]PodMetric, 0, len(ml.Items))
	for _, it := range ml.Items {
		pm := PodMetric{
			Name:      it.Metadata.Name,
			Namespace: it.Metadata.Namespace,
		}
		// Pod 用量 = 其所有容器用量之和
		for _, c := range it.Containers {
			cpuQ, _ := resource.ParseQuantity(c.Usage.CPU)
			memQ, _ := resource.ParseQuantity(c.Usage.Memory)
			pm.CPUUsageMilli += cpuQ.MilliValue()
			pm.MemUsageBytes += memQ.Value()
		}
		out = append(out, pm)
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("metrics.k8s.io 未返回Pod指标")
	}
	return out, nil
}
