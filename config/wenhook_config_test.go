package config

import (
	"os"
	"reflect"
	"testing"
)

func TestNotifierConfigURLs(t *testing.T) {
	tests := []struct {
		name string
		nc   NotifierConfig
		want []string
	}{
		{"仅单个", NotifierConfig{WebhookURL: "a"}, []string{"a"}},
		{"仅数组", NotifierConfig{WebhookURLs: []string{"a", "b"}}, []string{"a", "b"}},
		{"合并", NotifierConfig{WebhookURL: "a", WebhookURLs: []string{"b"}}, []string{"a", "b"}},
		{"去重", NotifierConfig{WebhookURL: "a", WebhookURLs: []string{"a", "b"}}, []string{"a", "b"}},
		{"去空白与空段", NotifierConfig{WebhookURL: " ", WebhookURLs: []string{" b ", ""}}, []string{"b"}},
		{"全空", NotifierConfig{}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.nc.URLs()
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("URLs() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSplitWebhookURLs(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want []string
	}{
		{"单个", "a", []string{"a"}},
		{"多个", "a,b,c", []string{"a", "b", "c"}},
		{"含空格", " a , b ", []string{"a", "b"}},
		{"含空段", "a,,b,", []string{"a", "b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := splitWebhookURLs(tt.raw)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("splitWebhookURLs(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestApplyEnvOverridesWechatMultiURL(t *testing.T) {
	t.Setenv("WECHAT_WEBHOOK_URL", "x,y")
	cfg := &AppConfig{
		Notifiers: map[string]NotifierConfig{
			"wechat": {WebhookURL: "old"},
		},
	}
	applyEnvOverrides(cfg)
	got := cfg.Notifiers["wechat"].URLs()
	want := []string{"x", "y"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("env 覆盖后 URLs() = %v, want %v", got, want)
	}
}

func TestLoadConfigAcceptsWebhookURLsOnly(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/config.yaml"
	content := `client:
  - wechat
notifiers:
  wechat:
    webhook_urls:
      - "https://example.com/a"
      - "https://example.com/b"
`
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig 失败: %v", err)
	}
	if got := cfg.Notifiers["wechat"].URLs(); len(got) != 2 {
		t.Errorf("URLs() = %v, want 2 个", got)
	}
}

func TestLoadConfigAcceptsLegacyWebhookURL(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/config.yaml"
	content := `client:
  - wechat
notifiers:
  wechat:
    webhook_url: "https://example.com/old"
`
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig 失败: %v", err)
	}
	got := cfg.Notifiers["wechat"].URLs()
	want := []string{"https://example.com/old"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("旧 webhook_url 兼容: URLs() = %v, want %v", got, want)
	}
}

func TestLoadConfigDropsBlankDomainAllowlistEntries(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/config.yaml"
	content := `client:
  - wechat
notifiers:
  wechat:
    webhook_url: "https://example.com/x"
monitor:
  domain_allowlist:
    - ""
    - "  "
    - "example.com"
`
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig 失败: %v", err)
	}
	want := []string{"example.com"}
	if !reflect.DeepEqual(cfg.Monitor.DomainAllowlist, want) {
		t.Errorf("DomainAllowlist = %v, want %v（空白条目应被剔除）", cfg.Monitor.DomainAllowlist, want)
	}
}

func TestShouldSendSLAAlertAllowsInfoP3WhileRespectingNameExclude(t *testing.T) {
	cfg := &AppConfig{
		Filter: AlertFilter{
			AlertName: AlertNameFilter{
				// 即使为外部 Prometheus Webhook 配置了按名 include 白名单，内置 8 条 SLA 告警也绝不能被静默丢弃
				Include: []string{"HighCPU*", "*Memory*"},
				Exclude: []string{"Watchdog", "静音接口*"},
			},
			Severity: SeverityFilter{
				Exclude: []string{"info"},
			},
		},
	}

	// 通用 Alertmanager 过滤仍屏蔽未命中 include 的告警以及 info 级别
	if cfg.ShouldSendAlert("接口P95错误率超标(P1)", "critical") {
		t.Error("通用 ShouldSendAlert 在配置 alert_name.include 时不应放行未匹配的外部告警")
	}
	if cfg.ShouldSendAlert("HighCPUUsage", "info") {
		t.Error("通用 ShouldSendAlert 在配置 exclude=[info] 时不应放行 info")
	}

	// SLA 专属过滤放行全部 8 条内置 SLA 告警（含 severity=info 的 P3）
	slaAlerts := []struct {
		name string
		sev  string
	}{
		{"接口P95错误率超标(P1)", "critical"},
		{"接口P95错误率超标(P2)", "warning"},
		{"接口P99错误率超标", "info"},
		{"接口P95延迟波动超标", "critical"},
		{"服务P99错误率超标", "critical"},
		{"服务P95延迟波动超标", "critical"},
		{"接口客户端取消率超标", "info"},
		{"服务客户端取消率超标", "info"},
	}
	for _, tc := range slaAlerts {
		if !cfg.ShouldSendSLAAlert(tc.name, tc.sev) {
			t.Errorf("ShouldSendSLAAlert 应放行内置 SLA 告警 %s (%s)", tc.name, tc.sev)
		}
	}

	// 但显式按告警名称 exclude 的规则依然生效
	if cfg.ShouldSendSLAAlert("静音接口告警", "info") {
		t.Error("ShouldSendSLAAlert 应遵守 alert_name.exclude 规则")
	}
	cfg.Filter.AlertName.Exclude = append(cfg.Filter.AlertName.Exclude, "*客户端取消率超标")
	for _, name := range []string{"接口客户端取消率超标", "服务客户端取消率超标"} {
		if cfg.ShouldSendSLAAlert(name, "info") {
			t.Errorf("取消率规则也必须遵守显式名称排除: %s", name)
		}
	}
}

func TestConfigMonitorYAMLAllowsAllSLAAlerts(t *testing.T) {
	cfg, err := LoadConfig("../config-monitor.yaml")
	if err != nil {
		t.Fatalf("加载 config-monitor.yaml 失败: %v", err)
	}
	for _, tc := range []struct {
		name string
		sev  string
	}{
		{"接口P95错误率超标(P1)", "critical"},
		{"接口P95错误率超标(P2)", "warning"},
		{"接口P99错误率超标", "info"},
		{"接口P95延迟波动超标", "critical"},
		{"服务P99错误率超标", "critical"},
		{"服务P95延迟波动超标", "critical"},
		{"接口客户端取消率超标", "info"},
		{"服务客户端取消率超标", "info"},
	} {
		if !cfg.ShouldSendSLAAlert(tc.name, tc.sev) {
			t.Errorf("config-monitor.yaml 下内置 SLA 告警 %s (%s) 被误拦截", tc.name, tc.sev)
		}
	}
}

func TestMetricsBackendConfigDefaultsAndOverrides(t *testing.T) {
	var m MetricsBackendConfig
	m.ApplyMetricsBackendDefaults()

	if m.Backends.Prometheus.Endpoint != DefaultPrometheusEndpoint {
		t.Fatalf("Prometheus 默认 Endpoint 不符: got %s, want %s", m.Backends.Prometheus.Endpoint, DefaultPrometheusEndpoint)
	}
	if m.Backends.Prometheus.AlertmanagerURL != DefaultAlertmanagerPrometheusEndpoint {
		t.Fatalf("Prometheus 默认 AlertmanagerURL 不符: got %s, want %s", m.Backends.Prometheus.AlertmanagerURL, DefaultAlertmanagerPrometheusEndpoint)
	}
	if m.Backends.VMPrometheus.Endpoint != DefaultVMPrometheusEndpoint || m.Backends.VMPrometheus.TenantID != DefaultVMSelectTenantID {
		t.Fatalf("VMPrometheus 默认配置不符: %+v", m.Backends.VMPrometheus)
	}
	if m.Backends.VMPrometheus.AlertmanagerURL != DefaultAlertmanagerVMPrometheusEndpoint {
		t.Fatalf("VMPrometheus 默认 AlertmanagerURL 不符: got %s", m.Backends.VMPrometheus.AlertmanagerURL)
	}
	if m.Backends.VMKS.Endpoint != DefaultVMKSEndpoint || m.Backends.VMKS.TenantID != DefaultVMSelectTenantID {
		t.Fatalf("VMKS 默认配置不符: %+v", m.Backends.VMKS)
	}
	if m.Backends.VMKS.AlertmanagerURL != DefaultAlertmanagerVMKSEndpoint {
		t.Fatalf("VMKS 默认 AlertmanagerURL 不符: got %s", m.Backends.VMKS.AlertmanagerURL)
	}

	// 验证环境变量覆盖
	origForce := MetricsBackendForce
	origEP := VMSelectEndpoint
	defer func() {
		MetricsBackendForce = origForce
		VMSelectEndpoint = origEP
	}()

	t.Setenv("METRICS_BACKEND_FORCE", "prometheus")
	t.Setenv("ALERTMANAGER_API_URL", "http://custom-am.monitoring:9093")
	cfg := &AppConfig{}
	applyEnvOverrides(cfg)
	if cfg.Metrics.ForceBackend != "prometheus" || MetricsBackendForce != "prometheus" {
		t.Fatalf("METRICS_BACKEND_FORCE 覆盖失败: cfg=%q global=%q", cfg.Metrics.ForceBackend, MetricsBackendForce)
	}
	if !IsExplicitAlertmanagerURL(cfg.Alertmanager.APIURL) {
		t.Fatalf("自定义 ALERTMANAGER_API_URL 应识别为显式地址: %q", cfg.Alertmanager.APIURL)
	}
	if IsExplicitAlertmanagerURL("") || IsExplicitAlertmanagerURL("auto") || IsExplicitAlertmanagerURL("off") {
		t.Fatal("空串、auto、off 不应识别为显式 Alertmanager URL")
	}

	t.Setenv("VMSELECT_ENDPOINT", "")
	VMSelectEndpoint = DefaultLegacyVMSelectEndpoint
	if HasExplicitVMSelectEndpoint() {
		t.Fatal("未设置 VMSELECT_ENDPOINT 环境变量且处于默认常量时不应视为显式覆盖")
	}
	VMSelectEndpoint = "http://127.0.0.1:18481"
	if !HasExplicitVMSelectEndpoint() {
		t.Fatal("代码/单测直接覆写 VMSelectEndpoint 时应视为显式覆盖")
	}
}

func TestGrafanaConfigDefaultsAndOverrides(t *testing.T) {
	var g GrafanaConfig
	g.ApplyGrafanaDefaults()

	if g.TimeoutSeconds != DefaultGrafanaTimeout {
		t.Fatalf("默认 TimeoutSeconds 不符: got %d, want %d", g.TimeoutSeconds, DefaultGrafanaTimeout)
	}
	if g.Backends.PromGrafana.Endpoint != DefaultPromGrafanaEndpoint || g.Backends.PromGrafana.Timeout != DefaultGrafanaTimeout {
		t.Fatalf("PromGrafana 默认配置不符: %+v", g.Backends.PromGrafana)
	}
	if g.Backends.VMGrafana.Endpoint != DefaultVMGrafanaEndpoint || g.Backends.VMGrafana.Timeout != DefaultGrafanaTimeout {
		t.Fatalf("VMGrafana 默认配置不符: %+v", g.Backends.VMGrafana)
	}
	if g.Backends.VMKSGrafana.Endpoint != DefaultVMKSGrafanaEndpoint || g.Backends.VMKSGrafana.Timeout != DefaultGrafanaTimeout {
		t.Fatalf("VMKSGrafana 默认配置不符: %+v", g.Backends.VMKSGrafana)
	}

	origForce := GrafanaBackendForce
	origEndpoint := GrafanaEndpoint
	origExtURL := GrafanaExternalURL
	defer func() {
		GrafanaBackendForce = origForce
		GrafanaEndpoint = origEndpoint
		GrafanaExternalURL = origExtURL
	}()

	GrafanaEndpoint = ""
	if HasExplicitGrafanaEndpoint() {
		t.Fatal("空 GrafanaEndpoint 不应识别为显式配置")
	}
	GrafanaEndpoint = "auto"
	if HasExplicitGrafanaEndpoint() {
		t.Fatal("auto 不应识别为显式 GrafanaEndpoint")
	}

	t.Setenv("GRAFANA_BACKEND_FORCE", "vmks_grafana")
	t.Setenv("GRAFANA_ENDPOINT", "http://127.0.0.1:30090")
	t.Setenv("GRAFANA_EXTERNAL_URL", "http://10.0.0.82:30090")
	t.Setenv("PROM_GRAFANA_ENDPOINT", "http://custom-prom-grafana:80")
	t.Setenv("VM_GRAFANA_ENDPOINT", "http://custom-vm-grafana:80")
	t.Setenv("VMKS_GRAFANA_ENDPOINT", "http://custom-vmks-grafana:80")
	t.Setenv("GRAFANA_USER", "viewer")
	t.Setenv("GRAFANA_PASSWORD", "test-pwd")
	t.Setenv("GRAFANA_API_TOKEN", "glsa_test_token")
	t.Setenv("GRAFANA_TIMEOUT", "25")

	cfg := &AppConfig{}
	applyEnvOverrides(cfg)

	if cfg.Grafana.ForceBackend != "vmks_grafana" || GrafanaBackendForce != "vmks_grafana" {
		t.Fatalf("GRAFANA_BACKEND_FORCE 覆盖失败: cfg=%q global=%q", cfg.Grafana.ForceBackend, GrafanaBackendForce)
	}
	if cfg.Grafana.Endpoint != "http://127.0.0.1:30090" || !HasExplicitGrafanaEndpoint() {
		t.Fatalf("GRAFANA_ENDPOINT 覆盖失败: cfg=%q global=%q", cfg.Grafana.Endpoint, GrafanaEndpoint)
	}
	if cfg.Grafana.ExternalURL != "http://10.0.0.82:30090" || GrafanaExternalURL != "http://10.0.0.82:30090" {
		t.Fatalf("GRAFANA_EXTERNAL_URL 覆盖失败: cfg=%q global=%q", cfg.Grafana.ExternalURL, GrafanaExternalURL)
	}
	if cfg.Grafana.Backends.PromGrafana.Endpoint != "http://custom-prom-grafana:80" ||
		cfg.Grafana.Backends.VMGrafana.Endpoint != "http://custom-vm-grafana:80" ||
		cfg.Grafana.Backends.VMKSGrafana.Endpoint != "http://custom-vmks-grafana:80" {
		t.Fatalf("分后端 Grafana Endpoint 覆盖失败: %+v", cfg.Grafana.Backends)
	}
	if cfg.Grafana.Username != "viewer" || cfg.Grafana.Password != "test-pwd" || cfg.Grafana.APIToken != "glsa_test_token" {
		t.Fatalf("Grafana 认证环境变量覆盖失败")
	}
	if cfg.Grafana.TimeoutSeconds != 25 {
		t.Fatalf("GRAFANA_TIMEOUT 覆盖失败: got %d, want 25", cfg.Grafana.TimeoutSeconds)
	}
}

func TestApmConfigDefaultsAndOverrides(t *testing.T) {
	var c ApmConfig
	c.ApplyApmDefaults()

	if c.TimeoutSeconds != DefaultApmTimeout {
		t.Fatalf("默认 TimeoutSeconds 不符: got %d, want %d", c.TimeoutSeconds, DefaultApmTimeout)
	}
	if c.ProfileTTLSeconds != DefaultApmProfileTTLSeconds {
		t.Fatalf("默认 ProfileTTLSeconds 不符: got %d, want %d", c.ProfileTTLSeconds, DefaultApmProfileTTLSeconds)
	}

	origCH := ApmClickHouseAddr
	origDB := ApmClickHouseDatabase
	origMetrics := ApmMetricsEndpoint
	defer func() {
		ApmClickHouseAddr = origCH
		ApmClickHouseDatabase = origDB
		ApmMetricsEndpoint = origMetrics
	}()

	ApmClickHouseAddr = ""
	if HasExplicitApmClickHouseAddr() {
		t.Fatal("空 ApmClickHouseAddr 不应识别为显式配置")
	}
	ApmClickHouseAddr = "auto"
	if HasExplicitApmClickHouseAddr() {
		t.Fatal("auto 不应识别为显式 ApmClickHouseAddr")
	}
	ApmMetricsEndpoint = "auto"
	if HasExplicitApmMetricsEndpoint() {
		t.Fatal("auto 不应识别为显式 ApmMetricsEndpoint")
	}

	t.Setenv("APM_CLICKHOUSE_ADDR", "coroot-clickhouse.coroot:9000")
	t.Setenv("APM_CLICKHOUSE_DATABASE", "coroot_8e40m1yv")
	t.Setenv("APM_CLICKHOUSE_USER", "default")
	t.Setenv("APM_CLICKHOUSE_PASSWORD", "mock-ch-pass-123")
	t.Setenv("APM_METRICS_ENDPOINT", "http://vmselect.vmks:8481/select/0/prometheus")
	t.Setenv("APM_COLLECTOR_TOKEN", "collector_secret_tok")
	t.Setenv("APM_PROFILE_TTL_SECONDS", "259200")
	t.Setenv("APM_TIMEOUT", "20")

	cfg := &AppConfig{}
	applyEnvOverrides(cfg)

	if cfg.Apm.ClickHouseAddr != "coroot-clickhouse.coroot:9000" || !HasExplicitApmClickHouseAddr() {
		t.Fatalf("APM_CLICKHOUSE_ADDR 覆盖失败: cfg=%q global=%q", cfg.Apm.ClickHouseAddr, ApmClickHouseAddr)
	}
	if cfg.Apm.ClickHouseDatabase != "coroot_8e40m1yv" || ApmClickHouseDatabase != "coroot_8e40m1yv" {
		t.Fatalf("APM_CLICKHOUSE_DATABASE 覆盖失败: cfg=%q global=%q", cfg.Apm.ClickHouseDatabase, ApmClickHouseDatabase)
	}
	if cfg.Apm.ClickHouseUser != "default" || cfg.Apm.ClickHousePassword != "mock-ch-pass-123" {
		t.Fatalf("APM ClickHouse 认证环境变量覆盖失败")
	}
	if cfg.Apm.MetricsEndpoint != "http://vmselect.vmks:8481/select/0/prometheus" || !HasExplicitApmMetricsEndpoint() {
		t.Fatalf("APM_METRICS_ENDPOINT 覆盖失败: cfg=%q global=%q", cfg.Apm.MetricsEndpoint, ApmMetricsEndpoint)
	}
	if cfg.Apm.CollectorToken != "collector_secret_tok" {
		t.Fatalf("APM_COLLECTOR_TOKEN 覆盖失败: got %q", cfg.Apm.CollectorToken)
	}
	if cfg.Apm.ProfileTTLSeconds != 259200 {
		t.Fatalf("APM_PROFILE_TTL_SECONDS 覆盖失败: got %d, want 259200", cfg.Apm.ProfileTTLSeconds)
	}
	if cfg.Apm.TimeoutSeconds != 20 {
		t.Fatalf("APM_TIMEOUT 覆盖失败: got %d, want 20", cfg.Apm.TimeoutSeconds)
	}
}

func TestApplyLogOOMAutoDumpDefaults_ServiceNameAndNamespacePropagation(t *testing.T) {
	t.Run("defaults when env unset", func(t *testing.T) {
		t.Setenv("POD_NAMESPACE", "")
		t.Setenv("KUBEA_SERVICE_NAME", "")
		c := &LogOOMAutoDumpConfig{}
		ApplyLogOOMAutoDumpDefaults(c)
		if c.Webhook.ServiceNamespace != "default" {
			t.Fatalf("ServiceNamespace = %q, want default", c.Webhook.ServiceNamespace)
		}
		if c.Webhook.ServiceName != "kubea-service" {
			t.Fatalf("ServiceName = %q, want kubea-service", c.Webhook.ServiceName)
		}
		wantCB := "http://kubea-service.default.svc:19191/oom-hook"
		if c.Webhook.CallbackURL != wantCB {
			t.Fatalf("CallbackURL = %q, want %q", c.Webhook.CallbackURL, wantCB)
		}
	})

	t.Run("propagates POD_NAMESPACE and KUBEA_SERVICE_NAME", func(t *testing.T) {
		t.Setenv("POD_NAMESPACE", " kubea-ops ")
		t.Setenv("KUBEA_SERVICE_NAME", " my-kubea ")
		c := &LogOOMAutoDumpConfig{}
		ApplyLogOOMAutoDumpDefaults(c)
		if c.Webhook.ServiceNamespace != "kubea-ops" {
			t.Fatalf("ServiceNamespace = %q, want kubea-ops", c.Webhook.ServiceNamespace)
		}
		if c.Webhook.ServiceName != "my-kubea" {
			t.Fatalf("ServiceName = %q, want my-kubea", c.Webhook.ServiceName)
		}
		wantCB := "http://my-kubea.kubea-ops.svc:19191/oom-hook"
		if c.Webhook.CallbackURL != wantCB {
			t.Fatalf("CallbackURL = %q, want %q", c.Webhook.CallbackURL, wantCB)
		}
	})

	t.Run("does not override explicit webhook fields", func(t *testing.T) {
		t.Setenv("POD_NAMESPACE", "kubea-ops")
		t.Setenv("KUBEA_SERVICE_NAME", "my-kubea")
		c := &LogOOMAutoDumpConfig{
			Webhook: OOMWebhookConfig{
				ServiceNamespace: "custom-ns",
				ServiceName:      "custom-svc",
			},
		}
		ApplyLogOOMAutoDumpDefaults(c)
		if c.Webhook.ServiceNamespace != "custom-ns" || c.Webhook.ServiceName != "custom-svc" {
			t.Fatalf("explicit values overwritten: %+v", c.Webhook)
		}
		wantCB := "http://custom-svc.custom-ns.svc:19191/oom-hook"
		if c.Webhook.CallbackURL != wantCB {
			t.Fatalf("CallbackURL = %q, want %q", c.Webhook.CallbackURL, wantCB)
		}
	})
}

func TestLoadConfig_ServerPortPropagatesToWebhookCallbackURL(t *testing.T) {
	origWH := GetWebhookConfig()
	t.Cleanup(func() { SetWebhookConfig(origWH) })

	// 即使全局保留旧端口且未设 KUBEA_WEBHOOK_PORT，LoadConfig 也应优先使用本次 YAML 的 server.port
	SetWebhookConfig(&AppConfig{Server: ServerConfig{Port: "0.0.0.0:19999"}})
	t.Setenv("KUBEA_WEBHOOK_PORT", "")
	t.Setenv("KUBEA_OOM_HOOK_URL", "")
	t.Setenv("KUBEA_SERVICE_NAME", "")
	t.Setenv("POD_NAMESPACE", "")

	path := t.TempDir() + "/config.yaml"
	yamlContent := `client:
  - wechat
notifiers:
  wechat:
    webhook_url: "https://example.com/hook"
server:
  port: "0.0.0.0:29191"
`
	if err := os.WriteFile(path, []byte(yamlContent), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	want := "http://kubea-service.default.svc:29191/oom-hook"
	if cfg.LogOOMAutoDump.Webhook.CallbackURL != want {
		t.Fatalf("CallbackURL = %q, want %q", cfg.LogOOMAutoDump.Webhook.CallbackURL, want)
	}
}
