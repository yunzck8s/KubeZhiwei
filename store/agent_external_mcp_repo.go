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

// AgentExternalMCPServerRecord 描述受管外部 MCP 服务器注册表记录（对应 agent_external_mcp_servers）。
// AuthSecretEnc 存储 AES-256-GCM enc:v2: 密文，严禁在任何 API 响应中回显。
type AgentExternalMCPServerRecord struct {
	ID                        string          `json:"id"`
	Name                      string          `json:"name"`
	Namespace                 string          `json:"namespace"`
	Transport                 string          `json:"transport"`
	EndpointURL               string          `json:"endpoint_url"`
	CommandTemplateID         string          `json:"command_template_id"`
	AuthSecretEnc             string          `json:"-"`
	AuthHeaderName            string          `json:"auth_header_name"`
	VisibleUsersJSON          json.RawMessage `json:"visible_users_json"`
	VisibleClustersJSON       json.RawMessage `json:"visible_clusters_json"`
	DirectToolsMode           string          `json:"direct_tools_mode"`
	DirectToolsJSON           json.RawMessage `json:"direct_tools_json"`
	ApprovedReadonlyToolsJSON json.RawMessage `json:"approved_readonly_tools_json"`
	CatalogSchemaSHA256       string          `json:"catalog_schema_sha256"`
	IdleTimeoutSec            int             `json:"idle_timeout_sec"`
	Enabled                   bool            `json:"enabled"`
	HealthStatus              string          `json:"health_status"`
	HealthError               string          `json:"health_error"`
	Revision                  int64           `json:"revision"`
	UpdatedBy                 string          `json:"updated_by"`
	CreatedAt                 time.Time       `json:"created_at"`
	UpdatedAt                 time.Time       `json:"updated_at"`
}

// AgentExternalMCPRepository 定义受管外部 MCP 服务器注册表的持久化契约。
type AgentExternalMCPRepository interface {
	ListExternalMCPServers(ctx context.Context) ([]AgentExternalMCPServerRecord, error)
	GetExternalMCPServer(ctx context.Context, id string) (*AgentExternalMCPServerRecord, error)
	CreateExternalMCPServer(ctx context.Context, rec AgentExternalMCPServerRecord) (*AgentExternalMCPServerRecord, error)
	UpdateExternalMCPServerCAS(ctx context.Context, rec AgentExternalMCPServerRecord, expectedRevision int64) (*AgentExternalMCPServerRecord, error)
}

// PostgresAgentExternalMCPRepo 基于 PostgreSQL 的 AgentExternalMCPRepository 实现。
type PostgresAgentExternalMCPRepo struct {
	pg *PostgresStore
}

// NewPostgresAgentExternalMCPRepo 创建 PostgreSQL 外部 MCP 服务器注册表仓库实例。
func NewPostgresAgentExternalMCPRepo(pg *PostgresStore) *PostgresAgentExternalMCPRepo {
	return &PostgresAgentExternalMCPRepo{pg: pg}
}

const externalMCPServerSelectColumns = `id, name, namespace, transport, endpoint_url, command_template_id,
	auth_secret_enc, auth_header_name,
	visible_users_json::text, visible_clusters_json::text,
	direct_tools_mode, direct_tools_json::text, approved_readonly_tools_json::text,
	catalog_schema_sha256, idle_timeout_sec, enabled,
	health_status, health_error, revision, updated_by, created_at, updated_at`

func normalizeExternalMCPJSONArray(raw json.RawMessage, field string) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "[]", nil
	}
	if !json.Valid(trimmed) {
		return "", fmt.Errorf("%w: %s must be valid JSON array", ErrValidation, field)
	}
	if trimmed[0] != '[' {
		return "", fmt.Errorf("%w: %s must be a JSON array", ErrValidation, field)
	}
	return string(trimmed), nil
}

func scanExternalMCPServer(scanner interface{ Scan(dest ...any) error }) (*AgentExternalMCPServerRecord, error) {
	var rec AgentExternalMCPServerRecord
	var visUsers, visClusters, directTools, approvedTools string
	err := scanner.Scan(
		&rec.ID, &rec.Name, &rec.Namespace, &rec.Transport, &rec.EndpointURL, &rec.CommandTemplateID,
		&rec.AuthSecretEnc, &rec.AuthHeaderName,
		&visUsers, &visClusters,
		&rec.DirectToolsMode, &directTools, &approvedTools,
		&rec.CatalogSchemaSHA256, &rec.IdleTimeoutSec, &rec.Enabled,
		&rec.HealthStatus, &rec.HealthError, &rec.Revision, &rec.UpdatedBy, &rec.CreatedAt, &rec.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(visUsers) == "" {
		visUsers = "[]"
	}
	if strings.TrimSpace(visClusters) == "" {
		visClusters = "[]"
	}
	if strings.TrimSpace(directTools) == "" {
		directTools = "[]"
	}
	if strings.TrimSpace(approvedTools) == "" {
		approvedTools = "[]"
	}
	rec.VisibleUsersJSON = json.RawMessage(visUsers)
	rec.VisibleClustersJSON = json.RawMessage(visClusters)
	rec.DirectToolsJSON = json.RawMessage(directTools)
	rec.ApprovedReadonlyToolsJSON = json.RawMessage(approvedTools)
	rec.CatalogSchemaSHA256 = strings.TrimSpace(rec.CatalogSchemaSHA256)
	rec.CreatedAt = rec.CreatedAt.UTC()
	rec.UpdatedAt = rec.UpdatedAt.UTC()
	return &rec, nil
}

func validateExternalMCPWriteFields(rec AgentExternalMCPServerRecord) (visUsers, visClusters, directTools, approvedTools string, err error) {
	if strings.TrimSpace(rec.ID) == "" || len(strings.TrimSpace(rec.ID)) > 64 {
		return "", "", "", "", fmt.Errorf("%w: id must be 1..64 chars", ErrValidation)
	}
	if strings.TrimSpace(rec.Name) == "" || len(strings.TrimSpace(rec.Name)) > 128 {
		return "", "", "", "", fmt.Errorf("%w: name must be 1..128 chars", ErrValidation)
	}
	if len(strings.TrimSpace(rec.Namespace)) > 64 {
		return "", "", "", "", fmt.Errorf("%w: namespace exceeds 64 chars", ErrValidation)
	}
	if strings.TrimSpace(rec.Transport) == "" {
		return "", "", "", "", fmt.Errorf("%w: transport is required", ErrValidation)
	}
	visUsers, err = normalizeExternalMCPJSONArray(rec.VisibleUsersJSON, "visible_users_json")
	if err != nil {
		return "", "", "", "", err
	}
	visClusters, err = normalizeExternalMCPJSONArray(rec.VisibleClustersJSON, "visible_clusters_json")
	if err != nil {
		return "", "", "", "", err
	}
	directTools, err = normalizeExternalMCPJSONArray(rec.DirectToolsJSON, "direct_tools_json")
	if err != nil {
		return "", "", "", "", err
	}
	approvedTools, err = normalizeExternalMCPJSONArray(rec.ApprovedReadonlyToolsJSON, "approved_readonly_tools_json")
	if err != nil {
		return "", "", "", "", err
	}
	sha := strings.TrimSpace(rec.CatalogSchemaSHA256)
	if sha != "" && len(sha) != 64 {
		return "", "", "", "", fmt.Errorf("%w: catalog_schema_sha256 must be empty or 64 hex chars", ErrValidation)
	}
	return visUsers, visClusters, directTools, approvedTools, nil
}

// ListExternalMCPServers 返回全部受管外部 MCP 服务器记录（按 name 升序；永不返回 nil 切片）。
func (r *PostgresAgentExternalMCPRepo) ListExternalMCPServers(ctx context.Context) ([]AgentExternalMCPServerRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return []AgentExternalMCPServerRecord{}, errors.New("postgres store 未初始化")
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.db.QueryContext(qCtx,
		`SELECT `+externalMCPServerSelectColumns+`
		 FROM agent_external_mcp_servers
		 ORDER BY name ASC, id ASC`)
	if err != nil {
		return []AgentExternalMCPServerRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentExternalMCPServerRecord, 0)
	for rows.Next() {
		rec, scanErr := scanExternalMCPServer(rows)
		if scanErr != nil {
			return []AgentExternalMCPServerRecord{}, wrapDBError(scanErr)
		}
		out = append(out, *rec)
	}
	if err := rows.Err(); err != nil {
		return []AgentExternalMCPServerRecord{}, wrapDBError(err)
	}
	return out, nil
}

// GetExternalMCPServer 按 ID 查询单个受管外部 MCP 服务器记录。
func (r *PostgresAgentExternalMCPRepo) GetExternalMCPServer(ctx context.Context, id string) (*AgentExternalMCPServerRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return nil, errors.New("postgres store 未初始化")
	}
	sid := strings.TrimSpace(id)
	if sid == "" {
		return nil, fmt.Errorf("%w: id is required", ErrValidation)
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	row := r.pg.db.QueryRowContext(qCtx,
		`SELECT `+externalMCPServerSelectColumns+`
		 FROM agent_external_mcp_servers
		 WHERE id = $1`, sid)
	rec, err := scanExternalMCPServer(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, wrapDBError(err)
	}
	return rec, nil
}

// CreateExternalMCPServer 创建一条新的受管外部 MCP 服务器记录（revision=1）。
func (r *PostgresAgentExternalMCPRepo) CreateExternalMCPServer(ctx context.Context, rec AgentExternalMCPServerRecord) (*AgentExternalMCPServerRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return nil, errors.New("postgres store 未初始化")
	}
	visUsers, visClusters, directTools, approvedTools, err := validateExternalMCPWriteFields(rec)
	if err != nil {
		return nil, err
	}
	now := rec.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	createdAt := rec.CreatedAt.UTC()
	if createdAt.IsZero() {
		createdAt = now
	}
	authHeader := strings.TrimSpace(rec.AuthHeaderName)
	if authHeader == "" {
		authHeader = "Authorization"
	}
	directMode := strings.TrimSpace(rec.DirectToolsMode)
	if directMode == "" {
		directMode = "search"
	}
	idleTimeout := rec.IdleTimeoutSec
	if idleTimeout <= 0 {
		idleTimeout = 600
	}
	healthStatus := strings.TrimSpace(rec.HealthStatus)
	if healthStatus == "" {
		healthStatus = "unknown"
	}
	updatedBy := strings.TrimSpace(rec.UpdatedBy)
	if len(updatedBy) > 128 {
		updatedBy = updatedBy[:128]
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	row := r.pg.db.QueryRowContext(qCtx,
		`INSERT INTO agent_external_mcp_servers (
			id, name, namespace, transport, endpoint_url, command_template_id,
			auth_secret_enc, auth_header_name,
			visible_users_json, visible_clusters_json,
			direct_tools_mode, direct_tools_json, approved_readonly_tools_json,
			catalog_schema_sha256, idle_timeout_sec, enabled,
			health_status, health_error, revision, updated_by, created_at, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8,
			$9::jsonb, $10::jsonb,
			$11, $12::jsonb, $13::jsonb,
			$14, $15, $16,
			$17, $18, 1, $19, $20, $21
		)
		RETURNING `+externalMCPServerSelectColumns,
		strings.TrimSpace(rec.ID),
		strings.TrimSpace(rec.Name),
		strings.TrimSpace(rec.Namespace),
		strings.TrimSpace(rec.Transport),
		strings.TrimSpace(rec.EndpointURL),
		strings.TrimSpace(rec.CommandTemplateID),
		rec.AuthSecretEnc,
		authHeader,
		visUsers,
		visClusters,
		directMode,
		directTools,
		approvedTools,
		strings.TrimSpace(rec.CatalogSchemaSHA256),
		idleTimeout,
		rec.Enabled,
		healthStatus,
		rec.HealthError,
		updatedBy,
		createdAt,
		now,
	)
	saved, scanErr := scanExternalMCPServer(row)
	if scanErr != nil {
		return nil, wrapDBError(scanErr)
	}
	return saved, nil
}

// UpdateExternalMCPServerCAS 使用 expected_revision 乐观并发锁更新外部 MCP 服务器记录。
func (r *PostgresAgentExternalMCPRepo) UpdateExternalMCPServerCAS(ctx context.Context, rec AgentExternalMCPServerRecord, expectedRevision int64) (*AgentExternalMCPServerRecord, error) {
	if r == nil || r.pg == nil || r.pg.db == nil {
		return nil, errors.New("postgres store 未初始化")
	}
	if expectedRevision < 1 {
		return nil, fmt.Errorf("%w: expected_revision must be >= 1", ErrValidation)
	}
	visUsers, visClusters, directTools, approvedTools, err := validateExternalMCPWriteFields(rec)
	if err != nil {
		return nil, err
	}
	now := rec.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	authHeader := strings.TrimSpace(rec.AuthHeaderName)
	if authHeader == "" {
		authHeader = "Authorization"
	}
	directMode := strings.TrimSpace(rec.DirectToolsMode)
	if directMode == "" {
		directMode = "search"
	}
	idleTimeout := rec.IdleTimeoutSec
	if idleTimeout <= 0 {
		idleTimeout = 600
	}
	healthStatus := strings.TrimSpace(rec.HealthStatus)
	if healthStatus == "" {
		healthStatus = "unknown"
	}
	updatedBy := strings.TrimSpace(rec.UpdatedBy)
	if len(updatedBy) > 128 {
		updatedBy = updatedBy[:128]
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	row := r.pg.db.QueryRowContext(qCtx,
		`UPDATE agent_external_mcp_servers
		 SET name = $2,
		     namespace = $3,
		     transport = $4,
		     endpoint_url = $5,
		     command_template_id = $6,
		     auth_secret_enc = $7,
		     auth_header_name = $8,
		     visible_users_json = $9::jsonb,
		     visible_clusters_json = $10::jsonb,
		     direct_tools_mode = $11,
		     direct_tools_json = $12::jsonb,
		     approved_readonly_tools_json = $13::jsonb,
		     catalog_schema_sha256 = $14,
		     idle_timeout_sec = $15,
		     enabled = $16,
		     health_status = $17,
		     health_error = $18,
		     revision = revision + 1,
		     updated_by = $19,
		     updated_at = $20
		 WHERE id = $1 AND revision = $21
		 RETURNING `+externalMCPServerSelectColumns,
		strings.TrimSpace(rec.ID),
		strings.TrimSpace(rec.Name),
		strings.TrimSpace(rec.Namespace),
		strings.TrimSpace(rec.Transport),
		strings.TrimSpace(rec.EndpointURL),
		strings.TrimSpace(rec.CommandTemplateID),
		rec.AuthSecretEnc,
		authHeader,
		visUsers,
		visClusters,
		directMode,
		directTools,
		approvedTools,
		strings.TrimSpace(rec.CatalogSchemaSHA256),
		idleTimeout,
		rec.Enabled,
		healthStatus,
		rec.HealthError,
		updatedBy,
		now,
		expectedRevision,
	)
	saved, scanErr := scanExternalMCPServer(row)
	if scanErr != nil {
		if errors.Is(scanErr, sql.ErrNoRows) {
			var exists int
			checkErr := r.pg.db.QueryRowContext(qCtx,
				`SELECT 1 FROM agent_external_mcp_servers WHERE id = $1`,
				strings.TrimSpace(rec.ID)).Scan(&exists)
			if errors.Is(checkErr, sql.ErrNoRows) {
				return nil, ErrNotFound
			}
			if checkErr != nil {
				return nil, wrapDBError(checkErr)
			}
			return nil, ErrConflict
		}
		return nil, wrapDBError(scanErr)
	}
	return saved, nil
}
