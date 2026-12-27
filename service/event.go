package service

import (
	"github.com/yunzck8s/KubeZhiwei/config"
	"context"
	"encoding/json"
	"github.com/yunzck8s/KubeZhiwei/model"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wonderivan/logger"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
)

// OOMEvent 定义OOM事件数据结构
type OOMEvent struct {
	ServiceName string    `json:"serviceName"`
	Version     string    `json:"version"`
	Time        time.Time `json:"time"`
	NodeName    string    `json:"nodeName"`
	PodName     string    `json:"podName"`
	Type        string    `json:"type"`
	Event       string    `json:"event"`
}

// EventService 事件处理服务主体
type EventService struct {
	client      kubernetes.Interface
	outputFile  string
	mutex       sync.Mutex
	clusterName string
}

func NewEventService(client kubernetes.Interface) *EventService {
	return &EventService{
		client:      client,
		clusterName: "TST-1", // 默认集群名称，可根据需要修改
	}
}

// getCurrentDatePath 获取当前日期的文件路径
func (s *EventService) getCurrentDatePath() string {
	currentDate := time.Now().Format("20060102")
	return filepath.Join("/deployment/deploy/events", currentDate, "backend-oom.json")
}

// Run 启动事件监听（阻塞直至进程退出）
func (s *EventService) Run() {
	s.RunWithContext(context.Background())
}

// RunWithContext 启动事件监听并在 ctx 取消时移除处理器并返回。
// 当 InformerMgr 已为该集群维护共享 Events Informer 时直接挂载处理器，避免重复创建全集群 Watch；
// 仅在无共享 Informer 时（如使用 fake client 的单测）回退创建独立 SharedInformerFactory。
func (s *EventService) RunWithContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}

	handler := cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			event, ok := obj.(*v1.Event)
			if !ok || event == nil {
				return
			}
			// 双重过滤：命名空间 + 事件原因
			if event.InvolvedObject.Namespace == config.AppNamespace() &&
				event.Reason == "OOMKilled" {
				s.handleOOMEvent(event)
			}
		},
	}

	if cluster := s.resolveSharedInformerCluster(); cluster != "" {
		if sharedInformer, ok := InformerMgr.GetEventInformer(cluster); ok && sharedInformer != nil {
			s.clusterName = cluster
			reg, err := sharedInformer.AddEventHandler(handler)
			if err != nil {
				logger.Error("向共享 Events Informer 注册 OOM 处理器失败: %v", err)
				return
			}
			<-ctx.Done()
			if reg != nil {
				if err := sharedInformer.RemoveEventHandler(reg); err != nil {
					logger.Warn("移除共享 Events Informer 的 OOM 处理器失败: %v", err)
				}
			}
			return
		}
	}

	if s.client == nil {
		<-ctx.Done()
		return
	}

	// 回退：无共享 Event Informer 时创建独立 InformerFactory（如单测 fake client）
	factory := informers.NewSharedInformerFactory(s.client, time.Hour*6)
	eventInformer := factory.Core().V1().Events().Informer()
	reg, err := eventInformer.AddEventHandler(handler)
	if err != nil {
		logger.Error("向独立 Events Informer 注册 OOM 处理器失败: %v", err)
		return
	}

	stopCh := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(stopCh)
	}()

	factory.Start(stopCh)
	factory.WaitForCacheSync(stopCh)

	<-stopCh
	if reg != nil {
		_ = eventInformer.RemoveEventHandler(reg)
	}
}

func (s *EventService) resolveSharedInformerCluster() string {
	cs, ok := s.client.(*kubernetes.Clientset)
	if !ok || cs == nil {
		return ""
	}
	if cluster := GetClusterNameFromClient(cs); cluster != "" {
		return cluster
	}
	return K8s.Normalize("")
}

// 专用版本获取逻辑
func getPodVersion(pod *v1.Pod) string {
	// 按优先级依次检查不同的版本标签
	if version := pod.Labels["app.kubernetes.io/version"]; version != "" {
		return version
	}
	if version := pod.Labels["version"]; version != "" {
		return version
	}
	if version := pod.Labels["app.version"]; version != "" {
		return version
	}
	// 尝试从镜像标签获取版本
	if len(pod.Spec.Containers) > 0 {
		// 获取第一个容器的镜像标签
		image := pod.Spec.Containers[0].Image
		parts := strings.Split(image, ":")
		if len(parts) > 1 {
			return parts[1] // 返回镜像标签作为版本
		}
	}
	return "unknown"
}

// handleOOMEvent 处理OOM事件
func (s *EventService) handleOOMEvent(event *v1.Event) {
	// 获取关联Pod的详细信息
	podCtx, cancel := ContextHelper.WithShortTimeout()
	defer cancel()
	pod, err := s.client.CoreV1().Pods(event.InvolvedObject.Namespace).Get(
		podCtx,
		event.InvolvedObject.Name,
		metav1.GetOptions{},
	)

	if err != nil {
		return
	}

	// 获取完整的文件路径
	s.outputFile = s.getCurrentDatePath()

	// 安全获取标签值
	getLabel := func(labels map[string]string, key string) string {
		if val, exists := labels[key]; exists {
			return val
		}
		return "unknown"
	}

	serviceName := getLabel(pod.Labels, "app")
	version := getPodVersion(pod)

	// 构建事件对象
	oomEvent := OOMEvent{
		ServiceName: serviceName,
		Version:     version,
		Time:        event.CreationTimestamp.Time,
		NodeName:    pod.Spec.NodeName,
		PodName:     pod.ObjectMeta.Name,
		Type:        "metrics",
		Event:       "OOMKilled",
	}

	// 加锁保证文件操作原子性
	s.mutex.Lock()
	defer s.mutex.Unlock()

	// 读取已有事件
	var existingEvents []OOMEvent
	if data, err := os.ReadFile(s.outputFile); err == nil {
		json.Unmarshal(data, &existingEvents)
	}

	// 追加新事件
	updatedEvents := append(existingEvents, oomEvent)

	// 序列化为JSON
	jsonData, err := json.MarshalIndent(updatedEvents, "", "  ")
	if err != nil {
		return
	}

	// 确保目录存在（修改为使用日期目录）
	if err := os.MkdirAll(filepath.Dir(s.outputFile), 0755); err != nil {
		return
	}

	// 写入文件
	if err := os.WriteFile(s.outputFile, jsonData, 0644); err != nil {
		return
	}

	// 触发OOM Dump服务处理（如果已初始化）
	if OOMDump != nil {
		oomEventInfo := &model.OOMEventInfo{
			Cluster:     s.clusterName,
			Namespace:   event.InvolvedObject.Namespace,
			PodName:     pod.ObjectMeta.Name,
			ServiceName: serviceName,
			NodeName:    pod.Spec.NodeName,
			Version:     version,
			Time:        event.CreationTimestamp.Time,
		}
		go OOMDump.HandleOOMEvent(context.Background(), oomEventInfo)
	}
}
