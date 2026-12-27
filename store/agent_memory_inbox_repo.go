package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	MemoryInboxStatusPending  = "pending"
	MemoryInboxStatusAccepted = "accepted"
	MemoryInboxStatusRejected = "rejected"

	DreamScopeSystem   = "system"
	DreamScopePersonal = "personal"

	DreamStatusRunning   = "running"
	DreamStatusSucceeded = "succeeded"
	DreamStatusFailed    = "failed"
	DreamStatusSkipped   = "skipped"
)

// AgentPersonalMemoryInboxRecord 个人记忆收件箱条目（严禁跨用户访问，仅在 accept 后晋升至 agent_personal_memories）。
type AgentPersonalMemoryInboxRecord struct {
	ID              string   `json:"id"`
	UserID          string   `json:"user_id"`
	Kind            string   `json:"kind"`
	Title           string   `json:"title"`
	Content         string   `json:"content"`
	Tags            []string `json:"tags"`
	ContentHash     string   `json:"content_hash"`
	SourceSessionID string   `json:"source_session_id"`
	SourceKind      string   `json:"source_kind"`
	Confidence      float64  `json:"confidence"`
	Status          string   `json:"status"`
	Revision        int64    `json:"revision"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
}

// DreamGovernanceSuggestion 记录系统范围梦境巡检产出的治理建议（只建议，不自动删除）。
type DreamGovernanceSuggestion struct {
	Kind                string `json:"kind"` // expired | stale | duplicate
	ExperienceID        string `json:"experience_id"`
	RelatedExperienceID string `json:"related_experience_id,omitempty"`
	Title               string `json:"title"`
	Reason              string `json:"reason"`
}

// DreamRunStats 仅持久化计数，不含笔记、会话或模型输入。
type DreamRunStats struct {
	Checked         bool  `json:"checked"`
	ScannedMemories int   `json:"scanned_memories"`
	ArchivedCount   int   `json:"archived_count"`
	MergedCount     int   `json:"merged_count"`
	ConflictCount   int   `json:"conflict_count"`
	SkippedCount    int   `json:"skipped_count"`
	FailedCount     int   `json:"failed_count"`
	ElapsedMS       int64 `json:"elapsed_ms"`
}

// AgentMemoryDreamRunRecord 记录一次梦境整理任务执行快照。
type AgentMemoryDreamRunRecord struct {
	DreamRunStats
	RunID                 string                      `json:"run_id"`
	Scope                 string                      `json:"scope"`
	UserID                string                      `json:"user_id"`
	Status                string                      `json:"status"`
	ScannedSessions       int                         `json:"scanned_sessions"`
	ProposedCount         int                         `json:"proposed_count"`
	DedupedCount          int                         `json:"deduped_count"`
	GovernanceSuggestions []DreamGovernanceSuggestion `json:"governance_suggestions"`
	StartedAt             string                      `json:"started_at"`
	FinishedAt            string                      `json:"finished_at,omitempty"`
	ErrorMsg              string                      `json:"error_msg,omitempty"`
}

// PersonalMemoryPreferences 描述用户个人记忆与自动提炼偏好开关。
type PersonalMemoryPreferences struct {
	AutoMemoryEnabled      bool  `json:"auto_memory_enabled"`
	HygieneEnabled         bool  `json:"hygiene_enabled"`
	Revision               int64 `json:"revision"`
	DreamEnabled           bool  `json:"dream_enabled"`
	MemoryAutoWrite        bool  `json:"memory_auto_write"`
	PostTurnExtractEnabled bool  `json:"post_turn_extract_enabled"`
}

// PersonalMemoryPreferencesPatch 的 nil 表示保留对应开关，显式 false 仍会写入。
type PersonalMemoryPreferencesPatch struct {
	AutoMemoryEnabled, HygieneEnabled *bool
	ExpectedRevision                  int64
	DreamEnabled                      *bool
	MemoryAutoWrite                   *bool
	PostTurnExtractEnabled            *bool
}

// AgentMemoryInboxRepository 定义个人记忆收件箱、去重墓碑、梦境开关与运行记录仓储契约。
type AgentMemoryInboxRepository interface {
	ProposeInboxItem(ctx context.Context, rec *AgentPersonalMemoryInboxRecord) (bool, error)
	WriteExtractedMemory(ctx context.Context, userID, sessionID string, rec AgentPersonalMemoryRecord) (*AgentPersonalMemoryRecord, error)
	ListInboxItems(ctx context.Context, userID, status string, limit int) ([]AgentPersonalMemoryInboxRecord, error)
	GetInboxItem(ctx context.Context, userID, id string) (*AgentPersonalMemoryInboxRecord, error)
	DecideInboxItem(ctx context.Context, userID, id, decision string, expectedRevision int64) (*AgentPersonalMemoryInboxRecord, *AgentPersonalMemoryRecord, error)
	SuppressPersonalMemoryHash(ctx context.Context, userID, contentHash, title string) error
	IsContentHashSuppressed(ctx context.Context, userID, contentHash string) (bool, error)
	PersonalMemoryHashExists(ctx context.Context, userID, contentHash string) (bool, error)

	ListDreamEnabledUsers(ctx context.Context) ([]string, error)
	IsUserDreamEnabled(ctx context.Context, userID string) (bool, error)
	SetUserDreamEnabled(ctx context.Context, userID string, enabled bool) error
	GetUserMemoryPreferences(ctx context.Context, userID string) (PersonalMemoryPreferences, error)
	PatchUserMemoryPreferences(ctx context.Context, userID string, patch PersonalMemoryPreferencesPatch) (PersonalMemoryPreferences, error)
	SetUserMemoryPreferences(ctx context.Context, userID string, prefs PersonalMemoryPreferences) error

	CreateDreamRun(ctx context.Context, run *AgentMemoryDreamRunRecord) error
	FinishDreamRun(ctx context.Context, run *AgentMemoryDreamRunRecord) error
	ListDreamRuns(ctx context.Context, scope, userID string, limit int) ([]AgentMemoryDreamRunRecord, error)
}

// PostgresAgentMemoryInboxRepo 基于 PostgreSQL 18 的收件箱与梦境运行仓储实现。
type PostgresAgentMemoryInboxRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentMemoryInboxRepo 创建 PostgreSQL 个人记忆收件箱与梦境仓储实例。
func NewPostgresAgentMemoryInboxRepo(pg *PostgresStore) *PostgresAgentMemoryInboxRepo {
	return &PostgresAgentMemoryInboxRepo{pg: pg}
}

const inboxColumns = `id, user_id, kind, title, content, tags_json, content_hash, source_session_id, source_kind, confidence, status, revision, created_at, updated_at`
const inboxSelectColumns = `SELECT ` + inboxColumns + ` FROM agent_personal_memory_inbox`

func scanInboxItem(scanner interface{ Scan(dest ...any) error }) (*AgentPersonalMemoryInboxRecord, error) {
	var rec AgentPersonalMemoryInboxRecord
	var tagsRaw string
	var createdAt, updatedAt time.Time
	if err := scanner.Scan(
		&rec.ID, &rec.UserID, &rec.Kind, &rec.Title, &rec.Content, &tagsRaw,
		&rec.ContentHash, &rec.SourceSessionID, &rec.SourceKind, &rec.Confidence, &rec.Status, &rec.Revision,
		&createdAt, &updatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	rec.Tags = decodeStringSliceJSON(tagsRaw)
	rec.ContentHash = strings.TrimSpace(rec.ContentHash)
	rec.CreatedAt = formatRFC3339UTC(createdAt)
	rec.UpdatedAt = formatRFC3339UTC(updatedAt)
	return &rec, nil
}

// 锁序为来源会话、用户内容哈希、收件箱或正式记忆行。尚未写入任一表的内容也必须串行判重。
func lockPersonalMemoryHash(ctx context.Context, tx *sql.Tx, uid, hash string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, advisoryLockKey("agent_memory:"+uid+":"+hash))
	return wrapDBError(err)
}

func lockExtractionSession(ctx context.Context, tx *sql.Tx, uid, sessionID string) error {
	var id string
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM agent_sessions WHERE id = $1 AND owner_user_id = $2 FOR KEY SHARE`,
		strings.TrimSpace(sessionID), uid).Scan(&id)
	return wrapDBError(err)
}

// WriteExtractedMemory 在同一事务中检查会话、所有收件箱状态及正式库，再新建或更新提炼结果。
func (r *PostgresAgentMemoryInboxRepo) WriteExtractedMemory(ctx context.Context, userID, sessionID string, rec AgentPersonalMemoryRecord) (*AgentPersonalMemoryRecord, error) {
	rec.UserID = strings.TrimSpace(userID)
	rec.ID = strings.TrimSpace(rec.ID)
	rec.SourceKind = MemorySourceKindAutoExtract
	hash := ComputeMemoryContentHash(rec.Title, rec.Content)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer tx.Rollback()
	if err := lockExtractionSession(qCtx, tx, rec.UserID, sessionID); err != nil {
		return nil, err
	}
	if err := lockPersonalMemoryHash(qCtx, tx, rec.UserID, hash); err != nil {
		return nil, err
	}
	var exists bool
	err = tx.QueryRowContext(qCtx,
		`SELECT EXISTS (SELECT 1 FROM agent_personal_memory_inbox WHERE user_id = $1 AND content_hash = $2)
		     OR EXISTS (SELECT 1 FROM agent_personal_memory_tombstones WHERE user_id=$1 AND cluster_scope='' AND namespace_scope='' AND content_hash=$2)
		     OR EXISTS (SELECT 1 FROM agent_personal_memories WHERE user_id = $1 AND content_hash = $2)`,
		rec.UserID, hash).Scan(&exists)
	if err != nil {
		return nil, wrapDBError(err)
	}
	if exists {
		return nil, nil
	}
	if err := upsertPersonalMemory(qCtx, tx, &rec, rec.ID != ""); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapDBError(err)
	}
	return &rec, nil
}

// ProposeInboxItem 以 (user_id, content_hash) 幂等写入收件箱；已存在（含 pending/accepted/rejected 墓碑）则静默跳过并返回 false。
func (r *PostgresAgentMemoryInboxRepo) ProposeInboxItem(ctx context.Context, rec *AgentPersonalMemoryInboxRecord) (bool, error) {
	if rec == nil || strings.TrimSpace(rec.UserID) == "" || strings.TrimSpace(rec.Title) == "" || strings.TrimSpace(rec.Content) == "" {
		return false, fmt.Errorf("%w: user_id, title, and content are required", ErrValidation)
	}
	rec.UserID = strings.TrimSpace(rec.UserID)
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = "pmi-" + uuid.NewString()[:10]
	} else {
		rec.ID = strings.TrimSpace(rec.ID)
	}
	rec.Kind = strings.TrimSpace(rec.Kind)
	if rec.Kind == "" {
		rec.Kind = PersonalMemoryKindNote
	}
	if rec.Kind != PersonalMemoryKindInstruction && rec.Kind != PersonalMemoryKindNote {
		return false, fmt.Errorf("%w: invalid personal memory kind %q", ErrValidation, rec.Kind)
	}
	rec.SourceKind = strings.TrimSpace(rec.SourceKind)
	if rec.SourceKind == "" {
		rec.SourceKind = MemorySourceKindDream
	}
	rec.ContentHash = ComputeMemoryContentHash(rec.Title, rec.Content)
	rec.Tags = nonNilStrings(rec.Tags)
	if rec.Confidence <= 0 {
		rec.Confidence = 0.7
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return false, wrapDBError(err)
	}
	defer tx.Rollback()
	if rec.SourceKind == MemorySourceKindAutoExtract || strings.TrimSpace(rec.SourceSessionID) != "" {
		if err := lockExtractionSession(qCtx, tx, rec.UserID, rec.SourceSessionID); err != nil {
			return false, err
		}
	}
	if err := lockPersonalMemoryHash(qCtx, tx, rec.UserID, rec.ContentHash); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(qCtx,
		`INSERT INTO agent_personal_memory_inbox (`+inboxColumns+`)
		 SELECT $1, $2::varchar, $3, $4, $5, $6::jsonb, $7::char(64), $8, $9, $10, 'pending', 1, $11::timestamptz, $11::timestamptz
		 WHERE NOT EXISTS (SELECT 1 FROM agent_personal_memories WHERE user_id = $2::varchar AND content_hash = $7::char(64))
		   AND NOT EXISTS (SELECT 1 FROM agent_personal_memory_tombstones WHERE user_id = $2::varchar AND cluster_scope='' AND namespace_scope='' AND content_hash = $7::char(64))
		 ON CONFLICT (user_id, content_hash) DO NOTHING`,
		rec.ID, rec.UserID, rec.Kind, strings.TrimSpace(rec.Title), rec.Content,
		encodeStringSliceJSON(rec.Tags), rec.ContentHash, strings.TrimSpace(rec.SourceSessionID),
		rec.SourceKind, rec.Confidence, now,
	)
	if err != nil {
		return false, wrapDBError(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapDBError(err)
	}
	if err := tx.Commit(); err != nil {
		return false, wrapDBError(err)
	}
	rec.Status = MemoryInboxStatusPending
	rec.Revision = 1
	rec.CreatedAt = formatRFC3339UTC(now)
	rec.UpdatedAt = rec.CreatedAt
	return n == 1, nil
}

// ListInboxItems 仅返回指定用户的收件箱条目（严格 user_id 隔离，永不返回 nil 切片）。
func (r *PostgresAgentMemoryInboxRepo) ListInboxItems(ctx context.Context, userID, status string, limit int) ([]AgentPersonalMemoryInboxRecord, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return []AgentPersonalMemoryInboxRecord{}, fmt.Errorf("%w: user_id is required", ErrValidation)
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	clauses := []string{"user_id = $1"}
	args := []any{uid}
	if st := strings.TrimSpace(status); st != "" {
		args = append(args, st)
		clauses = append(clauses, fmt.Sprintf("status = $%d", len(args)))
	}
	args = append(args, limit)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		inboxSelectColumns+` WHERE `+strings.Join(clauses, " AND ")+fmt.Sprintf(` ORDER BY updated_at DESC, id ASC LIMIT $%d`, len(args)),
		args...,
	)
	if err != nil {
		return []AgentPersonalMemoryInboxRecord{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]AgentPersonalMemoryInboxRecord, 0)
	for rows.Next() {
		rec, serr := scanInboxItem(rows)
		if serr != nil {
			return []AgentPersonalMemoryInboxRecord{}, serr
		}
		out = append(out, *rec)
	}
	return out, wrapDBError(rows.Err())
}

// GetInboxItem 仅读取当前用户归属的单条收件箱条目。
func (r *PostgresAgentMemoryInboxRepo) GetInboxItem(ctx context.Context, userID, id string) (*AgentPersonalMemoryInboxRecord, error) {
	uid := strings.TrimSpace(userID)
	iid := strings.TrimSpace(id)
	if uid == "" || iid == "" {
		return nil, fmt.Errorf("%w: user_id and id are required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanInboxItem(r.pg.DB().QueryRowContext(qCtx,
		inboxSelectColumns+` WHERE id = $1 AND user_id = $2`,
		iid, uid,
	))
}

// DecideInboxItem 在单一事务内执行乐观并发审批；仅 decision="accept" 会晋升至 agent_personal_memories。
func (r *PostgresAgentMemoryInboxRepo) DecideInboxItem(ctx context.Context, userID, id, decision string, expectedRevision int64) (*AgentPersonalMemoryInboxRecord, *AgentPersonalMemoryRecord, error) {
	uid := strings.TrimSpace(userID)
	iid := strings.TrimSpace(id)
	dec := strings.ToLower(strings.TrimSpace(decision))
	if uid == "" || iid == "" {
		return nil, nil, fmt.Errorf("%w: user_id and id are required", ErrValidation)
	}
	var targetStatus string
	switch dec {
	case "accept":
		targetStatus = MemoryInboxStatusAccepted
	case "reject":
		targetStatus = MemoryInboxStatusRejected
	default:
		return nil, nil, fmt.Errorf("%w: decision must be accept or reject", ErrValidation)
	}
	if expectedRevision <= 0 {
		return nil, nil, fmt.Errorf("%w: expected_revision must be > 0", ErrValidation)
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return nil, nil, wrapDBError(err)
	}
	defer tx.Rollback()

	// 先读不可变的哈希，再按统一顺序持有哈希锁和行锁，避免与删除写墓碑互锁。
	var hash string
	if err := tx.QueryRowContext(qCtx,
		`SELECT content_hash FROM agent_personal_memory_inbox WHERE id = $1 AND user_id = $2`,
		iid, uid).Scan(&hash); err != nil {
		return nil, nil, wrapDBError(err)
	}
	if err := lockPersonalMemoryHash(qCtx, tx, uid, hash); err != nil {
		return nil, nil, err
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	updated, err := scanInboxItem(tx.QueryRowContext(qCtx,
		`UPDATE agent_personal_memory_inbox
		 SET status = $1, revision = revision + 1, updated_at = $2
		 WHERE id = $3 AND user_id = $4 AND revision = $5 AND content_hash = $6 AND status = 'pending'
		 RETURNING `+inboxColumns,
		targetStatus, now, iid, uid, expectedRevision, hash,
	))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, nil, ErrConflict
		}
		return nil, nil, err
	}

	var promoted *AgentPersonalMemoryRecord
	if dec == "accept" {
		promoted, err = scanPersonalMemory(tx.QueryRowContext(qCtx,
			personalMemorySelectColumns+` WHERE user_id = $1 AND content_hash = $2 ORDER BY updated_at DESC, id ASC LIMIT 1`,
			uid, hash))
		if errors.Is(err, ErrNotFound) {
			promoted = &AgentPersonalMemoryRecord{
				UserID: uid, Kind: updated.Kind, Title: updated.Title, Content: updated.Content,
				Status: PersonalMemoryActive, UserEdited: true,
				Tags: nonNilStrings(updated.Tags), Confidence: updated.Confidence, SourceKind: updated.SourceKind,
			}
			err = upsertPersonalMemory(qCtx, tx, promoted, false)
		}
		if err != nil {
			return nil, nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, wrapDBError(err)
	}
	return updated, promoted, nil
}

// SuppressPersonalMemoryHash 为已删除的个人记忆写入 rejected 墓碑，防止后续梦境整理重新提议。
func (r *PostgresAgentMemoryInboxRepo) SuppressPersonalMemoryHash(ctx context.Context, userID, contentHash, title string) error {
	uid := strings.TrimSpace(userID)
	h := strings.TrimSpace(contentHash)
	if uid == "" || h == "" {
		return nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return wrapDBError(err)
	}
	defer tx.Rollback()
	if err := lockPersonalMemoryHash(qCtx, tx, uid, h); err != nil {
		return err
	}
	if err := suppressPersonalMemoryHash(qCtx, tx, uid, h, title); err != nil {
		return err
	}
	return wrapDBError(tx.Commit())
}

func suppressPersonalMemoryHash(ctx context.Context, tx *sql.Tx, uid, h, title string) error {
	now := time.Now().UTC().Truncate(time.Millisecond)
	_, err := tx.ExecContext(ctx,
		`INSERT INTO agent_personal_memory_inbox
		 (id, user_id, kind, title, content, tags_json, content_hash, source_session_id, confidence, status, revision, created_at, updated_at)
		 VALUES ($1, $2, 'note', $3, '', '[]'::jsonb, $4, '', 0, 'rejected', 1, $5, $5)
		 ON CONFLICT (user_id, content_hash) DO UPDATE
		 SET status = 'rejected', revision = agent_personal_memory_inbox.revision + 1, updated_at = EXCLUDED.updated_at`,
		"pmi-tomb-"+uuid.NewString()[:8], uid, strings.TrimSpace(title), h, now,
	)
	return wrapDBError(err)
}

// IsContentHashSuppressed 判断指定用户的 content_hash 是否已在收件箱中标记为 rejected 墓碑。
func (r *PostgresAgentMemoryInboxRepo) IsContentHashSuppressed(ctx context.Context, userID, contentHash string) (bool, error) {
	uid := strings.TrimSpace(userID)
	h := strings.TrimSpace(contentHash)
	if uid == "" || h == "" {
		return false, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var suppressed bool
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT EXISTS (SELECT 1 FROM agent_personal_memory_inbox WHERE user_id = $1 AND content_hash = $2 AND status = 'rejected')
		OR EXISTS (SELECT 1 FROM agent_personal_memory_tombstones WHERE user_id=$1 AND cluster_scope='' AND namespace_scope='' AND content_hash=$2)`,
		uid, h,
	).Scan(&suppressed)
	return suppressed, wrapDBError(err)
}

// PersonalMemoryHashExists 判断该用户正式个人记忆中是否已存在相同 content_hash。
func (r *PostgresAgentMemoryInboxRepo) PersonalMemoryHashExists(ctx context.Context, userID, contentHash string) (bool, error) {
	uid := strings.TrimSpace(userID)
	h := strings.TrimSpace(contentHash)
	if uid == "" || h == "" {
		return false, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var exists bool
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT EXISTS (SELECT 1 FROM agent_personal_memories WHERE user_id = $1 AND content_hash = $2)`,
		uid, h,
	).Scan(&exists)
	return exists, wrapDBError(err)
}

// ListDreamEnabledUsers 旧版建议开关不能授权任务改动正式笔记。
func (r *PostgresAgentMemoryInboxRepo) ListDreamEnabledUsers(ctx context.Context) ([]string, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT user_id FROM user_ai_preferences WHERE hygiene_enabled = TRUE ORDER BY user_id ASC`,
	)
	if err != nil {
		return []string{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var uid string
		if serr := rows.Scan(&uid); serr != nil {
			return []string{}, wrapDBError(serr)
		}
		if strings.TrimSpace(uid) != "" {
			out = append(out, uid)
		}
	}
	return out, wrapDBError(rows.Err())
}

// IsUserDreamEnabled 判断指定用户是否显式开启个人梦境整理。
func (r *PostgresAgentMemoryInboxRepo) IsUserDreamEnabled(ctx context.Context, userID string) (bool, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return false, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var enabled bool
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT dream_enabled FROM user_ai_preferences WHERE user_id = $1`,
		uid,
	).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return enabled, wrapDBError(err)
}

// SetUserDreamEnabled 切换指定用户的 dream_enabled 开关（不覆盖其他模型偏好列）。
func (r *PostgresAgentMemoryInboxRepo) SetUserDreamEnabled(ctx context.Context, userID string, enabled bool) error {
	_, err := r.PatchUserMemoryPreferences(ctx, userID, PersonalMemoryPreferencesPatch{DreamEnabled: &enabled})
	return err
}

// GetUserMemoryPreferences 读取用户个人记忆偏好（未配置时默认 dream_enabled=false、memory_auto_write=false、post_turn_extract_enabled=true）。
func (r *PostgresAgentMemoryInboxRepo) GetUserMemoryPreferences(ctx context.Context, userID string) (PersonalMemoryPreferences, error) {
	defaults := PersonalMemoryPreferences{Revision: 1,
		DreamEnabled:           false,
		MemoryAutoWrite:        false,
		PostTurnExtractEnabled: true,
	}
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return defaults, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var out PersonalMemoryPreferences
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT `+memoryPreferenceColumns+` FROM user_ai_preferences WHERE user_id = $1`,
		uid,
	).Scan(&out.DreamEnabled, &out.MemoryAutoWrite, &out.PostTurnExtractEnabled, &out.AutoMemoryEnabled, &out.HygieneEnabled, &out.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return defaults, nil
	}
	if err != nil {
		return defaults, wrapDBError(err)
	}
	return out, nil
}

// PatchUserMemoryPreferences 仅合并请求中显式提供的开关，返回该语句写入的完整偏好。
func (r *PostgresAgentMemoryInboxRepo) PatchUserMemoryPreferences(ctx context.Context, userID string, patch PersonalMemoryPreferencesPatch) (PersonalMemoryPreferences, error) {
	var out PersonalMemoryPreferences
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return out, fmt.Errorf("%w: user_id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return out, wrapDBError(err)
	}
	defer tx.Rollback()
	// Old binaries still read the legacy flags. During mixed operation
	// a V4 client can withdraw consent, but must not activate either writer.
	if patch.AutoMemoryEnabled != nil && *patch.AutoMemoryEnabled || patch.HygieneEnabled != nil && *patch.HygieneEnabled {
		var mode string
		if err := tx.QueryRowContext(qCtx, `SELECT mode FROM agent_memory_rollout WHERE singleton FOR SHARE`).Scan(&mode); err != nil {
			return out, wrapDBError(err)
		}
		if mode != "active" && mode != "paused" {
			return out, ErrConflict
		}
	}
	out, err = lockMemoryPrefs(qCtx, tx, uid)
	if err != nil {
		return out, err
	}
	if err = out.ApplyMemoryPatch(patch); err != nil {
		return out, err
	}
	_, err = tx.ExecContext(qCtx, `UPDATE user_ai_preferences SET dream_enabled=$2,memory_auto_write=$3,post_turn_extract_enabled=$4,auto_memory_enabled=$5,hygiene_enabled=$6,memory_revision=$7,updated_at=NOW() WHERE user_id=$1`, uid, out.DreamEnabled, out.MemoryAutoWrite, out.PostTurnExtractEnabled, out.AutoMemoryEnabled, out.HygieneEnabled, out.Revision)
	if err != nil {
		return out, wrapDBError(err)
	}
	return out, wrapDBError(tx.Commit())
}

// SetUserMemoryPreferences 原子更新用户个人记忆偏好开关，保留全部模型与子代理偏好列。
func (r *PostgresAgentMemoryInboxRepo) SetUserMemoryPreferences(ctx context.Context, userID string, prefs PersonalMemoryPreferences) error {
	_, err := r.PatchUserMemoryPreferences(ctx, userID, PersonalMemoryPreferencesPatch{
		DreamEnabled: &prefs.DreamEnabled, MemoryAutoWrite: &prefs.MemoryAutoWrite, PostTurnExtractEnabled: &prefs.PostTurnExtractEnabled,
	})
	return err
}

// CreateDreamRun 写入一条梦境整理运行记录。
func (r *PostgresAgentMemoryInboxRepo) CreateDreamRun(ctx context.Context, run *AgentMemoryDreamRunRecord) error {
	if run == nil {
		return fmt.Errorf("%w: dream run is required", ErrValidation)
	}
	if strings.TrimSpace(run.RunID) == "" {
		run.RunID = "dr-" + uuid.NewString()[:12]
	}
	if run.GovernanceSuggestions == nil {
		run.GovernanceSuggestions = []DreamGovernanceSuggestion{}
	}
	suggRaw, _ := json.Marshal(run.GovernanceSuggestions)
	startedAt := time.Now().UTC().Truncate(time.Millisecond)
	if strings.TrimSpace(run.StartedAt) != "" {
		startedAt = parseFlexibleTime(run.StartedAt)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO agent_memory_dream_runs
		 (run_id, scope, user_id, status, scanned_sessions, proposed_count, deduped_count, governance_suggestions_json, started_at, finished_at, error_msg)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULL, $10)`,
		run.RunID, strings.TrimSpace(run.Scope), strings.TrimSpace(run.UserID), strings.TrimSpace(run.Status),
		run.ScannedSessions, run.ProposedCount, run.DedupedCount, string(suggRaw), startedAt, run.ErrorMsg,
	)
	if err != nil {
		return wrapDBError(err)
	}
	run.StartedAt = formatRFC3339UTC(startedAt)
	return nil
}

// FinishDreamRun 回填梦境整理运行结果与结束时间。
func (r *PostgresAgentMemoryInboxRepo) FinishDreamRun(ctx context.Context, run *AgentMemoryDreamRunRecord) error {
	if run == nil || strings.TrimSpace(run.RunID) == "" {
		return fmt.Errorf("%w: run_id is required", ErrValidation)
	}
	if run.GovernanceSuggestions == nil {
		run.GovernanceSuggestions = []DreamGovernanceSuggestion{}
	}
	suggRaw, _ := json.Marshal(run.GovernanceSuggestions)
	statsRaw, err := json.Marshal(run.DreamRunStats)
	if err != nil {
		return err
	}
	finishedAt := time.Now().UTC().Truncate(time.Millisecond)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_memory_dream_runs
		 SET status = $1, scanned_sessions = $2, proposed_count = $3, deduped_count = $4,
		     governance_suggestions_json = $5, finished_at = $6, error_msg = $7, stats_json = $9::jsonb
		 WHERE run_id = $8`,
		strings.TrimSpace(run.Status), run.ScannedSessions, run.ProposedCount, run.DedupedCount,
		string(suggRaw), finishedAt, run.ErrorMsg, strings.TrimSpace(run.RunID), string(statsRaw),
	)
	if err := checkRowsAffected(res, err); err != nil {
		return err
	}
	run.FinishedAt = formatRFC3339UTC(finishedAt)
	return nil
}

// ListDreamRuns 按 scope 与 user_id 列出梦境整理运行记录（永不返回 nil 切片）。
func (r *PostgresAgentMemoryInboxRepo) ListDreamRuns(ctx context.Context, scope, userID string, limit int) ([]AgentMemoryDreamRunRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	clauses := make([]string, 0, 2)
	args := make([]any, 0, 3)
	if sc := strings.TrimSpace(scope); sc != "" {
		args = append(args, sc)
		clauses = append(clauses, fmt.Sprintf("scope = $%d", len(args)))
	}
	if sc := strings.TrimSpace(scope); sc == DreamScopePersonal {
		args = append(args, strings.TrimSpace(userID))
		clauses = append(clauses, fmt.Sprintf("user_id = $%d", len(args)))
	} else if uid := strings.TrimSpace(userID); uid != "" {
		args = append(args, uid)
		clauses = append(clauses, fmt.Sprintf("user_id = $%d", len(args)))
	}
	query := `SELECT run_id, scope, user_id, status, scanned_sessions, proposed_count, deduped_count, governance_suggestions_json, started_at, finished_at, error_msg, stats_json FROM agent_memory_dream_runs`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	args = append(args, limit)
	query += fmt.Sprintf(` ORDER BY started_at DESC, run_id DESC LIMIT $%d`, len(args))

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx, query, args...)
	if err != nil {
		return []AgentMemoryDreamRunRecord{}, wrapDBError(err)
	}
	defer rows.Close()
	out := make([]AgentMemoryDreamRunRecord, 0)
	for rows.Next() {
		var rec AgentMemoryDreamRunRecord
		var suggRaw, statsRaw string
		var startedAt time.Time
		var finishedAt sql.NullTime
		if serr := rows.Scan(
			&rec.RunID, &rec.Scope, &rec.UserID, &rec.Status,
			&rec.ScannedSessions, &rec.ProposedCount, &rec.DedupedCount,
			&suggRaw, &startedAt, &finishedAt, &rec.ErrorMsg, &statsRaw,
		); serr != nil {
			return []AgentMemoryDreamRunRecord{}, wrapDBError(serr)
		}
		if err := json.Unmarshal([]byte(statsRaw), &rec.DreamRunStats); err != nil {
			return nil, err
		}
		rec.GovernanceSuggestions = []DreamGovernanceSuggestion{}
		if strings.TrimSpace(suggRaw) != "" {
			_ = json.Unmarshal([]byte(suggRaw), &rec.GovernanceSuggestions)
			if rec.GovernanceSuggestions == nil {
				rec.GovernanceSuggestions = []DreamGovernanceSuggestion{}
			}
		}
		rec.StartedAt = formatRFC3339UTC(startedAt)
		if finishedAt.Valid {
			rec.FinishedAt = formatRFC3339UTC(finishedAt.Time)
		}
		out = append(out, rec)
	}
	return out, wrapDBError(rows.Err())
}
