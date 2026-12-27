package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

var _ PersonalMemoryV4Repository = (*PostgresAgentMemoryRepo)(nil)

// 旧自动提炼条目的写保护状态不明。沿用保护，并从同一份迁移账本读取复核起点，
// 不回填主表、不触发 034 版本变化，也不伪造核验时间。
const personalLegacyExpirySQL = `LEAST(expires_at, CASE WHEN user_edited IS NULL AND kind='note' AND source_kind='auto_extract'
 THEN COALESCE(last_verified_at,(SELECT applied_at FROM schema_migrations WHERE version='034_agent_memory_self_correction.sql'))+INTERVAL '2160 hours' END)`

const personalWithinTTL = `COALESCE(LEAST(valid_to,` + personalLegacyExpirySQL + `,
 CASE WHEN kind='note' AND user_edited=FALSE THEN COALESCE(last_verified_at,created_at)+INTERVAL '2160 hours' END),'infinity'::timestamptz)>NOW()`

// 从主表投影用户可见的修订内容。既有记录缺少 user_edited 时保护其原文。
const personalV4Select = `SELECT (to_jsonb(m) - 'search_tsv' - 'content_hash' - 'tags_json') ||
 jsonb_build_object('tags',m.tags_json,'user_edited',COALESCE(m.user_edited,true),'expires_at',` + personalLegacyExpirySQL + `)
 FROM agent_personal_memories AS m WHERE m.user_id=$1`

func readPersonalJSON[T any](row interface{ Scan(...any) error }) (*T, error) {
	var raw []byte
	if err := row.Scan(&raw); err != nil {
		return nil, wrapDBError(err)
	}
	var rec T
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (r *PostgresAgentMemoryRepo) GetPersonalMemoryV4(ctx context.Context, uid, id string) (*AgentPersonalMemoryRecord, error) {
	q, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return readPersonalJSON[AgentPersonalMemoryRecord](r.pg.DB().QueryRowContext(q, personalV4Select+` AND id=$2`, uid, id))
}

func (r *PostgresAgentMemoryRepo) ListPersonalMemoriesV4(ctx context.Context, uid, kind, status string) ([]AgentPersonalMemoryRecord, error) {
	out := []AgentPersonalMemoryRecord{}
	q, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	query := personalV4Select + ` AND ($2::text='' OR m.kind=$2)`
	switch status {
	case "hygiene":
		query += ` AND m.status='active' AND m.conflict_note IS NULL AND m.kind='note' AND m.user_edited=FALSE AND m.source_kind IN ('auto_extract','agent_tool')`
	case "active", "":
		query += ` AND m.status='active' AND m.conflict_note IS NULL AND ` + personalWithinTTL
	case "conflict":
		query += ` AND m.status='contested'`
	case "inactive":
		query += ` AND (m.status IN ('archived','invalidated') OR (m.status='active' AND NOT (` + personalWithinTTL + `)))`
	case "all":
	default:
		return out, ErrValidation
	}
	rows, err := r.pg.DB().QueryContext(q, query+` ORDER BY m.updated_at DESC,m.id ASC`, uid, kind)
	if err != nil {
		return out, wrapDBError(err)
	}
	defer rows.Close()
	for rows.Next() {
		rec, err := readPersonalJSON[AgentPersonalMemoryRecord](rows)
		if err != nil {
			return out, err
		}
		out = append(out, *rec)
	}
	return out, wrapDBError(rows.Err())
}

const personalRevisionSelect = `SELECT (to_jsonb(h)-'before_json'-'after_json') ||
 jsonb_build_object('before',h.before_json,'after',h.after_json)
 FROM agent_personal_memory_revisions h WHERE h.user_id=$1 AND h.memory_id=$2`

func (r *PostgresAgentMemoryRepo) ListPersonalMemoryRevisions(ctx context.Context, uid, id string, before int64, limit int) ([]PersonalMemoryRevision, error) {
	out := []PersonalMemoryRevision{}
	if before < 0 {
		return out, ErrValidation
	}
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	q, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var exists bool
	if err := r.pg.DB().QueryRowContext(q, `SELECT EXISTS(SELECT 1 FROM agent_personal_memories WHERE user_id=$1 AND id=$2)`, uid, id).Scan(&exists); err != nil {
		return out, wrapDBError(err)
	}
	if !exists {
		return out, ErrNotFound
	}
	rows, err := r.pg.DB().QueryContext(q, personalRevisionSelect+` AND ($3::bigint=0 OR h.revision<$3) ORDER BY h.revision DESC LIMIT $4`, uid, id, before, limit)
	if err != nil {
		return out, wrapDBError(err)
	}
	defer rows.Close()
	for rows.Next() {
		h, err := readPersonalJSON[PersonalMemoryRevision](rows)
		if err != nil {
			return out, err
		}
		out = append(out, *h)
	}
	return out, wrapDBError(rows.Err())
}

// 每个用户的写事务串行化，包含尚未创建的事实键。CAS 仍需在 UPDATE/DELETE 时核对版本。
func (r *PostgresAgentMemoryRepo) MutatePersonalMemory(ctx context.Context, uid string, m PersonalMemoryMutation) (*AgentPersonalMemoryRecord, error) {
	uid = strings.TrimSpace(uid)
	m, err := NormalizePersonalMutation(uid, m)
	if err != nil {
		return nil, err
	}
	q, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	tx, err := r.pg.DB().BeginTx(q, nil)
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer tx.Rollback()
	// 与跨副本暂停/恢复串行化，禁止任务在通过服务层检查后越过切换点。
	if m.ActorKind != "user" {
		var mode string
		if err := tx.QueryRowContext(q, `SELECT mode FROM agent_memory_rollout WHERE singleton FOR SHARE`).Scan(&mode); err != nil {
			return nil, wrapDBError(err)
		}
		if mode != "active" {
			return nil, ErrConflict
		}
	}
	if m.SessionID != "" {
		var id string
		if err := tx.QueryRowContext(q, `SELECT id FROM agent_sessions WHERE id=$1 AND owner_user_id=$2 AND kind NOT IN ('investigate','schedule') FOR SHARE`, m.SessionID, uid).Scan(&id); err != nil {
			return nil, wrapDBError(err)
		}
	}
	if err := CheckMemoryV4PolicyTx(q, tx, uid, m.SessionID, m.PolicyRevision, m.PreferenceRevision); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(q, `SELECT pg_advisory_xact_lock($1)`, advisoryLockKey("personal-memory-v4:"+uid)); err != nil {
		return nil, wrapDBError(err)
	}
	var prior PersonalMemoryReceipt
	err = tx.QueryRowContext(q, `SELECT request_hash,memory_id,revision,result_code FROM agent_memory_operations WHERE user_id=$1 AND operation_id=$2`, uid, m.OperationID).Scan(&prior.RequestHash, &prior.MemoryID, &prior.Revision, &prior.ResultCode)
	requestHash := m.RequestHash()
	if err == nil {
		if prior.RequestHash != requestHash || m.Action == "undo" {
			return nil, ErrConflict
		}
		if prior.ResultCode == "delete" {
			return &AgentPersonalMemoryRecord{ID: prior.MemoryID, UserID: uid, Revision: prior.Revision, Operation: "noop"}, nil
		}
		previous, err := readPersonalJSON[AgentPersonalMemoryRecord](tx.QueryRowContext(q, personalV4Select+` AND id=$2 AND revision=$3`, uid, prior.MemoryID, prior.Revision))
		if errors.Is(err, ErrNotFound) {
			return nil, ErrConflict
		}
		if err != nil {
			return nil, err
		}
		previous.Operation = "noop"
		return previous, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, wrapDBError(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	group, err := planHygieneGroupTx(q, tx, uid, m, now)
	if err != nil {
		return nil, err
	}
	var next *AgentPersonalMemoryRecord
	if len(group) > 0 {
		for i := range group {
			c := &group[i]
			if err := savePersonalTx(q, tx, &c.After, &c.Before, m); err != nil {
				return nil, err
			}
			if c.After.ID == m.Record.ID {
				next = &c.After
			}
		}
	} else {
		input, err := loadPersonalInput(q, tx, uid, m, now)
		if err != nil {
			return nil, err
		}
		next, err = m.Next(input, now)
		if err != nil {
			return nil, err
		}
		switch next.Operation {
		case "noop":
		case "delete":
			if err := erasePersonalTx(q, tx, *next, now); err != nil {
				return nil, err
			}
			next = &AgentPersonalMemoryRecord{ID: next.ID, UserID: uid, Revision: next.Revision, Operation: "delete"}
		default:
			if err := savePersonalTx(q, tx, next, input.Current, m); err != nil {
				return nil, err
			}
		}
	}
	if _, err := tx.ExecContext(q, `INSERT INTO agent_memory_operations(user_id,operation_id,request_hash,memory_id,revision,result_code)
 VALUES($1,$2,$3,$4,$5,$6)`, uid, m.OperationID, requestHash, next.ID, next.Revision, next.Operation); err != nil {
		return nil, wrapDBError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapDBError(err)
	}
	return next, nil
}

func checkGeneratedFactTx(ctx context.Context, tx *sql.Tx, uid string, r AgentPersonalMemoryRecord, conflicts func(AgentPersonalMemoryRecord) bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,entity_key,title,content FROM agent_personal_memories
 WHERE user_id=$1 AND cluster_scope=$2 AND namespace_scope=$3 AND id<>$4`,
		uid, r.ClusterScope, r.NamespaceScope, r.ID)
	if err != nil {
		return wrapDBError(err)
	}
	defer rows.Close()
	for rows.Next() {
		old := AgentPersonalMemoryRecord{ClusterScope: r.ClusterScope, NamespaceScope: r.NamespaceScope}
		if err := rows.Scan(&old.ID, &old.EntityKey, &old.Title, &old.Content); err != nil {
			return wrapDBError(err)
		}
		if conflicts(old) {
			return ErrConflict
		}
	}
	return rows.Err()
}

func loadPersonalInput(ctx context.Context, tx *sql.Tx, uid string, m PersonalMemoryMutation, now time.Time) (v PersonalMemoryInput, err error) {
	if !m.IsUser() && m.ActorKind != "hygiene" {
		// 与迁移期旧提案、采纳、拒绝使用同一把内容锁，避免检查后才插入 pending。
		if err := lockPersonalMemoryHash(ctx, tx, uid, ComputeMemoryContentHash(m.Record.Title, m.Record.Content)); err != nil {
			return v, err
		}
	}
	if m.Record.ID != "" {
		v.Current, err = readPersonalJSON[AgentPersonalMemoryRecord](tx.QueryRowContext(ctx, personalV4Select+` AND id=$2 FOR UPDATE`, uid, m.Record.ID))
		if err != nil {
			return v, err
		}
		if m.ExpectedRevision != v.Current.Revision {
			return v, ErrConflict
		}
	}
	proposed := m.DesiredRecord(v.Current)
	if m.Action == "rollback" || m.Action == "undo" {
		target := m.TargetRevision
		if m.Action == "undo" {
			target = m.ExpectedRevision
		}
		v.Snapshot, err = readPersonalJSON[PersonalMemoryRevision](tx.QueryRowContext(ctx, personalRevisionSelect+` AND h.revision=$3`, uid, proposed.ID, target))
		if errors.Is(err, ErrNotFound) && m.Action == "undo" {
			var raw []byte
			if err = tx.QueryRowContext(ctx, `SELECT saved_json FROM agent_turn_memory_recalls
    WHERE user_id=$1 AND session_id=$2 AND turn_id=$3 FOR UPDATE`, uid, m.SessionID, m.TurnID).Scan(&raw); err != nil {
				return v, wrapDBError(err)
			}
			req := MemoryUndoRequest{SessionID: m.SessionID, TurnID: m.TurnID, ID: proposed.ID, ExpectedRevision: m.ExpectedRevision}
			v.LegacyCreation = req.CreationIndex(decodeTurnSavedItemsJSON(string(raw))) >= 0
		} else if err != nil {
			return v, err
		}
		if v.Snapshot != nil {
			if m.Action == "undo" && v.Snapshot.Before != nil {
				proposed = *v.Snapshot.Before
			}
			if m.Action == "rollback" && v.Snapshot.After != nil {
				proposed = *v.Snapshot.After
			}
		}
	}
	if m.Action == "delete" || v.LegacyCreation {
		return v, nil
	}
	if conflicts := m.GeneratedFactGuard(proposed); conflicts != nil {
		if err := checkGeneratedFactTx(ctx, tx, uid, proposed, conflicts); err != nil {
			return v, err
		}
	}
	tomb := proposed.Tombstone("")
	duplicateQuery := personalV4Select + ` AND id<>$2 AND cluster_scope=$3 AND namespace_scope=$4
  AND entity_key=$5 AND ($5<>'' OR content_hash=$6)`
	if m.Action != "create" {
		duplicateQuery += ` AND status IN ('active','contested')`
	}
	v.SameFact, err = readPersonalJSON[AgentPersonalMemoryRecord](tx.QueryRowContext(ctx, duplicateQuery+` ORDER BY id LIMIT 1 FOR UPDATE`, uid, proposed.ID, proposed.ClusterScope, proposed.NamespaceScope, proposed.EntityKey, tomb.ContentHash))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return v, err
	}
	if v.SameFact != nil && (m.Action == "restore" || m.Action == "rollback" || m.Action == "undo") {
		return v, ErrConflict
	}
	if m.IsUser() || m.ActorKind == "hygiene" {
		return v, nil
	}
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_personal_memory_tombstones
  WHERE user_id=$1 AND (
   (cluster_scope=$2 AND namespace_scope=$3 AND (content_hash=$4 OR ($5<>'' AND entity_hash=$5) OR ($6<>'' AND source_hash=$6)))
   OR (cluster_scope='' AND namespace_scope='' AND entity_hash='' AND source_hash='' AND content_hash=$4)))
  OR EXISTS(SELECT 1 FROM agent_personal_memory_inbox WHERE user_id=$1 AND content_hash=$4 AND status IN ('pending','rejected'))`, uid, proposed.ClusterScope, proposed.NamespaceScope, tomb.ContentHash, tomb.EntityHash, tomb.SourceHash).Scan(&v.Suppressed)
	if err != nil {
		return v, wrapDBError(err)
	}
	if m.ActorKind == "auto_extract" && m.SessionID != "" {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_personal_memory_revisions
  WHERE user_id=$1 AND session_id=$2 AND turn_id=$3 AND actor_kind='agent_tool'
   AND COALESCE(after_json->>'cluster_scope','')=$4 AND COALESCE(after_json->>'namespace_scope','')=$5
   AND COALESCE(after_json->>'entity_key','')=$6)`, uid, m.SessionID, m.TurnID, proposed.ClusterScope, proposed.NamespaceScope, proposed.EntityKey).Scan(&v.AlreadyHandled)
		if err != nil {
			return v, wrapDBError(err)
		}
	}
	if v.Current != nil {
		cutoff := now.Add(-24 * time.Hour)
		rows, e := tx.QueryContext(ctx, personalRevisionSelect+` AND created_at >= $3 AND op IN ('correct','extend')`, uid, proposed.ID, cutoff)
		if e != nil {
			return v, wrapDBError(e)
		}
		defer rows.Close()
		for rows.Next() {
			h, e := readPersonalJSON[PersonalMemoryRevision](rows)
			if e != nil {
				return v, e
			}
			if h.AutomaticChangeSince(cutoff) {
				v.PreviousChange = true
				break
			}
		}
		if rows.Err() != nil {
			return v, wrapDBError(rows.Err())
		}
	}
	return v, nil
}

func savePersonalTx(ctx context.Context, tx *sql.Tx, rec, prior *AgentPersonalMemoryRecord, m PersonalMemoryMutation) error {
	var conflict any
	if rec.ConflictNote != nil {
		raw, err := json.Marshal(rec.ConflictNote)
		if err != nil {
			return err
		}
		conflict = string(raw)
	}
	args := []any{rec.ID, rec.UserID, rec.Kind, rec.Title, rec.Content, encodeStringSliceJSON(rec.Tags), rec.Status, rec.EntityKey, rec.ClusterScope, rec.NamespaceScope, rec.UserEdited, parseOptionalRFC3339(rec.LastVerifiedAt), parseOptionalRFC3339(rec.ValidTo), conflict, rec.SourceSessionID, rec.SourceTurnID, rec.Confidence, rec.SourceKind, parseOptionalRFC3339(rec.ExpiresAt), parseFlexibleTime(rec.UpdatedAt)}
	query := `INSERT INTO agent_personal_memories(id,user_id,kind,title,content,tags_json,status,entity_key,cluster_scope,namespace_scope,user_edited,last_verified_at,valid_to,conflict_note,source_session_id,source_turn_id,confidence,source_kind,expires_at,updated_at,created_at)
 VALUES($1,$2,$3,$4,$5,$6::jsonb,$7,$8,$9,$10,$11,$12,$13,$14::jsonb,$15,$16,$17,$18,$19,$20,$20)`
	if prior != nil {
		query = `UPDATE agent_personal_memories SET kind=$3,title=$4,content=$5,tags_json=$6::jsonb,status=$7,entity_key=$8,cluster_scope=$9,namespace_scope=$10,user_edited=$11,
   last_verified_at=$12,valid_to=$13,conflict_note=$14::jsonb,source_session_id=$15,source_turn_id=$16,confidence=$17,source_kind=$18,expires_at=$19,updated_at=$20
   WHERE id=$1 AND user_id=$2 AND revision=$21`
		args = append(args, prior.Revision)
	}
	var updated time.Time
	err := tx.QueryRowContext(ctx, query+` RETURNING revision,updated_at`, args...).Scan(&rec.Revision, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return wrapDBError(err)
	}
	rec.UpdatedAt = updated.UTC().Format(time.RFC3339Nano)
	if prior != nil {
		if err := appendPersonalRevision(ctx, tx, PersonalBaseline(*prior)); err != nil {
			return err
		}
	}
	return appendPersonalRevision(ctx, tx, m.NewRevision(prior, rec))
}

func appendPersonalRevision(ctx context.Context, tx *sql.Tx, h PersonalMemoryRevision) error {
	before, err := json.Marshal(h.Before)
	if err != nil {
		return err
	}
	after, err := json.Marshal(h.After)
	if err != nil {
		return err
	}
	query := `INSERT INTO agent_personal_memory_revisions(memory_id,user_id,revision,parent_revision,operation_id,op,actor_kind,before_json,after_json,reason,evidence_summary,session_id,turn_id,created_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9::jsonb,$10,$11,$12,$13,$14)`
	if h.Op == "baseline" {
		query += ` ON CONFLICT (memory_id,revision) DO NOTHING`
	}
	_, err = tx.ExecContext(ctx, query, h.MemoryID, h.After.UserID, h.Revision, h.ParentRevision, h.OperationID, h.Op, h.ActorKind, string(before), string(after), h.Reason, h.EvidenceSummary, h.SessionID, h.TurnID, parseFlexibleTime(h.CreatedAt))
	return wrapDBError(err)
}

func erasePersonalTx(ctx context.Context, tx *sql.Tx, rec AgentPersonalMemoryRecord, now time.Time) error {
	rows, err := tx.QueryContext(ctx, personalRevisionSelect, rec.UserID, rec.ID)
	if err != nil {
		return wrapDBError(err)
	}
	var history []PersonalMemoryRevision
	defer rows.Close()
	for rows.Next() {
		h, err := readPersonalJSON[PersonalMemoryRevision](rows)
		if err != nil {
			return err
		}
		history = append(history, *h)
	}
	if err := rows.Err(); err != nil {
		return wrapDBError(err)
	}
	hashes := []string{}
	for _, t := range PersonalDeletionMarkers(rec, history, now) {
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_personal_memory_tombstones (user_id,cluster_scope,namespace_scope,content_hash,entity_hash,source_hash,deleted_at)
   VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, rec.UserID, t.ClusterScope, t.NamespaceScope, t.ContentHash, t.EntityHash, t.SourceHash, now)
		if err != nil {
			return wrapDBError(err)
		}
		hashes = append(hashes, t.ContentHash)
	}
	// 只清理当前用户的关联副本；不改聊天原文及其他记录。
	_, err = tx.ExecContext(ctx, `UPDATE agent_personal_memory_inbox SET title='',content='',tags_json='[]',source_session_id='',status='rejected',revision=revision+1,updated_at=NOW()
 WHERE user_id=$1 AND content_hash IN (SELECT jsonb_array_elements_text($2::jsonb))`, rec.UserID, encodeStringSliceJSON(hashes))
	if err != nil {
		return wrapDBError(err)
	}
	_, err = tx.ExecContext(ctx, `UPDATE agent_turn_memory_recalls r SET
  recalls_json=COALESCE((SELECT jsonb_agg(x ORDER BY ord) FROM jsonb_array_elements(r.recalls_json) WITH ORDINALITY AS a(x,ord)
   WHERE (x->>'layer'='personal' AND x->>'id'=$2) IS NOT TRUE),'[]'::jsonb),
  saved_json=COALESCE((SELECT jsonb_agg(x ORDER BY ord) FROM jsonb_array_elements(r.saved_json) WITH ORDINALITY AS a(x,ord)
   WHERE (x->>'id'=$2 OR x->>'inbox_id' IN (SELECT id FROM agent_personal_memory_inbox WHERE user_id=$1 AND content_hash IN (SELECT jsonb_array_elements_text($3::jsonb)))) IS NOT TRUE),'[]'::jsonb),
  updated_at=NOW()
 WHERE r.user_id=$1 AND (r.recalls_json @> jsonb_build_array(jsonb_build_object('id',$2::text,'layer','personal')) OR
  EXISTS (SELECT 1 FROM jsonb_array_elements(r.saved_json) x WHERE x->>'id'=$2 OR x->>'inbox_id' IN
    (SELECT id FROM agent_personal_memory_inbox WHERE user_id=$1 AND content_hash IN (SELECT jsonb_array_elements_text($3::jsonb)))))`, rec.UserID, rec.ID, encodeStringSliceJSON(hashes))
	if err != nil {
		return wrapDBError(err)
	}
	return checkRowsAffected(tx.ExecContext(ctx, `DELETE FROM agent_personal_memories WHERE user_id=$1 AND id=$2 AND revision=$3`, rec.UserID, rec.ID, rec.Revision))
}
