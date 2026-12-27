package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/wonderivan/logger"

	"github.com/yunzck8s/KubeZhiwei/store"
)

const marketBatchImageSyncConcurrency = 3

type batchSyncOutcome struct {
	rec store.MarketImageSyncRecord
	err error
}

type batchSyncPendingItem struct {
	idx        int
	art        store.MarketImageArtifact
	dstRef     name.Reference
	pushRefStr string
	rec        store.MarketImageSyncRecord
}

type batchSyncTarGroup struct {
	tarKey string
	items  []*batchSyncPendingItem
}

// SyncChartImagesBatch 以有界并发（最多 3 个工作协程）先做 remote.Head 摘要比对，
// 再按 TarObjectKey 分组复用单次 S3 下载完成剩余镜像推送并更新同步记录。
func (m *MarketRegistryService) SyncChartImagesBatch(
	ctx context.Context,
	cluster string,
	artifacts []store.MarketImageArtifact,
) (*MarketBatchImageSyncResult, error) {
	res := &MarketBatchImageSyncResult{
		Total:   len(artifacts),
		Records: make([]store.MarketImageSyncRecord, 0, len(artifacts)),
	}
	if len(artifacts) == 0 {
		return res, nil
	}
	if m == nil {
		return res, fmt.Errorf("%w: 镜像仓库服务未初始化", ErrMarketNotReady)
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), registryPushTimeout)
		defer cancel()
	}

	normCluster := K8s.Normalize(strings.TrimSpace(cluster))
	outcomes := make([]batchSyncOutcome, len(artifacts))
	reg, err := m.ResolveRegistry(ctx, normCluster)
	if err != nil {
		return finishBatchSyncOutcomes(res, failAllArtifacts(normCluster, "", artifacts, outcomes, err)), err
	}
	m.warnClusterArchMismatches(ctx, normCluster, artifacts)
	if m.repo != nil && reg.ID == "" {
		if saved, serr := m.ensurePersistedRegistry(ctx, reg); serr == nil && saved != nil {
			reg.ID = saved.ID
		}
	}
	if err := validateRegistryTargets(reg.PushEndpoint, reg.ResolveIP, m.allowLoopbackForTest); err != nil {
		return finishBatchSyncOutcomes(res, failAllArtifacts(normCluster, reg.ID, artifacts, outcomes, err)), err
	}

	tr := buildRegistryTransportWithOpts(reg.PushEndpoint, reg.ResolveIP, reg.InsecureHTTP, reg.CACertPEM, m.allowLoopbackForTest)
	remoteOpts := []remote.Option{remote.WithContext(ctx), remote.WithTransport(tr)}
	if reg.Username != "" || reg.Password != "" {
		remoteOpts = append(remoteOpts, remote.WithAuth(authn.FromConfig(authn.AuthConfig{Username: reg.Username, Password: reg.Password})))
	}
	var nameOpts []name.Option
	if reg.InsecureHTTP {
		nameOpts = append(nameOpts, name.Insecure)
	}

	var harborMu sync.Mutex
	ensuredHarborProjs := make(map[string]bool)
	ensureProjectOnce := func(proj string) {
		p := strings.TrimSpace(proj)
		if reg.RegistryType != "harbor" || p == "" {
			return
		}
		harborMu.Lock()
		done := ensuredHarborProjs[p]
		if !done {
			ensuredHarborProjs[p] = true
		}
		harborMu.Unlock()
		if done {
			return
		}
		if herr := ensureHarborProject(ctx, tr, reg, p); herr != nil {
			logger.Warn("[MarketRegistry] 自动创建 Harbor 项目 %s 提示: %v", p, herr)
		}
	}

	var repoMu sync.Mutex
	upsertSync := func(rec *store.MarketImageSyncRecord) {
		if m.repo != nil && reg.ID != "" && rec != nil {
			repoMu.Lock()
			_ = m.repo.UpsertImageSyncRecord(ctx, rec)
			repoMu.Unlock()
		}
	}

	// Phase 1: 并发探测 remote.Head（最多 3 个工作协程），已命中同摘要者无需下载 S3 归档。
	pending := make([]*batchSyncPendingItem, len(artifacts))
	jobs := make(chan int, len(artifacts))
	for i := range artifacts {
		jobs <- i
	}
	close(jobs)

	workers := marketBatchImageSyncConcurrency
	if len(artifacts) < workers {
		workers = len(artifacts)
	}
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				art := artifacts[idx]
				pushRefStr, pullRefStr, _, harborProj := BuildTargetImageRefSmart(reg.PushEndpoint, reg.PullRegistry, reg.ProjectPrefix, art.SourceImage, art.ImageTag)
				rec := store.MarketImageSyncRecord{
					ArtifactID: art.ID, ChartVersionID: art.ChartVersionID, RegistryID: reg.ID,
					Cluster: normCluster, TargetImage: pullRefStr, Digest: art.Digest, Status: "syncing", ProgressPct: 10,
				}
				dstRef, perr := name.ParseReference(pushRefStr, nameOpts...)
				if perr != nil {
					syncErr := fmt.Errorf("解析目标镜像地址 %q 失败: %w", pushRefStr, perr)
					rec.Status, rec.ErrorText = "failed", syncErr.Error()
					upsertSync(&rec)
					outcomes[idx] = batchSyncOutcome{rec: rec, err: syncErr}
					continue
				}
				ensureProjectOnce(harborProj)
				if desc, herr := remote.Head(dstRef, remoteOpts...); herr == nil && remoteDigestMatchesArtifact(desc, art) {
					now := time.Now().UTC()
					rec.Status, rec.ProgressPct, rec.SyncedAt, rec.ErrorText = "synced", 100, &now, ""
					upsertSync(&rec)
					outcomes[idx] = batchSyncOutcome{rec: rec}
					continue
				}
				upsertSync(&rec)
				pending[idx] = &batchSyncPendingItem{
					idx: idx, art: art, dstRef: dstRef, pushRefStr: pushRefStr, rec: rec,
				}
			}
		}()
	}
	wg.Wait()

	// Phase 2: 按 TarObjectKey 分组，每组仅下载 1 次 S3 tar 后顺序加载推送组内全部镜像（已过期清理制品走跨集群 L1 回退）。
	groups := buildBatchSyncTarGroups(pending, outcomes, upsertSync)
	var runnableGroups []batchSyncTarGroup
	for _, g := range groups {
		if (m.s3 == nil || !m.s3.IsConfigured()) && !allGroupItemsEvicted(g.items) {
			for _, item := range g.items {
				markBatchItemFailure(item, outcomes, upsertSync, ErrMarketS3NotConfigured)
			}
			continue
		}
		runnableGroups = append(runnableGroups, g)
	}
	if len(runnableGroups) > 0 {
		gWorkers := marketBatchImageSyncConcurrency
		if len(runnableGroups) < gWorkers {
			gWorkers = len(runnableGroups)
		}
		gJobs := make(chan batchSyncTarGroup, len(runnableGroups))
		for _, g := range runnableGroups {
			gJobs <- g
		}
		close(gJobs)
		var gwg sync.WaitGroup
		gwg.Add(gWorkers)
		for w := 0; w < gWorkers; w++ {
			go func() {
				defer gwg.Done()
				for g := range gJobs {
					m.syncArtifactTarGroup(ctx, normCluster, g, remoteOpts, outcomes, upsertSync)
				}
			}()
		}
		gwg.Wait()
	}

	m.touchSyncedArtifacts(ctx, collectSyncedArtifactIDs(outcomes))
	res = finishBatchSyncOutcomes(res, outcomes)
	var errs []error
	for _, out := range outcomes {
		if out.err != nil {
			errs = append(errs, out.err)
		} else if out.rec.Status != "synced" && out.rec.ErrorText != "" {
			errs = append(errs, errors.New(out.rec.ErrorText))
		}
	}
	return res, errors.Join(errs...)
}

func (m *MarketRegistryService) warnClusterArchMismatches(ctx context.Context, normCluster string, artifacts []store.MarketImageArtifact) {
	if m.kubeFn == nil {
		return
	}
	client, kerr := m.kubeFn(normCluster)
	if kerr != nil || client == nil {
		return
	}
	archs := m.ClusterNodeArchs(ctx, client)
	if len(archs) == 0 {
		return
	}
	for _, art := range artifacts {
		if art.Arch != "" && !containsStringCI(archs, art.Arch) {
			logger.Warn("[MarketRegistry] 镜像 %s 架构 (%s) 与集群 %s 节点架构 (%s) 不一致", art.SourceImage, art.Arch, normCluster, strings.Join(archs, ","))
		}
	}
}

func failAllArtifacts(normCluster, regID string, artifacts []store.MarketImageArtifact, outcomes []batchSyncOutcome, cause error) []batchSyncOutcome {
	msg := ""
	if cause != nil {
		msg = cause.Error()
	}
	for i, art := range artifacts {
		outcomes[i] = batchSyncOutcome{
			rec: store.MarketImageSyncRecord{
				ArtifactID: art.ID, ChartVersionID: art.ChartVersionID, RegistryID: regID,
				Cluster: normCluster, Digest: art.Digest, Status: "failed", ErrorText: msg,
			},
			err: cause,
		}
	}
	return outcomes
}

func finishBatchSyncOutcomes(res *MarketBatchImageSyncResult, outcomes []batchSyncOutcome) *MarketBatchImageSyncResult {
	for _, out := range outcomes {
		res.Records = append(res.Records, out.rec)
		if out.err == nil && out.rec.Status == "synced" {
			res.Synced++
		} else {
			res.Failed++
		}
	}
	return res
}

func buildBatchSyncTarGroups(
	pending []*batchSyncPendingItem,
	outcomes []batchSyncOutcome,
	upsertSync func(*store.MarketImageSyncRecord),
) []batchSyncTarGroup {
	groupIdxByKey := make(map[string]int)
	var groups []batchSyncTarGroup
	for _, item := range pending {
		if item == nil {
			continue
		}
		key := strings.TrimSpace(item.art.TarObjectKey)
		if key == "" {
			if isArtifactEvicted(item.art) {
				key = "__evicted__:" + item.art.ID
			} else {
				err := errors.New("镜像制品缺少 TarObjectKey")
				markBatchItemFailure(item, outcomes, upsertSync, err)
				continue
			}
		}
		if pos, ok := groupIdxByKey[key]; ok {
			groups[pos].items = append(groups[pos].items, item)
		} else {
			groupIdxByKey[key] = len(groups)
			groups = append(groups, batchSyncTarGroup{tarKey: key, items: []*batchSyncPendingItem{item}})
		}
	}
	return groups
}

func (m *MarketRegistryService) syncArtifactTarGroup(
	ctx context.Context,
	normCluster string,
	group batchSyncTarGroup,
	remoteOpts []remote.Option,
	outcomes []batchSyncOutcome,
	upsertSync func(*store.MarketImageSyncRecord),
) {
	if allGroupItemsEvicted(group.items) {
		m.fallbackEvictedTarGroup(ctx, normCluster, group, remoteOpts, outcomes, upsertSync)
		return
	}
	if m.s3 == nil || !m.s3.IsConfigured() {
		for _, item := range group.items {
			markBatchItemFailure(item, outcomes, upsertSync, ErrMarketS3NotConfigured)
		}
		return
	}
	tmpTarPath, derr := m.downloadArtifactTarToTemp(ctx, group.tarKey)
	if derr != nil {
		if errors.Is(derr, ErrMarketObjectNotFound) {
			m.fallbackEvictedTarGroup(ctx, normCluster, group, remoteOpts, outcomes, upsertSync)
			return
		}
		for _, item := range group.items {
			markBatchItemFailure(item, outcomes, upsertSync, derr)
		}
		return
	}
	defer os.Remove(tmpTarPath)

	// 若为 .tar.gz/.tar.xz 压缩归档，先解压一次供同组全部镜像复用。
	effPath, cleanup, cerr := OpenDecompressedImageTar(tmpTarPath)
	if cerr != nil {
		loadErr := fmt.Errorf("解压镜像 tar 失败: %w", cerr)
		for _, item := range group.items {
			markBatchItemFailure(item, outcomes, upsertSync, loadErr)
		}
		return
	}
	defer cleanup()

	m.pushBatchSyncTarGroupFromFile(ctx, effPath, group, remoteOpts, outcomes, upsertSync)
}

// SyncAppImagesAll 按可选 chart_version_id 或 variant 解析应用关联的全部离线镜像并并发同步到目标集群仓库。
func (s *MarketService) SyncAppImagesAll(ctx context.Context, appIDOrSlug string, req MarketSyncAllImagesRequest) (*MarketBatchImageSyncResult, error) {
	repo, err := s.readyRepo()
	if err != nil {
		return nil, err
	}
	app, err := s.resolveApp(ctx, appIDOrSlug)
	if err != nil {
		return nil, err
	}

	var arts []store.MarketImageArtifact
	seen := make(map[string]bool)
	appendUnique := func(list []store.MarketImageArtifact) {
		for _, a := range list {
			if !seen[a.ID] {
				seen[a.ID] = true
				arts = append(arts, a)
			}
		}
	}

	if cvID := strings.TrimSpace(req.ChartVersionID); cvID != "" {
		cv, cerr := repo.GetChartVersion(ctx, cvID)
		if cerr != nil || cv == nil || cv.AppID != app.ID {
			return nil, fmt.Errorf("%w: Chart 版本 %s 不存在", ErrMarketNotFound, cvID)
		}
		appendUnique(s.listImageArtifactsForChartVersion(ctx, cv))
	} else {
		cvs, lerr := repo.ListChartVersions(ctx, app.ID)
		if lerr != nil {
			return nil, lerr
		}
		wantVariant := strings.TrimSpace(req.Variant)
		for i := range cvs {
			if wantVariant != "" && !strings.EqualFold(firstNonEmpty(cvs[i].Variant, "default"), wantVariant) {
				continue
			}
			appendUnique(s.listImageArtifactsForChartVersion(ctx, &cvs[i]))
		}
	}

	normCluster := normalizeMarketClusterForReleaseList(req.Cluster)
	res, _ := s.RegSvc().SyncChartImagesBatch(ctx, normCluster, arts)
	return res, nil
}
