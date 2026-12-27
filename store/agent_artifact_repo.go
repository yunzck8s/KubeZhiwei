package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AgentArtifactRefRecord 描述受管工具输出归档引用元数据（对应 agent_artifact_refs）。
type AgentArtifactRefRecord struct {
	RefID           string          `json:"ref_id"`
	OwnerUserID     string          `json:"owner_user_id"`
	SessionID       string          `json:"session_id"`
	BranchID        string          `json:"branch_id"`
	TurnID          string          `json:"turn_id"`
	TaskID          string          `json:"task_id"`
	SourceTool      string          `json:"source_tool"`
	Kind            string          `json:"kind"`
	StorageKey      string          `json:"-"`
	SHA256          string          `json:"sha256"`
	ArchivedBytes   int64           `json:"archived_bytes"`
	OriginalBytes   *int64          `json:"original_bytes,omitempty"`
	SourceTruncated bool            `json:"source_truncated"`
	ScopeJSON       json.RawMessage `json:"scope_json"`
	ExpiresAt       time.Time       `json:"expires_at"`
	RevokedAt       *time.Time      `json:"revoked_at,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
}

// ArtifactGCCursor positions a scan after the last visited row, including timestamp ties.
type ArtifactGCCursor struct {
	ExpiresAt time.Time
	RefID     string
}

// AgentArtifactRepository 定义受管归档引用的持久化与生命周期管理契约。
type AgentArtifactRepository interface {
	CreateArtifactRefWithQuota(ctx context.Context, rec *AgentArtifactRefRecord, quota int64) ([]AgentArtifactRefRecord, error)
	GetArtifactRef(ctx context.Context, refID string) (*AgentArtifactRefRecord, error)
	ListSessionArtifactRefs(ctx context.Context, sessionID string, includeRevoked bool) ([]AgentArtifactRefRecord, error)
	SessionArtifactBytes(ctx context.Context, sessionID string, now time.Time) (int64, error)
	ListOldestActiveSessionArtifacts(ctx context.Context, sessionID string, now time.Time, limit int) ([]AgentArtifactRefRecord, error)
	RevokeArtifactRef(ctx context.Context, refID string, at time.Time) error
	RevokeSessionArtifacts(ctx context.Context, sessionID string, at time.Time) ([]AgentArtifactRefRecord, error)
	ListExpiredOrRevokedArtifacts(ctx context.Context, now time.Time, limit int, after ArtifactGCCursor) ([]AgentArtifactRefRecord, error)
	DeleteArtifactRef(ctx context.Context, refID string) error
}

// PostgresAgentArtifactRepo 基于 PostgreSQL 的 AgentArtifactRepository 实现。
type PostgresAgentArtifactRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentArtifactRepo 创建 PostgreSQL 归档引用仓库实例。
func NewPostgresAgentArtifactRepo(pg *PostgresStore) *PostgresAgentArtifactRepo {
	return &PostgresAgentArtifactRepo{pg: pg}
}

const agentArtifactSelectColumns = `ref_id, owner_user_id, session_id, branch_id, turn_id, task_id,
	source_tool, kind, storage_key, sha256, archived_bytes, original_bytes, source_truncated,
	scope_json::text, expires_at, revoked_at, created_at`

func scanAgentArtifactRow(scanner interface{ Scan(dest ...any) error }) (AgentArtifactRefRecord, error) {
	var rec AgentArtifactRefRecord
	var origBytes sql.NullInt64
	var revokedAt sql.NullTime
	var scopeText string
	err := scanner.Scan(
		&rec.RefID, &rec.OwnerUserID, &rec.SessionID, &rec.BranchID, &rec.TurnID, &rec.TaskID,
		&rec.SourceTool, &rec.Kind, &rec.StorageKey, &rec.SHA256, &rec.ArchivedBytes,
		&origBytes, &rec.SourceTruncated, &scopeText, &rec.ExpiresAt, &revokedAt, &rec.CreatedAt,
	)
	if err != nil {
		return AgentArtifactRefRecord{}, err
	}
	if origBytes.Valid {
		v := origBytes.Int64
		rec.OriginalBytes = &v
	}
	if revokedAt.Valid {
		t := revokedAt.Time.UTC()
		rec.RevokedAt = &t
	}
	rec.SHA256 = strings.TrimSpace(rec.SHA256)
	if strings.TrimSpace(scopeText) == "" {
		scopeText = "{}"
	}
	rec.ScopeJSON = json.RawMessage(scopeText)
	rec.ExpiresAt = rec.ExpiresAt.UTC()
	rec.CreatedAt = rec.CreatedAt.UTC()
	return rec, nil
}

func normalizeArtifactScopeJSON(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "{}", nil
	}
	if !json.Valid(trimmed) {
		return "", fmt.Errorf("%w: scope_json must be valid JSON", ErrValidation)
	}
	return string(trimmed), nil
}

// CreateArtifactRef 写入一条新的受管归档引用记录。
func (r *PostgresAgentArtifactRepo) CreateArtifactRef(ctx context.Context, rec *AgentArtifactRefRecord) error {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return errors.New("postgres store 未初始化")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return insertArtifactRef(qCtx, r.pg.db, rec)
}

func insertArtifactRef(ctx context.Context, db sqlExecutor, rec *AgentArtifactRefRecord) error {
	if rec == nil {
		return fmt.Errorf("%w: artifact record is required", ErrValidation)
	}
	refID := strings.TrimSpace(rec.RefID)
	sessionID := strings.TrimSpace(rec.SessionID)
	sourceTool := strings.TrimSpace(rec.SourceTool)
	storageKey := strings.TrimSpace(rec.StorageKey)
	sha := strings.TrimSpace(rec.SHA256)
	if refID == "" || sessionID == "" || sourceTool == "" || storageKey == "" || len(sha) != 64 {
		return fmt.Errorf("%w: ref_id, session_id, source_tool, storage_key, and 64-char sha256 are required", ErrValidation)
	}
	kind := strings.TrimSpace(rec.Kind)
	if kind == "" {
		kind = "tool_output"
	}
	scopeText, err := normalizeArtifactScopeJSON(rec.ScopeJSON)
	if err != nil {
		return err
	}
	now := rec.CreatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	expiresAt := rec.ExpiresAt.UTC()
	if expiresAt.IsZero() {
		expiresAt = now.Add(7 * 24 * time.Hour)
	}
	var origBytes any
	if rec.OriginalBytes != nil {
		origBytes = *rec.OriginalBytes
	}
	_, err = db.ExecContext(ctx,
		`INSERT INTO agent_artifact_refs (
			ref_id, owner_user_id, session_id, branch_id, turn_id, task_id,
			source_tool, kind, storage_key, sha256, archived_bytes, original_bytes,
			source_truncated, scope_json, expires_at, revoked_at, created_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14::jsonb,$15,$16,$17)`,
		refID, strings.TrimSpace(rec.OwnerUserID), sessionID, strings.TrimSpace(rec.BranchID),
		strings.TrimSpace(rec.TurnID), strings.TrimSpace(rec.TaskID), sourceTool, kind,
		storageKey, sha, rec.ArchivedBytes, origBytes, rec.SourceTruncated,
		scopeText, expiresAt, nil, now,
	)
	if err != nil {
		return wrapDBError(err)
	}
	rec.Kind = kind
	rec.ScopeJSON = json.RawMessage(scopeText)
	rec.ExpiresAt = expiresAt
	rec.CreatedAt = now
	return nil
}

// CreateArtifactRefWithQuota 按会话串行登记。锁后的独立语句读取上一事务已提交的配额占用。
func (r *PostgresAgentArtifactRepo) CreateArtifactRefWithQuota(ctx context.Context, rec *AgentArtifactRefRecord, quota int64) ([]AgentArtifactRefRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return nil, errors.New("postgres store 未初始化")
	}
	if rec == nil || rec.ArchivedBytes < 0 || rec.ArchivedBytes > quota || rec.CreatedAt.IsZero() {
		return nil, ErrValidation
	}
	ctx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer tx.Rollback()
	sid := strings.TrimSpace(rec.SessionID)
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, advisoryLockKey("agent-artifact:"+sid)); err != nil {
		return nil, wrapDBError(err)
	}
	// 给新归档预留空间后，从新到旧累计同一配额桶，超出的旧记录一起撤销。
	rows, err := tx.QueryContext(ctx, `WITH ranked AS (
		SELECT ref_id, SUM(archived_bytes) OVER (ORDER BY created_at DESC, ref_id DESC) AS used
		FROM agent_artifact_refs
		WHERE session_id = $1 AND revoked_at IS NULL AND expires_at > $2
		  AND (kind = 'log_export') = $3
	)
	UPDATE agent_artifact_refs SET revoked_at = $2
	WHERE ref_id IN (SELECT ref_id FROM ranked WHERE used > $4::bigint)
	  AND revoked_at IS NULL RETURNING `+agentArtifactSelectColumns,
		sid, rec.CreatedAt, strings.TrimSpace(rec.Kind) == "log_export", quota-rec.ArchivedBytes)
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer rows.Close()
	var revoked []AgentArtifactRefRecord
	for rows.Next() {
		item, err := scanAgentArtifactRow(rows)
		if err != nil {
			return nil, wrapDBError(err)
		}
		revoked = append(revoked, item)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDBError(err)
	}
	if err := insertArtifactRef(ctx, tx, rec); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapDBError(err)
	}
	return revoked, nil
}

// GetArtifactRef 根据 ref_id 查询归档引用记录。
func (r *PostgresAgentArtifactRepo) GetArtifactRef(ctx context.Context, refID string) (*AgentArtifactRefRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return nil, errors.New("postgres store 未初始化")
	}
	rid := strings.TrimSpace(refID)
	if rid == "" {
		return nil, fmt.Errorf("%w: ref_id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	row := r.pg.db.QueryRowContext(qCtx,
		`SELECT `+agentArtifactSelectColumns+` FROM agent_artifact_refs WHERE ref_id = $1`, rid)
	rec, err := scanAgentArtifactRow(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, wrapDBError(err)
	}
	return &rec, nil
}

// ListSessionArtifactRefs 列举指定会话的归档引用（按 created_at 降序；永不返回 nil 切片）。
func (r *PostgresAgentArtifactRepo) ListSessionArtifactRefs(ctx context.Context, sessionID string, includeRevoked bool) ([]AgentArtifactRefRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return []AgentArtifactRefRecord{}, errors.New("postgres store 未初始化")
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return []AgentArtifactRefRecord{}, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	query := `SELECT ` + agentArtifactSelectColumns + ` FROM agent_artifact_refs WHERE session_id = $1`
	if !includeRevoked {
		query += ` AND revoked_at IS NULL`
	}
	query += ` ORDER BY created_at DESC`
	rows, err := r.pg.db.QueryContext(qCtx, query, sid)
	if err != nil {
		return []AgentArtifactRefRecord{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]AgentArtifactRefRecord, 0)
	for rows.Next() {
		rec, scanErr := scanAgentArtifactRow(rows)
		if scanErr != nil {
			return []AgentArtifactRefRecord{}, wrapDBError(scanErr)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return []AgentArtifactRefRecord{}, wrapDBError(err)
	}
	return out, nil
}

// SessionArtifactBytes 统计指定会话当前未吊销且未过期归档的总字节数。
func (r *PostgresAgentArtifactRepo) SessionArtifactBytes(ctx context.Context, sessionID string, now time.Time) (int64, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return 0, errors.New("postgres store 未初始化")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var total int64
	err := r.pg.db.QueryRowContext(qCtx,
		`SELECT COALESCE(SUM(archived_bytes), 0) FROM agent_artifact_refs
		 WHERE session_id = $1 AND revoked_at IS NULL AND expires_at > $2`,
		strings.TrimSpace(sessionID), now.UTC()).Scan(&total)
	if err != nil {
		return 0, wrapDBError(err)
	}
	return total, nil
}

// ListOldestActiveSessionArtifacts 按创建时间升序返回会话当前有效归档（供配额淘汰）。
func (r *PostgresAgentArtifactRepo) ListOldestActiveSessionArtifacts(ctx context.Context, sessionID string, now time.Time, limit int) ([]AgentArtifactRefRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return []AgentArtifactRefRecord{}, errors.New("postgres store 未初始化")
	}
	if limit <= 0 {
		limit = 50
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.db.QueryContext(qCtx,
		`SELECT `+agentArtifactSelectColumns+` FROM agent_artifact_refs
		 WHERE session_id = $1 AND revoked_at IS NULL AND expires_at > $2
		 ORDER BY created_at ASC, ref_id ASC LIMIT $3`,
		strings.TrimSpace(sessionID), now.UTC(), limit)
	if err != nil {
		return []AgentArtifactRefRecord{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]AgentArtifactRefRecord, 0)
	for rows.Next() {
		rec, scanErr := scanAgentArtifactRow(rows)
		if scanErr != nil {
			return []AgentArtifactRefRecord{}, wrapDBError(scanErr)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return []AgentArtifactRefRecord{}, wrapDBError(err)
	}
	return out, nil
}

// RevokeArtifactRef 标记单条归档引用为已吊销。
func (r *PostgresAgentArtifactRepo) RevokeArtifactRef(ctx context.Context, refID string, at time.Time) error {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return errors.New("postgres store 未初始化")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.db.ExecContext(qCtx,
		`UPDATE agent_artifact_refs SET revoked_at = $2 WHERE ref_id = $1 AND revoked_at IS NULL`,
		strings.TrimSpace(refID), at.UTC())
	return wrapDBError(err)
}

// RevokeSessionArtifacts 立即吊销指定会话下全部未吊销归档并返回受影响记录（供异步对象清理）。
func (r *PostgresAgentArtifactRepo) RevokeSessionArtifacts(ctx context.Context, sessionID string, at time.Time) ([]AgentArtifactRefRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return []AgentArtifactRefRecord{}, errors.New("postgres store 未初始化")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.db.QueryContext(qCtx,
		`UPDATE agent_artifact_refs SET revoked_at = $2
		 WHERE session_id = $1 AND revoked_at IS NULL
		 RETURNING `+agentArtifactSelectColumns,
		strings.TrimSpace(sessionID), at.UTC())
	if err != nil {
		return []AgentArtifactRefRecord{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]AgentArtifactRefRecord, 0)
	for rows.Next() {
		rec, scanErr := scanAgentArtifactRow(rows)
		if scanErr != nil {
			return []AgentArtifactRefRecord{}, wrapDBError(scanErr)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return []AgentArtifactRefRecord{}, wrapDBError(err)
	}
	return out, nil
}

// ListExpiredOrRevokedArtifacts 列举已过期或已吊销的归档引用（供周期 GC）。
func (r *PostgresAgentArtifactRepo) ListExpiredOrRevokedArtifacts(ctx context.Context, now time.Time, limit int, after ArtifactGCCursor) ([]AgentArtifactRefRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return []AgentArtifactRefRecord{}, errors.New("postgres store 未初始化")
	}
	if limit <= 0 {
		limit = 200
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.db.QueryContext(qCtx,
		`SELECT `+agentArtifactSelectColumns+` FROM agent_artifact_refs
		 WHERE (revoked_at IS NOT NULL OR expires_at <= $1)
		   AND (expires_at, ref_id) > ($3, $4)
		 ORDER BY expires_at, ref_id LIMIT $2`,
		now.UTC(), limit, after.ExpiresAt.UTC(), after.RefID)
	if err != nil {
		return []AgentArtifactRefRecord{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]AgentArtifactRefRecord, 0)
	for rows.Next() {
		rec, scanErr := scanAgentArtifactRow(rows)
		if scanErr != nil {
			return []AgentArtifactRefRecord{}, wrapDBError(scanErr)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return []AgentArtifactRefRecord{}, wrapDBError(err)
	}
	return out, nil
}

// DeleteArtifactRef 物理删除单条归档引用元数据（仅在底层对象确认删除后调用）。
func (r *PostgresAgentArtifactRepo) DeleteArtifactRef(ctx context.Context, refID string) error {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return errors.New("postgres store 未初始化")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.db.ExecContext(qCtx,
		`DELETE FROM agent_artifact_refs WHERE ref_id = $1`, strings.TrimSpace(refID))
	return wrapDBError(err)
}
