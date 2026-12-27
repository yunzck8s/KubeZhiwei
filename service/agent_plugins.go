package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

const (
	// AgentPluginIDToolSearch 工具按需检索插件 ID（与 SidecarSettings.EnableToolSearch 保持单一事实源）。
	AgentPluginIDToolSearch = "tool-search"
	// AgentPluginIDOutputCompressor L0 工具输出压缩插件 ID。
	AgentPluginIDOutputCompressor = "output-compressor"
	// AgentPluginIDContextManager L1/L2 上下文管理插件 ID。
	AgentPluginIDContextManager = "context-manager"
	// AgentPluginIDTelemetryOTel OTel 链路遥测插件 ID。
	AgentPluginIDTelemetryOTel = "telemetry-otel"
	// AgentPluginIDCommands P1 斜杠命令插件 ID。
	AgentPluginIDCommands = "commands"
	// AgentPluginIDBashASTGuard Bash AST 安全守卫插件 ID（锁定启用）。
	AgentPluginIDBashASTGuard = "bash-ast-guard"

	// AgentPluginSidecarProtocol Sidecar 插件运行时协议标识。
	AgentPluginSidecarProtocol = "pi-extension-v1"
	// AgentPluginSidecarMinVersion 支持 P1 插件治理的最低 Sidecar 版本。
	AgentPluginSidecarMinVersion = "1.0.0"

	maxPluginConfigBytes = 16 * 1024
)

var (
	// ErrPluginNotFound 表示请求了未登记的内置插件 ID（HTTP 404）。
	ErrPluginNotFound = errors.New("插件不存在")
	// ErrPluginRevisionConflict 表示插件设置乐观锁版本冲突（HTTP 409）。
	ErrPluginRevisionConflict = errors.New("插件配置版本已过期，请刷新后重试")
	// ErrPluginValidation 表示插件配置参数无效或包含禁止存储的敏感字段（HTTP 400）。
	ErrPluginValidation = errors.New("插件配置参数无效")
	// ErrPluginLocked 表示安全关键插件禁止禁用（HTTP 409）。
	ErrPluginLocked = errors.New("该核心安全插件不允许关闭")
)

// AgentPluginMeta 描述知微台内置插件目录的静态元数据。
type AgentPluginMeta struct {
	PluginID          string   `json:"plugin_id"`
	DisplayName       string   `json:"display_name"`
	Description       string   `json:"description"`
	Category          string   `json:"category"`
	DefaultEnabled    bool     `json:"default_enabled"`
	LockedEnabled     bool     `json:"locked_enabled,omitempty"`
	UserVisible       bool     `json:"user_visible"`
	SlashCommands     []string `json:"slash_commands"`
	SidecarMinVersion string   `json:"sidecar_min_version"`
	AllowedConfigKeys []string `json:"allowed_config_keys,omitempty"`
}

// AgentPluginView 是 GET /api/agent/plugins 返回的插件视图（元数据 + 生效态 + 脱敏配置）。
type AgentPluginView struct {
	AgentPluginMeta
	Enabled   bool           `json:"enabled"`
	Config    map[string]any `json:"config"`
	Revision  int64          `json:"revision"`
	UpdatedBy string         `json:"updated_by,omitempty"`
	UpdatedAt string         `json:"updated_at,omitempty"`
}

// AgentPluginSnapshotEntry 是随 /chat 下发给 Sidecar 的只读插件快照条目。
type AgentPluginSnapshotEntry struct {
	Enabled  bool           `json:"enabled"`
	Config   map[string]any `json:"config,omitempty"`
	Revision int64          `json:"revision"`
}

// AgentPluginUpdateRequest 描述 PUT /api/agent/plugins/:id 的请求体。
type AgentPluginUpdateRequest struct {
	Enabled          *bool          `json:"enabled"`
	Config           map[string]any `json:"config,omitempty"`
	ExpectedRevision *int64         `json:"expected_revision"`
}

// AgentPluginSidecarCompat 描述当前控制面与 Sidecar 插件协议的兼容性元数据。
type AgentPluginSidecarCompat struct {
	MinVersion string `json:"min_version"`
	Protocol   string `json:"protocol"`
}

// AgentPluginListResponse 是 GET /api/agent/plugins 的响应数据。
type AgentPluginListResponse struct {
	Plugins       []AgentPluginView        `json:"plugins"`
	SidecarCompat AgentPluginSidecarCompat `json:"sidecar_compat"`
}

// AgentSlashCommandInfo 描述会话能力接口返回的授权斜杠命令。
type AgentSlashCommandInfo struct {
	Name        string `json:"name"`
	Usage       string `json:"usage"`
	Description string `json:"description"`
	Available   bool   `json:"available"`
}

// AgentVisiblePluginInfo 描述会话能力接口返回的用户可见插件摘要。
type AgentVisiblePluginInfo struct {
	PluginID      string   `json:"plugin_id"`
	DisplayName   string   `json:"display_name"`
	Category      string   `json:"category"`
	Description   string   `json:"description"`
	Enabled       bool     `json:"enabled"`
	SlashCommands []string `json:"slash_commands"`
}

// AgentSessionCapabilitiesResponse 是 GET /api/agent/sessions/:id/capabilities 的响应数据。
type AgentSessionCapabilitiesResponse struct {
	SessionID              string                   `json:"session_id"`
	SlashCommands          []AgentSlashCommandInfo  `json:"slash_commands"`
	Plugins                []AgentVisiblePluginInfo `json:"plugins"`
	EffectiveRoleSummary   string                   `json:"effective_role_summary,omitempty"`
	AllowedPermissionModes []string                 `json:"allowed_permission_modes"`
	AllowPlatformShell     bool                     `json:"allow_platform_shell"`
	HasWriteTools          bool                     `json:"has_write_tools"`
	AllowedMCPTools        []string                 `json:"allowed_mcp_tools"`
	AuthorizedNamespaces   []string                 `json:"authorized_namespaces"`
	AllNamespaces          bool                     `json:"all_namespaces"`
	HostExecPolicy         string                   `json:"host_exec_policy"`
	HostExecTier0Policy    string                   `json:"host_exec_tier0_policy"`
}

// AgentSessionCommandRequest 是 POST /api/agent/sessions/:id/commands 的请求体。
type AgentSessionCommandRequest struct {
	Command   string `json:"command"`
	Args      string `json:"args,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

// AgentSessionCommandResponse 是 POST /api/agent/sessions/:id/commands 的响应数据。
type AgentSessionCommandResponse struct {
	SessionID string `json:"session_id"`
	Command   string `json:"command"`
	RequestID string `json:"request_id,omitempty"`
	HandledBy string `json:"handled_by"`
	Summary   string `json:"summary"`
	Data      any    `json:"data"`
}

// BuiltinAgentPluginCatalog 返回按稳定顺序排列的 P1 内置插件目录元数据。
func BuiltinAgentPluginCatalog() []AgentPluginMeta {
	p1 := []AgentPluginMeta{
		{
			PluginID:          AgentPluginIDToolSearch,
			DisplayName:       "工具按需检索 (ToolSearch)",
			Description:       "首轮仅加载核心工具集，按需检索并解锁延迟工具以降低上下文 Token 消耗（与 sidecar enable_tool_search 共享单一事实源）。",
			Category:          "context",
			DefaultEnabled:    true,
			UserVisible:       true,
			SlashCommands:     []string{"/tools"},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
			AllowedConfigKeys: []string{"max_search_results", "core_tool_limit"},
		},
		{
			PluginID:          AgentPluginIDOutputCompressor,
			DisplayName:       "工具输出压缩 (L0)",
			Description:       "对超长工具输出执行 ANSI 剥离、重复行折叠与 16 KiB 预算裁剪，原文安全归档至受管存储。",
			Category:          "context",
			DefaultEnabled:    true,
			UserVisible:       true,
			SlashCommands:     []string{},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
			AllowedConfigKeys: []string{"max_inline_bytes", "fold_repeats"},
		},
		{
			PluginID:          AgentPluginIDContextManager,
			DisplayName:       "上下文分层裁剪与压缩 (L1/L2)",
			Description:       "支持缓存感知裁剪与多级确定性压缩兜底，防止长对话上下文膨胀。",
			Category:          "context",
			DefaultEnabled:    true,
			UserVisible:       true,
			SlashCommands:     []string{"/context", "/compact"},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
			AllowedConfigKeys: []string{"prune_threshold_ratio", "compact_target_ratio"},
		},
		{
			PluginID:          AgentPluginIDTelemetryOTel,
			DisplayName:       "OpenTelemetry 链路遥测",
			Description:       "配置端点后异步上报白名单脱敏后的耗时与 Token 指标，严禁采集 Prompt、密钥或请求头。",
			Category:          "observability",
			DefaultEnabled:    true,
			UserVisible:       false,
			SlashCommands:     []string{},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
			AllowedConfigKeys: []string{"endpoint", "service_name", "sample_rate", "timeout_ms", "batch_size"},
		},
		{
			PluginID:          AgentPluginIDCommands,
			DisplayName:       "会话斜杠命令",
			Description:       "启用 /context、/cost、/tools、/compact 等受控诊断会话命令。",
			Category:          "commands",
			DefaultEnabled:    true,
			UserVisible:       true,
			SlashCommands:     []string{"/context", "/cost", "/tools", "/compact"},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
		},
		{
			PluginID:          AgentPluginIDBashASTGuard,
			DisplayName:       "Bash AST 安全守卫",
			Description:       "基于 sh-syntax AST 的 shell 命令分类与高危操作硬拦截（核心安全策略锁定启用）。",
			Category:          "security",
			DefaultEnabled:    true,
			LockedEnabled:     true,
			UserVisible:       true,
			SlashCommands:     []string{},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
		},
	}
	// 按稳定顺序追加 P2 和 P4 插件。
	return append(append(p1, p2BuiltinAgentPluginCatalog()...), p4BuiltinAgentPluginCatalog()...)
}

func lookupPluginMeta(pluginID string) (AgentPluginMeta, bool) {
	pid := strings.TrimSpace(pluginID)
	for _, m := range BuiltinAgentPluginCatalog() {
		if m.PluginID == pid {
			return m, true
		}
	}
	return AgentPluginMeta{}, false
}

// isSecretPluginConfigKey 检测禁止落库或回显的敏感配置键名。
func isSecretPluginConfigKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	for _, pat := range []string{"secret", "token", "password", "passwd", "api_key", "apikey", "authorization", "cookie", "header", "credential", "private_key"} {
		if strings.Contains(k, pat) {
			return true
		}
	}
	return false
}

func sanitizePluginConfigForRead(raw json.RawMessage) map[string]any {
	out := make(map[string]any)
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return out
	}
	var parsed map[string]any
	if json.Unmarshal(trimmed, &parsed) != nil || parsed == nil {
		return out
	}
	for k, v := range parsed {
		if isSecretPluginConfigKey(k) {
			continue
		}
		out[k] = redactPluginConfigValue(v)
	}
	return out
}

func redactPluginConfigValue(v any) any {
	switch val := v.(type) {
	case string:
		return SanitizeAuditText(val)
	case map[string]any:
		cp := make(map[string]any, len(val))
		for k, item := range val {
			if isSecretPluginConfigKey(k) {
				continue
			}
			cp[k] = redactPluginConfigValue(item)
		}
		return cp
	case []any:
		cp := make([]any, len(val))
		for i, item := range val {
			cp[i] = redactPluginConfigValue(item)
		}
		return cp
	default:
		return v
	}
}

func validatePluginConfigForWrite(meta AgentPluginMeta, cfg map[string]any) (json.RawMessage, error) {
	if len(cfg) == 0 {
		return json.RawMessage("{}"), nil
	}
	allowed := make(map[string]struct{}, len(meta.AllowedConfigKeys))
	for _, k := range meta.AllowedConfigKeys {
		allowed[k] = struct{}{}
	}
	for k, v := range cfg {
		if isSecretPluginConfigKey(k) {
			return nil, fmt.Errorf("%w: 插件配置不允许保存敏感字段 %q", ErrPluginValidation, k)
		}
		if len(allowed) > 0 {
			if _, ok := allowed[k]; !ok {
				return nil, fmt.Errorf("%w: 插件 %s 不支持配置项 %q", ErrPluginValidation, meta.PluginID, k)
			}
		}
		if err := validateNoNestedSecretKeys(v); err != nil {
			return nil, err
		}
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: 序列化 config 失败: %v", ErrPluginValidation, err)
	}
	if len(raw) > maxPluginConfigBytes {
		return nil, fmt.Errorf("%w: 插件配置大小不能超过 %d 字节", ErrPluginValidation, maxPluginConfigBytes)
	}
	return json.RawMessage(raw), nil
}

func validateNoNestedSecretKeys(v any) error {
	switch val := v.(type) {
	case map[string]any:
		for k, item := range val {
			if isSecretPluginConfigKey(k) {
				return fmt.Errorf("%w: 插件配置不允许包含敏感字段 %q", ErrPluginValidation, k)
			}
			if err := validateNoNestedSecretKeys(item); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range val {
			if err := validateNoNestedSecretKeys(item); err != nil {
				return err
			}
		}
	}
	return nil
}

// AgentPluginSettingsService 管理内置插件的启停状态、乐观并发控制与 tool-search 单一事实源同步。
type AgentPluginSettingsService struct {
	repo     store.AgentPluginSettingsRepository
	sidecar  *AgentSidecarSettingsStore
	filePath string
	nowFn    func() time.Time

	mu      sync.RWMutex
	records map[string]store.AgentPluginSettingRecord
	loadErr error
	syncing bool
}

// NewAgentPluginSettingsService 创建插件设置服务（HA 模式使用 PG repo，否则回落 standalone JSON）。
func NewAgentPluginSettingsService(repo store.AgentPluginSettingsRepository, sidecar *AgentSidecarSettingsStore, standaloneFile string) *AgentPluginSettingsService {
	svc := &AgentPluginSettingsService{
		repo:     repo,
		sidecar:  sidecar,
		filePath: strings.TrimSpace(standaloneFile),
		nowFn:    func() time.Time { return time.Now().UTC() },
		records:  make(map[string]store.AgentPluginSettingRecord),
	}
	if svc.filePath != "" && svc.activeRepo() == nil {
		svc.loadStandaloneFile()
	}
	if sidecar != nil {
		sidecar.setToolSearchSyncHook(func(enable *bool) {
			svc.SyncToolSearchFromSidecar(context.Background(), enable, "sidecar-settings")
		})
	}
	return svc
}

func (s *AgentPluginSettingsService) activeRepo() store.AgentPluginSettingsRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil && rt.Postgres.DB() != nil {
		return store.NewPostgresAgentPluginSettingsRepo(rt.Postgres)
	}
	return nil
}

func (s *AgentPluginSettingsService) loadStandaloneFile() {
	raw, err := os.ReadFile(s.filePath)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var loaded map[string]store.AgentPluginSettingRecord
	if err != nil || json.Unmarshal(raw, &loaded) != nil || loaded == nil {
		s.loadErr = errors.New("无法读取本地插件配置，请修复配置后重新启动")
		return
	}
	s.records = loaded
}

func (s *AgentPluginSettingsService) saveStandaloneLocked() error {
	if s.loadErr != nil {
		return s.loadErr
	}
	if s.filePath == "" {
		return nil
	}
	if dir := filepath.Dir(s.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(s.records, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.filePath)
}

func (s *AgentPluginSettingsService) loadAllRecords(ctx context.Context) (map[string]store.AgentPluginSettingRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		rows, err := repo.ListPluginSettings(ctx)
		if err != nil {
			return nil, err
		}
		out := make(map[string]store.AgentPluginSettingRecord, len(rows))
		for _, r := range rows {
			out[r.PluginID] = r
		}
		return out, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.loadErr != nil {
		return nil, s.loadErr
	}
	out := make(map[string]store.AgentPluginSettingRecord, len(s.records))
	for k, v := range s.records {
		out[k] = v
	}
	return out, nil
}

func (s *AgentPluginSettingsService) effectiveSidecarSettings(override *SidecarSettings) SidecarSettings {
	if override != nil {
		return *override
	}
	if s != nil && s.sidecar != nil {
		return s.sidecar.Get()
	}
	return SidecarSettings{}
}

func resolveEffectivePluginView(meta AgentPluginMeta, rec *store.AgentPluginSettingRecord, sc SidecarSettings) AgentPluginView {
	view := AgentPluginView{
		AgentPluginMeta: meta,
		Enabled:         meta.DefaultEnabled,
		Config:          make(map[string]any),
		Revision:        0,
	}
	if view.SlashCommands == nil {
		view.SlashCommands = []string{}
	}
	if rec != nil {
		view.Enabled = rec.Enabled
		view.Config = sanitizePluginConfigForRead(rec.ConfigJSON)
		view.Revision = rec.Revision
		view.UpdatedBy = rec.UpdatedBy
		if !rec.UpdatedAt.IsZero() {
			view.UpdatedAt = rec.UpdatedAt.UTC().Format(time.RFC3339)
		}
	}
	// tool-search 单一事实源：当 SidecarSettings.EnableToolSearch 显式设置时优先对齐之
	if meta.PluginID == AgentPluginIDToolSearch && sc.EnableToolSearch != nil {
		view.Enabled = *sc.EnableToolSearch
	}
	if meta.LockedEnabled {
		view.Enabled = true
	}
	return view
}

// ListPlugins 返回全部内置插件的元数据与生效状态（严禁回显任何敏感字段）。
func (s *AgentPluginSettingsService) ListPlugins(ctx context.Context) (*AgentPluginListResponse, error) {
	records, err := s.loadAllRecords(ctx)
	if err != nil {
		return nil, err
	}
	sc := s.effectiveSidecarSettings(nil)
	catalog := BuiltinAgentPluginCatalog()
	views := make([]AgentPluginView, 0, len(catalog))
	for _, meta := range catalog {
		var recPtr *store.AgentPluginSettingRecord
		if rec, ok := records[meta.PluginID]; ok {
			cp := rec
			recPtr = &cp
		}
		views = append(views, resolveEffectivePluginView(meta, recPtr, sc))
	}
	return &AgentPluginListResponse{
		Plugins: views,
		SidecarCompat: AgentPluginSidecarCompat{
			MinVersion: AgentPluginSidecarMinVersion,
			Protocol:   AgentPluginSidecarProtocol,
		},
	}, nil
}

// BuildPluginSnapshot 构建随 /chat 下发给 Sidecar 的只读插件快照（脱敏且永不泄露密钥）。
func (s *AgentPluginSettingsService) BuildPluginSnapshot(ctx context.Context, sc SidecarSettings) map[string]AgentPluginSnapshotEntry {
	if s == nil {
		return nil
	}
	records, err := s.loadAllRecords(ctx)
	if err != nil {
		logger.Warn("插件配置不可用，阻断需要证据复核的提交")
		records = nil
	}
	catalog := BuiltinAgentPluginCatalog()
	snap := make(map[string]AgentPluginSnapshotEntry, len(catalog))
	for _, meta := range catalog {
		var recPtr *store.AgentPluginSettingRecord
		if rec, ok := records[meta.PluginID]; ok {
			cp := rec
			recPtr = &cp
		}
		view := resolveEffectivePluginView(meta, recPtr, sc)
		// 读取失败时无法区分显式关闭和未配置，不用新默认值覆盖管理员的选择。
		if err != nil {
			view.Enabled = meta.LockedEnabled
		}
		entry := AgentPluginSnapshotEntry{
			Enabled:  view.Enabled,
			Revision: view.Revision,
		}
		if len(view.Config) > 0 {
			entry.Config = view.Config
		}
		snap[meta.PluginID] = entry
	}
	if err != nil {
		snap[AgentPluginIDEvidenceVerifier] = AgentPluginSnapshotEntry{
			Enabled: true, Config: map[string]any{"mandatory": true, "policy_unavailable": true},
		}
	}
	return snap
}

// UpdatePlugin 使用 CAS 乐观并发更新插件配置，并保持 tool-search 与 SidecarSettings.EnableToolSearch 同步。
func (s *AgentPluginSettingsService) UpdatePlugin(ctx context.Context, pluginID string, req AgentPluginUpdateRequest, updatedBy string) (*AgentPluginView, error) {
	if s == nil {
		return nil, errors.New("插件设置服务未初始化")
	}
	meta, ok := lookupPluginMeta(pluginID)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrPluginNotFound, pluginID)
	}
	if req.Enabled == nil {
		return nil, fmt.Errorf("%w: enabled 不能为空", ErrPluginValidation)
	}
	if meta.LockedEnabled && !*req.Enabled {
		return nil, fmt.Errorf("%w: %s", ErrPluginLocked, meta.PluginID)
	}
	if req.ExpectedRevision != nil && *req.ExpectedRevision < 0 {
		return nil, fmt.Errorf("%w: expected_revision 不能为负数", ErrPluginValidation)
	}
	cfgRaw, err := validatePluginConfigForWrite(meta, req.Config)
	if err != nil {
		return nil, err
	}
	now := s.nowFn()
	actor := strings.TrimSpace(updatedBy)
	if len(actor) > 128 {
		actor = actor[:128]
	}

	var prevRec *store.AgentPluginSettingRecord
	if existing, gerr := s.getRecord(ctx, meta.PluginID); gerr == nil && existing != nil {
		prevRec = existing
	}

	toSave := store.AgentPluginSettingRecord{
		PluginID:   meta.PluginID,
		Enabled:    *req.Enabled,
		ConfigJSON: cfgRaw,
		UpdatedBy:  actor,
		UpdatedAt:  now,
	}

	saved, err := s.upsertRecordCAS(ctx, toSave, req.ExpectedRevision)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, ErrPluginRevisionConflict
		}
		return nil, err
	}

	if meta.PluginID == AgentPluginIDToolSearch && s.sidecar != nil {
		if serr := s.syncToolSearchToSidecar(ctx, *req.Enabled); serr != nil {
			// 补偿回滚插件设置，维持单一事实源一致
			s.rollbackPluginRecordBestEffort(ctx, meta.PluginID, saved.Revision, prevRec)
			return nil, fmt.Errorf("同步 enable_tool_search 至 sidecar 设置失败: %w", serr)
		}
	}

	view := resolveEffectivePluginView(meta, saved, s.effectiveSidecarSettings(nil))
	return &view, nil
}

func (s *AgentPluginSettingsService) getRecord(ctx context.Context, pluginID string) (*store.AgentPluginSettingRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.GetPluginSetting(ctx, pluginID)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.records[pluginID]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := rec
	return &cp, nil
}

func (s *AgentPluginSettingsService) upsertRecordCAS(ctx context.Context, rec store.AgentPluginSettingRecord, expectedRevision *int64) (*store.AgentPluginSettingRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.UpsertPluginSettingCAS(ctx, rec, expectedRevision)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, exists := s.records[rec.PluginID]
	switch {
	case expectedRevision == nil:
		if exists {
			rec.Revision = cur.Revision + 1
		} else {
			rec.Revision = 1
		}
	case *expectedRevision == 0:
		if exists {
			return nil, store.ErrConflict
		}
		rec.Revision = 1
	default:
		if !exists || cur.Revision != *expectedRevision {
			return nil, store.ErrConflict
		}
		rec.Revision = cur.Revision + 1
	}
	old := cur
	s.records[rec.PluginID] = rec
	if err := s.saveStandaloneLocked(); err != nil {
		if exists {
			s.records[rec.PluginID] = old
		} else {
			delete(s.records, rec.PluginID)
		}
		return nil, err
	}
	cp := rec
	return &cp, nil
}

func (s *AgentPluginSettingsService) rollbackPluginRecordBestEffort(ctx context.Context, pluginID string, expectedRev int64, prev *store.AgentPluginSettingRecord) {
	meta, ok := lookupPluginMeta(pluginID)
	if !ok {
		return
	}
	rb := store.AgentPluginSettingRecord{
		PluginID:   pluginID,
		Enabled:    meta.DefaultEnabled,
		ConfigJSON: json.RawMessage("{}"),
		UpdatedBy:  "plugin-sync-rollback",
		UpdatedAt:  s.nowFn(),
	}
	if prev != nil {
		rb.Enabled = prev.Enabled
		rb.ConfigJSON = prev.ConfigJSON
	}
	if _, err := s.upsertRecordCAS(ctx, rb, &expectedRev); err != nil {
		logger.Warn("插件配置补偿回滚失败 plugin=" + pluginID + ": " + err.Error())
	}
}

func (s *AgentPluginSettingsService) syncToolSearchToSidecar(ctx context.Context, enabled bool) error {
	s.mu.Lock()
	s.syncing = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.syncing = false
		s.mu.Unlock()
	}()

	cur, err := s.sidecar.GetStrict(ctx)
	if err != nil {
		return err
	}
	cur.EnableToolSearch = &enabled
	expectedVer := cur.SettingsVersion
	_, _, err = s.sidecar.SetWithOptionsReturning(cur, SetSidecarOptions{
		ExpectedVersion:    &expectedVer,
		RequireClearAction: false,
	})
	return err
}

// SyncToolSearchFromSidecar 在 SidecarSettings.EnableToolSearch 变更后同步更新 plugin_id="tool-search"。
func (s *AgentPluginSettingsService) SyncToolSearchFromSidecar(ctx context.Context, enable *bool, actor string) {
	if s == nil {
		return
	}
	s.mu.RLock()
	if s.syncing {
		s.mu.RUnlock()
		return
	}
	s.mu.RUnlock()

	meta, _ := lookupPluginMeta(AgentPluginIDToolSearch)
	val := meta.DefaultEnabled
	if enable != nil {
		val = *enable
	}
	existing, _ := s.getRecord(ctx, AgentPluginIDToolSearch)
	cfgRaw := json.RawMessage("{}")
	if existing != nil && len(bytes.TrimSpace(existing.ConfigJSON)) > 0 {
		cfgRaw = existing.ConfigJSON
	}
	_, err := s.upsertRecordCAS(ctx, store.AgentPluginSettingRecord{
		PluginID:   AgentPluginIDToolSearch,
		Enabled:    val,
		ConfigJSON: cfgRaw,
		UpdatedBy:  actor,
		UpdatedAt:  s.nowFn(),
	}, nil)
	if err != nil {
		logger.Warn("从 SidecarSettings 同步 tool-search 插件状态失败: " + err.Error())
	}
}

func (s *AgentService) buildChatPluginSnapshot(ctx context.Context, sc SidecarSettings) map[string]AgentPluginSnapshotEntry {
	if s == nil || s.PluginSettings == nil {
		return nil
	}
	return s.PluginSettings.BuildPluginSnapshot(ctx, sc)
}

// SessionCapabilities 返回当前会话获授权的斜杠命令与用户可见插件能力列表。
func (s *AgentService) SessionCapabilities(ctx context.Context, sess *AgentSession) (*AgentSessionCapabilitiesResponse, error) {
	return s.SessionCapabilitiesForPrincipal(ctx, sess, nil, "")
}

// SessionCapabilitiesForPrincipal 结合实时主体权限与目标集群返回会话能力、权限模式与工具/主机执行策略。
func (s *AgentService) SessionCapabilitiesForPrincipal(ctx context.Context, sess *AgentSession, principal *store.Principal, targetCluster string) (*AgentSessionCapabilitiesResponse, error) {
	if sess == nil {
		return nil, errors.New("会话不存在")
	}
	enabledByID := make(map[string]bool)
	visible := make([]AgentVisiblePluginInfo, 0)
	if s != nil && s.PluginSettings != nil {
		list, err := s.PluginSettings.ListPlugins(ctx)
		if err != nil {
			return nil, err
		}
		for _, pv := range list.Plugins {
			enabledByID[pv.PluginID] = pv.Enabled
			if pv.UserVisible {
				cmds := pv.SlashCommands
				if cmds == nil {
					cmds = []string{}
				}
				visible = append(visible, AgentVisiblePluginInfo{
					PluginID:      pv.PluginID,
					DisplayName:   pv.DisplayName,
					Category:      pv.Category,
					Description:   pv.Description,
					Enabled:       pv.Enabled,
					SlashCommands: cmds,
				})
			}
		}
	} else {
		for _, m := range BuiltinAgentPluginCatalog() {
			enabledByID[m.PluginID] = m.DefaultEnabled
			if m.UserVisible {
				visible = append(visible, AgentVisiblePluginInfo{
					PluginID:      m.PluginID,
					DisplayName:   m.DisplayName,
					Category:      m.Category,
					Description:   m.Description,
					Enabled:       m.DefaultEnabled,
					SlashCommands: m.SlashCommands,
				})
			}
		}
	}
	commandsOn := enabledByID[AgentPluginIDCommands]
	contextMgrOn := enabledByID[AgentPluginIDContextManager]
	slashCmds := []AgentSlashCommandInfo{
		{Name: "/context", Usage: "/context", Description: "查看当前会话上下文窗口与各层记忆占用", Available: commandsOn && contextMgrOn},
		{Name: "/cost", Usage: "/cost", Description: "查看当前会话累计 Token 与估算费用", Available: commandsOn},
		{Name: "/tools", Usage: "/tools", Description: "查看当前会话已授权的 MCP 工具与 ToolSearch 状态", Available: commandsOn},
		{Name: "/compact", Usage: "/compact", Description: "手动触发当前会话上下文压缩", Available: commandsOn && contextMgrOn},
	}
	slashCmds = append(slashCmds, p2SessionSlashCommands(enabledByID)...)
	slashCmds = append(slashCmds, p3SessionSlashCommands(enabledByID)...)

	effCluster := strings.TrimSpace(targetCluster)
	if effCluster == "" {
		effCluster = strings.TrimSpace(sess.SourceCluster)
	}
	var scope *AgentExecutionScope
	if strings.TrimSpace(sess.Kind) != "" {
		scope = BuildSystemAgentExecutionScope(sess.Kind, effCluster, false, false)
	} else if principal != nil {
		scope = BuildAgentExecutionScope(principal, effCluster)
	}
	tier0Policy := ""
	if s != nil && s.SidecarSettings != nil {
		tier0Policy = s.SidecarSettings.Get().EffectiveHostExecTier0Policy()
	}
	allowedTools := make([]string, 0)
	authNS := make([]string, 0)
	allNS := false
	allowShell := false
	hasWrite := false
	hostPolicy := HostExecPolicyNone
	if scope != nil {
		if len(scope.AllowedMCPTools) > 0 {
			allowedTools = append(allowedTools, scope.AllowedMCPTools...)
		}
		if len(scope.AllowedNamespaces) > 0 {
			authNS = append(authNS, scope.AllowedNamespaces...)
		}
		allNS = scope.AllNamespaces
		allowShell = scope.AllowPlatformShell
		hasWrite = scope.HasAnyWriteTool
		if strings.TrimSpace(scope.HostExecPolicy) != "" {
			hostPolicy = scope.HostExecPolicy
		}
		if tier0Policy == "" && strings.TrimSpace(scope.HostExecTier0Policy) != "" {
			tier0Policy = scope.HostExecTier0Policy
		}
	}
	if tier0Policy == "" {
		tier0Policy = HostExecTier0PolicyAutoApprove
	}
	return &AgentSessionCapabilitiesResponse{
		SessionID:              sess.ID,
		SlashCommands:          slashCmds,
		Plugins:                visible,
		EffectiveRoleSummary:   EffectiveRoleSummaryForPrincipal(principal, effCluster),
		AllowedPermissionModes: AllowedPermissionModesForScope(scope),
		AllowPlatformShell:     allowShell,
		HasWriteTools:          hasWrite,
		AllowedMCPTools:        allowedTools,
		AuthorizedNamespaces:   authNS,
		AllNamespaces:          allNS,
		HostExecPolicy:         hostPolicy,
		HostExecTier0Policy:    tier0Policy,
	}, nil
}

// ExecuteSessionCommand 处理或转发会话级斜杠命令（/context /cost /tools /compact）。
func (s *AgentService) ExecuteSessionCommand(ctx context.Context, sess *AgentSession, principal *store.Principal, req AgentSessionCommandRequest) (*AgentSessionCommandResponse, error) {
	if s == nil || sess == nil {
		return nil, errors.New("会话不存在")
	}
	cmd := strings.ToLower(strings.TrimSpace(req.Command))
	if cmd != "" && !strings.HasPrefix(cmd, "/") {
		cmd = "/" + cmd
	}
	switch cmd {
	case "/context", "/cost", "/tools", "/compact", "/agents", "/review", "/memory", "/tree", "/checkpoint", "/rewind", "/watch":
	default:
		return nil, fmt.Errorf("%w: 不支持的命令 %q（仅支持 /context /cost /tools /compact /agents /review /memory /tree /checkpoint /rewind /watch）", ErrPluginValidation, req.Command)
	}

	caps, err := s.SessionCapabilities(ctx, sess)
	if err != nil {
		return nil, err
	}
	allowed := false
	for _, sc := range caps.SlashCommands {
		if sc.Name == cmd && sc.Available {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, fmt.Errorf("%w: 命令 %s 当前未启用", ErrPluginValidation, cmd)
	}
	if resp, handled, err := s.handleP3SessionCommand(ctx, sess, principal, cmd, req); handled {
		return resp, err
	}

	switch cmd {
	case "/memory":
		return s.sessionMemorySummary(ctx, sess, principal, req)
	case "/cost":
		data := map[string]any{
			"total_input_tokens":  sess.TotalInputTokens,
			"total_output_tokens": sess.TotalOutputTokens,
			"total_cost_usd":      sess.TotalCostUSD,
			"last_context_tokens": sess.LastContextTokens,
			"last_context_window": sess.LastContextWindow,
		}
		summary := fmt.Sprintf("累计输入 %d tokens，输出 %d tokens，估算费用 $%.4f", sess.TotalInputTokens, sess.TotalOutputTokens, sess.TotalCostUSD)
		return &AgentSessionCommandResponse{
			SessionID: sess.ID, Command: cmd, RequestID: strings.TrimSpace(req.RequestID),
			HandledBy: "go", Summary: summary, Data: data,
		}, nil

	case "/tools":
		tools := ComputeAllowedMCPTools(principal, sess.SourceCluster, sess.Kind, false, false)
		sort.Strings(tools)
		toolSearchEnabled := false
		for _, plugin := range caps.Plugins {
			if plugin.PluginID == AgentPluginIDToolSearch {
				toolSearchEnabled = plugin.Enabled
				break
			}
		}
		data := map[string]any{
			"authorized_tools":    tools,
			"authorized_count":    len(tools),
			"tool_search_enabled": toolSearchEnabled,
		}
		summary := fmt.Sprintf("当前授权 %d 个 MCP 工具（ToolSearch=%v）", len(tools), toolSearchEnabled)
		if scData, scSummary, scErr := s.forwardSessionCommandToSidecar(ctx, sess, principal, cmd, req); scErr == nil {
			if m, ok := scData.(map[string]any); ok {
				for k, v := range m {
					if k != "authorized_tools" {
						data[k] = v
					}
				}
			}
			if strings.TrimSpace(scSummary) != "" {
				summary = scSummary
			}
			return &AgentSessionCommandResponse{
				SessionID: sess.ID, Command: cmd, RequestID: strings.TrimSpace(req.RequestID),
				HandledBy: "sidecar", Summary: summary, Data: data,
			}, nil
		}
		return &AgentSessionCommandResponse{
			SessionID: sess.ID, Command: cmd, RequestID: strings.TrimSpace(req.RequestID),
			HandledBy: "go", Summary: summary, Data: data,
		}, nil

	case "/context":
		var snapshot any
		if len(bytes.TrimSpace(sess.LastContextUsage)) > 0 {
			_ = json.Unmarshal(sess.LastContextUsage, &snapshot)
		}
		data := map[string]any{
			"last_context_tokens": sess.LastContextTokens,
			"last_context_window": sess.LastContextWindow,
			"snapshot":            snapshot,
		}
		summary := fmt.Sprintf("最近上下文占用 %d / %d tokens", sess.LastContextTokens, sess.LastContextWindow)
		if scData, scSummary, scErr := s.forwardSessionCommandToSidecar(ctx, sess, principal, cmd, req); scErr == nil {
			return &AgentSessionCommandResponse{
				SessionID: sess.ID, Command: cmd, RequestID: strings.TrimSpace(req.RequestID),
				HandledBy: "sidecar", Summary: scSummary, Data: scData,
			}, nil
		}
		return &AgentSessionCommandResponse{
			SessionID: sess.ID, Command: cmd, RequestID: strings.TrimSpace(req.RequestID),
			HandledBy: "go", Summary: summary, Data: data,
		}, nil

	default: // "/compact"
		scData, scSummary, scErr := s.forwardSessionCommandToSidecar(ctx, sess, principal, cmd, req)
		if scErr != nil {
			return nil, scErr
		}
		return &AgentSessionCommandResponse{
			SessionID: sess.ID, Command: cmd, RequestID: strings.TrimSpace(req.RequestID),
			HandledBy: "sidecar", Summary: scSummary, Data: scData,
		}, nil
	}
}
