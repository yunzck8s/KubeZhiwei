package config

import (
	"os"
	"strconv"
	"strings"
)

const (
	// DefaultAuditRetentionDays 审计日志（platform/host/agent）默认保留天数（90 天）
	DefaultAuditRetentionDays = 90
	// DefaultSystemSessionRetentionDays AI 系统会话（investigate/schedule）默认保留天数（30 天）
	DefaultSystemSessionRetentionDays = 30
)

// AuditConfig 审计日志与 AI 系统会话保留期配置（config.yaml 的 audit 段）
type AuditConfig struct {
	AuditRetentionDays         *int `yaml:"audit_retention_days"`
	SystemSessionRetentionDays *int `yaml:"system_session_retention_days"`
}

// EffectiveAuditRetentionDays 返回生效的审计日志保留天数（未配置默认 90；<= 0 表示禁用清理）
func (c AuditConfig) EffectiveAuditRetentionDays() int {
	if c.AuditRetentionDays == nil {
		return DefaultAuditRetentionDays
	}
	return *c.AuditRetentionDays
}

// EffectiveSystemSessionRetentionDays 返回生效的 AI 系统会话保留天数（未配置默认 30；<= 0 表示禁用清理）
func (c AuditConfig) EffectiveSystemSessionRetentionDays() int {
	if c.SystemSessionRetentionDays == nil {
		return DefaultSystemSessionRetentionDays
	}
	return *c.SystemSessionRetentionDays
}

func applyAuditDefaultsAndEnv(a *AuditConfig) {
	if a == nil {
		return
	}
	if a.AuditRetentionDays == nil {
		v := DefaultAuditRetentionDays
		a.AuditRetentionDays = &v
	}
	if a.SystemSessionRetentionDays == nil {
		v := DefaultSystemSessionRetentionDays
		a.SystemSessionRetentionDays = &v
	}
	if raw, ok := os.LookupEnv("KUBEA_AUDIT_RETENTION_DAYS"); ok {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			if days, err := strconv.Atoi(trimmed); err == nil {
				v := days
				a.AuditRetentionDays = &v
			}
		}
	}
	if raw, ok := os.LookupEnv("KUBEA_AGENT_SYSTEM_SESSION_RETENTION_DAYS"); ok {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			if days, err := strconv.Atoi(trimmed); err == nil {
				v := days
				a.SystemSessionRetentionDays = &v
			}
		}
	}
}
