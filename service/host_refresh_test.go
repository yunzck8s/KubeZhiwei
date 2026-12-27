package service

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestHostRefreshCannotReuseProbeForAnotherTarget(t *testing.T) {
	s, err := NewHostStore(filepath.Join(t.TempDir(), "hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	old := Hosts
	Hosts = s
	defer func() { Hosts = old }()
	check := func(h *HostAsset, err error) {
		t.Helper()
		if err != nil || h == nil || h.Status != "unknown" || h.LastCheckedAt != "" || h.LatencyMs != 0 || h.SystemInfo.CPUUsagePct != 0 {
			t.Fatalf("unexpected inherited probe, err=%v", err)
		}
	}
	info := HostSystemInfo{CPUUsagePct: 99}
	h, err := s.CreateHost(HostAsset{IP: "127.0.0.1", K8sNodeName: "node", AuthMode: "inline", Password: "test", Status: "online", LastCheckedAt: time.Now().Format(time.RFC3339), LatencyMs: 22, SystemInfo: info})
	check(h, err)
	queued, err := s.UpdateHostProbeResult(h.ID, "online", 1, "", &info)
	if err != nil {
		t.Fatal(err)
	}
	h.Port = 2222
	check(s.UpdateHost(h.ID, *h))
	if got, err := probeScheduledHost(context.Background(), *queued); err != nil || got != nil {
		t.Fatal("queued probe followed target edit")
	}
	if _, err = s.UpdateHostProbeResultWithVersion(h.ID, queued.Version, "online", 1, "", &info); err == nil {
		t.Fatal("old result accepted")
	}
	cred, err := s.CreateCredential(HostCredential{Name: "test", Username: "root", AuthType: "password", Password: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UpdateHostProbeResult(h.ID, "online", 2, "", &info); err != nil {
		t.Fatal(err)
	}
	reimported, created, err := s.UpsertK8sNodeHost("node", "127.0.0.2", 2222, "nodes", cred.ID, HostSystemInfo{Kernel: "new"}, nil)
	check(reimported, err)
	if created || reimported.ID != h.ID || reimported.SystemInfo.Kernel != "new" {
		t.Fatal("unexpected re-import")
	}
}

func TestHostRefreshEligibilityAndCancellation(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	old := now.Add(-hostProbeInterval).Format(time.RFC3339)
	list := []HostAsset{
		{ID: "due", LastCheckedAt: old, HasSecret: true},
		{ID: "fresh", LastCheckedAt: now.Format(time.RFC3339), HasSecret: true},
		{ID: "unprobed", HasSecret: true},
		{ID: "missing", LastCheckedAt: old},
		{ID: "locked", LastCheckedAt: old, HasSecret: true, Status: "auth_failed"},
	}
	var calls atomic.Int32
	probe := func(ctx context.Context, asset HostAsset) (*HostAsset, error) {
		id := asset.ID
		if id != "due" || ctx.Err() != nil {
			t.Errorf("unexpected host %q", id)
		}
		calls.Add(1)
		return &HostAsset{}, nil
	}
	refreshDueHosts(context.Background(), list, now, probe)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	refreshDueHosts(ctx, list, now, probe)
	if calls.Load() != 1 {
		t.Fatalf("probe calls = %d", calls.Load())
	}
}

func TestHostRefreshDoesNotPublishStaleLoad(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	info := HostSystemInfo{CPUUsagePct: 99, MemUsagePct: 98, DiskUsagePct: 97, UptimeSeconds: 100}
	list := []HostAsset{
		{Status: "online", LastCheckedAt: now.Add(-hostProbeMaxAge).Format(time.RFC3339), SystemInfo: info},
		{Status: "online", LastCheckedAt: now.Add(-hostProbeMaxAge - time.Second).Format(time.RFC3339), SystemInfo: info},
		{Status: "online", LastCheckedAt: now.Add(time.Minute).Format(time.RFC3339), SystemInfo: info},
		{Status: "online", LastCheckedAt: "broken", SystemInfo: info},
		{Status: "offline", LastCheckedAt: now.Format(time.RFC3339), SystemInfo: info},
	}
	h := summarizeInspectionHosts(list, newInspectionPeriod("24h", now))
	if h["online"] != 1 || h["offline"] != 1 || h["stale_or_unchecked"] != 3 || h["unknown"] != 3 || !h["newest_checked_at"].(time.Time).Equal(now) {
		t.Fatalf("host summary: %v", h)
	}
	for _, row := range h["abnormal_hosts"].([]map[string]any) {
		if _, ok := row["cpu_pct"]; ok != (row["status"] == "online") {
			t.Fatalf("incorrect load: %v", row)
		}
	}
	items := currentHostAssets(list, now)
	if items[0].SystemInfo != info || items[1].Status != "unknown" || items[4].Status != "offline" {
		t.Fatalf("incorrect asset states: %v", items)
	}
	for _, h := range items[1:] {
		if h.SystemInfo != (HostSystemInfo{}) {
			t.Fatal("old load retained")
		}
	}
}

func TestHostRefreshSSHAndRepeatedScan(t *testing.T) {
	ip, port, closeServer := startMockSSHServer(t, "root", "test-pass", nil)
	defer closeServer()
	s, err := NewHostStore(filepath.Join(t.TempDir(), "hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	old := Hosts
	Hosts = s
	defer func() { Hosts = old }()
	asset, err := s.CreateHost(HostAsset{Name: "test", IP: ip, Port: port, AuthMode: "inline", Username: "root", Password: "test-pass", AuthType: "password"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UpdateHostProbeResult(asset.ID, "online", 1, "", &HostSystemInfo{CPUUsagePct: 99}); err != nil {
		t.Fatal(err)
	}
	refreshDueHosts(context.Background(), s.ListHosts(), time.Now().Add(3*time.Minute), probeScheduledHost)
	got := s.CurrentHostAssets()[0]
	if got.Status != "online" || got.SystemInfo.Hostname != "node-prod-01" || got.SystemInfo.CPUUsagePct == 99 || got.Password != "" {
		t.Fatal("live probe did not replace stale sample or exposed auth")
	}
	refreshDueHosts(context.Background(), s.ListHosts(), time.Now(), func(context.Context, HostAsset) (*HostAsset, error) {
		t.Error("repeated scan probed a fresh host")
		return nil, nil
	})
	// 旧水位不能经过失败的握手被重新标为最新观测。
	got.Password = "invalid-test-password"
	if _, err := s.UpdateHost(got.ID, got); err != nil {
		t.Fatal(err)
	}
	refreshDueHosts(context.Background(), s.ListHosts(), time.Now().Add(3*time.Minute), probeScheduledHost)
	failed := s.CurrentHostAssets()[0]
	if failed.Status != "auth_failed" || failed.SystemInfo.CPUUsagePct != 0 || failed.SystemInfo.UptimeSeconds != 0 {
		t.Fatal("failed probe retained previous load or missing authentication failure")
	}
}
