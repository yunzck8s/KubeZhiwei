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

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

// ===== sidecar 运行时参数（UI 可配）的 JSON 文件持久化 =====
// 沿用 provider registry 的原子写先例（tmp + rename，0600）。
// 语义：字段未设置 = 跟随 sidecar env/内置默认。/chat 请求体的 settings 键全量下发
// （未设置为 null），sidecar 按「请求体 > env > 默认」合并，收到 null 时清除对应覆盖——
// 这样界面「重置为默认」才能不重启即时生效。
//
// 两个例外：auto_memory_enabled / auto_dream_enabled 是 CLAUDE_CONFIG_DIR/settings.json
// 的字段（CLI 进程启动时读，不走请求体），保存设置时由 Go 直接写盘，下一轮对话生效。

// PlatformKVKeyAgentSidecarSettingsLegacyBackup 首次变更前保存的旧版设置快照键（供 R1/R2 回滚恢复）。
const PlatformKVKeyAgentSidecarSettingsLegacyBackup = "agent_sidecar_settings_legacy_backup"

const (
	HostExecTier0PolicyAutoApprove = "auto_approve"
	HostExecTier0PolicySessionOnce = "session_once"
	HostExecTier0PolicyAlwaysAsk   = "always_ask"
)

// ErrHarnessEngineSwitchBlocked 表示当前 R1 Pi 桥接模式拒绝通过 API 将新会话默认引擎切回 claude。
var ErrHarnessEngineSwitchBlocked = errors.New("当前为 Pi 桥接模式，不支持通过 API 将新会话默认引擎切回 claude；如需回滚请使用 helm rollback 或恢复历史备份")

// ErrSettingsVersionConflict 表示提交的 settings_version/expected_version 已过期（并发保存或陈旧标签页）。
var ErrSettingsVersionConflict = errors.New("sidecar 设置版本已过期，请刷新页面后重试")

// ErrSidecarSettingsInvalid 表示客户端提交的 sidecar 设置参数校验失败（HTTP 400）。
var ErrSidecarSettingsInvalid = errors.New("sidecar 设置参数无效")

// SidecarSettingsLegacyBackup 迁移前保留的 sidecar 设置快照。
type SidecarSettingsLegacyBackup struct {
	CapturedAt string          `json:"captured_at"`
	Source     string          `json:"source"`
	Settings   SidecarSettings `json:"settings"`
}

// SetSidecarOptions 控制 PUT 更新时的显式字段与 CAS 语义（区分旧标签省略 pi_disabled、陈旧 false 与显式解除熔断）。
type SetSidecarOptions struct {
	ExplicitPiDisabled bool
	PiDisabledIsNull   bool
	ClearPiDisabled    bool
	ExpectedVersion    *int64
	RequireClearAction bool
}

// SidecarSettings sidecar 运行时参数（全部可选，与 sidecar 环境变量一一对应）
type SidecarSettings struct {
	// MaxConcurrentSessions 并发会话上限（MAX_CONCURRENT_SESSIONS）
	MaxConcurrentSessions *int `json:"max_concurrent_sessions,omitempty"`
	// AgentMaxTurns agent loop 最大轮次（AGENT_MAX_TURNS）
	AgentMaxTurns *int `json:"agent_max_turns,omitempty"`
	// SessionIdleTTLMs 空闲会话回收毫秒（SESSION_IDLE_TTL_MS）
	SessionIdleTTLMs *int `json:"session_idle_ttl_ms,omitempty"`
	// StreamStallMs 模型响应停滞判定毫秒（STREAM_STALL_MS）
	StreamStallMs *int `json:"stream_stall_ms,omitempty"`
	// K8sMcpEnabled 是否加载 kubernetes MCP（K8S_MCP_ENABLED）
	K8sMcpEnabled *bool `json:"k8s_mcp_enabled,omitempty"`
	// K8sMcpAccess kubernetes MCP 访问级别（K8S_MCP_ACCESS）：readonly / no-destructive / full
	K8sMcpAccess string `json:"k8s_mcp_access,omitempty"`
	// BuiltinToolsAccess CLI 内置工具面（BUILTIN_TOOLS_ACCESS）：full / off
	BuiltinToolsAccess string `json:"builtin_tools_access,omitempty"`

	// ===== 以下为 Claude Agent SDK 原生选项（此前写死在 sidecar，现开放给界面）=====

	// ThinkingType SDK Options.thinking.type：adaptive（模型自行决定是否思考，默认）/
	// enabled（固定思考预算）/ disabled（关闭扩展思考）
	ThinkingType string `json:"thinking_type,omitempty"`
	// ThinkingDisplay SDK Options.thinking.display：summarized（回传思考摘要，前端思考区靠它）/
	// omitted（不回传）。不设 display 时 CLI 默认不吐 thinking_delta，思考区会是空的
	ThinkingDisplay string `json:"thinking_display,omitempty"`
	// ThinkingBudgetTokens SDK Options.thinking.budgetTokens，仅 thinking_type=enabled 时有意义
	ThinkingBudgetTokens *int `json:"thinking_budget_tokens,omitempty"`
	// FallbackModel SDK Options.fallbackModel：主模型不可用时自动回退的模型 id（留空 = 不回退）
	FallbackModel string `json:"fallback_model,omitempty"`
	// MaxRetries CLI 的 API 重试次数（CLAUDE_CODE_MAX_RETRIES）。诊断场景宜小——
	// 429/401 应尽快冒泡给「一键切换 provider」，而不是指数退避重试几分钟
	MaxRetries *int `json:"max_retries,omitempty"`
	// EnableToolSearch 覆盖 Pi 本地工具搜索插件开关，nil 沿用内置插件默认值。
	EnableToolSearch *bool `json:"enable_tool_search,omitempty"`
	// ConfirmTimeoutMs 工具确认等待超时（毫秒），超时按拒绝处理
	ConfirmTimeoutMs *int `json:"confirm_timeout_ms,omitempty"`
	// InstallTimeoutMs skill 安装命令的硬超时（毫秒）
	InstallTimeoutMs *int `json:"install_timeout_ms,omitempty"`
	// AutoMemoryEnabled SDK 自动记忆总开关（写入 CLAUDE_CONFIG_DIR/settings.json）
	AutoMemoryEnabled *bool `json:"auto_memory_enabled,omitempty"`
	// AutoDreamEnabled 后台记忆固化（同上）。会额外发起模型调用，按量计费下默认关
	AutoDreamEnabled *bool `json:"auto_dream_enabled,omitempty"`
	// HarnessEngine is kept for older clients. Only Pi can run a turn.
	HarnessEngine string `json:"harness_engine,omitempty"`
	// PiDisabled 紧急熔断开关：为 true 时拒绝新建 Pi 会话，既有 pi: 会话历史保持只读
	PiDisabled *bool `json:"pi_disabled,omitempty"`
	// HostExecTier0Policy host_exec Tier 0 只读诊断审批策略：auto_approve（默认）/ session_once / always_ask
	HostExecTier0Policy string `json:"host_exec_tier0_policy,omitempty"`
	// HostExecRequireNonRootForNormalUsers 非超管用户执行 host_exec 时是否强制要求非 root 凭据（默认 false）
	HostExecRequireNonRootForNormalUsers *bool `json:"host_exec_require_non_root_for_normal_users,omitempty"`
	// SettingsVersion 单调递增 CAS 版本号（始终返回，含初始版本 0；随 /chat settings 下发供热请求防倒退）
	SettingsVersion int64 `json:"settings_version"`
}

// validateSidecarSettings 枚举取值与数值范围校验（留空 = 未设置，合法）
func validateSidecarSettings(in *SidecarSettings) error {
	if in.MaxConcurrentSessions != nil && *in.MaxConcurrentSessions <= 0 {
		return errString("max_concurrent_sessions 必须为正数")
	}
	if in.AgentMaxTurns != nil && *in.AgentMaxTurns <= 0 {
		return errString("agent_max_turns 必须为正数")
	}
	if in.SessionIdleTTLMs != nil && *in.SessionIdleTTLMs <= 0 {
		return errString("session_idle_ttl_ms 必须为正数")
	}
	if in.StreamStallMs != nil && *in.StreamStallMs <= 0 {
		return errString("stream_stall_ms 必须为正数")
	}
	switch in.K8sMcpAccess {
	case "", "readonly", "no-destructive", "full":
	default:
		return errString("k8s_mcp_access 只能是 readonly / no-destructive / full")
	}
	switch in.BuiltinToolsAccess {
	case "", "full", "off":
	default:
		return errString("builtin_tools_access 只能是 full / off")
	}
	switch in.ThinkingType {
	case "", "adaptive", "enabled", "disabled":
	default:
		return errString("thinking_type 只能是 adaptive / enabled / disabled")
	}
	switch in.ThinkingDisplay {
	case "", "summarized", "omitted":
	default:
		return errString("thinking_display 只能是 summarized / omitted")
	}
	if in.ThinkingBudgetTokens != nil && *in.ThinkingBudgetTokens < 1024 {
		return errString("thinking_budget_tokens 不能小于 1024")
	}
	if in.MaxRetries != nil && *in.MaxRetries < 0 {
		return errString("max_retries 不能为负数")
	}
	if in.ConfirmTimeoutMs != nil && *in.ConfirmTimeoutMs <= 0 {
		return errString("confirm_timeout_ms 必须为正数")
	}
	if in.InstallTimeoutMs != nil && *in.InstallTimeoutMs <= 0 {
		return errString("install_timeout_ms 必须为正数")
	}
	switch in.HarnessEngine {
	case "", "pi":
	case "claude":
		return ErrHarnessEngineSwitchBlocked
	default:
		return errString("harness_engine 只能是 pi")
	}
	switch strings.TrimSpace(in.HostExecTier0Policy) {
	case "", HostExecTier0PolicyAutoApprove, HostExecTier0PolicySessionOnce, HostExecTier0PolicyAlwaysAsk:
	default:
		return errString("host_exec_tier0_policy 只能是 auto_approve / session_once / always_ask")
	}
	return nil
}

// Payload 全量 7 键 map（注入 /chat 请求体的 settings 键；未设置字段为 nil，
// JSON 序列化为 null，sidecar 收到 null 即清除该键的运行时覆盖、回落 env/默认）
func (s SidecarSettings) Payload() map[string]any {
	out := map[string]any{
		"max_concurrent_sessions": nil,
		"agent_max_turns":         nil,
		"session_idle_ttl_ms":     nil,
		"stream_stall_ms":         nil,
		"k8s_mcp_enabled":         nil,
		"k8s_mcp_access":          nil,
		"builtin_tools_access":    nil,
		"thinking_type":           nil,
		"thinking_display":        nil,
		"thinking_budget_tokens":  nil,
		"fallback_model":          nil,
		"max_retries":             nil,
		"enable_tool_search":      nil,
		"confirm_timeout_ms":      nil,
		"install_timeout_ms":      nil,
		"harness_engine":          "pi",
		"pi_disabled":             nil,
		"settings_version":        s.SettingsVersion,
	}
	if s.MaxConcurrentSessions != nil {
		out["max_concurrent_sessions"] = *s.MaxConcurrentSessions
	}
	if s.AgentMaxTurns != nil {
		out["agent_max_turns"] = *s.AgentMaxTurns
	}
	if s.SessionIdleTTLMs != nil {
		out["session_idle_ttl_ms"] = *s.SessionIdleTTLMs
	}
	if s.StreamStallMs != nil {
		out["stream_stall_ms"] = *s.StreamStallMs
	}
	if s.K8sMcpEnabled != nil {
		out["k8s_mcp_enabled"] = *s.K8sMcpEnabled
	}
	if s.K8sMcpAccess != "" {
		out["k8s_mcp_access"] = s.K8sMcpAccess
	}
	if s.BuiltinToolsAccess != "" {
		out["builtin_tools_access"] = s.BuiltinToolsAccess
	}
	if s.ThinkingType != "" {
		out["thinking_type"] = s.ThinkingType
	}
	if s.ThinkingDisplay != "" {
		out["thinking_display"] = s.ThinkingDisplay
	}
	if s.ThinkingBudgetTokens != nil {
		out["thinking_budget_tokens"] = *s.ThinkingBudgetTokens
	}
	if s.FallbackModel != "" {
		out["fallback_model"] = s.FallbackModel
	}
	if s.MaxRetries != nil {
		out["max_retries"] = *s.MaxRetries
	}
	if s.EnableToolSearch != nil {
		out["enable_tool_search"] = *s.EnableToolSearch
	}
	if s.ConfirmTimeoutMs != nil {
		out["confirm_timeout_ms"] = *s.ConfirmTimeoutMs
	}
	if s.InstallTimeoutMs != nil {
		out["install_timeout_ms"] = *s.InstallTimeoutMs
	}
	// R1 桥接契约：harness_engine 恒显式下发 "pi"（绝不省略或置 null），防止热进程残留旧引擎覆盖。
	out["harness_engine"] = "pi"
	if s.PiDisabled != nil {
		out["pi_disabled"] = *s.PiDisabled
	}
	out["settings_version"] = s.SettingsVersion
	// auto_memory_enabled / auto_dream_enabled 不进 /chat 的 settings：它们是
	// CLAUDE_CONFIG_DIR/settings.json 的字段（CLI 启动时读），由 Go 在保存设置时直接写盘
	return out
}

// AgentSidecarSettingsStore sidecar 运行时参数存储（平台级共享，线程安全）
type AgentSidecarSettingsStore struct {
	filePath     string
	mu           sync.RWMutex
	data         SidecarSettings
	haCacheValid bool
	haCachedAt   time.Time
	haCachedRT   *HARuntime
	haCacheTTL         time.Duration
	onToolSearchChange func(*bool)
}

func (s *AgentSidecarSettingsStore) setToolSearchSyncHook(fn func(*bool)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onToolSearchChange = fn
	s.mu.Unlock()
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// NewAgentSidecarSettingsStore 加载或创建 store；HA 启用 KV 时从 PostgreSQL KV 读取，文件损坏时备份为 .corrupt-<ts> 并从空启动
func NewAgentSidecarSettingsStore(filePath string) (*AgentSidecarSettingsStore, error) {
	s := &AgentSidecarSettingsStore{
		filePath:   filePath,
		haCacheTTL: aiConfigLocalCacheTTL,
	}
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		trackHAAgentSidecarStore(s)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		val, found, err := store.GetKVJSON[SidecarSettings](ctx, rt.KV, store.PlatformKVKeyAgentSidecarSettings)
		if err != nil {
			logger.Warn("从 PostgreSQL KV 读取 sidecar 设置失败: " + err.Error())
		} else {
			if found {
				s.data = val
			}
			s.haCacheValid = true
			s.haCachedAt = time.Now()
			s.haCachedRT = rt
		}
		return s, nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil // 首次运行：空设置
		}
		return nil, fmt.Errorf("读取 sidecar 设置文件失败: %w", err)
	}
	if len(raw) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s.data); err != nil {
		backup := filePath + ".corrupt-" + time.Now().Format("20060102150405")
		if rerr := os.Rename(filePath, backup); rerr != nil {
			return nil, fmt.Errorf("sidecar 设置文件损坏且备份失败: %w（原始错误: %v）", rerr, err)
		}
		logger.Error("sidecar 设置文件损坏，已备份到 " + backup + " 并从空配置启动")
		s.data = SidecarSettings{}
	}
	return s, nil
}

func writeSidecarSettingsFile(filePath string, val SidecarSettings) error {
	if dir := filepath.Dir(filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("创建目录失败: %w", err)
		}
	}
	data, err := json.MarshalIndent(val, "", "  ")
	if err != nil {
		return err
	}
	tmp := filePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	if err := os.Rename(tmp, filePath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// saveLocked 原子落盘（0600，与 providers 一致）；HA 模式写入 PostgreSQL KV 并广播失效事件
func (s *AgentSidecarSettingsStore) saveLocked() error {
	return s.saveValueLocked(s.data)
}

func (s *AgentSidecarSettingsStore) saveValueLocked(val SidecarSettings) error {
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		trackHAAgentSidecarStore(s)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := store.SetKVJSON(ctx, rt.KV, store.PlatformKVKeyAgentSidecarSettings, val, "agent-sidecar-settings"); err != nil {
			return err
		}
		s.data = val
		s.haCacheValid = true
		s.haCachedAt = time.Now()
		s.haCachedRT = rt
		PublishInvalidate(ctx, topicAgentSidecar)
		return nil
	}
	if err := writeSidecarSettingsFile(s.filePath, val); err != nil {
		return err
	}
	s.data = val
	return nil
}

func (s *AgentSidecarSettingsStore) effectiveCacheTTL() time.Duration {
	if s != nil && s.haCacheTTL > 0 {
		return s.haCacheTTL
	}
	return aiConfigLocalCacheTTL
}

// InvalidateHACache 使本副本 sidecar 设置内存缓存失效（由跨副本 Pub/Sub 或运行时切换调用）。
func (s *AgentSidecarSettingsStore) InvalidateHACache() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.haCacheValid = false
	s.haCachedAt = time.Time{}
	s.mu.Unlock()
}

// HasValidatedCache 返回当前实例是否已持有经过存储真值校验的缓存（本地文件模式初始化后恒为 true）。
func (s *AgentSidecarSettingsStore) HasValidatedCache() bool {
	if s == nil {
		return false
	}
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		s.mu.RLock()
		ok := s.haCacheValid && s.haCachedRT == rt && time.Since(s.haCachedAt) < s.effectiveCacheTTL()
		s.mu.RUnlock()
		return ok
	}
	return true
}

// GetStrict 严格读取当前设置真值；HA 模式下 KV 读取失败时直接返回 error，绝不回退陈旧缓存或零值默认值。
func (s *AgentSidecarSettingsStore) GetStrict(ctx context.Context) (SidecarSettings, error) {
	if s == nil {
		return SidecarSettings{}, errors.New("sidecar settings store 未初始化")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		trackHAAgentSidecarStore(s)
		qCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		val, found, err := store.GetKVJSON[SidecarSettings](qCtx, rt.KV, store.PlatformKVKeyAgentSidecarSettings)
		if err != nil {
			return SidecarSettings{}, err
		}
		var out SidecarSettings
		if found {
			out = val
		}
		s.mu.Lock()
		s.data = out
		s.haCacheValid = true
		s.haCachedAt = time.Now()
		s.haCachedRT = rt
		s.mu.Unlock()
		return out, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data, nil
}

// Get 返回当前设置（未设置字段为 nil/空；HA 模式命中本地缓存与 Pub/Sub 失效）
func (s *AgentSidecarSettingsStore) Get() SidecarSettings {
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		trackHAAgentSidecarStore(s)
		ttl := s.effectiveCacheTTL()
		s.mu.RLock()
		if s.haCacheValid && s.haCachedRT == rt && time.Since(s.haCachedAt) < ttl {
			out := s.data
			s.mu.RUnlock()
			return out
		}
		s.mu.RUnlock()

		s.mu.Lock()
		if s.haCacheValid && s.haCachedRT == rt && time.Since(s.haCachedAt) < ttl {
			out := s.data
			s.mu.Unlock()
			return out
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		val, found, err := store.GetKVJSON[SidecarSettings](ctx, rt.KV, store.PlatformKVKeyAgentSidecarSettings)
		cancel()
		if err == nil {
			if found {
				s.data = val
			} else {
				s.data = SidecarSettings{}
			}
			s.haCacheValid = true
			s.haCachedAt = time.Now()
			s.haCachedRT = rt
		}
		out := s.data
		s.mu.Unlock()
		return out
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data
}

func (s *AgentSidecarSettingsStore) legacyBackupPath() string {
	return s.filePath + ".legacy-backup.json"
}

// ensureLegacyBackupLocked 在首次变更前原子写入备份快照（PG 使用 INSERT ... ON CONFLICT DO NOTHING；本地使用 O_EXCL）。
// 读取当前真值失败时立即中止变更，绝不用未核验的本地缓存替代。
func (s *AgentSidecarSettingsStore) ensureLegacyBackupLocked() error {
	now := time.Now().UTC().Format(time.RFC3339)
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		existing, exFound, exErr := store.GetKVJSON[SidecarSettings](ctx, rt.KV, store.PlatformKVKeyAgentSidecarSettings)
		if exErr != nil {
			return fmt.Errorf("读取当前 sidecar 设置失败，已中止备份与写入: %w", exErr)
		}
		var snap SidecarSettings
		if exFound {
			snap = existing
		}
		backup := SidecarSettingsLegacyBackup{CapturedAt: now, Source: "postgres_kv", Settings: snap}
		raw, err := json.Marshal(backup)
		if err != nil {
			return fmt.Errorf("序列化 sidecar 设置备份失败: %w", err)
		}
		if _, err := rt.KV.SetIfAbsent(ctx, PlatformKVKeyAgentSidecarSettingsLegacyBackup, string(raw), "agent-sidecar-settings-backup"); err != nil {
			return fmt.Errorf("原子写入 sidecar 设置备份失败: %w", err)
		}
		return nil
	}
	bp := s.legacyBackupPath()
	var snap SidecarSettings
	raw, err := os.ReadFile(s.filePath)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("读取当前 sidecar 设置文件失败，已中止备份与写入: %w", err)
		}
	} else if len(raw) > 0 {
		if jerr := json.Unmarshal(raw, &snap); jerr != nil {
			return fmt.Errorf("解析当前 sidecar 设置文件失败，已中止备份与写入: %w", jerr)
		}
	}
	if dir := filepath.Dir(bp); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("创建备份目录失败: %w", err)
		}
	}
	data, err := json.MarshalIndent(SidecarSettingsLegacyBackup{CapturedAt: now, Source: "json_file", Settings: snap}, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(bp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if os.IsExist(err) {
			return nil
		}
		return fmt.Errorf("创建备份文件失败: %w", err)
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(bp)
		return fmt.Errorf("写入备份文件失败: %w", werr)
	}
	return cerr
}

// GetLegacyBackup 读取首次变更前保存的旧版设置快照。
func (s *AgentSidecarSettingsStore) GetLegacyBackup() (*SidecarSettingsLegacyBackup, bool, error) {
	if s == nil {
		return nil, false, nil
	}
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		val, found, err := store.GetKVJSON[SidecarSettingsLegacyBackup](ctx, rt.KV, PlatformKVKeyAgentSidecarSettingsLegacyBackup)
		if err != nil || !found {
			return nil, false, err
		}
		return &val, true, nil
	}
	raw, err := os.ReadFile(s.legacyBackupPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var val SidecarSettingsLegacyBackup
	if err := json.Unmarshal(raw, &val); err != nil {
		return nil, false, err
	}
	return &val, true, nil
}

// Set 校验并整体替换设置；保留已开启的 pi_disabled 熔断，禁止静默解除。
func (s *AgentSidecarSettingsStore) Set(in SidecarSettings) error {
	return s.SetWithOptions(in, SetSidecarOptions{})
}

func k8sAccessSecurityRisk(v string) int {
	switch strings.TrimSpace(v) {
	case "readonly":
		return 0
	case "no-destructive":
		return 1
	case "":
		return 2
	case "full":
		return 3
	default:
		return 3
	}
}

func hostExecTier0SecurityRisk(v string) int {
	switch strings.TrimSpace(v) {
	case HostExecTier0PolicyAlwaysAsk:
		return 0
	case HostExecTier0PolicySessionOnce:
		return 1
	case "", HostExecTier0PolicyAutoApprove:
		return 2
	default:
		return 2
	}
}

func isWideningSidecarSecurity(prev, next SidecarSettings) bool {
	if k8sAccessSecurityRisk(next.K8sMcpAccess) > k8sAccessSecurityRisk(prev.K8sMcpAccess) {
		return true
	}
	if prev.K8sMcpEnabled != nil && !*prev.K8sMcpEnabled && (next.K8sMcpEnabled == nil || *next.K8sMcpEnabled) {
		return true
	}
	if prev.BuiltinToolsAccess == "off" && next.BuiltinToolsAccess != "off" {
		return true
	}
	if prev.PiDisabled != nil && *prev.PiDisabled && (next.PiDisabled == nil || !*next.PiDisabled) {
		return true
	}
	if strings.TrimSpace(prev.HostExecTier0Policy) != "" && hostExecTier0SecurityRisk(next.HostExecTier0Policy) > hostExecTier0SecurityRisk(prev.HostExecTier0Policy) {
		return true
	}
	if prev.HostExecRequireNonRootForNormalUsers != nil && *prev.HostExecRequireNonRootForNormalUsers &&
		(next.HostExecRequireNonRootForNormalUsers == nil || !*next.HostExecRequireNonRootForNormalUsers) {
		return true
	}
	return false
}

// SetWithOptions 校验并保存设置（包装 SetWithOptionsReturning）。
func (s *AgentSidecarSettingsStore) SetWithOptions(in SidecarSettings, opt SetSidecarOptions) error {
	_, _, err := s.SetWithOptionsReturning(in, opt)
	return err
}

// SetWithOptionsReturning 校验并保存设置，返回提交前快照 prev 与提交后的 committed（含递增后的 SettingsVersion）。
// HA 模式优先在 PostgreSQL 事务锁内原子执行预期版本 CAS 与熔断保护；
// HTTP 入口启用 RequireClearAction 时：缺失 expected_version 若当前版本 > 0 或存在安全面放宽则直接返回 ErrSettingsVersionConflict；
// 显式 ClearPiDisabled 始终强制要求 expected_version。
func (s *AgentSidecarSettingsStore) SetWithOptionsReturning(in SidecarSettings, opt SetSidecarOptions) (SidecarSettings, SidecarSettings, error) {
	prev, committed, err := s.setWithOptionsReturningInner(in, opt)
	if err == nil && !boolPtrEqual(prev.EnableToolSearch, committed.EnableToolSearch) {
		s.mu.RLock()
		hook := s.onToolSearchChange
		s.mu.RUnlock()
		if hook != nil {
			hook(committed.EnableToolSearch)
		}
	}
	return prev, committed, err
}

func (s *AgentSidecarSettingsStore) setWithOptionsReturningInner(in SidecarSettings, opt SetSidecarOptions) (SidecarSettings, SidecarSettings, error) {
	if err := validateSidecarSettings(&in); err != nil {
		if errors.Is(err, ErrHarnessEngineSwitchBlocked) {
			return SidecarSettings{}, SidecarSettings{}, err
		}
		return SidecarSettings{}, SidecarSettings{}, fmt.Errorf("%w: %w", ErrSidecarSettingsInvalid, err)
	}
	if opt.ClearPiDisabled && opt.ExpectedVersion == nil {
		return SidecarSettings{}, SidecarSettings{}, fmt.Errorf("%w (解除 pi_disabled 熔断必须提供 settings_version/expected_version)", ErrSettingsVersionConflict)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	applyPolicy := func(prev, next SidecarSettings) (SidecarSettings, error) {
		if opt.ExpectedVersion == nil && opt.RequireClearAction {
			if prev.SettingsVersion > 0 {
				return SidecarSettings{}, fmt.Errorf("%w (当前版本 %d，请携带 expected_version/settings_version 重试)", ErrSettingsVersionConflict, prev.SettingsVersion)
			}
			if isWideningSidecarSecurity(prev, next) {
				return SidecarSettings{}, fmt.Errorf("%w (放宽安全设置必须携带 expected_version/settings_version)", ErrSettingsVersionConflict)
			}
		}
		if opt.ExpectedVersion != nil && *opt.ExpectedVersion != prev.SettingsVersion {
			return SidecarSettings{}, fmt.Errorf("%w (当前版本 %d，提交版本 %d)", ErrSettingsVersionConflict, prev.SettingsVersion, *opt.ExpectedVersion)
		}
		if prev.PiDisabled != nil && *prev.PiDisabled {
			allowClear := opt.ClearPiDisabled || (!opt.RequireClearAction && opt.ExplicitPiDisabled && !opt.PiDisabledIsNull && next.PiDisabled != nil && !*next.PiDisabled)
			if allowClear {
				v := false
				next.PiDisabled = &v
			} else {
				v := true
				next.PiDisabled = &v
			}
		}
		next.SettingsVersion = prev.SettingsVersion + 1
		return next, nil
	}
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		if err := s.ensureLegacyBackupLocked(); err != nil {
			return SidecarSettings{}, SidecarSettings{}, err
		}
		if casRepo, ok := rt.KV.(store.KVConfigCASRepository); ok {
			trackHAAgentSidecarStore(s)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var prevSnap, committed SidecarSettings
			_, err := casRepo.CompareAndSet(ctx, store.PlatformKVKeyAgentSidecarSettings, "agent-sidecar-settings", func(cur *store.KVConfigEntry) (string, bool, error) {
				var prev SidecarSettings
				if cur != nil && strings.TrimSpace(cur.Value) != "" {
					if uerr := json.Unmarshal([]byte(cur.Value), &prev); uerr != nil {
						return "", false, fmt.Errorf("反序列化最新 sidecar 设置失败，已中止写入: %w", uerr)
					}
				}
				next, perr := applyPolicy(prev, in)
				if perr != nil {
					return "", false, perr
				}
				raw, merr := json.Marshal(next)
				if merr != nil {
					return "", false, merr
				}
				prevSnap = prev
				committed = next
				return string(raw), true, nil
			})
			if err != nil {
				return SidecarSettings{}, SidecarSettings{}, err
			}
			s.data = committed
			s.haCacheValid = true
			s.haCachedAt = time.Now()
			s.haCachedRT = rt
			PublishInvalidate(ctx, topicAgentSidecar)
			return prevSnap, committed, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		val, found, err := store.GetKVJSON[SidecarSettings](ctx, rt.KV, store.PlatformKVKeyAgentSidecarSettings)
		cancel()
		if err != nil {
			return SidecarSettings{}, SidecarSettings{}, fmt.Errorf("读取最新 sidecar 设置失败，已中止写入: %w", err)
		}
		var prev SidecarSettings
		if found {
			prev = val
		}
		next, err := applyPolicy(prev, in)
		if err != nil {
			return SidecarSettings{}, SidecarSettings{}, err
		}
		if err := s.saveValueLocked(next); err != nil {
			return SidecarSettings{}, SidecarSettings{}, err
		}
		return prev, next, nil
	}
	if err := s.ensureLegacyBackupLocked(); err != nil {
		return SidecarSettings{}, SidecarSettings{}, err
	}
	prev := s.data
	next, err := applyPolicy(prev, in)
	if err != nil {
		return SidecarSettings{}, SidecarSettings{}, err
	}
	if err := s.saveValueLocked(next); err != nil {
		return SidecarSettings{}, SidecarSettings{}, err
	}
	return prev, next, nil
}

// RollbackSettingsIfVersion 在当前版本仍等于 expectedVersion 时执行 CAS 保护的补偿回滚（恢复 prev 字段并单调递增版本号）。
func (s *AgentSidecarSettingsStore) RollbackSettingsIfVersion(expectedVersion int64, prev SidecarSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	restored := prev
	restored.SettingsVersion = expectedVersion + 1
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		if casRepo, ok := rt.KV.(store.KVConfigCASRepository); ok {
			trackHAAgentSidecarStore(s)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err := casRepo.CompareAndSet(ctx, store.PlatformKVKeyAgentSidecarSettings, "agent-sidecar-settings-rollback", func(cur *store.KVConfigEntry) (string, bool, error) {
				var current SidecarSettings
				if cur != nil && strings.TrimSpace(cur.Value) != "" {
					if uerr := json.Unmarshal([]byte(cur.Value), &current); uerr != nil {
						return "", false, uerr
					}
				}
				if current.SettingsVersion != expectedVersion {
					return "", false, fmt.Errorf("%w (回滚期望版本 %d，当前版本 %d)", ErrSettingsVersionConflict, expectedVersion, current.SettingsVersion)
				}
				raw, merr := json.Marshal(restored)
				if merr != nil {
					return "", false, merr
				}
				return string(raw), true, nil
			})
			if err != nil {
				return err
			}
			s.data = restored
			s.haCacheValid = true
			s.haCachedAt = time.Now()
			s.haCachedRT = rt
			PublishInvalidate(ctx, topicAgentSidecar)
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		val, found, err := store.GetKVJSON[SidecarSettings](ctx, rt.KV, store.PlatformKVKeyAgentSidecarSettings)
		cancel()
		if err != nil {
			return err
		}
		var current SidecarSettings
		if found {
			current = val
		}
		if current.SettingsVersion != expectedVersion {
			return fmt.Errorf("%w (回滚期望版本 %d，当前版本 %d)", ErrSettingsVersionConflict, expectedVersion, current.SettingsVersion)
		}
		return s.saveValueLocked(restored)
	}
	if s.data.SettingsVersion != expectedVersion {
		return fmt.Errorf("%w (回滚期望版本 %d，当前版本 %d)", ErrSettingsVersionConflict, expectedVersion, s.data.SettingsVersion)
	}
	return s.saveValueLocked(restored)
}

// EffectiveAgentMaxTurns 返回生效的交互最大工具轮次（SidecarSettings > AgentConfig > 150）
func (s SidecarSettings) EffectiveAgentMaxTurns(cfg *config.AgentConfig) int {
	if s.AgentMaxTurns != nil && *s.AgentMaxTurns > 0 {
		return *s.AgentMaxTurns
	}
	if cfg != nil && cfg.AgentMaxTurns > 0 {
		return cfg.AgentMaxTurns
	}
	return config.AgentDefaultAgentMaxTurns
}

// EffectiveAlertMaxTurns 返回生效的告警分诊最大工具轮次（AgentConfig > 60）
func (s SidecarSettings) EffectiveAlertMaxTurns(cfg *config.AgentConfig) int {
	if cfg != nil && cfg.AlertMaxTurns > 0 {
		return cfg.AlertMaxTurns
	}
	return config.AgentDefaultAlertMaxTurns
}

// EffectiveMaxConcurrentSessions 返回生效的全局并发会话上限（SidecarSettings > AgentConfig > 12）
func (s SidecarSettings) EffectiveMaxConcurrentSessions(cfg *config.AgentConfig) int {
	if s.MaxConcurrentSessions != nil && *s.MaxConcurrentSessions > 0 {
		return *s.MaxConcurrentSessions
	}
	if cfg != nil && cfg.MaxConcurrentSessions > 0 {
		return cfg.MaxConcurrentSessions
	}
	return config.AgentDefaultMaxConcurrentSessions
}

// EffectivePerUserMaxConcurrent 返回生效的单用户并发会话上限（AgentConfig > 3）
func (s SidecarSettings) EffectivePerUserMaxConcurrent(cfg *config.AgentConfig) int {
	if cfg != nil && cfg.PerUserMaxConcurrent > 0 {
		return cfg.PerUserMaxConcurrent
	}
	return config.AgentDefaultPerUserMaxConcurrent
}

// EffectiveQueueTimeoutSec 返回生效的并发排队等待超时秒数（AgentConfig > 30）
func (s SidecarSettings) EffectiveQueueTimeoutSec(cfg *config.AgentConfig) int {
	if cfg != nil && cfg.QueueTimeoutSec > 0 {
		return cfg.QueueTimeoutSec
	}
	return config.AgentDefaultQueueTimeoutSec
}

// EffectiveStreamStallMs 返回生效的流停滞判定毫秒（SidecarSettings > AgentConfig > 180000）
func (s SidecarSettings) EffectiveStreamStallMs(cfg *config.AgentConfig) int {
	if s.StreamStallMs != nil && *s.StreamStallMs > 0 {
		return *s.StreamStallMs
	}
	if cfg != nil && cfg.StreamStallMs > 0 {
		return cfg.StreamStallMs
	}
	return config.AgentDefaultStreamStallMs
}

// EffectiveConfirmTimeoutMs 返回生效的工具确认超时毫秒（SidecarSettings > AgentConfig > 1800000）
func (s SidecarSettings) EffectiveConfirmTimeoutMs(cfg *config.AgentConfig) int {
	if s.ConfirmTimeoutMs != nil && *s.ConfirmTimeoutMs > 0 {
		return *s.ConfirmTimeoutMs
	}
	if cfg != nil && cfg.ToolConfirmTimeoutMs > 0 {
		return cfg.ToolConfirmTimeoutMs
	}
	return config.AgentDefaultToolConfirmTimeoutMs
}

// EffectiveSessionIdleTTLMs 返回生效的空闲会话回收毫秒（SidecarSettings > AgentConfig > 1800000）
func (s SidecarSettings) EffectiveSessionIdleTTLMs(cfg *config.AgentConfig) int {
	if s.SessionIdleTTLMs != nil && *s.SessionIdleTTLMs > 0 {
		return *s.SessionIdleTTLMs
	}
	if cfg != nil && cfg.SessionIdleTTLMs > 0 {
		return cfg.SessionIdleTTLMs
	}
	return config.AgentDefaultSessionIdleTTLMs
}

// EffectiveHostExecTier0Policy 返回生效的 host_exec Tier 0 审批策略（默认 auto_approve）。
func (s SidecarSettings) EffectiveHostExecTier0Policy() string {
	switch strings.TrimSpace(s.HostExecTier0Policy) {
	case HostExecTier0PolicySessionOnce:
		return HostExecTier0PolicySessionOnce
	case HostExecTier0PolicyAlwaysAsk:
		return HostExecTier0PolicyAlwaysAsk
	default:
		return HostExecTier0PolicyAutoApprove
	}
}

// EffectiveHostExecRequireNonRootForNormalUsers 返回是否对普通用户强制非 root 凭据（默认 false）。
func (s SidecarSettings) EffectiveHostExecRequireNonRootForNormalUsers() bool {
	return s.HostExecRequireNonRootForNormalUsers != nil && *s.HostExecRequireNonRootForNormalUsers
}

// EffectiveAgentHostExecTier0Policy 从全局 Agent SidecarSettings 读取生效的 Tier 0 审批策略（单一事实源）。
func EffectiveAgentHostExecTier0Policy() string {
	if Agent != nil && Agent.SidecarSettings != nil {
		return Agent.SidecarSettings.Get().EffectiveHostExecTier0Policy()
	}
	return HostExecTier0PolicyAutoApprove
}

// EffectiveAgentHostExecRequireNonRootForNormalUsers 从全局 Agent SidecarSettings 读取普通用户非 root 强制开关。
func EffectiveAgentHostExecRequireNonRootForNormalUsers() bool {
	if Agent != nil && Agent.SidecarSettings != nil {
		return Agent.SidecarSettings.Get().EffectiveHostExecRequireNonRootForNormalUsers()
	}
	return false
}
