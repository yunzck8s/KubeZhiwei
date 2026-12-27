package service

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wonderivan/logger"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

// allResCache 资源数量缓存
type allResCache struct {
	mu           sync.RWMutex
	data         map[string]map[string]int // cluster -> resource -> count
	lastUpdate   map[string]time.Time      // cluster -> 最后更新时间
	cacheTTL     time.Duration             // 缓存有效期
	updating     map[string]*int32         // cluster -> 是否正在更新
	clientLookup func(cluster string) (kubernetes.Interface, error)
}

// AllResCache 全局缓存实例
var AllResCache = &allResCache{
	data:       make(map[string]map[string]int),
	lastUpdate: make(map[string]time.Time),
	cacheTTL:   time.Minute * 1, // 1分钟缓存有效期
	updating:   make(map[string]*int32),
}

type allResSpec struct {
	key         string
	resource    InformerResource
	listerCount func(*ClusterListers) (int, error)
	apiCount    func(context.Context, kubernetes.Interface) (int, error)
}

var allResSpecs = []allResSpec{
	{
		key:      "Nodes",
		resource: InformerNodes,
		listerCount: func(l *ClusterListers) (int, error) {
			items, err := l.Nodes.List(labels.Everything())
			return len(items), err
		},
		apiCount: func(ctx context.Context, c kubernetes.Interface) (int, error) {
			list, err := c.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
			if err != nil || list == nil {
				return 0, err
			}
			return len(list.Items), nil
		},
	},
	{
		key:      "Namespaces",
		resource: InformerNamespaces,
		listerCount: func(l *ClusterListers) (int, error) {
			items, err := l.Namespaces.List(labels.Everything())
			return len(items), err
		},
		apiCount: func(ctx context.Context, c kubernetes.Interface) (int, error) {
			list, err := c.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
			if err != nil || list == nil {
				return 0, err
			}
			return len(list.Items), nil
		},
	},
	{
		key:      "Pods",
		resource: InformerPods,
		listerCount: func(l *ClusterListers) (int, error) {
			items, err := l.Pods.List(labels.Everything())
			return len(items), err
		},
		apiCount: func(ctx context.Context, c kubernetes.Interface) (int, error) {
			list, err := c.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
			if err != nil || list == nil {
				return 0, err
			}
			return len(list.Items), nil
		},
	},
	{
		key:      "Deployments",
		resource: InformerDeployments,
		listerCount: func(l *ClusterListers) (int, error) {
			items, err := l.Deployments.List(labels.Everything())
			return len(items), err
		},
		apiCount: func(ctx context.Context, c kubernetes.Interface) (int, error) {
			list, err := c.AppsV1().Deployments("").List(ctx, metav1.ListOptions{})
			if err != nil || list == nil {
				return 0, err
			}
			return len(list.Items), nil
		},
	},
	{
		key:      "StatefulSets",
		resource: InformerStatefulSets,
		listerCount: func(l *ClusterListers) (int, error) {
			items, err := l.StatefulSets.List(labels.Everything())
			return len(items), err
		},
		apiCount: func(ctx context.Context, c kubernetes.Interface) (int, error) {
			list, err := c.AppsV1().StatefulSets("").List(ctx, metav1.ListOptions{})
			if err != nil || list == nil {
				return 0, err
			}
			return len(list.Items), nil
		},
	},
	{
		key:      "DaemonSets",
		resource: InformerDaemonSets,
		listerCount: func(l *ClusterListers) (int, error) {
			items, err := l.DaemonSets.List(labels.Everything())
			return len(items), err
		},
		apiCount: func(ctx context.Context, c kubernetes.Interface) (int, error) {
			list, err := c.AppsV1().DaemonSets("").List(ctx, metav1.ListOptions{})
			if err != nil || list == nil {
				return 0, err
			}
			return len(list.Items), nil
		},
	},
	{
		key:      "Services",
		resource: InformerServices,
		listerCount: func(l *ClusterListers) (int, error) {
			items, err := l.Services.List(labels.Everything())
			return len(items), err
		},
		apiCount: func(ctx context.Context, c kubernetes.Interface) (int, error) {
			list, err := c.CoreV1().Services("").List(ctx, metav1.ListOptions{})
			if err != nil || list == nil {
				return 0, err
			}
			return len(list.Items), nil
		},
	},
	{
		key:      "ConfigMaps",
		resource: InformerConfigMaps,
		listerCount: func(l *ClusterListers) (int, error) {
			items, err := l.ConfigMaps.List(labels.Everything())
			return len(items), err
		},
		apiCount: func(ctx context.Context, c kubernetes.Interface) (int, error) {
			list, err := c.CoreV1().ConfigMaps("").List(ctx, metav1.ListOptions{})
			if err != nil || list == nil {
				return 0, err
			}
			return len(list.Items), nil
		},
	},
	{
		key:      "Secrets",
		resource: InformerSecrets,
		listerCount: func(l *ClusterListers) (int, error) {
			items, err := l.Secrets.List(labels.Everything())
			return len(items), err
		},
		apiCount: func(ctx context.Context, c kubernetes.Interface) (int, error) {
			list, err := c.CoreV1().Secrets("").List(ctx, metav1.ListOptions{})
			if err != nil || list == nil {
				return 0, err
			}
			return len(list.Items), nil
		},
	},
	{
		key:      "PVs",
		resource: InformerPVs,
		listerCount: func(l *ClusterListers) (int, error) {
			items, err := l.PVs.List(labels.Everything())
			return len(items), err
		},
		apiCount: func(ctx context.Context, c kubernetes.Interface) (int, error) {
			list, err := c.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{})
			if err != nil || list == nil {
				return 0, err
			}
			return len(list.Items), nil
		},
	},
	{
		key:      "Jobs",
		resource: InformerJobs,
		listerCount: func(l *ClusterListers) (int, error) {
			items, err := l.Jobs.List(labels.Everything())
			return len(items), err
		},
		apiCount: func(ctx context.Context, c kubernetes.Interface) (int, error) {
			list, err := c.BatchV1().Jobs("").List(ctx, metav1.ListOptions{})
			if err != nil || list == nil {
				return 0, err
			}
			return len(list.Items), nil
		},
	},
	{
		key:      "Ingresses",
		resource: InformerIngresses,
		listerCount: func(l *ClusterListers) (int, error) {
			items, err := l.Ingresses.List(labels.Everything())
			return len(items), err
		},
		apiCount: func(ctx context.Context, c kubernetes.Interface) (int, error) {
			list, err := c.NetworkingV1().Ingresses("").List(ctx, metav1.ListOptions{})
			if err != nil || list == nil {
				return 0, err
			}
			return len(list.Items), nil
		},
	},
}

func (a *allResCache) resolveClient(cluster string) (kubernetes.Interface, error) {
	if a.clientLookup != nil {
		return a.clientLookup(cluster)
	}
	return K8s.GetClient(cluster)
}

// GetAllNumCached 从缓存获取资源数量，如果缓存过期则刷新。
// 对已同步的单个资源优先读 Informer Lister，仅对未同步的资源局部回退至直接 API List。
func (a *allResCache) GetAllNumCached(cluster string) (map[string]int, error) {
	cluster = K8s.Normalize(cluster)

	// 检查集群是否已初始化 Informer Lister；未初始化时回退到直接 API 调用
	if listers, err := InformerMgr.GetListers(cluster); err != nil || listers == nil {
		logger.Warn(fmt.Sprintf("集群 %s 的 Informer 尚未初始化，回退到直接 API 调用", cluster))
		client, err := K8s.GetClient(cluster)
		if err != nil {
			return nil, err
		}
		data, _ := AllRes.GetAllNum(client)
		return data, nil
	}

	a.mu.RLock()
	cachedData, hasCache := a.data[cluster]
	lastUpdate, hasLastUpdate := a.lastUpdate[cluster]
	a.mu.RUnlock()

	// 检查缓存是否有效
	cacheValid := hasCache && hasLastUpdate && time.Since(lastUpdate) < a.cacheTTL

	if cacheValid {
		// 缓存有效，直接返回
		return a.copyData(cachedData), nil
	}

	// 缓存无效，按资源同步状态从 Lister + 局部 API 回落刷新
	return a.refreshFromLister(cluster)
}

// refreshFromLister 从 Lister 刷新缓存（仅对未同步资源局部回落到直接 API 调用）
func (a *allResCache) refreshFromLister(cluster string) (map[string]int, error) {
	// 使用原子操作防止并发刷新
	a.mu.Lock()
	if a.updating[cluster] == nil {
		var flag int32 = 0
		a.updating[cluster] = &flag
	}
	a.mu.Unlock()

	// 尝试获取更新锁
	if !atomic.CompareAndSwapInt32(a.updating[cluster], 0, 1) {
		// 另一个 goroutine 正在更新，等待后返回缓存
		time.Sleep(100 * time.Millisecond)
		a.mu.RLock()
		cachedData := a.data[cluster]
		a.mu.RUnlock()
		if cachedData != nil {
			return a.copyData(cachedData), nil
		}
	}
	defer atomic.StoreInt32(a.updating[cluster], 0)

	listers, err := InformerMgr.GetListers(cluster)
	if err != nil || listers == nil {
		return nil, err
	}

	data := make(map[string]int, len(allResSpecs))
	var fallbackSpecs []allResSpec

	for _, spec := range allResSpecs {
		if InformerMgr.IsResourceSynced(cluster, spec.resource) {
			if cnt, lErr := spec.listerCount(listers); lErr == nil {
				data[spec.key] = cnt
				continue
			} else {
				logger.Warn(fmt.Sprintf("集群 %s 资源 %s 从 Lister 计数失败，局部回落 API: %v", cluster, spec.key, lErr))
			}
		}
		fallbackSpecs = append(fallbackSpecs, spec)
	}

	if len(fallbackSpecs) > 0 {
		client, cErr := a.resolveClient(cluster)
		if cErr != nil {
			logger.Warn(fmt.Sprintf("集群 %s 部分资源未同步且获取 K8s 客户端失败: %v", cluster, cErr))
		} else if client != nil {
			ctx, cancel := ContextHelper.WithDefaultTimeout()
			defer cancel()

			counts := make([]int, len(fallbackSpecs))
			errs := make([]error, len(fallbackSpecs))
			var wg sync.WaitGroup
			wg.Add(len(fallbackSpecs))
			for i, spec := range fallbackSpecs {
				go func(idx int, s allResSpec) {
					defer wg.Done()
					counts[idx], errs[idx] = s.apiCount(ctx, client)
				}(i, spec)
			}
			wg.Wait()

			for i, spec := range fallbackSpecs {
				if errs[i] != nil {
					logger.Warn(fmt.Sprintf("集群 %s 资源 %s 局部回落 API List 失败: %v", cluster, spec.key, errs[i]))
					continue
				}
				data[spec.key] = counts[i]
			}
		}
	}

	// 更新缓存
	a.mu.Lock()
	a.data[cluster] = data
	a.lastUpdate[cluster] = time.Now()
	a.mu.Unlock()

	logger.Info(fmt.Sprintf("集群 %s 资源数量缓存已刷新（Lister %d 项，局部 API 回落 %d 项）", cluster, len(allResSpecs)-len(fallbackSpecs), len(fallbackSpecs)))
	return a.copyData(data), nil
}

// GetAllNumFromClient 根据 client 获取资源数量（自动判断使用缓存或直接调用）
func (a *allResCache) GetAllNumFromClient(client *kubernetes.Clientset) (map[string]int, error) {
	clusterName := GetClusterNameFromClient(client)
	if clusterName == "" {
		// 无法识别集群，回退到直接 API 调用
		data, _ := AllRes.GetAllNum(client)
		return data, nil
	}
	return a.GetAllNumCached(clusterName)
}

// copyData 复制数据，防止外部修改
func (a *allResCache) copyData(data map[string]int) map[string]int {
	result := make(map[string]int, len(data))
	for k, v := range data {
		result[k] = v
	}
	return result
}

// InvalidateCache 使指定集群的缓存失效
func (a *allResCache) InvalidateCache(cluster string) {
	cluster = K8s.Normalize(cluster)
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.data, cluster)
	delete(a.lastUpdate, cluster)
}

// SetCacheTTL 设置缓存有效期
func (a *allResCache) SetCacheTTL(ttl time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cacheTTL = ttl
}
