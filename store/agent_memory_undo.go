package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// MemoryUndoRequest 标识一条回合内新建的个人记忆。用户身份始终取自请求上下文。
type MemoryUndoRequest struct {
	SessionID        string `json:"session_id"`
	TurnID           string `json:"turn_id"`
	ID               string `json:"id"`
	ExpectedRevision int64  `json:"expected_revision"`
}

// CreationIndex 只匹配可信保存记录。旧记录未标明操作类型，不能推测为新建。
func (req MemoryUndoRequest) CreationIndex(saved []TurnMemorySavedItem) int {
	for i, item := range saved {
		if item.Destination == "memory" && item.Operation == MemoryOperationCreate && item.ID == req.ID &&
			item.Revision > 0 && item.Revision == req.ExpectedRevision {
			return i
		}
	}
	return -1
}

// UndoTurnMemory 锁定本人回合，校验原始事件，再原子地删除正式项、写入墓碑并移除保存事件。
func (r *PostgresAgentTurnMemoryRecallRepo) UndoTurnMemory(ctx context.Context, userID string, req MemoryUndoRequest) error {
	uid := strings.TrimSpace(userID)
	if uid == "" || req.SessionID == "" || req.TurnID == "" || req.ID == "" || req.ExpectedRevision <= 0 {
		return ErrValidation
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(qCtx, nil)
	if err != nil {
		return wrapDBError(err)
	}
	defer tx.Rollback()
	var raw []byte
	if err := tx.QueryRowContext(qCtx, `SELECT saved_json FROM agent_turn_memory_recalls
		WHERE session_id = $1 AND turn_id = $2 AND user_id = $3 FOR UPDATE`,
		req.SessionID, req.TurnID, uid).Scan(&raw); err != nil {
		return wrapDBError(err)
	}
	var saved []TurnMemorySavedItem
	if err := json.Unmarshal(raw, &saved); err != nil {
		return err
	}
	idx := req.CreationIndex(saved)
	if idx < 0 {
		return ErrConflict
	}
	if err := deletePersonalMemoryTx(qCtx, tx, uid, req.ID, req.ExpectedRevision); err != nil {
		return err
	}
	// 按数组下标移除单条事件，保留其他事件及其未知字段。
	if err := checkRowsAffected(tx.ExecContext(qCtx, `UPDATE agent_turn_memory_recalls
		SET saved_json = saved_json - $4::integer, updated_at = NOW()
		WHERE session_id = $1 AND turn_id = $2 AND user_id = $3`, req.SessionID, req.TurnID, uid, idx)); err != nil {
		return err
	}
	return wrapDBError(tx.Commit())
}

func deletePersonalMemoryTx(ctx context.Context, tx *sql.Tx, uid, id string, expectedRevision int64) error {
	// 先无锁读取内容，遵循先哈希锁、后正式表行锁的顺序，DELETE 再核对版本。
	var title, hash string
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT title, content_hash, revision FROM agent_personal_memories
		WHERE user_id = $1 AND id = $2`, uid, id).Scan(&title, &hash, &revision); err != nil {
		return wrapDBError(err)
	}
	if expectedRevision > 0 && expectedRevision != revision {
		return ErrConflict
	}
	if err := lockPersonalMemoryHash(ctx, tx, uid, hash); err != nil {
		return err
	}
	err := checkRowsAffected(tx.ExecContext(ctx, `DELETE FROM agent_personal_memories
		WHERE user_id = $1 AND id = $2 AND revision = $3`, uid, id, revision))
	if errors.Is(err, ErrNotFound) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	return suppressPersonalMemoryHash(ctx, tx, uid, hash, title)
}

// SavedMemoryRevisions 区分正式项和待处理建议各自的 ID 空间。
type SavedMemoryRevisions struct {
	Personal map[string]int64
	Scopes   map[string]SavedMemoryScope
	Pending  map[string]int64
}

type SavedMemoryScope struct {
	Cluster, Namespace string
}

// CurrentSavedRevisions 批量核对会话保存项的当前版本，避免逐条查询。
func (r *PostgresAgentTurnMemoryRecallRepo) CurrentSavedRevisions(ctx context.Context, userID string, memoryIDs, inboxIDs []string) (SavedMemoryRevisions, error) {
	out := SavedMemoryRevisions{Personal: make(map[string]int64), Scopes: make(map[string]SavedMemoryScope), Pending: make(map[string]int64)}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx, `SELECT false, id, revision, cluster_scope, namespace_scope FROM agent_personal_memories
		WHERE user_id = $1 AND id IN (SELECT jsonb_array_elements_text($2::jsonb))
		AND (status IN ('invalidated','contested') OR (status='active' AND `+personalWithinTTL+`))
		UNION ALL
		SELECT true, id, revision, '', '' FROM agent_personal_memory_inbox
		WHERE user_id = $1 AND status = 'pending' AND id IN (SELECT jsonb_array_elements_text($3::jsonb))`,
		userID, encodeStringSliceJSON(memoryIDs), encodeStringSliceJSON(inboxIDs))
	if err != nil {
		return out, wrapDBError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var pending bool
		var id string
		var revision int64
		var scope SavedMemoryScope
		if err := rows.Scan(&pending, &id, &revision, &scope.Cluster, &scope.Namespace); err != nil {
			return out, wrapDBError(err)
		}
		if pending {
			out.Pending[id] = revision
		} else {
			out.Personal[id] = revision
			out.Scopes[id] = scope
		}
	}
	return out, wrapDBError(rows.Err())
}
