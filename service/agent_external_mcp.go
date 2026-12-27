package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

const (
	ExternalMCPTransportStreamableHTTP = "streamable_http"
	ExternalMCPTransportSSE            = "sse"
	ExternalMCPTransportStdio          = "stdio"

	ExternalMCPDirectToolsSearch    = "search"
	ExternalMCPDirectToolsFalse     = "false"
	ExternalMCPDirectToolsAllowlist = "allowlist"
	ExternalMCPDirectToolsTrue      = "true"

	maxExternalMCPInvokeTimeout  = 30 * time.Second
	defaultExternalMCPTimeout    = 15 * time.Second
	maxExternalMCPResponseBytes  = 512 << 10 // 512 KiB
	defaultExternalMCPIdleSec    = 600
	minExternalMCPIdleSec        = 30
	maxExternalMCPIdleSec        = 3600
	maxExternalMCPListItems      = 256
	maxExternalMCPHealthErrRunes = 400

	// DefaultExternalMCPRequiredWritePerm 未核准/写态外部 MCP 工具默认要求的权限键。
	DefaultExternalMCPRequiredWritePerm = "agent.settings.manage"
	externalMCPRoleEntryPrefix          = "role:"
	externalMCPWritePermEntryPrefix     = "write_perm:"
)

var (
	// ErrExternalMCPNotFound 表示外部 MCP 服务器不存在（HTTP 404）。
	ErrExternalMCPNotFound = errors.New("外部 MCP 服务器不存在")
	// ErrExternalMCPConflict 表示名称冲突或乐观锁版本过期（HTTP 409）。
	ErrExternalMCPConflict = errors.New("外部 MCP 服务器配置冲突或版本已过期，请刷新后重试")
	// ErrExternalMCPValidation 表示参数或策略校验失败（HTTP 400）。
	ErrExternalMCPValidation = errors.New("外部 MCP 服务器配置参数无效")
	// ErrExternalMCPForbidden 表示插件/服务器未启用、无可见范围或工具未核准为只读（HTTP 403）。
	ErrExternalMCPForbidden = errors.New("外部 MCP 调用被安全策略拒绝")
	// ErrExternalMCPGateway 表示出站调用失败（HTTP 502）。
	ErrExternalMCPGateway = errors.New("外部 MCP 出站调用失败")

	externalMCPIDPattern       = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	externalMCPHeaderNameRegex = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]{1,64}$")
	externalMCPSHA256Regex     = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	externalMCPStdioMetaChars  = ";|&`$()<>\r\n\x00 \t'\"\\"

	forbiddenExternalMCPAuthHeaders = map[string]bool{
		"x-kubea-mcp-scope": true, "x-kubea-tool-use-id": true,
		"x-kubea-remediation-run": true, "x-kubea-schedule-notify-run": true,
		"x-kubea-subagent-task-id": true, "host": true,
		"content-length": true, "transfer-encoding": true,
		"connection": true, "proxy-authorization": true,
	}
)

// ExternalMCPStdioTemplate 描述静态允许的只读 stdio MCP 命令模板。
type ExternalMCPStdioTemplate struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

// AllowedExternalMCPStdioTemplates 是 stdio 传输唯一允许的静态命令模板白名单。
var AllowedExternalMCPStdioTemplates = map[string]ExternalMCPStdioTemplate{
	"readonly-cmdb-mcp": {ID: "readonly-cmdb-mcp", Description: "只读 CMDB 资产查询 MCP 模板"},
	"readonly-git-mcp":  {ID: "readonly-git-mcp", Description: "只读 Git 仓库检索 MCP 模板"},
	"readonly-docs-mcp": {ID: "readonly-docs-mcp", Description: "只读运维文档检索 MCP 模板"},
}

// ExternalMCPServerView 是管理端返回的脱敏视图（永不含明文或密文密钥）。
type ExternalMCPServerView struct {
	ID                      string   `json:"id"`
	Name                    string   `json:"name"`
	Namespace               string   `json:"namespace"`
	Transport               string   `json:"transport"`
	EndpointURL             string   `json:"endpoint_url"`
	CommandTemplateID       string   `json:"command_template_id"`
	HasSecret               bool     `json:"has_secret"`
	AuthHeaderName          string   `json:"auth_header_name"`
	VisibleUsers            []string `json:"visible_users"`
	VisibleRoles            []string `json:"visible_roles"`
	VisibleClusters         []string `json:"visible_clusters"`
	RequiredWritePermission string   `json:"required_write_permission"`
	DirectToolsMode         string   `json:"direct_tools_mode"`
	DirectTools             []string `json:"direct_tools"`
	ApprovedReadonlyTools   []string `json:"approved_readonly_tools"`
	CatalogSchemaSHA256     string   `json:"catalog_schema_sha256"`
	IdleTimeoutSec          int      `json:"idle_timeout_sec"`
	Enabled                 bool     `json:"enabled"`
	HealthStatus            string   `json:"health_status"`
	HealthError             string   `json:"health_error"`
	Revision                int64    `json:"revision"`
	UpdatedBy               string   `json:"updated_by,omitempty"`
	CreatedAt               string   `json:"created_at,omitempty"`
	UpdatedAt               string   `json:"updated_at,omitempty"`
}

// ExternalMCPCatalogEntry 是内部 Sidecar 目录端点返回的脱敏可见服务器条目。
type ExternalMCPCatalogEntry struct {
	Tools                       []externalToolDefinition `json:"tools"`
	ObservedCatalogSchemaSHA256 string                   `json:"observed_catalog_schema_sha256"`
	ID                          string                   `json:"id"`
	Name                        string                   `json:"name"`
	Namespace                   string                   `json:"namespace"`
	Transport                   string                   `json:"transport"`
	CommandTemplateID           string                   `json:"command_template_id,omitempty"`
	HasSecret                   bool                     `json:"has_secret"`
	DirectToolsMode             string                   `json:"direct_tools_mode"`
	DirectTools                 []string                 `json:"direct_tools"`
	ApprovedReadonlyTools       []string                 `json:"approved_readonly_tools"`
	RequiredWritePermission     string                   `json:"required_write_permission"`
	CatalogSchemaSHA256         string                   `json:"catalog_schema_sha256"`
	IdleTimeoutSec              int                      `json:"idle_timeout_sec"`
	HealthStatus                string                   `json:"health_status"`
	Revision                    int64                    `json:"revision"`
}

// ExternalMCPCatalogResponse 是 GET /api/agent/internal/external-mcp/catalog 的响应体。
type ExternalMCPCatalogResponse struct {
	PluginEnabled bool                      `json:"plugin_enabled"`
	Servers       []ExternalMCPCatalogEntry `json:"servers"`
}

// ExternalMCPCreateRequest 是 POST /api/agent/external-mcp-servers 的请求体。
type ExternalMCPCreateRequest struct {
	ID                      string   `json:"id,omitempty"`
	Name                    string   `json:"name"`
	Namespace               string   `json:"namespace,omitempty"`
	Transport               string   `json:"transport"`
	EndpointURL             string   `json:"endpoint_url,omitempty"`
	CommandTemplateID       string   `json:"command_template_id,omitempty"`
	AuthSecret              string   `json:"auth_secret,omitempty"`
	AuthHeaderName          string   `json:"auth_header_name,omitempty"`
	VisibleUsers            []string `json:"visible_users,omitempty"`
	VisibleRoles            []string `json:"visible_roles,omitempty"`
	VisibleClusters         []string `json:"visible_clusters,omitempty"`
	RequiredWritePermission string   `json:"required_write_permission,omitempty"`
	DirectToolsMode         string   `json:"direct_tools_mode,omitempty"`
	DirectTools             []string `json:"direct_tools,omitempty"`
	ApprovedReadonlyTools   []string `json:"approved_readonly_tools,omitempty"`
	CatalogSchemaSHA256     string   `json:"catalog_schema_sha256,omitempty"`
	IdleTimeoutSec          int      `json:"idle_timeout_sec,omitempty"`
	Enabled                 *bool    `json:"enabled,omitempty"`
}

// ExternalMCPUpdateRequest 是 PUT /api/agent/external-mcp-servers/:id 的请求体（强制 CAS expected_revision）。
type ExternalMCPUpdateRequest struct {
	Name                    *string   `json:"name,omitempty"`
	Namespace               *string   `json:"namespace,omitempty"`
	Transport               *string   `json:"transport,omitempty"`
	EndpointURL             *string   `json:"endpoint_url,omitempty"`
	CommandTemplateID       *string   `json:"command_template_id,omitempty"`
	AuthSecret              *string   `json:"auth_secret,omitempty"`
	ClearSecret             bool      `json:"clear_secret,omitempty"`
	AuthHeaderName          *string   `json:"auth_header_name,omitempty"`
	VisibleUsers            *[]string `json:"visible_users,omitempty"`
	VisibleRoles            *[]string `json:"visible_roles,omitempty"`
	VisibleClusters         *[]string `json:"visible_clusters,omitempty"`
	RequiredWritePermission *string   `json:"required_write_permission,omitempty"`
	DirectToolsMode         *string   `json:"direct_tools_mode,omitempty"`
	DirectTools             *[]string `json:"direct_tools,omitempty"`
	ApprovedReadonlyTools   *[]string `json:"approved_readonly_tools,omitempty"`
	CatalogSchemaSHA256     *string   `json:"catalog_schema_sha256,omitempty"`
	IdleTimeoutSec          *int      `json:"idle_timeout_sec,omitempty"`
	Enabled                 *bool     `json:"enabled,omitempty"`
	HealthStatus            *string   `json:"health_status,omitempty"`
	HealthError             *string   `json:"health_error,omitempty"`
	ExpectedRevision        *int64    `json:"expected_revision"`
}

// ExternalMCPInvokeRequest 是 POST /api/agent/internal/external-mcp/invoke 的请求体。
type ExternalMCPInvokeRequest struct {
	Revision                    int64           `json:"revision"`
	ObservedCatalogSchemaSHA256 string          `json:"observed_catalog_schema_sha256"`
	SingleApproved              bool            `json:"single_approved"`
	ToolUseID                   string          `json:"tool_use_id,omitempty"`
	ServerID                    string          `json:"server_id"`
	ToolName                    string          `json:"tool_name"`
	Arguments                   json.RawMessage `json:"arguments,omitempty"`
	UserID                      string          `json:"user_id"`
	Cluster                     string          `json:"cluster"`
	TimeoutMs                   int             `json:"timeout_ms,omitempty"`
}

// ExternalMCPInvokeResponse 是 POST /api/agent/internal/external-mcp/invoke 的响应体。
type ExternalMCPInvokeResponse struct {
	IsError     bool            `json:"is_error"`
	ServerID    string          `json:"server_id"`
	ToolName    string          `json:"tool_name"`
	StatusCode  int             `json:"status_code"`
	ContentType string          `json:"content_type"`
	Truncated   bool            `json:"truncated"`
	Result      json.RawMessage `json:"result,omitempty"`
	RawText     string          `json:"raw_text,omitempty"`
}

// AgentExternalMCPService 管理外部 MCP 注册表、凭据加密、可见性鉴权与 SSRF 防护出站网关。
type AgentExternalMCPService struct {
	transports sync.Map
	repo       store.AgentExternalMCPRepository
	plugins    *AgentPluginSettingsService
	cipher     *store.SecretCipher
	filePath   string
	nowFn      func() time.Time

	mu      sync.RWMutex
	records map[string]store.AgentExternalMCPServerRecord
}

// NewAgentExternalMCPService 创建受管外部 MCP 服务器注册与网关服务实例。
func NewAgentExternalMCPService(repo store.AgentExternalMCPRepository, plugins *AgentPluginSettingsService, cipher *store.SecretCipher, standaloneFile string) *AgentExternalMCPService {
	svc := &AgentExternalMCPService{
		repo:     repo,
		plugins:  plugins,
		cipher:   cipher,
		filePath: strings.TrimSpace(standaloneFile),
		nowFn:    func() time.Time { return time.Now().UTC() },
		records:  make(map[string]store.AgentExternalMCPServerRecord),
	}
	if svc.filePath != "" && svc.activeRepo() == nil {
		svc.loadStandaloneFile()
	}
	return svc
}

func (s *AgentExternalMCPService) activeRepo() store.AgentExternalMCPRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil && rt.Postgres.DB() != nil {
		return store.NewPostgresAgentExternalMCPRepo(rt.Postgres)
	}
	return nil
}

func (s *AgentExternalMCPService) activeCipher() *store.SecretCipher {
	if s != nil && s.cipher != nil {
		return s.cipher
	}
	return haAgentCipher(GetHARuntime())
}

// standaloneExternalMCPRecord 仅用于本地 JSON 文件落盘，保留 enc:v2: 密文；
// store.AgentExternalMCPServerRecord.AuthSecretEnc 仍保持 json:"-" 防止误序列化到响应体。
type standaloneExternalMCPRecord struct {
	store.AgentExternalMCPServerRecord
	AuthSecretEnc string `json:"auth_secret_enc,omitempty"`
}

func (s *AgentExternalMCPService) loadStandaloneFile() {
	raw, err := os.ReadFile(s.filePath)
	if err != nil || len(raw) == 0 {
		return
	}
	var loaded map[string]standaloneExternalMCPRecord
	if err := json.Unmarshal(raw, &loaded); err != nil {
		logger.Warn("读取 standalone agent_external_mcp_servers 文件失败，已忽略: " + err.Error())
		return
	}
	if loaded != nil {
		out := make(map[string]store.AgentExternalMCPServerRecord, len(loaded))
		for k, item := range loaded {
			rec := item.AgentExternalMCPServerRecord
			rec.AuthSecretEnc = item.AuthSecretEnc
			out[k] = rec
		}
		s.records = out
	}
}

func (s *AgentExternalMCPService) saveStandaloneLocked() error {
	if s.filePath == "" {
		return nil
	}
	if dir := filepath.Dir(s.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	toSave := make(map[string]standaloneExternalMCPRecord, len(s.records))
	for k, rec := range s.records {
		toSave[k] = standaloneExternalMCPRecord{
			AgentExternalMCPServerRecord: rec,
			AuthSecretEnc:                rec.AuthSecretEnc,
		}
	}
	raw, err := json.MarshalIndent(toSave, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.filePath)
}

func decodeExternalMCPAccessPolicy(raw json.RawMessage) (users []string, roles []string, requiredWritePerm string) {
	items := unmarshalStringListJSON(raw)
	users = make([]string, 0, len(items))
	roles = make([]string, 0)
	requiredWritePerm = DefaultExternalMCPRequiredWritePerm
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		switch {
		case strings.HasPrefix(trimmed, externalMCPRoleEntryPrefix):
			if rc := strings.TrimSpace(strings.TrimPrefix(trimmed, externalMCPRoleEntryPrefix)); rc != "" {
				roles = append(roles, rc)
			}
		case strings.HasPrefix(trimmed, externalMCPWritePermEntryPrefix):
			if wp := strings.TrimSpace(strings.TrimPrefix(trimmed, externalMCPWritePermEntryPrefix)); wp != "" {
				requiredWritePerm = wp
			}
		case trimmed != "":
			users = append(users, trimmed)
		}
	}
	return users, roles, requiredWritePerm
}

func encodeExternalMCPAccessPolicy(users, roles []string, requiredWritePerm string) json.RawMessage {
	combined := make([]string, 0, len(users)+len(roles)+1)
	combined = append(combined, users...)
	for _, r := range roles {
		if rc := strings.TrimSpace(r); rc != "" {
			combined = append(combined, externalMCPRoleEntryPrefix+rc)
		}
	}
	wp := strings.TrimSpace(requiredWritePerm)
	if wp != "" && wp != DefaultExternalMCPRequiredWritePerm {
		combined = append(combined, externalMCPWritePermEntryPrefix+wp)
	}
	return marshalStringListJSON(combined)
}

func normalizeExternalMCPWritePerm(raw string) (string, error) {
	wp := strings.TrimSpace(raw)
	if wp == "" {
		return DefaultExternalMCPRequiredWritePerm, nil
	}
	if len(wp) > 96 || strings.ContainsAny(wp, " \t\r\n\x00:") {
		return "", fmt.Errorf("%w: required_write_permission 格式非法", ErrExternalMCPValidation)
	}
	return wp, nil
}

func externalMCPViewFromRecord(rec store.AgentExternalMCPServerRecord) ExternalMCPServerView {
	visUsers, visRoles, reqWritePerm := decodeExternalMCPAccessPolicy(rec.VisibleUsersJSON)
	v := ExternalMCPServerView{
		ID: rec.ID, Name: rec.Name, Namespace: rec.Namespace,
		Transport: rec.Transport, EndpointURL: rec.EndpointURL, CommandTemplateID: rec.CommandTemplateID,
		HasSecret: strings.TrimSpace(rec.AuthSecretEnc) != "", AuthHeaderName: rec.AuthHeaderName,
		VisibleUsers: visUsers, VisibleRoles: visRoles,
		VisibleClusters:         unmarshalStringListJSON(rec.VisibleClustersJSON),
		RequiredWritePermission: reqWritePerm,
		DirectToolsMode:         rec.DirectToolsMode, DirectTools: unmarshalStringListJSON(rec.DirectToolsJSON),
		ApprovedReadonlyTools: unmarshalStringListJSON(rec.ApprovedReadonlyToolsJSON),
		CatalogSchemaSHA256:   strings.TrimSpace(rec.CatalogSchemaSHA256), IdleTimeoutSec: rec.IdleTimeoutSec,
		Enabled: rec.Enabled, HealthStatus: rec.HealthStatus,
		HealthError: truncateRunes(SanitizeAuditText(rec.HealthError), maxExternalMCPHealthErrRunes),
		Revision:    rec.Revision, UpdatedBy: rec.UpdatedBy,
	}
	if !rec.CreatedAt.IsZero() {
		v.CreatedAt = rec.CreatedAt.UTC().Format(time.RFC3339)
	}
	if !rec.UpdatedAt.IsZero() {
		v.UpdatedAt = rec.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return v
}

func (s *AgentExternalMCPService) encryptAuthSecret(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	cipher := s.activeCipher()
	if cipher == nil {
		return "", fmt.Errorf("%w: 未配置 KUBEA_SECRET_KEY，无法加密外部 MCP 凭据", ErrExternalMCPValidation)
	}
	enc, err := cipher.Encrypt(plain)
	if err != nil {
		return "", fmt.Errorf("加密外部 MCP 凭据失败: %w", err)
	}
	return enc, nil
}

func (s *AgentExternalMCPService) decryptAuthSecret(enc string) (string, error) {
	if strings.TrimSpace(enc) == "" {
		return "", nil
	}
	cipher := s.activeCipher()
	if cipher == nil {
		return "", errors.New("未配置 KUBEA_SECRET_KEY，无法解密外部 MCP 凭据")
	}
	return cipher.Decrypt(enc)
}

func appendExternalMCPAudit(actor, clientIP, method, action, serverID, serverName string) {
	if PlatformAudit == nil {
		return
	}
	path := "/api/agent/external-mcp-servers"
	if method == http.MethodPut && strings.TrimSpace(serverID) != "" {
		path += "/" + strings.TrimSpace(serverID)
	}
	PlatformAudit.Append(PlatformAuditEntry{
		Actor: strings.TrimSpace(actor), ClientIP: strings.TrimSpace(clientIP),
		Method: method, Path: path, Action: action, Kind: "AgentExternalMCPServer",
		Name: strings.TrimSpace(serverName) + " (" + strings.TrimSpace(serverID) + ")", Status: http.StatusOK,
	})
}

func (s *AgentExternalMCPService) loadAllRecords(ctx context.Context) ([]store.AgentExternalMCPServerRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.ListExternalMCPServers(ctx)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]store.AgentExternalMCPServerRecord, 0, len(s.records))
	for _, rec := range s.records {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *AgentExternalMCPService) getRecord(ctx context.Context, id string) (*store.AgentExternalMCPServerRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.GetExternalMCPServer(ctx, id)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.records[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := rec
	return &cp, nil
}

func mapExternalMCPRepoErr(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return ErrExternalMCPNotFound
	case errors.Is(err, store.ErrConflict):
		return ErrExternalMCPConflict
	case errors.Is(err, store.ErrValidation):
		return fmt.Errorf("%w: %v", ErrExternalMCPValidation, err)
	default:
		return err
	}
}

// ListServers 返回全部受管外部 MCP 服务器脱敏视图。
func (s *AgentExternalMCPService) ListServers(ctx context.Context) ([]ExternalMCPServerView, error) {
	if s == nil {
		return []ExternalMCPServerView{}, errors.New("外部 MCP 服务未初始化")
	}
	rows, err := s.loadAllRecords(ctx)
	if err != nil {
		return []ExternalMCPServerView{}, err
	}
	out := make([]ExternalMCPServerView, 0, len(rows))
	for _, rec := range rows {
		out = append(out, externalMCPViewFromRecord(rec))
	}
	return out, nil
}

// CreateServer 创建受管外部 MCP 服务器，强制校验 stdio 白名单、URL 安全策略与 enc:v2: 凭据加密。
func (s *AgentExternalMCPService) CreateServer(ctx context.Context, req ExternalMCPCreateRequest, actor, clientIP string) (*ExternalMCPServerView, error) {
	if s == nil {
		return nil, errors.New("外部 MCP 服务未初始化")
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = generateExternalMCPID()
	} else if !externalMCPIDPattern.MatchString(id) {
		return nil, fmt.Errorf("%w: id 格式非法", ErrExternalMCPValidation)
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 128 {
		return nil, fmt.Errorf("%w: name 长度须在 1..128 之间", ErrExternalMCPValidation)
	}
	ns := strings.TrimSpace(req.Namespace)
	if len(ns) > 64 {
		return nil, fmt.Errorf("%w: namespace 长度不能超过 64", ErrExternalMCPValidation)
	}
	transport, endpointURL, cmdTpl, err := validateExternalMCPTransport(req.Transport, req.EndpointURL, req.CommandTemplateID)
	if err != nil {
		return nil, err
	}
	authHeader, err := validateExternalMCPAuthHeaderName(req.AuthHeaderName)
	if err != nil {
		return nil, err
	}
	directMode, err := validateExternalMCPDirectToolsMode(req.DirectToolsMode)
	if err != nil {
		return nil, err
	}
	schemaSHA, err := normalizeExternalMCPSHA256(req.CatalogSchemaSHA256)
	if err != nil {
		return nil, err
	}
	idleSec, err := normalizeExternalMCPIdleTimeout(req.IdleTimeoutSec)
	if err != nil {
		return nil, err
	}
	authEnc, err := s.encryptAuthSecret(req.AuthSecret)
	if err != nil {
		return nil, err
	}
	now := s.nowFn()
	rec := store.AgentExternalMCPServerRecord{
		ID: id, Name: name, Namespace: ns, Transport: transport, EndpointURL: endpointURL, CommandTemplateID: cmdTpl,
		AuthSecretEnc: authEnc, AuthHeaderName: authHeader, DirectToolsMode: directMode,
		CatalogSchemaSHA256: schemaSHA, IdleTimeoutSec: idleSec, Enabled: req.Enabled != nil && *req.Enabled,
		HealthStatus: "unknown", Revision: 1, UpdatedBy: strings.TrimSpace(actor), CreatedAt: now, UpdatedAt: now,
	}
	visUsers, uerr := normalizeExternalMCPStringList(req.VisibleUsers, "visible_users")
	if uerr != nil {
		return nil, uerr
	}
	for _, u := range visUsers {
		if strings.HasPrefix(u, externalMCPRoleEntryPrefix) || strings.HasPrefix(u, externalMCPWritePermEntryPrefix) {
			return nil, fmt.Errorf("%w: visible_users 不允许使用保留前缀", ErrExternalMCPValidation)
		}
	}
	visRoles, rerr := normalizeExternalMCPStringList(req.VisibleRoles, "visible_roles")
	if rerr != nil {
		return nil, rerr
	}
	reqWritePerm, werr := normalizeExternalMCPWritePerm(req.RequiredWritePermission)
	if werr != nil {
		return nil, werr
	}
	rec.VisibleUsersJSON = encodeExternalMCPAccessPolicy(visUsers, visRoles, reqWritePerm)
	for _, item := range []struct {
		dst   *json.RawMessage
		src   []string
		field string
	}{
		{&rec.VisibleClustersJSON, req.VisibleClusters, "visible_clusters"},
		{&rec.DirectToolsJSON, req.DirectTools, "direct_tools"},
		{&rec.ApprovedReadonlyToolsJSON, req.ApprovedReadonlyTools, "approved_readonly_tools"},
	} {
		norm, nerr := normalizeExternalMCPStringList(item.src, item.field)
		if nerr != nil {
			return nil, nerr
		}
		*item.dst = marshalStringListJSON(norm)
	}

	var saved *store.AgentExternalMCPServerRecord
	if repo := s.activeRepo(); repo != nil {
		saved, err = repo.CreateExternalMCPServer(ctx, rec)
		if err != nil {
			return nil, mapExternalMCPRepoErr(err)
		}
	} else {
		s.mu.Lock()
		for _, existing := range s.records {
			if existing.ID == rec.ID || existing.Name == rec.Name {
				s.mu.Unlock()
				return nil, ErrExternalMCPConflict
			}
		}
		old := s.records[rec.ID]
		s.records[rec.ID] = rec
		if serr := s.saveStandaloneLocked(); serr != nil {
			if old.ID == "" {
				delete(s.records, rec.ID)
			} else {
				s.records[rec.ID] = old
			}
			s.mu.Unlock()
			return nil, serr
		}
		cp := rec
		saved = &cp
		s.mu.Unlock()
	}

	appendExternalMCPAudit(actor, clientIP, http.MethodPost, "external_mcp.create", saved.ID, saved.Name)
	view := externalMCPViewFromRecord(*saved)
	return &view, nil
}

// UpdateServer 使用 expected_revision 乐观锁更新外部 MCP 服务器；
// 当 catalog_schema_sha256 变更时自动清空 approved_readonly_tools，强制管理员重新核准。
func (s *AgentExternalMCPService) UpdateServer(ctx context.Context, id string, req ExternalMCPUpdateRequest, actor, clientIP string) (*ExternalMCPServerView, error) {
	if s == nil {
		return nil, errors.New("外部 MCP 服务未初始化")
	}
	sid := strings.TrimSpace(id)
	if sid == "" {
		return nil, fmt.Errorf("%w: id 不能为空", ErrExternalMCPValidation)
	}
	if req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
		return nil, fmt.Errorf("%w: expected_revision 必须 >= 1", ErrExternalMCPValidation)
	}
	cur, err := s.getRecord(ctx, sid)
	if err != nil {
		return nil, mapExternalMCPRepoErr(err)
	}
	if cur.Revision != *req.ExpectedRevision {
		return nil, ErrExternalMCPConflict
	}

	next := *cur
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" || len(n) > 128 {
			return nil, fmt.Errorf("%w: name 长度须在 1..128 之间", ErrExternalMCPValidation)
		}
		next.Name = n
	}
	if req.Namespace != nil {
		ns := strings.TrimSpace(*req.Namespace)
		if len(ns) > 64 {
			return nil, fmt.Errorf("%w: namespace 长度不能超过 64", ErrExternalMCPValidation)
		}
		next.Namespace = ns
	}
	tIn, epIn, tplIn := next.Transport, next.EndpointURL, next.CommandTemplateID
	if req.Transport != nil {
		tIn = *req.Transport
	}
	if req.EndpointURL != nil {
		epIn = *req.EndpointURL
	}
	if req.CommandTemplateID != nil {
		tplIn = *req.CommandTemplateID
	}
	if next.Transport, next.EndpointURL, next.CommandTemplateID, err = validateExternalMCPTransport(tIn, epIn, tplIn); err != nil {
		return nil, err
	}
	if req.ClearSecret || (req.AuthSecret != nil && *req.AuthSecret == "") {
		next.AuthSecretEnc = ""
	} else if req.AuthSecret != nil {
		if next.AuthSecretEnc, err = s.encryptAuthSecret(*req.AuthSecret); err != nil {
			return nil, err
		}
	}
	if req.AuthHeaderName != nil {
		if next.AuthHeaderName, err = validateExternalMCPAuthHeaderName(*req.AuthHeaderName); err != nil {
			return nil, err
		}
	}
	if req.DirectToolsMode != nil {
		if next.DirectToolsMode, err = validateExternalMCPDirectToolsMode(*req.DirectToolsMode); err != nil {
			return nil, err
		}
	}
	curUsers, curRoles, curWritePerm := decodeExternalMCPAccessPolicy(next.VisibleUsersJSON)
	if req.VisibleUsers != nil {
		normUsers, uerr := normalizeExternalMCPStringList(*req.VisibleUsers, "visible_users")
		if uerr != nil {
			return nil, uerr
		}
		for _, u := range normUsers {
			if strings.HasPrefix(u, externalMCPRoleEntryPrefix) || strings.HasPrefix(u, externalMCPWritePermEntryPrefix) {
				return nil, fmt.Errorf("%w: visible_users 不允许使用保留前缀", ErrExternalMCPValidation)
			}
		}
		curUsers = normUsers
	}
	if req.VisibleRoles != nil {
		normRoles, rerr := normalizeExternalMCPStringList(*req.VisibleRoles, "visible_roles")
		if rerr != nil {
			return nil, rerr
		}
		curRoles = normRoles
	}
	if req.RequiredWritePermission != nil {
		wp, werr := normalizeExternalMCPWritePerm(*req.RequiredWritePermission)
		if werr != nil {
			return nil, werr
		}
		curWritePerm = wp
	}
	if req.VisibleUsers != nil || req.VisibleRoles != nil || req.RequiredWritePermission != nil {
		next.VisibleUsersJSON = encodeExternalMCPAccessPolicy(curUsers, curRoles, curWritePerm)
	}
	if err = applyOptionalStringList(&next.VisibleClustersJSON, req.VisibleClusters, "visible_clusters"); err != nil {
		return nil, err
	}
	if err = applyOptionalStringList(&next.DirectToolsJSON, req.DirectTools, "direct_tools"); err != nil {
		return nil, err
	}
	if err = applyOptionalStringList(&next.ApprovedReadonlyToolsJSON, req.ApprovedReadonlyTools, "approved_readonly_tools"); err != nil {
		return nil, err
	}
	if req.CatalogSchemaSHA256 != nil {
		newSHA, serr := normalizeExternalMCPSHA256(*req.CatalogSchemaSHA256)
		if serr != nil {
			return nil, serr
		}
		if newSHA != strings.TrimSpace(cur.CatalogSchemaSHA256) {
			// Schema 变更：自动清空已核准的只读工具列表，强制管理员重新核准。
			next.ApprovedReadonlyToolsJSON = json.RawMessage("[]")
		}
		next.CatalogSchemaSHA256 = newSHA
	}
	if cur.EndpointURL != next.EndpointURL || cur.Transport != next.Transport || cur.CommandTemplateID != next.CommandTemplateID {
		next.ApprovedReadonlyToolsJSON = json.RawMessage("[]")
		next.CatalogSchemaSHA256 = ""
	}
	if req.IdleTimeoutSec != nil {
		if next.IdleTimeoutSec, err = normalizeExternalMCPIdleTimeout(*req.IdleTimeoutSec); err != nil {
			return nil, err
		}
	}
	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}
	if req.HealthStatus != nil {
		hs := strings.ToLower(strings.TrimSpace(*req.HealthStatus))
		if hs == "" {
			hs = "unknown"
		}
		if len(hs) > 32 {
			return nil, fmt.Errorf("%w: health_status 过长", ErrExternalMCPValidation)
		}
		next.HealthStatus = hs
	}
	if req.HealthError != nil {
		next.HealthError = truncateRunes(SanitizeAuditText(*req.HealthError), maxExternalMCPHealthErrRunes)
	}
	next.UpdatedBy = strings.TrimSpace(actor)
	next.UpdatedAt = s.nowFn()

	var saved *store.AgentExternalMCPServerRecord
	if repo := s.activeRepo(); repo != nil {
		saved, err = repo.UpdateExternalMCPServerCAS(ctx, next, *req.ExpectedRevision)
		if err != nil {
			return nil, mapExternalMCPRepoErr(err)
		}
	} else {
		s.mu.Lock()
		existing, ok := s.records[sid]
		if !ok {
			s.mu.Unlock()
			return nil, ErrExternalMCPNotFound
		}
		if existing.Revision != *req.ExpectedRevision {
			s.mu.Unlock()
			return nil, ErrExternalMCPConflict
		}
		for _, other := range s.records {
			if other.ID != sid && other.Name == next.Name {
				s.mu.Unlock()
				return nil, ErrExternalMCPConflict
			}
		}
		next.Revision = existing.Revision + 1
		s.records[sid] = next
		if serr := s.saveStandaloneLocked(); serr != nil {
			s.records[sid] = existing
			s.mu.Unlock()
			return nil, serr
		}
		cp := next
		saved = &cp
		s.mu.Unlock()
	}

	action := "external_mcp.update"
	if cur.Enabled && !saved.Enabled {
		action = "external_mcp.disable"
	}
	appendExternalMCPAudit(actor, clientIP, http.MethodPut, action, saved.ID, saved.Name)
	view := externalMCPViewFromRecord(*saved)
	return &view, nil
}

func (s *AgentExternalMCPService) isPluginEnabled(ctx context.Context, pluginID string) bool {
	if s == nil || s.plugins == nil {
		return false
	}
	list, err := s.plugins.ListPlugins(ctx)
	if err != nil || list == nil {
		return false
	}
	for _, pv := range list.Plugins {
		if pv.PluginID == pluginID {
			return pv.Enabled
		}
	}
	return false
}

func matchesExternalMCPVisibilityForPrincipal(rec store.AgentExternalMCPServerRecord, userID, cluster string, principal *store.Principal) bool {
	u := strings.TrimSpace(userID)
	c := NormalizeClusterForRBAC(cluster)
	if u == "" || c == "" {
		return false
	}
	if !stringListAllows(unmarshalStringListJSON(rec.VisibleClustersJSON), c) {
		return false
	}
	visUsers, visRoles, _ := decodeExternalMCPAccessPolicy(rec.VisibleUsersJSON)
	if stringListAllows(visUsers, u) {
		return true
	}
	if len(visRoles) == 0 || principal == nil {
		return false
	}
	if stringListAllows(visRoles, "*") {
		return true
	}
	if (principal.IsSuperAdmin || principal.Breakglass) && stringListAllows(visRoles, "super-admin") {
		return true
	}
	for _, r := range principal.Roles {
		if rc := strings.TrimSpace(r.RoleCode); rc != "" && stringListAllows(visRoles, rc) {
			return true
		}
	}
	return false
}

func matchesExternalMCPVisibility(rec store.AgentExternalMCPServerRecord, userID, cluster string) bool {
	return matchesExternalMCPVisibilityForPrincipal(rec, userID, cluster, nil)
}

func stringListAllows(allowlist []string, value string) bool {
	for _, item := range allowlist {
		if t := strings.TrimSpace(item); t == "*" || t == value {
			return true
		}
	}
	return false
}

// GetCatalogForScope 返回对指定 (user_id, cluster) 可见且启用的外部 MCP 服务器目录（不含任何密钥）。
func (s *AgentExternalMCPService) GetCatalogForScope(ctx context.Context, userID, cluster string) (*ExternalMCPCatalogResponse, error) {
	return s.getCatalog(ctx, userID, cluster, nil)
}

func resolveExternalMCPScopeIdentity(scope *AgentExecutionScope, principal *store.Principal) (string, string) {
	uid := strings.TrimSpace(scope.UserID)
	if principal != nil && strings.TrimSpace(principal.User.ID) != "" {
		uid = strings.TrimSpace(principal.User.ID)
	}
	cl := strings.TrimSpace(scope.TargetCluster)
	if cl == "" && len(scope.AllowedClusters) == 1 && scope.AllowedClusters[0] != "*" {
		cl = strings.TrimSpace(scope.AllowedClusters[0])
	}
	if cl == "" {
		cl = NormalizeClusterForRBAC("")
	}
	return uid, cl
}

// GetCatalogForPrincipal 基于已验签作用域与实时 Principal（含 VisibleRoles）返回可见外部 MCP 目录。
func (s *AgentExternalMCPService) GetCatalogForPrincipal(ctx context.Context, scope *AgentExecutionScope, principal *store.Principal) (*ExternalMCPCatalogResponse, error) {
	if scope == nil {
		return nil, fmt.Errorf("%w: 缺少已签名的执行作用域", ErrExternalMCPForbidden)
	}
	uid, cl := resolveExternalMCPScopeIdentity(scope, principal)
	return s.getCatalog(ctx, uid, cl, principal)
}

func (s *AgentExternalMCPService) getCatalog(ctx context.Context, userID, cluster string, principal *store.Principal) (*ExternalMCPCatalogResponse, error) {
	if s == nil {
		return nil, errors.New("外部 MCP 服务未初始化")
	}
	if !s.isPluginEnabled(ctx, AgentPluginIDExternalMCP) {
		return &ExternalMCPCatalogResponse{PluginEnabled: false, Servers: []ExternalMCPCatalogEntry{}}, nil
	}
	rows, err := s.loadAllRecords(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ExternalMCPCatalogEntry, 0)
	for _, rec := range rows {
		if !rec.Enabled || !matchesExternalMCPVisibilityForPrincipal(rec, userID, cluster, principal) {
			continue
		}
		if rec.Transport == ExternalMCPTransportStdio {
			continue
		}
		_, _, reqWritePerm := decodeExternalMCPAccessPolicy(rec.VisibleUsersJSON)
		out = append(out, ExternalMCPCatalogEntry{
			ID: rec.ID, Name: rec.Name, Namespace: rec.Namespace, Transport: rec.Transport,
			CommandTemplateID: rec.CommandTemplateID, HasSecret: strings.TrimSpace(rec.AuthSecretEnc) != "",
			DirectToolsMode: rec.DirectToolsMode, DirectTools: unmarshalStringListJSON(rec.DirectToolsJSON),
			ApprovedReadonlyTools:   unmarshalStringListJSON(rec.ApprovedReadonlyToolsJSON),
			RequiredWritePermission: reqWritePerm,
			CatalogSchemaSHA256:     strings.TrimSpace(rec.CatalogSchemaSHA256),
			IdleTimeoutSec:          rec.IdleTimeoutSec, HealthStatus: rec.HealthStatus, Revision: rec.Revision,
		})
	}
	s.discoverExternalTools(ctx, out, rows)
	return &ExternalMCPCatalogResponse{PluginEnabled: true, Servers: out}, nil
}

// Invoke 通过拨号期 SSRF 防护与逐跳同源重定向校验的 HTTP 客户端调用受管外部 MCP 服务器只读工具。
// 保证零 KubeZhiwei 内部请求头泄漏给外部目标。
func (s *AgentExternalMCPService) Invoke(ctx context.Context, req ExternalMCPInvokeRequest) (*ExternalMCPInvokeResponse, error) {
	return s.InvokeForScope(ctx, nil, nil, req)
}

// InvokeForScope 基于已验签的 X-Kubea-MCP-Scope 与实时 IAM Principal 校验可见性、只读核准与写权限后调用外部 MCP 工具。
func (s *AgentExternalMCPService) InvokeForScope(ctx context.Context, scope *AgentExecutionScope, principal *store.Principal, req ExternalMCPInvokeRequest) (*ExternalMCPInvokeResponse, error) {
	if s == nil {
		return nil, errors.New("外部 MCP 服务未初始化")
	}
	if !s.isPluginEnabled(ctx, AgentPluginIDExternalMCP) {
		return nil, fmt.Errorf("%w: external-mcp 插件未启用", ErrExternalMCPForbidden)
	}
	serverID := strings.TrimSpace(req.ServerID)
	toolName := strings.TrimSpace(req.ToolName)
	if serverID == "" || toolName == "" {
		return nil, fmt.Errorf("%w: server_id 和 tool_name 不能为空", ErrExternalMCPValidation)
	}
	effUserID := strings.TrimSpace(req.UserID)
	effCluster := strings.TrimSpace(req.Cluster)
	if scope != nil {
		effUserID, effCluster = resolveExternalMCPScopeIdentity(scope, principal)
		req.UserID, req.Cluster = effUserID, effCluster
	}
	rec, err := s.getRecord(ctx, serverID)
	if err != nil {
		return nil, mapExternalMCPRepoErr(err)
	}
	if !rec.Enabled {
		return nil, fmt.Errorf("%w: 外部 MCP 服务器已禁用", ErrExternalMCPForbidden)
	}
	if !matchesExternalMCPVisibilityForPrincipal(*rec, effUserID, effCluster, principal) {
		return nil, fmt.Errorf("%w: 当前用户或集群无权访问该外部 MCP 服务器", ErrExternalMCPForbidden)
	}
	if req.Revision != rec.Revision || req.ObservedCatalogSchemaSHA256 == "" {
		return nil, fmt.Errorf("%w: 缺少有效目录快照，请重新发现工具", ErrExternalMCPForbidden)
	}
	isApprovedReadonly := req.ObservedCatalogSchemaSHA256 == rec.CatalogSchemaSHA256 &&
		stringSliceContainsExact(unmarshalStringListJSON(rec.ApprovedReadonlyToolsJSON), toolName)
	if !isApprovedReadonly {
		if scope != nil {
			if scope.ReadOnlyCeiling || isUnattendedExecutionScope(scope) {
				return nil, fmt.Errorf("%w: 只读上限或无人值守模式禁止调用未核准只读的外部 MCP 工具 %s", ErrExternalMCPForbidden, toolName)
			}
			_, _, reqWritePerm := decodeExternalMCPAccessPolicy(rec.VisibleUsersJSON)
			allowedWrite := false
			if principal != nil {
				allowedWrite = principal.IsSuperAdmin || principal.Breakglass ||
					principal.HasPlatformPerm(reqWritePerm) ||
					PrincipalHasClusterPerm(principal, effCluster, reqWritePerm)
			} else {
				allowedWrite = scope.IsSuperAdmin
			}
			if !allowedWrite {
				return nil, fmt.Errorf("%w: 调用未核准/写态外部 MCP 工具 %s 需要 %s 权限", ErrExternalMCPForbidden, toolName, reqWritePerm)
			}
		}
		if err := s.verifyExternalMCPInvokeApproval(ctx, scope, rec, effUserID, req); err != nil {
			return nil, err
		}
	}
	return s.callExternalTool(ctx, *rec, req)
}

func stringSliceContainsExact(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
