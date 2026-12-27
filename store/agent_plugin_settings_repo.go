package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AgentPluginSettingRecord 描述知微台内置插件的持久化启停与非密配置状态（对应 agent_plugin_settings）。
type AgentPluginSettingRecord struct {
	PluginID   string          `json:"plugin_id"`
	Enabled    bool            `json:"enabled"`
	ConfigJSON json.RawMessage `json:"config_json"`
	Revision   int64           `json:"revision"`
	UpdatedBy  string          `json:"updated_by"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// AgentPluginSettingsRepository 定义插件设置的持久化与 CAS 更新契约。
type AgentPluginSettingsRepository interface {
	ListPluginSettings(ctx context.Context) ([]AgentPluginSettingRecord, error)
	GetPluginSetting(ctx context.Context, pluginID string) (*AgentPluginSettingRecord, error)
	UpsertPluginSettingCAS(ctx context.Context, rec AgentPluginSettingRecord, expectedRevision *int64) (*AgentPluginSettingRecord, error)
}

// PostgresAgentPluginSettingsRepo 基于 PostgreSQL 的 AgentPluginSettingsRepository 实现。
type PostgresAgentPluginSettingsRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentPluginSettingsRepo 创建 PostgreSQL 插件设置仓库实例。
func NewPostgresAgentPluginSettingsRepo(pg *PostgresStore) *PostgresAgentPluginSettingsRepo {
	return &PostgresAgentPluginSettingsRepo{pg: pg}
}

func normalizePluginConfigJSON(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "{}", nil
	}
	if !json.Valid(trimmed) {
		return "", fmt.Errorf("%w: config_json must be valid JSON", ErrValidation)
	}
	return string(trimmed), nil
}

// ListPluginSettings 返回全部插件设置记录（按 plugin_id 升序；永不返回 nil 切片）。
func (r *PostgresAgentPluginSettingsRepo) ListPluginSettings(ctx context.Context) ([]AgentPluginSettingRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return []AgentPluginSettingRecord{}, errors.New("postgres store 未初始化")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.db.QueryContext(qCtx,
		`SELECT plugin_id, enabled, config_json::text, revision, updated_by, updated_at
		 FROM agent_plugin_settings
		 ORDER BY plugin_id ASC`)
	if err != nil {
		return []AgentPluginSettingRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentPluginSettingRecord, 0)
	for rows.Next() {
		var rec AgentPluginSettingRecord
		var cfgText string
		if scanErr := rows.Scan(&rec.PluginID, &rec.Enabled, &cfgText, &rec.Revision, &rec.UpdatedBy, &rec.UpdatedAt); scanErr != nil {
			return []AgentPluginSettingRecord{}, wrapDBError(scanErr)
		}
		if strings.TrimSpace(cfgText) == "" {
			cfgText = "{}"
		}
		rec.ConfigJSON = json.RawMessage(cfgText)
		rec.UpdatedAt = rec.UpdatedAt.UTC()
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return []AgentPluginSettingRecord{}, wrapDBError(err)
	}
	return out, nil
}

// GetPluginSetting 读取单个插件设置记录。
func (r *PostgresAgentPluginSettingsRepo) GetPluginSetting(ctx context.Context, pluginID string) (*AgentPluginSettingRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return nil, errors.New("postgres store 未初始化")
	}
	pid := strings.TrimSpace(pluginID)
	if pid == "" {
		return nil, fmt.Errorf("%w: plugin_id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	var rec AgentPluginSettingRecord
	var cfgText string
	err := r.pg.db.QueryRowContext(qCtx,
		`SELECT plugin_id, enabled, config_json::text, revision, updated_by, updated_at
		 FROM agent_plugin_settings
		 WHERE plugin_id = $1`, pid).
		Scan(&rec.PluginID, &rec.Enabled, &cfgText, &rec.Revision, &rec.UpdatedBy, &rec.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, wrapDBError(err)
	}
	if strings.TrimSpace(cfgText) == "" {
		cfgText = "{}"
	}
	rec.ConfigJSON = json.RawMessage(cfgText)
	rec.UpdatedAt = rec.UpdatedAt.UTC()
	return &rec, nil
}

// UpsertPluginSettingCAS 使用乐观并发控制（expected_revision）插入或更新插件设置。
// expectedRevision == nil 时允许覆盖并递增 revision；
// *expectedRevision == 0 时仅在记录不存在时插入 revision=1，否则返回 ErrConflict；
// *expectedRevision > 0 时仅在当前 revision 匹配时更新并递增，否则返回 ErrConflict。
func (r *PostgresAgentPluginSettingsRepo) UpsertPluginSettingCAS(ctx context.Context, rec AgentPluginSettingRecord, expectedRevision *int64) (*AgentPluginSettingRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return nil, errors.New("postgres store 未初始化")
	}
	pid := strings.TrimSpace(rec.PluginID)
	if pid == "" {
		return nil, fmt.Errorf("%w: plugin_id is required", ErrValidation)
	}
	if len(pid) > 64 {
		return nil, fmt.Errorf("%w: plugin_id exceeds 64 chars", ErrValidation)
	}
	cfgText, err := normalizePluginConfigJSON(rec.ConfigJSON)
	if err != nil {
		return nil, err
	}
	updatedBy := strings.TrimSpace(rec.UpdatedBy)
	if len(updatedBy) > 128 {
		updatedBy = updatedBy[:128]
	}
	now := rec.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	var saved AgentPluginSettingRecord
	var savedCfg string

	switch {
	case expectedRevision == nil:
		err = r.pg.db.QueryRowContext(qCtx,
			`INSERT INTO agent_plugin_settings (plugin_id, enabled, config_json, revision, updated_by, updated_at)
			 VALUES ($1, $2, $3::jsonb, 1, $4, $5)
			 ON CONFLICT (plugin_id) DO UPDATE
			 SET enabled = EXCLUDED.enabled,
			     config_json = EXCLUDED.config_json,
			     revision = agent_plugin_settings.revision + 1,
			     updated_by = EXCLUDED.updated_by,
			     updated_at = EXCLUDED.updated_at
			 RETURNING plugin_id, enabled, config_json::text, revision, updated_by, updated_at`,
			pid, rec.Enabled, cfgText, updatedBy, now).
			Scan(&saved.PluginID, &saved.Enabled, &savedCfg, &saved.Revision, &saved.UpdatedBy, &saved.UpdatedAt)
	case *expectedRevision == 0:
		err = r.pg.db.QueryRowContext(qCtx,
			`INSERT INTO agent_plugin_settings (plugin_id, enabled, config_json, revision, updated_by, updated_at)
			 VALUES ($1, $2, $3::jsonb, 1, $4, $5)
			 ON CONFLICT (plugin_id) DO NOTHING
			 RETURNING plugin_id, enabled, config_json::text, revision, updated_by, updated_at`,
			pid, rec.Enabled, cfgText, updatedBy, now).
			Scan(&saved.PluginID, &saved.Enabled, &savedCfg, &saved.Revision, &saved.UpdatedBy, &saved.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrConflict
		}
	case *expectedRevision > 0:
		err = r.pg.db.QueryRowContext(qCtx,
			`UPDATE agent_plugin_settings
			 SET enabled = $2,
			     config_json = $3::jsonb,
			     revision = revision + 1,
			     updated_by = $4,
			     updated_at = $5
			 WHERE plugin_id = $1 AND revision = $6
			 RETURNING plugin_id, enabled, config_json::text, revision, updated_by, updated_at`,
			pid, rec.Enabled, cfgText, updatedBy, now, *expectedRevision).
			Scan(&saved.PluginID, &saved.Enabled, &savedCfg, &saved.Revision, &saved.UpdatedBy, &saved.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrConflict
		}
	default:
		return nil, fmt.Errorf("%w: expected_revision must be >= 0", ErrValidation)
	}
	if err != nil {
		return nil, wrapDBError(err)
	}
	if strings.TrimSpace(savedCfg) == "" {
		savedCfg = "{}"
	}
	saved.ConfigJSON = json.RawMessage(savedCfg)
	saved.UpdatedAt = saved.UpdatedAt.UTC()
	return &saved, nil
}
