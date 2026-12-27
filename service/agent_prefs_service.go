package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

// AgentPrefsService 用户个人 AI 偏好设置服务（HA PostgreSQL + 单机 JSON 回退）
type AgentPrefsService struct {
	repo     store.AgentPrefsRepository
	filePath string
	nowFn    func() time.Time

	mu    sync.RWMutex
	prefs map[string]store.UserAIPreferencesRecord
}

// NewAgentPrefsService 创建用户 AI 偏好设置服务
func NewAgentPrefsService(repo store.AgentPrefsRepository, standaloneFile string) *AgentPrefsService {
	s := &AgentPrefsService{
		repo:     repo,
		filePath: strings.TrimSpace(standaloneFile),
		nowFn:    func() time.Time { return time.Now().UTC() },
		prefs:    make(map[string]store.UserAIPreferencesRecord),
	}
	if s.filePath != "" && s.activeRepo() == nil {
		s.loadStandaloneFile()
	}
	return s
}

func (s *AgentPrefsService) activeRepo() store.AgentPrefsRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil {
		return store.NewPostgresAgentPrefsRepo(rt.Postgres)
	}
	return nil
}

func (s *AgentPrefsService) loadStandaloneFile() {
	raw, err := os.ReadFile(s.filePath)
	if err != nil || len(raw) == 0 {
		return
	}
	var m map[string]store.UserAIPreferencesRecord
	if err := json.Unmarshal(raw, &m); err != nil {
		logger.Warn("加载 standalone user_ai_preferences 文件失败，已忽略: " + err.Error())
		return
	}
	if m != nil {
		s.prefs = m
	}
}

func (s *AgentPrefsService) saveStandaloneLocked() error {
	if s.filePath == "" {
		return nil
	}
	if dir := filepath.Dir(s.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(s.prefs, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.filePath)
}

func defaultUserAIPreferences(userID string) *store.UserAIPreferencesRecord {
	return &store.UserAIPreferencesRecord{
		UserID:          userID,
		SubagentEnabled: true,
	}
}

// Get 获取指定用户的 AI 模型与子代理偏好（未设置时返回默认启用子代理的初始偏好）
func (s *AgentPrefsService) Get(ctx context.Context, userID string) (*store.UserAIPreferencesRecord, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, fmt.Errorf("%w: user_id is required", store.ErrValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		rec, err := repo.GetPreferences(ctx, uid)
		if errors.Is(err, store.ErrNotFound) {
			return defaultUserAIPreferences(uid), nil
		}
		return rec, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.prefs[uid]
	if !ok {
		return defaultUserAIPreferences(uid), nil
	}
	cp := rec
	return &cp, nil
}

// UserAIPreferencesPatch 用户 AI 偏好局部更新载体（nil 字段保留现有持久化值）
type UserAIPreferencesPatch struct {
	LastProviderID     *string `json:"last_provider_id"`
	LastModelID        *string `json:"last_model_id"`
	LastEffort         *string `json:"last_effort"`
	SubagentEnabled    *bool   `json:"subagent_enabled"`
	SubagentProviderID *string `json:"subagent_provider_id"`
	SubagentModelID    *string `json:"subagent_model_id"`
	SubagentEffort     *string `json:"subagent_effort"`
}

// Patch 局部合并更新指定用户的 AI 模型与子代理偏好（未传入字段保留现有持久化值）
func (s *AgentPrefsService) Patch(ctx context.Context, userID string, patch UserAIPreferencesPatch) (*store.UserAIPreferencesRecord, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, fmt.Errorf("%w: user_id is required", store.ErrValidation)
	}
	applyPatch := func(cur *store.UserAIPreferencesRecord) store.UserAIPreferencesRecord {
		merged := *cur
		merged.UserID = uid
		if patch.LastProviderID != nil {
			merged.LastProviderID = strings.TrimSpace(*patch.LastProviderID)
		}
		if patch.LastModelID != nil {
			merged.LastModelID = strings.TrimSpace(*patch.LastModelID)
		}
		if patch.LastEffort != nil {
			merged.LastEffort = strings.TrimSpace(*patch.LastEffort)
		}
		if patch.SubagentEnabled != nil {
			merged.SubagentEnabled = *patch.SubagentEnabled
		}
		if patch.SubagentProviderID != nil {
			merged.SubagentProviderID = strings.TrimSpace(*patch.SubagentProviderID)
		}
		if patch.SubagentModelID != nil {
			merged.SubagentModelID = strings.TrimSpace(*patch.SubagentModelID)
		}
		if patch.SubagentEffort != nil {
			merged.SubagentEffort = strings.TrimSpace(*patch.SubagentEffort)
		}
		return merged
	}
	if repo := s.activeRepo(); repo != nil {
		cur, err := repo.GetPreferences(ctx, uid)
		if errors.Is(err, store.ErrNotFound) {
			cur = defaultUserAIPreferences(uid)
		} else if err != nil {
			return nil, err
		}
		merged := applyPatch(cur)
		if err := repo.UpsertPreferences(ctx, &merged); err != nil {
			return nil, err
		}
		return &merged, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.prefs[uid]
	if !ok {
		cur = *defaultUserAIPreferences(uid)
	}
	merged := applyPatch(&cur)
	merged.UpdatedAt = s.nowFn().Format(time.RFC3339)
	s.prefs[uid] = merged
	if err := s.saveStandaloneLocked(); err != nil {
		return nil, err
	}
	cp := merged
	return &cp, nil
}

// Update 保存指定用户的 AI 模型与子代理偏好
func (s *AgentPrefsService) Update(ctx context.Context, userID string, in store.UserAIPreferencesRecord) (*store.UserAIPreferencesRecord, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, fmt.Errorf("%w: user_id is required", store.ErrValidation)
	}
	rec := store.UserAIPreferencesRecord{
		UserID:             uid,
		LastProviderID:     strings.TrimSpace(in.LastProviderID),
		LastModelID:        strings.TrimSpace(in.LastModelID),
		LastEffort:         strings.TrimSpace(in.LastEffort),
		SubagentEnabled:    in.SubagentEnabled,
		SubagentProviderID: strings.TrimSpace(in.SubagentProviderID),
		SubagentModelID:    strings.TrimSpace(in.SubagentModelID),
		SubagentEffort:     strings.TrimSpace(in.SubagentEffort),
	}
	if repo := s.activeRepo(); repo != nil {
		if err := repo.UpsertPreferences(ctx, &rec); err != nil {
			return nil, err
		}
		return &rec, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec.UpdatedAt = s.nowFn().Format(time.RFC3339)
	s.prefs[uid] = rec
	if err := s.saveStandaloneLocked(); err != nil {
		return nil, err
	}
	cp := rec
	return &cp, nil
}

// UpdateLastModel 仅更新用户最近一次使用的主模型选择（保留子代理偏好不变）
func (s *AgentPrefsService) UpdateLastModel(ctx context.Context, userID, providerID, modelID, effort string) error {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return fmt.Errorf("%w: user_id is required", store.ErrValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.UpsertLastModel(ctx, uid, providerID, modelID, effort)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.prefs[uid]
	if !ok {
		cur = *defaultUserAIPreferences(uid)
	}
	cur.LastProviderID = strings.TrimSpace(providerID)
	cur.LastModelID = strings.TrimSpace(modelID)
	cur.LastEffort = strings.TrimSpace(effort)
	cur.UpdatedAt = s.nowFn().Format(time.RFC3339)
	s.prefs[uid] = cur
	return s.saveStandaloneLocked()
}
