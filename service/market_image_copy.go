package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/wonderivan/logger"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func remoteDigestMatchesArtifact(desc *v1.Descriptor, art store.MarketImageArtifact) bool {
	if desc == nil {
		return false
	}
	got := strings.TrimSpace(desc.Digest.String())
	if got == "" {
		return false
	}
	if art.Digest != "" && strings.EqualFold(got, strings.TrimSpace(art.Digest)) {
		return true
	}
	if art.IndexDigest != "" && strings.EqualFold(got, strings.TrimSpace(art.IndexDigest)) {
		return true
	}
	return false
}

func verifyImageDigestMatch(img v1.Image, wantDigest, sourceImage string) error {
	want := strings.TrimSpace(wantDigest)
	if want == "" {
		return nil
	}
	d, err := img.Digest()
	if err != nil {
		return fmt.Errorf("计算镜像 %s 摘要失败: %w", sourceImage, err)
	}
	if !strings.EqualFold(d.String(), want) {
		return fmt.Errorf("镜像 %s 摘要校验失败: 期望 %s, 实际 %s", sourceImage, want, d.String())
	}
	return nil
}

func verifyIndexDigestMatch(idx v1.ImageIndex, wantIndexDigest, sourceImage string) error {
	want := strings.TrimSpace(wantIndexDigest)
	if want == "" {
		return nil
	}
	d, err := idx.Digest()
	if err != nil {
		return fmt.Errorf("计算多架构 OCI 索引 %s 摘要失败: %w", sourceImage, err)
	}
	if !strings.EqualFold(d.String(), want) {
		return fmt.Errorf("多架构 OCI 索引 %s 摘要校验失败: 期望 %s, 实际 %s", sourceImage, want, d.String())
	}
	return nil
}

func isArtifactEvicted(art store.MarketImageArtifact) bool {
	return strings.EqualFold(strings.TrimSpace(art.TarStatus), "evicted")
}

func allGroupItemsEvicted(items []*batchSyncPendingItem) bool {
	if len(items) == 0 {
		return false
	}
	for _, item := range items {
		if !isArtifactEvicted(item.art) {
			return false
		}
	}
	return true
}

func formatArtifactEvictedError(art store.MarketImageArtifact) error {
	imgName, imgTag := imageArtifactNameTag(art)
	evictedAt := "未知时间"
	if art.TarEvictedAt != nil && !art.TarEvictedAt.IsZero() {
		evictedAt = art.TarEvictedAt.UTC().Format(time.RFC3339)
	}
	return fmt.Errorf("%w: 镜像 %s:%s (%s) 的 S3 归档已于 %s 过期清理，请补传离线包或镜像 tar 恢复",
		ErrMarketArtifactEvicted, imgName, imgTag, firstNonEmpty(strings.TrimSpace(art.Arch), "unknown"), evictedAt)
}

func markBatchItemSuccess(item *batchSyncPendingItem, outcomes []batchSyncOutcome, upsertSync func(*store.MarketImageSyncRecord), now time.Time) {
	item.rec.Status, item.rec.ProgressPct, item.rec.SyncedAt, item.rec.ErrorText = "synced", 100, &now, ""
	upsertSync(&item.rec)
	outcomes[item.idx] = batchSyncOutcome{rec: item.rec}
}

func markBatchItemFailure(item *batchSyncPendingItem, outcomes []batchSyncOutcome, upsertSync func(*store.MarketImageSyncRecord), err error) {
	item.rec.Status, item.rec.ErrorText = "failed", err.Error()
	upsertSync(&item.rec)
	outcomes[item.idx] = batchSyncOutcome{rec: item.rec, err: err}
}

func (m *MarketRegistryService) touchSyncedArtifacts(ctx context.Context, artifactIDs []string) {
	if m == nil || m.repo == nil || len(artifactIDs) == 0 {
		return
	}
	if err := m.repo.TouchImageArtifactsLastUsed(ctx, artifactIDs, time.Now().UTC()); err != nil {
		logger.Warn("[MarketRegistry] 刷新镜像制品最近使用时间失败: %v", err)
	}
}

func collectSyncedArtifactIDs(outcomes []batchSyncOutcome) []string {
	ids := make([]string, 0, len(outcomes))
	for _, out := range outcomes {
		if out.err == nil && out.rec.Status == "synced" && strings.TrimSpace(out.rec.ArtifactID) != "" {
			ids = append(ids, out.rec.ArtifactID)
		}
	}
	return ids
}

func multiArchBucketKey(art store.MarketImageArtifact) string {
	idxDig := strings.TrimSpace(art.IndexDigest)
	if idxDig == "" {
		return ""
	}
	return strings.TrimSpace(art.SourceImage) + "\x00" + idxDig
}

func buildMultiArchBuckets(items []*batchSyncPendingItem) map[string][]*batchSyncPendingItem {
	buckets := make(map[string][]*batchSyncPendingItem)
	for _, item := range items {
		if key := multiArchBucketKey(item.art); key != "" {
			buckets[key] = append(buckets[key], item)
		}
	}
	return buckets
}

func (m *MarketRegistryService) pushBatchSyncTarGroupFromFile(
	ctx context.Context,
	effPath string,
	group batchSyncTarGroup,
	remoteOpts []remote.Option,
	outcomes []batchSyncOutcome,
	upsertSync func(*store.MarketImageSyncRecord),
) {
	buckets := buildMultiArchBuckets(group.items)
	handled := make(map[int]bool, len(group.items))
	for _, item := range group.items {
		if handled[item.idx] {
			continue
		}
		if key := multiArchBucketKey(item.art); key != "" && len(buckets[key]) > 1 {
			bucket := buckets[key]
			for _, it := range bucket {
				handled[it.idx] = true
			}
			idx, err := LoadOCIImageIndexFromTar(effPath, item.art.SourceImage, item.art.IndexDigest)
			if err != nil {
				loadErr := fmt.Errorf("加载多架构 OCI 索引失败: %w", err)
				for _, it := range bucket {
					markBatchItemFailure(it, outcomes, upsertSync, loadErr)
				}
				continue
			}
			if err := verifyIndexDigestMatch(idx, item.art.IndexDigest, item.art.SourceImage); err != nil {
				for _, it := range bucket {
					markBatchItemFailure(it, outcomes, upsertSync, err)
				}
				continue
			}
			if err := remote.WriteIndex(item.dstRef, idx, remoteOpts...); err != nil {
				pushErr := fmt.Errorf("推送多架构镜像索引到 %s 失败: %w", item.pushRefStr, err)
				for _, it := range bucket {
					markBatchItemFailure(it, outcomes, upsertSync, pushErr)
				}
				continue
			}
			now := time.Now().UTC()
			for _, it := range bucket {
				markBatchItemSuccess(it, outcomes, upsertSync, now)
			}
			continue
		}

		handled[item.idx] = true
		img, err := LoadImageFromTarForArtifact(effPath, item.art.SourceImage, item.art.Digest, item.art.Arch)
		if err != nil {
			markBatchItemFailure(item, outcomes, upsertSync, fmt.Errorf("加载镜像 tar 失败: %w", err))
			continue
		}
		if err := verifyImageDigestMatch(img, item.art.Digest, item.art.SourceImage); err != nil {
			markBatchItemFailure(item, outcomes, upsertSync, err)
			continue
		}
		if err := remote.Write(item.dstRef, img, remoteOpts...); err != nil {
			markBatchItemFailure(item, outcomes, upsertSync, fmt.Errorf("推送镜像到 %s 失败: %w", item.pushRefStr, err))
			continue
		}
		markBatchItemSuccess(item, outcomes, upsertSync, time.Now().UTC())
	}
}

// copyEvictedArtifactFromPeerRegistry 当 S3 镜像归档已过期清理或丢失时，尝试从其他已同步集群仓库流式复制镜像/多架构索引到目标仓库。
func (m *MarketRegistryService) copyEvictedArtifactFromPeerRegistry(
	ctx context.Context,
	dstCluster string,
	art store.MarketImageArtifact,
	dstRef name.Reference,
	pushRefStr string,
	dstRemoteOpts []remote.Option,
) (bool, error) {
	if m.repo == nil || strings.TrimSpace(art.ID) == "" {
		return false, formatArtifactEvictedError(art)
	}
	recs, err := m.repo.ListImageSyncRecordsByArtifact(ctx, art.ID)
	if err != nil {
		return false, formatArtifactEvictedError(art)
	}
	var lastTargetErr error
	for _, srcRec := range recs {
		if !strings.EqualFold(strings.TrimSpace(srcRec.Status), "synced") {
			continue
		}
		srcCluster := K8s.Normalize(strings.TrimSpace(srcRec.Cluster))
		if srcCluster == "" || srcCluster == dstCluster {
			continue
		}
		srcReg, rerr := m.ResolveRegistry(ctx, srcCluster)
		if rerr != nil || srcReg == nil {
			continue
		}
		if verr := validateRegistryTargets(srcReg.PushEndpoint, srcReg.ResolveIP, m.allowLoopbackForTest); verr != nil {
			logger.Warn("[MarketRegistry] 跳过不安全的跨集群复制源仓库 (%s -> %s): %v", srcCluster, srcReg.PushEndpoint, verr)
			continue
		}
		srcTr := buildRegistryTransportWithOpts(srcReg.PushEndpoint, srcReg.ResolveIP, srcReg.InsecureHTTP, srcReg.CACertPEM, m.allowLoopbackForTest)
		srcOpts := []remote.Option{remote.WithContext(ctx), remote.WithTransport(srcTr)}
		if srcReg.Username != "" || srcReg.Password != "" {
			srcOpts = append(srcOpts, remote.WithAuth(authn.FromConfig(authn.AuthConfig{Username: srcReg.Username, Password: srcReg.Password})))
		}
		var srcNameOpts []name.Option
		if srcReg.InsecureHTTP {
			srcNameOpts = append(srcNameOpts, name.Insecure)
		}
		srcPushRefStr, _, _, _ := BuildTargetImageRefSmart(srcReg.PushEndpoint, srcReg.PullRegistry, srcReg.ProjectPrefix, art.SourceImage, art.ImageTag)
		srcRef, perr := name.ParseReference(srcPushRefStr, srcNameOpts...)
		if perr != nil {
			continue
		}
		desc, herr := remote.Head(srcRef, srcOpts...)
		if herr != nil || !remoteDigestMatchesArtifact(desc, art) {
			continue
		}
		if desc.MediaType.IsIndex() || (art.IndexDigest != "" && strings.EqualFold(desc.Digest.String(), strings.TrimSpace(art.IndexDigest))) {
			idx, ierr := remote.Index(srcRef, srcOpts...)
			if ierr != nil {
				logger.Warn("[MarketRegistry] 从源集群 %s 读取 OCI 索引 %s 失败: %v", srcCluster, srcPushRefStr, ierr)
				continue
			}
			if verr := verifyIndexDigestMatch(idx, art.IndexDigest, art.SourceImage); verr != nil {
				logger.Warn("[MarketRegistry] 源集群 %s OCI 索引摘要校验失败: %v", srcCluster, verr)
				continue
			}
			if werr := remote.WriteIndex(dstRef, idx, dstRemoteOpts...); werr != nil {
				lastTargetErr = fmt.Errorf("跨集群复制多架构索引到 %s 失败: %w", pushRefStr, werr)
				continue
			}
			return true, nil
		}
		img, ierr := remote.Image(srcRef, srcOpts...)
		if ierr != nil {
			logger.Warn("[MarketRegistry] 从源集群 %s 读取镜像 %s 失败: %v", srcCluster, srcPushRefStr, ierr)
			continue
		}
		if verr := verifyImageDigestMatch(img, art.Digest, art.SourceImage); verr != nil {
			logger.Warn("[MarketRegistry] 源集群 %s 镜像摘要校验失败: %v", srcCluster, verr)
			continue
		}
		if werr := remote.Write(dstRef, img, dstRemoteOpts...); werr != nil {
			lastTargetErr = fmt.Errorf("跨集群复制镜像到 %s 失败: %w", pushRefStr, werr)
			continue
		}
		return false, nil
	}
	if lastTargetErr != nil {
		return false, lastTargetErr
	}
	return false, formatArtifactEvictedError(art)
}

func (m *MarketRegistryService) fallbackEvictedTarGroup(
	ctx context.Context,
	dstCluster string,
	group batchSyncTarGroup,
	dstRemoteOpts []remote.Option,
	outcomes []batchSyncOutcome,
	upsertSync func(*store.MarketImageSyncRecord),
) {
	buckets := buildMultiArchBuckets(group.items)
	handled := make(map[int]bool, len(group.items))
	for _, item := range group.items {
		if handled[item.idx] {
			continue
		}
		copiedAsIndex, err := m.copyEvictedArtifactFromPeerRegistry(ctx, dstCluster, item.art, item.dstRef, item.pushRefStr, dstRemoteOpts)
		if err != nil {
			handled[item.idx] = true
			markBatchItemFailure(item, outcomes, upsertSync, err)
			continue
		}
		now := time.Now().UTC()
		if copiedAsIndex {
			if key := multiArchBucketKey(item.art); key != "" {
				for _, it := range buckets[key] {
					if !handled[it.idx] {
						handled[it.idx] = true
						markBatchItemSuccess(it, outcomes, upsertSync, now)
					}
				}
				continue
			}
		}
		handled[item.idx] = true
		markBatchItemSuccess(item, outcomes, upsertSync, now)
	}
}

func (m *MarketRegistryService) syncSingleArtifactToDst(
	ctx context.Context,
	normCluster string,
	art store.MarketImageArtifact,
	dstRef name.Reference,
	pushRefStr string,
	remoteOpts []remote.Option,
	rec *store.MarketImageSyncRecord,
	upsertSync func(),
) (*store.MarketImageSyncRecord, error) {
	finishSuccess := func() (*store.MarketImageSyncRecord, error) {
		now := time.Now().UTC()
		rec.Status, rec.ProgressPct, rec.SyncedAt, rec.ErrorText = "synced", 100, &now, ""
		upsertSync()
		m.touchSyncedArtifacts(ctx, []string{art.ID})
		return rec, nil
	}
	failRecord := func(syncErr error) (*store.MarketImageSyncRecord, error) {
		rec.Status, rec.ErrorText = "failed", syncErr.Error()
		upsertSync()
		return rec, syncErr
	}
	if desc, herr := remote.Head(dstRef, remoteOpts...); herr == nil && remoteDigestMatchesArtifact(desc, art) {
		return finishSuccess()
	}
	if isArtifactEvicted(art) {
		if _, cerr := m.copyEvictedArtifactFromPeerRegistry(ctx, normCluster, art, dstRef, pushRefStr, remoteOpts); cerr != nil {
			return failRecord(cerr)
		}
		return finishSuccess()
	}
	if m.s3 == nil || !m.s3.IsConfigured() {
		return failRecord(ErrMarketS3NotConfigured)
	}
	tmpTarPath, derr := m.downloadArtifactTarToTemp(ctx, art.TarObjectKey)
	if derr != nil {
		if errors.Is(derr, ErrMarketObjectNotFound) {
			if _, cerr := m.copyEvictedArtifactFromPeerRegistry(ctx, normCluster, art, dstRef, pushRefStr, remoteOpts); cerr == nil {
				return finishSuccess()
			} else {
				return failRecord(cerr)
			}
		}
		return failRecord(derr)
	}
	defer os.Remove(tmpTarPath)
	img, err := LoadImageFromTarForArtifact(tmpTarPath, art.SourceImage, art.Digest, art.Arch)
	if err != nil {
		return failRecord(fmt.Errorf("加载镜像 tar 失败: %w", err))
	}
	if err := verifyImageDigestMatch(img, art.Digest, art.SourceImage); err != nil {
		return failRecord(err)
	}
	if err := remote.Write(dstRef, img, remoteOpts...); err != nil {
		return failRecord(fmt.Errorf("推送镜像到 %s 失败: %w", pushRefStr, err))
	}
	return finishSuccess()
}
