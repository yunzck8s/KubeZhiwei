package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/minio/minio-go/v7"
	"github.com/wonderivan/logger"
)

const (
	// MarketStagingPrefix 应用市场分片上传暂存前缀（严禁配置生命周期过期规则）
	MarketStagingPrefix = "staging"

	// minS3ComposePartSize S3 ComposeObject 要求除最后一个分片外，每个分片大小至少 5 MiB
	minS3ComposePartSize int64 = 5 * 1024 * 1024
	maxS3ComposeParts          = 10000
)

var (
	// ErrMarketS3NotConfigured 应用市场对象存储尚未就绪或未配置 S3 客户端
	ErrMarketS3NotConfigured = errors.New("应用市场对象存储 (S3) 未配置")
	// ErrMarketObjectNotFound 应用市场对象不存在
	ErrMarketObjectNotFound = errors.New("应用市场对象不存在")
)

func extractDefaultNamespaceFromHints(hints map[string]interface{}) string {
	if hints == nil {
		return ""
	}
	if ns, ok := hints["namespace"].(string); ok && strings.TrimSpace(ns) != "" {
		return strings.TrimSpace(ns)
	}
	if list, ok := hints["deploymentNames"].([]interface{}); ok && len(list) > 0 {
		if m, ok := list[0].(map[string]interface{}); ok {
			if ns, ok := m["namespace"].(string); ok {
				return strings.TrimSpace(ns)
			}
		}
	}
	return ""
}

// MarketS3Client 抽象应用市场专用对象存储桶所需的最小 S3 操作集，便于复用 *minio.Client 与单测打桩。
type MarketS3Client interface {
	BucketExists(ctx context.Context, bucketName string) (bool, error)
	MakeBucket(ctx context.Context, bucketName string, opts minio.MakeBucketOptions) error
	PutObject(ctx context.Context, bucketName, objectName string, reader io.Reader, objectSize int64, opts minio.PutObjectOptions) (minio.UploadInfo, error)
	StatObject(ctx context.Context, bucketName, objectName string) (minio.ObjectInfo, error)
	GetObjectStream(ctx context.Context, bucketName, objectName string, opts minio.GetObjectOptions) (io.ReadSeekCloser, minio.ObjectInfo, error)
	RemoveObject(ctx context.Context, bucketName, objectName string, opts minio.RemoveObjectOptions) error
	ListObjects(ctx context.Context, bucketName string, opts minio.ListObjectsOptions) <-chan minio.ObjectInfo
	ComposeObject(ctx context.Context, dst minio.CopyDestOptions, srcs ...minio.CopySrcOptions) (minio.UploadInfo, error)
}

// MarketS3MultipartCleaner 可选接口：支持列举与中止底层 S3 未完成的分片上传（MultipartUpload）。
type MarketS3MultipartCleaner interface {
	ListIncompleteUploads(ctx context.Context, bucketName, prefix string, recursive bool) <-chan minio.ObjectMultipartInfo
	RemoveIncompleteUpload(ctx context.Context, bucketName, objectName string) error
}

type minioMarketS3Adapter struct {
	client *minio.Client
}

func (a *minioMarketS3Adapter) ListIncompleteUploads(ctx context.Context, bucketName, prefix string, recursive bool) <-chan minio.ObjectMultipartInfo {
	return a.client.ListIncompleteUploads(ctx, bucketName, prefix, recursive)
}

func (a *minioMarketS3Adapter) RemoveIncompleteUpload(ctx context.Context, bucketName, objectName string) error {
	return a.client.RemoveIncompleteUpload(ctx, bucketName, objectName)
}

func (a *minioMarketS3Adapter) BucketExists(ctx context.Context, bucketName string) (bool, error) {
	return a.client.BucketExists(ctx, bucketName)
}

func (a *minioMarketS3Adapter) MakeBucket(ctx context.Context, bucketName string, opts minio.MakeBucketOptions) error {
	return a.client.MakeBucket(ctx, bucketName, opts)
}

func (a *minioMarketS3Adapter) PutObject(ctx context.Context, bucketName, objectName string, reader io.Reader, objectSize int64, opts minio.PutObjectOptions) (minio.UploadInfo, error) {
	return a.client.PutObject(ctx, bucketName, objectName, reader, objectSize, opts)
}

func (a *minioMarketS3Adapter) StatObject(ctx context.Context, bucketName, objectName string) (minio.ObjectInfo, error) {
	info, err := a.client.StatObject(ctx, bucketName, objectName, minio.StatObjectOptions{})
	if err != nil {
		resp := minio.ToErrorResponse(err)
		if resp.Code == "NoSuchKey" || resp.Code == "NotFound" || resp.StatusCode == 404 {
			return minio.ObjectInfo{}, ErrMarketObjectNotFound
		}
		return minio.ObjectInfo{}, err
	}
	return info, nil
}

func (a *minioMarketS3Adapter) GetObjectStream(ctx context.Context, bucketName, objectName string, opts minio.GetObjectOptions) (io.ReadSeekCloser, minio.ObjectInfo, error) {
	obj, err := a.client.GetObject(ctx, bucketName, objectName, opts)
	if err != nil {
		return nil, minio.ObjectInfo{}, err
	}
	info, err := obj.Stat()
	if err != nil {
		_ = obj.Close()
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return nil, minio.ObjectInfo{}, ErrMarketObjectNotFound
		}
		return nil, minio.ObjectInfo{}, err
	}
	return obj, info, nil
}

func (a *minioMarketS3Adapter) RemoveObject(ctx context.Context, bucketName, objectName string, opts minio.RemoveObjectOptions) error {
	return a.client.RemoveObject(ctx, bucketName, objectName, opts)
}

func (a *minioMarketS3Adapter) ListObjects(ctx context.Context, bucketName string, opts minio.ListObjectsOptions) <-chan minio.ObjectInfo {
	return a.client.ListObjects(ctx, bucketName, opts)
}

func (a *minioMarketS3Adapter) ComposeObject(ctx context.Context, dst minio.CopyDestOptions, srcs ...minio.CopySrcOptions) (minio.UploadInfo, error) {
	return a.client.ComposeObject(ctx, dst, srcs...)
}

// MarketS3Service 管理专用 kubea-app-market 桶（共享 MinIO.RawClient()，懒建桶，绝不挂载生命周期过期规则）。
type MarketS3Service struct {
	client        MarketS3Client
	bucketName    string
	ensureMu      sync.Mutex
	bucketEnsured bool
}

var (
	marketS3Mu      sync.Mutex
	marketS3Default *MarketS3Service
	marketS3RawPtr  *minio.Client
)

// NewMarketS3Service 基于 *minio.Client 构造应用市场对象存储服务（默认桶名取 config.EffectiveMarketS3Bucket()）。
func NewMarketS3Service(raw *minio.Client, bucketName string) *MarketS3Service {
	var adapter MarketS3Client
	if raw != nil {
		adapter = &minioMarketS3Adapter{client: raw}
	}
	return NewMarketS3ServiceWithClient(adapter, bucketName)
}

// NewMarketS3ServiceWithClient 使用自定义 MarketS3Client 构造应用市场对象存储服务（供测试注入）。
func NewMarketS3ServiceWithClient(client MarketS3Client, bucketName string) *MarketS3Service {
	b := strings.TrimSpace(bucketName)
	if b == "" {
		b = config.EffectiveMarketS3Bucket()
	}
	return &MarketS3Service{
		client:     client,
		bucketName: b,
	}
}

// GetMarketS3Service 返回全局应用市场 S3 桶管理器，自动复用 MinIO.RawClient() 并在底层客户端或桶名变化时平滑重建。
func GetMarketS3Service() *MarketS3Service {
	var raw *minio.Client
	if MinIO != nil && MinIO.IsConfigured() {
		raw = MinIO.RawClient()
	}
	bucket := config.EffectiveMarketS3Bucket()

	marketS3Mu.Lock()
	defer marketS3Mu.Unlock()
	if marketS3Default != nil && marketS3RawPtr == raw && marketS3Default.bucketName == bucket {
		return marketS3Default
	}
	marketS3RawPtr = raw
	marketS3Default = NewMarketS3Service(raw, bucket)
	return marketS3Default
}

// BucketName 返回应用市场专用桶名（不与 heap-dumps 混用）。
func (s *MarketS3Service) BucketName() string {
	if s == nil {
		return ""
	}
	return s.bucketName
}

// IsConfigured 判断底层 S3 客户端与桶名是否均已就绪。
func (s *MarketS3Service) IsConfigured() bool {
	return s != nil && s.client != nil && strings.TrimSpace(s.bucketName) != ""
}

// EnsureBucket 懒确认应用市场专用桶存在；绝不写入任何生命周期过期规则。
func (s *MarketS3Service) EnsureBucket(ctx context.Context) error {
	if !s.IsConfigured() {
		return ErrMarketS3NotConfigured
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
	}

	s.ensureMu.Lock()
	defer s.ensureMu.Unlock()
	if s.bucketEnsured {
		return nil
	}

	exists, err := s.client.BucketExists(ctx, s.bucketName)
	if err != nil {
		return fmt.Errorf("检查应用市场存储桶 %s 失败: %w", s.bucketName, err)
	}
	if !exists {
		if err := s.client.MakeBucket(ctx, s.bucketName, minio.MakeBucketOptions{}); err != nil {
			resp := minio.ToErrorResponse(err)
			if resp.Code != "BucketAlreadyOwnedByYou" && resp.Code != "BucketAlreadyExists" {
				return fmt.Errorf("创建应用市场存储桶 %s 失败: %w", s.bucketName, err)
			}
		} else {
			logger.Info("[MarketS3] 已创建应用市场专用存储桶: %s", s.bucketName)
		}
	}
	s.bucketEnsured = true
	return nil
}

func cleanMarketObjectKey(raw string) (string, error) {
	if strings.ContainsAny(raw, "\x00\r\n") {
		return "", fmt.Errorf("非法的 object key: %q", raw)
	}
	norm := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	norm = strings.TrimPrefix(norm, "/")
	if norm == "" || (len(norm) >= 2 && norm[1] == ':') {
		return "", fmt.Errorf("非法的 object key: %q", raw)
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("非法的 object key: %q", raw)
		}
	}
	cleaned := path.Clean(norm)
	if cleaned != norm {
		return "", fmt.Errorf("非法的 object key: %q", raw)
	}
	return cleaned, nil
}

func cleanSingleKeySegment(raw, field string) (string, error) {
	if strings.ContainsAny(raw, "\x00\r\n/\\") {
		return "", fmt.Errorf("非法的 %s: %q", field, raw)
	}
	s := strings.TrimSpace(raw)
	if s == "" || s == "." || s == ".." {
		return "", fmt.Errorf("非法的 %s: %q", field, raw)
	}
	return s, nil
}

// SanitizeMarketFileName 在 Linux/Windows 混合路径下安全归一化上传文件名（先将 \ 替换为 / 再取 path.Base 并校验穿越段）。
func SanitizeMarketFileName(raw string) (string, error) {
	if strings.ContainsAny(raw, "\x00\r\n") {
		return "", fmt.Errorf("非法的文件名: %q", raw)
	}
	norm := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if norm == "" || strings.HasSuffix(norm, "/") || strings.Contains(norm, ":") {
		return "", fmt.Errorf("非法的文件名: %q", raw)
	}
	for _, seg := range strings.Split(strings.TrimPrefix(norm, "/"), "/") {
		if seg == ".." || seg == "." || seg == "" {
			return "", fmt.Errorf("非法的文件名路径段: %q", raw)
		}
	}
	base := path.Base(norm)
	if base == "" || base == "." || base == ".." || base == "/" {
		return "", fmt.Errorf("非法的文件名: %q", raw)
	}
	return base, nil
}

// BuildChartObjectKey 安全构建 Chart 归档对象键（charts/<appID>/<version>/<name>-<version>.tgz），防御路径穿越与非法名称。
func BuildChartObjectKey(appID, chartName, chartVersion string) (string, error) {
	return BuildChartVariantObjectKey(appID, chartName, chartVersion, "")
}

// BuildChartVariantObjectKey 构建支持多变体的 Chart 归档对象键（default 保持兼容格式，其余变体追加 -<variant>.tgz）。
func BuildChartVariantObjectKey(appID, chartName, chartVersion, variant string) (string, error) {
	aid, err := cleanSingleKeySegment(appID, "app_id")
	if err != nil {
		return "", err
	}
	cname, err := cleanSingleKeySegment(chartName, "chart_name")
	if err != nil {
		return "", err
	}
	cver, err := cleanSingleKeySegment(chartVersion, "chart_version")
	if err != nil {
		return "", err
	}
	rawName := fmt.Sprintf("%s-%s.tgz", cname, cver)
	if v := strings.TrimSpace(variant); v != "" && v != "default" {
		vseg, verr := cleanSingleKeySegment(v, "variant")
		if verr != nil {
			return "", verr
		}
		rawName = fmt.Sprintf("%s-%s-%s.tgz", cname, cver, vseg)
	}
	fname, err := SanitizeMarketFileName(rawName)
	if err != nil || !strings.HasSuffix(strings.ToLower(fname), ".tgz") {
		return "", fmt.Errorf("非法的 Chart 文件名: %q", chartName)
	}
	return cleanMarketObjectKey(fmt.Sprintf("charts/%s/%s/%s", aid, cver, fname))
}

// BuildHooksObjectKey 安全构建前置初始化 Hook 归档对象键（hooks/<appID>/<version>/<variant>-hooks.tar.gz）。
func BuildHooksObjectKey(appID, chartVersion, variant string) (string, error) {
	aid, err := cleanSingleKeySegment(appID, "app_id")
	if err != nil {
		return "", err
	}
	cver, err := cleanSingleKeySegment(chartVersion, "chart_version")
	if err != nil {
		return "", err
	}
	vseg, err := cleanSingleKeySegment(firstNonEmpty(strings.TrimSpace(variant), "default"), "variant")
	if err != nil {
		return "", err
	}
	fname, err := SanitizeMarketFileName(fmt.Sprintf("%s-hooks.tar.gz", vseg))
	if err != nil {
		return "", err
	}
	return cleanMarketObjectKey(fmt.Sprintf("hooks/%s/%s/%s", aid, cver, fname))
}

// BuildBundleObjectKey 安全构建离线包对象键（bundles/<bundleID>/<sanitizedFileName>）。
func BuildBundleObjectKey(bundleID, fileName string) (string, error) {
	bid, err := cleanSingleKeySegment(bundleID, "bundle_id")
	if err != nil {
		return "", err
	}
	fname, err := SanitizeMarketFileName(fileName)
	if err != nil {
		return "", err
	}
	lower := strings.ToLower(fname)
	if !strings.HasSuffix(lower, ".tar.gz") && !strings.HasSuffix(lower, ".tgz") && !strings.HasSuffix(lower, ".tar") &&
		!strings.HasSuffix(lower, ".tar.xz") && !strings.HasSuffix(lower, ".txz") {
		return "", fmt.Errorf("非法的离线包文件名后缀: %q", fileName)
	}
	return cleanMarketObjectKey(fmt.Sprintf("bundles/%s/%s", bid, fname))
}

// BuildImageArchiveObjectKey 构建按内容摘要去重的镜像归档对象键（images/<appID>/archives/<sha16>.tar）。
func BuildImageArchiveObjectKey(appID, sha256Hex string) (string, error) {
	aid, err := cleanSingleKeySegment(appID, "app_id")
	if err != nil {
		return "", err
	}
	cleanHex := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(sha256Hex)), "sha256:")
	if len(cleanHex) < 16 {
		return "", fmt.Errorf("非法的镜像归档 SHA-256: %q", sha256Hex)
	}
	decoded, derr := hex.DecodeString(cleanHex)
	if derr != nil || len(decoded) < 8 {
		return "", fmt.Errorf("非法的镜像归档 SHA-256: %q", sha256Hex)
	}
	sha16, err := cleanSingleKeySegment(cleanHex[:16], "sha256")
	if err != nil {
		return "", err
	}
	return cleanMarketObjectKey(fmt.Sprintf("images/%s/archives/%s.tar", aid, sha16))
}

// BuildStackAssetsObjectKey 构建多组件 Stack 资产归档对象键（stacks/<appID>/<version>/stack-assets.tar.gz）。
func BuildStackAssetsObjectKey(appID, version string) (string, error) {
	aid, err := cleanSingleKeySegment(appID, "app_id")
	if err != nil {
		return "", err
	}
	ver, err := cleanSingleKeySegment(version, "version")
	if err != nil {
		return "", err
	}
	return cleanMarketObjectKey(fmt.Sprintf("stacks/%s/%s/stack-assets.tar.gz", aid, ver))
}

func cleanUploadID(uploadID string) (string, error) {
	return cleanSingleKeySegment(uploadID, "uploadID")
}

func sanitizeMarketContentType(ct string) string {
	if strings.ContainsAny(ct, "\x00\r\n") {
		return "application/octet-stream"
	}
	if s := strings.TrimSpace(ct); s != "" {
		return s
	}
	return "application/octet-stream"
}

// StagingPrefix 返回指定分片上传会话在 S3 中的暂存前缀。
func (s *MarketS3Service) StagingPrefix(uploadID string) string {
	id := strings.TrimSpace(uploadID)
	return fmt.Sprintf("%s/%s/", MarketStagingPrefix, id)
}

// PartObjectKey 生成指定 uploadID 与分片序号（从 1 开始）对应的暂存对象键。
func (s *MarketS3Service) PartObjectKey(uploadID string, partNumber int) string {
	return fmt.Sprintf("%s/%s/part-%06d", MarketStagingPrefix, strings.TrimSpace(uploadID), partNumber)
}

// PutObjectStream 流式上传对象到应用市场专用桶（懒建桶，支持未知大小 size = -1）。
func (s *MarketS3Service) PutObjectStream(ctx context.Context, objectKey string, reader io.Reader, size int64, contentType string) (minio.UploadInfo, error) {
	if reader == nil {
		return minio.UploadInfo{}, errors.New("上传数据流不能为空")
	}
	if size < -1 {
		return minio.UploadInfo{}, fmt.Errorf("非法的对象大小: %d", size)
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
	}
	key, err := cleanMarketObjectKey(objectKey)
	if err != nil {
		return minio.UploadInfo{}, err
	}
	if err := s.EnsureBucket(ctx); err != nil {
		return minio.UploadInfo{}, err
	}
	info, err := s.client.PutObject(ctx, s.bucketName, key, reader, size, minio.PutObjectOptions{
		ContentType: sanitizeMarketContentType(contentType),
	})
	if err != nil {
		return minio.UploadInfo{}, fmt.Errorf("上传对象 %s 失败: %w", key, err)
	}
	return info, nil
}

// PutObjectStreamWithSHA256 在流式上传同时计算 SHA-256 摘要，避免整包读入内存。
func (s *MarketS3Service) PutObjectStreamWithSHA256(ctx context.Context, objectKey string, reader io.Reader, size int64, contentType string) (minio.UploadInfo, string, error) {
	if reader == nil {
		return minio.UploadInfo{}, "", errors.New("上传数据流不能为空")
	}
	h := sha256.New()
	info, err := s.PutObjectStream(ctx, objectKey, io.TeeReader(reader, h), size, contentType)
	if err != nil {
		return minio.UploadInfo{}, "", err
	}
	return info, hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyObjectSHA256 流式校验对象存储中对象的大小与 SHA-256 摘要（零整文件内存缓冲）。
func (s *MarketS3Service) VerifyObjectSHA256(ctx context.Context, objectKey, expectedSHA256 string) (int64, string, error) {
	rc, _, err := s.GetObject(ctx, objectKey)
	if err != nil {
		return 0, "", err
	}
	defer rc.Close()
	h := sha256.New()
	buf := make([]byte, 64*1024)
	written, err := io.CopyBuffer(h, rc, buf)
	if err != nil {
		return written, "", fmt.Errorf("流式校验对象 %s 失败: %w", objectKey, err)
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if want := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(expectedSHA256)), "sha256:"); want != "" && want != actual {
		return written, actual, fmt.Errorf("对象 %s SHA-256 校验失败: 期望 %s, 实际 %s", objectKey, want, actual)
	}
	return written, actual, nil
}

// GetObject 从应用市场专用桶流式读取对象及其元信息。
func (s *MarketS3Service) GetObject(ctx context.Context, objectKey string) (io.ReadSeekCloser, minio.ObjectInfo, error) {
	if !s.IsConfigured() {
		return nil, minio.ObjectInfo{}, ErrMarketS3NotConfigured
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
	}
	key, err := cleanMarketObjectKey(objectKey)
	if err != nil {
		return nil, minio.ObjectInfo{}, err
	}
	return s.client.GetObjectStream(ctx, s.bucketName, key, minio.GetObjectOptions{})
}

// DeleteObject 从应用市场专用桶删除指定对象。
func (s *MarketS3Service) DeleteObject(ctx context.Context, objectKey string) error {
	if !s.IsConfigured() {
		return ErrMarketS3NotConfigured
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
	}
	key, err := cleanMarketObjectKey(objectKey)
	if err != nil {
		return err
	}
	if err := s.client.RemoveObject(ctx, s.bucketName, key, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("删除对象 %s 失败: %w", key, err)
	}
	return nil
}

// ObjectExists 检查指定对象键是否已存在于应用市场专用桶中。
func (s *MarketS3Service) ObjectExists(ctx context.Context, objectKey string) (bool, error) {
	if !s.IsConfigured() {
		return false, ErrMarketS3NotConfigured
	}
	key, err := cleanMarketObjectKey(objectKey)
	if err != nil {
		return false, err
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
	}
	_, err = s.client.StatObject(ctx, s.bucketName, key)
	if err != nil {
		resp := minio.ToErrorResponse(err)
		if errors.Is(err, ErrMarketObjectNotFound) || resp.Code == "NoSuchKey" || resp.Code == "NotFound" || resp.StatusCode == 404 {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func cleanMarketObjectPrefix(raw string) (string, error) {
	if strings.ContainsAny(raw, "\x00\r\n") {
		return "", fmt.Errorf("非法的 object prefix: %q", raw)
	}
	norm := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	norm = strings.TrimPrefix(norm, "/")
	if norm == "" {
		return "", nil
	}
	if len(norm) >= 2 && norm[1] == ':' {
		return "", fmt.Errorf("非法的 object prefix: %q", raw)
	}
	hasTrailingSlash := strings.HasSuffix(norm, "/")
	trimmed := strings.TrimSuffix(norm, "/")
	if trimmed == "" {
		return "", fmt.Errorf("非法的 object prefix: %q", raw)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("非法的 object prefix: %q", raw)
		}
	}
	if hasTrailingSlash {
		return trimmed + "/", nil
	}
	return trimmed, nil
}

// ListObjectsInfo 递归列举指定前缀下的应用市场对象元数据切片（桶未初始化时返回空切片）。
func (s *MarketS3Service) ListObjectsInfo(ctx context.Context, prefix string) ([]minio.ObjectInfo, error) {
	if !s.IsConfigured() {
		return []minio.ObjectInfo{}, ErrMarketS3NotConfigured
	}
	normPrefix, err := cleanMarketObjectPrefix(prefix)
	if err != nil {
		return []minio.ObjectInfo{}, err
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
	}
	out := make([]minio.ObjectInfo, 0)
	for obj := range s.client.ListObjects(ctx, s.bucketName, minio.ListObjectsOptions{
		Prefix:    normPrefix,
		Recursive: true,
	}) {
		if obj.Err != nil {
			if minio.ToErrorResponse(obj.Err).Code == "NoSuchBucket" {
				return []minio.ObjectInfo{}, nil
			}
			return nil, fmt.Errorf("列举对象 %s 失败: %w", normPrefix, obj.Err)
		}
		out = append(out, obj)
	}
	return out, nil
}

// UploadPart 上传单个分片至暂存前缀 staging/<uploadID>/part-<NNNNNN>。
func (s *MarketS3Service) UploadPart(ctx context.Context, uploadID string, partNumber int, reader io.Reader, size int64) (MarketUploadPartInfo, error) {
	id, err := cleanUploadID(uploadID)
	if err != nil {
		return MarketUploadPartInfo{}, err
	}
	if partNumber < 1 {
		return MarketUploadPartInfo{}, fmt.Errorf("分片序号必须 >= 1，收到 %d", partNumber)
	}
	partKey := s.PartObjectKey(id, partNumber)
	info, err := s.PutObjectStream(ctx, partKey, reader, size, "application/octet-stream")
	if err != nil {
		return MarketUploadPartInfo{}, err
	}
	return MarketUploadPartInfo{
		PartNumber: partNumber,
		ETag:       info.ETag,
		Size:       info.Size,
		ObjectKey:  partKey,
	}, nil
}

// AssembleParts 将暂存前缀下已上传分片按序号组装为目标对象，并在组装完成后清理暂存分片。
// 当非末尾分片均 >= 5 MiB 且分片数 <= 10000 时优先走 S3 ComposeObject 服务端零拷贝合并；
// 若存在 < 5 MiB 分片或服务端返回 EntityTooSmall，自动回退流式拼接上传。
func (s *MarketS3Service) AssembleParts(ctx context.Context, uploadID string, parts []MarketUploadPartInfo, targetObjectKey, contentType string) (minio.UploadInfo, error) {
	if !s.IsConfigured() {
		return minio.UploadInfo{}, ErrMarketS3NotConfigured
	}
	id, err := cleanUploadID(uploadID)
	if err != nil {
		return minio.UploadInfo{}, err
	}
	targetKey, err := cleanMarketObjectKey(targetObjectKey)
	if err != nil {
		return minio.UploadInfo{}, err
	}
	if len(parts) == 0 {
		return minio.UploadInfo{}, errors.New("分片列表不能为空")
	}

	sorted, totalSize, err := normalizeAndValidateParts(s.StagingPrefix(id), id, parts)
	if err != nil {
		return minio.UploadInfo{}, err
	}
	if err := s.EnsureBucket(ctx); err != nil {
		return minio.UploadInfo{}, err
	}
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}

	var info minio.UploadInfo
	if canServerSideCompose(sorted) {
		info, err = s.composeServerSide(ctx, sorted, targetKey, contentType)
		if err != nil && isComposeEntityTooSmall(err) {
			info, err = s.composeStreaming(ctx, sorted, totalSize, targetKey, contentType)
		}
	} else {
		info, err = s.composeStreaming(ctx, sorted, totalSize, targetKey, contentType)
	}
	if err != nil {
		return minio.UploadInfo{}, err
	}

	// 组装成功后清理 staging 分片（使用独立有界超时防止父 ctx 临界取消残留垃圾）
	cleanCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if cleanErr := s.AbortParts(cleanCtx, id); cleanErr != nil {
		logger.Warn("[MarketS3] 清理分片暂存目录 %s 失败: %v", s.StagingPrefix(id), cleanErr)
	}
	return info, nil
}

func normalizeAndValidateParts(prefix, uploadID string, parts []MarketUploadPartInfo) ([]MarketUploadPartInfo, int64, error) {
	sorted := make([]MarketUploadPartInfo, len(parts))
	copy(sorted, parts)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].PartNumber < sorted[j].PartNumber
	})

	seen := make(map[int]struct{}, len(sorted))
	var totalSize int64
	allSizesKnown := true
	for i := range sorted {
		p := &sorted[i]
		if p.PartNumber < 1 {
			return nil, -1, fmt.Errorf("分片序号必须 >= 1，收到 %d", p.PartNumber)
		}
		if _, dup := seen[p.PartNumber]; dup {
			return nil, -1, fmt.Errorf("存在重复的分片序号: %d", p.PartNumber)
		}
		seen[p.PartNumber] = struct{}{}

		if strings.TrimSpace(p.ObjectKey) == "" {
			p.ObjectKey = fmt.Sprintf("%spart-%06d", prefix, p.PartNumber)
		}
		key, err := cleanMarketObjectKey(p.ObjectKey)
		if err != nil {
			return nil, -1, err
		}
		if !strings.HasPrefix(key, prefix) {
			return nil, -1, fmt.Errorf("分片 %d 对象键 %q 不在会话 %s 暂存前缀下", p.PartNumber, key, uploadID)
		}
		p.ObjectKey = key
		if p.Size < 0 {
			return nil, -1, fmt.Errorf("分片 %d 大小不能为负数: %d", p.PartNumber, p.Size)
		}
		if p.Size > 0 {
			totalSize += p.Size
		} else {
			allSizesKnown = false
		}
	}
	if !allSizesKnown {
		totalSize = -1
	}
	return sorted, totalSize, nil
}

func canServerSideCompose(sorted []MarketUploadPartInfo) bool {
	if len(sorted) == 0 || len(sorted) > maxS3ComposeParts {
		return false
	}
	for i := 0; i < len(sorted)-1; i++ {
		if sorted[i].Size < minS3ComposePartSize {
			return false
		}
	}
	return true
}

func isComposeEntityTooSmall(err error) bool {
	if err == nil {
		return false
	}
	resp := minio.ToErrorResponse(err)
	return resp.Code == "EntityTooSmall" || strings.Contains(err.Error(), "EntityTooSmall")
}

func (s *MarketS3Service) composeServerSide(ctx context.Context, sorted []MarketUploadPartInfo, targetKey, contentType string) (minio.UploadInfo, error) {
	srcs := make([]minio.CopySrcOptions, 0, len(sorted))
	for _, p := range sorted {
		srcs = append(srcs, minio.CopySrcOptions{
			Bucket: s.bucketName,
			Object: p.ObjectKey,
		})
	}
	dst := minio.CopyDestOptions{
		Bucket:       s.bucketName,
		Object:       targetKey,
		UserMetadata: map[string]string{"Content-Type": contentType},
	}
	info, err := s.client.ComposeObject(ctx, dst, srcs...)
	if err != nil {
		return minio.UploadInfo{}, fmt.Errorf("S3 ComposeObject 合并 %s 失败: %w", targetKey, err)
	}
	return info, nil
}

func (s *MarketS3Service) composeStreaming(ctx context.Context, sorted []MarketUploadPartInfo, totalSize int64, targetKey, contentType string) (minio.UploadInfo, error) {
	pr, pw := io.Pipe()
	copyDone := make(chan struct{})
	go func() {
		defer close(copyDone)
		var copyErr error
		defer func() {
			_ = pw.CloseWithError(copyErr)
		}()
		buf := make([]byte, 64*1024)
		for _, p := range sorted {
			rc, _, err := s.client.GetObjectStream(ctx, s.bucketName, p.ObjectKey, minio.GetObjectOptions{})
			if err != nil {
				copyErr = fmt.Errorf("读取分片 %s 失败: %w", p.ObjectKey, err)
				return
			}
			_, err = io.CopyBuffer(pw, rc, buf)
			_ = rc.Close()
			if err != nil {
				copyErr = fmt.Errorf("拼接分片 %s 失败: %w", p.ObjectKey, err)
				return
			}
		}
	}()

	info, err := s.client.PutObject(ctx, s.bucketName, targetKey, pr, totalSize, minio.PutObjectOptions{
		ContentType: sanitizeMarketContentType(contentType),
	})
	if err != nil {
		_ = pr.CloseWithError(err)
		<-copyDone
		return minio.UploadInfo{}, fmt.Errorf("流式组装对象 %s 失败: %w", targetKey, err)
	}
	<-copyDone
	return info, nil
}

// AbortMultipartUpload 中止指定对象键在 S3 中未完成的分片上传并显式传播错误。
func (s *MarketS3Service) AbortMultipartUpload(ctx context.Context, objectKey string) error {
	if !s.IsConfigured() {
		return ErrMarketS3NotConfigured
	}
	key, err := cleanMarketObjectKey(objectKey)
	if err != nil {
		return err
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
	}
	cleaner, ok := s.client.(MarketS3MultipartCleaner)
	if !ok {
		return nil
	}
	if err := cleaner.RemoveIncompleteUpload(ctx, s.bucketName, key); err != nil {
		return fmt.Errorf("中止 S3 分片上传 %s 失败: %w", key, err)
	}
	return nil
}

// AbortParts 清理指定分片上传会话在 staging/<uploadID>/ 下的所有暂存分片及未完成 MultipartUpload，并通过 errors.Join 显式传播单项错误。
func (s *MarketS3Service) AbortParts(ctx context.Context, uploadID string) error {
	if !s.IsConfigured() {
		return ErrMarketS3NotConfigured
	}
	id, err := cleanUploadID(uploadID)
	if err != nil {
		return err
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
	}

	prefix := s.StagingPrefix(id)
	var errs []error
	for obj := range s.client.ListObjects(ctx, s.bucketName, minio.ListObjectsOptions{
		Prefix:    prefix,
		Recursive: true,
	}) {
		if obj.Err != nil {
			errs = append(errs, fmt.Errorf("列举暂存分片 %s: %w", prefix, obj.Err))
			break
		}
		if err := s.client.RemoveObject(ctx, s.bucketName, obj.Key, minio.RemoveObjectOptions{}); err != nil {
			errs = append(errs, fmt.Errorf("删除暂存分片 %s: %w", obj.Key, err))
		}
	}
	if cleaner, ok := s.client.(MarketS3MultipartCleaner); ok {
		for up := range cleaner.ListIncompleteUploads(ctx, s.bucketName, prefix, true) {
			if up.Err != nil {
				errs = append(errs, fmt.Errorf("列举未完成 MultipartUpload %s: %w", prefix, up.Err))
				break
			}
			if err := cleaner.RemoveIncompleteUpload(ctx, s.bucketName, up.Key); err != nil {
				errs = append(errs, fmt.Errorf("中止未完成 MultipartUpload %s: %w", up.Key, err))
			}
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

// AbortOrphanedStagingParts 清理 S3 中无活跃会话认领且超过 olderThan 的孤儿暂存分片与未完成 MultipartUpload，显式聚合全部删除错误。
func (s *MarketS3Service) AbortOrphanedStagingParts(ctx context.Context, activeUploadIDs map[string]struct{}, olderThan time.Time) (int, error) {
	if !s.IsConfigured() {
		return 0, ErrMarketS3NotConfigured
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
	}
	rootPrefix := MarketStagingPrefix + "/"
	var errs []error
	removed := 0
	for obj := range s.client.ListObjects(ctx, s.bucketName, minio.ListObjectsOptions{Prefix: rootPrefix, Recursive: true}) {
		if obj.Err != nil {
			errs = append(errs, fmt.Errorf("列举暂存目录 %s: %w", rootPrefix, obj.Err))
			break
		}
		if uploadIDFromStagingKey(obj.Key, activeUploadIDs) {
			continue
		}
		if !olderThan.IsZero() && !obj.LastModified.IsZero() && !obj.LastModified.Before(olderThan) {
			continue
		}
		if err := s.client.RemoveObject(ctx, s.bucketName, obj.Key, minio.RemoveObjectOptions{}); err != nil {
			errs = append(errs, fmt.Errorf("删除孤儿暂存对象 %s: %w", obj.Key, err))
		} else {
			removed++
		}
	}
	if cleaner, ok := s.client.(MarketS3MultipartCleaner); ok {
		for up := range cleaner.ListIncompleteUploads(ctx, s.bucketName, "", true) {
			if up.Err != nil {
				errs = append(errs, fmt.Errorf("列举孤儿 MultipartUpload: %w", up.Err))
				break
			}
			if strings.HasPrefix(up.Key, rootPrefix) && uploadIDFromStagingKey(up.Key, activeUploadIDs) {
				continue
			}
			if !olderThan.IsZero() && !up.Initiated.IsZero() && !up.Initiated.Before(olderThan) {
				continue
			}
			if err := cleaner.RemoveIncompleteUpload(ctx, s.bucketName, up.Key); err != nil {
				errs = append(errs, fmt.Errorf("中止孤儿 MultipartUpload %s: %w", up.Key, err))
			} else {
				removed++
			}
		}
	}
	if len(errs) > 0 {
		return removed, errors.Join(errs...)
	}
	return removed, nil
}

func uploadIDFromStagingKey(key string, active map[string]struct{}) bool {
	if len(active) == 0 {
		return false
	}
	rest := strings.TrimPrefix(key, MarketStagingPrefix+"/")
	idx := strings.Index(rest, "/")
	if idx <= 0 {
		return false
	}
	_, ok := active[rest[:idx]]
	return ok
}

// SplitImageRef 将完整镜像引用拆分为 registryRepo、imageName 与 imageTag。
func SplitImageRef(ref string) (registryRepo, imageName, imageTag string) {
	s := strings.TrimSpace(ref)
	if atIdx := strings.Index(s, "@"); atIdx > 0 {
		s = s[:atIdx]
	}
	lastSlash, lastColon := strings.LastIndex(s, "/"), strings.LastIndex(s, ":")
	if lastColon > lastSlash {
		registryRepo, imageTag = s[:lastColon], s[lastColon+1:]
	} else {
		registryRepo, imageTag = s, "latest"
	}
	if imageTag == "" {
		imageTag = "latest"
	}
	imageName = registryRepo
	if idx := strings.Index(registryRepo, "/"); idx > 0 {
		if first := registryRepo[:idx]; strings.ContainsAny(first, ".:") || first == "localhost" {
			imageName = registryRepo[idx+1:]
		}
	}
	return registryRepo, imageName, imageTag
}

func imageArtifactNameTag(ex store.MarketImageArtifact) (name, tag string) {
	_, name, tag = SplitImageRef(ex.SourceImage)
	if ex.ImageTag != "" {
		tag = ex.ImageTag
	}
	return name, tag
}
