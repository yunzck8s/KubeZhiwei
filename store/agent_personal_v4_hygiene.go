package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

func (r AgentPersonalMemoryRecord) HygieneEligible() bool {
	return r.Status == PersonalMemoryActive && !r.UserEdited && r.Kind == PersonalMemoryKindNote &&
		r.ConflictNote == nil && (r.SourceKind == MemorySourceKindAgentTool || r.SourceKind == MemorySourceKindAutoExtract)
}

// 只合并同一来源回合、同一作用域的精确重复。标题相似、空来源、不同的生命周期都不足以证明可合并。
func (r AgentPersonalMemoryRecord) HygieneKey(now time.Time) string {
	if !r.HygieneEligible() || !PersonalMemoryUsable(r, now) || r.SourceSessionID == "" || r.SourceTurnID == "" {
		return HashToken("single/" + r.ID)
	}
	raw, _ := json.Marshal([]any{r.UserID, r.SourceSessionID, r.SourceTurnID, r.SourceKind, r.ClusterScope, r.NamespaceScope, r.EntityKey, r.Title, r.Content, r.Tags, r.ExpiresAt, r.LastVerifiedAt})
	return HashToken("duplicate/" + string(raw))
}

type HygieneMember struct {
	ID       string
	Revision int64
}

func hygieneGroupID(members []HygieneMember) string {
	raw, _ := json.Marshal(members)
	return "merge-" + HashToken(string(raw))
}

func (m *PersonalMemoryMutation) SetHygieneGroup(notes []AgentPersonalMemoryRecord) {
	m.ActorKind, m.Action, m.Reason = "hygiene", "hygiene_merge", "同一来源、范围和内容的笔记重复写入"
	m.HygieneGroup = make([]HygieneMember, len(notes))
	if len(notes) < 2 {
		return
	}
	for i, r := range notes {
		m.HygieneGroup[i] = HygieneMember{r.ID, r.Revision}
	}
	slices.SortFunc(m.HygieneGroup, func(a, b HygieneMember) int { return strings.Compare(a.ID, b.ID) })
	m.Record.ID, m.ExpectedRevision = m.HygieneGroup[0].ID, m.HygieneGroup[0].Revision
	m.OperationID = hygieneGroupID(m.HygieneGroup)
}

type HygieneChange struct {
	Before, After AgentPersonalMemoryRecord
}

// PlanHygieneGroup 在写事务/单机写锁内读取全部成员并重新校验。合并操作 ID 覆盖全组原始版本，
// 可检出已物理删除的成员。正常恢复/回滚无合并前序时，仍使用单条状态机。
func (m PersonalMemoryMutation) PlanHygieneGroup(uid string, now time.Time, read func(string) (*AgentPersonalMemoryRecord, error), history func() ([]PersonalMemoryRevision, error)) ([]HygieneChange, error) {
	refs := m.HygieneGroup
	restore := m.Action == "restore" || m.Action == "rollback"
	var prior []PersonalMemoryRevision
	if restore {
		var err error
		prior, err = history()
		if err != nil || len(prior) == 0 {
			return nil, err
		}
		slices.SortFunc(prior, func(a, b PersonalMemoryRevision) int { return strings.Compare(a.MemoryID, b.MemoryID) })
		refs = make([]HygieneMember, len(prior))
		for i, h := range prior {
			if h.Before == nil || h.After == nil || h.Op != "hygiene_merge" || h.OperationID != prior[0].OperationID || h.Before.ID != h.MemoryID || h.Before.UserID != uid {
				return nil, ErrConflict
			}
			refs[i] = HygieneMember{h.MemoryID, h.Before.Revision}
		}
		if len(refs) < 2 || hygieneGroupID(refs) != prior[0].OperationID {
			return nil, ErrConflict
		}
	} else if m.Action != "hygiene_merge" {
		return nil, nil
	}
	if len(refs) < 2 || !restore && m.Record.ID != refs[0].ID {
		return nil, ErrConflict
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	changes := make([]HygieneChange, len(refs))
	found := false
	for i, ref := range refs {
		cur, err := read(ref.ID)
		if err != nil {
			return nil, err
		}
		if cur == nil || cur.UserID != uid || i > 0 && refs[i-1].ID >= ref.ID {
			return nil, ErrConflict
		}
		if ref.ID == m.Record.ID {
			found = true
			if cur.Revision != m.ExpectedRevision {
				return nil, ErrConflict
			}
			if restore && ((m.Action == "restore" && cur.Status != PersonalMemoryArchived) || (m.Action == "rollback" && ref.Revision != m.TargetRevision)) {
				return nil, ErrConflict
			}
		}
		next := *cur
		if restore {
			if prior[i].Revision != cur.Revision {
				return nil, ErrConflict
			}
			next = *prior[i].Before
			if !PersonalMemoryUsable(next, now) && m.Record.ExpiresAt == "" {
				return nil, ErrValidation
			}
			if m.Record.ExpiresAt != "" {
				next.ExpiresAt = m.Record.ExpiresAt
			}
			next.UserEdited = true
			if !PersonalMemoryUsable(next, now) {
				return nil, ErrValidation
			}
		} else {
			if ref.Revision != cur.Revision || !cur.HygieneEligible() || !PersonalMemoryUsable(*cur, now) {
				return nil, ErrConflict
			}
			if i > 0 {
				if cur.HygieneKey(now) != changes[0].Before.HygieneKey(now) {
					return nil, ErrConflict
				}
				next.Status, next.ValidTo = PersonalMemoryArchived, stamp
			}
		}
		next.Operation, next.UpdatedAt = m.Action, stamp
		changes[i] = HygieneChange{*cur, next}
	}
	if !found {
		return nil, ErrConflict
	}
	return changes, nil
}

func planHygieneGroupTx(ctx context.Context, tx *sql.Tx, uid string, m PersonalMemoryMutation, now time.Time) ([]HygieneChange, error) {
	read := func(id string) (*AgentPersonalMemoryRecord, error) {
		return readPersonalJSON[AgentPersonalMemoryRecord](tx.QueryRowContext(ctx, personalV4Select+` AND id=$2 FOR UPDATE`, uid, id))
	}
	history := func() ([]PersonalMemoryRevision, error) {
		rows, err := tx.QueryContext(ctx, `SELECT (to_jsonb(h)-'before_json'-'after_json') ||
		 jsonb_build_object('before',h.before_json,'after',h.after_json)
		 FROM agent_personal_memory_revisions h WHERE h.user_id=$1 AND h.operation_id=(
		 SELECT operation_id FROM agent_personal_memory_revisions
		 WHERE user_id=$1 AND memory_id=$2 AND revision=$3 AND op='hygiene_merge')`, uid, m.Record.ID, m.ExpectedRevision)
		if err != nil {
			return nil, wrapDBError(err)
		}
		defer rows.Close()
		var out []PersonalMemoryRevision
		for rows.Next() {
			h, err := readPersonalJSON[PersonalMemoryRevision](rows)
			if err != nil {
				return nil, err
			}
			out = append(out, *h)
		}
		return out, wrapDBError(rows.Err())
	}
	return m.PlanHygieneGroup(uid, now, read, history)
}
