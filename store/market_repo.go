package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// MarketApp 应用市场应用目录条目（对应 market_apps 表）
type MarketApp struct {
	ID               string    `json:"id"`
	Slug             string    `json:"slug"`
	Name             string    `json:"name"`
	DisplayName      string    `json:"display_name"`
	Category         string    `json:"category"`
	Description      string    `json:"description"`
	IconURL          string    `json:"icon_url"`
	HomeURL          string    `json:"home_url"`
	SourceType       string    `json:"source_type"` // upload | helm_repo | oci | builtin
	RuntimeType      string    `json:"runtime_type"`
	LatestVersion    string    `json:"latest_version"`
	DefaultNamespace string    `json:"default_namespace"`
	Labels           []string  `json:"labels"`
	Status           string    `json:"status"` // active | archived
	CreatedBy        string    `json:"created_by"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// MarketAppFilter 应用市场列表查询过滤条件
type MarketAppFilter struct {
	Keyword  string
	Category string
	Status   string
	Page     int
	PageSize int
}

// MarketChartVersion 应用市场 Helm Chart 版本记录（对应 market_chart_versions 表）
type MarketChartVersion struct {
	ID               string          `json:"id"`
	AppID            string          `json:"app_id"`
	Version          string          `json:"version"`
	Variant          string          `json:"variant"`
	AppVersion       string          `json:"app_version"`
	Description      string          `json:"description"`
	Digest           string          `json:"digest"`
	ChartObjectKey   string          `json:"chart_object_key"`
	ChartSize        int64           `json:"chart_size"`
	ValuesYAML       string          `json:"values_yaml"`
	ValuesSchemaJSON string          `json:"values_schema_json,omitempty"`
	ReadmeMD         string          `json:"readme_md,omitempty"`
	ChartMeta        json.RawMessage `json:"chart_meta"`
	Images           []string        `json:"images"`
	UploadBundleID   string          `json:"upload_bundle_id,omitempty"`
	PackageKind      string          `json:"package_kind"`
	StackSpec        json.RawMessage `json:"stack_spec"`
	StackAssetsKey   string          `json:"stack_assets_key,omitempty"`
	Status           string          `json:"status"` // ready | syncing | failed | deprecated
	CreatedBy        string          `json:"created_by"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

// MarketImageArtifact Chart 版本关联的离线/OCI 镜像制品（对应 market_image_artifacts 表）
type MarketImageArtifact struct {
	ID             string     `json:"id"`
	AppID          string     `json:"app_id"`
	ChartVersionID string     `json:"chart_version_id"`
	SourceImage    string     `json:"source_image"`
	RegistryRepo   string     `json:"registry_repo"`
	ImageTag       string     `json:"image_tag"`
	Digest         string     `json:"digest"`
	Arch           string     `json:"arch"`
	OS             string     `json:"os"`
	TarObjectKey   string     `json:"tar_object_key"`
	TarSize        int64      `json:"tar_size"`
	TarStatus      string     `json:"tar_status"` // stored | pinned | evicted
	TarEvictedAt   *time.Time `json:"tar_evicted_at,omitempty"`
	LastUsedAt     *time.Time `json:"last_used_at,omitempty"`
	IndexDigest    string     `json:"index_digest,omitempty"`
	Status         string     `json:"status"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// MarketUploadBundle 离线应用包上传归档与解析状态（对应 market_upload_bundles 表）
type MarketUploadBundle struct {
	ID                 string          `json:"id"`
	FileName           string          `json:"file_name"`
	FileSize           int64           `json:"file_size"`
	SHA256             string          `json:"sha256"`
	ObjectKey          string          `json:"object_key"`
	Status             string          `json:"status"` // pending | uploading | uploaded | parsing | parsed | failed
	ParseStage         string          `json:"parse_stage,omitempty"`
	ProgressPct        int             `json:"progress_pct"`
	OwnerPod           string          `json:"owner_pod,omitempty"`
	HeartbeatAt        *time.Time      `json:"heartbeat_at,omitempty"`
	Manifest           json.RawMessage `json:"manifest"`
	ErrorText          string          `json:"error_text,omitempty"`
	UploadedBy         string          `json:"uploaded_by"`
	RawObjectCleanedAt *time.Time      `json:"raw_object_cleaned_at,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
	CompletedAt        *time.Time      `json:"completed_at,omitempty"`
}

// MarketUploadPart 单个已上传分片元数据
type MarketUploadPart struct {
	PartNumber int    `json:"part_number"`
	ETag       string `json:"etag"`
	Size       int64  `json:"size"`
	ObjectKey  string `json:"object_key"`
}

// MarketUploadSession 离线应用包分片上传会话（对应 market_upload_sessions 表）
type MarketUploadSession struct {
	ID              string             `json:"id"`
	BundleID        string             `json:"bundle_id"`
	FileName        string             `json:"file_name"`
	TotalSize       int64              `json:"total_size"`
	ChunkSize       int64              `json:"chunk_size"`
	TotalParts      int                `json:"total_parts"`
	UploadedParts   []MarketUploadPart `json:"uploaded_parts"`
	UploadedBytes   int64              `json:"uploaded_bytes"`
	SHA256          string             `json:"sha256"`
	StagingPrefix   string             `json:"staging_prefix"`
	TargetObjectKey string             `json:"target_object_key"`
	Status          string             `json:"status"` // active | assembling | completed | aborted | expired | failed
	ErrorText       string             `json:"error_text,omitempty"`
	CreatedBy       string             `json:"created_by"`
	ExpiresAt       *time.Time         `json:"expires_at,omitempty"`
	CreatedAt       time.Time          `json:"created_at"`
	UpdatedAt       time.Time          `json:"updated_at"`
}

// ClusterRegistry 集群关联容器镜像仓库配置（password_enc 经 SecretCipher AES-256-GCM enc:v2: 加密）
type ClusterRegistry struct {
	ID            string     `json:"id"`
	Cluster       string     `json:"cluster"`
	Name          string     `json:"name"`
	RegistryType  string     `json:"registry_type"` // harbor | oci | docker
	Endpoint      string     `json:"endpoint"`
	Project       string     `json:"project"`
	Username      string     `json:"username"`
	Password      string     `json:"-"` // 永不序列化明文口令至 JSON
	ClearPassword bool       `json:"-"`
	HasPassword   bool       `json:"has_password"`
	InsecureTLS   bool       `json:"insecure_tls"`
	CACertPEM     string     `json:"ca_cert_pem,omitempty"`
	HostAliasIP   string     `json:"host_alias_ip,omitempty"`
	IsDefault     bool       `json:"is_default"`
	Status        string     `json:"status"` // unknown | healthy | unhealthy
	LastCheckedAt *time.Time `json:"last_checked_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// MarketImageSyncRecord 镜像推送同步记录（对应 market_image_sync_records 表）
type MarketImageSyncRecord struct {
	ID             string     `json:"id"`
	ArtifactID     string     `json:"artifact_id"`
	ChartVersionID string     `json:"chart_version_id"`
	RegistryID     string     `json:"registry_id"`
	Cluster        string     `json:"cluster"`
	TargetImage    string     `json:"target_image"`
	Digest         string     `json:"digest"`
	Status         string     `json:"status"` // pending | syncing | synced | failed
	ProgressPct    int        `json:"progress_pct"`
	ErrorText      string     `json:"error_text,omitempty"`
	SyncedAt       *time.Time `json:"synced_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// MarketReleaseBinding 应用市场 Helm Release 绑定记录（对应 market_release_bindings 表）
type MarketReleaseBinding struct {
	ID             string    `json:"id"`
	Cluster        string    `json:"cluster"`
	Namespace      string    `json:"namespace"`
	ReleaseName    string    `json:"release_name"`
	AppID          string    `json:"app_id"`
	ChartVersionID string    `json:"chart_version_id"`
	ChartName      string    `json:"chart_name"`
	ChartVersion   string    `json:"chart_version"`
	Variant        string    `json:"variant"`
	RegistryID     string    `json:"registry_id,omitempty"`
	ValuesYAML     string    `json:"values_yaml"`
	Revision       int       `json:"revision"`
	Status         string    `json:"status"` // installing | deployed | upgrading | rolling_back | failed | uninstalling | uninstalled
	LastTaskID     string    `json:"last_task_id,omitempty"`
	LastError      string    `json:"last_error,omitempty"`
	CreatedBy      string    `json:"created_by"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// MarketReleaseTask 应用市场 Helm 发布异步任务记录（对应 market_release_tasks 表）
type MarketReleaseTask struct {
	ID             string     `json:"id"`
	BindingID      string     `json:"binding_id"`
	Cluster        string     `json:"cluster"`
	Namespace      string     `json:"namespace"`
	ReleaseName    string     `json:"release_name"`
	AppID          string     `json:"app_id"`
	ChartVersionID string     `json:"chart_version_id"`
	TargetVersion  string     `json:"target_version"`
	Action         string     `json:"action"` // install | upgrade | rollback | uninstall
	Status         string     `json:"status"` // pending | running | succeeded | failed | cancelled
	ValuesYAML     string     `json:"values_yaml"`
	Revision       int        `json:"revision"`
	LogText        string     `json:"log_text"`
	ErrorText      string     `json:"error_text,omitempty"`
	OperatorID     string     `json:"operator_id"`
	OperatorName   string     `json:"operator_name"`
	OwnerPod       string     `json:"owner_pod,omitempty"`
	HeartbeatAt    *time.Time `json:"heartbeat_at,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// MarketRepository 应用市场 PostgreSQL 持久化存储契约
type MarketRepository interface {
	ListApps(ctx context.Context, filter MarketAppFilter) ([]MarketApp, int, error)
	GetApp(ctx context.Context, id string) (*MarketApp, error)
	GetAppBySlug(ctx context.Context, slug string) (*MarketApp, error)
	UpsertApp(ctx context.Context, app *MarketApp) error
	DeleteApp(ctx context.Context, id string) error

	ListChartVersions(ctx context.Context, appID string) ([]MarketChartVersion, error)
	GetChartVersion(ctx context.Context, id string) (*MarketChartVersion, error)
	GetChartVersionByAppAndVersion(ctx context.Context, appID, version string) (*MarketChartVersion, error)
	GetChartVersionByAppVersionVariant(ctx context.Context, appID, version, variant string) (*MarketChartVersion, error)
	ListChartVersionsByAppAndVersion(ctx context.Context, appID, version string) ([]MarketChartVersion, error)
	UpsertChartVersion(ctx context.Context, cv *MarketChartVersion) error
	DeleteChartVersion(ctx context.Context, id string) error

	ListImageArtifacts(ctx context.Context, chartVersionID string) ([]MarketImageArtifact, error)
	GetImageArtifact(ctx context.Context, id string) (*MarketImageArtifact, error)
	UpsertImageArtifact(ctx context.Context, art *MarketImageArtifact) error
	DeleteImageArtifactsByChartVersion(ctx context.Context, chartVersionID string) error

	ListUploadBundles(ctx context.Context, limit int) ([]MarketUploadBundle, error)
	GetUploadBundle(ctx context.Context, id string) (*MarketUploadBundle, error)
	UpsertUploadBundle(ctx context.Context, b *MarketUploadBundle) error
	DeleteUploadBundle(ctx context.Context, id string) error
	TouchUploadBundleHeartbeat(ctx context.Context, id, ownerPod string) error
	ReclaimStaleUploadBundles(ctx context.Context, staleBefore time.Time, errMsg string) (int64, error)

	ListUploadSessions(ctx context.Context, status string, limit int) ([]MarketUploadSession, error)
	ListExpiredUploadSessions(ctx context.Context, now time.Time, limit int) ([]MarketUploadSession, error)
	GetUploadSession(ctx context.Context, id string) (*MarketUploadSession, error)
	UpsertUploadSession(ctx context.Context, s *MarketUploadSession) error
	DeleteUploadSession(ctx context.Context, id string) error

	ListClusterRegistries(ctx context.Context, cluster string) ([]ClusterRegistry, error)
	GetClusterRegistry(ctx context.Context, id string) (*ClusterRegistry, error)
	GetDefaultClusterRegistry(ctx context.Context, cluster string) (*ClusterRegistry, error)
	UpsertClusterRegistry(ctx context.Context, reg *ClusterRegistry) error
	UpdateClusterRegistryHealth(ctx context.Context, id, status, lastError string, checkedAt time.Time) error
	DeleteClusterRegistry(ctx context.Context, id string) error

	ListImageSyncRecords(ctx context.Context, chartVersionID, registryID string) ([]MarketImageSyncRecord, error)
	UpsertImageSyncRecord(ctx context.Context, rec *MarketImageSyncRecord) error

	ListReleaseBindings(ctx context.Context, cluster, namespace string) ([]MarketReleaseBinding, error)
	GetReleaseBinding(ctx context.Context, id string) (*MarketReleaseBinding, error)
	GetReleaseBindingByKey(ctx context.Context, cluster, namespace, releaseName string) (*MarketReleaseBinding, error)
	UpsertReleaseBinding(ctx context.Context, b *MarketReleaseBinding) error
	DeleteReleaseBinding(ctx context.Context, id string) error

	ListReleaseTasks(ctx context.Context, cluster, namespace, releaseName string, limit int) ([]MarketReleaseTask, error)
	GetReleaseTask(ctx context.Context, id string) (*MarketReleaseTask, error)
	CreateReleaseTask(ctx context.Context, t *MarketReleaseTask) error
	UpdateReleaseTask(ctx context.Context, t *MarketReleaseTask) error
	TouchReleaseTaskHeartbeat(ctx context.Context, id, ownerPod string) error
	ReclaimStaleReleaseTasks(ctx context.Context, staleBefore time.Time, errMsg string) (int64, error)

	ListStackInstances(ctx context.Context, cluster, namespace, appID string) ([]MarketStackInstance, error)
	GetStackInstance(ctx context.Context, id string) (*MarketStackInstance, error)
	GetStackInstanceByKey(ctx context.Context, cluster, namespace, instanceName string) (*MarketStackInstance, error)
	UpsertStackInstance(ctx context.Context, inst *MarketStackInstance) error
	DeleteStackInstance(ctx context.Context, id string) error

	ListStackStepRuns(ctx context.Context, instanceID string) ([]MarketStackStepRun, error)
	UpsertStackStepRun(ctx context.Context, step *MarketStackStepRun) error
	DeleteStackStepRun(ctx context.Context, id string) error

	StartStackExecutionTx(ctx context.Context, task *MarketReleaseTask, inst *MarketStackInstance, stepRuns []MarketStackStepRun) error
	ReclaimStaleUninstallingStacks(ctx context.Context, staleBefore time.Time, errMsg string) (int64, error)
	UpdateUploadBundleProgressIfOwned(ctx context.Context, id, ownerPod, stage string, pct int) (bool, error)
	CompleteUploadBundleIfOwned(ctx context.Context, b *MarketUploadBundle, ownerPod string) (bool, error)

	ListAllImageArtifacts(ctx context.Context) ([]MarketImageArtifact, error)
	ListImageArtifactsByTarKey(ctx context.Context, tarObjectKey string) ([]MarketImageArtifact, error)
	CountImageArtifactsByTarKeyExcludingCV(ctx context.Context, tarObjectKey, excludeChartVersionID string) (int64, error)
	MarkImageTarEvictedIfUnchanged(ctx context.Context, tarObjectKey string, snapshotBefore, evictedAt time.Time) (int64, error)
	UpdateImageTarPinByTarKey(ctx context.Context, tarObjectKey string, pinned bool) (int64, error)
	TouchImageArtifactsLastUsed(ctx context.Context, artifactIDs []string, usedAt time.Time) error
	ListAllImageSyncRecords(ctx context.Context) ([]MarketImageSyncRecord, error)
	ListImageSyncRecordsByArtifact(ctx context.Context, artifactID string) ([]MarketImageSyncRecord, error)
	ListParsedBundlesPendingRawCleanup(ctx context.Context, olderThan time.Time, limit int) ([]MarketUploadBundle, error)
	MarkUploadBundleRawCleaned(ctx context.Context, bundleID string, cleanedAt time.Time) error
	ListUploadBundlesByIDs(ctx context.Context, ids []string) ([]MarketUploadBundle, error)
	ListActiveChartVersionIDsInTasks(ctx context.Context) ([]string, error)
	HasInFlightUploadOrParseBundles(ctx context.Context) (bool, error)
	ListAllActiveStackStepRuns(ctx context.Context) ([]MarketStackStepRun, error)
}

// PostgresMarketRepo 基于 PostgreSQL (pgx/v5) 与 SecretCipher 的 MarketRepository 实现
type PostgresMarketRepo struct {
	pg     *PostgresStore
	cipher *SecretCipher
}

// NewPostgresMarketRepo 创建 PostgreSQL 应用市场仓储实例
func NewPostgresMarketRepo(pg *PostgresStore, cipher *SecretCipher) *PostgresMarketRepo {
	return &PostgresMarketRepo{pg: pg, cipher: cipher}
}

const (
	colsMarketApps        = `id, slug, name, display_name, category, description, icon_url, home_url, source_type, runtime_type, latest_version, default_namespace, labels_json, status, created_by, created_at, updated_at`
	colsChartVersions     = `id, app_id, version, variant, app_version, description, digest, chart_object_key, chart_size, values_yaml, values_schema_json, readme_md, chart_meta_json, images_json, upload_bundle_id, package_kind, stack_spec_json, stack_assets_key, status, created_by, created_at, updated_at`
	colsImageArtifacts    = `id, app_id, chart_version_id, source_image, registry_repo, image_tag, digest, arch, os, tar_object_key, tar_size, tar_status, tar_evicted_at, last_used_at, index_digest, status, created_at, updated_at`
	colsUploadBundles     = `id, file_name, file_size, sha256, object_key, status, parse_stage, progress_pct, owner_pod, heartbeat_at, manifest_json, error_text, uploaded_by, raw_object_cleaned_at, created_at, updated_at, completed_at`
	colsUploadSessions    = `id, bundle_id, file_name, total_size, chunk_size, total_parts, uploaded_parts_json, uploaded_bytes, sha256, staging_prefix, target_object_key, status, error_text, created_by, expires_at, created_at, updated_at`
	colsClusterRegistries = `id, cluster, name, registry_type, endpoint, project, username, password_enc, insecure_tls, ca_cert_pem, host_alias_ip, is_default, status, last_checked_at, last_error, created_at, updated_at`
	colsImageSyncRecords  = `id, artifact_id, chart_version_id, registry_id, cluster, target_image, digest, status, progress_pct, error_text, synced_at, created_at, updated_at`
	colsReleaseBindings   = `id, cluster, namespace, release_name, app_id, chart_version_id, chart_name, chart_version, variant, registry_id, values_yaml, revision, status, last_task_id, last_error, created_by, created_at, updated_at`
	colsReleaseTasks      = `id, binding_id, cluster, namespace, release_name, app_id, chart_version_id, target_version, action, status, values_yaml, revision, log_text, error_text, operator_id, operator_name, owner_pod, heartbeat_at, started_at, finished_at, created_at, updated_at`
)

type rowScanner interface {
	Scan(dest ...any) error
}

func (r *PostgresMarketRepo) encryptSecret(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if r.cipher == nil {
		return "", ErrSecretKeyMissing
	}
	return r.cipher.EncryptIfPlain(plain)
}

func (r *PostgresMarketRepo) decryptSecret(val string) (string, error) {
	if val == "" {
		return "", nil
	}
	if r.cipher == nil {
		return "", ErrSecretKeyMissing
	}
	plain, _, err := r.cipher.DecryptCompat(val)
	return plain, err
}

func initMarketIDAndTimes(id *string, prefix string, createdAt, updatedAt *time.Time) {
	if strings.TrimSpace(*id) == "" {
		*id = prefix + "-" + uuid.NewString()[:8]
	}
	now := time.Now().UTC()
	if createdAt.IsZero() {
		*createdAt = now
	}
	*updatedAt = now
}

func defaultString(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return strings.TrimSpace(val)
}

func defaultJSONObject(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(trimmed)
}

func nullTimePtr(nt sql.NullTime) *time.Time {
	if !nt.Valid {
		return nil
	}
	t := nt.Time.UTC()
	return &t
}

func normalizeLimit(limit int) int {
	if limit <= 0 || limit > 200 {
		return 50
	}
	return limit
}

func queryMarketList[T any](ctx context.Context, r *PostgresMarketRepo, query string, args []any, scan func(rowScanner) (*T, error)) ([]T, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx, query, args...)
	if err != nil {
		return []T{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]T, 0)
	for rows.Next() {
		item, serr := scan(rows)
		if serr != nil {
			return []T{}, serr
		}
		out = append(out, *item)
	}
	return out, wrapDBError(rows.Err())
}

func queryMarketOne[T any](ctx context.Context, r *PostgresMarketRepo, query string, args []any, scan func(rowScanner) (*T, error)) (*T, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scan(r.pg.DB().QueryRowContext(qCtx, query, args...))
}

func (r *PostgresMarketRepo) execMarket(ctx context.Context, checkRows bool, query string, args ...any) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, query, args...)
	if checkRows {
		return checkRowsAffected(res, err)
	}
	return wrapDBError(err)
}

func (r *PostgresMarketRepo) deleteByID(ctx context.Context, table, id string) error {
	return r.execMarket(ctx, true, `DELETE FROM `+table+` WHERE id = $1`, strings.TrimSpace(id))
}

func escapeLikePattern(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func decodeJSONStringSlice(raw, field string, dst *[]string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed != "" && trimmed != "null" {
		if err := json.Unmarshal([]byte(trimmed), dst); err != nil {
			return fmt.Errorf("decode %s: %w", field, err)
		}
	}
	if *dst == nil {
		*dst = []string{}
	}
	return nil
}

func (r *PostgresMarketRepo) ListApps(ctx context.Context, filter MarketAppFilter) ([]MarketApp, int, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	where := make([]string, 0, 3)
	args := make([]any, 0, 5)
	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		args = append(args, "%"+escapeLikePattern(strings.ToLower(kw))+"%")
		idx := len(args)
		where = append(where, fmt.Sprintf("(LOWER(slug) LIKE $%d ESCAPE '\\' OR LOWER(name) LIKE $%d ESCAPE '\\' OR LOWER(display_name) LIKE $%d ESCAPE '\\' OR LOWER(description) LIKE $%d ESCAPE '\\')", idx, idx, idx, idx))
	}
	if cat := strings.TrimSpace(filter.Category); cat != "" {
		args = append(args, cat)
		where = append(where, fmt.Sprintf("category = $%d", len(args)))
	}
	if st := strings.TrimSpace(filter.Status); st != "" {
		args = append(args, st)
		where = append(where, fmt.Sprintf("status = $%d", len(args)))
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := r.pg.DB().QueryRowContext(qCtx, "SELECT COUNT(1) FROM market_apps"+whereSQL, args...).Scan(&total); err != nil {
		return []MarketApp{}, 0, wrapDBError(err)
	}

	page, pageSize := normalizePage(filter.Page, filter.PageSize)
	listArgs := append(append([]any{}, args...), pageSize, (page-1)*pageSize)
	query := fmt.Sprintf("SELECT %s FROM market_apps%s ORDER BY updated_at DESC, id ASC LIMIT $%d OFFSET $%d", colsMarketApps, whereSQL, len(listArgs)-1, len(listArgs))
	items, err := queryMarketList(qCtx, r, query, listArgs, scanMarketApp)
	return items, total, err
}

func (r *PostgresMarketRepo) GetApp(ctx context.Context, id string) (*MarketApp, error) {
	return queryMarketOne(ctx, r, "SELECT "+colsMarketApps+" FROM market_apps WHERE id = $1", []any{strings.TrimSpace(id)}, scanMarketApp)
}
func (r *PostgresMarketRepo) GetAppBySlug(ctx context.Context, slug string) (*MarketApp, error) {
	return queryMarketOne(ctx, r, "SELECT "+colsMarketApps+" FROM market_apps WHERE slug = $1", []any{strings.TrimSpace(slug)}, scanMarketApp)
}
func (r *PostgresMarketRepo) DeleteApp(ctx context.Context, id string) error {
	return r.deleteByID(ctx, "market_apps", id)
}
func (r *PostgresMarketRepo) ListChartVersions(ctx context.Context, appID string) ([]MarketChartVersion, error) {
	return queryMarketList(ctx, r, "SELECT "+colsChartVersions+" FROM market_chart_versions WHERE app_id = $1 ORDER BY created_at DESC, id ASC", []any{strings.TrimSpace(appID)}, scanChartVersion)
}
func (r *PostgresMarketRepo) GetChartVersion(ctx context.Context, id string) (*MarketChartVersion, error) {
	return queryMarketOne(ctx, r, "SELECT "+colsChartVersions+" FROM market_chart_versions WHERE id = $1", []any{strings.TrimSpace(id)}, scanChartVersion)
}
func (r *PostgresMarketRepo) DeleteChartVersion(ctx context.Context, id string) error {
	return r.deleteByID(ctx, "market_chart_versions", id)
}
func (r *PostgresMarketRepo) ListUploadBundles(ctx context.Context, limit int) ([]MarketUploadBundle, error) {
	return queryMarketList(ctx, r, "SELECT "+colsUploadBundles+" FROM market_upload_bundles ORDER BY created_at DESC, id ASC LIMIT $1", []any{normalizeLimit(limit)}, scanUploadBundle)
}
func (r *PostgresMarketRepo) GetUploadBundle(ctx context.Context, id string) (*MarketUploadBundle, error) {
	return queryMarketOne(ctx, r, "SELECT "+colsUploadBundles+" FROM market_upload_bundles WHERE id = $1", []any{strings.TrimSpace(id)}, scanUploadBundle)
}
func (r *PostgresMarketRepo) DeleteUploadBundle(ctx context.Context, id string) error {
	return r.deleteByID(ctx, "market_upload_bundles", id)
}

func scanMarketApp(s rowScanner) (*MarketApp, error) {
	var a MarketApp
	var labelsRaw string
	if err := s.Scan(
		&a.ID, &a.Slug, &a.Name, &a.DisplayName, &a.Category, &a.Description, &a.IconURL, &a.HomeURL,
		&a.SourceType, &a.RuntimeType, &a.LatestVersion, &a.DefaultNamespace, &labelsRaw, &a.Status, &a.CreatedBy, &a.CreatedAt, &a.UpdatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	a.RuntimeType = defaultString(a.RuntimeType, "k8s")
	if err := decodeJSONStringSlice(labelsRaw, "labels_json", &a.Labels); err != nil {
		return nil, err
	}
	return &a, nil
}

func (r *PostgresMarketRepo) UpsertApp(ctx context.Context, app *MarketApp) error {
	if app == nil || strings.TrimSpace(app.Slug) == "" || strings.TrimSpace(app.Name) == "" {
		return fmt.Errorf("%w: app slug and name are required", ErrValidation)
	}
	initMarketIDAndTimes(&app.ID, "mapp", &app.CreatedAt, &app.UpdatedAt)
	app.SourceType = defaultString(app.SourceType, "upload")
	app.RuntimeType = defaultString(app.RuntimeType, "k8s")
	app.Status = defaultString(app.Status, "active")
	if app.Labels == nil {
		app.Labels = []string{}
	}
	labelsBytes, err := json.Marshal(app.Labels)
	if err != nil {
		return fmt.Errorf("%w: invalid labels: %v", ErrValidation, err)
	}

	return r.execMarket(ctx, false,
		`INSERT INTO market_apps (`+colsMarketApps+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		 ON CONFLICT (id) DO UPDATE SET slug=EXCLUDED.slug, name=EXCLUDED.name, display_name=EXCLUDED.display_name, category=EXCLUDED.category, description=EXCLUDED.description, icon_url=EXCLUDED.icon_url, home_url=EXCLUDED.home_url, source_type=EXCLUDED.source_type, runtime_type=EXCLUDED.runtime_type, latest_version=EXCLUDED.latest_version, default_namespace=EXCLUDED.default_namespace, labels_json=EXCLUDED.labels_json, status=EXCLUDED.status, updated_at=EXCLUDED.updated_at`,
		app.ID, strings.TrimSpace(app.Slug), strings.TrimSpace(app.Name), strings.TrimSpace(app.DisplayName), strings.TrimSpace(app.Category), app.Description, strings.TrimSpace(app.IconURL), strings.TrimSpace(app.HomeURL), app.SourceType, app.RuntimeType, strings.TrimSpace(app.LatestVersion), strings.TrimSpace(app.DefaultNamespace), string(labelsBytes), app.Status, strings.TrimSpace(app.CreatedBy), app.CreatedAt.UTC(), app.UpdatedAt.UTC(),
	)
}

func scanUploadBundle(s rowScanner) (*MarketUploadBundle, error) {
	var b MarketUploadBundle
	var manifestRaw string
	var heartbeat, rawCleaned, completed sql.NullTime
	if err := s.Scan(
		&b.ID, &b.FileName, &b.FileSize, &b.SHA256, &b.ObjectKey, &b.Status,
		&b.ParseStage, &b.ProgressPct, &b.OwnerPod, &heartbeat,
		&manifestRaw, &b.ErrorText, &b.UploadedBy, &rawCleaned, &b.CreatedAt, &b.UpdatedAt, &completed,
	); err != nil {
		return nil, wrapDBError(err)
	}
	b.HeartbeatAt = nullTimePtr(heartbeat)
	b.Manifest = defaultJSONObject(json.RawMessage(manifestRaw))
	b.RawObjectCleanedAt = nullTimePtr(rawCleaned)
	b.CompletedAt = nullTimePtr(completed)
	return &b, nil
}

func (r *PostgresMarketRepo) UpsertUploadBundle(ctx context.Context, b *MarketUploadBundle) error {
	if b == nil || strings.TrimSpace(b.FileName) == "" {
		return fmt.Errorf("%w: bundle file_name is required", ErrValidation)
	}
	initMarketIDAndTimes(&b.ID, "mbdl", &b.CreatedAt, &b.UpdatedAt)
	b.Status = defaultString(b.Status, "pending")
	b.Manifest = defaultJSONObject(b.Manifest)

	return r.execMarket(ctx, false,
		`INSERT INTO market_upload_bundles (`+colsUploadBundles+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		 ON CONFLICT (id) DO UPDATE SET file_name=EXCLUDED.file_name, file_size=EXCLUDED.file_size, sha256=EXCLUDED.sha256, object_key=EXCLUDED.object_key, status=EXCLUDED.status, parse_stage=EXCLUDED.parse_stage, progress_pct=EXCLUDED.progress_pct, owner_pod=EXCLUDED.owner_pod, heartbeat_at=EXCLUDED.heartbeat_at, manifest_json=EXCLUDED.manifest_json, error_text=EXCLUDED.error_text, raw_object_cleaned_at=COALESCE(EXCLUDED.raw_object_cleaned_at, market_upload_bundles.raw_object_cleaned_at), updated_at=EXCLUDED.updated_at, completed_at=EXCLUDED.completed_at`,
		b.ID, strings.TrimSpace(b.FileName), b.FileSize, strings.TrimSpace(b.SHA256), strings.TrimSpace(b.ObjectKey),
		b.Status, strings.TrimSpace(b.ParseStage), b.ProgressPct, strings.TrimSpace(b.OwnerPod), b.HeartbeatAt,
		string(b.Manifest), b.ErrorText, strings.TrimSpace(b.UploadedBy), b.RawObjectCleanedAt,
		b.CreatedAt.UTC(), b.UpdatedAt.UTC(), b.CompletedAt,
	)
}

func (r *PostgresMarketRepo) ListUploadSessions(ctx context.Context, status string, limit int) ([]MarketUploadSession, error) {
	query := "SELECT " + colsUploadSessions + " FROM market_upload_sessions"
	args := make([]any, 0, 2)
	if st := strings.TrimSpace(status); st != "" {
		args = append(args, st)
		query += " WHERE status = $1"
	}
	args = append(args, normalizeLimit(limit))
	query += fmt.Sprintf(" ORDER BY updated_at DESC, id ASC LIMIT $%d", len(args))
	return queryMarketList(ctx, r, query, args, scanUploadSession)
}

func (r *PostgresMarketRepo) ListExpiredUploadSessions(ctx context.Context, now time.Time, limit int) ([]MarketUploadSession, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	query := "SELECT " + colsUploadSessions + " FROM market_upload_sessions WHERE status IN ('active', 'assembling') AND expires_at IS NOT NULL AND expires_at < $1 ORDER BY expires_at ASC, id ASC LIMIT $2"
	return queryMarketList(ctx, r, query, []any{now.UTC(), normalizeLimit(limit)}, scanUploadSession)
}

func (r *PostgresMarketRepo) GetUploadSession(ctx context.Context, id string) (*MarketUploadSession, error) {
	return queryMarketOne(ctx, r, "SELECT "+colsUploadSessions+" FROM market_upload_sessions WHERE id = $1", []any{strings.TrimSpace(id)}, scanUploadSession)
}

func scanUploadSession(sc rowScanner) (*MarketUploadSession, error) {
	var s MarketUploadSession
	var partsRaw string
	var expires sql.NullTime
	if err := sc.Scan(
		&s.ID, &s.BundleID, &s.FileName, &s.TotalSize, &s.ChunkSize, &s.TotalParts, &partsRaw,
		&s.UploadedBytes, &s.SHA256, &s.StagingPrefix, &s.TargetObjectKey, &s.Status, &s.ErrorText,
		&s.CreatedBy, &expires, &s.CreatedAt, &s.UpdatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	if trimmed := strings.TrimSpace(partsRaw); trimmed != "" && trimmed != "null" {
		if err := json.Unmarshal([]byte(trimmed), &s.UploadedParts); err != nil {
			return nil, fmt.Errorf("decode uploaded_parts_json: %w", err)
		}
	}
	if s.UploadedParts == nil {
		s.UploadedParts = []MarketUploadPart{}
	}
	s.ExpiresAt = nullTimePtr(expires)
	return &s, nil
}

func (r *PostgresMarketRepo) UpsertUploadSession(ctx context.Context, s *MarketUploadSession) error {
	if s == nil || strings.TrimSpace(s.FileName) == "" {
		return fmt.Errorf("%w: upload session file_name is required", ErrValidation)
	}
	initMarketIDAndTimes(&s.ID, "mups", &s.CreatedAt, &s.UpdatedAt)
	s.Status = defaultString(s.Status, "active")
	if s.UploadedParts == nil {
		s.UploadedParts = []MarketUploadPart{}
	}
	partsBytes, err := json.Marshal(s.UploadedParts)
	if err != nil {
		return fmt.Errorf("%w: invalid uploaded_parts: %v", ErrValidation, err)
	}

	return r.execMarket(ctx, false,
		`INSERT INTO market_upload_sessions (`+colsUploadSessions+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		 ON CONFLICT (id) DO UPDATE SET bundle_id=EXCLUDED.bundle_id, file_name=EXCLUDED.file_name, total_size=EXCLUDED.total_size, chunk_size=EXCLUDED.chunk_size, total_parts=EXCLUDED.total_parts, uploaded_parts_json=EXCLUDED.uploaded_parts_json, uploaded_bytes=EXCLUDED.uploaded_bytes, sha256=EXCLUDED.sha256, staging_prefix=EXCLUDED.staging_prefix, target_object_key=EXCLUDED.target_object_key, status=EXCLUDED.status, error_text=EXCLUDED.error_text, expires_at=EXCLUDED.expires_at, updated_at=EXCLUDED.updated_at`,
		s.ID, strings.TrimSpace(s.BundleID), strings.TrimSpace(s.FileName), s.TotalSize, s.ChunkSize, s.TotalParts,
		string(partsBytes), s.UploadedBytes, strings.TrimSpace(s.SHA256), strings.TrimSpace(s.StagingPrefix),
		strings.TrimSpace(s.TargetObjectKey), s.Status, s.ErrorText, strings.TrimSpace(s.CreatedBy),
		s.ExpiresAt, s.CreatedAt.UTC(), s.UpdatedAt.UTC(),
	)
}

func (r *PostgresMarketRepo) DeleteUploadSession(ctx context.Context, id string) error {
	return r.deleteByID(ctx, "market_upload_sessions", id)
}
func (r *PostgresMarketRepo) ListClusterRegistries(ctx context.Context, cluster string) ([]ClusterRegistry, error) {
	query, args := "SELECT "+colsClusterRegistries+" FROM cluster_registries", make([]any, 0, 1)
	if c := strings.TrimSpace(cluster); c != "" {
		args = append(args, c)
		query += " WHERE cluster = $1"
	}
	return queryMarketList(ctx, r, query+" ORDER BY is_default DESC, cluster ASC, name ASC", args, r.scanClusterRegistry)
}
func (r *PostgresMarketRepo) GetClusterRegistry(ctx context.Context, id string) (*ClusterRegistry, error) {
	return queryMarketOne(ctx, r, "SELECT "+colsClusterRegistries+" FROM cluster_registries WHERE id = $1", []any{strings.TrimSpace(id)}, r.scanClusterRegistry)
}
func (r *PostgresMarketRepo) GetDefaultClusterRegistry(ctx context.Context, cluster string) (*ClusterRegistry, error) {
	c := strings.TrimSpace(cluster)
	return queryMarketOne(ctx, r, "SELECT "+colsClusterRegistries+" FROM cluster_registries WHERE cluster IN ($1, '', '*') ORDER BY CASE WHEN cluster = $1 THEN 0 ELSE 1 END, is_default DESC, updated_at DESC LIMIT 1", []any{c}, r.scanClusterRegistry)
}
func (r *PostgresMarketRepo) DeleteClusterRegistry(ctx context.Context, id string) error {
	return r.deleteByID(ctx, "cluster_registries", id)
}
func (r *PostgresMarketRepo) DeleteReleaseBinding(ctx context.Context, id string) error {
	return r.deleteByID(ctx, "market_release_bindings", id)
}
func (r *PostgresMarketRepo) GetReleaseBinding(ctx context.Context, id string) (*MarketReleaseBinding, error) {
	return queryMarketOne(ctx, r, "SELECT "+colsReleaseBindings+" FROM market_release_bindings WHERE id = $1", []any{strings.TrimSpace(id)}, scanReleaseBinding)
}
func (r *PostgresMarketRepo) GetReleaseBindingByKey(ctx context.Context, cluster, namespace, releaseName string) (*MarketReleaseBinding, error) {
	return queryMarketOne(ctx, r, "SELECT "+colsReleaseBindings+" FROM market_release_bindings WHERE cluster = $1 AND namespace = $2 AND release_name = $3", []any{strings.TrimSpace(cluster), strings.TrimSpace(namespace), strings.TrimSpace(releaseName)}, scanReleaseBinding)
}
func (r *PostgresMarketRepo) GetReleaseTask(ctx context.Context, id string) (*MarketReleaseTask, error) {
	return queryMarketOne(ctx, r, "SELECT "+colsReleaseTasks+" FROM market_release_tasks WHERE id = $1", []any{strings.TrimSpace(id)}, scanReleaseTask)
}

func (r *PostgresMarketRepo) scanClusterRegistry(s rowScanner) (*ClusterRegistry, error) {
	var reg ClusterRegistry
	var pwEnc string
	var checked sql.NullTime
	if err := s.Scan(
		&reg.ID, &reg.Cluster, &reg.Name, &reg.RegistryType, &reg.Endpoint, &reg.Project,
		&reg.Username, &pwEnc, &reg.InsecureTLS, &reg.CACertPEM, &reg.HostAliasIP,
		&reg.IsDefault, &reg.Status, &checked, &reg.LastError, &reg.CreatedAt, &reg.UpdatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	var err error
	if reg.Password, err = r.decryptSecret(pwEnc); err != nil {
		return nil, err
	}
	reg.HasPassword = reg.Password != ""
	reg.LastCheckedAt = nullTimePtr(checked)
	return &reg, nil
}

func (r *PostgresMarketRepo) UpsertClusterRegistry(ctx context.Context, reg *ClusterRegistry) error {
	if reg == nil || strings.TrimSpace(reg.Name) == "" || strings.TrimSpace(reg.Endpoint) == "" {
		return fmt.Errorf("%w: registry name and endpoint are required", ErrValidation)
	}
	initMarketIDAndTimes(&reg.ID, "creg", &reg.CreatedAt, &reg.UpdatedAt)
	reg.RegistryType = defaultString(reg.RegistryType, "harbor")
	reg.Project = defaultString(reg.Project, "kubernetes")
	reg.Status = defaultString(reg.Status, "unknown")

	pwEnc, err := r.encryptSecret(reg.Password)
	if err != nil {
		return err
	}
	replacePassword := reg.Password != "" || reg.ClearPassword

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return wrapDBError(err)
	}
	defer func() { _ = tx.Rollback() }()

	if reg.IsDefault {
		if _, err := tx.ExecContext(qCtx,
			`UPDATE cluster_registries SET is_default = FALSE, updated_at = $1 WHERE cluster = $2 AND id <> $3 AND is_default = TRUE`,
			reg.UpdatedAt.UTC(), strings.TrimSpace(reg.Cluster), reg.ID,
		); err != nil {
			return wrapDBError(err)
		}
	}
	_, err = tx.ExecContext(qCtx,
		`INSERT INTO cluster_registries (`+colsClusterRegistries+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		 ON CONFLICT (id) DO UPDATE SET cluster=EXCLUDED.cluster, name=EXCLUDED.name, registry_type=EXCLUDED.registry_type, endpoint=EXCLUDED.endpoint, project=EXCLUDED.project, username=EXCLUDED.username, password_enc=CASE WHEN $18 THEN EXCLUDED.password_enc ELSE cluster_registries.password_enc END, insecure_tls=EXCLUDED.insecure_tls, ca_cert_pem=EXCLUDED.ca_cert_pem, host_alias_ip=EXCLUDED.host_alias_ip, is_default=EXCLUDED.is_default, status=EXCLUDED.status, last_checked_at=EXCLUDED.last_checked_at, last_error=EXCLUDED.last_error, updated_at=EXCLUDED.updated_at`,
		reg.ID, strings.TrimSpace(reg.Cluster), strings.TrimSpace(reg.Name), reg.RegistryType,
		strings.TrimSpace(reg.Endpoint), reg.Project, strings.TrimSpace(reg.Username),
		pwEnc, reg.InsecureTLS, reg.CACertPEM, strings.TrimSpace(reg.HostAliasIP),
		reg.IsDefault, reg.Status, reg.LastCheckedAt, reg.LastError,
		reg.CreatedAt.UTC(), reg.UpdatedAt.UTC(), replacePassword,
	)
	if err != nil {
		return wrapDBError(err)
	}
	if err := tx.Commit(); err != nil {
		return wrapDBError(err)
	}
	if reg.Password != "" {
		reg.HasPassword = true
	} else if reg.ClearPassword {
		reg.HasPassword = false
	}
	return nil
}

func (r *PostgresMarketRepo) UpdateClusterRegistryHealth(ctx context.Context, id, status, lastError string, checkedAt time.Time) error {
	if checkedAt.IsZero() {
		checkedAt = time.Now().UTC()
	}
	return r.execMarket(ctx, true,
		`UPDATE cluster_registries SET status=$1, last_error=$2, last_checked_at=$3, updated_at=$4 WHERE id=$5`,
		strings.TrimSpace(status), lastError, checkedAt.UTC(), time.Now().UTC(), strings.TrimSpace(id),
	)
}

func appendWhereEq(where *[]string, args *[]any, col, val string) {
	if trimmed := strings.TrimSpace(val); trimmed != "" {
		*args = append(*args, trimmed)
		*where = append(*where, fmt.Sprintf("%s = $%d", col, len(*args)))
	}
}

func (r *PostgresMarketRepo) ListImageSyncRecords(ctx context.Context, chartVersionID, registryID string) ([]MarketImageSyncRecord, error) {
	var where []string
	var args []any
	appendWhereEq(&where, &args, "chart_version_id", chartVersionID)
	appendWhereEq(&where, &args, "registry_id", registryID)
	query := "SELECT " + colsImageSyncRecords + " FROM market_image_sync_records"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	return queryMarketList(ctx, r, query+" ORDER BY updated_at DESC, id ASC", args, scanImageSyncRecord)
}

func scanImageSyncRecord(s rowScanner) (*MarketImageSyncRecord, error) {
	var rec MarketImageSyncRecord
	var syncedAt sql.NullTime
	if err := s.Scan(&rec.ID, &rec.ArtifactID, &rec.ChartVersionID, &rec.RegistryID, &rec.Cluster, &rec.TargetImage, &rec.Digest, &rec.Status, &rec.ProgressPct, &rec.ErrorText, &syncedAt, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
		return nil, wrapDBError(err)
	}
	rec.SyncedAt = nullTimePtr(syncedAt)
	return &rec, nil
}

func (r *PostgresMarketRepo) UpsertImageSyncRecord(ctx context.Context, rec *MarketImageSyncRecord) error {
	if rec == nil || strings.TrimSpace(rec.ArtifactID) == "" || strings.TrimSpace(rec.RegistryID) == "" || strings.TrimSpace(rec.TargetImage) == "" {
		return fmt.Errorf("%w: artifact_id, registry_id and target_image are required", ErrValidation)
	}
	initMarketIDAndTimes(&rec.ID, "misr", &rec.CreatedAt, &rec.UpdatedAt)
	rec.Status = defaultString(rec.Status, "pending")
	return r.execMarket(ctx, false,
		`INSERT INTO market_image_sync_records (`+colsImageSyncRecords+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		 ON CONFLICT (artifact_id, registry_id) DO UPDATE SET chart_version_id=EXCLUDED.chart_version_id, cluster=EXCLUDED.cluster, target_image=EXCLUDED.target_image, digest=EXCLUDED.digest, status=EXCLUDED.status, progress_pct=EXCLUDED.progress_pct, error_text=EXCLUDED.error_text, synced_at=EXCLUDED.synced_at, updated_at=EXCLUDED.updated_at`,
		rec.ID, strings.TrimSpace(rec.ArtifactID), strings.TrimSpace(rec.ChartVersionID), strings.TrimSpace(rec.RegistryID), strings.TrimSpace(rec.Cluster), strings.TrimSpace(rec.TargetImage), strings.TrimSpace(rec.Digest), rec.Status, rec.ProgressPct, rec.ErrorText, rec.SyncedAt, rec.CreatedAt.UTC(), rec.UpdatedAt.UTC(),
	)
}

func (r *PostgresMarketRepo) ListReleaseBindings(ctx context.Context, cluster, namespace string) ([]MarketReleaseBinding, error) {
	var where []string
	var args []any
	appendWhereEq(&where, &args, "cluster", cluster)
	appendWhereEq(&where, &args, "namespace", namespace)
	query := "SELECT " + colsReleaseBindings + " FROM market_release_bindings"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	return queryMarketList(ctx, r, query+" ORDER BY updated_at DESC, id ASC", args, scanReleaseBinding)
}

func scanReleaseBinding(s rowScanner) (*MarketReleaseBinding, error) {
	var b MarketReleaseBinding
	if err := s.Scan(&b.ID, &b.Cluster, &b.Namespace, &b.ReleaseName, &b.AppID, &b.ChartVersionID, &b.ChartName, &b.ChartVersion, &b.Variant, &b.RegistryID, &b.ValuesYAML, &b.Revision, &b.Status, &b.LastTaskID, &b.LastError, &b.CreatedBy, &b.CreatedAt, &b.UpdatedAt); err != nil {
		return nil, wrapDBError(err)
	}
	b.Variant = defaultString(b.Variant, "default")
	return &b, nil
}

func (r *PostgresMarketRepo) UpsertReleaseBinding(ctx context.Context, b *MarketReleaseBinding) error {
	if b == nil || strings.TrimSpace(b.Cluster) == "" || strings.TrimSpace(b.Namespace) == "" || strings.TrimSpace(b.ReleaseName) == "" || strings.TrimSpace(b.AppID) == "" {
		return fmt.Errorf("%w: cluster, namespace, release_name and app_id are required", ErrValidation)
	}
	initMarketIDAndTimes(&b.ID, "mrb", &b.CreatedAt, &b.UpdatedAt)
	b.Variant = defaultString(b.Variant, "default")
	b.Status = defaultString(b.Status, "deployed")
	return r.execMarket(ctx, false,
		`INSERT INTO market_release_bindings (`+colsReleaseBindings+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		 ON CONFLICT (cluster, namespace, release_name) DO UPDATE SET app_id=EXCLUDED.app_id, chart_version_id=EXCLUDED.chart_version_id, chart_name=EXCLUDED.chart_name, chart_version=EXCLUDED.chart_version, variant=EXCLUDED.variant, registry_id=EXCLUDED.registry_id, values_yaml=EXCLUDED.values_yaml, revision=EXCLUDED.revision, status=EXCLUDED.status, last_task_id=EXCLUDED.last_task_id, last_error=EXCLUDED.last_error, updated_at=EXCLUDED.updated_at`,
		b.ID, strings.TrimSpace(b.Cluster), strings.TrimSpace(b.Namespace), strings.TrimSpace(b.ReleaseName), strings.TrimSpace(b.AppID), strings.TrimSpace(b.ChartVersionID), strings.TrimSpace(b.ChartName), strings.TrimSpace(b.ChartVersion), b.Variant, strings.TrimSpace(b.RegistryID), b.ValuesYAML, b.Revision, b.Status, strings.TrimSpace(b.LastTaskID), b.LastError, strings.TrimSpace(b.CreatedBy), b.CreatedAt.UTC(), b.UpdatedAt.UTC(),
	)
}

func (r *PostgresMarketRepo) ListReleaseTasks(ctx context.Context, cluster, namespace, releaseName string, limit int) ([]MarketReleaseTask, error) {
	var where []string
	var args []any
	appendWhereEq(&where, &args, "cluster", cluster)
	appendWhereEq(&where, &args, "namespace", namespace)
	appendWhereEq(&where, &args, "release_name", releaseName)
	query := "SELECT " + colsReleaseTasks + " FROM market_release_tasks"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, normalizeLimit(limit))
	return queryMarketList(ctx, r, query+fmt.Sprintf(" ORDER BY created_at DESC, id ASC LIMIT $%d", len(args)), args, scanReleaseTask)
}

func scanReleaseTask(s rowScanner) (*MarketReleaseTask, error) {
	var t MarketReleaseTask
	var heartbeat, started, finished sql.NullTime
	if err := s.Scan(
		&t.ID, &t.BindingID, &t.Cluster, &t.Namespace, &t.ReleaseName, &t.AppID, &t.ChartVersionID,
		&t.TargetVersion, &t.Action, &t.Status, &t.ValuesYAML, &t.Revision, &t.LogText, &t.ErrorText,
		&t.OperatorID, &t.OperatorName, &t.OwnerPod, &heartbeat, &started, &finished, &t.CreatedAt, &t.UpdatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	t.HeartbeatAt = nullTimePtr(heartbeat)
	t.StartedAt = nullTimePtr(started)
	t.FinishedAt = nullTimePtr(finished)
	return &t, nil
}

func isValidReleaseTaskStatus(st string) bool {
	switch st {
	case "pending", "queued", "running", "succeeded", "failed", "cancelled":
		return true
	default:
		return false
	}
}

func (r *PostgresMarketRepo) CreateReleaseTask(ctx context.Context, t *MarketReleaseTask) error {
	if t == nil || strings.TrimSpace(t.Cluster) == "" || strings.TrimSpace(t.Namespace) == "" || strings.TrimSpace(t.ReleaseName) == "" || strings.TrimSpace(t.Action) == "" {
		return fmt.Errorf("%w: cluster, namespace, release_name and action are required", ErrValidation)
	}
	initMarketIDAndTimes(&t.ID, "mrt", &t.CreatedAt, &t.UpdatedAt)
	t.Status = defaultString(t.Status, "pending")
	if !isValidReleaseTaskStatus(t.Status) {
		return fmt.Errorf("%w: invalid release task status %q", ErrValidation, t.Status)
	}
	return r.execMarket(ctx, false,
		`INSERT INTO market_release_tasks (`+colsReleaseTasks+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)`,
		t.ID, strings.TrimSpace(t.BindingID), strings.TrimSpace(t.Cluster), strings.TrimSpace(t.Namespace), strings.TrimSpace(t.ReleaseName), strings.TrimSpace(t.AppID), strings.TrimSpace(t.ChartVersionID), strings.TrimSpace(t.TargetVersion), strings.TrimSpace(t.Action), t.Status, t.ValuesYAML, t.Revision, t.LogText, t.ErrorText, strings.TrimSpace(t.OperatorID), strings.TrimSpace(t.OperatorName), strings.TrimSpace(t.OwnerPod), t.HeartbeatAt, t.StartedAt, t.FinishedAt, t.CreatedAt.UTC(), t.UpdatedAt.UTC(),
	)
}

func (r *PostgresMarketRepo) UpdateReleaseTask(ctx context.Context, t *MarketReleaseTask) error {
	if t == nil || strings.TrimSpace(t.ID) == "" {
		return fmt.Errorf("%w: release task id is required", ErrValidation)
	}
	st := strings.TrimSpace(t.Status)
	if !isValidReleaseTaskStatus(st) {
		return fmt.Errorf("%w: invalid release task status %q", ErrValidation, t.Status)
	}
	t.UpdatedAt = time.Now().UTC()
	return r.execMarket(ctx, true,
		`UPDATE market_release_tasks SET binding_id=$1, status=$2, revision=$3, log_text=$4, error_text=$5, owner_pod=$6, heartbeat_at=$7, started_at=$8, finished_at=$9, updated_at=$10 WHERE id=$11`,
		strings.TrimSpace(t.BindingID), st, t.Revision, t.LogText, t.ErrorText, strings.TrimSpace(t.OwnerPod), t.HeartbeatAt, t.StartedAt, t.FinishedAt, t.UpdatedAt.UTC(), strings.TrimSpace(t.ID),
	)
}

func (r *PostgresMarketRepo) TouchReleaseTaskHeartbeat(ctx context.Context, id, ownerPod string) error {
	trimmedID := strings.TrimSpace(id)
	if trimmedID == "" {
		return fmt.Errorf("%w: release task id is required", ErrValidation)
	}
	pod := strings.TrimSpace(ownerPod)
	now := time.Now().UTC()
	return r.execMarket(ctx, true,
		`UPDATE market_release_tasks SET owner_pod = CASE WHEN $1 <> '' THEN $1 ELSE owner_pod END, heartbeat_at = $2, updated_at = $2 WHERE id = $3 AND status IN ('pending', 'queued', 'running') AND (owner_pod = '' OR $1 = '' OR owner_pod = $1)`,
		pod, now, trimmedID,
	)
}
