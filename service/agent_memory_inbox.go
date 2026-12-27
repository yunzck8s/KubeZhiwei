package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// WriteExtractedMemory 原子判重并写入自动提炼结果。已提议、拒绝、采纳或已写入时返回 nil, nil。
func (s *AgentMemoryInboxService) WriteExtractedMemory(ctx context.Context, userID, sessionID string, rec store.AgentPersonalMemoryRecord) (*store.AgentPersonalMemoryRecord, error) {
	uid := strings.TrimSpace(userID)
	rec = SanitizePersonalMemoryRecord(rec)
	if uid == "" || rec.Title == "" || rec.Content == "" {
		return nil, fmt.Errorf("%w: user_id, title, and content are required", store.ErrValidation)
	}
	rec.ID = strings.TrimSpace(rec.ID)
	if rec.ID != "" {
		if _, err := s.memV2.GetPersonalMemoryV4(ctx, uid, rec.ID); err != nil {
			return nil, err
		}
		return nil, store.ErrConflict
	}
	rec.UserID = uid
	rec.SourceKind = store.MemorySourceKindAutoExtract
	if repo := s.activeRepo(); repo != nil {
		return repo.WriteExtractedMemory(ctx, uid, sessionID, rec)
	}
	if s.memV2 == nil {
		return nil, errors.New("个人记忆服务未初始化")
	}
	hash := store.ComputeMemoryContentHash(rec.Title, rec.Content)
	// 与提案、采纳、删除一致，先锁收件箱，再锁正式记忆，直至落盘完成。
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byUserHash[uid+"\x00"+hash]; exists {
		return nil, nil
	}
	s.memV2.mu.Lock()
	defer s.memV2.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.memV2.blocksPersonalMemoryLocked(uid, hash) {
		return nil, nil
	}
	return s.memV2.writePersonalMemoryLocked(uid, rec, rec.ID != "")
}

func (s *AgentMemoryV2Service) blocksPersonalMemoryLocked(uid, hash string) bool {
	return s.rejectedHashes[uid][hash] || s.personalMemoryByHashLocked(uid, hash) != nil
}

// 调用方已锁定收件箱。拒绝决定持久化成功后才能变更收件箱状态。
func (s *AgentMemoryInboxService) persistRejectionLocked(uid, hash string) error {
	if s.memV2 == nil {
		return nil
	}
	s.memV2.mu.Lock()
	defer s.memV2.mu.Unlock()
	return s.memV2.saveWithRejectedHashLocked(uid, hash)
}

// 墓碑只存用户和内容哈希，删除或撤销的正式记录与墓碑在同一次快照替换中生效。
func (s *AgentMemoryV2Service) saveWithRejectedHashLocked(uid, hash string) error {
	hashes := s.rejectedHashes[uid]
	if hashes == nil {
		hashes = make(map[string]bool)
		s.rejectedHashes[uid] = hashes
	}
	existed := hashes[hash]
	hashes[hash] = true
	if err := s.saveStandaloneLocked(); err != nil {
		if !existed {
			delete(hashes, hash)
			if len(hashes) == 0 {
				delete(s.rejectedHashes, uid)
			}
		}
		return err
	}
	return nil
}

// 调用方至少持有正式记忆读锁。历史重复记录按列表排序规则返回最新一条。
func (s *AgentMemoryV2Service) personalMemoryByHashLocked(uid, hash string) *store.AgentPersonalMemoryRecord {
	var found *store.AgentPersonalMemoryRecord
	for _, rec := range s.personal {
		if rec.UserID != uid || store.ComputeMemoryContentHash(rec.Title, rec.Content) != hash {
			continue
		}
		if found == nil || rec.UpdatedAt > found.UpdatedAt || (rec.UpdatedAt == found.UpdatedAt && rec.ID < found.ID) {
			clean := SanitizePersonalMemoryRecord(rec)
			found = &clean
		}
	}
	return found
}
