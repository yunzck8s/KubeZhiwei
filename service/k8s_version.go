package service

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	action "helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chartutil"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
)

// major.minor 提取，例如 v1.30.5 / 1.24.17+k3s1 / v1.35.0-rc.1
var majorMinorPattern = regexp.MustCompile(`^v?(\d+)\.(\d+)`)

// ParseMajorMinor 从 GitVersion 解析 major.minor。
// 支持: "v1.30.5", "1.24.17+k3s1", "v1.35.0-rc.1"
func ParseMajorMinor(gitVersion string) (string, error) {
	v := strings.TrimSpace(gitVersion)
	if v == "" {
		return "", fmt.Errorf("kubernetes version is empty")
	}

	m := majorMinorPattern.FindStringSubmatch(v)
	if len(m) != 3 {
		return "", fmt.Errorf("invalid kubernetes version %q, want major.minor (e.g. v1.30.5)", gitVersion)
	}
	return m[1] + "." + m[2], nil
}

// FetchClusterVersion 获取指定集群的 K8s major.minor 与完整 GitVersion。
func FetchClusterVersion(cluster string) (majorMinor, gitVersion string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return fetchClusterVersionContext(ctx, cluster)
}

func fetchClusterVersionContext(ctx context.Context, cluster string) (majorMinor, gitVersion string, err error) {
	// 集群名一律归一到唯一注册集群：外部调用方可能传空串或未知名
	cluster = K8s.Normalize(strings.TrimSpace(cluster))
	if cluster == "" {
		return "", "", fmt.Errorf("尚无已注册集群，无法识别K8s版本")
	}

	client, err := K8s.GetClient(cluster)
	if err != nil {
		return "", "", fmt.Errorf("获取集群 %s 客户端失败: %w", cluster, err)
	}
	if client == nil {
		return "", "", fmt.Errorf("获取集群 %s 客户端为空", cluster)
	}

	var info version.Info
	body, err := client.Discovery().RESTClient().Get().AbsPath("/version").Do(ctx).Raw()
	if err != nil {
		return "", "", fmt.Errorf("获取集群 %s ServerVersion 失败: %w", cluster, err)
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return "", "", fmt.Errorf("解析集群 %s ServerVersion 失败: %w", cluster, err)
	}

	majorMinor, perr := ParseMajorMinor(info.GitVersion)
	if perr != nil {
		// 回退使用 Major/Minor 字段
		if info.Major != "" && info.Minor != "" {
			minor := strings.TrimSuffix(info.Minor, "+")
			majorMinor = info.Major + "." + minor
		} else {
			return "", "", fmt.Errorf("解析集群 %s 版本失败: %w", cluster, perr)
		}
	}

	return majorMinor, info.GitVersion, nil
}

const (
	clusterHelmCapsCacheTTL    = 30 * time.Second
	clusterHelmDiscoveryTimeout = 10 * time.Second
)

type cachedClusterHelmCaps struct {
	caps      *chartutil.Capabilities
	expiresAt time.Time
}

var (
	clusterHelmCapsMu             sync.RWMutex
	clusterHelmCapsCache          = make(map[string]cachedClusterHelmCaps)
	clusterHelmCapabilitiesFetcher = fetchClusterHelmCapabilitiesLive
)

func clearClusterHelmCapabilitiesCache() {
	clusterHelmCapsMu.Lock()
	clusterHelmCapsCache = make(map[string]cachedClusterHelmCaps)
	clusterHelmCapsMu.Unlock()
}

func cloneChartCapabilities(caps *chartutil.Capabilities) *chartutil.Capabilities {
	if caps == nil {
		return nil
	}
	cp := *caps
	if len(caps.APIVersions) > 0 {
		cp.APIVersions = append(chartutil.VersionSet(nil), caps.APIVersions...)
	}
	return &cp
}

func boundedDiscoveryClientForCluster(cluster string, cfg *action.Configuration) (discovery.DiscoveryInterface, error) {
	var rc *rest.Config
	if cfg != nil && cfg.RESTClientGetter != nil {
		if r, err := cfg.RESTClientGetter.ToRESTConfig(); err == nil && r != nil {
			rc = r
		}
	}
	if rc == nil && cluster != "" {
		if r, err := K8s.GetRestConfig(cluster); err == nil && r != nil {
			rc = r
		}
	}
	if rc != nil {
		cfgCopy := rest.CopyConfig(rc)
		if cfgCopy.Timeout <= 0 || cfgCopy.Timeout > clusterHelmDiscoveryTimeout {
			cfgCopy.Timeout = clusterHelmDiscoveryTimeout
		}
		if dc, err := discovery.NewDiscoveryClientForConfig(cfgCopy); err == nil && dc != nil {
			return dc, nil
		}
	}
	if cfg != nil && cfg.RESTClientGetter != nil {
		if d, err := cfg.RESTClientGetter.ToDiscoveryClient(); err == nil && d != nil {
			return d, nil
		}
	}
	if cluster != "" {
		cs, err := K8s.GetClient(cluster)
		if err != nil || cs == nil {
			return nil, fmt.Errorf("获取集群 %s Discovery 客户端失败: %w", cluster, err)
		}
		return cs.Discovery(), nil
	}
	return nil, fmt.Errorf("未获取到集群 %q 的 Discovery 客户端", cluster)
}

func fetchClusterHelmCapabilitiesLive(cluster string, cfg *action.Configuration) (*chartutil.Capabilities, error) {
	dc, err := boundedDiscoveryClientForCluster(cluster, cfg)
	if err != nil {
		return nil, err
	}
	sv, err := dc.ServerVersion()
	if err != nil {
		return nil, err
	}
	if sv == nil || (strings.TrimSpace(sv.GitVersion) == "" && (strings.TrimSpace(sv.Major) == "" || strings.TrimSpace(sv.Minor) == "")) {
		return nil, fmt.Errorf("集群 %q 返回空 ServerVersion", cluster)
	}
	kv := chartutil.KubeVersion{
		Version: strings.TrimSpace(sv.GitVersion),
		Major:   strings.TrimSpace(sv.Major),
		Minor:   strings.TrimSpace(sv.Minor),
	}
	if kv.Version == "" {
		kv.Version = fmt.Sprintf("v%s.%s.0", kv.Major, strings.TrimSuffix(kv.Minor, "+"))
	}
	if kv.Major == "" || kv.Minor == "" {
		if parsed, perr := chartutil.ParseKubeVersion(kv.Version); perr == nil && parsed != nil {
			if kv.Major == "" {
				kv.Major = parsed.Major
			}
			if kv.Minor == "" {
				kv.Minor = parsed.Minor
			}
		}
	}
	apiVersions, verr := action.GetVersionSet(dc)
	if verr != nil && !discovery.IsGroupDiscoveryFailedError(verr) {
		return nil, fmt.Errorf("获取集群 %q APIVersions 失败: %w", cluster, verr)
	}
	if len(apiVersions) == 0 {
		apiVersions = chartutil.DefaultVersionSet
	}
	return &chartutil.Capabilities{
		KubeVersion: kv,
		APIVersions: append(chartutil.VersionSet(nil), apiVersions...),
		HelmVersion: chartutil.DefaultCapabilities.HelmVersion,
	}, nil
}

// resolveClusterHelmCapabilities 解析目标集群真实的 Kubernetes 版本与 APIVersions（30s TTL 缓存，仅在无可用集群时回退 DefaultCapabilities）。
func resolveClusterHelmCapabilities(cluster string, cfg *action.Configuration) *chartutil.Capabilities {
	if cfg != nil && cfg.Capabilities != nil {
		return cloneChartCapabilities(cfg.Capabilities)
	}
	normCluster := K8s.Normalize(strings.TrimSpace(cluster))
	now := time.Now()
	if normCluster != "" {
		clusterHelmCapsMu.RLock()
		entry, ok := clusterHelmCapsCache[normCluster]
		clusterHelmCapsMu.RUnlock()
		if ok && entry.caps != nil && now.Before(entry.expiresAt) {
			return cloneChartCapabilities(entry.caps)
		}
	}
	caps, err := clusterHelmCapabilitiesFetcher(normCluster, cfg)
	if err == nil && caps != nil {
		cloned := cloneChartCapabilities(caps)
		if normCluster != "" {
			clusterHelmCapsMu.Lock()
			clusterHelmCapsCache[normCluster] = cachedClusterHelmCaps{
				caps:      cloneChartCapabilities(cloned),
				expiresAt: time.Now().Add(clusterHelmCapsCacheTTL),
			}
			clusterHelmCapsMu.Unlock()
		}
		return cloned
	}
	return cloneChartCapabilities(chartutil.DefaultCapabilities)
}
