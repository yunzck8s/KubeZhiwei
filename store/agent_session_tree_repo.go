package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrBranchConflict 表示会话分支切换 CAS 冲突（active_leaf_entry_id 或 branch_revision 不匹配）。
var ErrBranchConflict = errors.New("session branch revision or leaf conflict")

// AgentSessionBranchState 描述 agent_sessions 上的树状分支头状态。
type AgentSessionBranchState struct {
	SessionID         string `json:"session_id"`
	ActiveLeafEntryID string `json:"active_leaf_entry_id,omitempty"`
	BranchRevision    int64  `json:"branch_revision"`
	Branched          bool   `json:"branched"`
}

// AgentWorkspaceCheckpointRecord 描述工作区文件快照元数据（对应 agent_workspace_checkpoints）。
type AgentWorkspaceCheckpointRecord struct {
	CheckpointID string          `json:"checkpoint_id"`
	SessionID    string          `json:"session_id"`
	OwnerUserID  string          `json:"owner_user_id,omitempty"`
	EntryID      string          `json:"entry_id,omitempty"`
	SourceTool   string          `json:"source_tool,omitempty"`
	Partial      bool            `json:"partial"`
	ManifestJSON json.RawMessage `json:"manifest"`
	SkippedJSON  json.RawMessage `json:"skipped"`
	TotalBytes   int64           `json:"total_bytes"`
	CreatedAt    time.Time       `json:"created_at"`
}

// AgentSessionTreeRepository 定义会话分支头 CAS 与工作区快照元数据持久化契约。
type AgentSessionTreeRepository interface {
	GetSessionBranchState(ctx context.Context, sessionID string) (*AgentSessionBranchState, error)
	SwitchSessionBranchCAS(ctx context.Context, sessionID, expectedLeaf string, expectedRevision int64, targetLeaf string) (*AgentSessionBranchState, error)

	CreateCheckpoint(ctx context.Context, rec *AgentWorkspaceCheckpointRecord) (*AgentWorkspaceCheckpointRecord, error)
	GetCheckpoint(ctx context.Context, sessionID, checkpointID string) (*AgentWorkspaceCheckpointRecord, error)
	ListCheckpointsBySession(ctx context.Context, sessionID string, limit int) ([]AgentWorkspaceCheckpointRecord, error)
	PruneCheckpoints(ctx context.Context, sessionID string, maxCount int, maxBytes int64) ([]string, error)
}

// PostgresAgentSessionTreeRepo 基于 PostgreSQL 18 的 AgentSessionTreeRepository 实现。
type PostgresAgentSessionTreeRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentSessionTreeRepo 创建 PostgreSQL 会话树与快照仓储实例。
func NewPostgresAgentSessionTreeRepo(pg *PostgresStore) *PostgresAgentSessionTreeRepo {
	return &PostgresAgentSessionTreeRepo{pg: pg}
}

func (r *PostgresAgentSessionTreeRepo) GetSessionBranchState(ctx context.Context, sessionID string) (*AgentSessionBranchState, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil, fmt.Errorf("%w: session_id is required", ErrValidation)
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	var st AgentSessionBranchState
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT id, COALESCE(active_leaf_entry_id, ''), branch_revision, branched
		 FROM agent_sessions
		 WHERE id = $1`,
		sid,
	).Scan(&st.SessionID, &st.ActiveLeafEntryID, &st.BranchRevision, &st.Branched)
	if err != nil {
		return nil, wrapDBError(err)
	}
	if st.BranchRevision <= 0 {
		st.BranchRevision = 1
	}
	return &st, nil
}

func (r *PostgresAgentSessionTreeRepo) SwitchSessionBranchCAS(ctx context.Context, sessionID, expectedLeaf string, expectedRevision int64, targetLeaf string) (*AgentSessionBranchState, error) {
	sid := strings.TrimSpace(sessionID)
	target := strings.TrimSpace(targetLeaf)
	expLeaf := strings.TrimSpace(expectedLeaf)
	if sid == "" || target == "" {
		return nil, fmt.Errorf("%w: session_id and target_leaf are required", ErrValidation)
	}
	if expectedRevision < 1 {
		return nil, fmt.Errorf("%w: expected_revision must be >= 1", ErrValidation)
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer func() { _ = tx.Rollback() }()

	var st AgentSessionBranchState
	err = tx.QueryRowContext(qCtx,
		`UPDATE agent_sessions
		 SET active_leaf_entry_id = $1,
		     branch_revision = branch_revision + 1,
		     branched = TRUE,
		     updated_at = NOW()
		 WHERE id = $2
		   AND branch_revision = $3
		   AND COALESCE(active_leaf_entry_id, '') = $4
		 RETURNING id, COALESCE(active_leaf_entry_id, ''), branch_revision, branched`,
		target, sid, expectedRevision, expLeaf,
	).Scan(&st.SessionID, &st.ActiveLeafEntryID, &st.BranchRevision, &st.Branched)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrBranchConflict
		}
		return nil, wrapDBError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapDBError(err)
	}
	return &st, nil
}

func scanWorkspaceCheckpoint(row interface{ Scan(dest ...any) error }) (*AgentWorkspaceCheckpointRecord, error) {
	var rec AgentWorkspaceCheckpointRecord
	var manifestRaw, skippedRaw []byte
	if err := row.Scan(
		&rec.CheckpointID, &rec.SessionID, &rec.OwnerUserID, &rec.EntryID,
		&rec.SourceTool, &rec.Partial, &manifestRaw, &skippedRaw,
		&rec.TotalBytes, &rec.CreatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	if len(manifestRaw) == 0 {
		rec.ManifestJSON = json.RawMessage(`[]`)
	} else {
		rec.ManifestJSON = append(json.RawMessage(nil), manifestRaw...)
	}
	if len(skippedRaw) == 0 {
		rec.SkippedJSON = json.RawMessage(`[]`)
	} else {
		rec.SkippedJSON = append(json.RawMessage(nil), skippedRaw...)
	}
	rec.CreatedAt = rec.CreatedAt.UTC()
	return &rec, nil
}

func (r *PostgresAgentSessionTreeRepo) CreateCheckpoint(ctx context.Context, rec *AgentWorkspaceCheckpointRecord) (*AgentWorkspaceCheckpointRecord, error) {
	if rec == nil {
		return nil, fmt.Errorf("%w: checkpoint record is required", ErrValidation)
	}
	cid := strings.TrimSpace(rec.CheckpointID)
	sid := strings.TrimSpace(rec.SessionID)
	if cid == "" || sid == "" {
		return nil, fmt.Errorf("%w: checkpoint_id and session_id are required", ErrValidation)
	}
	if len(cid) > 64 || len(sid) > 128 {
		return nil, fmt.Errorf("%w: checkpoint_id or session_id exceeds column limit", ErrValidation)
	}
	if rec.TotalBytes < 0 {
		return nil, fmt.Errorf("%w: total_bytes must be >= 0", ErrValidation)
	}
	manifestStr, err := normalizeJSONArrayText(rec.ManifestJSON)
	if err != nil {
		return nil, fmt.Errorf("%w: manifest: %v", ErrValidation, err)
	}
	skippedStr, err := normalizeJSONArrayText(rec.SkippedJSON)
	if err != nil {
		return nil, fmt.Errorf("%w: skipped: %v", ErrValidation, err)
	}
	createdAt := rec.CreatedAt.UTC()
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	out, err := scanWorkspaceCheckpoint(r.pg.DB().QueryRowContext(qCtx,
		`INSERT INTO agent_workspace_checkpoints (
			checkpoint_id, session_id, owner_user_id, entry_id, source_tool,
			partial, manifest_json, skipped_json, total_bytes, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, $9, $10)
		RETURNING checkpoint_id, session_id, owner_user_id, entry_id, source_tool,
		          partial, manifest_json, skipped_json, total_bytes, created_at`,
		cid, sid, strings.TrimSpace(rec.OwnerUserID), strings.TrimSpace(rec.EntryID),
		strings.TrimSpace(rec.SourceTool), rec.Partial, manifestStr, skippedStr,
		rec.TotalBytes, createdAt,
	))
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *PostgresAgentSessionTreeRepo) GetCheckpoint(ctx context.Context, sessionID, checkpointID string) (*AgentWorkspaceCheckpointRecord, error) {
	sid := strings.TrimSpace(sessionID)
	cid := strings.TrimSpace(checkpointID)
	if sid == "" || cid == "" {
		return nil, fmt.Errorf("%w: session_id and checkpoint_id are required", ErrValidation)
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	return scanWorkspaceCheckpoint(r.pg.DB().QueryRowContext(qCtx,
		`SELECT checkpoint_id, session_id, owner_user_id, entry_id, source_tool,
		        partial, manifest_json, skipped_json, total_bytes, created_at
		 FROM agent_workspace_checkpoints
		 WHERE session_id = $1 AND checkpoint_id = $2`,
		sid, cid,
	))
}

func (r *PostgresAgentSessionTreeRepo) ListCheckpointsBySession(ctx context.Context, sessionID string, limit int) ([]AgentWorkspaceCheckpointRecord, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil, fmt.Errorf("%w: session_id is required", ErrValidation)
	}
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT checkpoint_id, session_id, owner_user_id, entry_id, source_tool,
		        partial, manifest_json, skipped_json, total_bytes, created_at
		 FROM agent_workspace_checkpoints
		 WHERE session_id = $1
		 ORDER BY created_at DESC, checkpoint_id DESC
		 LIMIT $2`,
		sid, limit,
	)
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentWorkspaceCheckpointRecord, 0)
	for rows.Next() {
		rec, err := scanWorkspaceCheckpoint(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDBError(err)
	}
	return out, nil
}

func (r *PostgresAgentSessionTreeRepo) PruneCheckpoints(ctx context.Context, sessionID string, maxCount int, maxBytes int64) ([]string, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil, fmt.Errorf("%w: session_id is required", ErrValidation)
	}
	if maxCount <= 0 {
		maxCount = 30
	}
	if maxBytes <= 0 {
		maxBytes = 256 << 20
	}
	if r == nil || r.pg == nil || r.pg.DB() == nil {
		return nil, errors.New("postgres store is not initialized")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(qCtx,
		`SELECT checkpoint_id, total_bytes
		 FROM agent_workspace_checkpoints
		 WHERE session_id = $1
		 ORDER BY created_at DESC, checkpoint_id DESC`,
		sid,
	)
	if err != nil {
		return nil, wrapDBError(err)
	}
	type ckSize struct {
		id    string
		bytes int64
	}
	items := make([]ckSize, 0)
	for rows.Next() {
		var it ckSize
		if err := rows.Scan(&it.id, &it.bytes); err != nil {
			_ = rows.Close()
			return nil, wrapDBError(err)
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, wrapDBError(err)
	}
	_ = rows.Close()

	evicted := make([]string, 0)
	var keptBytes int64
	keptCount := 0
	for _, it := range items {
		if keptCount == 0 {
			keptCount++
			keptBytes += it.bytes
			continue
		}
		if keptCount >= maxCount || keptBytes+it.bytes > maxBytes {
			evicted = append(evicted, it.id)
			continue
		}
		keptCount++
		keptBytes += it.bytes
	}
	for _, cid := range evicted {
		if _, err := tx.ExecContext(qCtx,
			`DELETE FROM agent_workspace_checkpoints WHERE session_id = $1 AND checkpoint_id = $2`,
			sid, cid,
		); err != nil {
			return nil, wrapDBError(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapDBError(err)
	}
	return evicted, nil
}
