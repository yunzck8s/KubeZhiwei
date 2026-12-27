package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

func normalizeUniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func scanImageArtifact(s rowScanner) (*MarketImageArtifact, error) {
	var a MarketImageArtifact
	var tarEvictedAt, lastUsedAt sql.NullTime
	if err := s.Scan(
		&a.ID, &a.AppID, &a.ChartVersionID, &a.SourceImage, &a.RegistryRepo, &a.ImageTag, &a.Digest,
		&a.Arch, &a.OS, &a.TarObjectKey, &a.TarSize, &a.TarStatus, &tarEvictedAt, &lastUsedAt, &a.IndexDigest,
		&a.Status, &a.CreatedAt, &a.UpdatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	a.TarStatus = defaultString(a.TarStatus, "stored")
	a.TarEvictedAt = nullTimePtr(tarEvictedAt)
	a.LastUsedAt = nullTimePtr(lastUsedAt)
	return &a, nil
}

// ListImageArtifacts 列出指定 Chart 版本关联的离线/OCI 镜像制品
func (r *PostgresMarketRepo) ListImageArtifacts(ctx context.Context, chartVersionID string) ([]MarketImageArtifact, error) {
	return queryMarketList(ctx, r, "SELECT "+colsImageArtifacts+" FROM market_image_artifacts WHERE chart_version_id = $1 ORDER BY source_image ASC, arch ASC", []any{strings.TrimSpace(chartVersionID)}, scanImageArtifact)
}

// GetImageArtifact 按主键查询单个镜像制品记录
func (r *PostgresMarketRepo) GetImageArtifact(ctx context.Context, id string) (*MarketImageArtifact, error) {
	return queryMarketOne(ctx, r, "SELECT "+colsImageArtifacts+" FROM market_image_artifacts WHERE id = $1", []any{strings.TrimSpace(id)}, scanImageArtifact)
}

// DeleteImageArtifactsByChartVersion 按 Chart 版本删除关联的镜像制品记录
func (r *PostgresMarketRepo) DeleteImageArtifactsByChartVersion(ctx context.Context, chartVersionID string) error {
	return r.execMarket(ctx, false, `DELETE FROM market_image_artifacts WHERE chart_version_id = $1`, strings.TrimSpace(chartVersionID))
}

// UpsertImageArtifact 创建或合并镜像制品记录（tar_status 默认 stored，保留已有 last_used_at）
func (r *PostgresMarketRepo) UpsertImageArtifact(ctx context.Context, art *MarketImageArtifact) error {
	if art == nil || strings.TrimSpace(art.ChartVersionID) == "" || strings.TrimSpace(art.SourceImage) == "" {
		return fmt.Errorf("%w: chart_version_id and source_image are required", ErrValidation)
	}
	initMarketIDAndTimes(&art.ID, "mia", &art.CreatedAt, &art.UpdatedAt)
	art.OS = defaultString(art.OS, "linux")
	art.TarStatus = defaultString(art.TarStatus, "stored")
	art.Status = defaultString(art.Status, "ready")
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	err := r.pg.DB().QueryRowContext(qCtx,
		`INSERT INTO market_image_artifacts (`+colsImageArtifacts+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		 ON CONFLICT (chart_version_id, source_image, arch) DO UPDATE SET app_id=EXCLUDED.app_id, registry_repo=EXCLUDED.registry_repo, image_tag=EXCLUDED.image_tag, digest=EXCLUDED.digest, os=EXCLUDED.os, tar_object_key=EXCLUDED.tar_object_key, tar_size=EXCLUDED.tar_size, tar_status=EXCLUDED.tar_status, tar_evicted_at=EXCLUDED.tar_evicted_at, last_used_at=COALESCE(EXCLUDED.last_used_at, market_image_artifacts.last_used_at), index_digest=EXCLUDED.index_digest, status=EXCLUDED.status, updated_at=EXCLUDED.updated_at RETURNING id`,
		art.ID, strings.TrimSpace(art.AppID), strings.TrimSpace(art.ChartVersionID), strings.TrimSpace(art.SourceImage),
		strings.TrimSpace(art.RegistryRepo), strings.TrimSpace(art.ImageTag), strings.TrimSpace(art.Digest),
		strings.TrimSpace(art.Arch), art.OS, strings.TrimSpace(art.TarObjectKey), art.TarSize,
		art.TarStatus, art.TarEvictedAt, art.LastUsedAt, strings.TrimSpace(art.IndexDigest),
		art.Status, art.CreatedAt.UTC(), art.UpdatedAt.UTC(),
	).Scan(&art.ID)
	return wrapDBError(err)
}

// ListAllImageArtifacts 列出全部镜像制品记录（供存储全景统计与 GC 扫描使用）
func (r *PostgresMarketRepo) ListAllImageArtifacts(ctx context.Context) ([]MarketImageArtifact, error) {
	return queryMarketList(ctx, r, "SELECT "+colsImageArtifacts+" FROM market_image_artifacts ORDER BY created_at ASC, id ASC", nil, scanImageArtifact)
}

// ListImageArtifactsByTarKey 按 S3 tar 对象键列出全部共享该归档的镜像制品记录
func (r *PostgresMarketRepo) ListImageArtifactsByTarKey(ctx context.Context, tarObjectKey string) ([]MarketImageArtifact, error) {
	key := strings.TrimSpace(tarObjectKey)
	if key == "" {
		return []MarketImageArtifact{}, nil
	}
	return queryMarketList(ctx, r, "SELECT "+colsImageArtifacts+" FROM market_image_artifacts WHERE tar_object_key = $1 ORDER BY created_at ASC, id ASC", []any{key}, scanImageArtifact)
}

// CountImageArtifactsByTarKeyExcludingCV 统计除指定 Chart 版本外仍引用同一 tar 对象键的镜像制品数量
func (r *PostgresMarketRepo) CountImageArtifactsByTarKeyExcludingCV(ctx context.Context, tarObjectKey, excludeChartVersionID string) (int64, error) {
	key := strings.TrimSpace(tarObjectKey)
	if key == "" {
		return 0, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var cnt int64
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT COUNT(1) FROM market_image_artifacts WHERE tar_object_key = $1 AND chart_version_id <> $2`,
		key, strings.TrimSpace(excludeChartVersionID),
	).Scan(&cnt)
	return cnt, wrapDBError(err)
}

// MarkImageTarEvictedIfUnchanged 仅当 tar_status='stored' 且在快照时间点后未被刷新时将其原子标记为 evicted
func (r *PostgresMarketRepo) MarkImageTarEvictedIfUnchanged(ctx context.Context, tarObjectKey string, snapshotBefore, evictedAt time.Time) (int64, error) {
	key := strings.TrimSpace(tarObjectKey)
	if key == "" {
		return 0, nil
	}
	if evictedAt.IsZero() {
		evictedAt = time.Now().UTC()
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE market_image_artifacts
		 SET tar_status = 'evicted', tar_evicted_at = $3, updated_at = $3
		 WHERE tar_object_key = $1 AND tar_status = 'stored' AND updated_at <= $2`,
		key, snapshotBefore.UTC(), evictedAt.UTC(),
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	n, rerr := res.RowsAffected()
	return n, wrapDBError(rerr)
}

// UpdateImageTarPinByTarKey 按 tar 对象键批量切换非 evicted 镜像归档的常驻保护状态（pinned <-> stored）
func (r *PostgresMarketRepo) UpdateImageTarPinByTarKey(ctx context.Context, tarObjectKey string, pinned bool) (int64, error) {
	key := strings.TrimSpace(tarObjectKey)
	if key == "" {
		return 0, nil
	}
	targetStatus := "stored"
	if pinned {
		targetStatus = "pinned"
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE market_image_artifacts
		 SET tar_status = $2, updated_at = $3
		 WHERE tar_object_key = $1 AND tar_status <> 'evicted'`,
		key, targetStatus, time.Now().UTC(),
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	n, rerr := res.RowsAffected()
	return n, wrapDBError(rerr)
}

// TouchImageArtifactsLastUsed 批量刷新镜像制品最近使用时间戳以顺延保留窗口
func (r *PostgresMarketRepo) TouchImageArtifactsLastUsed(ctx context.Context, artifactIDs []string, usedAt time.Time) error {
	ids := normalizeUniqueStrings(artifactIDs)
	if len(ids) == 0 {
		return nil
	}
	if usedAt.IsZero() {
		usedAt = time.Now().UTC()
	}
	inClause, idArgs := buildStringInPlaceholders(2, ids)
	args := append([]any{usedAt.UTC()}, idArgs...)
	return r.execMarket(ctx, false,
		`UPDATE market_image_artifacts SET last_used_at = $1, updated_at = $1 WHERE id IN (`+inClause+`)`,
		args...,
	)
}

// ListAllImageSyncRecords 列出全部镜像同步记录
func (r *PostgresMarketRepo) ListAllImageSyncRecords(ctx context.Context) ([]MarketImageSyncRecord, error) {
	return queryMarketList(ctx, r, "SELECT "+colsImageSyncRecords+" FROM market_image_sync_records ORDER BY updated_at DESC, id ASC", nil, scanImageSyncRecord)
}

// ListImageSyncRecordsByArtifact 按镜像制品 ID 列出同步记录
func (r *PostgresMarketRepo) ListImageSyncRecordsByArtifact(ctx context.Context, artifactID string) ([]MarketImageSyncRecord, error) {
	aid := strings.TrimSpace(artifactID)
	if aid == "" {
		return []MarketImageSyncRecord{}, nil
	}
	return queryMarketList(ctx, r, "SELECT "+colsImageSyncRecords+" FROM market_image_sync_records WHERE artifact_id = $1 ORDER BY updated_at DESC, id ASC", []any{aid}, scanImageSyncRecord)
}

// ListParsedBundlesPendingRawCleanup 列出已解析完成且原始归档尚未清理的过期离线包记录
func (r *PostgresMarketRepo) ListParsedBundlesPendingRawCleanup(ctx context.Context, olderThan time.Time, limit int) ([]MarketUploadBundle, error) {
	query := "SELECT " + colsUploadBundles + ` FROM market_upload_bundles
		WHERE status = 'parsed' AND object_key <> '' AND raw_object_cleaned_at IS NULL
		  AND COALESCE(completed_at, updated_at, created_at) < $1
		ORDER BY COALESCE(completed_at, updated_at, created_at) ASC, id ASC LIMIT $2`
	return queryMarketList(ctx, r, query, []any{olderThan.UTC(), normalizeLimit(limit)}, scanUploadBundle)
}

// MarkUploadBundleRawCleaned 标记已解析离线包的原始压缩包对象已完成清理
func (r *PostgresMarketRepo) MarkUploadBundleRawCleaned(ctx context.Context, bundleID string, cleanedAt time.Time) error {
	trimmedID := strings.TrimSpace(bundleID)
	if trimmedID == "" {
		return fmt.Errorf("%w: upload bundle id is required", ErrValidation)
	}
	if cleanedAt.IsZero() {
		cleanedAt = time.Now().UTC()
	}
	t := cleanedAt.UTC()
	return r.execMarket(ctx, true,
		`UPDATE market_upload_bundles SET raw_object_cleaned_at = $1, updated_at = $1 WHERE id = $2`,
		t, trimmedID,
	)
}

// ListUploadBundlesByIDs 按主键集合批量查询离线包记录
func (r *PostgresMarketRepo) ListUploadBundlesByIDs(ctx context.Context, ids []string) ([]MarketUploadBundle, error) {
	uniq := normalizeUniqueStrings(ids)
	if len(uniq) == 0 {
		return []MarketUploadBundle{}, nil
	}
	inClause, args := buildStringInPlaceholders(1, uniq)
	return queryMarketList(ctx, r, "SELECT "+colsUploadBundles+" FROM market_upload_bundles WHERE id IN ("+inClause+") ORDER BY created_at DESC, id ASC", args, scanUploadBundle)
}

// ListActiveChartVersionIDsInTasks 返回当前处于 pending/queued/running 状态发布任务引用的去重 Chart 版本 ID 列表
func (r *PostgresMarketRepo) ListActiveChartVersionIDsInTasks(ctx context.Context) ([]string, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT DISTINCT chart_version_id
		 FROM market_release_tasks
		 WHERE status IN ('pending', 'queued', 'running') AND chart_version_id <> ''
		 ORDER BY chart_version_id ASC`,
	)
	if err != nil {
		return []string{}, wrapDBError(err)
	}
	ids, serr := scanStringIDs(rows)
	if serr != nil {
		return []string{}, serr
	}
	if ids == nil {
		return []string{}, nil
	}
	return ids, nil
}

// HasInFlightUploadOrParseBundles 检查是否存在尚未完成的上传会话或解析中离线包
func (r *PostgresMarketRepo) HasInFlightUploadOrParseBundles(ctx context.Context) (bool, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var exists bool
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT EXISTS(SELECT 1 FROM market_upload_bundles WHERE status IN ('pending', 'uploading', 'uploaded', 'parsing'))
		     OR EXISTS(SELECT 1 FROM market_upload_sessions WHERE status IN ('active', 'assembling'))`,
	).Scan(&exists)
	return exists, wrapDBError(err)
}

// ListAllActiveStackStepRuns 列出所有非 uninstalled 状态 Stack 实例的步骤执行记录
func (r *PostgresMarketRepo) ListAllActiveStackStepRuns(ctx context.Context) ([]MarketStackStepRun, error) {
	query := `SELECT sr.id, sr.instance_id, sr.task_id, sr.step_id, sr.step_order, sr.step_type,
		sr.target_namespace, sr.release_name, sr.revision, sr.status, sr.applied_objects_json,
		sr.log_text, sr.error_text, sr.started_at, sr.finished_at, sr.created_at, sr.updated_at
		FROM market_stack_step_runs sr
		INNER JOIN market_stack_instances inst ON inst.id = sr.instance_id
		WHERE inst.status <> 'uninstalled'
		ORDER BY sr.instance_id ASC, sr.step_order ASC, sr.id ASC`
	return queryMarketList(ctx, r, query, nil, scanStackStepRun)
}
