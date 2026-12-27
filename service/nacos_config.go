package service

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"k8s.io/client-go/kubernetes"
)

// Nacos 连接信息从目标集群的 ConfigMap 读取。
const (
	nacosCMURLKey  = "nacos.url"
	nacosCMUserKey = "nacos.user"
	nacosCMPassKey = "nacos.password"
)

// nacosConfigMapRef 返回存放 Nacos 连接信息的 ConfigMap 位置，可用环境变量覆盖。
func nacosConfigMapRef() (namespace, name string) {
	return firstNonEmptyTrimmed(os.Getenv("KUBEA_NACOS_CONFIGMAP_NAMESPACE"), "default"),
		firstNonEmptyTrimmed(os.Getenv("KUBEA_NACOS_CONFIGMAP_NAME"), "nacos-config")
}

// nacosClients 进程内按配置键缓存的 Nacos 客户端：token 缓存在对应 client 上
var (
	nacosCliMu   sync.Mutex
	nacosClients = make(map[string]*nacosClient)
)

func normalizeNacosNamespace(ns string) string {
	trimmed := strings.TrimSpace(ns)
	if strings.EqualFold(trimmed, "public") {
		return ""
	}
	return trimmed
}

func nacosClientCacheKey(cfg NacosConfig) string {
	servers := make([]string, 0, len(cfg.Servers))
	for _, raw := range cfg.Servers {
		if s := strings.TrimSpace(raw); s != "" {
			servers = append(servers, s)
		}
	}
	return strings.Join(servers, ",") + "\x00" + strings.TrimSpace(cfg.Username) + "\x00" + cfg.Password + "\x00" + normalizeNacosNamespace(cfg.Namespace)
}

func getNacosClient(cfg NacosConfig) *nacosClient {
	key := nacosClientCacheKey(cfg)
	nacosCliMu.Lock()
	defer nacosCliMu.Unlock()
	if nacosClients == nil {
		nacosClients = make(map[string]*nacosClient)
	}
	if cli, ok := nacosClients[key]; ok && cli != nil {
		return cli
	}
	cli := newNacosClient(cfg)
	nacosClients[key] = cli
	return cli
}

// loadNacosConfigFromClient 从指定 K8s 客户端的 ConfigMap 读取 Nacos 地址与凭证
func loadNacosConfigFromClient(ctx context.Context, client kubernetes.Interface) (NacosConfig, error) {
	if isNilK8sClient(client) {
		return NacosConfig{}, fmt.Errorf("K8s客户端未初始化")
	}
	namespace, name := nacosConfigMapRef()
	cm, err := getConfigMapPreferLister(ctx, "", client, namespace, name)
	if err != nil {
		return NacosConfig{}, fmt.Errorf("读取Nacos配置CM失败: %s/%s, %v", namespace, name, err)
	}
	cfg := NacosConfig{
		Username: strings.TrimSpace(cm.Data[nacosCMUserKey]),
		Password: cm.Data[nacosCMPassKey],
	}
	for _, server := range strings.Split(cm.Data[nacosCMURLKey], ",") {
		if s := strings.TrimSpace(server); s != "" {
			cfg.Servers = append(cfg.Servers, s)
		}
	}
	if len(cfg.Servers) == 0 || cfg.Username == "" {
		return NacosConfig{}, fmt.Errorf("Nacos配置CM缺少必要key: %s/%s", namespace, name)
	}
	return cfg, nil
}

// loadNacosConfig 从目标集群的 ConfigMap 读取 Nacos 地址与凭证
func loadNacosConfig(ctx context.Context, cluster string) (NacosConfig, error) {
	client, err := K8s.GetClient(cluster)
	if err != nil {
		return NacosConfig{}, err
	}
	if client == nil {
		return NacosConfig{}, fmt.Errorf("K8s客户端未初始化")
	}
	return loadNacosConfigFromClient(ctx, client)
}

func appendDeduplicatedServers(groups ...[]string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, group := range groups {
		for _, raw := range group {
			s := strings.TrimSpace(raw)
			if s == "" {
				continue
			}
			if _, exists := seen[s]; exists {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}
