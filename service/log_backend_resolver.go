package service

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	logBackendCacheTTL  = 10 * time.Minute
	logDiscoveryTimeout = 10 * time.Second
)

type logBackendService struct {
	namespace string
	name      string
	port      int32
	kind      BackendType
}

var logBackendServices = [...]logBackendService{
	{"prometheus", "loki", 3100, BackendLokiStandalone},
	{"prometheus", "loki-distributed-gateway", 80, BackendLokiCluster},
	{"vmks", "vlc-victoria-logs-cluster-vlselect", 9471, BackendVLogCluster},
}

type cachedLogBackend struct {
	backend   LogQueryBackend
	kind      BackendType
	endpoint  string
	expiresAt time.Time
}

// LogBackendResolver 根据所在集群的固定 Service 选择日志后端，与 Kubernetes 版本无关。
// 日志查询、上下文查询和 OOM 轮询共用此解析逻辑。
type LogBackendResolver struct {
	cfg       *config.LogOOMAutoDumpConfig
	getClient func(string) (kubernetes.Interface, error)
	mu        sync.RWMutex
	cache     map[string]cachedLogBackend
}

func NewLogBackendResolver(cfg *config.LogOOMAutoDumpConfig) *LogBackendResolver {
	// 每个 resolver 持有自己的配置快照，创建客户端时不会并发修改共享配置。
	snapshot := *cfg
	config.ApplyLogOOMAutoDumpDefaults(&snapshot)
	return &LogBackendResolver{
		cfg: &snapshot,
		getClient: func(cluster string) (kubernetes.Interface, error) {
			return K8s.GetClient(cluster)
		},
		cache: make(map[string]cachedLogBackend),
	}
}

func (r *LogBackendResolver) ResolveForCluster(ctx context.Context, cluster string) (LogQueryBackend, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cluster = K8s.Normalize(strings.TrimSpace(cluster))
	r.mu.RLock()
	cached, ok := r.cache[cluster]
	r.mu.RUnlock()
	if ok && time.Now().Before(cached.expiresAt) {
		return cached.backend, nil
	}

	var kind BackendType
	var service string
	detection := "force"
	if force := strings.TrimSpace(r.cfg.ForceBackend); force != "" {
		var err error
		kind, err = ParseBackendType(force)
		if err != nil {
			return nil, err
		}
	} else {
		client, err := r.getClient(cluster)
		if err != nil {
			return nil, err
		}
		candidate, err := discoverLogBackend(ctx, client)
		if err != nil {
			return nil, fmt.Errorf("集群 %s 日志后端识别失败: %w", cluster, err)
		}
		kind = candidate.kind
		service = candidate.namespace + "/" + candidate.name
		detection = "auto"
	}

	snapshot := *r.cfg
	backend, err := NewLogQueryBackend(kind, &snapshot)
	if err != nil {
		return nil, err
	}
	var endpoint string
	switch kind {
	case BackendLokiStandalone:
		endpoint = snapshot.Backends.LokiStandalone.Endpoint
	case BackendLokiCluster:
		endpoint = snapshot.Backends.LokiCluster.Endpoint
	case BackendVLogCluster:
		endpoint = snapshot.Backends.VLogCluster.Endpoint
	}
	r.mu.Lock()
	// 并发首次解析可以复用先完成的同集群客户端。
	if cached, ok := r.cache[cluster]; ok && time.Now().Before(cached.expiresAt) {
		r.mu.Unlock()
		return cached.backend, nil
	}
	r.cache[cluster] = cachedLogBackend{backend: backend, kind: kind, endpoint: endpoint, expiresAt: time.Now().Add(logBackendCacheTTL)}
	r.mu.Unlock()
	logger.Info("日志后端已选择: cluster=%s, detection=%s, type=%s, service=%s, endpoint=%s", cluster, detection, kind, service, endpoint)
	return backend, nil
}

func discoverLogBackend(ctx context.Context, client kubernetes.Interface) (logBackendService, error) {
	ctx, cancel := context.WithTimeout(ctx, logDiscoveryTimeout)
	defer cancel()
	type result struct {
		service *corev1.Service
		err     error
		index   int
	}
	results := make(chan result, len(logBackendServices))
	for i, candidate := range logBackendServices {
		go func(i int, candidate logBackendService) {
			svc, err := client.CoreV1().Services(candidate.namespace).Get(ctx, candidate.name, metav1.GetOptions{})
			results <- result{service: svc, err: err, index: i}
		}(i, candidate)
	}
	// 按固定候选顺序检查结果，错误不依赖请求完成先后。
	responses := make([]result, len(logBackendServices))
	for range logBackendServices {
		select {
		case <-ctx.Done():
			return logBackendService{}, ctx.Err()
		case result := <-results:
			responses[result.index] = result
		}
	}
	var matches []logBackendService
	for i, response := range responses {
		candidate := logBackendServices[i]
		if apierrors.IsNotFound(response.err) {
			continue
		}
		if response.err != nil {
			return logBackendService{}, fmt.Errorf("读取 Service %s/%s 失败: %w", candidate.namespace, candidate.name, response.err)
		}
		validPort := false
		for _, port := range response.service.Spec.Ports {
			if port.Port == candidate.port && (port.Protocol == corev1.ProtocolTCP || port.Protocol == "") {
				validPort = true
				break
			}
		}
		if !validPort {
			return logBackendService{}, fmt.Errorf("Service %s/%s 缺少 TCP %d 查询端口", candidate.namespace, candidate.name, candidate.port)
		}
		matches = append(matches, candidate)
	}
	if len(matches) == 0 {
		return logBackendService{}, fmt.Errorf("未发现支持的日志组件，请检查日志 Service 或设置 force_backend")
	}
	if len(matches) > 1 {
		names := make([]string, 0, len(matches))
		for _, match := range matches {
			names = append(names, match.namespace+"/"+match.name)
		}
		return logBackendService{}, fmt.Errorf("发现多个日志组件 %s，请设置 force_backend 明确选择", strings.Join(names, ", "))
	}
	return matches[0], nil
}
