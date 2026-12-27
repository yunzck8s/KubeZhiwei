package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// UserAIPreferencesRecord 用户个人 AI 模型与子代理偏好设置
type UserAIPreferencesRecord struct {
	UserID             string `json:"user_id"`
	LastProviderID     string `json:"last_provider_id"`
	LastModelID        string `json:"last_model_id"`
	LastEffort         string `json:"last_effort"`
	SubagentEnabled    bool   `json:"subagent_enabled"`
	SubagentProviderID string `json:"subagent_provider_id"`
	SubagentModelID    string `json:"subagent_model_id"`
	SubagentEffort     string `json:"subagent_effort"`
	UpdatedAt          string `json:"updated_at"`
}

// AgentPrefsRepository 用户 AI 偏好设置持久化契约
type AgentPrefsRepository interface {
	GetPreferences(ctx context.Context, userID string) (*UserAIPreferencesRecord, error)
	UpsertPreferences(ctx context.Context, pref *UserAIPreferencesRecord) error
	UpsertLastModel(ctx context.Context, userID, providerID, modelID, effort string) error
}

// PostgresAgentPrefsRepo 基于 PostgreSQL 的 AgentPrefsRepository 实现
type PostgresAgentPrefsRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentPrefsRepo 创建 PostgreSQL 用户 AI 偏好仓库实例
func NewPostgresAgentPrefsRepo(pg *PostgresStore) *PostgresAgentPrefsRepo {
	return &PostgresAgentPrefsRepo{pg: pg}
}

func (r *PostgresAgentPrefsRepo) GetPreferences(ctx context.Context, userID string) (*UserAIPreferencesRecord, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, fmt.Errorf("%w: user_id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	var rec UserAIPreferencesRecord
	var updatedAt time.Time
	err := r.pg.DB().QueryRowContext(qCtx,
		`SELECT user_id, last_provider_id, last_model_id, last_effort, subagent_enabled, subagent_provider_id, subagent_model_id, subagent_effort, updated_at
		 FROM user_ai_preferences WHERE user_id = $1`,
		uid,
	).Scan(
		&rec.UserID, &rec.LastProviderID, &rec.LastModelID, &rec.LastEffort,
		&rec.SubagentEnabled, &rec.SubagentProviderID, &rec.SubagentModelID, &rec.SubagentEffort,
		&updatedAt,
	)
	if err != nil {
		return nil, wrapDBError(err)
	}
	rec.UpdatedAt = formatRFC3339UTC(updatedAt)
	return &rec, nil
}

func (r *PostgresAgentPrefsRepo) UpsertPreferences(ctx context.Context, pref *UserAIPreferencesRecord) error {
	if pref == nil || strings.TrimSpace(pref.UserID) == "" {
		return fmt.Errorf("%w: user_id is required", ErrValidation)
	}
	pref.UserID = strings.TrimSpace(pref.UserID)
	updatedAt := time.Now().UTC()
	if strings.TrimSpace(pref.UpdatedAt) != "" {
		updatedAt = parseFlexibleTime(pref.UpdatedAt)
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO user_ai_preferences (user_id, last_provider_id, last_model_id, last_effort, subagent_enabled, subagent_provider_id, subagent_model_id, subagent_effort, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (user_id) DO UPDATE SET last_provider_id=EXCLUDED.last_provider_id, last_model_id=EXCLUDED.last_model_id, last_effort=EXCLUDED.last_effort, subagent_enabled=EXCLUDED.subagent_enabled, subagent_provider_id=EXCLUDED.subagent_provider_id, subagent_model_id=EXCLUDED.subagent_model_id, subagent_effort=EXCLUDED.subagent_effort, updated_at=EXCLUDED.updated_at`,
		pref.UserID,
		strings.TrimSpace(pref.LastProviderID), strings.TrimSpace(pref.LastModelID), strings.TrimSpace(pref.LastEffort),
		pref.SubagentEnabled,
		strings.TrimSpace(pref.SubagentProviderID), strings.TrimSpace(pref.SubagentModelID), strings.TrimSpace(pref.SubagentEffort),
		updatedAt,
	)
	if err != nil {
		return wrapDBError(err)
	}
	pref.UpdatedAt = formatRFC3339UTC(updatedAt)
	return nil
}

// UpsertLastModel 仅更新主模型粘性偏好列，避免覆盖并发修改的子代理偏好。
func (r *PostgresAgentPrefsRepo) UpsertLastModel(ctx context.Context, userID, providerID, modelID, effort string) error {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return fmt.Errorf("%w: user_id is required", ErrValidation)
	}
	now := time.Now().UTC()
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx,
		`INSERT INTO user_ai_preferences (user_id, last_provider_id, last_model_id, last_effort, subagent_enabled, subagent_provider_id, subagent_model_id, subagent_effort, updated_at)
		 VALUES ($1, $2, $3, $4, true, '', '', '', $5)
		 ON CONFLICT (user_id) DO UPDATE SET last_provider_id=EXCLUDED.last_provider_id, last_model_id=EXCLUDED.last_model_id, last_effort=EXCLUDED.last_effort, updated_at=EXCLUDED.updated_at`,
		uid, strings.TrimSpace(providerID), strings.TrimSpace(modelID), strings.TrimSpace(effort), now,
	)
	return wrapDBError(err)
}
