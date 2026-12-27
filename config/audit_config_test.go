package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAuditConfig_DefaultsAndEnvOverrides(t *testing.T) {
	// Zero-value AppConfig falls back to 90 / 30 defaults
	var zero AppConfig
	if got := zero.Audit.EffectiveAuditRetentionDays(); got != 90 {
		t.Fatalf("EffectiveAuditRetentionDays() = %d, want 90", got)
	}
	if got := zero.Audit.EffectiveSystemSessionRetentionDays(); got != 30 {
		t.Fatalf("EffectiveSystemSessionRetentionDays() = %d, want 30", got)
	}

	// ApplyHARBACDefaultsAndEnv populates defaults
	cfg := &AppConfig{}
	ApplyHARBACDefaultsAndEnv(cfg)
	if cfg.Audit.EffectiveAuditRetentionDays() != 90 || cfg.Audit.EffectiveSystemSessionRetentionDays() != 30 {
		t.Fatalf("unexpected defaults after ApplyHARBACDefaultsAndEnv: audit=%d sess=%d",
			cfg.Audit.EffectiveAuditRetentionDays(), cfg.Audit.EffectiveSystemSessionRetentionDays())
	}

	// Env overrides including 0 and negative values disable pruning
	t.Setenv("KUBEA_AUDIT_RETENTION_DAYS", "0")
	t.Setenv("KUBEA_AGENT_SYSTEM_SESSION_RETENTION_DAYS", "-1")
	cfgDisabled := &AppConfig{}
	ApplyHARBACDefaultsAndEnv(cfgDisabled)
	if cfgDisabled.Audit.EffectiveAuditRetentionDays() != 0 {
		t.Fatalf("expected KUBEA_AUDIT_RETENTION_DAYS=0 to override default, got %d", cfgDisabled.Audit.EffectiveAuditRetentionDays())
	}
	if cfgDisabled.Audit.EffectiveSystemSessionRetentionDays() != -1 {
		t.Fatalf("expected KUBEA_AGENT_SYSTEM_SESSION_RETENTION_DAYS=-1 to override default, got %d", cfgDisabled.Audit.EffectiveSystemSessionRetentionDays())
	}
}

func TestAuditConfig_YAMLAndEnvPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yamlContent := `client:
  - wechat
notifiers:
  wechat:
    webhook_url: "https://example.com/hook"
audit:
  audit_retention_days: 0
  system_session_retention_days: 14
`
	if err := os.WriteFile(path, []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.Audit.EffectiveAuditRetentionDays() != 0 {
		t.Fatalf("YAML audit_retention_days=0 must be preserved (disabled), got %d", cfg.Audit.EffectiveAuditRetentionDays())
	}
	if cfg.Audit.EffectiveSystemSessionRetentionDays() != 14 {
		t.Fatalf("YAML system_session_retention_days = %d, want 14", cfg.Audit.EffectiveSystemSessionRetentionDays())
	}

	t.Setenv("KUBEA_AUDIT_RETENTION_DAYS", "180")
	t.Setenv("KUBEA_AGENT_SYSTEM_SESSION_RETENTION_DAYS", "45")
	cfgEnv, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig with env failed: %v", err)
	}
	if cfgEnv.Audit.EffectiveAuditRetentionDays() != 180 || cfgEnv.Audit.EffectiveSystemSessionRetentionDays() != 45 {
		t.Fatalf("env should beat YAML: audit=%d sess=%d",
			cfgEnv.Audit.EffectiveAuditRetentionDays(), cfgEnv.Audit.EffectiveSystemSessionRetentionDays())
	}
}
