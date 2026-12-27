package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
)

const (
	crdCountCacheTTL    = 20 * time.Second
	crdValkeyCatalogTTL = 60 * time.Second
	crdCacheDomain      = "crd"
)

type crdCountCacheEntry struct {
	expiresAt time.Time
	ver       string
	localGen  uint64
	items     []CRDSummary
}

type crdClusterClientsEntry struct {
	restCfg    *rest.Config
	dyn        dynamic.Interface
	metaClient metadata.Interface
}

// getClients 按归一化集群名缓存并复用 dynamic.Interface 与 metadata.Interface 客户端，
// 当底层 *rest.Config 指针发生变化时自动重建，避免测试或配置重载命中旧连接。
func (s *crdService) getClients(cluster string) (dynamic.Interface, metadata.Interface, error) {
	norm := K8s.Normalize(cluster)
	restCfg, err := K8s.GetRestConfig(cluster)
	if err != nil {
		return nil, nil, err
	}

	s.clientsMu.RLock()
	if s.clientCache != nil {
		if entry, ok := s.clientCache[norm]; ok && entry.restCfg == restCfg && entry.dyn != nil && entry.metaClient != nil {
			s.clientsMu.RUnlock()
			return entry.dyn, entry.metaClient, nil
		}
	}
	s.clientsMu.RUnlock()

	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	if s.clientCache == nil {
		s.clientCache = make(map[string]crdClusterClientsEntry)
	}
	if entry, ok := s.clientCache[norm]; ok && entry.restCfg == restCfg && entry.dyn != nil && entry.metaClient != nil {
		return entry.dyn, entry.metaClient, nil
	}

	dyn, err := dynamic.NewForConfig(restCfg)
	if err != nil {
		return nil, nil, fmt.Errorf("创建 dynamic client 失败: %w", err)
	}
	metaClient, err := metadata.NewForConfig(restCfg)
	if err != nil {
		return nil, nil, fmt.Errorf("创建 metadata client 失败: %w", err)
	}
	s.clientCache[norm] = crdClusterClientsEntry{
		restCfg:    restCfg,
		dyn:        dyn,
		metaClient: metaClient,
	}
	return dyn, metaClient, nil
}

// invalidateClientCache 清理指定集群（或空串时全量）的 CRD dynamic/metadata 客户端缓存。
func (s *crdService) invalidateClientCache(cluster string) {
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	if s.clientCache == nil {
		return
	}
	if strings.TrimSpace(cluster) == "" {
		s.clientCache = make(map[string]crdClusterClientsEntry)
		return
	}
	delete(s.clientCache, K8s.Normalize(cluster))
}

func (s *crdService) lookupClusterByDyn(dyn dynamic.Interface) (string, bool) {
	if dyn == nil {
		return "", false
	}
	s.clientsMu.RLock()
	defer s.clientsMu.RUnlock()
	for cluster, entry := range s.clientCache {
		if entry.dyn == dyn {
			return cluster, true
		}
	}
	return "", false
}

// invalidateClusterCache 使指定集群的本地 CRD 目录计数缓存与 Valkey crd 域版本号同时失效。
func (s *crdService) invalidateClusterCache(cluster string) {
	s.clearLocalCountCache(cluster)
	BumpQueryCacheDomainVersion(context.Background(), crdCacheDomain)
}

func (s *crdService) invalidateCatalogForClient(dyn dynamic.Interface) {
	if cluster, ok := s.lookupClusterByDyn(dyn); ok {
		s.invalidateClusterCache(cluster)
		return
	}
	s.clearLocalCountCache("")
	BumpQueryCacheDomainVersion(context.Background(), crdCacheDomain)
}

func (s *crdService) clearLocalCountCache(cluster string) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	s.localGen.Add(1)
	if s.countCache == nil {
		return
	}
	if strings.TrimSpace(cluster) == "" {
		s.countCache = make(map[string]crdCountCacheEntry)
		return
	}
	prefix := K8s.Normalize(cluster) + "|"
	for k := range s.countCache {
		if strings.HasPrefix(k, prefix) {
			delete(s.countCache, k)
		}
	}
}

func (s *crdService) setLocalCountCache(cacheKey, ver string, localGen uint64, items []CRDSummary) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.countCache == nil {
		s.countCache = make(map[string]crdCountCacheEntry)
	}
	copied := make([]CRDSummary, len(items))
	copy(copied, items)
	s.countCache[cacheKey] = crdCountCacheEntry{
		expiresAt: time.Now().Add(crdCountCacheTTL),
		ver:       ver,
		localGen:  localGen,
		items:     copied,
	}
}

// ListCRDs 列出集群全部 CRD 定义并并发通过 PartialObjectMetadataList 统计实例数。
// 命中链路：本地版本号感知软缓存（20s） -> Valkey QueryCache（Domain="crd", TTL=60s） -> 集群 API。
func (s *crdService) ListCRDs(cluster, namespace string) ([]CRDSummary, error) {
	norm := K8s.Normalize(cluster)
	ns := strings.TrimSpace(namespace)
	cacheKey := norm + "|" + ns
	ctx := context.Background()
	genBefore := s.localGen.Load()
	ver := QueryCacheDomainVersion(ctx, crdCacheDomain)

	s.cacheMu.RLock()
	if ver != "" && s.countCache != nil {
		if entry, ok := s.countCache[cacheKey]; ok && entry.ver == ver && entry.localGen == genBefore && time.Now().Before(entry.expiresAt) {
			copied := make([]CRDSummary, len(entry.items))
			copy(copied, entry.items)
			s.cacheMu.RUnlock()
			return copied, nil
		}
	}
	s.cacheMu.RUnlock()

	res, err := QueryCacheGetOrComputeWithMeta(ctx, QueryCacheOpts{
		Domain:         crdCacheDomain,
		Name:           "catalog",
		KeyParts:       []string{norm, ns},
		TTL:            crdValkeyCatalogTTL,
		LocalGen:       genBefore,
		ComputeTimeout: DefaultTimeout,
	}, func(qCtx context.Context) ([]CRDSummary, error) {
		dyn, metaClient, err := s.getClients(cluster)
		if err != nil {
			return nil, err
		}
		return s.listCRDsWithClients(qCtx, dyn, metaClient, ns)
	})
	if err != nil {
		return nil, err
	}
	items := res.Data
	if items == nil {
		items = make([]CRDSummary, 0)
	}
	latestVer := QueryCacheDomainVersion(ctx, crdCacheDomain)
	if res.Version != "" && res.Version == latestVer && s.localGen.Load() == genBefore {
		s.setLocalCountCache(cacheKey, res.Version, genBefore, items)
	}
	return items, nil
}
