package service

import (
	"path/filepath"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
)

func TestNewLogQueryBackend_LokiStandalone(t *testing.T) {
	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{
			LokiStandalone: config.LogBackendEndpointConfig{
				Endpoint: "http://loki-standalone.example",
				Timeout:  10,
			},
		},
	}

	b, err := NewLogQueryBackend(BackendLokiStandalone, cfg)
	if err != nil {
		t.Fatalf("NewLogQueryBackend() error = %v", err)
	}
	if b.Type() != BackendLokiStandalone {
		t.Fatalf("Type() = %s, want %s", b.Type(), BackendLokiStandalone)
	}
	lc, ok := b.(*LokiClient)
	if !ok {
		t.Fatalf("backend type = %T, want *LokiClient", b)
	}
	if lc.mode != lokiModeStandalone {
		t.Fatalf("mode = %s, want %s", lc.mode, lokiModeStandalone)
	}
	if lc.tenantID != "" {
		t.Fatalf("tenantID = %q, want empty", lc.tenantID)
	}
}

func TestNewLogQueryBackend_LokiCluster(t *testing.T) {
	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{
			LokiCluster: config.LogBackendEndpointConfig{
				Endpoint: "http://loki-cluster.example",
				Timeout:  10,
				TenantID: "tenant-a",
			},
		},
	}

	b, err := NewLogQueryBackend(BackendLokiCluster, cfg)
	if err != nil {
		t.Fatalf("NewLogQueryBackend() error = %v", err)
	}
	if b.Type() != BackendLokiCluster {
		t.Fatalf("Type() = %s, want %s", b.Type(), BackendLokiCluster)
	}
	lc, ok := b.(*LokiClient)
	if !ok {
		t.Fatalf("backend type = %T, want *LokiClient", b)
	}
	if lc.mode != lokiModeMicroservice {
		t.Fatalf("mode = %s, want %s", lc.mode, lokiModeMicroservice)
	}
	if lc.tenantID != "tenant-a" {
		t.Fatalf("tenantID = %q, want tenant-a", lc.tenantID)
	}
}

func TestNewLogQueryBackend_VLogCluster(t *testing.T) {
	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{
			VLogCluster: config.LogBackendEndpointConfig{
				Endpoint: "http://vlog.example",
				Timeout:  10,
			},
		},
	}

	b, err := NewLogQueryBackend(BackendVLogCluster, cfg)
	if err != nil {
		t.Fatalf("NewLogQueryBackend() error = %v", err)
	}
	if b.Type() != BackendVLogCluster {
		t.Fatalf("Type() = %s, want %s", b.Type(), BackendVLogCluster)
	}
	if _, ok := b.(*VLogClient); !ok {
		t.Fatalf("backend type = %T, want *VLogClient", b)
	}
}

func TestNewLogQueryBackend_VLogUsesDefaultWhenEndpointEmpty(t *testing.T) {
	cfg := &config.LogOOMAutoDumpConfig{}
	b, err := NewLogQueryBackend(BackendVLogCluster, cfg)
	if err != nil {
		t.Fatalf("NewLogQueryBackend() error = %v", err)
	}
	vc, ok := b.(*VLogClient)
	if !ok {
		t.Fatalf("backend type = %T, want *VLogClient", b)
	}
	if vc.endpoint != config.DefaultVLogClusterEndpoint {
		t.Fatalf("endpoint = %q, want default %q", vc.endpoint, config.DefaultVLogClusterEndpoint)
	}
}

func TestLogOOMAutoDumpConfig_UseBackendDetection(t *testing.T) {
	cfg := &config.LogOOMAutoDumpConfig{}
	if cfg.UseBackendDetection() {
		t.Fatal("empty config without defaults should not use Service detection")
	}

	cfg.ForceBackend = "loki_standalone"
	if !cfg.UseBackendDetection() {
		t.Fatal("force_backend should enable Service detection path")
	}

	cfg = &config.LogOOMAutoDumpConfig{}
	config.ApplyLogOOMAutoDumpDefaults(cfg)
	if !cfg.UseBackendDetection() {
		t.Fatal("after defaults, Service detection should be enabled")
	}
}

func TestInitLogOOMAutoDumpService_DefaultsEnableBackendDetection(t *testing.T) {
	old := LogOOMAutoDump
	t.Cleanup(func() { LogOOMAutoDump = old })

	// 仅旧 loki 字段：Init 会 ApplyDefaults，自动启用Service 识别并延迟建客户端
	cfg := newLogOOMAutoDumpTestConfig(t, "standalone", "")
	InitLogOOMAutoDumpService(cfg)

	if LogOOMAutoDump == nil {
		t.Fatal("service is nil")
	}
	if LogOOMAutoDump.detection != "auto" {
		t.Fatalf("detection = %q, want auto (defaults fill backends)", LogOOMAutoDump.detection)
	}
	if LogOOMAutoDump.logBackend != nil {
		t.Fatal("Service detection path should defer backend creation to Start")
	}
	if cfg.Backends.LokiStandalone.Endpoint != config.DefaultLokiStandaloneEndpoint {
		t.Fatalf("standalone default not applied: %q", cfg.Backends.LokiStandalone.Endpoint)
	}
	if cfg.Backends.LokiCluster.Endpoint != config.DefaultLokiClusterEndpoint {
		t.Fatalf("cluster default not applied: %q", cfg.Backends.LokiCluster.Endpoint)
	}
}

func TestInitLogOOMAutoDumpService_BackendDetectionDefersClient(t *testing.T) {
	old := LogOOMAutoDump
	t.Cleanup(func() { LogOOMAutoDump = old })

	cfg := &config.LogOOMAutoDumpConfig{
		Enabled: true,
		Backends: config.LogBackendsConfig{
			LokiStandalone: config.LogBackendEndpointConfig{Endpoint: "http://loki-s"},
			LokiCluster:    config.LogBackendEndpointConfig{Endpoint: "http://loki-c", TenantID: "t"},
			VLogCluster:    config.LogBackendEndpointConfig{Endpoint: "http://vlog"},
		},
		Query:       config.OOMQueryConfig{PollInterval: 60, LookbackWindow: 120},
		Dedup:       config.DedupConfig{DumpWindowHours: 1, StateFile: filepath.Join(t.TempDir(), "oom_dump_windows.json")},
		AutoTrigger: config.AutoTriggerConfig{DefaultCluster: "TST-1"},
	}
	InitLogOOMAutoDumpService(cfg)

	if LogOOMAutoDump == nil {
		t.Fatal("service is nil")
	}
	if LogOOMAutoDump.logBackend != nil {
		t.Fatal("Service detection path should defer backend creation to Start")
	}
	if LogOOMAutoDump.detection != "auto" {
		t.Fatalf("detection = %q, want auto", LogOOMAutoDump.detection)
	}
	// 显式配置不被默认覆盖
	if cfg.Backends.LokiStandalone.Endpoint != "http://loki-s" {
		t.Fatalf("explicit endpoint overridden: %q", cfg.Backends.LokiStandalone.Endpoint)
	}
}

func TestNewLogQueryBackend_UsesDefaultsWhenEndpointEmpty(t *testing.T) {
	cfg := &config.LogOOMAutoDumpConfig{}
	b, err := NewLogQueryBackend(BackendLokiCluster, cfg)
	if err != nil {
		t.Fatalf("NewLogQueryBackend() error = %v", err)
	}
	lc, ok := b.(*LokiClient)
	if !ok {
		t.Fatalf("type = %T", b)
	}
	if lc.endpoint != config.DefaultLokiClusterEndpoint {
		t.Fatalf("endpoint = %q, want default %q", lc.endpoint, config.DefaultLokiClusterEndpoint)
	}
	if lc.tenantID != config.DefaultLokiClusterTenantID {
		t.Fatalf("tenantID = %q, want %q", lc.tenantID, config.DefaultLokiClusterTenantID)
	}
}
