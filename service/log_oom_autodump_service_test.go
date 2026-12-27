package service

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
)

func newLogOOMAutoDumpTestConfig(t *testing.T, mode, tenantID string) *config.LogOOMAutoDumpConfig {
	return &config.LogOOMAutoDumpConfig{
		Enabled: true,
		Loki: config.LokiConfig{
			Endpoint: "http://loki.example.com",
			Timeout:  5,
			Mode:     mode,
			TenantID: tenantID,
		},
		Query: config.OOMQueryConfig{
			PollInterval:     60,
			LookbackWindow:   120,
			TargetNamespaces: []string{"default"},
			Patterns:         []string{"OutOfMemoryError"},
		},
		Dedup: config.DedupConfig{
			DumpWindowHours: 1,
			StateFile:       filepath.Join(t.TempDir(), "oom_dump_windows.json"),
		},
		AutoTrigger: config.AutoTriggerConfig{
			DefaultCluster: "TST-1",
		},
	}
}

func TestInitLogOOMAutoDumpService_InvalidForceBackend_StartFailsFast(t *testing.T) {
	old := LogOOMAutoDump
	t.Cleanup(func() {
		LogOOMAutoDump = old
	})

	cfg := newLogOOMAutoDumpTestConfig(t, "microservices", "fake")
	cfg.ForceBackend = "not-a-backend"
	InitLogOOMAutoDumpService(cfg)

	if LogOOMAutoDump == nil {
		t.Fatal("LogOOMAutoDump is nil, want initialized service")
	}
	// force 非法时错误在 Start/resolve 阶段
	if err := LogOOMAutoDump.Start(); err == nil {
		t.Fatal("Start() expected error for invalid force_backend, got nil")
	}
	if LogOOMAutoDump.IsRunning() {
		t.Fatal("service should not be running when Start() fails")
	}
}

func TestLogOOMAutoDumpService_TestLokiConnection_FailsWithoutCluster(t *testing.T) {
	old := LogOOMAutoDump
	t.Cleanup(func() {
		LogOOMAutoDump = old
	})

	// Service 识别路径：无 K8s client 时 resolve 失败
	cfg := newLogOOMAutoDumpTestConfig(t, "microservices", "fake")
	InitLogOOMAutoDumpService(cfg)

	if LogOOMAutoDump == nil {
		t.Fatal("LogOOMAutoDump is nil, want initialized service")
	}

	if err := LogOOMAutoDump.TestLokiConnection(context.Background()); err == nil {
		t.Fatal("TestLokiConnection() expected error without K8s cluster client, got nil")
	}
}
