package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

type personalJournal struct {
	Revisions  map[string][]store.PersonalMemoryRevision  `json:"revisions"`
	Receipts   map[string]store.PersonalMemoryReceipt     `json:"receipts"`
	Tombstones map[string][]store.PersonalMemoryTombstone `json:"tombstones"`
}

func newPersonalJournal() personalJournal {
	var j personalJournal
	j.init()
	return j
}

func (j *personalJournal) init() {
	if j.Revisions == nil {
		j.Revisions = make(map[string][]store.PersonalMemoryRevision)
	}
	if j.Receipts == nil {
		j.Receipts = make(map[string]store.PersonalMemoryReceipt)
	}
	if j.Tombstones == nil {
		j.Tombstones = make(map[string][]store.PersonalMemoryTombstone)
	}
}

func (s *AgentMemoryV2Service) personalRepository() (store.PersonalMemoryV4Repository, error) {
	if raw := s.activeRepo(); raw != nil {
		if repo, ok := raw.(store.PersonalMemoryV4Repository); ok {
			return repo, nil
		}
		return nil, errors.New("当前记忆仓储不支持修订")
	}
	if rt := GetHARuntime(); rt != nil && rt.HAEnabled {
		return nil, errors.New("个人记忆主存储不可用")
	}
	return nil, s.snapshotErr
}

func clonePersonal(r store.AgentPersonalMemoryRecord) store.AgentPersonalMemoryRecord {
	if r.Status == "" {
		r.Status = store.PersonalMemoryActive
		r.UserEdited = true
	}
	if r.ConflictNote != nil {
		c := *r.ConflictNote
		c.ProposedTags = append([]string{}, c.ProposedTags...)
		r.ConflictNote = &c
	}
	return SanitizePersonalMemoryRecord(r)
}

func (s *AgentMemoryV2Service) ListPersonalMemoriesV4(ctx context.Context, uid, kind, status string) ([]store.AgentPersonalMemoryRecord, error) {
	uid, kind, status = strings.TrimSpace(uid), strings.TrimSpace(kind), strings.TrimSpace(status)
	out := []store.AgentPersonalMemoryRecord{}
	if uid == "" || kind != "" && kind != "instruction" && kind != "note" {
		return out, store.ErrValidation
	}
	if status == "" {
		status = "active"
	}
	switch status {
	case "active", "all", "inactive", "conflict":
	default:
		return out, store.ErrValidation
	}
	repo, err := s.personalRepository()
	if err != nil {
		return out, err
	}
	var rows []store.AgentPersonalMemoryRecord
	if repo != nil {
		rows, err = repo.ListPersonalMemoriesV4(ctx, uid, kind, status)
	} else {
		rows, err = s.ListPersonalMemories(ctx, uid, kind)
	}
	now := s.nowFn()
	for _, row := range rows {
		row = clonePersonal(row)
		active := store.PersonalMemoryUsable(row, now)
		if status == "all" || status == "active" && active || status == "conflict" && row.Status == "contested" || status == "inactive" && !active && row.Status != "contested" {
			row.ExpiresAt = row.PersonalDeadline()
			out = append(out, row)
		}
	}
	return out, err
}

func (s *AgentMemoryV2Service) GetPersonalMemoryV4(ctx context.Context, uid, id string) (*store.AgentPersonalMemoryRecord, error) {
	uid, id = strings.TrimSpace(uid), strings.TrimSpace(id)
	if uid == "" || id == "" {
		return nil, store.ErrValidation
	}
	repo, err := s.personalRepository()
	if err != nil {
		return nil, err
	}
	var rec *store.AgentPersonalMemoryRecord
	if repo != nil {
		rec, err = repo.GetPersonalMemoryV4(ctx, uid, id)
	} else {
		rec, err = s.GetPersonalMemory(ctx, uid, id)
	}
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, store.ErrNotFound
	}
	cp := clonePersonal(*rec)
	cp.ExpiresAt = cp.PersonalDeadline()
	return &cp, nil
}

func clonePersonalRevision(h store.PersonalMemoryRevision) store.PersonalMemoryRevision {
	if h.Before != nil {
		cp := clonePersonal(*h.Before)
		h.Before = &cp
	}
	if h.After != nil {
		cp := clonePersonal(*h.After)
		h.After = &cp
	}
	return h
}

func (s *AgentMemoryV2Service) ListPersonalMemoryRevisions(ctx context.Context, uid, id string, before int64, limit int) ([]store.PersonalMemoryRevision, error) {
	out := []store.PersonalMemoryRevision{}
	if uid == "" || id == "" || before < 0 {
		return out, store.ErrValidation
	}
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	repo, err := s.personalRepository()
	if err != nil {
		return out, err
	}
	if repo != nil {
		rows, err := repo.ListPersonalMemoryRevisions(ctx, uid, id, before, limit)
		for _, h := range rows {
			out = append(out, clonePersonalRevision(h))
		}
		return out, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if rec, ok := s.personal[id]; !ok || rec.UserID != uid {
		return out, store.ErrNotFound
	}
	history := s.journal.Revisions[id]
	for i := len(history) - 1; i >= 0 && len(out) < limit; i-- {
		if before == 0 || history[i].Revision < before {
			out = append(out, clonePersonalRevision(history[i]))
		}
	}
	return out, nil
}

func (s *AgentMemoryV2Service) MutatePersonalMemory(ctx context.Context, uid string, m store.PersonalMemoryMutation) (*store.AgentPersonalMemoryRecord, error) {
	uid = strings.TrimSpace(uid)
	m.Record = SanitizePersonalMemoryRecord(m.Record)
	m.Record.EntityKey = strings.TrimSpace(SanitizeAuditText(m.Record.EntityKey))
	m.Reason = truncateRunes(strings.TrimSpace(SanitizeAuditText(m.Reason)), 512)
	m.EvidenceSummary = truncateRunes(strings.TrimSpace(SanitizeAuditText(m.EvidenceSummary)), 512)
	m, err := store.NormalizePersonalMutation(uid, m)
	if err != nil {
		return nil, err
	}
	repo, err := s.personalRepository()
	if err != nil {
		return nil, err
	}
	if repo != nil {
		return repo.MutatePersonalMemory(ctx, uid, m)
	}
	// 全部路径共用会话、回放、收件箱、正式记忆锁序。磁盘失败不提前删除回放或旧建议。
	if m.SessionID != "" && s.agent != nil && s.agent.Sessions != nil {
		sessions := s.agent.Sessions
		sessions.mu.RLock()
		defer sessions.mu.RUnlock()
		sess := sessions.sessions[m.SessionID]
		if sess == nil || sess.OwnerUserID != uid || IsSystemSession(sess) {
			return nil, store.ErrNotFound
		}
	}
	var recalls *AgentTurnMemoryRecallService
	if s.agent != nil {
		recalls = s.agent.MemoryRecalls
	}
	if recalls != nil {
		recalls.mu.Lock()
		defer recalls.mu.Unlock()
	}
	if s.inbox != nil {
		s.inbox.mu.Lock()
		defer s.inbox.mu.Unlock()
		if m.PolicyRevision > 0 {
			p := s.inbox.policies[m.SessionID][uid]
			if p.Revision == 0 {
				p.Revision = 1
			}
			if s.inbox.policyLoadErr != nil || p.Disabled || p.Revision != m.PolicyRevision {
				return nil, store.ErrConflict
			}
		}
		if m.PreferenceRevision > 0 && (s.inbox.prefsLoadErr != nil || s.inbox.preferencesLocked(uid).Revision != m.PreferenceRevision) {
			return nil, store.ErrConflict
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.mutatePersonalLocked(uid, m, recalls)
}

func (s *AgentMemoryV2Service) mutatePersonalLocked(uid string, m store.PersonalMemoryMutation, recalls *AgentTurnMemoryRecallService) (*store.AgentPersonalMemoryRecord, error) {
	now := s.nowFn().UTC()
	key := uid + "\x00" + m.OperationID
	requestHash := m.RequestHash()
	if receipt, ok := s.journal.Receipts[key]; ok {
		if receipt.RequestHash != requestHash || m.Action == "undo" {
			return nil, store.ErrConflict
		}
		if receipt.ResultCode == "delete" {
			return &store.AgentPersonalMemoryRecord{ID: receipt.MemoryID, UserID: uid, Revision: receipt.Revision, Operation: "noop"}, nil
		}
		rec, ok := s.personal[receipt.MemoryID]
		if !ok || rec.Revision != receipt.Revision || rec.UserID != uid {
			return nil, store.ErrConflict
		}
		rec = clonePersonal(rec)
		rec.Operation = "noop"
		return &rec, nil
	}
	group, err := s.planHygieneGroupLocked(uid, m, now)
	if err != nil {
		return nil, err
	}
	var v store.PersonalMemoryInput
	var history []store.PersonalMemoryRevision
	var next *store.AgentPersonalMemoryRecord
	if len(group) == 0 {
		if m.Record.ID != "" {
			cur, ok := s.personal[m.Record.ID]
			if !ok || cur.UserID != uid {
				return nil, store.ErrNotFound
			}
			cur = clonePersonal(cur)
			v.Current = &cur
		}
		r := m.DesiredRecord(v.Current)
		history = s.journal.Revisions[r.ID]
		for _, h := range history {
			if m.Action == "rollback" && h.Revision == m.TargetRevision || m.Action == "undo" && h.Revision == m.ExpectedRevision {
				v.Snapshot = &h
			}
			if h.AutomaticChangeSince(now.Add(-24 * time.Hour)) {
				v.PreviousChange = true
			}
		}
		if m.Action == "undo" && v.Snapshot != nil && (v.Snapshot.TurnID != m.TurnID || v.Snapshot.SessionID != m.SessionID) && recalls != nil && recalls.records[m.SessionID][m.TurnID] == nil {
			return nil, store.ErrNotFound
		}
		if m.Action == "undo" && v.Snapshot == nil && recalls != nil {
			rec := recalls.records[m.SessionID][m.TurnID]
			req := store.MemoryUndoRequest{SessionID: m.SessionID, TurnID: m.TurnID, ID: r.ID, ExpectedRevision: m.ExpectedRevision}
			v.LegacyCreation = rec != nil && rec.UserID == uid && req.CreationIndex(rec.Saved) >= 0
		}
		if m.Action == "rollback" && v.Snapshot != nil && v.Snapshot.After != nil {
			r = *v.Snapshot.After
		}
		if m.Action == "undo" && v.Snapshot != nil && v.Snapshot.Before != nil {
			r = *v.Snapshot.Before
		}
		conflicts := m.GeneratedFactGuard(r)
		for _, item := range s.personal {
			if item.UserID != uid || item.ID == r.ID {
				continue
			}
			if conflicts != nil && conflicts(item) {
				return nil, store.ErrConflict
			}
			if !item.SameFactKey(r) {
				continue
			}
			if m.Action != "create" && (item.Status == store.PersonalMemoryArchived || item.Status == store.PersonalMemoryInvalidated) {
				continue
			}
			cp := clonePersonal(item)
			if v.SameFact != nil {
				return nil, store.ErrConflict
			}
			v.SameFact = &cp
		}
		if v.SameFact != nil && (m.Action == "restore" || m.Action == "rollback" || m.Action == "undo") {
			return nil, store.ErrConflict
		}
		desired := r.Tombstone("")
		v.Suppressed = s.rejectedHashes[uid][desired.ContentHash]
		if s.inbox != nil {
			if id := s.inbox.byUserHash[uid+"\x00"+desired.ContentHash]; id != "" {
				status := s.inbox.items[id].Status
				v.Suppressed = v.Suppressed || status == store.MemoryInboxStatusPending || status == store.MemoryInboxStatusRejected
			}
		}
		for _, tomb := range s.journal.Tombstones[uid] {
			if tomb.Suppresses(desired) {
				v.Suppressed = true
				break
			}
		}
		if m.ActorKind == "auto_extract" && m.SessionID != "" {
			for _, rows := range s.journal.Revisions {
				for _, h := range rows {
					if h.After != nil && h.After.UserID == uid && h.ActorKind == "agent_tool" && h.SessionID == m.SessionID && h.TurnID == m.TurnID && h.After.SameFactKey(r) {
						v.AlreadyHandled = true
					}
				}
			}
		}
		next, err = m.Next(v, now)
		if err != nil {
			return nil, err
		}
	}
	// 快照替换只复制会变动的索引和条目，失败后恢复原映射和版本序号。
	oldIndex, oldJournal, oldSeq := s.personal, s.journal, s.personalRevision
	oldRejected := s.rejectedHashes
	s.personal = maps.Clone(oldIndex)
	s.journal.Receipts = maps.Clone(oldJournal.Receipts)
	s.journal.Revisions = maps.Clone(oldJournal.Revisions)
	var removed []store.PersonalMemoryTombstone
	if len(group) > 0 {
		for i := range group {
			c := &group[i]
			s.appendPersonalRevisionLocked(&c.Before, &c.After, m)
			if c.After.ID == m.Record.ID {
				next = &c.After
			}
		}
	} else {
		switch next.Operation {
		case "delete":
			removed = store.PersonalDeletionMarkers(*next, history, now)
			// 旧收件箱只认识全局内容哈希。作用域内的墓碑不能阻断其他集群的同名事实。
			s.rejectedHashes = maps.Clone(oldRejected)
			s.rejectedHashes[uid] = maps.Clone(oldRejected[uid])
			if s.rejectedHashes[uid] == nil {
				s.rejectedHashes[uid] = make(map[string]bool)
			}
			for _, t := range removed {
				if t.ClusterScope == "" && t.NamespaceScope == "" {
					s.rejectedHashes[uid][t.ContentHash] = true
				}
			}
			s.journal.Tombstones = maps.Clone(oldJournal.Tombstones)
			s.journal.Tombstones[uid] = append(slices.Clip(oldJournal.Tombstones[uid]), removed...)
			delete(s.personal, next.ID)
			delete(s.journal.Revisions, next.ID)
		case "noop":
		default:
			s.appendPersonalRevisionLocked(v.Current, next, m)
		}
	}
	s.journal.Receipts[key] = store.PersonalMemoryReceipt{RequestHash: requestHash, ResultCode: next.Operation, MemoryID: next.ID, Revision: next.Revision}
	if err := s.saveStandaloneLocked(); err != nil {
		s.personal, s.journal, s.personalRevision = oldIndex, oldJournal, oldSeq
		s.rejectedHashes = oldRejected
		return nil, fmt.Errorf("保存个人记忆修订失败: %w", err)
	}
	if next.Operation == "delete" {
		s.eraseStandaloneCopies(uid, next.ID, removed, recalls)
		return &store.AgentPersonalMemoryRecord{ID: next.ID, UserID: uid, Revision: next.Revision, Operation: "delete"}, nil
	}
	cp := clonePersonal(*next)
	return &cp, nil
}

func (s *AgentMemoryV2Service) appendPersonalRevisionLocked(cur, next *store.AgentPersonalMemoryRecord, m store.PersonalMemoryMutation) {
	s.personalRevision++
	next.Revision = s.personalRevision
	s.personal[next.ID] = *next
	history := slices.Clip(s.journal.Revisions[next.ID])
	if cur != nil && (len(history) == 0 || history[len(history)-1].Revision != cur.Revision) {
		history = append(history, store.PersonalBaseline(*cur))
	}
	s.journal.Revisions[next.ID] = append(history, m.NewRevision(cur, next))
}

func (s *AgentMemoryV2Service) planHygieneGroupLocked(uid string, m store.PersonalMemoryMutation, now time.Time) ([]store.HygieneChange, error) {
	read := func(id string) (*store.AgentPersonalMemoryRecord, error) {
		r, ok := s.personal[id]
		if !ok || r.UserID != uid {
			return nil, store.ErrNotFound
		}
		return &r, nil
	}
	history := func() ([]store.PersonalMemoryRevision, error) {
		var op string
		for _, h := range s.journal.Revisions[m.Record.ID] {
			if h.Revision == m.ExpectedRevision && h.Op == "hygiene_merge" && h.After != nil && h.After.UserID == uid {
				op = h.OperationID
				break
			}
		}
		if op == "" {
			return nil, nil
		}
		var out []store.PersonalMemoryRevision
		for _, rows := range s.journal.Revisions {
			for _, h := range rows {
				if h.OperationID == op && h.After != nil && h.After.UserID == uid {
					out = append(out, h)
				}
			}
		}
		return out, nil
	}
	return m.PlanHygieneGroup(uid, now, read, history)
}

func (s *AgentMemoryV2Service) eraseStandaloneCopies(uid, id string, removed []store.PersonalMemoryTombstone, recalls *AgentTurnMemoryRecallService) {
	inboxIDs := make(map[string]bool)
	if s.inbox != nil {
		for _, t := range removed {
			hashKey := uid + "\x00" + t.ContentHash
			if iid := s.inbox.byUserHash[hashKey]; iid != "" {
				inboxIDs[iid] = true
				item := s.inbox.items[iid]
				item.Title, item.Content, item.SourceSessionID = "", "", ""
				item.Tags = []string{}
				item.Status = store.MemoryInboxStatusRejected
				item.Revision++
				s.inbox.items[iid] = item
			}
		}
	}
	if recalls != nil {
		for _, bucket := range recalls.records {
			for _, rec := range bucket {
				if rec.UserID != uid {
					continue
				}
				rec.Recalls = slices.DeleteFunc(rec.Recalls, func(item store.TurnMemoryRecallItem) bool { return item.Layer == "personal" && item.ID == id })
				rec.Saved = slices.DeleteFunc(rec.Saved, func(item store.TurnMemorySavedItem) bool { return item.ID == id || inboxIDs[item.InboxID] })
			}
		}
	}
}
