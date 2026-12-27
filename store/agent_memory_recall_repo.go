package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// TurnMemoryRecallItem 描述单回合召回并注入上下文的一条记忆/经验溯源条目。
type TurnMemoryRecallItem struct {
	Revision       int64    `json:"revision,omitempty"`
	NamespaceScope string   `json:"namespace_scope,omitempty"`
	Reason         string   `json:"reason,omitempty"`
	ID             string   `json:"id"`
	Layer          string   `json:"layer"`
	Kind           string   `json:"kind"`
	Title          string   `json:"title"`
	Category       string   `json:"category,omitempty"`
	ClusterScope   string   `json:"cluster_scope,omitempty"`
	Score          float64  `json:"score,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	VerifiedAt     string   `json:"verified_at,omitempty"`
	ExpiresAt      string   `json:"expires_at,omitempty"`
}

// TurnMemorySavedItem 描述单回合写入个人记忆或投递收件箱的一条记录摘要。
type TurnMemorySavedItem struct {
	ID          string  `json:"id,omitempty"`
	InboxID     string  `json:"inbox_id,omitempty"`
	Destination string  `json:"destination"`
	Kind        string  `json:"kind,omitempty"`
	Title       string  `json:"title,omitempty"`
	Content     string  `json:"content,omitempty"`
	SourceKind  string  `json:"source_kind,omitempty"`
	Confidence  float64 `json:"confidence,omitempty"`
	Operation   string  `json:"operation,omitempty"`
	Revision    int64   `json:"revision,omitempty"`
}

// AgentTurnMemoryRecallRecord 描述单回合的记忆召回与保存溯源快照。
type AgentTurnMemoryRecallRecord struct {
	Policy    TurnMemoryPolicy       `json:"-"`
	SessionID string                 `json:"session_id"`
	TurnID    string                 `json:"turn_id"`
	UserID    string                 `json:"-"`
	Recalls   []TurnMemoryRecallItem `json:"recalls"`
	Saved     []TurnMemorySavedItem  `json:"saved"`
}

// AgentTurnMemoryRecallRepository 定义回合级记忆召回与保存溯源持久化契约。
type AgentTurnMemoryRecallRepository interface {
	UpsertTurnRecalls(ctx context.Context, sessionID, turnID, userID string, recalls []TurnMemoryRecallItem) error
	AppendTurnSaved(ctx context.Context, sessionID, turnID, userID string, item TurnMemorySavedItem) error
	ListSessionTurnRecalls(ctx context.Context, sessionID string) (map[string]*AgentTurnMemoryRecallRecord, error)
	CurrentSavedRevisions(ctx context.Context, userID string, memoryIDs, inboxIDs []string) (SavedMemoryRevisions, error)
	UndoTurnMemory(ctx context.Context, userID string, req MemoryUndoRequest) error
	DeleteSessionTurnRecalls(ctx context.Context, sessionID string) error
}

// PostgresAgentTurnMemoryRecallRepo 基于 PostgreSQL（pgx/v5）的回合记忆溯源仓储实现。
type PostgresAgentTurnMemoryRecallRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentTurnMemoryRecallRepo 创建 PostgreSQL 回合记忆溯源仓储实例。
func NewPostgresAgentTurnMemoryRecallRepo(pg *PostgresStore) *PostgresAgentTurnMemoryRecallRepo {
	return &PostgresAgentTurnMemoryRecallRepo{pg: pg}
}

func decodeTurnRecallItemsJSON(raw string) []TurnMemoryRecallItem {
	out := make([]TurnMemoryRecallItem, 0)
	if strings.TrimSpace(raw) == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		return make([]TurnMemoryRecallItem, 0)
	}
	return out
}

func decodeTurnSavedItemsJSON(raw string) []TurnMemorySavedItem {
	out := make([]TurnMemorySavedItem, 0)
	if strings.TrimSpace(raw) == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		return make([]TurnMemorySavedItem, 0)
	}
	return out
}

// UpsertTurnRecalls 幂等写入指定回合的召回溯源列表，保留同回合已记录的 saved_json。
func (r *PostgresAgentTurnMemoryRecallRepo) UpsertTurnRecalls(ctx context.Context, sessionID, turnID, userID string, recalls []TurnMemoryRecallItem) error {
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if sid == "" || tid == "" {
		return fmt.Errorf("%w: session_id and turn_id are required", ErrValidation)
	}
	if recalls == nil {
		recalls = []TurnMemoryRecallItem{}
	}
	raw, err := json.Marshal(recalls)
	if err != nil {
		return fmt.Errorf("%w: marshal recalls: %v", ErrValidation, err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO agent_turn_memory_recalls (session_id, turn_id, user_id, recalls_json, saved_json, created_at, updated_at)
		 VALUES ($1, $2, $3, $4::jsonb, '[]'::jsonb, $5, $5)
		 ON CONFLICT (session_id, turn_id) DO UPDATE
		 SET recalls_json = EXCLUDED.recalls_json,
		     updated_at = EXCLUDED.updated_at
		 WHERE agent_turn_memory_recalls.user_id = EXCLUDED.user_id`,
		sid, tid, strings.TrimSpace(userID), string(raw), now,
	)
	return checkRowsAffected(res, err)
}

// AppendTurnSaved 原子追加单条记忆保存摘要至指定回合的 saved_json 数组。
func (r *PostgresAgentTurnMemoryRecallRepo) AppendTurnSaved(ctx context.Context, sessionID, turnID, userID string, item TurnMemorySavedItem) error {
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if sid == "" || tid == "" {
		return fmt.Errorf("%w: session_id and turn_id are required", ErrValidation)
	}
	raw, err := json.Marshal([]TurnMemorySavedItem{item})
	if err != nil {
		return fmt.Errorf("%w: marshal saved item: %v", ErrValidation, err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO agent_turn_memory_recalls (session_id, turn_id, user_id, recalls_json, saved_json, created_at, updated_at)
		 VALUES ($1, $2, $3, '[]'::jsonb, $4::jsonb, $5, $5)
		 ON CONFLICT (session_id, turn_id) DO UPDATE
		 SET saved_json = COALESCE(agent_turn_memory_recalls.saved_json, '[]'::jsonb) || EXCLUDED.saved_json,
		     updated_at = EXCLUDED.updated_at
		 WHERE agent_turn_memory_recalls.user_id = EXCLUDED.user_id`,
		sid, tid, strings.TrimSpace(userID), string(raw), now,
	)
	return checkRowsAffected(res, err)
}

// ListSessionTurnRecalls 按会话列出所有回合的记忆溯源快照，返回 turn_id -> record 映射（永不返回 nil）。
func (r *PostgresAgentTurnMemoryRecallRepo) ListSessionTurnRecalls(ctx context.Context, sessionID string) (map[string]*AgentTurnMemoryRecallRecord, error) {
	sid := strings.TrimSpace(sessionID)
	out := make(map[string]*AgentTurnMemoryRecallRecord)
	if sid == "" {
		return out, nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		`SELECT session_id, turn_id, user_id, recalls_json, saved_json
		 FROM agent_turn_memory_recalls
		 WHERE session_id = $1
		 ORDER BY created_at ASC, turn_id ASC`,
		sid,
	)
	if err != nil {
		return out, wrapDBError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var rec AgentTurnMemoryRecallRecord
		var recallsRaw, savedRaw string
		if serr := rows.Scan(&rec.SessionID, &rec.TurnID, &rec.UserID, &recallsRaw, &savedRaw); serr != nil {
			return out, wrapDBError(serr)
		}
		rec.Recalls = decodeTurnRecallItemsJSON(recallsRaw)
		rec.Saved = decodeTurnSavedItemsJSON(savedRaw)
		copyRec := rec
		out[rec.TurnID] = &copyRec
	}
	return out, wrapDBError(rows.Err())
}

// DeleteSessionTurnRecalls 删除指定会话下的全部回合记忆溯源记录（不存在时静默成功）。
func (r *PostgresAgentTurnMemoryRecallRepo) DeleteSessionTurnRecalls(ctx context.Context, sessionID string) error {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx,
		`DELETE FROM agent_turn_memory_recalls WHERE session_id = $1`,
		sid,
	)
	return wrapDBError(err)
}

type TurnMemoryPolicy struct {
	PolicyRevision, PreferenceRevision, PlatformRevision int64
	Disabled, AllowConsolidation                         bool
}

func (r *PostgresAgentTurnMemoryRecallRepo) SaveMemoryPolicy(ctx context.Context, sid, tid, uid string, p TurnMemoryPolicy) error {
	ctx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	result, err := r.pg.DB().ExecContext(ctx, `INSERT INTO agent_turn_memory_recalls(session_id,turn_id,user_id,policy_revision,preference_revision,platform_revision,memory_disabled,allow_consolidation)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)
 ON CONFLICT(session_id,turn_id) DO UPDATE SET
 memory_disabled=agent_turn_memory_recalls.memory_disabled OR EXCLUDED.memory_disabled,
 allow_consolidation=agent_turn_memory_recalls.allow_consolidation AND EXCLUDED.allow_consolidation
 WHERE agent_turn_memory_recalls.user_id=EXCLUDED.user_id`, sid, tid, uid, p.PolicyRevision, p.PreferenceRevision, p.PlatformRevision, p.Disabled, p.AllowConsolidation)
	return checkRowsAffected(result, err)
}

func (r *PostgresAgentTurnMemoryRecallRepo) SessionAllowsConsolidation(ctx context.Context, sid string) bool {
	ctx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var ok bool
	return r.pg.DB().QueryRowContext(ctx, `SELECT COALESCE(bool_and(allow_consolidation AND NOT memory_disabled),FALSE) FROM agent_turn_memory_recalls WHERE session_id=$1`, sid).Scan(&ok) == nil && ok
}
