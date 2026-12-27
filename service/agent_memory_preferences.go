package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// 单机偏好独立落盘，避免与正式记忆快照互相覆盖。读取异常时禁止恢复默认提炼或覆盖原文件。
func (s *AgentMemoryInboxService) loadStandalonePreferences() error {
	data, err := os.ReadFile(s.prefsFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取个人记忆偏好失败: %w", err)
	}
	if err := json.Unmarshal(data, &s.prefs); err != nil {
		return fmt.Errorf("解析个人记忆偏好失败: %w", err)
	}
	if s.prefs == nil {
		return errors.New("个人记忆偏好文件为空")
	}
	return nil
}

func (s *AgentMemoryInboxService) preferencesLocked(uid string) store.PersonalMemoryPreferences {
	if prefs, ok := s.prefs[uid]; ok {
		if prefs.Revision == 0 {
			prefs.Revision = 1
			prefs.AutoMemoryEnabled = prefs.MemoryAutoWrite && prefs.PostTurnExtractEnabled
			prefs.HygieneEnabled = false
		}
		return prefs
	}
	return store.PersonalMemoryPreferences{PostTurnExtractEnabled: true, Revision: 1}
}

// GetUserMemoryPreferences 返回当前用户的个人记忆偏好，首次访问默认关闭自动写入和定期整理。
func (s *AgentMemoryInboxService) GetUserMemoryPreferences(ctx context.Context, userID string) (store.PersonalMemoryPreferences, error) {
	uid := strings.TrimSpace(userID)
	if repo := s.activeRepo(); repo != nil {
		return repo.GetUserMemoryPreferences(ctx, uid)
	}
	if rt := GetHARuntime(); rt != nil && rt.HAEnabled {
		return store.PersonalMemoryPreferences{}, store.ErrConflict
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.prefsLoadErr != nil {
		return store.PersonalMemoryPreferences{}, s.prefsLoadErr
	}
	return s.preferencesLocked(uid), nil
}

// PatchUserMemoryPreferences 在同一临界区内合并局部偏好并保存，写入失败时内存保留旧值。
func (s *AgentMemoryInboxService) PatchUserMemoryPreferences(ctx context.Context, userID string, patch store.PersonalMemoryPreferencesPatch) (store.PersonalMemoryPreferences, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return store.PersonalMemoryPreferences{}, fmt.Errorf("%w: user_id is required", store.ErrValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.PatchUserMemoryPreferences(ctx, uid, patch)
	}
	if rt := GetHARuntime(); rt != nil && rt.HAEnabled {
		return store.PersonalMemoryPreferences{}, store.ErrConflict
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.prefsLoadErr != nil {
		return store.PersonalMemoryPreferences{}, s.prefsLoadErr
	}
	if err := ctx.Err(); err != nil {
		return store.PersonalMemoryPreferences{}, err
	}
	prefs := s.preferencesLocked(uid)
	if err := prefs.ApplyMemoryPatch(patch); err != nil {
		return prefs, err
	}
	if s.prefsFile != "" {
		next := maps.Clone(s.prefs)
		next[uid] = prefs
		if err := writeAtomicJSON0600(s.prefsFile, next); err != nil {
			return store.PersonalMemoryPreferences{}, fmt.Errorf("保存个人记忆偏好失败: %w", err)
		}
	}
	s.prefs[uid] = prefs
	return prefs, nil
}

// SetUserMemoryPreferences 显式替换三个用户偏好开关。
func (s *AgentMemoryInboxService) SetUserMemoryPreferences(ctx context.Context, userID string, prefs store.PersonalMemoryPreferences) error {
	_, err := s.PatchUserMemoryPreferences(ctx, userID, store.PersonalMemoryPreferencesPatch{
		DreamEnabled: &prefs.DreamEnabled, MemoryAutoWrite: &prefs.MemoryAutoWrite, PostTurnExtractEnabled: &prefs.PostTurnExtractEnabled,
	})
	return err
}
