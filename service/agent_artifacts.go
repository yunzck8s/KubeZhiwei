package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/minio/minio-go/v7"
	"github.com/wonderivan/logger"
)

const (
	// DefaultAgentArtifactsS3Bucket 专用于知微台受管归档对象的 S3/RustFS 桶名（隔离于 kubea-app-market 与 heap-dumps）。
	DefaultAgentArtifactsS3Bucket = "kubea-agent-artifacts"
	// DefaultAgentArtifactTTL 归档默认存活时间（7 天）。
	DefaultAgentArtifactTTL = 7 * 24 * time.Hour
	// DefaultAgentArtifactSessionQuotaBytes 单会话有效归档配额上限（64 MiB）。
	DefaultAgentArtifactSessionQuotaBytes int64 = 64 << 20
	// MaxAgentArtifactSingleBytes 单条归档最大允许写入字节数（16 MiB）。
	MaxAgentArtifactSingleBytes int64 = 16 << 20
	// AgentArtifactKindLogExport 日志导出快照专用归档类型（与 L0 tool_output 隔离）。
	AgentArtifactKindLogExport = "log_export"
	// MaxAgentLogExportSingleBytes 单份日志导出快照最大字节数（32 MiB）。
	MaxAgentLogExportSingleBytes int64 = 32 << 20
	// DefaultAgentLogExportSessionQuotaBytes 单会话有效日志导出快照配额上限（200 MiB，独立于 tool_output）。
	DefaultAgentLogExportSessionQuotaBytes int64 = 200 << 20
	// DefaultAgentLogExportTTL 日志导出快照默认存活时间（7 天）。
	DefaultAgentLogExportTTL = 7 * 24 * time.Hour
	// MaxAgentArtifactRecallBytes 单次 recall_archived_output 返回正文上限（8 KiB）。
	MaxAgentArtifactRecallBytes = 8192
	// DefaultAgentArtifactRecallBytes 单次 recall 默认返回字节数（4 KiB）。
	DefaultAgentArtifactRecallBytes = 4096
)

var (
	// ErrArtifactNotFound 表示归档不存在或不属于指定会话（HTTP 404）。
	ErrArtifactNotFound = errors.New("归档不存在")
	// ErrArtifactGone 表示归档已过期、已吊销或所属会话已删除（HTTP 410）。
	ErrArtifactGone = errors.New("归档已过期或已撤销")
	// ErrArtifactForbidden 表示当前主体无权读取该归档源工具的数据（HTTP 403）。
	ErrArtifactForbidden = errors.New("无权访问该归档")
	// ErrArtifactValidation 表示归档请求参数无效（HTTP 400）。
	ErrArtifactValidation = errors.New("归档参数无效")
	// ErrArtifactQuotaExceeded 表示单条归档超过单会话总配额（HTTP 413）。
	ErrArtifactQuotaExceeded = errors.New("归档大小超出配额限制")
	// ErrArtifactCorrupted 表示归档内容 SHA-256 校验失败（HTTP 500）。
	ErrArtifactCorrupted = errors.New("归档完整性校验失败")
	// ErrLogExportS3RequiredInHA 表示 HA 多副本模式未配置对象存储，禁止将日志导出快照写入 Pod 本地盘。
	ErrLogExportS3RequiredInHA = errors.New("HA 模式下导出日志快照需要配置对象存储（S3/RustFS）")
)

var artifactRefIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{3,63}$`)
var artifactSegmentPattern = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// ArtifactBlobStore 抽象受管归档对象的底层读写（HA 模式使用 RustFS/S3，单机回落工作区外专用目录）。
type ArtifactBlobStore interface {
	Put(ctx context.Context, storageKey string, data []byte) error
	PutStream(ctx context.Context, storageKey string, r io.Reader, size int64, contentType string) error
	Get(ctx context.Context, storageKey string) ([]byte, error)
	OpenStream(ctx context.Context, storageKey string) (io.ReadCloser, int64, error)
	Delete(ctx context.Context, storageKey string) error
}

type s3ArtifactBlobStore struct {
	s3       *MarketS3Service
	endpoint string
}

func (s *s3ArtifactBlobStore) Put(ctx context.Context, storageKey string, data []byte) error {
	return s.PutStream(ctx, storageKey, bytes.NewReader(data), int64(len(data)), "text/plain; charset=utf-8")
}

func (s *s3ArtifactBlobStore) PutStream(ctx context.Context, storageKey string, r io.Reader, size int64, contentType string) error {
	if s == nil || s.s3 == nil || !s.s3.IsConfigured() {
		return ErrMarketS3NotConfigured
	}
	if err := s.s3.EnsureBucket(ctx); err != nil {
		return err
	}
	ct := strings.TrimSpace(contentType)
	if ct == "" {
		ct = "application/octet-stream"
	}
	opts := minio.PutObjectOptions{ContentType: ct}
	if size < 0 {
		// minio-go 对未知长度默认按 5 TiB 推算分片，会为每个导出预分配 528 MiB。
		opts.PartSize = 8 << 20
	}
	_, err := s.s3.client.PutObject(ctx, s.s3.bucketName, storageKey, r, size, opts)
	return err
}

func (s *s3ArtifactBlobStore) Get(ctx context.Context, storageKey string) ([]byte, error) {
	rc, _, err := s.OpenStream(ctx, storageKey)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, MaxAgentArtifactSingleBytes+1))
}

func (s *s3ArtifactBlobStore) OpenStream(ctx context.Context, storageKey string) (io.ReadCloser, int64, error) {
	if s == nil || s.s3 == nil || !s.s3.IsConfigured() {
		return nil, 0, ErrMarketS3NotConfigured
	}
	rc, info, err := s.s3.client.GetObjectStream(ctx, s.s3.bucketName, storageKey, minio.GetObjectOptions{})
	if err != nil {
		if errors.Is(err, ErrMarketObjectNotFound) {
			return nil, 0, ErrArtifactGone
		}
		return nil, 0, err
	}
	return rc, info.Size, nil
}

func (s *s3ArtifactBlobStore) Delete(ctx context.Context, storageKey string) error {
	if s == nil || s.s3 == nil || !s.s3.IsConfigured() {
		return ErrArtifactStorageUnavailable
	}
	return s.s3.client.RemoveObject(ctx, s.s3.bucketName, storageKey, minio.RemoveObjectOptions{})
}

type localArtifactBlobStore struct {
	rootDir string
}

func newLocalArtifactBlobStore(rootDir string) *localArtifactBlobStore {
	return &localArtifactBlobStore{rootDir: filepath.Clean(rootDir)}
}

func (l *localArtifactBlobStore) safePath(storageKey string) (string, error) {
	cleanKey := strings.TrimSpace(storageKey)
	if cleanKey == "" || strings.Contains(cleanKey, "..") || strings.HasPrefix(cleanKey, "/") || strings.HasPrefix(cleanKey, "\\") {
		return "", fmt.Errorf("%w: 非法归档对象键", ErrArtifactValidation)
	}
	absRoot, err := filepath.Abs(l.rootDir)
	if err != nil {
		return "", err
	}
	joined := filepath.Join(absRoot, filepath.FromSlash(cleanKey))
	absTarget, err := filepath.Abs(joined)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: 归档路径越界", ErrArtifactValidation)
	}
	return absTarget, nil
}

func (l *localArtifactBlobStore) Put(ctx context.Context, storageKey string, data []byte) error {
	return l.PutStream(ctx, storageKey, bytes.NewReader(data), int64(len(data)), "text/plain; charset=utf-8")
}

func (l *localArtifactBlobStore) PutStream(_ context.Context, storageKey string, r io.Reader, _ int64, _ string) error {
	target, err := l.safePath(storageKey)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(target), ".art-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := func() {
		_ = os.Remove(tmpPath)
	}
	if _, err := io.Copy(tmpFile, r); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		cleanup()
		return err
	}
	return nil
}

func (l *localArtifactBlobStore) Get(ctx context.Context, storageKey string) ([]byte, error) {
	rc, _, err := l.OpenStream(ctx, storageKey)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func (l *localArtifactBlobStore) OpenStream(_ context.Context, storageKey string) (io.ReadCloser, int64, error) {
	target, err := l.safePath(storageKey)
	if err != nil {
		return nil, 0, err
	}
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, ErrArtifactGone
		}
		return nil, 0, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, 0, ErrArtifactValidation
	}
	f, err := os.Open(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, ErrArtifactGone
		}
		return nil, 0, err
	}
	return f, info.Size(), nil
}

func (l *localArtifactBlobStore) Delete(_ context.Context, storageKey string) error {
	target, err := l.safePath(storageKey)
	if err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ArtifactPutRequest 是 POST /api/agent/internal/artifacts 的写入请求。
type ArtifactPutRequest struct {
	OwnerUserID     string         `json:"owner_user_id,omitempty"`
	SessionID       string         `json:"session_id"`
	BranchID        string         `json:"branch_id,omitempty"`
	TurnID          string         `json:"turn_id,omitempty"`
	TaskID          string         `json:"task_id,omitempty"`
	SourceTool      string         `json:"source_tool"`
	Kind            string         `json:"kind,omitempty"`
	Content         string         `json:"content"`
	OriginalBytes   *int64         `json:"original_bytes,omitempty"`
	SourceTruncated bool           `json:"source_truncated,omitempty"`
	Scope           map[string]any `json:"scope,omitempty"`
}

// ArtifactPutResponse 返回服务端生成的归档引用元数据（绝不包含 storage_key 或对象 URL）。
type ArtifactPutResponse struct {
	RefID           string `json:"ref_id"`
	SHA256          string `json:"sha256"`
	ArchivedBytes   int64  `json:"archived_bytes"`
	OriginalBytes   *int64 `json:"original_bytes,omitempty"`
	SourceTruncated bool   `json:"source_truncated"`
	ExpiresAt       string `json:"expires_at"`
}

// ArtifactRecallRequest 是公开/内部 recall 接口的请求体（禁止接受任何文件路径）。
type ArtifactRecallRequest struct {
	RefID   string `json:"ref_id"`
	Keyword string `json:"keyword,omitempty"`
	Offset  int    `json:"offset,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

// ArtifactRecallResponse 是受限投影响应（content 恒 <= 8 KiB，不含任何存储路径或 URL）。
type ArtifactRecallResponse struct {
	RefID           string `json:"ref_id"`
	SourceTool      string `json:"source_tool"`
	Kind            string `json:"kind"`
	Content         string `json:"content"`
	Offset          int    `json:"offset"`
	NextOffset      *int   `json:"next_offset"`
	ReturnedBytes   int    `json:"returned_bytes"`
	TotalBytes      int    `json:"total_bytes"`
	SourceTruncated bool   `json:"source_truncated"`
	SHA256          string `json:"sha256"`
	ExpiresAt       string `json:"expires_at"`
}

type artifactScopeMeta struct {
	Cluster    string   `json:"cluster,omitempty"`
	Namespace  string   `json:"namespace,omitempty"`
	Namespaces []string `json:"namespaces,omitempty"`
	Resource   string   `json:"resource,omitempty"`
}

// AgentArtifactService 管理受管工具输出归档的写入、配额淘汰、TTL、撤销与实时 RBAC 受限读取。
type AgentArtifactService struct {
	agent           *AgentService
	repo            store.AgentArtifactRepository
	blobStore       ArtifactBlobStore
	customBlobStore bool
	autoBlobStore   ArtifactBlobStore
	cachedS3Raw     *minio.Client
	cachedS3Store   *s3ArtifactBlobStore
	indexFile       string
	ttl             time.Duration
	quota           int64
	logExportTTL    time.Duration
	logExportQuota  int64
	nowFn           func() time.Time

	mu      sync.RWMutex
	refs    map[string]store.AgentArtifactRefRecord
	gcAfter store.ArtifactGCCursor
}

func effectiveAgentArtifactsS3Bucket() string {
	if v := strings.TrimSpace(os.Getenv("KUBEA_AGENT_ARTIFACTS_S3_BUCKET")); v != "" {
		return v
	}
	return DefaultAgentArtifactsS3Bucket
}

// NewAgentArtifactService 创建受管归档服务（blobStore 为 nil 时在 activeBlobStore 中动态解析 MinIO.RawClient()，否则使用工作区外专用目录 <dataDir>/agent-artifacts）。
func NewAgentArtifactService(agent *AgentService, repo store.AgentArtifactRepository, blobStore ArtifactBlobStore, dataDir string) *AgentArtifactService {
	cleanDir := strings.TrimSpace(dataDir)
	if cleanDir == "" || cleanDir == "." {
		cleanDir = "./data"
	}
	artifactsDir := filepath.Join(cleanDir, "agent-artifacts")
	custom := blobStore != nil
	var autoLocal ArtifactBlobStore
	if !custom {
		autoLocal = newLocalArtifactBlobStore(artifactsDir)
		blobStore = autoLocal
	}
	svc := &AgentArtifactService{
		agent:           agent,
		repo:            repo,
		blobStore:       blobStore,
		customBlobStore: custom,
		autoBlobStore:   autoLocal,
		indexFile:       filepath.Join(artifactsDir, "index.json"),
		ttl:             DefaultAgentArtifactTTL,
		quota:           DefaultAgentArtifactSessionQuotaBytes,
		logExportTTL:    DefaultAgentLogExportTTL,
		logExportQuota:  DefaultAgentLogExportSessionQuotaBytes,
		nowFn:           func() time.Time { return time.Now().UTC() },
		refs:            make(map[string]store.AgentArtifactRefRecord),
	}
	if svc.activeRepo() == nil {
		svc.loadStandaloneIndex()
	}
	return svc
}

func (s *AgentArtifactService) activeRepo() store.AgentArtifactRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil && rt.Postgres.DB() != nil {
		return store.NewPostgresAgentArtifactRepo(rt.Postgres)
	}
	return nil
}

type standaloneArtifactRef struct {
	store.AgentArtifactRefRecord
	Key string `json:"storage_key"`
}

func (s *AgentArtifactService) loadStandaloneIndex() {
	raw, err := os.ReadFile(s.indexFile)
	if err != nil || len(raw) == 0 {
		return
	}
	var loaded map[string]standaloneArtifactRef
	if err := json.Unmarshal(raw, &loaded); err != nil {
		logger.Warn("读取 standalone agent-artifacts 索引失败，已忽略: " + err.Error())
		return
	}
	for id, item := range loaded {
		ref := item.AgentArtifactRefRecord
		ref.StorageKey = item.Key
		if ref.StorageKey == "" {
			ref.StorageKey = restoreArtifactStorageKey(ref)
		}
		s.refs[id] = ref
	}
}

func (s *AgentArtifactService) saveStandaloneIndexLocked() error {
	if s.indexFile == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.indexFile), 0o700); err != nil {
		return err
	}
	index := make(map[string]standaloneArtifactRef, len(s.refs))
	for id, ref := range s.refs {
		index[id] = standaloneArtifactRef{AgentArtifactRefRecord: ref, Key: ref.StorageKey}
	}
	raw, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.indexFile + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.indexFile)
}

func generateArtifactRefID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("art_%d", time.Now().UnixNano())
	}
	return "art_" + hex.EncodeToString(b[:])
}

func sanitizeArtifactSegment(raw string) string {
	s := artifactSegmentPattern.ReplaceAllString(strings.TrimSpace(raw), "_")
	s = strings.Trim(s, "._-")
	if s == "" {
		return "unknown"
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

func (s *AgentArtifactService) isUsingCustomBlobStore() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.customBlobStore || (s.blobStore != nil && s.blobStore != s.autoBlobStore)
}

func (s *AgentArtifactService) activeBlobStore() ArtifactBlobStore {
	if s.customBlobStore {
		return s.blobStore
	}
	// 兼容单测直接替换 s.blobStore 字段注入故障桩。
	if s.blobStore != nil && s.blobStore != s.autoBlobStore {
		return s.blobStore
	}
	// 动态解析 MinIO.RawClient()，确保 InitMinIOService() 热重载后立即生效。
	if raw := currentMinIORawClient(); raw != nil {
		bucket := effectiveAgentArtifactsS3Bucket()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.cachedS3Raw != raw || s.cachedS3Store == nil || s.cachedS3Store.s3.BucketName() != bucket {
			s.cachedS3Raw = raw
			s.cachedS3Store = &s3ArtifactBlobStore{
				s3:       NewMarketS3Service(raw, bucket),
				endpoint: raw.EndpointURL().String(),
			}
		}
		return s.cachedS3Store
	}
	if s.autoBlobStore != nil {
		return s.autoBlobStore
	}
	if s.blobStore != nil {
		return s.blobStore
	}
	return newLocalArtifactBlobStore(filepath.Dir(s.indexFile))
}

func isLogExportArtifactKind(kind string) bool {
	return strings.TrimSpace(kind) == AgentArtifactKindLogExport
}

func (s *AgentArtifactService) quotaForKind(kind string) int64 {
	if isLogExportArtifactKind(kind) {
		if s.logExportQuota > 0 {
			return s.logExportQuota
		}
		return DefaultAgentLogExportSessionQuotaBytes
	}
	if s.quota > 0 {
		return s.quota
	}
	return DefaultAgentArtifactSessionQuotaBytes
}

func (s *AgentArtifactService) resolveSessionOwner(sessionID, fallback string) string {
	ownerUID := strings.TrimSpace(fallback)
	if s.agent != nil && s.agent.Sessions != nil {
		if sess := s.agent.Sessions.Get(sessionID); sess != nil {
			ownerUID = strings.TrimSpace(sess.OwnerUserID)
			if ownerUID == "" && IsSystemSessionKind(sess.Kind) {
				ownerUID = "system:" + strings.TrimSpace(sess.Kind)
			}
		}
	}
	return ownerUID
}

// PutArtifact 写入经过脱敏的受管工具输出归档，强制配额淘汰、7 天 TTL 与 SHA-256 校验摘要。
func (s *AgentArtifactService) PutArtifact(ctx context.Context, req ArtifactPutRequest) (*ArtifactPutResponse, error) {
	if s == nil {
		return nil, errors.New("归档服务未初始化")
	}
	sessionID := strings.TrimSpace(req.SessionID)
	sourceTool := strings.TrimSpace(req.SourceTool)
	if sessionID == "" || sourceTool == "" {
		return nil, fmt.Errorf("%w: session_id 与 source_tool 不能为空", ErrArtifactValidation)
	}
	if len(sessionID) > 128 || len(sourceTool) > 128 {
		return nil, fmt.Errorf("%w: session_id 或 source_tool 超出长度限制", ErrArtifactValidation)
	}
	if int64(len(req.Content)) > MaxAgentArtifactSingleBytes {
		return nil, fmt.Errorf("%w: 单条归档超过 %d 字节上限", ErrArtifactQuotaExceeded, MaxAgentArtifactSingleBytes)
	}

	sanitized := []byte(SanitizeAuditText(req.Content))
	archivedBytes := int64(len(sanitized))
	if archivedBytes > s.quota {
		return nil, fmt.Errorf("%w: 单条归档超过会话总配额", ErrArtifactQuotaExceeded)
	}

	sum := sha256.Sum256(sanitized)
	shaHex := hex.EncodeToString(sum[:])

	// 服务端权威绑定会话归属：只要会话存在，绝不采信调用方传入的 owner_user_id。
	ownerUID := s.resolveSessionOwner(sessionID, req.OwnerUserID)

	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "tool_output"
	}
	if len(kind) > 64 {
		kind = kind[:64]
	}

	bs := s.activeBlobStore()
	scopeBytes, err := json.Marshal(artifactScope(bs, req.Scope))
	if err != nil {
		return nil, fmt.Errorf("%w: 无法保存归档作用域", ErrArtifactValidation)
	}

	refID := generateArtifactRefID()
	storageKey := artifactStorageKey(sessionID, refID, "")
	if err := bs.Put(ctx, storageKey, sanitized); err != nil {
		return nil, fmt.Errorf("写入归档对象失败: %w", err)
	}

	now := s.nowFn()
	rec := store.AgentArtifactRefRecord{
		RefID:           refID,
		OwnerUserID:     ownerUID,
		SessionID:       sessionID,
		BranchID:        strings.TrimSpace(req.BranchID),
		TurnID:          strings.TrimSpace(req.TurnID),
		TaskID:          strings.TrimSpace(req.TaskID),
		SourceTool:      sourceTool,
		Kind:            kind,
		StorageKey:      storageKey,
		SHA256:          shaHex,
		ArchivedBytes:   archivedBytes,
		OriginalBytes:   req.OriginalBytes,
		SourceTruncated: req.SourceTruncated,
		ScopeJSON:       scopeBytes,
		ExpiresAt:       now.Add(s.ttl),
		CreatedAt:       now,
	}
	if err := s.createRefRecord(ctx, &rec); err != nil {
		deleteArtifactBlobBounded(bs, storageKey)
		return nil, err
	}
	return &ArtifactPutResponse{
		RefID:           rec.RefID,
		SHA256:          rec.SHA256,
		ArchivedBytes:   rec.ArchivedBytes,
		OriginalBytes:   rec.OriginalBytes,
		SourceTruncated: rec.SourceTruncated,
		ExpiresAt:       rec.ExpiresAt.UTC().Format(time.RFC3339),
	}, nil
}

const artifactBlobCleanupTimeout = 15 * time.Second

func deleteArtifactBlobBounded(bs ArtifactBlobStore, storageKey string) {
	if bs == nil || strings.TrimSpace(storageKey) == "" {
		return
	}
	delCtx, delCancel := context.WithTimeout(context.Background(), artifactBlobCleanupTimeout)
	defer delCancel()
	_ = bs.Delete(delCtx, storageKey)
}

// createRefRecord 只在上传成功后登记，配额复核、淘汰和新索引在同一次提交中生效。
func (s *AgentArtifactService) createRefRecord(ctx context.Context, rec *store.AgentArtifactRefRecord) error {
	quota := s.quotaForKind(rec.Kind)
	if rec.ArchivedBytes > quota {
		return ErrArtifactQuotaExceeded
	}
	var revoked []store.AgentArtifactRefRecord
	var err error
	if repo := s.activeRepo(); repo != nil {
		revoked, err = repo.CreateArtifactRefWithQuota(ctx, rec, quota)
	} else {
		revoked, err = s.registerStandaloneArtifact(rec, quota)
	}
	if err == nil {
		s.deleteBlobsAsync(revoked)
	}
	return err
}

func (s *AgentArtifactService) registerStandaloneArtifact(rec *store.AgentArtifactRefRecord, quota int64) ([]store.AgentArtifactRefRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.refs[rec.RefID]; exists {
		return nil, store.ErrConflict
	}
	var active []store.AgentArtifactRefRecord
	used := rec.ArchivedBytes
	for _, r := range s.refs {
		if r.SessionID != rec.SessionID || r.RevokedAt != nil || !r.ExpiresAt.After(rec.CreatedAt) ||
			isLogExportArtifactKind(r.Kind) != isLogExportArtifactKind(rec.Kind) {
			continue
		}
		used += r.ArchivedBytes
		active = append(active, r)
	}
	var revoked []store.AgentArtifactRefRecord
	if used > quota {
		sort.Slice(active, func(i, j int) bool {
			if !active[i].CreatedAt.Equal(active[j].CreatedAt) {
				return active[i].CreatedAt.Before(active[j].CreatedAt)
			}
			return active[i].RefID < active[j].RefID
		})
		for _, item := range active {
			revoked = append(revoked, item)
			item.RevokedAt = &rec.CreatedAt
			s.refs[item.RefID] = item
			used -= item.ArchivedBytes
			if used <= quota {
				break
			}
		}
	}
	s.refs[rec.RefID] = *rec
	if err := s.saveStandaloneIndexLocked(); err != nil {
		delete(s.refs, rec.RefID)
		for _, item := range revoked {
			s.refs[item.RefID] = item
		}
		return nil, err
	}
	return revoked, nil
}

func (s *AgentArtifactService) deleteBlobsAsync(refs []store.AgentArtifactRefRecord) {
	if len(refs) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, ref := range refs {
			// 旧引用需在 GC 内先核对原对象，提前异步删除会使后续 GC 无法确认归属。
			var meta artifactStorageMeta
			if json.Unmarshal(ref.ScopeJSON, &meta) != nil || meta.Backend == "" {
				continue
			}
			if err := s.deleteArtifactBlob(ctx, &ref); err != nil {
				logger.Warn("异步清理归档对象失败: " + err.Error())
			}
		}
	}()
}

func (s *AgentArtifactService) getRefRecord(ctx context.Context, refID string) (*store.AgentArtifactRefRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.GetArtifactRef(ctx, refID)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.refs[refID]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := rec
	return &cp, nil
}

// RevokeSessionArtifacts 立即撤销指定会话的全部归档访问权并异步删除底层对象。
func (s *AgentArtifactService) RevokeSessionArtifacts(ctx context.Context, sessionID string) error {
	if s == nil {
		return nil
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	now := s.nowFn()
	if repo := s.activeRepo(); repo != nil {
		revoked, err := repo.RevokeSessionArtifacts(ctx, sid, now)
		if err != nil {
			return err
		}
		s.deleteBlobsAsync(revoked)
		return nil
	}
	s.mu.Lock()
	var revoked []store.AgentArtifactRefRecord
	for id, r := range s.refs {
		if r.SessionID == sid && r.RevokedAt == nil {
			t := now
			r.RevokedAt = &t
			s.refs[id] = r
			revoked = append(revoked, r)
		}
	}
	err := s.saveStandaloneIndexLocked()
	s.mu.Unlock()
	if err == nil {
		s.deleteBlobsAsync(revoked)
	}
	return err
}

// GCExpiredAndRevoked 清理已过期或已撤销的归档对象与索引记录，汇总并返回单项失败错误。
func (s *AgentArtifactService) GCExpiredAndRevoked(ctx context.Context, limit int) (int, error) {
	if s == nil {
		return 0, nil
	}
	if limit <= 0 {
		limit = 200
	}
	now := s.nowFn()
	if repo := s.activeRepo(); repo != nil {
		s.mu.RLock()
		after := s.gcAfter
		s.mu.RUnlock()
		rows, err := repo.ListExpiredOrRevokedArtifacts(ctx, now, limit, after)
		if err != nil {
			return 0, err
		}
		cleaned := 0
		var errs []error
		// 每轮仅处理一页。即使整页都在已停用的后端，也继续向后扫描，末页后再重试。
		var next store.ArtifactGCCursor
		for i, r := range rows {
			if err := ctx.Err(); err != nil {
				errs = append(errs, err)
				break
			}
			next = store.ArtifactGCCursor{ExpiresAt: r.ExpiresAt, RefID: r.RefID}
			if i == len(rows)-1 && len(rows) < limit {
				next = store.ArtifactGCCursor{}
			}
			if err := s.deleteArtifactBlob(ctx, &r); err != nil {
				logger.Warn("GC 删除归档对象失败 ref=" + r.RefID + ": " + err.Error())
				errs = append(errs, fmt.Errorf("delete blob %s: %w", r.RefID, err))
				continue
			}
			if err := repo.DeleteArtifactRef(ctx, r.RefID); err != nil {
				errs = append(errs, fmt.Errorf("delete ref %s: %w", r.RefID, err))
				continue
			}
			cleaned++
		}
		s.mu.Lock()
		s.gcAfter = next
		s.mu.Unlock()
		return cleaned, errors.Join(errs...)
	}
	s.mu.Lock()
	var targets []store.AgentArtifactRefRecord
	for _, r := range s.refs {
		if r.RevokedAt != nil || !r.ExpiresAt.After(now) {
			targets = append(targets, r)
			if len(targets) >= limit {
				break
			}
		}
	}
	s.mu.Unlock()
	cleaned := 0
	var errs []error
	for _, r := range targets {
		if err := s.deleteArtifactBlob(ctx, &r); err != nil {
			errs = append(errs, fmt.Errorf("delete blob %s: %w", r.RefID, err))
			continue
		}
		s.mu.Lock()
		prev := s.refs[r.RefID]
		delete(s.refs, r.RefID)
		saveErr := s.saveStandaloneIndexLocked()
		if saveErr != nil {
			s.refs[r.RefID] = prev
		}
		s.mu.Unlock()
		if saveErr != nil {
			errs = append(errs, fmt.Errorf("save index after deleting %s: %w", r.RefID, saveErr))
			continue
		}
		cleaned++
	}
	return cleaned, errors.Join(errs...)
}
