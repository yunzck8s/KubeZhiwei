package store

import (
	"context"
	"database/sql"
	"errors"
)

// BranchBySDKSession 按转录 ID 查会话。首轮条目可能早于 SDK 绑定，旧转录也可能没有元数据。
func (r *PostgresAgentSessionEntriesRepo) BranchBySDKSession(ctx context.Context, sid, uid string) (*AgentSessionBranchState, error) {
	ctx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return lookupSDKBranch(ctx, r.pg.DB(), sid, uid, false)
}

func lookupSDKBranch(ctx context.Context, q sqlExecutor, sid, uid string, lock bool) (*AgentSessionBranchState, error) {
	query := `SELECT id,COALESCE(active_leaf_entry_id,''),branch_revision,branched FROM agent_sessions
		WHERE sdk_session_id=$1 AND owner_user_id=$2`
	if lock {
		query += " FOR UPDATE"
	}
	var st AgentSessionBranchState
	err := q.QueryRowContext(ctx, query, sid, uid).Scan(&st.SessionID, &st.ActiveLeafEntryID, &st.BranchRevision, &st.Branched)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapDBError(err)
	}
	if st.Branched && st.ActiveLeafEntryID == "" {
		return nil, ErrBranchConflict
	}
	return &st, nil
}

// 调用方已锁定 agent_sessions，与分支切换串行。旧批次重试只核对数据，不能回移叶节点。
func appendBranchedEntries(ctx context.Context, tx *sql.Tx, head *AgentSessionBranchState, batch []AgentSessionEntry) error {
	if len(batch) == 0 {
		return nil
	}
	var seq int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM agent_session_entries WHERE session_id=$1`, batch[0].SessionID).Scan(&seq); err != nil {
		return wrapDBError(err)
	}
	leaf := head.ActiveLeafEntryID
	for _, e := range batch {
		var same bool
		err := tx.QueryRowContext(ctx, `SELECT parent_id=$3 AND entry_type=$4 AND payload_jsonb=$5::jsonb AND user_id=$6
			FROM agent_session_entries WHERE session_id=$1 AND entry_id=$2`,
			e.SessionID, e.EntryID, e.ParentID, e.EntryType, string(e.Payload), e.UserID).Scan(&same)
		if err == nil && same {
			continue
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return wrapDBError(err)
		}
		if err == nil || e.ParentID != leaf {
			return ErrBranchConflict
		}
		seq++
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_session_entries
			(session_id,user_id,entry_id,parent_id,seq,entry_type,payload_jsonb,created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,$8)`, e.SessionID, e.UserID, e.EntryID, leaf, seq, e.EntryType, string(e.Payload), parseFlexibleTime(e.CreatedAt)); err != nil {
			return wrapDBError(err)
		}
		leaf = e.EntryID
	}
	if leaf == head.ActiveLeafEntryID {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE agent_sessions SET active_leaf_entry_id=$2,branch_revision=branch_revision+1 WHERE id=$1`, head.SessionID, leaf)
	return wrapDBError(err)
}
