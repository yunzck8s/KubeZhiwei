package config

import (
	"os"
	"strings"
	"time"
)

// AgentConfig AI agent（智能诊断）配置
type AgentConfig struct {
	// Enabled 总开关（MCP 端点与 BFF 接口均受其控制）
	Enabled bool `yaml:"enabled"`
	// MCPToken MCP 端点（/api/agent/mcp）的静态 Bearer 校验 token；环境变量 KUBEA_AGENT_MCP_TOKEN 可覆盖
	MCPToken string `yaml:"mcp_token"`
	// ToolResultMaxBytes 单工具结果体积预算（字节），超出截断；0 表示用默认值
	ToolResultMaxBytes int `yaml:"tool_result_max_bytes"`
	// SidecarURL Node sidecar（Claude Agent SDK 运行时）内网地址
	SidecarURL string `yaml:"sidecar_url"`
	// SidecarToken Go BFF 调 sidecar 的共享 token；环境变量 KUBEA_AGENT_SIDECAR_TOKEN 可覆盖
	SidecarToken string `yaml:"sidecar_token"`
	// LLMRouterBaseURL Go 内部零翻译 LLM 路由可被 sidecar 访问的基地址（留空自动推导本机或 PodIP:Port）
	LLMRouterBaseURL string `yaml:"llm_router_base_url"`
	// MaxConcurrentSessions 全局最大并发会话数
	MaxConcurrentSessions int `yaml:"max_concurrent_sessions"`
	// PerUserMaxConcurrent 单用户最大并发交互会话数
	PerUserMaxConcurrent int `yaml:"per_user_max_concurrent"`
	// QueueTimeoutSec 并发槽位排队等待超时（秒）
	QueueTimeoutSec int `yaml:"queue_timeout_sec"`
	// AgentMaxTurns 交互会话单轮默认最大工具轮次
	AgentMaxTurns int `yaml:"agent_max_turns"`
	// AlertMaxTurns 告警分诊单轮默认最大工具轮次
	AlertMaxTurns int `yaml:"alert_max_turns"`
	// StreamStallMs 模型流停滞判定超时（毫秒）
	StreamStallMs int `yaml:"stream_stall_ms"`
	// ToolConfirmTimeoutMs 工具审批等待超时（毫秒）
	ToolConfirmTimeoutMs int `yaml:"tool_confirm_timeout_ms"`
	// SessionIdleTTLMs 空闲会话回收时间（毫秒）
	SessionIdleTTLMs int `yaml:"session_idle_ttl_ms"`
	// SkillsDir 平台内置 runbook/skill 目录（随镜像发布，启动时同步进 SDK 的 user 级 skill 目录）
	SkillsDir string `yaml:"skills_dir"`
	// SkillsStateFile skill 启用状态持久化（只记停用名单）
	SkillsStateFile string `yaml:"skills_state_file"`
	// ProvidersFile provider registry 持久化 JSON 文件路径
	ProvidersFile string `yaml:"providers_file"`
	// SidecarSettingsFile sidecar 运行时参数（UI 可配）持久化 JSON 文件路径
	SidecarSettingsFile string `yaml:"sidecar_settings_file"`
	// SessionsFile 会话元数据持久化 JSON 文件路径
	SessionsFile string `yaml:"sessions_file"`
	// AuditFile 工具调用审计 JSONL 文件路径
	AuditFile string `yaml:"audit_file"`
	// InvestigateCooldown 同一告警自动诊断冷却期（如 30m），P2 用（已废弃，见 InvestigateNameCooldown）
	InvestigateCooldown string `yaml:"investigate_cooldown"`
	// InvestigateNameCooldown 同名告警（alertname 级）自动诊断冷却窗（如 2h）；
	// 留空回落 InvestigateCooldown，再兜底 AgentDefaultInvestigateNameCooldown
	InvestigateNameCooldown string `yaml:"investigate_name_cooldown"`
	// InvestigateReportsFile 告警分诊报告持久化 JSON 文件路径（P2）
	InvestigateReportsFile string `yaml:"investigate_reports_file"`
	// InvestigateReportRetention 分诊报告保留时长（如 720h=30 天），超时自动清理；另有 500 份容量上限
	InvestigateReportRetention string `yaml:"investigate_report_retention"`
	// SchedulesFile AI 定时任务定义持久化 JSON 文件路径
	SchedulesFile string `yaml:"schedules_file"`
	// ScheduleRunsFile AI 定时任务运行历史持久化 JSON 文件路径
	ScheduleRunsFile string `yaml:"schedule_runs_file"`
}

const (
	// AgentDefaultToolResultMaxBytes 单工具结果默认预算 8KB
	AgentDefaultToolResultMaxBytes = 8192
	// AgentDefaultMaxConcurrentSessions 默认全局并发会话上限
	AgentDefaultMaxConcurrentSessions = 12
	// AgentDefaultPerUserMaxConcurrent 默认单用户并发会话上限
	AgentDefaultPerUserMaxConcurrent = 3
	// AgentDefaultQueueTimeoutSec 默认并发槽位排队等待超时（秒）
	AgentDefaultQueueTimeoutSec = 30
	// AgentDefaultAgentMaxTurns 默认交互会话最大工具轮次
	AgentDefaultAgentMaxTurns = 150
	// AgentDefaultAlertMaxTurns 默认告警分诊最大工具轮次
	AgentDefaultAlertMaxTurns = 60
	// AgentDefaultStreamStallMs 默认流停滞超时（毫秒）
	AgentDefaultStreamStallMs = 180000
	// AgentDefaultToolConfirmTimeoutMs 默认工具确认超时（毫秒）
	AgentDefaultToolConfirmTimeoutMs = 1800000
	// AgentDefaultSessionIdleTTLMs 默认空闲会话回收时间（毫秒）
	AgentDefaultSessionIdleTTLMs = 1800000
	// AgentDefaultSkillsDir 默认内置 skill 目录
	AgentDefaultSkillsDir = "./skills"
	// AgentDefaultSkillsStateFile 默认 skill 启用状态文件
	AgentDefaultSkillsStateFile = "./data/agent_skills.json"
	// AgentDefaultProvidersFile 默认 provider 持久化文件
	AgentDefaultProvidersFile = "./data/agent_providers.json"
	// AgentDefaultSidecarSettingsFile 默认 sidecar 运行时参数持久化文件
	AgentDefaultSidecarSettingsFile = "./data/agent_sidecar_settings.json"
	// AgentDefaultSessionsFile 默认会话元数据文件
	AgentDefaultSessionsFile = "./data/agent_sessions.json"
	// AgentDefaultAuditFile 默认审计文件
	AgentDefaultAuditFile = "./data/agent_audit.jsonl"
	// AgentDefaultInvestigateReportsFile 默认告警分诊报告文件
	AgentDefaultInvestigateReportsFile = "./data/agent_alert_reports.json"
	// AgentDefaultSchedulesFile 默认 AI 定时任务文件
	AgentDefaultSchedulesFile = "./data/agent_schedules.json"
	// AgentDefaultScheduleRunsFile 默认 AI 定时任务运行历史文件
	AgentDefaultScheduleRunsFile = "./data/agent_schedule_runs.json"
	// AgentDefaultInvestigateCooldown 默认自动分诊冷却期（config 未配置时）
	AgentDefaultInvestigateCooldown = 30 * time.Minute
	// AgentDefaultInvestigateNameCooldown 默认同名告警自动诊断冷却窗（2 小时）
	AgentDefaultInvestigateNameCooldown = 2 * time.Hour
	// AgentDefaultInvestigateReportRetention 默认分诊报告保留时长（30 天）
	AgentDefaultInvestigateReportRetention = 30 * 24 * time.Hour
)

// ApplyAgentDefaults 兜底默认值（调用方未走 LoadConfig 时也安全）
func ApplyAgentDefaults(cfg *AgentConfig) {
	if cfg == nil {
		return
	}
	if cfg.LLMRouterBaseURL == "" {
		if v := strings.TrimSpace(os.Getenv("KUBEA_AGENT_LLM_ROUTER_BASE_URL")); v != "" {
			cfg.LLMRouterBaseURL = strings.TrimRight(v, "/")
		}
	}
	if cfg.MaxConcurrentSessions <= 0 {
		cfg.MaxConcurrentSessions = AgentDefaultMaxConcurrentSessions
	}
	if cfg.PerUserMaxConcurrent <= 0 {
		cfg.PerUserMaxConcurrent = AgentDefaultPerUserMaxConcurrent
	}
	if cfg.QueueTimeoutSec <= 0 {
		cfg.QueueTimeoutSec = AgentDefaultQueueTimeoutSec
	}
	if cfg.AgentMaxTurns <= 0 {
		cfg.AgentMaxTurns = AgentDefaultAgentMaxTurns
	}
	if cfg.AlertMaxTurns <= 0 {
		cfg.AlertMaxTurns = AgentDefaultAlertMaxTurns
	}
	if cfg.StreamStallMs <= 0 {
		cfg.StreamStallMs = AgentDefaultStreamStallMs
	}
	if cfg.ToolConfirmTimeoutMs <= 0 {
		cfg.ToolConfirmTimeoutMs = AgentDefaultToolConfirmTimeoutMs
	}
	if cfg.SessionIdleTTLMs <= 0 {
		cfg.SessionIdleTTLMs = AgentDefaultSessionIdleTTLMs
	}
	if cfg.ToolResultMaxBytes <= 0 {
		cfg.ToolResultMaxBytes = AgentDefaultToolResultMaxBytes
	}
	if cfg.SkillsDir == "" {
		cfg.SkillsDir = AgentDefaultSkillsDir
	}
	if cfg.SkillsStateFile == "" {
		cfg.SkillsStateFile = AgentDefaultSkillsStateFile
	}
	if cfg.ProvidersFile == "" {
		cfg.ProvidersFile = AgentDefaultProvidersFile
	}
	if cfg.SidecarSettingsFile == "" {
		cfg.SidecarSettingsFile = AgentDefaultSidecarSettingsFile
	}
	if cfg.SessionsFile == "" {
		cfg.SessionsFile = AgentDefaultSessionsFile
	}
	if cfg.AuditFile == "" {
		cfg.AuditFile = AgentDefaultAuditFile
	}
	if cfg.InvestigateReportsFile == "" {
		cfg.InvestigateReportsFile = AgentDefaultInvestigateReportsFile
	}
	if cfg.SchedulesFile == "" {
		cfg.SchedulesFile = AgentDefaultSchedulesFile
	}
	if cfg.ScheduleRunsFile == "" {
		cfg.ScheduleRunsFile = AgentDefaultScheduleRunsFile
	}
}
