package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/wonderivan/logger"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"github.com/yunzck8s/KubeZhiwei/config"
	"sort"
	"strings"
)

var K8s k8s

type k8s struct {
	//提供多集群client
	ClientMap map[string]*kubernetes.Clientset
	//提供集群REST配置
	RestConfigMap map[string]*rest.Config
	//提供集群列表功能
	KubeConfMap map[string]string
	//唯一注册的集群键，Init 时确定，供 Normalize 使用
	defaultCluster string
}

// Normalize 把任意集群名（含空串、未知名）归一到已注册的集群键。
//
// 平台只服务单集群，但外部调用方仍会在请求里带
// cluster 字段——一律忽略其取值，保证调用不报错、行为与不传时完全一致。
//
// 必须在解析入口就归一化，而不是只放宽 GetClient：informer 快路径
// （deployment.go / pod.go / allres_cache.go）用 InformerMgr.IsSynced(clusterName)
// 门控，缓存也按集群名建 key。若放任未知名流下去，列表请求会静默退化成全量
// apiserver List，缓存还会被任意字符串撑爆。
func (k *k8s) Normalize(cluster string) string {
	// 精确命中已注册集群时原样返回（多集群配置下仍可正常工作）
	if _, ok := k.ClientMap[cluster]; ok {
		return cluster
	}
	// 尚无集群注册时原样返回：绝不把一个具体取值抹成空串，
	// 否则「按 X 过滤」会被静默放宽成「不过滤」
	if k.defaultCluster == "" {
		return cluster
	}
	return k.defaultCluster
}

// 根据集群名获取client；集群名一律经 Normalize 归一，不会因未知名报错
func (k *k8s) GetClient(cluster string) (*kubernetes.Clientset, error) {
	name := k.Normalize(cluster)
	client, ok := k.ClientMap[name]
	if !ok {
		return nil, errors.New(fmt.Sprintf("集群:%s不存在，无法获取client\n", name))
	}
	return client, nil
}

// 根据集群名获取RestConfig；集群名一律经 Normalize 归一
func (k *k8s) GetRestConfig(cluster string) (*rest.Config, error) {
	name := k.Normalize(cluster)
	restConfig, ok := k.RestConfigMap[name]
	if !ok {
		return nil, errors.New(fmt.Sprintf("集群:%s不存在，无法获取RestConfig\n", name))
	}
	return restConfig, nil
}

// RegisterInClusterClient 注册 in-cluster 单集群客户端并更新 defaultCluster，返回最终生效的集群键。
func (k *k8s) RegisterInClusterClient(clusterName string, conf *rest.Config, clientSet *kubernetes.Clientset) string {
	name := strings.TrimSpace(clusterName)
	if name == "" {
		name = "TST-1"
	}
	if k.ClientMap == nil {
		k.ClientMap = make(map[string]*kubernetes.Clientset, 1)
	}
	if k.RestConfigMap == nil {
		k.RestConfigMap = make(map[string]*rest.Config, 1)
	}
	if k.KubeConfMap == nil {
		k.KubeConfMap = make(map[string]string, 1)
	}
	k.ClientMap[name] = clientSet
	k.RestConfigMap[name] = conf
	k.KubeConfMap[name] = "in-cluster"
	k.defaultCluster = name
	return name
}

// 初始化client
func (k *k8s) Init() {
	k.ClientMap = make(map[string]*kubernetes.Clientset, 0)
	k.RestConfigMap = make(map[string]*rest.Config, 0)
	k.KubeConfMap = make(map[string]string, 0)

	// inCluster 模式：使用 Pod 的 ServiceAccount
	if config.InClusterMode {
		conf, err := rest.InClusterConfig()
		if err != nil {
			panic(fmt.Sprintf("创建InCluster配置失败: %v\n", err))
		}
		// 设置 QPS 和 Burst 限制，避免被 API Server 限流
		conf.QPS = 100
		conf.Burst = 200
		clientSet, err := kubernetes.NewForConfig(conf)
		if err != nil {
			panic(fmt.Sprintf("创建InCluster Client失败: %v\n", err))
		}
		clusterName := config.EffectiveInClusterName()
		name := k.RegisterInClusterClient(clusterName, conf, clientSet)
		logger.Info("使用InCluster模式，集群名: %s", name)
		// 异步初始化 Informer
		k.initInformers(name, clientSet)
		return
	}

	// 文件模式：从 kubeconfig 文件加载
	mp := make(map[string]string, 0)
	//反序列化
	if err := json.Unmarshal([]byte(config.Kubeconfigs), &mp); err != nil {
		panic(fmt.Sprintf("Kubeconfigs反序列化失败 %v\n", err))
	}
	k.KubeConfMap = mp
	//初始化client
	for key, value := range mp {
		conf, err := clientcmd.BuildConfigFromFlags("", value)
		if err != nil {
			panic(fmt.Sprintf("集群%s：创建K8s配置失败 %v\n", key, err))
		}
		// 设置 QPS 和 Burst 限制，避免被 API Server 限流
		conf.QPS = 100
		conf.Burst = 200
		clientSet, err := kubernetes.NewForConfig(conf)
		if err != nil {
			panic(fmt.Sprintf("集群%s：创建K8sClient失败 %v\n", key, err))
		}
		k.ClientMap[key] = clientSet
		k.RestConfigMap[key] = conf
		logger.Info(fmt.Sprintf("集群%s：创建K8sClient成功", key))
		// 异步初始化 Informer
		k.initInformers(key, clientSet)
	}
	// 归一化目标：按字典序取第一个，保证多次启动稳定（实际部署下只有 TST-1 一个）
	names := k.GetClusters()
	sort.Strings(names)
	if len(names) > 0 {
		k.defaultCluster = names[0]
	}
}

// initInformers 为集群初始化 Informer（异步）
func (k *k8s) initInformers(clusterName string, client *kubernetes.Clientset) {
	go func() {
		// 初始化 Informer
		if err := InformerMgr.InitClusterInformers(clusterName, client); err != nil {
			logger.Error(fmt.Sprintf("集群 %s Informer 初始化失败: %v", clusterName, err))
			return
		}

		// 等待缓存同步
		if !InformerMgr.WaitForCacheSync(clusterName) {
			logger.Error(fmt.Sprintf("集群 %s Informer 缓存同步失败", clusterName))
			return
		}

		logger.Info(fmt.Sprintf("集群 %s Informer 初始化完成", clusterName))
	}()
}

// GetClusters 获取所有集群名称
func (k *k8s) GetClusters() []string {
	clusters := make([]string, 0, len(k.KubeConfMap))
	for name := range k.KubeConfMap {
		clusters = append(clusters, name)
	}
	return clusters
}

// SetDefaultClusterForTest 仅供测试构造归一化目标（defaultCluster 由 Init 填充，不导出）
func (k *k8s) SetDefaultClusterForTest(name string) { k.defaultCluster = name }
