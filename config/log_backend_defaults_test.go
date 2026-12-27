package config

import "testing"

func TestApplyLogOOMAutoDumpDefaults_FillsFixedLokiAddresses(t *testing.T) {
	cfg := &LogOOMAutoDumpConfig{Enabled: true}
	ApplyLogOOMAutoDumpDefaults(cfg)

	if cfg.Backends.LokiStandalone.Endpoint != DefaultLokiStandaloneEndpoint {
		t.Fatalf("standalone endpoint = %q, want %q",
			cfg.Backends.LokiStandalone.Endpoint, DefaultLokiStandaloneEndpoint)
	}
	if cfg.Backends.LokiCluster.Endpoint != DefaultLokiClusterEndpoint {
		t.Fatalf("cluster endpoint = %q, want %q",
			cfg.Backends.LokiCluster.Endpoint, DefaultLokiClusterEndpoint)
	}
	if cfg.Backends.LokiCluster.TenantID != DefaultLokiClusterTenantID {
		t.Fatalf("cluster tenant = %q, want %q",
			cfg.Backends.LokiCluster.TenantID, DefaultLokiClusterTenantID)
	}
	if cfg.Backends.VLogCluster.Endpoint != DefaultVLogClusterEndpoint {
		t.Fatalf("vlog endpoint = %q, want %q", cfg.Backends.VLogCluster.Endpoint, DefaultVLogClusterEndpoint)
	}
	if cfg.AutoTrigger.DefaultCluster != DefaultAutoTriggerCluster {
		t.Fatalf("default cluster = %q, want %q",
			cfg.AutoTrigger.DefaultCluster, DefaultAutoTriggerCluster)
	}
	if !cfg.UseBackendDetection() {
		t.Fatal("after defaults, UseBackendDetection should be true")
	}
}

func TestApplyLogOOMAutoDumpDefaults_DoesNotOverrideExplicit(t *testing.T) {
	cfg := &LogOOMAutoDumpConfig{
		Backends: LogBackendsConfig{
			LokiStandalone: LogBackendEndpointConfig{
				Endpoint: "http://custom-standalone:3100",
				Timeout:  15,
			},
			LokiCluster: LogBackendEndpointConfig{
				Endpoint: "http://custom-cluster:3100",
				Timeout:  20,
				TenantID: "custom-tenant",
			},
		},
		AutoTrigger: AutoTriggerConfig{DefaultCluster: "PROD-1"},
	}
	ApplyLogOOMAutoDumpDefaults(cfg)

	if cfg.Backends.LokiStandalone.Endpoint != "http://custom-standalone:3100" {
		t.Fatalf("standalone overridden: %q", cfg.Backends.LokiStandalone.Endpoint)
	}
	if cfg.Backends.LokiCluster.TenantID != "custom-tenant" {
		t.Fatalf("tenant overridden: %q", cfg.Backends.LokiCluster.TenantID)
	}
	if cfg.AutoTrigger.DefaultCluster != "PROD-1" {
		t.Fatalf("cluster overridden: %q", cfg.AutoTrigger.DefaultCluster)
	}
	if cfg.Backends.LokiStandalone.Timeout != 15 {
		t.Fatalf("timeout overridden: %d", cfg.Backends.LokiStandalone.Timeout)
	}
}

func TestApplyLogOOMAutoDumpDefaults_AlwaysExcludesKubea(t *testing.T) {
	// 未配置排除列表：kubea 应被默认排除
	cfg := &LogOOMAutoDumpConfig{Enabled: true}
	ApplyLogOOMAutoDumpDefaults(cfg)
	if len(cfg.Query.ExcludeApps) != 1 || cfg.Query.ExcludeApps[0] != "kubea" {
		t.Fatalf("ExcludeApps = %v, want [kubea]", cfg.Query.ExcludeApps)
	}

	// 配置了其他应用但漏掉 kubea：应补上且不重复
	cfg = &LogOOMAutoDumpConfig{Query: OOMQueryConfig{ExcludeApps: []string{"foo", "kubea"}}}
	ApplyLogOOMAutoDumpDefaults(cfg)
	if len(cfg.Query.ExcludeApps) != 2 {
		t.Fatalf("ExcludeApps = %v, want [foo kubea]", cfg.Query.ExcludeApps)
	}

	cfg = &LogOOMAutoDumpConfig{Query: OOMQueryConfig{ExcludeApps: []string{"foo"}}}
	ApplyLogOOMAutoDumpDefaults(cfg)
	if len(cfg.Query.ExcludeApps) != 2 || cfg.Query.ExcludeApps[1] != "kubea" {
		t.Fatalf("ExcludeApps = %v, want [foo kubea]", cfg.Query.ExcludeApps)
	}
}

func TestApplyLogOOMAutoDumpDefaults_TriggerModeAndWebhookDefaults(t *testing.T) {
	cfg := &LogOOMAutoDumpConfig{Enabled: true}
	ApplyLogOOMAutoDumpDefaults(cfg)

	if cfg.TriggerMode != OOMTriggerModeHybrid {
		t.Fatalf("TriggerMode = %q, want %q", cfg.TriggerMode, OOMTriggerModeHybrid)
	}
	if !cfg.NeedsLogPolling() {
		t.Fatal("hybrid mode should require log polling for legacy pods")
	}
	if !cfg.WebhookEnabled() {
		t.Fatal("hybrid mode should enable webhook by default")
	}
	if cfg.Webhook.WebhookConfigName != DefaultOOMWebhookConfigName {
		t.Fatalf("WebhookConfigName = %q, want %q", cfg.Webhook.WebhookConfigName, DefaultOOMWebhookConfigName)
	}
	wantCallback := "http://kubea-service.default.svc:19191/oom-hook"
	if cfg.Webhook.CallbackURL != wantCallback {
		t.Fatalf("CallbackURL = %q, want %q", cfg.Webhook.CallbackURL, wantCallback)
	}

	cfgHook := &LogOOMAutoDumpConfig{Enabled: true, TriggerMode: "HOOK"}
	ApplyLogOOMAutoDumpDefaults(cfgHook)
	if cfgHook.TriggerMode != OOMTriggerModeHook || cfgHook.NeedsLogPolling() || !cfgHook.WebhookEnabled() {
		t.Fatalf("hook mode mismatch: mode=%q poll=%v webhook=%v",
			cfgHook.TriggerMode, cfgHook.NeedsLogPolling(), cfgHook.WebhookEnabled())
	}

	cfgLog := &LogOOMAutoDumpConfig{Enabled: true, TriggerMode: "log"}
	ApplyLogOOMAutoDumpDefaults(cfgLog)
	if cfgLog.TriggerMode != OOMTriggerModeLog || !cfgLog.NeedsLogPolling() || cfgLog.WebhookEnabled() {
		t.Fatalf("log mode mismatch: mode=%q poll=%v webhook=%v",
			cfgLog.TriggerMode, cfgLog.NeedsLogPolling(), cfgLog.WebhookEnabled())
	}
}
