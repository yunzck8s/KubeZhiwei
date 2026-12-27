package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

type uploadArchivePersistHooks struct {
	fixedBundleID string
	ownerPod      string
	requireOwned  bool
	onStage       func(stage string, pct int)
	beforeReady   func(res *MarketUploadResult) error
}

var errBundleOwnershipLost = errors.New("离线包解析归属权已失效")

type uploadLocalLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	uploadLocalLocksMu sync.Mutex
	uploadLocalLocks   = make(map[string]*uploadLocalLockEntry)
)

func acquireUploadLocalLock(ctx context.Context, uploadID string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := strings.TrimSpace(uploadID)
	uploadLocalLocksMu.Lock()
	entry, ok := uploadLocalLocks[key]
	if !ok {
		entry = &uploadLocalLockEntry{}
		uploadLocalLocks[key] = entry
	}
	entry.refs++
	uploadLocalLocksMu.Unlock()

	releaseRef := func() {
		uploadLocalLocksMu.Lock()
		entry.refs--
		if entry.refs <= 0 && uploadLocalLocks[key] == entry {
			delete(uploadLocalLocks, key)
		}
		uploadLocalLocksMu.Unlock()
	}

	entry.mu.Lock()
	if err := ctx.Err(); err != nil {
		entry.mu.Unlock()
		releaseRef()
		return nil, err
	}
	return func() {
		entry.mu.Unlock()
		releaseRef()
	}, nil
}

const marketAsyncUploadThresholdBytes int64 = 128 << 20

var (
	marketUploadParseHeartbeatInterval = 30 * time.Second
	marketUploadAsyncParseTimeout      = 30 * time.Minute
)

func bundleArchiveContentType(fileName string) string {
	lower := strings.ToLower(strings.TrimSpace(fileName))
	switch {
	case strings.HasSuffix(lower, ".tar.xz"), strings.HasSuffix(lower, ".txz"):
		return "application/x-xz"
	case strings.HasSuffix(lower, ".tar"):
		return "application/x-tar"
	default:
		return "application/gzip"
	}
}

func sanitizeUploadBundleError(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if idx := strings.Index(cleaned, "goroutine "); idx >= 0 {
		cleaned = strings.TrimSpace(cleaned[:idx])
	}
	cleaned = strings.ReplaceAll(strings.ReplaceAll(cleaned, "\r", " "), "\n", " ")
	if len(cleaned) > 512 {
		cleaned = strings.TrimSpace(cleaned[:512]) + "..."
	}
	if cleaned == "" {
		return "离线包解析失败"
	}
	return cleaned
}

// GetChunkedUploadSession 查询指定分片上传会话的当前状态与已上传分片列表。
func (s *MarketService) GetChunkedUploadSession(ctx context.Context, uploadID string) (*store.MarketUploadSession, error) {
	repo, err := s.readyRepo()
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(uploadID)
	if id == "" {
		return nil, fmt.Errorf("%w: upload_id 不能为空", ErrBadRequest)
	}
	sess, err := repo.GetUploadSession(ctx, id)
	if err != nil {
		return nil, wrapMarketNotFound(err, fmt.Sprintf("上传会话 %s 不存在", id))
	}
	if sess.UploadedParts == nil {
		sess.UploadedParts = []store.MarketUploadPart{}
	}
	return sess, nil
}

// CompleteChunkedUploadWithAsync 合并分片并校验 SHA-256，支持按包体大小或 asyncMode 异步执行后台解包与镜像入库。
func (s *MarketService) CompleteChunkedUploadWithAsync(
	ctx context.Context,
	uploadID, expectedSHA256 string,
	dryRun bool,
	asyncMode *bool,
	parts []MarketChunkPartCheck,
	operator string,
) (res *MarketUploadResult, accepted bool, err error) {
	repo, err := s.readyRepo()
	if err != nil {
		return nil, false, err
	}
	var out *MarketUploadResult
	var isAccepted bool
	err = s.withUploadLock(ctx, uploadID, func() error {
		sess, gerr := repo.GetUploadSession(ctx, uploadID)
		if gerr != nil {
			return wrapMarketNotFound(gerr, fmt.Sprintf("上传会话 %s 不存在", uploadID))
		}
		if sess.Status == "completed" {
			if dryRun {
				return fmt.Errorf("%w: 上传会话已完成，无法再执行 dry_run", ErrMarketConflict)
			}
			if prev, derr := s.GetBundleDetail(ctx, sess.BundleID); derr == nil && prev.BundleID != "" {
				out = prev
				return nil
			}
		}
		if sess.Status != "active" {
			return fmt.Errorf("%w: 上传会话状态 %s 不允许执行合并", ErrMarketConflict, sess.Status)
		}
		if sess.ExpiresAt != nil && sess.ExpiresAt.Before(time.Now().UTC()) {
			return fmt.Errorf("%w: 上传会话已过期", ErrMarketConflict)
		}
		ordered, oerr := collectOrderedParts(sess, parts)
		if oerr != nil {
			return oerr
		}
		runAsync := shouldRunAsyncUpload(dryRun, asyncMode, sess.TotalSize)
		origBundleID := sess.BundleID
		sess.Status = "assembling"
		if uerr := repo.UpsertUploadSession(ctx, sess); uerr != nil {
			return uerr
		}
		markFailed := func(cause error) error {
			s.markChunkedUploadFailed(sess, origBundleID, cause)
			return cause
		}
		if _, aerr := s.s3().AssembleParts(ctx, uploadID, ordered, sess.TargetObjectKey, bundleArchiveContentType(sess.FileName)); aerr != nil {
			return markFailed(aerr)
		}
		wantSHA := firstNonEmpty(normalizeSHA256Hex(expectedSHA256), normalizeSHA256Hex(sess.SHA256))
		var meta MarketUploadMetadata
		var existingBundle *store.MarketUploadBundle
		if b, berr := repo.GetUploadBundle(ctx, origBundleID); berr == nil && b != nil {
			existingBundle = b
			if len(b.Manifest) > 0 {
				_ = json.Unmarshal(b.Manifest, &meta)
			}
		}
		if runAsync {
			bundleRec := existingBundle
			if bundleRec == nil {
				bundleRec = &store.MarketUploadBundle{
					ID: origBundleID, FileName: sess.FileName, FileSize: sess.TotalSize,
					SHA256: sess.SHA256, UploadedBy: operator,
				}
			}
			now := time.Now().UTC()
			bundleRec.ObjectKey = sess.TargetObjectKey
			bundleRec.Status = "parsing"
			bundleRec.ParseStage = "verifying_extracting"
			bundleRec.ProgressPct = 20
			bundleRec.OwnerPod = currentPodName()
			bundleRec.HeartbeatAt = &now
			bundleRec.ErrorText = ""
			if uerr := repo.UpsertUploadBundle(ctx, bundleRec); uerr != nil {
				return markFailed(uerr)
			}
			sessCopy := *sess
			sessCopy.UploadedParts = append([]store.MarketUploadPart(nil), sess.UploadedParts...)
			bundleCopy := *bundleRec
			go s.runAsyncBundleParse(&sessCopy, &bundleCopy, wantSHA, meta, operator)
			out = &MarketUploadResult{
				BundleID:    origBundleID,
				Status:      "parsing",
				ParseStage:  "verifying_extracting",
				ProgressPct: 20,
				FileName:    sess.FileName,
				SizeBytes:   sess.TotalSize,
				Variants:    []MarketUploadVariantView{},
				Images:      []MarketImageArtifactView{},
				Warnings:    []string{},
			}
			isAccepted = true
			return nil
		}
		syncRes, serr := s.finishChunkedUploadSync(ctx, sess, origBundleID, wantSHA, dryRun, meta, operator)
		if serr != nil {
			return markFailed(serr)
		}
		out = syncRes
		return nil
	})
	return out, isAccepted, err
}

func shouldRunAsyncUpload(dryRun bool, asyncMode *bool, totalSize int64) bool {
	if dryRun {
		return false
	}
	if asyncMode != nil {
		return *asyncMode
	}
	return totalSize > marketAsyncUploadThresholdBytes
}

func (s *MarketService) markChunkedUploadFailed(sess *store.MarketUploadSession, bundleID string, cause error) {
	if sess == nil || cause == nil {
		return
	}
	s.cleanupSessionS3Artifacts(sess.ID, sess.TargetObjectKey, true)
	cCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sess.Status, sess.ErrorText = "failed", cause.Error()
	if uerr := s.repo().UpsertUploadSession(cCtx, sess); uerr != nil {
		logger.Warn("[Market] 标记分片上传会话失败状态落库异常 (%s): %v", sess.ID, uerr)
	}
	if strings.TrimSpace(bundleID) != "" {
		if b, berr := s.repo().GetUploadBundle(cCtx, bundleID); berr == nil && b != nil && b.Status != "parsed" {
			now := time.Now().UTC()
			b.Status = "failed"
			b.ErrorText = sanitizeUploadBundleError(cause.Error())
			b.CompletedAt = &now
			if uerr := s.repo().UpsertUploadBundle(cCtx, b); uerr != nil {
				logger.Warn("[Market] 标记离线包失败状态落库异常 (%s): %v", bundleID, uerr)
			}
		}
	}
}

func (s *MarketService) finishChunkedUploadSync(
	ctx context.Context,
	sess *store.MarketUploadSession,
	origBundleID, wantSHA string,
	dryRun bool,
	meta MarketUploadMetadata,
	operator string,
) (*MarketUploadResult, error) {
	// 单次 S3 流式下载同时完成落盘与 SHA-256 计算，消除重复 GetObject 读取。
	tmpPath, written, actualSHA, derr := s.downloadObjectToTempWithSHA(ctx, sess.TargetObjectKey)
	if derr != nil {
		return nil, derr
	}
	defer os.Remove(tmpPath)
	if wantSHA != "" && !strings.EqualFold(wantSHA, actualSHA) {
		return nil, fmt.Errorf("%w: 合并后文件 SHA-256 校验失败（期望 %s，实际 %s）", ErrBadRequest, wantSHA, actualSHA)
	}
	meta.DryRun = dryRun
	res, perr := s.ProcessUploadedArchive(ctx, tmpPath, sess.FileName, written, actualSHA, sess.TargetObjectKey, "", nil, meta, operator)
	if perr != nil {
		return nil, perr
	}
	if dryRun {
		if cerr := s.cleanupSessionS3Artifacts(sess.ID, sess.TargetObjectKey, true); cerr != nil {
			logger.Warn("[Market] Dry-Run 清理暂存/组装对象失败 (%s): %v", sess.ID, cerr)
		}
		s.deleteBundleDetached(origBundleID)
		sess.Status, sess.ErrorText = "aborted", ""
		if uerr := s.upsertSessionDetached(sess); uerr != nil {
			return nil, uerr
		}
		return res, nil
	}
	if res != nil && res.AlreadyExists && res.BundleID != "" && res.BundleID != origBundleID {
		if cerr := s.cleanupSessionS3Artifacts(sess.ID, sess.TargetObjectKey, true); cerr != nil {
			logger.Warn("[Market] 幂等命中后清理冗余组装对象失败 (%s): %v", sess.ID, cerr)
		}
		s.deleteBundleDetached(origBundleID)
	}
	if res != nil && res.BundleID != "" {
		sess.BundleID = res.BundleID
	}
	sess.Status, sess.ErrorText = "completed", ""
	if uerr := s.upsertSessionDetached(sess); uerr != nil {
		return nil, uerr
	}
	return res, nil
}

func (s *MarketService) runAsyncBundleParse(
	sess *store.MarketUploadSession,
	bundleRec *store.MarketUploadBundle,
	wantSHA string,
	meta MarketUploadMetadata,
	operator string,
) {
	repo := s.repo()
	if sess == nil || bundleRec == nil || repo == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), marketUploadAsyncParseTimeout)
	defer cancel()

	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		lockKey, token := store.RedisKeyMarketUploadLock("parse-"+sess.ID), uuid.NewString()
		acquired, lerr := rt.Redis.AcquireLock(bgCtx, lockKey, token, 15*time.Minute)
		if lerr != nil {
			s.markChunkedUploadFailed(sess, bundleRec.ID, fmt.Errorf("获取异步解析锁失败: %w", lerr))
			return
		}
		if !acquired {
			s.markChunkedUploadFailed(sess, bundleRec.ID, fmt.Errorf("%w: 离线包解析任务已在执行中", ErrMarketConflict))
			return
		}
		defer func() {
			rCtx, rCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer rCancel()
			_, _ = rt.Redis.ReleaseLock(rCtx, lockKey, token)
		}()
	}

	hbCtx, hbCancel := context.WithCancel(context.Background())
	hbDone := make(chan struct{})
	hbInterval := marketUploadParseHeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = 30 * time.Second
	}
	go func() {
		defer close(hbDone)
		ticker := time.NewTicker(hbInterval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				tCtx, tCancel := context.WithTimeout(context.Background(), 5*time.Second)
				if err := repo.TouchUploadBundleHeartbeat(tCtx, bundleRec.ID, bundleRec.OwnerPod); err != nil && !errors.Is(err, store.ErrNotFound) {
					logger.Warn("[Market] 续期离线包解析心跳失败 (%s): %v", bundleRec.ID, err)
				}
				tCancel()
			}
		}
	}()

	completed := false
	defer func() {
		if r := recover(); r != nil {
			logger.Error("[Market] 异步解析协程 panic (bundle=%s): %s", bundleRec.ID, sanitizeUploadBundleError(fmt.Sprintf("%v", r)))
			hbCancel()
			<-hbDone
			s.markChunkedUploadFailed(sess, bundleRec.ID, fmt.Errorf("离线包异步解析异常终止"))
			return
		}
		hbCancel()
		<-hbDone
		if !completed {
			s.markChunkedUploadFailed(sess, bundleRec.ID, fmt.Errorf("离线包异步解析未正常收敛"))
		}
	}()

	tmpPath, written, actualSHA, derr := s.downloadObjectToTempWithSHA(bgCtx, sess.TargetObjectKey)
	if derr != nil {
		completed = true
		s.markChunkedUploadFailed(sess, bundleRec.ID, derr)
		return
	}
	defer os.Remove(tmpPath)
	if wantSHA != "" && !strings.EqualFold(wantSHA, actualSHA) {
		completed = true
		s.markChunkedUploadFailed(sess, bundleRec.ID, fmt.Errorf("%w: 合并后文件 SHA-256 校验失败（期望 %s，实际 %s）", ErrBadRequest, wantSHA, actualSHA))
		return
	}

	var ownershipLost atomic.Bool
	onStage := func(stage string, pct int) {
		uCtx, uCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer uCancel()
		updated, uerr := repo.UpdateUploadBundleProgressIfOwned(uCtx, bundleRec.ID, bundleRec.OwnerPod, stage, pct)
		if uerr != nil {
			logger.Warn("[Market] 更新离线包解析进度失败 (%s): %v", bundleRec.ID, uerr)
			return
		}
		if !updated {
			logger.Warn("[Market] 离线包 %s 已丧失解析归属权或已被回收，取消旧执行器 (owner=%s stage=%s)", bundleRec.ID, bundleRec.OwnerPod, stage)
			ownershipLost.Store(true)
			cancel()
			return
		}
		now := time.Now().UTC()
		bundleRec.ParseStage = stage
		bundleRec.ProgressPct = pct
		bundleRec.HeartbeatAt = &now
	}

	sessionCompleted := false
	hooks := uploadArchivePersistHooks{
		fixedBundleID: bundleRec.ID,
		ownerPod:      bundleRec.OwnerPod,
		requireOwned:  true,
		onStage:       onStage,
		beforeReady: func(r *MarketUploadResult) error {
			if r != nil && r.BundleID != "" {
				sess.BundleID = r.BundleID
			}
			sess.Status, sess.ErrorText = "completed", ""
			if uerr := s.upsertSessionDetached(sess); uerr != nil {
				return uerr
			}
			sessionCompleted = true
			return nil
		},
	}

	meta.DryRun = false
	res, perr := s.processUploadedArchiveInternal(bgCtx, tmpPath, sess.FileName, written, actualSHA, sess.TargetObjectKey, "", nil, meta, operator, hooks)
	if perr != nil {
		completed = true
		if errors.Is(perr, errBundleOwnershipLost) || ownershipLost.Load() {
			logger.Warn("[Market] 离线包 %s 已丧失解析归属权，不覆盖外部状态", bundleRec.ID)
			return
		}
		if sessionCompleted {
			// 会话与制品已提交，仅将未落盘的离线包状态标记为 failed，不删除已提交 S3 制品。
			cCtx, cCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cCancel()
			now := time.Now().UTC()
			bundleRec.Status = "failed"
			bundleRec.ErrorText = sanitizeUploadBundleError(perr.Error())
			bundleRec.CompletedAt = &now
			_ = repo.UpsertUploadBundle(cCtx, bundleRec)
			return
		}
		s.markChunkedUploadFailed(sess, bundleRec.ID, perr)
		return
	}

	if ownershipLost.Load() {
		completed = true
		return
	}

	if !sessionCompleted {
		if res != nil && res.AlreadyExists && res.BundleID != "" && res.BundleID != bundleRec.ID {
			resCopy := *res
			resCopy.ParseStage = "completed"
			resCopy.ProgressPct = 100
			manifestRaw, _ := json.Marshal(&resCopy)
			now := time.Now().UTC()
			bundleRec.Status = "parsed"
			bundleRec.ParseStage = "completed"
			bundleRec.ProgressPct = 100
			bundleRec.Manifest = manifestRaw
			bundleRec.CompletedAt = &now
			updated, uerr := repo.CompleteUploadBundleIfOwned(bgCtx, bundleRec, bundleRec.OwnerPod)
			if uerr != nil {
				logger.Warn("[Market] 更新幂等离线包详情失败 (%s): %v", bundleRec.ID, uerr)
				completed = true
				s.markChunkedUploadFailed(sess, bundleRec.ID, uerr)
				return
			}
			if !updated {
				logger.Warn("[Market] 幂等离线包 %s 已丧失归属权或已被回收，跳过完成回写", bundleRec.ID)
				completed = true
				return
			}
			if cerr := s.cleanupSessionS3Artifacts(sess.ID, sess.TargetObjectKey, true); cerr != nil {
				logger.Warn("[Market] 异步幂等命中后清理冗余对象失败 (%s): %v", sess.ID, cerr)
			}
			sess.BundleID = res.BundleID
		}
		sess.Status, sess.ErrorText = "completed", ""
		if uerr := s.upsertSessionDetached(sess); uerr != nil {
			completed = true
			s.markChunkedUploadFailed(sess, bundleRec.ID, uerr)
			return
		}
		sessionCompleted = true
	}
	completed = true
}

// RunUploadBundleReapOnce 回收心跳超时的 parsing 离线包任务，防止异常退出导致状态长期卡滞。
func (s *MarketService) RunUploadBundleReapOnce(ctx context.Context) (int64, error) {
	repo := s.repo()
	if repo == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rCtx, cancel := context.WithTimeout(ctx, marketReleaseTaskPersistTimeout)
	defer cancel()
	staleBefore := time.Now().UTC().Add(-config.DefaultMarketReleaseTaskStaleTTL)
	n, err := repo.ReclaimStaleUploadBundles(rCtx, staleBefore, "离线包解析心跳超时，已被回收标记为失败")
	if err != nil {
		logger.Warn("[Market] 回收超时解析离线包任务失败: %v", err)
		return 0, err
	}
	if n > 0 {
		logger.Warn("[Market] 已回收 %d 条心跳超时离线包解析任务", n)
	}
	return n, nil
}

func (s *MarketService) saveUploadedImageArtifactsDedup(
	ctx context.Context,
	appRec *store.MarketApp,
	cvRec *store.MarketChartVersion,
	existingCVImages []store.MarketImageArtifact,
	imgs []ParsedMarketImage,
) ([]MarketImageArtifactView, error) {
	saved := make([]MarketImageArtifactView, 0, len(imgs))
	uploadedTarKeys := make(map[string]bool)
	for _, img := range imgs {
		tarSHA := normalizeSHA256Hex(img.TarSHA256)
		if tarSHA == "" && img.TarFilePath != "" {
			computed, cerr := ComputeFileSHA256(img.TarFilePath)
			if cerr != nil {
				return nil, fmt.Errorf("计算镜像归档 SHA-256 失败: %w", cerr)
			}
			tarSHA = normalizeSHA256Hex(computed)
		}
		var tarKey string
		var kerr error
		if tarSHA != "" {
			tarKey, kerr = BuildImageArchiveObjectKey(appRec.ID, tarSHA)
		} else {
			shortDig := strings.TrimPrefix(img.Digest, "sha256:")
			if len(shortDig) > 12 {
				shortDig = shortDig[:12]
			}
			tarKey, kerr = buildImageTarObjectKey(appRec.ID, img.ImageName, img.ImageTag, img.Arch, shortDig)
		}
		if kerr != nil {
			return nil, fmt.Errorf("%w: %v", ErrBadRequest, kerr)
		}
		if img.TarFilePath != "" && !uploadedTarKeys[tarKey] {
			exists, eerr := s.s3().ObjectExists(ctx, tarKey)
			if eerr != nil {
				return nil, eerr
			}
			if !exists {
				if _, err := putLocalFileToS3WithSHA256(ctx, s.s3(), tarKey, img.TarFilePath, img.TarSize, "application/x-tar"); err != nil {
					return nil, err
				}
			}
			uploadedTarKeys[tarKey] = true
		}
		now := time.Now().UTC()
		art := &store.MarketImageArtifact{
			AppID: appRec.ID, ChartVersionID: cvRec.ID, SourceImage: img.SourceImage, RegistryRepo: img.RegistryRepo,
			ImageTag: img.ImageTag, Digest: img.Digest, IndexDigest: img.IndexDigest, Arch: img.Arch, OS: img.OS, TarObjectKey: tarKey, TarSize: img.TarSize,
			TarStatus: "stored", TarEvictedAt: nil, LastUsedAt: &now, Status: "ready",
		}
		for _, ex := range existingCVImages {
			if ex.SourceImage == art.SourceImage && strings.EqualFold(ex.Arch, art.Arch) {
				art.ID = ex.ID
				break
			}
		}
		if err := s.repo().UpsertImageArtifact(ctx, art); err != nil {
			return nil, err
		}
		saved = append(saved, toImageArtifactView(*art, cvRec.Version, nil))
	}
	return saved, nil
}

func (s *MarketService) deleteAppS3ArtifactsDedup(ctx context.Context, cvs []store.MarketChartVersion, arts []store.MarketImageArtifact) []error {
	var delErrs []error
	seenKeys := make(map[string]bool)
	deleteOnce := func(rawKey, label string) {
		key := strings.TrimSpace(rawKey)
		if key == "" || seenKeys[key] {
			return
		}
		seenKeys[key] = true
		if derr := s.s3().DeleteObject(ctx, key); derr != nil && !errors.Is(derr, ErrMarketObjectNotFound) {
			delErrs = append(delErrs, fmt.Errorf("删除%s %s: %w", label, key, derr))
		}
	}
	for _, art := range arts {
		deleteOnce(art.TarObjectKey, "镜像制品")
	}
	for _, cv := range cvs {
		deleteOnce(cv.ChartObjectKey, "Chart 制品")
		deleteOnce(cv.StackAssetsKey, "Stack 资产")
		var cm ChartStoredMeta
		if len(cv.ChartMeta) > 0 && json.Unmarshal(cv.ChartMeta, &cm) == nil {
			if cm.HooksSpec != nil {
				deleteOnce(cm.HooksSpec.HooksObjectKey, "Hook 制品")
			}
			deleteOnce(cm.StackAssetsKey, "Stack 资产")
		}
	}
	return delErrs
}

func countRehydratedImages(existing []store.MarketImageArtifact, saved []MarketImageArtifactView) int {
	if len(existing) == 0 || len(saved) == 0 {
		return 0
	}
	evictedIDs, evictedRefs := make(map[string]bool), make(map[string]bool)
	for _, ex := range existing {
		if strings.EqualFold(strings.TrimSpace(ex.TarStatus), "evicted") {
			if ex.ID != "" {
				evictedIDs[ex.ID] = true
			}
			evictedRefs[ex.SourceImage+"|"+strings.ToLower(strings.TrimSpace(ex.Arch))] = true
		}
	}
	if len(evictedIDs) == 0 && len(evictedRefs) == 0 {
		return 0
	}
	cnt := 0
	for _, img := range saved {
		if (img.ID != "" && evictedIDs[img.ID]) || evictedRefs[img.SourceImage+"|"+strings.ToLower(strings.TrimSpace(img.Arch))] {
			cnt++
		}
	}
	return cnt
}

func (s *MarketService) cleanupParsedRawBundleIfEnabled(ctx context.Context, repo store.MarketRepository, bundleID, bundleObjKey string) {
	key := strings.TrimSpace(bundleObjKey)
	if repo == nil || key == "" || s.s3() == nil || !s.s3().IsConfigured() {
		return
	}
	settings := s.GetEffectiveMarketStorageSettings(ctx)
	if !strings.EqualFold(strings.TrimSpace(settings.RawBundleCleanupMode), "after_parse") {
		return
	}
	if derr := s.s3().DeleteObject(ctx, key); derr != nil && !errors.Is(derr, ErrMarketObjectNotFound) {
		logger.Warn("[Market] 解析完成后清理原始离线包 %s 失败（将由 GC 重试）: %v", key, derr)
		return
	}
	if merr := repo.MarkUploadBundleRawCleaned(ctx, bundleID, time.Now().UTC()); merr != nil {
		logger.Warn("[Market] 标记离线包 %s 原始对象已清理失败: %v", bundleID, merr)
	}
}

type stackReleaseOwner struct {
	instanceID   string
	instanceName string
}

func (s *MarketService) buildStackStepReleaseOwnerMap(ctx context.Context, repo store.MarketRepository, normCluster string) map[string]stackReleaseOwner {
	out := make(map[string]stackReleaseOwner)
	if repo == nil {
		return out
	}
	steps, err := repo.ListAllActiveStackStepRuns(ctx)
	if err != nil || len(steps) == 0 {
		return out
	}
	insts, err := repo.ListStackInstances(ctx, "", "", "")
	if err != nil || len(insts) == 0 {
		return out
	}
	instMap := make(map[string]store.MarketStackInstance, len(insts))
	for _, inst := range insts {
		if !strings.EqualFold(strings.TrimSpace(inst.Status), "uninstalled") {
			instMap[inst.ID] = inst
		}
	}
	for _, step := range steps {
		relName := strings.TrimSpace(step.ReleaseName)
		if relName == "" {
			continue
		}
		inst, ok := instMap[step.InstanceID]
		if !ok || normalizeMarketClusterForReleaseList(inst.Cluster) != normCluster {
			continue
		}
		if ns := firstNonEmpty(strings.TrimSpace(step.TargetNamespace), strings.TrimSpace(inst.Namespace)); ns != "" {
			out[ns+"/"+relName] = stackReleaseOwner{instanceID: inst.ID, instanceName: inst.InstanceName}
		}
	}
	return out
}

// DeleteChartVersion 删除指定 Chart 版本/变体及其独享 S3 制品，受发布绑定、Stack 实例与跨版本镜像归档引用计数保护。
func (s *MarketService) DeleteChartVersion(ctx context.Context, appIDOrSlug, version, variant string) (*DeleteMarketChartVersionResp, error) {
	repo, err := s.readyRepo()
	if err != nil {
		return nil, err
	}
	app, cv, err := s.resolveAppAndChart(ctx, appIDOrSlug, version, variant)
	if err != nil {
		return nil, err
	}
	if err := checkChartVersionInUse(ctx, repo, app, cv); err != nil {
		return nil, err
	}
	allCVs, err := repo.ListChartVersions(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	sharedS3Keys, sharedBundleIDs := collectSharedChartKeys(allCVs, cv.ID)
	arts, err := repo.ListImageArtifacts(ctx, cv.ID)
	if err != nil {
		return nil, err
	}
	deletedS3, err := s.deleteChartVersionS3Objects(ctx, repo, cv, arts, sharedS3Keys, sharedBundleIDs)
	if err != nil {
		return nil, err
	}
	if err := repo.DeleteImageArtifactsByChartVersion(ctx, cv.ID); err != nil {
		return nil, err
	}
	if err := repo.DeleteChartVersion(ctx, cv.ID); err != nil {
		return nil, err
	}
	remainingCVs, err := repo.ListChartVersions(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	if latest := pickLatestChartVersion(remainingCVs); latest != nil {
		app.LatestVersion = latest.Version
	} else {
		app.LatestVersion = ""
	}
	if err := repo.UpsertApp(ctx, app); err != nil {
		return nil, err
	}
	return &DeleteMarketChartVersionResp{Deleted: true, DeletedImages: len(arts), DeletedS3Objects: deletedS3}, nil
}

func checkChartVersionInUse(ctx context.Context, repo store.MarketRepository, app *store.MarketApp, cv *store.MarketChartVersion) error {
	bindings, err := repo.ListReleaseBindings(ctx, "", "")
	if err != nil {
		return err
	}
	cvVariant := firstNonEmpty(strings.TrimSpace(cv.Variant), "default")
	for _, b := range bindings {
		if b.AppID != app.ID {
			continue
		}
		bVar := firstNonEmpty(strings.TrimSpace(b.Variant), "default")
		if b.ChartVersionID == cv.ID || (b.ChartVersionID == "" && b.ChartVersion == cv.Version && bVar == cvVariant) {
			return fmt.Errorf("%w: Chart 版本 %s (%s) 仍被发布实例 %s/%s 引用，无法删除", ErrMarketConflict, cv.Version, cvVariant, b.Namespace, b.ReleaseName)
		}
	}
	stackInsts, err := repo.ListStackInstances(ctx, "", "", app.ID)
	if err != nil {
		return err
	}
	for _, inst := range stackInsts {
		if strings.EqualFold(strings.TrimSpace(inst.Status), "uninstalled") {
			continue
		}
		if inst.ChartVersionID == cv.ID || (inst.ChartVersionID == "" && inst.ChartVersion == cv.Version) {
			return fmt.Errorf("%w: Chart 版本 %s 仍被 Stack 实例 %s/%s 引用，无法删除", ErrMarketConflict, cv.Version, inst.Namespace, inst.InstanceName)
		}
	}
	return nil
}

func collectSharedChartKeys(allCVs []store.MarketChartVersion, excludeCVID string) (map[string]bool, map[string]bool) {
	sharedS3Keys, sharedBundleIDs := make(map[string]bool), make(map[string]bool)
	for _, other := range allCVs {
		if other.ID == excludeCVID {
			continue
		}
		for _, k := range []string{other.ChartObjectKey, other.StackAssetsKey} {
			if tk := strings.TrimSpace(k); tk != "" {
				sharedS3Keys[tk] = true
			}
		}
		if cm := parseChartStoredMeta(&other); cm != nil {
			if tk := strings.TrimSpace(cm.StackAssetsKey); tk != "" {
				sharedS3Keys[tk] = true
			}
			if cm.HooksSpec != nil && strings.TrimSpace(cm.HooksSpec.HooksObjectKey) != "" {
				sharedS3Keys[strings.TrimSpace(cm.HooksSpec.HooksObjectKey)] = true
			}
		}
		if bid := strings.TrimSpace(other.UploadBundleID); bid != "" {
			sharedBundleIDs[bid] = true
		}
	}
	return sharedS3Keys, sharedBundleIDs
}

func (s *MarketService) deleteChartVersionS3Objects(
	ctx context.Context, repo store.MarketRepository, cv *store.MarketChartVersion,
	arts []store.MarketImageArtifact, sharedS3Keys, sharedBundleIDs map[string]bool,
) (int, error) {
	var delErrs []error
	seenDeleteKeys, deletedS3 := make(map[string]bool), 0
	deleteS3Key := func(rawKey, label string) {
		key := strings.TrimSpace(rawKey)
		if key == "" || seenDeleteKeys[key] {
			return
		}
		seenDeleteKeys[key] = true
		if derr := s.s3().DeleteObject(ctx, key); derr != nil {
			if !errors.Is(derr, ErrMarketObjectNotFound) {
				delErrs = append(delErrs, fmt.Errorf("删除%s %s: %w", label, key, derr))
			}
			return
		}
		deletedS3++
	}
	for _, rawKey := range []struct{ key, label string }{{cv.ChartObjectKey, "Chart 制品"}, {cv.StackAssetsKey, "Stack 资产"}} {
		if k := strings.TrimSpace(rawKey.key); k != "" && !sharedS3Keys[k] {
			deleteS3Key(k, rawKey.label)
		}
	}
	if cm := parseChartStoredMeta(cv); cm != nil {
		if k := strings.TrimSpace(cm.StackAssetsKey); k != "" && !sharedS3Keys[k] {
			deleteS3Key(k, "Stack 资产")
		}
		if cm.HooksSpec != nil {
			if k := strings.TrimSpace(cm.HooksSpec.HooksObjectKey); k != "" && !sharedS3Keys[k] {
				deleteS3Key(k, "Hook 制品")
			}
		}
	}
	for _, art := range arts {
		tarKey := strings.TrimSpace(art.TarObjectKey)
		if tarKey == "" || seenDeleteKeys[tarKey] {
			continue
		}
		refCnt, cerr := repo.CountImageArtifactsByTarKeyExcludingCV(ctx, tarKey, cv.ID)
		if cerr != nil {
			return 0, cerr
		}
		if refCnt == 0 {
			deleteS3Key(tarKey, "镜像归档")
		}
	}
	if bid := strings.TrimSpace(cv.UploadBundleID); bid != "" && !sharedBundleIDs[bid] {
		if b, berr := repo.GetUploadBundle(ctx, bid); berr == nil && b != nil && b.RawObjectCleanedAt == nil && strings.TrimSpace(b.ObjectKey) != "" {
			prevErrs := len(delErrs)
			deleteS3Key(b.ObjectKey, "离线包压缩包")
			if len(delErrs) == prevErrs {
				_ = repo.MarkUploadBundleRawCleaned(ctx, b.ID, time.Now().UTC())
			}
		}
	}
	if len(delErrs) > 0 {
		return deletedS3, errors.Join(delErrs...)
	}
	return deletedS3, nil
}

func (s *MarketService) cleanAppResidualRawBundles(ctx context.Context, repo store.MarketRepository, cvs []store.MarketChartVersion) []error {
	bundleIDs := make([]string, 0, len(cvs))
	for _, cv := range cvs {
		if bid := strings.TrimSpace(cv.UploadBundleID); bid != "" {
			bundleIDs = append(bundleIDs, bid)
		}
	}
	if len(bundleIDs) == 0 {
		return nil
	}
	bundles, err := repo.ListUploadBundlesByIDs(ctx, bundleIDs)
	if err != nil {
		return []error{err}
	}
	var errs []error
	now := time.Now().UTC()
	for _, b := range bundles {
		if b.RawObjectCleanedAt != nil || strings.TrimSpace(b.ObjectKey) == "" {
			continue
		}
		if derr := s.s3().DeleteObject(ctx, b.ObjectKey); derr != nil && !errors.Is(derr, ErrMarketObjectNotFound) {
			errs = append(errs, fmt.Errorf("删除离线包原始压缩包 %s: %w", b.ObjectKey, derr))
			continue
		}
		_ = repo.MarkUploadBundleRawCleaned(ctx, b.ID, now)
	}
	return errs
}

func (s *MarketService) deleteAppCascade(ctx context.Context, repo store.MarketRepository, app *store.MarketApp, force bool) error {
	bindings, err := repo.ListReleaseBindings(ctx, "", "")
	if err != nil {
		return err
	}
	var appBindingIDs []string
	for _, b := range bindings {
		if b.AppID != app.ID {
			continue
		}
		if !force {
			return fmt.Errorf("%w: 应用 %s 仍关联有已部署实例 (%s/%s)，请先卸载或传 force=true", ErrMarketConflict, app.Slug, b.Namespace, b.ReleaseName)
		}
		appBindingIDs = append(appBindingIDs, b.ID)
	}
	stackInsts, err := repo.ListStackInstances(ctx, "", "", app.ID)
	if err != nil {
		return err
	}
	var appStackIDs []string
	for _, inst := range stackInsts {
		if !strings.EqualFold(strings.TrimSpace(inst.Status), "uninstalled") && !force {
			return fmt.Errorf("%w: 应用 %s 仍关联有 Stack 实例 (%s/%s, status=%s)，请先卸载或传 force=true", ErrMarketConflict, app.Slug, inst.Namespace, inst.InstanceName, inst.Status)
		}
		appStackIDs = append(appStackIDs, inst.ID)
	}
	cvs, arts := s.listAppChartsAndImages(ctx, app.ID)
	delErrs := s.deleteAppS3ArtifactsDedup(ctx, cvs, arts)
	delErrs = append(delErrs, s.cleanAppResidualRawBundles(ctx, repo, cvs)...)
	if len(delErrs) > 0 {
		return errors.Join(delErrs...)
	}
	for _, bid := range appBindingIDs {
		if berr := repo.DeleteReleaseBinding(ctx, bid); berr != nil && !errors.Is(berr, store.ErrNotFound) {
			return berr
		}
	}
	for _, sid := range appStackIDs {
		if serr := repo.DeleteStackInstance(ctx, sid); serr != nil && !errors.Is(serr, store.ErrNotFound) {
			return serr
		}
	}
	return repo.DeleteApp(ctx, app.ID)
}
