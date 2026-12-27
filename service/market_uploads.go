package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

const (
	defaultChunkPartSize int64 = 16 * 1024 * 1024
	minChunkPartSize     int64 = 1 * 1024 * 1024
	maxChunkPartSize     int64 = 128 * 1024 * 1024
	uploadLockTTL        = 5 * time.Minute
	uploadCleanupTimeout = 30 * time.Second
)

// ErrMarketBusy 表示上传会话或存储 GC 分布式互斥锁正忙，客户端可退避重试（HTTP 429/503）。
var ErrMarketBusy = errors.New("上传会话锁正忙，请稍后重试")

var uploadLockRetryTimeout = 5 * time.Second

// ProcessUploadedArchive 校验、解析并入库（或 Dry-Run 预检）单次上传或分片组装完成的离线应用包。
func (s *MarketService) ProcessUploadedArchive(
	ctx context.Context,
	archivePath, archiveFileName string,
	archiveSize int64,
	archiveSHA256, existingS3Key, separateChartPath string,
	separateImagePaths []string,
	meta MarketUploadMetadata,
	operator string,
) (*MarketUploadResult, error) {
	return s.processUploadedArchiveInternal(ctx, archivePath, archiveFileName, archiveSize, archiveSHA256, existingS3Key, separateChartPath, separateImagePaths, meta, operator, uploadArchivePersistHooks{})
}

func (s *MarketService) processUploadedArchiveInternal(
	ctx context.Context,
	archivePath, archiveFileName string,
	archiveSize int64,
	archiveSHA256, existingS3Key, separateChartPath string,
	separateImagePaths []string,
	meta MarketUploadMetadata,
	operator string,
	hooks uploadArchivePersistHooks,
) (*MarketUploadResult, error) {
	repo, err := s.readyRepo()
	if err != nil {
		return nil, err
	}
	effArchiveSize, err := validateSingleUploadLimits(archivePath, archiveSize, existingS3Key, separateChartPath, separateImagePaths)
	if err != nil {
		return nil, err
	}
	if archiveSize <= 0 && effArchiveSize > 0 {
		archiveSize = effArchiveSize
	}
	if want := normalizeSHA256Hex(meta.SHA256); want != "" && archiveSHA256 != "" && !strings.EqualFold(want, normalizeSHA256Hex(archiveSHA256)) {
		return nil, fmt.Errorf("%w: 文件 SHA-256 校验不匹配（期望 %s，实际 %s）", ErrBadRequest, want, archiveSHA256)
	}
	parsed, err := ParseUploadedBundleWithOptions(archivePath, separateChartPath, separateImagePaths, meta)
	if err != nil {
		return nil, err
	}
	defer parsed.Cleanup()

	targetKey := firstNonEmpty(strings.TrimSpace(meta.AppID), strings.TrimSpace(meta.AppSlug), parsed.ChartName)
	var existingApp *store.MarketApp
	if targetKey != "" {
		existingApp, _ = s.resolveApp(ctx, targetKey)
	}
	if parsed.IsImageOnly && parsed.RuntimeType != "tool_image" && existingApp != nil && strings.EqualFold(existingApp.RuntimeType, "tool_image") {
		populateToolImageBundle(parsed, meta, archivePath)
	}
	var existingAppImages []store.MarketImageArtifact
	if existingApp != nil {
		_, existingAppImages = s.listAppChartsAndImages(ctx, existingApp.ID)
	}
	cls, existingCV, existingCVImages, existingSiblingCVs, err := ClassifyBundleUploadWithVariants(ctx, repo, existingApp, existingAppImages, parsed, meta.BundleVer)
	if err != nil {
		return nil, err
	}
	if cls.ChangeType == "duplicate" && existingApp != nil && existingCV != nil {
		return buildDuplicateUploadResult(existingApp, existingCV, existingSiblingCVs, existingCVImages, cls, archiveFileName, archiveSHA256, archiveSize), nil
	}
	if meta.DryRun {
		return buildDryRunUploadResult(targetKey, existingApp, parsed, cls), nil
	}
	return s.persistUploadedBundleWithHooks(ctx, existingApp, existingCV, existingCVImages, parsed, cls, archivePath, archiveFileName, archiveSize, archiveSHA256, existingS3Key, meta, operator, hooks)
}

func validateSingleUploadLimits(archivePath string, archiveSize int64, existingS3Key, separateChartPath string, separateImagePaths []string) (int64, error) {
	// 分片组装路径由 InitChunkedUpload / UploadChunkPart 校验各分片与总上限，不受 512 MiB 单次直传上限限制。
	if strings.TrimSpace(existingS3Key) != "" {
		return archiveSize, nil
	}
	if strings.TrimSpace(archivePath) != "" {
		sz := archiveSize
		if sz <= 0 {
			st, err := os.Stat(archivePath)
			if err != nil {
				return 0, fmt.Errorf("读取上传文件大小失败: %w", err)
			}
			sz = st.Size()
		}
		if sz > config.DefaultMarketMaxSingleUploadBytes {
			return sz, fmt.Errorf("%w: 单次直传文件大小超出 %d MiB 上限，请改用分片上传", ErrBadRequest, config.DefaultMarketMaxSingleUploadBytes>>20)
		}
		return sz, nil
	}
	var totalSeparate int64
	if strings.TrimSpace(separateChartPath) != "" {
		st, err := os.Stat(separateChartPath)
		if err != nil {
			return 0, fmt.Errorf("读取 Chart 文件大小失败: %w", err)
		}
		if st.Size() > config.DefaultMarketMaxChartUncompressedBytes {
			return 0, fmt.Errorf("%w: 单个 Chart 包大小超出 %d MiB 上限", ErrBadRequest, config.DefaultMarketMaxChartUncompressedBytes>>20)
		}
		totalSeparate += st.Size()
	}
	for _, p := range separateImagePaths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			return 0, fmt.Errorf("读取镜像归档大小失败: %w", err)
		}
		totalSeparate += st.Size()
		if totalSeparate > config.DefaultMarketMaxSingleUploadBytes {
			return 0, fmt.Errorf("%w: 分离上传总大小超出 %d MiB 单次直传上限", ErrBadRequest, config.DefaultMarketMaxSingleUploadBytes>>20)
		}
	}
	return 0, nil
}

func normalizeSHA256Hex(raw string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), "sha256:")
}

func putLocalFileToS3WithSHA256(ctx context.Context, s3Svc *MarketS3Service, key, localPath string, size int64, contentType string) (string, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	_, actualSHA, err := s3Svc.PutObjectStreamWithSHA256(ctx, key, f, size, contentType)
	return actualSHA, err
}

func buildImageTarObjectKey(appID, imageName, imageTag, arch, shortDig string) (string, error) {
	aid, err := cleanSingleKeySegment(appID, "app_id")
	if err != nil {
		return "", err
	}
	nameSeg := strings.Trim(strings.ReplaceAll(strings.TrimSpace(imageName), "\\", "/"), "/")
	if nameSeg == "" {
		nameSeg = "image"
	}
	tagSeg, err := cleanSingleKeySegment(firstNonEmpty(strings.TrimSpace(imageTag), "latest"), "image_tag")
	if err != nil {
		return "", err
	}
	archSeg, err := cleanSingleKeySegment(firstNonEmpty(strings.TrimSpace(arch), "amd64"), "arch")
	if err != nil {
		return "", err
	}
	digSeg, err := cleanSingleKeySegment(firstNonEmpty(strings.TrimSpace(shortDig), "latest"), "digest")
	if err != nil {
		return "", err
	}
	raw := fmt.Sprintf("images/%s/%s/%s/%s-%s.tar", aid, nameSeg, tagSeg, archSeg, digSeg)
	return cleanMarketObjectKey(raw)
}

func (s *MarketService) persistUploadedBundle(
	ctx context.Context,
	existingApp *store.MarketApp,
	existingCV *store.MarketChartVersion,
	existingCVImages []store.MarketImageArtifact,
	parsed *ParsedMarketBundle,
	cls *BundleClassificationResult,
	archivePath, archiveFileName string,
	archiveSize int64,
	archiveSHA256, existingS3Key string,
	meta MarketUploadMetadata,
	operator string,
) (*MarketUploadResult, error) {
	return s.persistUploadedBundleWithHooks(ctx, existingApp, existingCV, existingCVImages, parsed, cls, archivePath, archiveFileName, archiveSize, archiveSHA256, existingS3Key, meta, operator, uploadArchivePersistHooks{})
}

func (s *MarketService) persistUploadedBundleWithHooks(
	ctx context.Context,
	existingApp *store.MarketApp,
	existingCV *store.MarketChartVersion,
	existingCVImages []store.MarketImageArtifact,
	parsed *ParsedMarketBundle,
	cls *BundleClassificationResult,
	archivePath, archiveFileName string,
	archiveSize int64,
	archiveSHA256, existingS3Key string,
	meta MarketUploadMetadata,
	operator string,
	hooks uploadArchivePersistHooks,
) (*MarketUploadResult, error) {
	repo, s3Svc, now := s.repo(), s.s3(), time.Now().UTC()
	bundleID := strings.TrimSpace(hooks.fixedBundleID)
	if bundleID == "" {
		bundleID = newMarketID("bnd_", 16)
	}
	bundleObjKey := strings.TrimSpace(existingS3Key)
	if bundleObjKey != "" {
		var err error
		if bundleObjKey, err = cleanMarketObjectKey(bundleObjKey); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBadRequest, err)
		}
	} else if archivePath != "" {
		var err error
		bundleObjKey, err = BuildBundleObjectKey(bundleID, firstNonEmpty(strings.TrimSpace(archiveFileName), "bundle.tar.gz"))
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBadRequest, err)
		}
		uploadedSHA, uerr := putLocalFileToS3WithSHA256(ctx, s3Svc, bundleObjKey, archivePath, archiveSize, bundleArchiveContentType(archiveFileName))
		if uerr != nil {
			return nil, uerr
		}
		if want := normalizeSHA256Hex(archiveSHA256); want != "" && uploadedSHA != "" && !strings.EqualFold(want, uploadedSHA) {
			s.deleteObjectLogged(bundleObjKey)
			return nil, fmt.Errorf("%w: 上传到 S3 的离线包 SHA-256 校验不一致", ErrBadRequest)
		}
		if archiveSHA256 == "" {
			archiveSHA256 = uploadedSHA
		}
	}

	appRec, defNS := existingApp, extractDefaultNamespaceFromHints(parsed.DeployDefaults)
	if appRec == nil {
		appRec = &store.MarketApp{
			ID: newMarketID("app_", 12), Slug: firstNonEmpty(strings.TrimSpace(meta.AppSlug), strings.TrimSpace(meta.AppID), parsed.ChartName),
			Name: parsed.ChartName, DisplayName: firstNonEmpty(strings.TrimSpace(meta.DisplayName), parsed.BundleMeta.DisplayName, parsed.ChartName),
			Category: firstNonEmpty(strings.TrimSpace(meta.Category), parsed.BundleMeta.Category, "中间件"),
			Description: firstNonEmpty(parsed.Description, parsed.BundleMeta.Description), IconURL: parsed.IconURL, HomeURL: parsed.HomeURL,
			SourceType: "upload", RuntimeType: firstNonEmpty(parsed.RuntimeType, "k8s"), LatestVersion: parsed.ChartVersion, DefaultNamespace: defNS, Labels: []string{}, Status: "active", CreatedBy: operator,
		}
	} else {
		if parsed.RuntimeType != "" && appRec.RuntimeType == "" {
			appRec.RuntimeType = parsed.RuntimeType
		}
		if parsed.ChartVersion != "" && compareSemVerDesc(parsed.ChartVersion, appRec.LatestVersion) < 0 {
			appRec.LatestVersion = parsed.ChartVersion
		}
		if defNS != "" && appRec.DefaultNamespace == "" {
			appRec.DefaultNamespace = defNS
		}
	}
	if err := repo.UpsertApp(ctx, appRec); err != nil {
		return nil, err
	}
	if hooks.onStage != nil {
		hooks.onStage("uploading_images", 65)
	}
	cvRec, variantViews, hooksDetected, err := s.saveUploadedChartVariants(ctx, appRec, existingCV, parsed, meta, bundleID, operator)
	if err != nil {
		return nil, err
	}
	savedImgs, err := s.saveUploadedImageArtifacts(ctx, appRec, cvRec, existingCVImages, parsed.Images)
	if err != nil {
		return nil, err
	}
	res := &MarketUploadResult{
		BundleID: bundleID, Status: "ready", Outcome: cls.Outcome, ChangeType: cls.ChangeType,
		RuntimeType: firstNonEmpty(appRec.RuntimeType, parsed.RuntimeType, "k8s"), PackageFormat: firstNonEmpty(parsed.PackageFormat, "helm"),
		PackageKind: parsed.PackageKind, ParseStage: "completed", ProgressPct: 100, StackSpec: parsed.StackSpecRaw,
		AppID: appRec.ID, AppSlug: appRec.Slug, FileName: archiveFileName, ChartVersion: cvRec.Version, AppVersion: cvRec.AppVersion,
		Chart: &MarketUploadChartInfo{Name: appRec.Name, Version: cvRec.Version, AppVersion: cvRec.AppVersion, ChartPath: parsed.ChartPath, Digest: cvRec.Digest},
		Variants: variantViews, HooksDetected: hooksDetected, BinarySpec: parsed.BinarySpec,
		Images: savedImgs, DeployDefaults: parsed.DeployDefaults, DeployHints: parsed.DeployDefaults, Warnings: nonNilStrings(cls.Warnings),
		RehydratedCount: countRehydratedImages(existingCVImages, savedImgs),
		SHA256: archiveSHA256, SizeBytes: archiveSize, CreatedAt: now.Format(time.RFC3339),
	}
	manifestRaw, _ := json.Marshal(res)
	bundleRec := &store.MarketUploadBundle{
		ID: bundleID, FileName: firstNonEmpty(archiveFileName, "bundle.tar.gz"), FileSize: archiveSize,
		SHA256: archiveSHA256, ObjectKey: bundleObjKey, Status: "parsed", ParseStage: "completed", ProgressPct: 100,
		OwnerPod: hooks.ownerPod, Manifest: manifestRaw, UploadedBy: operator, CompletedAt: &now,
	}
	if hooks.requireOwned {
		updated, cerr := repo.CompleteUploadBundleIfOwned(ctx, bundleRec, hooks.ownerPod)
		if cerr != nil {
			return nil, cerr
		}
		if !updated {
			return nil, errBundleOwnershipLost
		}
	}
	if hooks.beforeReady != nil {
		if berr := hooks.beforeReady(res); berr != nil {
			return nil, berr
		}
	}
	if !hooks.requireOwned {
		if err := repo.UpsertUploadBundle(ctx, bundleRec); err != nil {
			return nil, err
		}
	}
	s.cleanupParsedRawBundleIfEnabled(ctx, repo, bundleID, bundleObjKey)
	return res, nil
}

func (s *MarketService) saveUploadedChartVersion(ctx context.Context, appRec *store.MarketApp, cvRec *store.MarketChartVersion, parsed *ParsedMarketBundle, meta MarketUploadMetadata, bundleID, operator string) (*store.MarketChartVersion, error) {
	if cvRec == nil {
		chartObjKey, err := BuildChartObjectKey(appRec.ID, parsed.ChartName, parsed.ChartVersion)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBadRequest, err)
		}
		_, actualSHA, err := s.s3().PutObjectStreamWithSHA256(ctx, chartObjKey, bytes.NewReader(parsed.ChartTGZ), int64(len(parsed.ChartTGZ)), "application/gzip")
		if err != nil {
			return nil, err
		}
		if want := normalizeSHA256Hex(parsed.ChartContentSHA256); want != "" && actualSHA != "" && !strings.EqualFold(want, actualSHA) {
			return nil, fmt.Errorf("Chart 包上传校验失败: 期望 %s, 实际 %s", want, actualSHA)
		}
		metaJSON, _ := json.Marshal(ChartStoredMeta{
			TemplateDigest: parsed.TemplateDigest, NonImageValuesDigest: parsed.NonImageValuesDigest,
			ChartPath: parsed.ChartPath, QuestionsYAML: parsed.QuestionsYAML, DeployDefaults: parsed.DeployDefaults,
			Changelog: firstNonEmpty(strings.TrimSpace(meta.Changelog), parsed.BundleMeta.Changelog),
			AppType:   firstNonEmpty(strings.TrimSpace(meta.AppType), parsed.BundleMeta.AppType, "bundle"),
		})
		srcRefs := make([]string, 0, len(parsed.Images))
		for _, img := range parsed.Images {
			srcRefs = append(srcRefs, img.SourceImage)
		}
		cvRec = &store.MarketChartVersion{
			ID: newMarketID("mcv_", 12), AppID: appRec.ID, Version: parsed.ChartVersion, AppVersion: parsed.AppVersion,
			Description: parsed.Description, Digest: parsed.ChartContentSHA256, ChartObjectKey: chartObjKey,
			ChartSize: int64(len(parsed.ChartTGZ)), ValuesYAML: parsed.DefaultValuesYAML, ValuesSchemaJSON: parsed.ValuesSchemaJSON,
			ReadmeMD: parsed.ReadmeMD, ChartMeta: metaJSON, Images: srcRefs, UploadBundleID: bundleID, Status: "active", CreatedBy: operator,
		}
	} else if parsed.AppVersion != "" && cvRec.AppVersion != parsed.AppVersion {
		cvRec.AppVersion, cvRec.UploadBundleID = parsed.AppVersion, bundleID
	}
	return cvRec, s.repo().UpsertChartVersion(ctx, cvRec)
}

func (s *MarketService) saveUploadedImageArtifacts(ctx context.Context, appRec *store.MarketApp, cvRec *store.MarketChartVersion, existingCVImages []store.MarketImageArtifact, imgs []ParsedMarketImage) ([]MarketImageArtifactView, error) {
	return s.saveUploadedImageArtifactsDedup(ctx, appRec, cvRec, existingCVImages, imgs)
}

// InitChunkedUpload 初始化离线包分片上传会话并校验文件名与体积上限。
func (s *MarketService) InitChunkedUpload(ctx context.Context, req MarketChunkInitRequest, operator string) (*store.MarketUploadSession, error) {
	repo, err := s.readyRepo()
	if err != nil {
		return nil, err
	}
	rawName := firstNonEmpty(strings.TrimSpace(req.FileName), strings.TrimSpace(req.Filename))
	totalSize := req.TotalSize
	if totalSize <= 0 {
		totalSize = req.FileSize
	}
	fname, err := SanitizeMarketFileName(rawName)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	lower := strings.ToLower(fname)
	if totalSize <= 0 || (!strings.HasSuffix(lower, ".tar.gz") && !strings.HasSuffix(lower, ".tgz") && !strings.HasSuffix(lower, ".tar") &&
		!strings.HasSuffix(lower, ".tar.xz") && !strings.HasSuffix(lower, ".txz")) {
		return nil, fmt.Errorf("%w: filename (.tar.gz/.tgz/.tar/.tar.xz/.txz) 与 total_size (>0) 必填", ErrBadRequest)
	}
	maxBundleBytes := config.EffectiveMarketMaxBundleUncompressedBytes()
	if totalSize > maxBundleBytes {
		return nil, fmt.Errorf("%w: 分片上传总大小超出安全上限 (%d MiB)", ErrBadRequest, maxBundleBytes>>20)
	}
	partSize := req.PartSize
	if partSize <= 0 {
		partSize = defaultChunkPartSize
	} else if partSize < minChunkPartSize && totalSize > minChunkPartSize {
		partSize = minChunkPartSize
	} else if partSize > maxChunkPartSize {
		partSize = maxChunkPartSize
	}
	totalParts := int((totalSize + partSize - 1) / partSize)
	if totalParts > maxS3ComposeParts {
		return nil, fmt.Errorf("%w: 分片总数量 (%d) 超出上限 (%d)", ErrBadRequest, totalParts, maxS3ComposeParts)
	}

	uploadID, bundleID := newMarketID("upl_", 16), newMarketID("bnd_", 16)
	targetObjectKey, err := BuildBundleObjectKey(bundleID, fname)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	exp := time.Now().UTC().Add(config.DefaultMarketUploadSessionTTL)
	metaRaw, _ := json.Marshal(MarketUploadMetadata{
		AppID: req.AppID, AppSlug: req.AppSlug, DisplayName: req.DisplayName, Category: req.Category,
		AppType: req.AppType, RuntimeType: req.RuntimeType, Variant: req.Variant,
		BundleVer: req.BundleVer, ChartPath: req.ChartPath, Changelog: req.Changelog,
		SourceSystem: req.SourceSystem, SHA256: req.SHA256,
	})
	if err := repo.UpsertUploadBundle(ctx, &store.MarketUploadBundle{
		ID: bundleID, FileName: fname, FileSize: totalSize, SHA256: req.SHA256, Status: "uploading", Manifest: metaRaw, UploadedBy: operator,
	}); err != nil {
		return nil, err
	}
	sess := &store.MarketUploadSession{
		ID: uploadID, BundleID: bundleID, FileName: fname, TotalSize: totalSize, ChunkSize: partSize,
		TotalParts: totalParts, UploadedParts: []store.MarketUploadPart{}, SHA256: req.SHA256,
		StagingPrefix: s.s3().StagingPrefix(uploadID), TargetObjectKey: targetObjectKey,
		Status: "active", CreatedBy: operator, ExpiresAt: &exp,
	}
	if err := repo.UpsertUploadSession(ctx, sess); err != nil {
		s.deleteBundleDetached(bundleID)
		return nil, err
	}
	return sess, nil
}

// UploadChunkPart 上传单个分片并在锁内复核会话仍处于未过期的 active 状态。
func (s *MarketService) UploadChunkPart(ctx context.Context, uploadID string, partNum int, reader io.Reader, size int64) (*MarketUploadPartInfo, error) {
	repo, err := s.readyRepo()
	if err != nil {
		return nil, err
	}
	sess, err := repo.GetUploadSession(ctx, uploadID)
	if err != nil {
		return nil, wrapMarketNotFound(err, fmt.Sprintf("上传会话 %s 不存在", uploadID))
	}
	if err := validateActiveSessionForPart(sess, partNum, size); err != nil {
		return nil, err
	}
	partInfo, err := s.s3().UploadPart(ctx, uploadID, partNum, io.LimitReader(reader, maxChunkPartSize+1), size)
	if err != nil {
		return nil, err
	}
	if partInfo.Size > maxChunkPartSize {
		s.deleteObjectLogged(partInfo.ObjectKey)
		return nil, fmt.Errorf("%w: 单个分片超出最大上传限制 (%d MiB)", ErrBadRequest, maxChunkPartSize>>20)
	}
	err = s.withUploadLock(ctx, uploadID, func() error {
		cur, gerr := repo.GetUploadSession(ctx, uploadID)
		if gerr != nil {
			s.deleteObjectLogged(partInfo.ObjectKey)
			return wrapMarketNotFound(gerr, fmt.Sprintf("上传会话 %s 不存在", uploadID))
		}
		if cur.Status != "active" || (cur.ExpiresAt != nil && cur.ExpiresAt.Before(time.Now().UTC())) {
			s.deleteObjectLogged(partInfo.ObjectKey)
			return fmt.Errorf("%w: 上传会话当前状态为 %s，无法接收分片", ErrMarketConflict, cur.Status)
		}
		rec, replaced := store.MarketUploadPart{PartNumber: partInfo.PartNumber, ETag: partInfo.ETag, Size: partInfo.Size, ObjectKey: partInfo.ObjectKey}, false
		for i := range cur.UploadedParts {
			if cur.UploadedParts[i].PartNumber == partNum {
				cur.UploadedParts[i], replaced = rec, true
				break
			}
		}
		if !replaced {
			cur.UploadedParts = append(cur.UploadedParts, rec)
		}
		cur.UploadedBytes = 0
		for _, p := range cur.UploadedParts {
			cur.UploadedBytes += p.Size
		}
		if uerr := repo.UpsertUploadSession(ctx, cur); uerr != nil {
			if !replaced {
				s.deleteObjectLogged(partInfo.ObjectKey)
			}
			return uerr
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &partInfo, nil
}

func validateActiveSessionForPart(sess *store.MarketUploadSession, partNum int, size int64) error {
	if sess.Status != "active" {
		return fmt.Errorf("%w: 上传会话当前状态为 %s，无法接收分片", ErrMarketConflict, sess.Status)
	}
	if sess.ExpiresAt != nil && sess.ExpiresAt.Before(time.Now().UTC()) {
		return fmt.Errorf("%w: 上传会话已过期", ErrMarketConflict)
	}
	if partNum < 1 || partNum > sess.TotalParts {
		return fmt.Errorf("%w: 分片序号 %d 超出有效范围 [1, %d]", ErrBadRequest, partNum, sess.TotalParts)
	}
	if size > maxChunkPartSize {
		return fmt.Errorf("%w: 单个分片超出最大上传限制 (%d MiB)", ErrBadRequest, maxChunkPartSize>>20)
	}
	return nil
}

// MarketChunkPartCheck 分片合并请求可选传入的单个分片 ETag 校验项
type MarketChunkPartCheck struct {
	PartNum int    `json:"part_num"`
	ETag    string `json:"etag"`
}

// CompleteChunkedUpload 合并已上传分片、单次流式校验 SHA-256 并同步执行解析入库或 Dry-Run 清理。
func (s *MarketService) CompleteChunkedUpload(ctx context.Context, uploadID, expectedSHA256 string, dryRun bool, parts []MarketChunkPartCheck, operator string) (*MarketUploadResult, error) {
	syncMode := false
	res, _, err := s.CompleteChunkedUploadWithAsync(ctx, uploadID, expectedSHA256, dryRun, &syncMode, parts, operator)
	return res, err
}

func collectOrderedParts(sess *store.MarketUploadSession, parts []MarketChunkPartCheck) ([]MarketUploadPartInfo, error) {
	partMap := make(map[int]MarketUploadPartInfo, len(sess.UploadedParts))
	for _, p := range sess.UploadedParts {
		partMap[p.PartNumber] = MarketUploadPartInfo{PartNumber: p.PartNumber, ETag: p.ETag, Size: p.Size, ObjectKey: p.ObjectKey}
	}
	if err := verifyRequestedParts(partMap, sess.TotalParts, parts); err != nil {
		return nil, err
	}
	ordered := make([]MarketUploadPartInfo, 0, sess.TotalParts)
	for i := 1; i <= sess.TotalParts; i++ {
		p, ok := partMap[i]
		if !ok {
			return nil, fmt.Errorf("%w: 缺少第 %d/%d 个分片", ErrBadRequest, i, sess.TotalParts)
		}
		ordered = append(ordered, p)
	}
	return ordered, nil
}

func verifyRequestedParts(partMap map[int]MarketUploadPartInfo, totalParts int, parts []MarketChunkPartCheck) error {
	if len(parts) == 0 {
		return nil
	}
	if len(parts) != totalParts {
		return fmt.Errorf("%w: 提交分片数 (%d) 与会话总数 (%d) 不一致", ErrBadRequest, len(parts), totalParts)
	}
	seen := make(map[int]bool, len(parts))
	for _, rp := range parts {
		recorded, ok := partMap[rp.PartNum]
		if !ok || seen[rp.PartNum] {
			return fmt.Errorf("%w: 分片 #%d 未上传或重复", ErrBadRequest, rp.PartNum)
		}
		seen[rp.PartNum] = true
		if wantETag := strings.Trim(strings.TrimSpace(rp.ETag), `"`); wantETag != "" && !strings.EqualFold(wantETag, strings.Trim(strings.TrimSpace(recorded.ETag), `"`)) {
			return fmt.Errorf("%w: 分片 #%d ETag 不一致", ErrBadRequest, rp.PartNum)
		}
	}
	return nil
}

func (s *MarketService) downloadObjectToTempWithSHA(ctx context.Context, objectKey string) (string, int64, string, error) {
	rc, info, err := s.s3().GetObject(ctx, objectKey)
	if err != nil {
		return "", 0, "", err
	}
	defer rc.Close()
	tmpFile, err := os.CreateTemp("", "kubea-assembled-*.tar.gz")
	if err != nil {
		return "", 0, "", err
	}
	tmpPath, hasher := tmpFile.Name(), sha256.New()
	maxBytes := config.EffectiveMarketMaxBundleUncompressedBytes()
	written, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), io.LimitReader(rc, maxBytes+1))
	closeErr := tmpFile.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return "", 0, "", copyErr
		}
		return "", 0, "", closeErr
	}
	if written > maxBytes {
		_ = os.Remove(tmpPath)
		return "", 0, "", fmt.Errorf("%w: 组装后离线包体积超出安全上限 (%d MiB)", ErrBadRequest, maxBytes>>20)
	}
	if info.Size > 0 && info.Size <= maxBytes {
		written = info.Size
	}
	return tmpPath, written, hex.EncodeToString(hasher.Sum(nil)), nil
}

// AbortChunkedUpload 中止分片上传并确保全部 S3 暂存/未完成分片清理成功后才更新会话状态。
func (s *MarketService) AbortChunkedUpload(ctx context.Context, uploadID string) error {
	repo, err := s.readyRepo()
	if err != nil {
		return err
	}
	return s.withUploadLock(ctx, uploadID, func() error {
		sess, gerr := repo.GetUploadSession(ctx, uploadID)
		if gerr != nil && !errors.Is(gerr, store.ErrNotFound) {
			return gerr
		}
		if sess != nil && sess.Status == "completed" {
			return fmt.Errorf("%w: 上传会话已完成，无法取消", ErrMarketConflict)
		}
		targetKey := ""
		deleteTarget := false
		if sess != nil {
			targetKey = sess.TargetObjectKey
			deleteTarget = sess.Status == "assembling"
		}
		if cerr := s.cleanupSessionS3Artifacts(uploadID, targetKey, deleteTarget); cerr != nil {
			logger.Warn("[Market] 取消分片上传 %s 时清理 S3 暂存失败: %v", uploadID, cerr)
			return cerr
		}
		if sess != nil {
			sess.Status, sess.ErrorText = "aborted", ""
			if uerr := repo.UpsertUploadSession(ctx, sess); uerr != nil {
				return uerr
			}
			if sess.BundleID != "" {
				if b, berr := repo.GetUploadBundle(ctx, sess.BundleID); berr == nil && b != nil && b.Status == "uploading" {
					b.Status, b.ErrorText = "failed", "aborted"
					_ = repo.UpsertUploadBundle(ctx, b)
				}
			}
		}
		return nil
	})
}

// GetBundleDetail 查询离线包解析与入库详情。
func (s *MarketService) GetBundleDetail(ctx context.Context, bundleID string) (*MarketUploadResult, error) {
	repo, err := s.readyRepo()
	if err != nil {
		return nil, err
	}
	b, err := repo.GetUploadBundle(ctx, strings.TrimSpace(bundleID))
	if err != nil {
		return nil, wrapMarketNotFound(err, fmt.Sprintf("离线包 %s 不存在", bundleID))
	}
	var res MarketUploadResult
	if len(b.Manifest) > 0 && json.Unmarshal(b.Manifest, &res) == nil && res.BundleID != "" {
		if res.Variants == nil {
			res.Variants = []MarketUploadVariantView{}
		}
		if res.Images == nil {
			res.Images = []MarketImageArtifactView{}
		}
		if res.Warnings == nil {
			res.Warnings = []string{}
		}
		if res.RuntimeType == "" {
			res.RuntimeType = "k8s"
		}
		if res.PackageFormat == "" {
			res.PackageFormat = "helm"
		}
		if b.Status == "parsing" || b.Status == "failed" {
			res.Status = b.Status
			res.ParseStage = b.ParseStage
			res.ProgressPct = b.ProgressPct
			if b.Status == "failed" {
				res.ErrorText = sanitizeUploadBundleError(b.ErrorText)
			}
		} else {
			if res.ParseStage == "" {
				res.ParseStage = b.ParseStage
			}
			if res.ProgressPct == 0 {
				res.ProgressPct = b.ProgressPct
			}
		}
		return &res, nil
	}
	errText := ""
	if b.Status == "failed" {
		errText = sanitizeUploadBundleError(b.ErrorText)
	}
	return &MarketUploadResult{
		BundleID: b.ID, Status: b.Status, ParseStage: b.ParseStage, ProgressPct: b.ProgressPct, ErrorText: errText,
		RuntimeType: "k8s", PackageFormat: "helm", FileName: b.FileName, SHA256: b.SHA256,
		SizeBytes: b.FileSize, Variants: []MarketUploadVariantView{}, Images: []MarketImageArtifactView{}, Warnings: []string{},
		CreatedAt: b.CreatedAt.UTC().Format(time.RFC3339),
	}, nil
}

// CleanupExpiredUploads 清理过期上传会话与 S3 孤儿暂存分片，聚合全部单项失败并仅在清理成功后推进会话状态。
func (s *MarketService) CleanupExpiredUploads(ctx context.Context) error {
	repo, s3Svc := s.repo(), s.s3()
	if repo == nil || s3Svc == nil || !s3Svc.IsConfigured() {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), uploadCleanupTimeout)
		defer cancel()
	}
	now := time.Now().UTC()
	expiredSessions, err := repo.ListExpiredUploadSessions(ctx, now, 200)
	if err != nil {
		logger.Warn("[Market] 查询过期上传会话失败: %v", err)
		return err
	}
	var errs []error
	for i := range expiredSessions {
		sess := expiredSessions[i]
		if cerr := s.cleanupSingleExpiredSession(ctx, repo, &sess); cerr != nil {
			errs = append(errs, cerr)
		}
	}
	activeIDs := make(map[string]struct{})
	for _, st := range []string{"active", "assembling"} {
		list, lerr := repo.ListUploadSessions(ctx, st, 500)
		if lerr != nil {
			errs = append(errs, fmt.Errorf("列举 %s 上传会话失败: %w", st, lerr))
			continue
		}
		for _, item := range list {
			if item.ExpiresAt != nil && item.ExpiresAt.Before(now) {
				continue
			}
			activeIDs[item.ID] = struct{}{}
		}
	}
	olderThan := now.Add(-config.DefaultMarketUploadSessionTTL)
	if removed, oerr := s3Svc.AbortOrphanedStagingParts(ctx, activeIDs, olderThan); oerr != nil {
		logger.Warn("[Market] 清理孤儿暂存分片部分失败 (已清理 %d): %v", removed, oerr)
		errs = append(errs, oerr)
	} else if removed > 0 {
		logger.Info("[Market] 已清理 S3 孤儿暂存分片 %d 个", removed)
	}
	return errors.Join(errs...)
}

func (s *MarketService) cleanupSingleExpiredSession(ctx context.Context, repo store.MarketRepository, sess *store.MarketUploadSession) error {
	if sess == nil {
		return nil
	}
	return s.withUploadLock(ctx, sess.ID, func() error {
		cur, gerr := repo.GetUploadSession(ctx, sess.ID)
		if gerr != nil {
			if errors.Is(gerr, store.ErrNotFound) {
				return nil
			}
			return gerr
		}
		if cur.Status != "active" && cur.Status != "assembling" {
			return nil
		}
		if cerr := s.cleanupSessionS3Artifacts(cur.ID, cur.TargetObjectKey, cur.Status == "assembling"); cerr != nil {
			logger.Warn("[Market] 清理过期上传会话 %s 分片失败: %v", cur.ID, cerr)
			return cerr
		}
		cur.Status, cur.ErrorText = "expired", ""
		if uerr := repo.UpsertUploadSession(ctx, cur); uerr != nil {
			return fmt.Errorf("更新过期上传会话 %s 状态失败: %w", cur.ID, uerr)
		}
		return nil
	})
}

func (s *MarketService) cleanupSessionS3Artifacts(uploadID, targetObjectKey string, deleteTarget bool) error {
	s3Svc := s.s3()
	if s3Svc == nil || !s3Svc.IsConfigured() {
		return nil
	}
	cCtx, cancel := context.WithTimeout(context.Background(), uploadCleanupTimeout)
	defer cancel()
	var errs []error
	if err := s3Svc.AbortParts(cCtx, uploadID); err != nil {
		errs = append(errs, err)
	}
	if strings.TrimSpace(targetObjectKey) != "" {
		if err := s3Svc.AbortMultipartUpload(cCtx, targetObjectKey); err != nil {
			errs = append(errs, err)
		}
		if deleteTarget {
			if err := s3Svc.DeleteObject(cCtx, targetObjectKey); err != nil && !errors.Is(err, ErrMarketObjectNotFound) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (s *MarketService) deleteObjectLogged(objectKey string) {
	s3Svc := s.s3()
	if s3Svc == nil || !s3Svc.IsConfigured() || strings.TrimSpace(objectKey) == "" {
		return
	}
	cCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s3Svc.DeleteObject(cCtx, objectKey); err != nil && !errors.Is(err, ErrMarketObjectNotFound) {
		logger.Warn("[Market] 清理暂存对象 %s 失败: %v", path.Clean(objectKey), err)
	}
}

func (s *MarketService) deleteBundleDetached(bundleID string) {
	if strings.TrimSpace(bundleID) == "" || s.repo() == nil {
		return
	}
	cCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.repo().DeleteUploadBundle(cCtx, bundleID); err != nil && !errors.Is(err, store.ErrNotFound) {
		logger.Warn("[Market] 清理占位离线包记录 %s 失败: %v", bundleID, err)
	}
}

func (s *MarketService) upsertSessionDetached(sess *store.MarketUploadSession) error {
	if sess == nil || s.repo() == nil {
		return nil
	}
	cCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return s.repo().UpsertUploadSession(cCtx, sess)
}

func (s *MarketService) withUploadLock(ctx context.Context, uploadID string, fn func() error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	releaseLocal, lerr := acquireUploadLocalLock(ctx, uploadID)
	if lerr != nil {
		return lerr
	}
	defer releaseLocal()

	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		lockKey, token := store.RedisKeyMarketUploadLock(uploadID), uuid.NewString()
		deadline := time.Now().Add(uploadLockRetryTimeout)
		acquired := false
		for {
			var err error
			acquired, err = rt.Redis.AcquireLock(ctx, lockKey, token, uploadLockTTL)
			if err != nil {
				return fmt.Errorf("获取分片上传锁失败: %w", err)
			}
			if acquired {
				break
			}
			remaining := time.Until(deadline)
			if remaining <= 0 || ctx.Err() != nil {
				break
			}
			wait := 50*time.Millisecond + time.Duration(rand.IntN(101))*time.Millisecond
			if wait > remaining {
				wait = remaining
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		if !acquired {
			return fmt.Errorf("%w: 分片上传会话 %s 正在处理中，请稍后重试", ErrMarketBusy, uploadID)
		}
		defer func() {
			c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _ = rt.Redis.ReleaseLock(c, lockKey, token)
		}()
	}
	return fn()
}

func isMarketMaintenanceLeader() bool {
	rt := GetHARuntime()
	if rt != nil && rt.HAEnabled {
		mgr := GetHALeader()
		return mgr != nil && mgr.IsLeader()
	}
	if mgr := GetHALeader(); mgr != nil {
		return mgr.IsLeader()
	}
	return true
}

// StartBackgroundMaintenance 启动后台过期分片上传清理与发布僵尸任务回收定时循环（HA 模式下仅 Leader 执行）。
func (s *MarketService) StartBackgroundMaintenance(ctx context.Context) {
	if s == nil { return }
	if ctx == nil { ctx = context.Background() }
	s.maintMu.Lock()
	if s.maintCancel != nil {
		s.maintMu.Unlock()
		return
	}
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.maintCancel, s.maintDone = cancel, done
	s.maintMu.Unlock()

	cleanupInterval := config.EffectiveMarketUploadCleanupInterval()
	reapInterval := marketReleaseTaskReapInterval
	if reapInterval <= 0 { reapInterval = time.Minute }

	go func() {
		defer close(done)
		wasLeader := false
		if isMarketMaintenanceLeader() {
			wasLeader = true
			s.runStartupMaintenance(loopCtx)
		}
		reapTicker, cleanupTicker := time.NewTicker(reapInterval), time.NewTicker(cleanupInterval)
		defer reapTicker.Stop()
		defer cleanupTicker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-reapTicker.C:
				if !isMarketMaintenanceLeader() {
					wasLeader = false
					continue
				}
				if !wasLeader {
					wasLeader = true
					s.runStartupMaintenance(loopCtx)
					continue
				}
				_, _ = s.RunReleaseTaskReapOnce(loopCtx)
				_, _ = s.RunUploadBundleReapOnce(loopCtx)
			case <-cleanupTicker.C:
				if !isMarketMaintenanceLeader() {
					wasLeader = false
					continue
				}
				wasLeader = true
				cCtx, cCancel := context.WithTimeout(loopCtx, uploadCleanupTimeout)
				if err := s.CleanupExpiredUploads(cCtx); err != nil {
					logger.Warn("[Market] 定时清理过期上传会话失败: %v", err)
				}
				cCancel()
			}
		}
	}()
}

// StopBackgroundMaintenance 停止后台维护协程并等待退出。
func (s *MarketService) StopBackgroundMaintenance() {
	if s == nil { return }
	s.maintMu.Lock()
	cancel, done := s.maintCancel, s.maintDone
	s.maintCancel, s.maintDone = nil, nil
	s.maintMu.Unlock()
	if cancel != nil { cancel() }
	if done != nil { <-done }
}

func (s *MarketService) runStartupMaintenance(ctx context.Context) {
	cCtx, cCancel := context.WithTimeout(ctx, 20*time.Second)
	if err := s.CleanupExpiredUploads(cCtx); err != nil {
		logger.Warn("[Market] 启动清理过期上传会话失败: %v", err)
	}
	cCancel()
	_, _ = s.RunReleaseTaskReapOnce(ctx)
	_, _ = s.RunUploadBundleReapOnce(ctx)
}
