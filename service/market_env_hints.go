package service

import (
	"context"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

const envHintsKubeTimeout = 5 * time.Second

// GetClusterEnvHints 探测目标集群的 StorageClass、节点标签键、Nacos 服务地址、工具镜像及拉取仓库地址，
// 供部署向导自动预填环境对齐参数（所有切片字段均保证非 nil）。
func (s *MarketService) GetClusterEnvHints(ctx context.Context, cluster string) (*MarketClusterEnvHints, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normCluster := normalizeMarketClusterForReleaseList(cluster)
	hints := &MarketClusterEnvHints{
		Cluster:              normCluster,
		StorageClasses:       make([]string, 0),
		NodeLabelKeys:        make([]string, 0),
		DetectedNacosServers: make([]string, 0),
		ToolImages:           make([]MarketToolImageHint, 0),
	}

	var resolvedReg *resolvedRegistry
	if regSvc := s.RegSvc(); regSvc != nil {
		if reg, err := regSvc.ResolveRegistry(ctx, normCluster); err == nil && reg != nil {
			resolvedReg = reg
			hints.PullRegistry = firstNonEmpty(reg.PullRegistry, reg.PushEndpoint)
		}
	}

	var kubeClient kubernetes.Interface
	if client, err := K8s.GetClient(normCluster); err == nil && client != nil {
		kubeClient = client
	} else if s.RegSvc() != nil && s.RegSvc().kubeFn != nil {
		if client, err := s.RegSvc().kubeFn(normCluster); err == nil && client != nil {
			kubeClient = client
		}
	}

	if kubeClient != nil {
		collectKubeEnvHints(ctx, kubeClient, hints)
	}
	if len(hints.DetectedNacosServers) == 0 {
		hints.DetectedNacosServers = appendDeduplicatedServers(config.DefaultNacosServers())
	}
	hints.ToolImages = s.collectToolImageHints(ctx, resolvedReg)
	return hints, nil
}

func collectKubeEnvHints(ctx context.Context, client kubernetes.Interface, hints *MarketClusterEnvHints) {
	scCtx, scCancel := context.WithTimeout(ctx, envHintsKubeTimeout)
	if scList, err := client.StorageV1().StorageClasses().List(scCtx, metav1.ListOptions{}); err == nil && scList != nil {
		seen := make(map[string]bool, len(scList.Items))
		for _, sc := range scList.Items {
			name := strings.TrimSpace(sc.Name)
			if name == "" {
				continue
			}
			if !seen[name] {
				seen[name] = true
				hints.StorageClasses = append(hints.StorageClasses, name)
			}
			if hints.DefaultStorageClass == "" && isDefaultStorageClassAnnotations(sc.Annotations) {
				hints.DefaultStorageClass = name
			}
		}
		sort.Strings(hints.StorageClasses)
	}
	scCancel()

	nCtx, nCancel := context.WithTimeout(ctx, envHintsKubeTimeout)
	if nodeList, err := client.CoreV1().Nodes().List(nCtx, metav1.ListOptions{}); err == nil && nodeList != nil {
		hints.NodeCount = len(nodeList.Items)
		hints.MasterIP = findClusterNodeIP(nCtx, client, true)
		keySet := make(map[string]bool)
		for _, node := range nodeList.Items {
			for k := range node.Labels {
				if trimmed := strings.TrimSpace(k); trimmed != "" {
					keySet[trimmed] = true
				}
			}
		}
		for k := range keySet {
			hints.NodeLabelKeys = append(hints.NodeLabelKeys, k)
		}
		sort.Strings(hints.NodeLabelKeys)
	}
	nCancel()

	nacCtx, nacCancel := context.WithTimeout(ctx, envHintsKubeTimeout)
	var cmServers []string
	if cmCfg, err := loadNacosConfigFromClient(nacCtx, client); err == nil {
		cmServers = cmCfg.Servers
	}
	nacCancel()
	hints.DetectedNacosServers = appendDeduplicatedServers(cmServers, config.DefaultNacosServers())
}

func isDefaultStorageClassAnnotations(ann map[string]string) bool {
	if len(ann) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(ann["storageclass.kubernetes.io/is-default-class"]), "true") ||
		strings.EqualFold(strings.TrimSpace(ann["storageclass.beta.kubernetes.io/is-default-class"]), "true")
}

func (s *MarketService) collectToolImageHints(ctx context.Context, reg *resolvedRegistry) []MarketToolImageHint {
	repo := s.repo()
	if repo == nil {
		return make([]MarketToolImageHint, 0)
	}
	apps, _, err := repo.ListApps(ctx, store.MarketAppFilter{Page: 1, PageSize: 200})
	if err != nil {
		return make([]MarketToolImageHint, 0)
	}
	out := make([]MarketToolImageHint, 0)
	for _, app := range apps {
		if !strings.EqualFold(strings.TrimSpace(app.RuntimeType), "tool_image") {
			continue
		}
		_, arts := s.listAppChartsAndImages(ctx, app.ID)
		for _, art := range arts {
			targetImg := art.SourceImage
			if reg != nil && (reg.PullRegistry != "" || reg.PushEndpoint != "") {
				if _, pullRef, _, _ := BuildTargetImageRefSmart(reg.PushEndpoint, reg.PullRegistry, reg.ProjectPrefix, art.SourceImage, art.ImageTag); pullRef != "" {
					targetImg = pullRef
				}
			}
			out = append(out, MarketToolImageHint{
				AppID:       app.ID,
				AppSlug:     app.Slug,
				ImageID:     art.ID,
				SourceImage: art.SourceImage,
				TargetImage: targetImg,
				Tag:         art.ImageTag,
			})
		}
	}
	return out
}
