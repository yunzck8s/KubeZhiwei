package service

import (
	"fmt"
	"sync"
	"time"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	appslisters "k8s.io/client-go/listers/apps/v1"
	batchlisters "k8s.io/client-go/listers/batch/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	networkinglisters "k8s.io/client-go/listers/networking/v1"
	"k8s.io/client-go/tools/cache"
)

// DefaultResyncPeriod 默认的 Informer 重同步周期
const DefaultResyncPeriod = time.Minute * 30

// InformerResource 标识受 InformerManager 管理的单个 K8s 资源类型
type InformerResource string

const (
	InformerPods         InformerResource = "pods"
	InformerNodes        InformerResource = "nodes"
	InformerNamespaces   InformerResource = "namespaces"
	InformerServices     InformerResource = "services"
	InformerConfigMaps   InformerResource = "configmaps"
	InformerSecrets      InformerResource = "secrets"
	InformerPVs          InformerResource = "pvs"
	InformerDeployments  InformerResource = "deployments"
	InformerStatefulSets InformerResource = "statefulsets"
	InformerDaemonSets   InformerResource = "daemonsets"
	InformerReplicaSets  InformerResource = "replicasets"
	InformerJobs         InformerResource = "jobs"
	InformerCronJobs     InformerResource = "cronjobs"
	InformerIngresses    InformerResource = "ingresses"
	InformerEvents       InformerResource = "events"
)

// InformerManager 管理每个集群的 SharedInformerFactory
type InformerManager struct {
	mu        sync.RWMutex
	factories map[string]informers.SharedInformerFactory
	listers   map[string]*ClusterListers
	stopChs   map[string]chan struct{}
}

// ClusterListers 封装每个集群的所有 Lister
type ClusterListers struct {
	// Core V1
	Pods       corelisters.PodLister
	Nodes      corelisters.NodeLister
	Namespaces corelisters.NamespaceLister
	Services   corelisters.ServiceLister
	ConfigMaps corelisters.ConfigMapLister
	Secrets    corelisters.SecretLister
	PVs        corelisters.PersistentVolumeLister
	Events     corelisters.EventLister

	// Apps V1
	Deployments  appslisters.DeploymentLister
	StatefulSets appslisters.StatefulSetLister
	DaemonSets   appslisters.DaemonSetLister
	ReplicaSets  appslisters.ReplicaSetLister

	// Batch V1
	Jobs     batchlisters.JobLister
	CronJobs batchlisters.CronJobLister

	// Networking V1
	Ingresses networkinglisters.IngressLister

	// 同步状态
	HasSynced func() bool

	// 按资源维度隔离的 HasSynced 检查及共享 Event Informer
	syncedFuncs   map[InformerResource]func() bool
	eventInformer cache.SharedIndexInformer
}

func (cl *ClusterListers) hasListerFor(res InformerResource) bool {
	if cl == nil {
		return false
	}
	switch res {
	case InformerPods:
		return cl.Pods != nil
	case InformerNodes:
		return cl.Nodes != nil
	case InformerNamespaces:
		return cl.Namespaces != nil
	case InformerServices:
		return cl.Services != nil
	case InformerConfigMaps:
		return cl.ConfigMaps != nil
	case InformerSecrets:
		return cl.Secrets != nil
	case InformerPVs:
		return cl.PVs != nil
	case InformerDeployments:
		return cl.Deployments != nil
	case InformerStatefulSets:
		return cl.StatefulSets != nil
	case InformerDaemonSets:
		return cl.DaemonSets != nil
	case InformerReplicaSets:
		return cl.ReplicaSets != nil
	case InformerJobs:
		return cl.Jobs != nil
	case InformerCronJobs:
		return cl.CronJobs != nil
	case InformerIngresses:
		return cl.Ingresses != nil
	case InformerEvents:
		return cl.Events != nil
	default:
		return false
	}
}

// stripInformerObject 在对象写入 Informer 本地缓存前剥离 ManagedFields 与 Secret 明文字节负载，
// 保留 Secret 的键名映射与 Type 元数据以支持脱敏列表查询。
func stripInformerObject(obj interface{}) (interface{}, error) {
	if obj == nil {
		return nil, nil
	}
	if acc, err := meta.Accessor(obj); err == nil && acc != nil {
		acc.SetManagedFields(nil)
	}
	if sec, ok := obj.(*corev1.Secret); ok && sec != nil {
		for k := range sec.Data {
			sec.Data[k] = nil
		}
		sec.StringData = nil
	}
	return obj, nil
}

// InformerMgr 全局 InformerManager 单例
var InformerMgr = &InformerManager{
	factories: make(map[string]informers.SharedInformerFactory),
	listers:   make(map[string]*ClusterListers),
	stopChs:   make(map[string]chan struct{}),
}

// InitClusterInformers 为指定集群初始化所有 Informer
func (im *InformerManager) InitClusterInformers(clusterName string, client kubernetes.Interface) error {
	if client == nil {
		return fmt.Errorf("集群 %s 的客户端为空", clusterName)
	}
	if cs, ok := client.(*kubernetes.Clientset); ok && cs == nil {
		return fmt.Errorf("集群 %s 的客户端为空", clusterName)
	}

	im.mu.Lock()
	defer im.mu.Unlock()

	// 检查是否已经初始化
	if _, exists := im.factories[clusterName]; exists {
		logger.Info(fmt.Sprintf("集群 %s 的 Informer 已存在，跳过初始化", clusterName))
		return nil
	}

	logger.Info(fmt.Sprintf("开始为集群 %s 初始化 Informer...", clusterName))

	// 创建 SharedInformerFactory（注入缓存裁剪 Transform）
	factory := informers.NewSharedInformerFactoryWithOptions(
		client,
		DefaultResyncPeriod,
		informers.WithTransform(stripInformerObject),
	)

	// 创建各资源的 Informer 并获取 Lister
	listers := &ClusterListers{}

	// Core V1 资源
	podInformer := factory.Core().V1().Pods()
	nodeInformer := factory.Core().V1().Nodes()
	nsInformer := factory.Core().V1().Namespaces()
	svcInformer := factory.Core().V1().Services()
	cmInformer := factory.Core().V1().ConfigMaps()
	secretInformer := factory.Core().V1().Secrets()
	pvInformer := factory.Core().V1().PersistentVolumes()
	eventInformer := factory.Core().V1().Events()

	listers.Pods = podInformer.Lister()
	listers.Nodes = nodeInformer.Lister()
	listers.Namespaces = nsInformer.Lister()
	listers.Services = svcInformer.Lister()
	listers.ConfigMaps = cmInformer.Lister()
	listers.Secrets = secretInformer.Lister()
	listers.PVs = pvInformer.Lister()
	listers.Events = eventInformer.Lister()
	listers.eventInformer = eventInformer.Informer()

	// Apps V1 资源
	deployInformer := factory.Apps().V1().Deployments()
	stsInformer := factory.Apps().V1().StatefulSets()
	dsInformer := factory.Apps().V1().DaemonSets()
	rsInformer := factory.Apps().V1().ReplicaSets()

	listers.Deployments = deployInformer.Lister()
	listers.StatefulSets = stsInformer.Lister()
	listers.DaemonSets = dsInformer.Lister()
	listers.ReplicaSets = rsInformer.Lister()

	// Batch V1 资源
	jobInformer := factory.Batch().V1().Jobs()
	cronJobInformer := factory.Batch().V1().CronJobs()
	listers.Jobs = jobInformer.Lister()
	listers.CronJobs = cronJobInformer.Lister()

	// Networking V1 资源
	ingressInformer := factory.Networking().V1().Ingresses()
	listers.Ingresses = ingressInformer.Lister()

	// 按资源登记独立的 HasSynced 检查，避免单个 RBAC 受限资源拖垮其余资源
	listers.syncedFuncs = map[InformerResource]func() bool{
		InformerPods:         podInformer.Informer().HasSynced,
		InformerNodes:        nodeInformer.Informer().HasSynced,
		InformerNamespaces:   nsInformer.Informer().HasSynced,
		InformerServices:     svcInformer.Informer().HasSynced,
		InformerConfigMaps:   cmInformer.Informer().HasSynced,
		InformerSecrets:      secretInformer.Informer().HasSynced,
		InformerPVs:          pvInformer.Informer().HasSynced,
		InformerDeployments:  deployInformer.Informer().HasSynced,
		InformerStatefulSets: stsInformer.Informer().HasSynced,
		InformerDaemonSets:   dsInformer.Informer().HasSynced,
		InformerReplicaSets:  rsInformer.Informer().HasSynced,
		InformerJobs:         jobInformer.Informer().HasSynced,
		InformerCronJobs:     cronJobInformer.Informer().HasSynced,
		InformerIngresses:    ingressInformer.Informer().HasSynced,
		InformerEvents:       eventInformer.Informer().HasSynced,
	}

	// 兼容旧版 IsSynced 调用：仅校验核心工作负载相关 Informer，避免边缘资源 RBAC 失败阻塞核心快路径
	listers.HasSynced = func() bool {
		return podInformer.Informer().HasSynced() &&
			nodeInformer.Informer().HasSynced() &&
			nsInformer.Informer().HasSynced() &&
			svcInformer.Informer().HasSynced() &&
			deployInformer.Informer().HasSynced() &&
			rsInformer.Informer().HasSynced()
	}

	// 保存 factory 和 listers
	im.factories[clusterName] = factory
	im.listers[clusterName] = listers

	// 创建 stop channel
	stopCh := make(chan struct{})
	im.stopChs[clusterName] = stopCh

	// 启动所有 Informer
	factory.Start(stopCh)

	logger.Info(fmt.Sprintf("集群 %s 的 Informer 启动完成，等待缓存同步...", clusterName))

	return nil
}

// WaitForCacheSync 等待指定集群的缓存同步完成
func (im *InformerManager) WaitForCacheSync(clusterName string) bool {
	im.mu.RLock()
	factory, exists := im.factories[clusterName]
	stopCh := im.stopChs[clusterName]
	im.mu.RUnlock()

	if !exists {
		logger.Error(fmt.Sprintf("集群 %s 的 Informer 未初始化", clusterName))
		return false
	}

	// 等待所有 Informer 同步
	syncedMap := factory.WaitForCacheSync(stopCh)

	allSynced := true
	for informerType, synced := range syncedMap {
		if !synced {
			logger.Error(fmt.Sprintf("集群 %s 的 %v Informer 同步失败", clusterName, informerType))
			allSynced = false
		}
	}

	if allSynced {
		logger.Info(fmt.Sprintf("集群 %s 的所有 Informer 缓存同步完成", clusterName))
	}

	return allSynced
}

// GetListers 获取指定集群的 Lister 集合
func (im *InformerManager) GetListers(clusterName string) (*ClusterListers, error) {
	im.mu.RLock()
	defer im.mu.RUnlock()

	listers, exists := im.listers[clusterName]
	if !exists {
		return nil, fmt.Errorf("集群 %s 的 Lister 未初始化", clusterName)
	}

	return listers, nil
}

// IsSynced 检查指定集群的核心缓存是否已同步
func (im *InformerManager) IsSynced(clusterName string) bool {
	im.mu.RLock()
	defer im.mu.RUnlock()

	listers, exists := im.listers[clusterName]
	if !exists || listers == nil || listers.HasSynced == nil {
		return false
	}

	return listers.HasSynced()
}

// IsResourceSynced 检查指定集群的特定资源 Informer 是否已同步（按资源隔离）。
func (im *InformerManager) IsResourceSynced(clusterName string, res InformerResource) bool {
	im.mu.RLock()
	defer im.mu.RUnlock()

	listers, exists := im.listers[clusterName]
	if !exists || listers == nil {
		return false
	}
	if listers.syncedFuncs != nil {
		fn, ok := listers.syncedFuncs[res]
		return ok && fn != nil && fn()
	}
	// 兼容仅填充单个 Lister 与 HasSynced 的单测 mock
	return listers.HasSynced != nil && listers.HasSynced() && listers.hasListerFor(res)
}

// GetEventInformer 获取指定集群共享的 Core V1 Events SharedIndexInformer。
func (im *InformerManager) GetEventInformer(clusterName string) (cache.SharedIndexInformer, bool) {
	im.mu.RLock()
	defer im.mu.RUnlock()

	listers, exists := im.listers[clusterName]
	if !exists || listers == nil || listers.eventInformer == nil {
		return nil, false
	}
	return listers.eventInformer, true
}

// StopCluster 停止指定集群的所有 Informer
func (im *InformerManager) StopCluster(clusterName string) {
	im.mu.Lock()
	defer im.mu.Unlock()

	if stopCh, exists := im.stopChs[clusterName]; exists {
		close(stopCh)
		delete(im.stopChs, clusterName)
		delete(im.factories, clusterName)
		delete(im.listers, clusterName)
		logger.Info(fmt.Sprintf("集群 %s 的 Informer 已停止", clusterName))
	}
}

// StopAll 停止所有集群的 Informer
func (im *InformerManager) StopAll() {
	im.mu.Lock()
	defer im.mu.Unlock()

	for clusterName, stopCh := range im.stopChs {
		close(stopCh)
		logger.Info(fmt.Sprintf("集群 %s 的 Informer 已停止", clusterName))
	}

	im.factories = make(map[string]informers.SharedInformerFactory)
	im.listers = make(map[string]*ClusterListers)
	im.stopChs = make(map[string]chan struct{})
}

// GetClusterNameFromClient 根据 client 获取集群名称
func GetClusterNameFromClient(client *kubernetes.Clientset) string {
	for name, c := range K8s.ClientMap {
		if c == client {
			return name
		}
	}
	return ""
}

func resolveClusterNameFromClient(client kubernetes.Interface) string {
	if client == nil {
		return ""
	}
	if cs, ok := client.(*kubernetes.Clientset); ok && cs != nil {
		return GetClusterNameFromClient(cs)
	}
	return ""
}
