package service

import (
	"context"
	"iter"
	"slices"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// UndoTurnMemory 先按本人修订凭据撤销。旧版无流水的创建操作仍须匹配原始保存事件。
func (s *AgentService) UndoTurnMemory(ctx context.Context, userID string, req store.MemoryUndoRequest) (result error) {
	defer func() {
		if result == nil {
			observeMemoryChange("undo")
		}
	}()
	uid := strings.TrimSpace(userID)
	req.SessionID = strings.TrimSpace(req.SessionID)
	req.TurnID = strings.TrimSpace(req.TurnID)
	req.ID = strings.TrimSpace(req.ID)
	if uid == "" || req.SessionID == "" || req.TurnID == "" || req.ID == "" || req.ExpectedRevision <= 0 {
		return store.ErrValidation
	}
	if mem := s.MemoryV2; mem != nil {
		if mem.activeRepo() != nil || mem.hasPersonalJournal(req.ID) {
			_, err := mem.MutatePersonalMemory(ctx, uid, store.PersonalMemoryMutation{
				Record: store.AgentPersonalMemoryRecord{ID: req.ID}, Action: "undo", ActorKind: "user",
				SessionID: req.SessionID, TurnID: req.TurnID, ExpectedRevision: req.ExpectedRevision,
			})
			return err
		}
	}
	recalls := s.MemoryRecalls
	if repo := recalls.activeRepo(); repo != nil {
		return repo.UndoTurnMemory(ctx, uid, req)
	}
	recalls.mu.Lock()
	defer recalls.mu.Unlock()
	rec := recalls.records[req.SessionID][req.TurnID]
	if rec == nil || rec.UserID != uid {
		return store.ErrNotFound
	}
	idx := req.CreationIndex(rec.Saved)
	if idx < 0 {
		return store.ErrConflict
	}
	if err := s.MemoryV2.deleteStandalonePersonalMemory(uid, req.ID, req.ExpectedRevision); err != nil {
		return err
	}
	rec.Saved = slices.Delete(rec.Saved, idx, idx+1)
	return nil
}

func (s *AgentMemoryV2Service) hasPersonalJournal(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.journal.Revisions[id]) > 0
}

// filterCurrentSaved 仅修改从仓储或单机内存复制出的快照。无版本的旧正式事件仅供查看。
func (s *AgentService) filterCurrentSaved(ctx context.Context, uid string, records iter.Seq[*store.AgentTurnMemoryRecallRecord], principal ...*store.Principal) error {
	var memoryIDs, inboxIDs []string
	for rec := range records {
		for _, item := range rec.Saved {
			switch item.Destination {
			case "memory":
				memoryIDs = append(memoryIDs, item.ID)
			case "inbox":
				inboxIDs = append(inboxIDs, item.InboxID)
			}
		}
	}
	if len(memoryIDs) == 0 && len(inboxIDs) == 0 {
		for rec := range records {
			rec.Saved = []store.TurnMemorySavedItem{}
		}
		return nil
	}
	current, err := s.currentSavedRevisions(ctx, uid, memoryIDs, inboxIDs)
	if err != nil {
		return err
	}
	visibility := CurrentExperienceVisibility(ctx, uid, false, principal...)
	for rec := range records {
		visible := make([]store.TurnMemorySavedItem, 0, len(rec.Saved))
		for _, item := range rec.Saved {
			switch item.Destination {
			case "memory":
				rev, ok := current.Personal[item.ID]
				scope, scoped := current.Scopes[item.ID]
				if !ok || !scoped || !visibility.Allows(scope.Cluster, scope.Namespace) || item.Revision > 0 && rev != item.Revision {
					continue
				}
				// 历史正文即便版本未变也可能含旧值。仅投影撤销所需的标识，不修改原始凭据。
				visible = append(visible, store.TurnMemorySavedItem{ID: item.ID, Revision: item.Revision, Operation: item.Operation, Destination: "memory"})
			case "inbox":
				rev, pending := current.Pending[item.InboxID]
				if pending && rev == item.Revision && visibility.Allows("", "") {
					visible = append(visible, store.TurnMemorySavedItem{ID: item.InboxID, Revision: item.Revision, Destination: "inbox"})
				}
			}
		}
		rec.Saved = visible
	}
	return nil
}

func (s *AgentService) currentSavedRevisions(ctx context.Context, uid string, memoryIDs, inboxIDs []string) (store.SavedMemoryRevisions, error) {
	if repo := s.MemoryRecalls.activeRepo(); repo != nil {
		return repo.CurrentSavedRevisions(ctx, uid, memoryIDs, inboxIDs)
	}
	out := store.SavedMemoryRevisions{Personal: make(map[string]int64), Scopes: make(map[string]store.SavedMemoryScope), Pending: make(map[string]int64)}
	if inbox := s.MemoryInbox; inbox != nil {
		inbox.mu.RLock()
		defer inbox.mu.RUnlock()
		for _, id := range inboxIDs {
			if rec, ok := inbox.items[id]; ok && rec.UserID == uid && rec.Status == store.MemoryInboxStatusPending {
				out.Pending[id] = rec.Revision
			}
		}
	}
	if mem := s.MemoryV2; mem != nil {
		mem.mu.RLock()
		defer mem.mu.RUnlock()
		for _, id := range memoryIDs {
			if rec, ok := mem.personal[id]; ok && rec.UserID == uid && (store.PersonalMemoryUsable(rec, mem.nowFn()) || rec.Status == store.PersonalMemoryInvalidated || rec.Status == store.PersonalMemoryContested) {
				out.Personal[id] = rec.Revision
				out.Scopes[id] = store.SavedMemoryScope{Cluster: rec.ClusterScope, Namespace: rec.NamespaceScope}
			}
		}
	}
	return out, nil
}
