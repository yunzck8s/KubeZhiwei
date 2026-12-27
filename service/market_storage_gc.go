package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/wonderivan/logger"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

const (
	// PlatformKVKeyMarketStorageSettings 存储应用市场镜像与离线包留存策略配置（platform_kv_configs）
	PlatformKVKeyMarketStorageSettings = "market_storage_settings"
	// PlatformKVKeyMarketStorageLastGC 记录最近一次应用市场存储 GC 执行摘要（platform_kv_configs）
	PlatformKVKeyMarketStorageLastGC = "market_storage_last_gc"

	marketStorageGCLockTTL    = 10 * time.Minute
	marketStorageOrphanMaxAge = 24 * time.Hour
)

// MarketStorageSettings 描述应用市场对象存储留存与垃圾回收策略。
type MarketStorageSettings struct {
	ImageRetentionDays      int    `json:"image_retention_days"`
	RawBundleRetentionHours int    `json:"raw_bundle_retention_hours"`
	GCIntervalHours         int    `json:"gc_interval_hours"`
	QuotaWarnGiB            int    `json:"quota_warn_gib"`
	RetentionClockMode      string `json:"retention_clock_mode"`
	ProtectUnsyncedImages   bool   `json:"protect_unsynced_images"`
	ProtectToolImages       bool   `json:"protect_tool_images"`
	RawBundleCleanupMode    string `json:"raw_bundle_cleanup_mode"`
	AutoCleanupRawBundles   bool   `json:"auto_cleanup_raw_bundles"`
	UpdatedAt               string `json:"updated_at,omitempty"`
	UpdatedBy               string `json:"updated_by,omitempty"`
}

// MarketStorageSettingsUpdateRequest 更新应用市场存储留存策略的请求体（支持部分字段更新）。
type MarketStorageSettingsUpdateRequest struct {
	ImageRetentionDays      *int    `json:"image_retention_days,omitempty"`
	RawBundleRetentionHours *int    `json:"raw_bundle_retention_hours,omitempty"`
	GCIntervalHours         *int    `json:"gc_interval_hours,omitempty"`
	QuotaWarnGiB            *int    `json:"quota_warn_gib,omitempty"`
	RetentionClockMode      *string `json:"retention_clock_mode,omitempty"`
	ProtectUnsyncedImages   *bool   `json:"protect_unsynced_images,omitempty"`
	ProtectToolImages       *bool   `json:"protect_tool_images,omitempty"`
	RawBundleCleanupMode    *string `json:"raw_bundle_cleanup_mode,omitempty"`
	AutoCleanupRawBundles   *bool   `json:"auto_cleanup_raw_bundles,omitempty"`
}

type marketStorageSettingsJSON struct {
	ImageRetentionDays      *int    `json:"image_retention_days"`
	RawBundleRetentionHours *int    `json:"raw_bundle_retention_hours"`
	GCIntervalHours         *int    `json:"gc_interval_hours"`
	QuotaWarnGiB            *int    `json:"quota_warn_gib"`
	RetentionClockMode      *string `json:"retention_clock_mode"`
	ProtectUnsyncedImages   *bool   `json:"protect_unsynced_images"`
	ProtectToolImages       *bool   `json:"protect_tool_images"`
	RawBundleCleanupMode    *string `json:"raw_bundle_cleanup_mode"`
	AutoCleanupRawBundles   *bool   `json:"auto_cleanup_raw_bundles"`
	UpdatedAt               string  `json:"updated_at,omitempty"`
	UpdatedBy               string  `json:"updated_by,omitempty"`
}

// MarketStorageBreakdown 按对象前缀与保护状态统计存储用量明细。
type MarketStorageBreakdown struct {
	ImageArchivesBytes     int64 `json:"image_archives_bytes"`
	ImageArchiveCount      int   `json:"image_archive_count"`
	PinnedArchivesBytes    int64 `json:"pinned_archives_bytes"`
	PinnedArchiveCount     int   `json:"pinned_archive_count"`
	EvictedImageCount      int   `json:"evicted_image_count"`
	ChartsBytes            int64 `json:"charts_bytes"`
	ChartCount             int   `json:"chart_count"`
	StackBytes             int64 `json:"stack_bytes"`
	RawBundlesBytes        int64 `json:"raw_bundles_bytes"`
	RawBundleCount         int   `json:"raw_bundle_count"`
	PendingRawCleanupBytes int64 `json:"pending_raw_cleanup_bytes"`
	StagingBytes           int64 `json:"staging_bytes"`
	TotalBytes             int64 `json:"total_bytes"`
}

// MarketStorageGCRecord 记录最近一次 GC 运行结果摘要。
type MarketStorageGCRecord struct {
	RunAt                 string   `json:"run_at"`
	StartedAt             string   `json:"started_at,omitempty"`
	FinishedAt            string   `json:"finished_at,omitempty"`
	DryRun                bool     `json:"dry_run"`
	TriggeredBy           string   `json:"triggered_by,omitempty"`
	Operator              string   `json:"operator,omitempty"`
	EvictedArchives       int      `json:"evicted_archives"`
	EvictedImages         int      `json:"evicted_images"`
	CleanedRawBundles     int      `json:"cleaned_raw_bundles"`
	CleanedOrphanObjects  int      `json:"cleaned_orphan_objects"`
	CleanedStagingObjects int      `json:"cleaned_staging_objects"`
	FreedBytes            int64    `json:"freed_bytes"`
	SkippedLocked         int      `json:"skipped_locked"`
	SkippedUnsynced       int      `json:"skipped_unsynced"`
	Errors                []string `json:"errors"`
}

// MarketStorageOverview 汇总应用市场存储策略、容量分布、可回收估算与最近 GC 状态。
type MarketStorageOverview struct {
	Settings            MarketStorageSettings  `json:"settings"`
	Bucket              string                 `json:"bucket"`
	TotalBytes          int64                  `json:"total_bytes"`
	ImageBytes          int64                  `json:"image_bytes"`
	ChartBytes          int64                  `json:"chart_bytes"`
	StackBytes          int64                  `json:"stack_bytes"`
	RawBundleBytes      int64                  `json:"raw_bundle_bytes"`
	StagingBytes        int64                  `json:"staging_bytes"`
	ImageArchiveCount   int                    `json:"image_archive_count"`
	EvictedArchiveCount int                    `json:"evicted_archive_count"`
	PinnedArchiveCount  int                    `json:"pinned_archive_count"`
	ReclaimableBytes    int64                  `json:"reclaimable_bytes"`
	ReclaimableArchives int                    `json:"reclaimable_archives"`
	QuotaWarnBytes      int64                  `json:"quota_warn_bytes"`
	UsageRatio          float64                `json:"usage_ratio"`
	OverWarnQuota       bool                   `json:"over_warn_quota"`
	Breakdown           MarketStorageBreakdown `json:"breakdown"`
	LastGC              *MarketStorageGCRecord `json:"last_gc"`
}

// MarketStorageGCRequest 触发存储垃圾回收或 Dry-Run 预检的请求参数。
type MarketStorageGCRequest struct {
	DryRun          bool `json:"dry_run"`
	IncludeUnsynced bool `json:"include_unsynced"`
}

// MarketStorageGCCandidate 描述单个候选回收或受保护跳过的存储对象。
type MarketStorageGCCandidate struct {
	Kind          string   `json:"kind"`
	ObjectKey     string   `json:"object_key"`
	AppID         string   `json:"app_id,omitempty"`
	DisplayName   string   `json:"display_name,omitempty"`
	ImageNames    []string `json:"image_names,omitempty"`
	SizeBytes     int64    `json:"size_bytes"`
	ExpiresAt     string   `json:"expires_at,omitempty"`
	LastUsedAt    string   `json:"last_used_at,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	SkippedReason string   `json:"skipped_reason,omitempty"`
}

// MarketStorageGCResult 为存储 GC / Dry-Run 执行结果。
type MarketStorageGCResult struct {
	DryRun                bool                       `json:"dry_run"`
	RunAt                 string                     `json:"run_at"`
	StartedAt             string                     `json:"started_at"`
	FinishedAt            string                     `json:"finished_at"`
	EvictedArchives       int                        `json:"evicted_archives"`
	EvictedImages         int                        `json:"evicted_images"`
	CleanedRawBundles     int                        `json:"cleaned_raw_bundles"`
	CleanedOrphanObjects  int                        `json:"cleaned_orphan_objects"`
	CleanedStagingObjects int                        `json:"cleaned_staging_objects"`
	FreedBytes            int64                      `json:"freed_bytes"`
	SkippedLocked         int                        `json:"skipped_locked"`
	SkippedUnsynced       int                        `json:"skipped_unsynced"`
	Candidates            []MarketStorageGCCandidate `json:"candidates"`
	Skipped               []MarketStorageGCCandidate `json:"skipped"`
	Errors                []string                   `json:"errors"`
}

// MarketImagePinResp 切换镜像归档常驻保护状态的返回结果。
type MarketImagePinResp struct {
	ImageID      string `json:"image_id"`
	TarObjectKey string `json:"tar_object_key"`
	TarStatus    string `json:"tar_status"`
	UpdatedCount int    `json:"updated_count"`
}

// DeleteMarketChartVersionResp 单版本 Chart 删除结果。
type DeleteMarketChartVersionResp struct {
	Deleted          bool `json:"deleted"`
	DeletedImages    int  `json:"deleted_images"`
	DeletedS3Objects int  `json:"deleted_s3_objects"`
}

var (
	marketStorageGCMu   sync.Mutex
	marketPeriodicGCMu  sync.Mutex
	marketLastPeriodicG time.Time
)

func (s *MarketService) kv() store.KVConfigRepository {
	if s != nil && s.kvOverride != nil {
		return s.kvOverride
	}
	if rt := GetHARuntime(); rt != nil {
		return rt.KV
	}
	return nil
}

func defaultMarketStorageSettings() MarketStorageSettings {
	return MarketStorageSettings{
		ImageRetentionDays:      config.EffectiveMarketImageRetentionDays(),
		RawBundleRetentionHours: config.EffectiveMarketRawBundleRetentionHours(),
		GCIntervalHours:         config.EffectiveMarketStorageGCIntervalHours(),
		QuotaWarnGiB:            config.EffectiveMarketStorageQuotaWarnGiB(),
		RetentionClockMode:      "last_used_at",
		ProtectUnsyncedImages:   true,
		ProtectToolImages:       true,
		RawBundleCleanupMode:    "after_parse",
		AutoCleanupRawBundles:   true,
	}
}

func recordMarketStorageAudit(method, path, action, name, operator string, status int) {
	if PlatformAudit == nil {
		return
	}
	PlatformAudit.Append(PlatformAuditEntry{
		Actor: firstNonEmpty(strings.TrimSpace(operator), "system"), Method: method, Path: path,
		Action: action, Kind: "MarketStorage", Name: name, Status: status,
	})
}

// GetEffectiveMarketStorageSettings 读取并合并 platform_kv_configs 与环境变量默认应用市场存储策略。
func (s *MarketService) GetEffectiveMarketStorageSettings(ctx context.Context) MarketStorageSettings {
	def := defaultMarketStorageSettings()
	kvRepo := s.kv()
	if kvRepo == nil {
		return def
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	rawCfg, found, err := store.GetKVJSON[marketStorageSettingsJSON](ctx, kvRepo, PlatformKVKeyMarketStorageSettings)
	if err != nil || !found {
		return def
	}
	if rawCfg.ImageRetentionDays != nil && *rawCfg.ImageRetentionDays >= 0 && *rawCfg.ImageRetentionDays <= 3650 {
		def.ImageRetentionDays = *rawCfg.ImageRetentionDays
	}
	if rawCfg.RawBundleRetentionHours != nil && *rawCfg.RawBundleRetentionHours >= 0 && *rawCfg.RawBundleRetentionHours <= 8760 {
		def.RawBundleRetentionHours = *rawCfg.RawBundleRetentionHours
	}
	if rawCfg.GCIntervalHours != nil && *rawCfg.GCIntervalHours >= 1 && *rawCfg.GCIntervalHours <= 720 {
		def.GCIntervalHours = *rawCfg.GCIntervalHours
	}
	if rawCfg.QuotaWarnGiB != nil && *rawCfg.QuotaWarnGiB >= 0 && *rawCfg.QuotaWarnGiB <= 102400 {
		def.QuotaWarnGiB = *rawCfg.QuotaWarnGiB
	}
	if rawCfg.RetentionClockMode != nil {
		if m := strings.ToLower(strings.TrimSpace(*rawCfg.RetentionClockMode)); m == "last_used_at" || m == "created_at" {
			def.RetentionClockMode = m
		}
	}
	if rawCfg.ProtectUnsyncedImages != nil {
		def.ProtectUnsyncedImages = *rawCfg.ProtectUnsyncedImages
	}
	if rawCfg.ProtectToolImages != nil {
		def.ProtectToolImages = *rawCfg.ProtectToolImages
	}
	if rawCfg.RawBundleCleanupMode != nil {
		if m := strings.ToLower(strings.TrimSpace(*rawCfg.RawBundleCleanupMode)); m == "after_parse" || m == "ttl_hours" {
			def.RawBundleCleanupMode, def.AutoCleanupRawBundles = m, m == "after_parse"
		}
	} else if rawCfg.AutoCleanupRawBundles != nil {
		def.AutoCleanupRawBundles = *rawCfg.AutoCleanupRawBundles
		if def.AutoCleanupRawBundles {
			def.RawBundleCleanupMode = "after_parse"
		} else {
			def.RawBundleCleanupMode = "ttl_hours"
		}
	}
	def.UpdatedAt, def.UpdatedBy = rawCfg.UpdatedAt, rawCfg.UpdatedBy
	return def
}

// UpdateMarketStorageSettings 校验边界并持久化应用市场存储留存策略到 platform_kv_configs，同时写入平台审计。
func (s *MarketService) UpdateMarketStorageSettings(ctx context.Context, req MarketStorageSettingsUpdateRequest, operator string) (*MarketStorageSettings, error) {
	kvRepo := s.kv()
	if kvRepo == nil {
		return nil, fmt.Errorf("%w: KV 配置存储未初始化", ErrMarketNotReady)
	}
	cur := s.GetEffectiveMarketStorageSettings(ctx)
	if err := applyStorageSettingsUpdate(&cur, req); err != nil {
		return nil, err
	}
	actor := firstNonEmpty(strings.TrimSpace(operator), "system")
	cur.UpdatedAt, cur.UpdatedBy = time.Now().UTC().Format(time.RFC3339), actor
	if _, err := store.SetKVJSON(ctx, kvRepo, PlatformKVKeyMarketStorageSettings, cur, actor); err != nil {
		return nil, err
	}
	if strings.EqualFold(strings.TrimSpace(operator), "ha-leader") {
		recordMarketStorageAudit("PUT", "/api/market/settings/storage", "update_storage_settings", PlatformKVKeyMarketStorageSettings, actor, 200)
	}
	return &cur, nil
}

func applyStorageSettingsUpdate(cur *MarketStorageSettings, req MarketStorageSettingsUpdateRequest) error {
	if req.ImageRetentionDays != nil {
		if *req.ImageRetentionDays < 0 || *req.ImageRetentionDays > 3650 {
			return fmt.Errorf("%w: image_retention_days 必须在 0..3650 之间", ErrBadRequest)
		}
		cur.ImageRetentionDays = *req.ImageRetentionDays
	}
	if req.RawBundleRetentionHours != nil {
		if *req.RawBundleRetentionHours < 0 || *req.RawBundleRetentionHours > 8760 {
			return fmt.Errorf("%w: raw_bundle_retention_hours 必须在 0..8760 之间", ErrBadRequest)
		}
		cur.RawBundleRetentionHours = *req.RawBundleRetentionHours
	}
	if req.GCIntervalHours != nil {
		if *req.GCIntervalHours < 1 || *req.GCIntervalHours > 720 {
			return fmt.Errorf("%w: gc_interval_hours 必须在 1..720 之间", ErrBadRequest)
		}
		cur.GCIntervalHours = *req.GCIntervalHours
	}
	if req.QuotaWarnGiB != nil {
		if *req.QuotaWarnGiB < 0 || *req.QuotaWarnGiB > 102400 {
			return fmt.Errorf("%w: quota_warn_gib 必须在 0..102400 之间", ErrBadRequest)
		}
		cur.QuotaWarnGiB = *req.QuotaWarnGiB
	}
	if req.RetentionClockMode != nil {
		m := strings.ToLower(strings.TrimSpace(*req.RetentionClockMode))
		if m != "last_used_at" && m != "created_at" {
			return fmt.Errorf("%w: retention_clock_mode 仅支持 last_used_at 或 created_at", ErrBadRequest)
		}
		cur.RetentionClockMode = m
	}
	if req.ProtectUnsyncedImages != nil {
		cur.ProtectUnsyncedImages = *req.ProtectUnsyncedImages
	}
	if req.ProtectToolImages != nil {
		cur.ProtectToolImages = *req.ProtectToolImages
	}
	if req.RawBundleCleanupMode != nil {
		m := strings.ToLower(strings.TrimSpace(*req.RawBundleCleanupMode))
		if m != "after_parse" && m != "ttl_hours" {
			return fmt.Errorf("%w: raw_bundle_cleanup_mode 仅支持 after_parse 或 ttl_hours", ErrBadRequest)
		}
		cur.RawBundleCleanupMode, cur.AutoCleanupRawBundles = m, m == "after_parse"
	} else if req.AutoCleanupRawBundles != nil {
		cur.AutoCleanupRawBundles = *req.AutoCleanupRawBundles
		if cur.AutoCleanupRawBundles {
			cur.RawBundleCleanupMode = "after_parse"
		} else {
			cur.RawBundleCleanupMode = "ttl_hours"
		}
	}
	return nil
}

func (s *MarketService) loadLastMarketStorageGC(ctx context.Context) *MarketStorageGCRecord {
	kvRepo := s.kv()
	if kvRepo == nil {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	rec, found, err := store.GetKVJSON[MarketStorageGCRecord](ctx, kvRepo, PlatformKVKeyMarketStorageLastGC)
	if err != nil || !found {
		return nil
	}
	if rec.Errors == nil {
		rec.Errors = []string{}
	}
	return &rec
}

type marketGCArchiveGroup struct {
	tarKey     string
	arts       []store.MarketImageArtifact
	appID      string
	appName    string
	imageNames []string
	sizeBytes  int64
	lastUsedAt time.Time
	expiresAt  time.Time
}

type marketGCPlan struct {
	now                  time.Time
	snapshotBefore       time.Time
	s3ObjByKey           map[string]minio.ObjectInfo
	evictArchives        []marketGCArchiveGroup
	cleanBundles         []store.MarketUploadBundle
	cleanOrphans         []minio.ObjectInfo
	candidates           []MarketStorageGCCandidate
	skipped              []MarketStorageGCCandidate
	skippedLocked        int
	skippedUnsynced      int
	reclaimableBytes     int64
	activeArchiveCount   int
	pinnedArchiveCount   int
	pinnedArchiveBytes   int64
	evictedArchiveCount  int
	evictedImageCount    int
	pendingRawCleanBytes int64
}

func artifactClockTimestamp(art store.MarketImageArtifact, mode string) time.Time {
	if strings.EqualFold(mode, "created_at") {
		return art.CreatedAt.UTC()
	}
	if art.LastUsedAt != nil && !art.LastUsedAt.IsZero() {
		return art.LastUsedAt.UTC()
	}
	return art.CreatedAt.UTC()
}

func (s *MarketService) buildMarketStorageGCPlan(ctx context.Context, repo store.MarketRepository, settings MarketStorageSettings, includeUnsynced bool) (*marketGCPlan, error) {
	now := time.Now().UTC()
	allArts, err := repo.ListAllImageArtifacts(ctx)
	if err != nil {
		return nil, err
	}
	allApps, _, err := repo.ListApps(ctx, store.MarketAppFilter{Page: 1, PageSize: 5000})
	if err != nil {
		return nil, err
	}
	appByID := make(map[string]store.MarketApp, len(allApps))
	for _, a := range allApps {
		appByID[a.ID] = a
	}
	allSyncs, err := repo.ListAllImageSyncRecords(ctx)
	if err != nil {
		return nil, err
	}
	syncedByArt := make(map[string]int, len(allSyncs))
	for _, sr := range allSyncs {
		if strings.EqualFold(strings.TrimSpace(sr.Status), "synced") {
			syncedByArt[sr.ArtifactID]++
		}
	}
	activeCVIDs, err := repo.ListActiveChartVersionIDsInTasks(ctx)
	if err != nil {
		return nil, err
	}
	activeCVSet := make(map[string]bool, len(activeCVIDs))
	for _, id := range activeCVIDs {
		activeCVSet[id] = true
	}
	inFlightBundles, err := repo.HasInFlightUploadOrParseBundles(ctx)
	if err != nil {
		return nil, err
	}
	s3Objs, err := s.s3().ListObjectsInfo(ctx, "")
	if err != nil {
		return nil, err
	}
	s3ObjByKey := make(map[string]minio.ObjectInfo, len(s3Objs))
	for _, o := range s3Objs {
		s3ObjByKey[o.Key] = o
	}

	plan := &marketGCPlan{
		now: now, snapshotBefore: now, s3ObjByKey: s3ObjByKey,
		candidates: make([]MarketStorageGCCandidate, 0), skipped: make([]MarketStorageGCCandidate, 0),
	}
	activeByTarKey := make(map[string][]store.MarketImageArtifact)
	evictedTarKeys := make(map[string]bool)
	for _, art := range allArts {
		tarKey := strings.TrimSpace(art.TarObjectKey)
		if strings.EqualFold(strings.TrimSpace(art.TarStatus), "evicted") {
			plan.evictedImageCount++
			if tarKey != "" {
				evictedTarKeys[tarKey] = true
			}
			continue
		}
		if tarKey != "" {
			activeByTarKey[tarKey] = append(activeByTarKey[tarKey], art)
		}
	}
	for k := range evictedTarKeys {
		if _, active := activeByTarKey[k]; !active {
			plan.evictedArchiveCount++
		}
	}

	tarKeys := make([]string, 0, len(activeByTarKey))
	for k := range activeByTarKey {
		tarKeys = append(tarKeys, k)
	}
	sort.Strings(tarKeys)
	var cutoff time.Time
	if settings.ImageRetentionDays > 0 {
		cutoff = now.Add(-time.Duration(settings.ImageRetentionDays) * 24 * time.Hour)
	}
	for _, tarKey := range tarKeys {
		plan.activeArchiveCount++
		evalArchiveGroupForGC(plan, tarKey, activeByTarKey[tarKey], appByID, syncedByArt, activeCVSet, inFlightBundles, includeUnsynced, cutoff, settings)
	}

	rawCutoff := now
	if !strings.EqualFold(settings.RawBundleCleanupMode, "after_parse") && settings.RawBundleRetentionHours > 0 {
		rawCutoff = now.Add(-time.Duration(settings.RawBundleRetentionHours) * time.Hour)
	}
	pendingBundles, err := repo.ListParsedBundlesPendingRawCleanup(ctx, rawCutoff, 500)
	if err != nil {
		return nil, err
	}
	for _, b := range pendingBundles {
		sz := b.FileSize
		if obj, exists := s3ObjByKey[b.ObjectKey]; exists {
			sz = obj.Size
			plan.reclaimableBytes += obj.Size
			plan.pendingRawCleanBytes += obj.Size
		}
		plan.cleanBundles = append(plan.cleanBundles, b)
		plan.candidates = append(plan.candidates, MarketStorageGCCandidate{
			Kind: "raw_bundle", ObjectKey: b.ObjectKey, DisplayName: b.FileName, SizeBytes: sz, Reason: "raw_bundle_cleanup",
		})
	}
	collectOrphanS3Objects(ctx, repo, plan, s3Objs, activeByTarKey)
	return plan, nil
}

func evalArchiveGroupForGC(
	plan *marketGCPlan, tarKey string, group []store.MarketImageArtifact,
	appByID map[string]store.MarketApp, syncedByArt map[string]int, activeCVSet map[string]bool,
	inFlightBundles, includeUnsynced bool, cutoff time.Time, settings MarketStorageSettings,
) {
	g := buildArchiveGroupMeta(tarKey, group, appByID, plan.s3ObjByKey, settings)
	isPinned, isToolImage, hasUnsynced, isInUse := false, false, false, inFlightBundles
	for _, art := range group {
		if strings.EqualFold(strings.TrimSpace(art.TarStatus), "pinned") {
			isPinned = true
		}
		if app, ok := appByID[art.AppID]; ok && strings.EqualFold(strings.TrimSpace(app.RuntimeType), "tool_image") {
			isToolImage = true
		}
		if syncedByArt[art.ID] == 0 {
			hasUnsynced = true
		}
		if activeCVSet[art.ChartVersionID] {
			isInUse = true
		}
	}
	if isPinned {
		plan.pinnedArchiveCount++
		plan.pinnedArchiveBytes += g.sizeBytes
	}
	skipReason := ""
	switch {
	case isPinned:
		skipReason = "pinned"
	case settings.ProtectToolImages && isToolImage:
		skipReason = "tool_image"
	case settings.ImageRetentionDays == 0 || g.lastUsedAt.After(cutoff):
		skipReason = "not_expired"
	case settings.ProtectUnsyncedImages && !includeUnsynced && hasUnsynced:
		skipReason = "unsynced"
		plan.skippedUnsynced++
	case isInUse:
		skipReason = "in_use"
		plan.skippedLocked++
	}
	var expStr, lastStr string
	if !g.expiresAt.IsZero() {
		expStr = g.expiresAt.UTC().Format(time.RFC3339)
	}
	if !g.lastUsedAt.IsZero() {
		lastStr = g.lastUsedAt.UTC().Format(time.RFC3339)
	}
	if skipReason != "" {
		plan.skipped = append(plan.skipped, MarketStorageGCCandidate{
			Kind: "image_archive", ObjectKey: tarKey, AppID: g.appID, DisplayName: g.appName,
			ImageNames: g.imageNames, SizeBytes: g.sizeBytes, ExpiresAt: expStr, LastUsedAt: lastStr, SkippedReason: skipReason,
		})
		return
	}
	plan.evictArchives = append(plan.evictArchives, g)
	if obj, exists := plan.s3ObjByKey[tarKey]; exists {
		plan.reclaimableBytes += obj.Size
	}
	plan.candidates = append(plan.candidates, MarketStorageGCCandidate{
		Kind: "image_archive", ObjectKey: tarKey, AppID: g.appID, DisplayName: g.appName,
		ImageNames: g.imageNames, SizeBytes: g.sizeBytes, ExpiresAt: expStr, LastUsedAt: lastStr, Reason: "expired",
	})
}

func collectOrphanS3Objects(ctx context.Context, repo store.MarketRepository, plan *marketGCPlan, s3Objs []minio.ObjectInfo, activeByTarKey map[string][]store.MarketImageArtifact) {
	refBundleKeys := make(map[string]bool)
	if allBundles, berr := repo.ListUploadBundles(ctx, 5000); berr == nil {
		for _, b := range allBundles {
			if b.RawObjectCleanedAt == nil && strings.TrimSpace(b.ObjectKey) != "" {
				refBundleKeys[strings.TrimSpace(b.ObjectKey)] = true
			}
		}
	}
	for _, st := range []string{"active", "assembling"} {
		if sessions, serr := repo.ListUploadSessions(ctx, st, 500); serr == nil {
			for _, sess := range sessions {
				if strings.TrimSpace(sess.TargetObjectKey) != "" {
					refBundleKeys[strings.TrimSpace(sess.TargetObjectKey)] = true
				}
			}
		}
	}
	orphanCutoff := plan.now.Add(-marketStorageOrphanMaxAge)
	for _, obj := range s3Objs {
		if obj.LastModified.IsZero() || !obj.LastModified.Before(orphanCutoff) {
			continue
		}
		isOrphan := (strings.HasPrefix(obj.Key, "images/") && len(activeByTarKey[obj.Key]) == 0) ||
			(strings.HasPrefix(obj.Key, "bundles/") && !refBundleKeys[obj.Key])
		if isOrphan {
			plan.cleanOrphans = append(plan.cleanOrphans, obj)
			plan.reclaimableBytes += obj.Size
			plan.candidates = append(plan.candidates, MarketStorageGCCandidate{
				Kind: "orphan_object", ObjectKey: obj.Key, SizeBytes: obj.Size, Reason: "orphan",
			})
		}
	}
}

func buildArchiveGroupMeta(tarKey string, group []store.MarketImageArtifact, appByID map[string]store.MarketApp, s3ObjByKey map[string]minio.ObjectInfo, settings MarketStorageSettings) marketGCArchiveGroup {
	g := marketGCArchiveGroup{tarKey: tarKey, arts: group}
	seenImg := make(map[string]bool)
	for _, art := range group {
		if g.appID == "" {
			g.appID = art.AppID
			if app, ok := appByID[art.AppID]; ok {
				g.appName = firstNonEmpty(app.DisplayName, app.Name, app.Slug)
			}
		}
		if art.TarSize > g.sizeBytes {
			g.sizeBytes = art.TarSize
		}
		if ts := artifactClockTimestamp(art, settings.RetentionClockMode); ts.After(g.lastUsedAt) {
			g.lastUsedAt = ts
		}
		label := art.SourceImage
		if art.Arch != "" {
			label = fmt.Sprintf("%s (%s)", art.SourceImage, art.Arch)
		}
		if !seenImg[label] {
			seenImg[label] = true
			g.imageNames = append(g.imageNames, label)
		}
	}
	if obj, ok := s3ObjByKey[tarKey]; ok && obj.Size > 0 {
		g.sizeBytes = obj.Size
	}
	if settings.ImageRetentionDays > 0 && !g.lastUsedAt.IsZero() {
		g.expiresAt = g.lastUsedAt.Add(time.Duration(settings.ImageRetentionDays) * 24 * time.Hour)
	}
	return g
}

// GetMarketStorageOverview 统计应用市场 S3 用量分布、5 闸门可回收估算及最近一次 GC 记录。
func (s *MarketService) GetMarketStorageOverview(ctx context.Context) (*MarketStorageOverview, error) {
	repo, err := s.readyRepo()
	if err != nil {
		return nil, err
	}
	settings := s.GetEffectiveMarketStorageSettings(ctx)
	plan, err := s.buildMarketStorageGCPlan(ctx, repo, settings, false)
	if err != nil {
		return nil, err
	}
	var totalBytes, imageBytes, chartBytes, stackBytes, rawBundleBytes, stagingBytes int64
	var chartCount, rawBundleCount int
	for _, obj := range plan.s3ObjByKey {
		totalBytes += obj.Size
		switch {
		case strings.HasPrefix(obj.Key, "images/"):
			imageBytes += obj.Size
		case strings.HasPrefix(obj.Key, "charts/"), strings.HasPrefix(obj.Key, "hooks/"):
			chartBytes += obj.Size
			chartCount++
		case strings.HasPrefix(obj.Key, "stacks/"):
			stackBytes += obj.Size
		case strings.HasPrefix(obj.Key, "bundles/"):
			rawBundleBytes += obj.Size
			rawBundleCount++
		case strings.HasPrefix(obj.Key, MarketStagingPrefix+"/"):
			stagingBytes += obj.Size
		}
	}
	quotaWarnBytes := int64(settings.QuotaWarnGiB) * (1 << 30)
	var usageRatio float64
	if quotaWarnBytes > 0 {
		usageRatio = float64(totalBytes) / float64(quotaWarnBytes)
	}
	return &MarketStorageOverview{
		Settings: settings, Bucket: s.s3().BucketName(), TotalBytes: totalBytes,
		ImageBytes: imageBytes, ChartBytes: chartBytes, StackBytes: stackBytes,
		RawBundleBytes: rawBundleBytes, StagingBytes: stagingBytes,
		ImageArchiveCount: plan.activeArchiveCount, EvictedArchiveCount: plan.evictedArchiveCount, PinnedArchiveCount: plan.pinnedArchiveCount,
		ReclaimableBytes: plan.reclaimableBytes, ReclaimableArchives: len(plan.evictArchives),
		QuotaWarnBytes: quotaWarnBytes, UsageRatio: usageRatio, OverWarnQuota: quotaWarnBytes > 0 && totalBytes >= quotaWarnBytes,
		Breakdown: MarketStorageBreakdown{
			ImageArchivesBytes: imageBytes, ImageArchiveCount: plan.activeArchiveCount,
			PinnedArchivesBytes: plan.pinnedArchiveBytes, PinnedArchiveCount: plan.pinnedArchiveCount,
			EvictedImageCount: plan.evictedImageCount, ChartsBytes: chartBytes, ChartCount: chartCount,
			StackBytes: stackBytes, RawBundlesBytes: rawBundleBytes, RawBundleCount: rawBundleCount,
			PendingRawCleanupBytes: plan.pendingRawCleanBytes, StagingBytes: stagingBytes, TotalBytes: totalBytes,
		},
		LastGC: s.loadLastMarketStorageGC(ctx),
	}, nil
}

// RunMarketStorageGC 执行 5 闸门引用计数镜像归档淘汰、过期原始包与孤儿对象清理（支持 dry_run）。
func (s *MarketService) RunMarketStorageGC(ctx context.Context, req MarketStorageGCRequest, operator string) (*MarketStorageGCResult, error) {
	repo, err := s.readyRepo()
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
	}
	if !req.DryRun {
		if !marketStorageGCMu.TryLock() {
			return nil, fmt.Errorf("%w: 应用市场存储 GC 正在执行中，请稍后重试", ErrMarketBusy)
		}
		defer marketStorageGCMu.Unlock()
		if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
			lockKey, token := store.RedisKeyMarketStorageGCLock(), uuid.NewString()
			acquired, lerr := rt.Redis.AcquireLock(ctx, lockKey, token, marketStorageGCLockTTL)
			if lerr != nil {
				return nil, fmt.Errorf("获取存储 GC 分布式锁失败: %w", lerr)
			}
			if !acquired {
				return nil, fmt.Errorf("%w: 应用市场存储 GC 正在其他副本执行中，请稍后重试", ErrMarketBusy)
			}
			defer func() {
				rCtx, rCancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer rCancel()
				_, _ = rt.Redis.ReleaseLock(rCtx, lockKey, token)
			}()
		}
	}

	startedAt := time.Now().UTC()
	plan, err := s.buildMarketStorageGCPlan(ctx, repo, s.GetEffectiveMarketStorageSettings(ctx), req.IncludeUnsynced)
	if err != nil {
		return nil, err
	}
	res := &MarketStorageGCResult{
		DryRun: req.DryRun, RunAt: startedAt.Format(time.RFC3339), StartedAt: startedAt.Format(time.RFC3339),
		SkippedLocked: plan.skippedLocked, SkippedUnsynced: plan.skippedUnsynced,
		Candidates: plan.candidates, Skipped: plan.skipped, Errors: make([]string, 0),
	}
	if req.DryRun {
		res.EvictedArchives = len(plan.evictArchives)
		for _, g := range plan.evictArchives {
			res.EvictedImages += len(g.arts)
		}
		res.CleanedRawBundles, res.CleanedOrphanObjects, res.FreedBytes = len(plan.cleanBundles), len(plan.cleanOrphans), plan.reclaimableBytes
		res.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		return res, nil
	}

	s.executeMarketStorageGCPlan(ctx, repo, plan, res)
	res.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	actor := firstNonEmpty(strings.TrimSpace(operator), "system")
	if len(res.Errors) == 0 {
		if kvRepo := s.kv(); kvRepo != nil {
			rec := MarketStorageGCRecord{
				RunAt: res.RunAt, StartedAt: res.StartedAt, FinishedAt: res.FinishedAt, DryRun: false,
				TriggeredBy: actor, Operator: actor, EvictedArchives: res.EvictedArchives, EvictedImages: res.EvictedImages,
				CleanedRawBundles: res.CleanedRawBundles, CleanedOrphanObjects: res.CleanedOrphanObjects,
				FreedBytes: res.FreedBytes, SkippedLocked: res.SkippedLocked, SkippedUnsynced: res.SkippedUnsynced, Errors: []string{},
			}
			if _, kerr := store.SetKVJSON(ctx, kvRepo, PlatformKVKeyMarketStorageLastGC, rec, actor); kerr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("持久化 GC 记录失败: %v", kerr))
			}
		}
	}
	auditStatus := 200
	if len(res.Errors) > 0 {
		auditStatus = 500
	}
	if strings.EqualFold(strings.TrimSpace(operator), "ha-leader") {
		recordMarketStorageAudit("POST", "/api/market/settings/storage/cleanup", "run_storage_gc", "market_storage_gc", actor, auditStatus)
	}
	return res, nil
}

func (s *MarketService) executeMarketStorageGCPlan(ctx context.Context, repo store.MarketRepository, plan *marketGCPlan, res *MarketStorageGCResult) {
	// 实际淘汰必须先删 S3 再原子更新 PG 状态（避免 S3 删除失败却标记为 evicted 造成幽灵对象）。
	for _, g := range plan.evictArchives {
		derr := s.s3().DeleteObject(ctx, g.tarKey)
		if derr != nil && !errors.Is(derr, ErrMarketObjectNotFound) {
			res.Errors = append(res.Errors, fmt.Sprintf("删除镜像归档 %s 失败: %v", g.tarKey, derr))
			continue
		}
		affected, merr := repo.MarkImageTarEvictedIfUnchanged(ctx, g.tarKey, plan.snapshotBefore, time.Now().UTC())
		if merr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("标记镜像归档 %s 淘汰状态失败: %v", g.tarKey, merr))
			continue
		}
		if affected > 0 {
			res.EvictedArchives++
			res.EvictedImages += int(affected)
		}
		if derr == nil {
			if obj, exists := plan.s3ObjByKey[g.tarKey]; exists {
				res.FreedBytes += obj.Size
			}
		}
	}
	for _, b := range plan.cleanBundles {
		derr := s.s3().DeleteObject(ctx, b.ObjectKey)
		if derr != nil && !errors.Is(derr, ErrMarketObjectNotFound) {
			res.Errors = append(res.Errors, fmt.Sprintf("删除离线包原始压缩包 %s 失败: %v", b.ObjectKey, derr))
			continue
		}
		if merr := repo.MarkUploadBundleRawCleaned(ctx, b.ID, time.Now().UTC()); merr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("标记离线包 %s 清理状态失败: %v", b.ID, merr))
			continue
		}
		res.CleanedRawBundles++
		if derr == nil {
			if obj, exists := plan.s3ObjByKey[b.ObjectKey]; exists {
				res.FreedBytes += obj.Size
			}
		}
	}
	for _, obj := range plan.cleanOrphans {
		derr := s.s3().DeleteObject(ctx, obj.Key)
		if derr != nil && !errors.Is(derr, ErrMarketObjectNotFound) {
			res.Errors = append(res.Errors, fmt.Sprintf("删除孤儿对象 %s 失败: %v", obj.Key, derr))
			continue
		}
		res.CleanedOrphanObjects++
		if derr == nil {
			res.FreedBytes += obj.Size
		}
	}
}

// SetMarketImagePin 切换镜像关联 S3 tar 归档的常驻保护状态（pinned <-> stored）。
func (s *MarketService) SetMarketImagePin(ctx context.Context, imageID string, pinned bool, operator string) (*MarketImagePinResp, error) {
	repo := s.repo()
	if repo == nil {
		return nil, fmt.Errorf("%w: PostgreSQL 仓储未初始化", ErrMarketNotReady)
	}
	art, err := s.findImageArtifactByID(ctx, imageID)
	if err != nil {
		return nil, err
	}
	tarKey := strings.TrimSpace(art.TarObjectKey)
	if tarKey == "" {
		return nil, fmt.Errorf("%w: 镜像制品 %s 未关联离线归档对象", ErrBadRequest, art.ID)
	}
	if pinned && strings.EqualFold(strings.TrimSpace(art.TarStatus), "evicted") {
		return nil, fmt.Errorf("%w: 镜像归档 %s 已淘汰清理，请先补传离线包恢复后再固定", ErrMarketConflict, tarKey)
	}
	updatedCnt, err := repo.UpdateImageTarPinByTarKey(ctx, tarKey, pinned)
	if err != nil {
		return nil, err
	}
	targetStatus := "stored"
	if pinned {
		targetStatus = "pinned"
	} else if strings.EqualFold(strings.TrimSpace(art.TarStatus), "evicted") {
		targetStatus = "evicted"
	}
	actor := firstNonEmpty(strings.TrimSpace(operator), "system")
	if strings.EqualFold(strings.TrimSpace(operator), "ha-leader") {
		recordMarketStorageAudit("PUT", "/api/market/images/"+art.ID+"/pin", "set_image_pin", tarKey, actor, 200)
	}
	return &MarketImagePinResp{
		ImageID: art.ID, TarObjectKey: tarKey, TarStatus: targetStatus, UpdatedCount: int(updatedCnt),
	}, nil
}

// RunPeriodicMarketStorageGC 由 HA Leader 周期调度，依据 settings.GCIntervalHours 与 last_gc.FinishedAt 节流执行存储 GC。
func (s *MarketService) RunPeriodicMarketStorageGC(ctx context.Context) error {
	if s == nil || s.repo() == nil || s.s3() == nil || !s.s3().IsConfigured() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	settings := s.GetEffectiveMarketStorageSettings(ctx)
	interval := time.Duration(settings.GCIntervalHours) * time.Hour
	if interval <= 0 {
		interval = time.Duration(config.DefaultMarketStorageGCIntervalHours) * time.Hour
	}
	if lastGC := s.loadLastMarketStorageGC(ctx); lastGC != nil {
		if tsStr := firstNonEmpty(strings.TrimSpace(lastGC.FinishedAt), strings.TrimSpace(lastGC.RunAt)); tsStr != "" {
			if finAt, perr := time.Parse(time.RFC3339, tsStr); perr == nil && !finAt.IsZero() && time.Since(finAt) < interval {
				return nil
			}
		}
	} else {
		marketPeriodicGCMu.Lock()
		recentlyRan := !marketLastPeriodicG.IsZero() && time.Since(marketLastPeriodicG) < interval
		marketPeriodicGCMu.Unlock()
		if recentlyRan {
			return nil
		}
	}

	gcCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	res, err := s.RunMarketStorageGC(gcCtx, MarketStorageGCRequest{DryRun: false, IncludeUnsynced: false}, "ha-leader")
	if errors.Is(err, ErrMarketBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	if res != nil && len(res.Errors) > 0 {
		return fmt.Errorf("%s", strings.Join(res.Errors, "; "))
	}
	marketPeriodicGCMu.Lock()
	marketLastPeriodicG = time.Now().UTC()
	marketPeriodicGCMu.Unlock()
	if res != nil && (res.EvictedArchives > 0 || res.CleanedRawBundles > 0 || res.CleanedOrphanObjects > 0) {
		logger.Info("[MarketGC] 周期存储 GC 完成: 淘汰归档=%d, 清理原始包=%d, 清理孤儿=%d, 释放=%d bytes",
			res.EvictedArchives, res.CleanedRawBundles, res.CleanedOrphanObjects, res.FreedBytes)
	}
	return nil
}
