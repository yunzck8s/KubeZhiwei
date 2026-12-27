package service

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

type spyAsyncAuditRepo struct {
	mu             sync.Mutex
	platform       []store.AuditPlatformLog
	host           []store.AuditHostLog
	agent          []store.AuditAgentLog
	seenPlatEvent  map[string]struct{}
	seenHostID     map[string]struct{}
	seenAgentEvent map[string]struct{}

	platBatchCalls  atomic.Int32
	hostBatchCalls  atomic.Int32
	agentBatchCalls atomic.Int32
	platSyncCalls   atomic.Int32
	hostSyncCalls   atomic.Int32
	agentSyncCalls  atomic.Int32

	failPlat  atomic.Bool
	failHost  atomic.Bool
	failAgent atomic.Bool
}

func (r *spyAsyncAuditRepo) appendPlatLocked(entry store.AuditPlatformLog) {
	if eid := strings.TrimSpace(entry.EventID); eid != "" {
		if r.seenPlatEvent == nil {
			r.seenPlatEvent = make(map[string]struct{})
		}
		if _, dup := r.seenPlatEvent[eid]; dup {
			return
		}
		r.seenPlatEvent[eid] = struct{}{}
	}
	r.platform = append(r.platform, entry)
}

func (r *spyAsyncAuditRepo) appendHostLocked(entry store.AuditHostLog) {
	if id := strings.TrimSpace(entry.ID); id != "" {
		if r.seenHostID == nil {
			r.seenHostID = make(map[string]struct{})
		}
		if _, dup := r.seenHostID[id]; dup {
			return
		}
		r.seenHostID[id] = struct{}{}
	}
	r.host = append(r.host, entry)
}

func (r *spyAsyncAuditRepo) appendAgentLocked(entry store.AuditAgentLog) {
	if eid := strings.TrimSpace(entry.EventID); eid != "" {
		if r.seenAgentEvent == nil {
			r.seenAgentEvent = make(map[string]struct{})
		}
		if _, dup := r.seenAgentEvent[eid]; dup {
			return
		}
		r.seenAgentEvent[eid] = struct{}{}
	}
	r.agent = append(r.agent, entry)
}

func (r *spyAsyncAuditRepo) AppendPlatformLog(_ context.Context, entry store.AuditPlatformLog) error {
	r.platSyncCalls.Add(1)
	if r.failPlat.Load() {
		return errors.New("pg platform write failed")
	}
	r.mu.Lock()
	r.appendPlatLocked(entry)
	r.mu.Unlock()
	return nil
}

func (r *spyAsyncAuditRepo) AppendPlatformLogsBatch(_ context.Context, entries []store.AuditPlatformLog) (int, error) {
	r.platBatchCalls.Add(1)
	if r.failPlat.Load() {
		return 0, errors.New("pg platform batch failed")
	}
	r.mu.Lock()
	for _, entry := range entries {
		r.appendPlatLocked(entry)
	}
	r.mu.Unlock()
	return len(entries), nil
}

func (r *spyAsyncAuditRepo) ListPlatformLogs(_ context.Context, _ store.AuditPlatformFilter) ([]store.AuditPlatformLog, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]store.AuditPlatformLog(nil), r.platform...)
	return out, len(out), nil
}

func (r *spyAsyncAuditRepo) PrunePlatformLogsBefore(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}

func (r *spyAsyncAuditRepo) AppendHostLog(_ context.Context, entry store.AuditHostLog) error {
	r.hostSyncCalls.Add(1)
	if r.failHost.Load() {
		return errors.New("pg host write failed")
	}
	r.mu.Lock()
	r.appendHostLocked(entry)
	r.mu.Unlock()
	return nil
}

func (r *spyAsyncAuditRepo) AppendHostLogsBatch(_ context.Context, entries []store.AuditHostLog) (int, error) {
	r.hostBatchCalls.Add(1)
	if r.failHost.Load() {
		return 0, errors.New("pg host batch failed")
	}
	r.mu.Lock()
	for _, entry := range entries {
		r.appendHostLocked(entry)
	}
	r.mu.Unlock()
	return len(entries), nil
}

func (r *spyAsyncAuditRepo) ListHostLogs(_ context.Context, _ store.AuditHostFilter) ([]store.AuditHostLog, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]store.AuditHostLog(nil), r.host...)
	return out, len(out), nil
}

func (r *spyAsyncAuditRepo) CountHostLogsSummary(_ context.Context, _ time.Time) (int, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.host), 0, nil
}

func (r *spyAsyncAuditRepo) PruneHostLogsBefore(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}

func (r *spyAsyncAuditRepo) AppendAgentLog(_ context.Context, entry store.AuditAgentLog) error {
	r.agentSyncCalls.Add(1)
	if r.failAgent.Load() {
		return errors.New("pg agent write failed")
	}
	r.mu.Lock()
	r.appendAgentLocked(entry)
	r.mu.Unlock()
	return nil
}

func (r *spyAsyncAuditRepo) AppendAgentLogsBatch(_ context.Context, entries []store.AuditAgentLog) (int, error) {
	r.agentBatchCalls.Add(1)
	if r.failAgent.Load() {
		return 0, errors.New("pg agent batch failed")
	}
	r.mu.Lock()
	for _, entry := range entries {
		r.appendAgentLocked(entry)
	}
	r.mu.Unlock()
	return len(entries), nil
}

func (r *spyAsyncAuditRepo) ListAgentLogs(_ context.Context, _ store.AuditAgentFilter) ([]store.AuditAgentLog, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]store.AuditAgentLog(nil), r.agent...)
	return out, len(out), nil
}

func (r *spyAsyncAuditRepo) PruneAgentLogsBefore(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}

func (r *spyAsyncAuditRepo) counts() (int, int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.platform), len(r.host), len(r.agent)
}

func setupAuditIngesterRedisEnv(t *testing.T) (*miniredis.Miniredis, *store.RedisStore, *spyAsyncAuditRepo) {
	t.Helper()
	origRT := GetHARuntime()
	origPlat := PlatformAudit
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)

	t.Cleanup(func() {
		ShutdownAuditIngester(context.Background())
		_ = rs.Close()
		SetHARuntime(origRT)
		PlatformAudit = origPlat
	})

	repo := &spyAsyncAuditRepo{}
	SetHARuntime(&HARuntime{
		Redis:     rs,
		Audit:     repo,
		PodName:   "audit-pod-1",
		HAEnabled: true,
	})
	return mr, rs, repo
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestAuditAsyncIngester_HAStreamBatchAndXACK(t *testing.T) {
	_, rs, repo := setupAuditIngesterRedisEnv(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startAuditIngesterWithConfig(ctx, auditIngesterConfig{
		batchSize:     10,
		flushInterval: 40 * time.Millisecond,
		reclaimIdle:   time.Second,
		reclaimEvery:  time.Second,
		maxRetries:    3,
	})

	PlatformAudit = NewPlatformAuditLog("")
	ha := NewHostAuditLog("")
	aa := NewAgentAuditLog("")

	for i := 0; i < 4; i++ {
		PlatformAudit.Append(PlatformAuditEntry{
			Actor:  "alice",
			Method: "POST",
			Path:   "/api/k8s/scale",
			Action: "scale",
			Status: 200,
		})
	}
	for i := 0; i < 3; i++ {
		ha.Append(HostAuditEntry{
			Actor:    "alice",
			HostID:   "h-1",
			HostName: "node-1",
			HostIP:   "10.0.0.1",
			SSHUser:  "root",
			Action:   "ssh_cmd",
			Command:  "ls -la",
		})
	}
	for i := 0; i < 3; i++ {
		aa.Append(AgentAuditEntry{
			Actor:     "alice",
			SessionID: "sess-1",
			ToolName:  "get_pods",
			ToolInput: map[string]any{"ns": "default"},
		})
	}

	waitUntil(t, 3*time.Second, "all 10 audit rows committed via batch", func() bool {
		p, h, a := repo.counts()
		return p == 4 && h == 3 && a == 3
	})

	if repo.platSyncCalls.Load() != 0 || repo.hostSyncCalls.Load() != 0 || repo.agentSyncCalls.Load() != 0 {
		t.Fatalf("expected async batch path with 0 sync calls, got plat=%d host=%d agent=%d",
			repo.platSyncCalls.Load(), repo.hostSyncCalls.Load(), repo.agentSyncCalls.Load())
	}
	if repo.platBatchCalls.Load() == 0 || repo.hostBatchCalls.Load() == 0 || repo.agentBatchCalls.Load() == 0 {
		t.Fatalf("expected batch inserts for all 3 audit types, got plat=%d host=%d agent=%d",
			repo.platBatchCalls.Load(), repo.hostBatchCalls.Load(), repo.agentBatchCalls.Load())
	}

	waitUntil(t, 3*time.Second, "all stream entries XACK+XDEL completed", func() bool {
		pend, perr := rs.Client().XPending(context.Background(), store.RedisKeyAuditIngestStream, store.RedisAuditIngestGroup).Result()
		if perr != nil || pend.Count != 0 {
			return false
		}
		xlen, xerr := rs.Client().XLen(context.Background(), store.RedisKeyAuditIngestStream).Result()
		return xerr == nil && xlen == 0
	})
}

func TestAuditAsyncIngester_ReclaimAndDLQOnRepeatedFailure(t *testing.T) {
	_, rs, repo := setupAuditIngesterRedisEnv(t)
	repo.failPlat.Store(true)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startAuditIngesterWithConfig(ctx, auditIngesterConfig{
		batchSize:     10,
		flushInterval: 20 * time.Millisecond,
		reclaimIdle:   20 * time.Millisecond,
		reclaimEvery:  25 * time.Millisecond,
		maxRetries:    3,
	})

	AppendPlatformAuditAsync(PlatformAuditEntry{
		Actor:  "bob",
		Method: "DELETE",
		Path:   "/api/k8s/pod",
		Action: "delete",
		Status: 200,
	})

	// Also inject a malformed poison entry directly into stream
	if err := xaddAuditStream(rs.Client(), "platform", []byte("{invalid-json")); err != nil {
		t.Fatalf("xadd corrupt entry: %v", err)
	}

	waitUntil(t, 4*time.Second, "2 DLQ entries after repeated failure + corrupt payload", func() bool {
		n, err := rs.Client().LLen(context.Background(), store.RedisKeyAuditIngestDLQ).Result()
		return err == nil && n == 2
	})

	dlqItems, err := rs.Client().LRange(context.Background(), store.RedisKeyAuditIngestDLQ, 0, -1).Result()
	if err != nil || len(dlqItems) != 2 {
		t.Fatalf("LRange DLQ failed: len=%d err=%v", len(dlqItems), err)
	}
	var sawRetried, sawCorrupt bool
	for _, raw := range dlqItems {
		var entry auditStreamDLQEntry
		if uerr := json.Unmarshal([]byte(raw), &entry); uerr != nil {
			t.Fatalf("invalid DLQ JSON: %v", uerr)
		}
		if strings.Contains(entry.Error, "invalid platform payload") {
			sawCorrupt = true
		} else if entry.RetryCount >= 3 && entry.Type == auditKindPlatform {
			sawRetried = true
		}
	}
	if !sawRetried || !sawCorrupt {
		t.Fatalf("expected both retried (>=3) and corrupt DLQ entries, got: %+v", dlqItems)
	}

	waitUntil(t, 3*time.Second, "DLQ entries XACK+XDEL completed", func() bool {
		pend, perr := rs.Client().XPending(context.Background(), store.RedisKeyAuditIngestStream, store.RedisAuditIngestGroup).Result()
		if perr != nil || pend.Count != 0 {
			return false
		}
		xlen, xerr := rs.Client().XLen(context.Background(), store.RedisKeyAuditIngestStream).Result()
		return xerr == nil && xlen == 0
	})
}

func TestAuditAsyncIngester_XAddErrorSyncFallback(t *testing.T) {
	mr, _, repo := setupAuditIngesterRedisEnv(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startAuditIngesterWithConfig(ctx, auditIngesterConfig{
		batchSize:     10,
		flushInterval: 50 * time.Millisecond,
		reclaimIdle:   time.Second,
		reclaimEvery:  time.Second,
		maxRetries:    3,
	})

	// Simulate Valkey outage so XADD fails
	mr.Close()

	PlatformAudit = NewPlatformAuditLog("")
	ha := NewHostAuditLog("")
	aa := NewAgentAuditLog("")

	PlatformAudit.Append(PlatformAuditEntry{Actor: "ops", Method: "POST", Path: "/api/k8s/restart", Action: "restart", Status: 200})
	ha.Append(HostAuditEntry{Actor: "ops", HostID: "h-1", HostName: "n-1", HostIP: "10.0.0.2", SSHUser: "root", Action: "ssh_cmd", Command: "uptime"})
	aa.Append(AgentAuditEntry{Actor: "ops", SessionID: "s-fb", ToolName: "get_logs"})

	p, h, a := repo.counts()
	if p != 1 || h != 1 || a != 1 {
		t.Fatalf("expected sync fallback to persist all 3 logs on XADD failure, got p=%d h=%d a=%d", p, h, a)
	}
	if repo.platSyncCalls.Load() != 1 || repo.hostSyncCalls.Load() != 1 || repo.agentSyncCalls.Load() != 1 {
		t.Fatalf("expected 1 sync call each, got p=%d h=%d a=%d",
			repo.platSyncCalls.Load(), repo.hostSyncCalls.Load(), repo.agentSyncCalls.Load())
	}
}

func TestAuditAsyncIngester_NonHAFileAndDBShutdownDrain(t *testing.T) {
	origRT := GetHARuntime()
	origPlat := PlatformAudit
	t.Cleanup(func() {
		ShutdownAuditIngester(context.Background())
		SetHARuntime(origRT)
		PlatformAudit = origPlat
	})

	// 1) Non-HA JSONL file mode: long flush interval, drained cleanly on ShutdownAuditIngester
	SetHARuntime(nil)
	tmpDir := t.TempDir()
	PlatformAudit = NewPlatformAuditLog(filepath.Join(tmpDir, "platform.jsonl"))
	ha := NewHostAuditLog(filepath.Join(tmpDir, "host.jsonl"))
	aa := NewAgentAuditLog(filepath.Join(tmpDir, "agent.jsonl"))

	startAuditIngesterWithConfig(context.Background(), auditIngesterConfig{
		batchSize:     100,
		flushInterval: 10 * time.Second,
		queueCap:      2048,
	})

	PlatformAudit.Append(PlatformAuditEntry{Actor: "u1", Method: "POST", Path: "/api/p1", Action: "act1", Status: 200})
	ha.Append(HostAuditEntry{Actor: "u1", HostID: "h1", HostName: "n1", HostIP: "1.1.1.1", SSHUser: "root", Action: "ssh_cmd", Command: "id"})
	aa.Append(AgentAuditEntry{Actor: "u1", SessionID: "s1", ToolName: "bash"})

	// Before shutdown, buffered in memory channel
	if _, err := os.Stat(filepath.Join(tmpDir, "platform.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("expected platform.jsonl not flushed before interval/shutdown")
	}

	sCtx, sCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer sCancel()
	ShutdownAuditIngester(sCtx)

	if tot, _ := PlatformAudit.List("", "", "", 1, 10); tot != 1 {
		t.Fatalf("expected 1 platform log after shutdown drain, got %d", tot)
	}
	if tot, _ := ha.List("", "", "", "", 1, 10); tot != 1 {
		t.Fatalf("expected 1 host log after shutdown drain, got %d", tot)
	}
	if tot, _ := aa.List("", "", "", 1, 10); tot != 1 {
		t.Fatalf("expected 1 agent log after shutdown drain, got %d", tot)
	}

	// 2) No-Valkey DB mode (rt.Audit != nil, rt.Redis == nil): bounded channel drains to Append*LogsBatch
	repo := &spyAsyncAuditRepo{}
	SetHARuntime(&HARuntime{Audit: repo})
	startAuditIngesterWithConfig(context.Background(), auditIngesterConfig{
		batchSize:     100,
		flushInterval: 10 * time.Second,
		queueCap:      2048,
	})
	AppendPlatformAuditAsync(PlatformAuditEntry{Actor: "u2", Method: "PUT", Path: "/api/p2", Action: "act2", Status: 200})
	ha.Append(HostAuditEntry{Actor: "u2", HostID: "h2", HostName: "n2", HostIP: "1.1.1.2", SSHUser: "root", Action: "ssh_cmd", Command: "df"})
	aa.Append(AgentAuditEntry{Actor: "u2", SessionID: "s2", ToolName: "read"})
	ShutdownAuditIngester(sCtx)

	p, h, a := repo.counts()
	if p != 1 || h != 1 || a != 1 {
		t.Fatalf("expected no-Valkey DB drain p=1 h=1 a=1, got p=%d h=%d a=%d", p, h, a)
	}
}

type countingAgentRepo struct {
	*testMemAgentRepo
	listProvCalls atomic.Int32
	getProvCalls  atomic.Int32
}

func (r *countingAgentRepo) ListProviders(ctx context.Context) ([]store.AgentProviderRecord, error) {
	r.listProvCalls.Add(1)
	return r.testMemAgentRepo.ListProviders(ctx)
}

func (r *countingAgentRepo) GetProvider(ctx context.Context, id string) (*store.AgentProviderRecord, error) {
	r.getProvCalls.Add(1)
	return r.testMemAgentRepo.GetProvider(ctx, id)
}

type countingKVRepo struct {
	*testMemKVRepo
	getCalls atomic.Int32
}

func (r *countingKVRepo) Get(ctx context.Context, key string) (*store.KVConfigEntry, error) {
	r.getCalls.Add(1)
	return r.testMemKVRepo.Get(ctx, key)
}

func TestAIConfigPubSubCache_ProvidersSidecarAndSkills(t *testing.T) {
	origRT := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(origRT) })

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	cipher, err := store.NewSecretCipher("ai-config-pubsub-cache-test-key")
	if err != nil {
		t.Fatalf("NewSecretCipher: %v", err)
	}
	agentRepo := &countingAgentRepo{testMemAgentRepo: newTestMemAgentRepo()}
	kvRepo := &countingKVRepo{testMemKVRepo: &testMemKVRepo{items: make(map[string]store.KVConfigEntry)}}

	rtWriter := &HARuntime{
		Redis:     rs,
		Cipher:    cipher,
		Agent:     agentRepo,
		KV:        kvRepo,
		PodName:   "pod-writer",
		HAEnabled: true,
	}
	SetHARuntime(rtWriter)

	writerProv, err := NewAgentProviderStore(filepath.Join(t.TempDir(), "w_prov.json"))
	if err != nil {
		t.Fatalf("writer NewAgentProviderStore: %v", err)
	}
	defer writerProv.UnregisterHA()
	writerSidecar, err := NewAgentSidecarSettingsStore(filepath.Join(t.TempDir(), "w_sidecar.json"))
	if err != nil {
		t.Fatalf("writer NewAgentSidecarSettingsStore: %v", err)
	}
	defer writerSidecar.UnregisterHA()
	writerSkills, err := NewAgentSkillStore(t.TempDir(), filepath.Join(t.TempDir(), "w_skills.json"), "")
	if err != nil {
		t.Fatalf("writer NewAgentSkillStore: %v", err)
	}
	defer writerSkills.UnregisterHA()

	// Switch to reader replica runtime & start HA cache sync listener
	rtReader := &HARuntime{
		Redis:     rs,
		Cipher:    cipher,
		Agent:     agentRepo,
		KV:        kvRepo,
		PodName:   "pod-reader",
		HAEnabled: true,
	}
	SetHARuntime(rtReader)

	readerProv, err := NewAgentProviderStore(filepath.Join(t.TempDir(), "r_prov.json"))
	if err != nil {
		t.Fatalf("reader NewAgentProviderStore: %v", err)
	}
	defer readerProv.UnregisterHA()
	readerSidecar, err := NewAgentSidecarSettingsStore(filepath.Join(t.TempDir(), "r_sidecar.json"))
	if err != nil {
		t.Fatalf("reader NewAgentSidecarSettingsStore: %v", err)
	}
	defer readerSidecar.UnregisterHA()
	skillDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(skillDir, "demo-skill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "demo-skill", "SKILL.md"), []byte("---\nname: demo-skill\ndescription: demo\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	readerSkills, err := NewAgentSkillStore(skillDir, filepath.Join(t.TempDir(), "r_skills.json"), "")
	if err != nil {
		t.Fatalf("reader NewAgentSkillStore: %v", err)
	}
	defer readerSkills.UnregisterHA()

	syncCtx, syncCancel := context.WithCancel(context.Background())
	defer syncCancel()
	StartHACacheSync(syncCtx)

	// 1. Repeated reads on reader hit local cache (0 PG/KV reads!)
	baseListProv := agentRepo.listProvCalls.Load()
	baseGetKV := kvRepo.getCalls.Load()

	for i := 0; i < 5; i++ {
		_ = readerProv.List()
		_ = readerProv.Settings()
		_ = readerSidecar.Get()
		_ = readerSkills.List()
		_ = readerSkills.EnabledNames()
	}
	if agentRepo.listProvCalls.Load() != baseListProv || agentRepo.getProvCalls.Load() != 0 {
		t.Fatalf("expected 0 provider PG reads on cache hit, got list=%d get=%d",
			agentRepo.listProvCalls.Load()-baseListProv, agentRepo.getProvCalls.Load())
	}
	if kvRepo.getCalls.Load() != baseGetKV {
		t.Fatalf("expected 0 KV PG reads on cache hit, got %d", kvRepo.getCalls.Load()-baseGetKV)
	}

	// 2. Writer updates all 3 stores (using pod-writer identity) -> Pub/Sub invalidates reader immediately
	SetHARuntime(rtWriter)
	created, err := writerProv.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-cache-1"})
	if err != nil {
		t.Fatalf("writerProv.Create: %v", err)
	}
	if err := writerProv.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: created.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	}); err != nil {
		t.Fatalf("writerProv.UpdateSettings: %v", err)
	}
	if err := writerSidecar.Set(SidecarSettings{K8sMcpAccess: "readonly"}); err != nil {
		t.Fatalf("writerSidecar.Set: %v", err)
	}
	if err := writerSkills.SetEnabled("demo-skill", false); err != nil {
		t.Fatalf("writerSkills.SetEnabled: %v", err)
	}

	// Switch back to reader runtime without rebuilding reader stores (simulate remote replica)
	// Note: SetHARuntime clears caches when HARuntime pointer changes, so test direct Pub/Sub invalidation
	// by keeping rtReader active during Pub/Sub broadcast from a direct PublishInvalidate("pod-writer").
	SetHARuntime(rtReader)
	// Warm reader caches first
	_ = readerProv.List()
	_ = readerSidecar.Get()
	_ = readerSkills.EnabledNames()

	// Now write directly to repos + broadcast invalidation as pod-writer
	rec, err := providerToRecord(AgentProvider{
		ID: "p-remote-2", Name: "Remote2", Template: AgentTemplateCustom, BaseURL: "https://example.com",
		AuthStyle: AgentAuthAuthToken, APIKey: "sk-remote-2", Enabled: true,
		Models: []AgentModel{{ID: "m1", Label: "m1", ContextWindow: 8192, EffortLevels: []string{AgentEffortLow}}},
	}, cipher)
	if err != nil {
		t.Fatal(err)
	}
	_ = agentRepo.UpsertProvider(context.Background(), &rec)
	_, _ = store.SetKVJSON(context.Background(), kvRepo, store.PlatformKVKeyAgentSidecarSettings, SidecarSettings{BuiltinToolsAccess: "off"}, "remote")
	_, _ = store.SetKVJSON(context.Background(), kvRepo, store.PlatformKVKeyAgentSkillsDisabled, agentSkillState{Disabled: []string{}}, "remote")

	for _, topic := range []string{"agent:providers", "agent:sidecar", "agent:skills"} {
		_ = rs.Publish(context.Background(), store.RedisChannelInvalidate, map[string]string{"topic": topic, "sender": "pod-writer"})
	}

	waitUntil(t, 2*time.Second, "reader caches invalidated via Pub/Sub", func() bool {
		p, err := readerProv.Get("p-remote-2")
		if err != nil || p == nil {
			return false
		}
		if readerSidecar.Get().BuiltinToolsAccess != "off" {
			return false
		}
		enabled := readerSkills.EnabledNames()
		return len(enabled) == 1 && enabled[0] == "demo-skill"
	})

	// 3. TTL safety net expiry refreshes even without Pub/Sub
	readerProv.haCacheTTL = 30 * time.Millisecond
	readerSidecar.haCacheTTL = 30 * time.Millisecond
	readerSkills.haCacheTTL = 30 * time.Millisecond
	time.Sleep(45 * time.Millisecond)

	beforeTTLList := agentRepo.listProvCalls.Load()
	beforeTTLKV := kvRepo.getCalls.Load()
	_ = readerProv.List()
	_ = readerSidecar.Get()
	_ = readerSkills.EnabledNames()
	if agentRepo.listProvCalls.Load() <= beforeTTLList {
		t.Fatalf("expected provider TTL expiry to trigger refresh")
	}
	if kvRepo.getCalls.Load() < beforeTTLKV+2 {
		t.Fatalf("expected sidecar+skills TTL expiry to trigger KV refresh, got delta=%d", kvRepo.getCalls.Load()-beforeTTLKV)
	}
}

func TestAIConfigPubSubCache_WritePathsPublishTopics(t *testing.T) {
	origRT := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(origRT) })

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	cipher, err := store.NewSecretCipher("ai-config-publish-topics-test-key")
	if err != nil {
		t.Fatalf("NewSecretCipher: %v", err)
	}
	agentRepo := newTestMemAgentRepo()
	kvRepo := &testMemKVRepo{items: make(map[string]store.KVConfigEntry)}
	SetHARuntime(&HARuntime{
		Redis:     rs,
		Cipher:    cipher,
		Agent:     agentRepo,
		KV:        kvRepo,
		PodName:   "pod-pub",
		HAEnabled: true,
	})

	ps := rs.Subscribe(context.Background(), store.RedisChannelInvalidate)
	defer ps.Close()
	_, _ = ps.Receive(context.Background())

	expectTopic := func(want string) {
		t.Helper()
		select {
		case msg := <-ps.Channel():
			var env haInvalidateEnvelope
			if err := json.Unmarshal([]byte(msg.Payload), &env); err != nil {
				t.Fatalf("invalid pubsub payload %q: %v", msg.Payload, err)
			}
			if env.Topic != want {
				t.Fatalf("expected topic %q, got %q", want, env.Topic)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for topic %q", want)
		}
	}

	provStore, err := NewAgentProviderStore(filepath.Join(t.TempDir(), "prov.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer provStore.UnregisterHA()
	sidecarStore, err := NewAgentSidecarSettingsStore(filepath.Join(t.TempDir(), "sidecar.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer sidecarStore.UnregisterHA()
	skillDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(skillDir, "user-skill"), 0o755)
	_ = os.WriteFile(filepath.Join(skillDir, "user-skill", "SKILL.md"), []byte("---\nname: user-skill\ndescription: u\n---\n"), 0o644)
	skillStore, err := NewAgentSkillStore(skillDir, filepath.Join(t.TempDir(), "skills.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer skillStore.UnregisterHA()

	created, err := provStore.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-pub-1"})
	if err != nil {
		t.Fatal(err)
	}
	expectTopic("agent:providers")

	if _, err := provStore.Update(created.ID, AgentProvider{Name: "Renamed"}); err != nil {
		t.Fatal(err)
	}
	expectTopic("agent:providers")

	if err := provStore.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: created.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	}); err != nil {
		t.Fatal(err)
	}
	expectTopic("agent:providers")

	if err := provStore.Delete(created.ID); err != nil {
		t.Fatal(err)
	}
	expectTopic("agent:providers")

	if err := sidecarStore.Set(SidecarSettings{K8sMcpAccess: "full"}); err != nil {
		t.Fatal(err)
	}
	expectTopic("agent:sidecar")

	if err := skillStore.SetEnabled("user-skill", false); err != nil {
		t.Fatal(err)
	}
	expectTopic("agent:skills")

	if err := skillStore.WriteFile("user-skill", "extra.txt", "hi"); err != nil {
		t.Fatal(err)
	}
	expectTopic("agent:skills")

	if err := skillStore.Delete("user-skill"); err != nil {
		t.Fatal(err)
	}
	expectTopic("agent:skills")
}

func TestAuditAsyncIngester_BoundedAdmissionSyncFallbackAndXDel(t *testing.T) {
	_, rs, repo := setupAuditIngesterRedisEnv(t)
	auditStreamMaxLenOverride.Store(2)
	t.Cleanup(func() { auditStreamMaxLenOverride.Store(0) })

	// Fill stream to maxLen=2 without an active consumer
	for i := 0; i < 2; i++ {
		row := platformEntryToStore(PlatformAuditEntry{
			Actor:  "alice",
			Method: "POST",
			Path:   "/api/k8s/scale",
			Action: "scale",
			Status: 200,
		})
		raw, _ := json.Marshal(row)
		if err := xaddAuditStream(rs.Client(), auditKindPlatform, raw); err != nil {
			t.Fatalf("xaddAuditStream #%d failed: %v", i, err)
		}
	}

	// Verify 3rd xaddAuditStream returns errAuditStreamFull and does NOT evict unconsumed entries
	extraRaw, _ := json.Marshal(platformEntryToStore(PlatformAuditEntry{Actor: "bob", Method: "POST", Path: "/api/extra", Action: "extra", Status: 200}))
	if err := xaddAuditStream(rs.Client(), auditKindPlatform, extraRaw); !errors.Is(err, errAuditStreamFull) {
		t.Fatalf("expected errAuditStreamFull when XLEN >= maxLen, got %v", err)
	}
	if n, err := rs.Client().XLen(context.Background(), store.RedisKeyAuditIngestStream).Result(); err != nil || n != 2 {
		t.Fatalf("expected XLEN=2 (unconsumed entries preserved), got %d (err=%v)", n, err)
	}

	// Simulate active stream ingester while stream is full: enqueue* must fall through to sync PG write
	auditIngesterMu.Lock()
	globalAuditIngester = &auditAsyncIngester{running: true, useStream: true}
	auditIngesterMu.Unlock()
	t.Cleanup(func() {
		auditIngesterMu.Lock()
		globalAuditIngester = nil
		auditIngesterMu.Unlock()
	})

	PlatformAudit = NewPlatformAuditLog("")
	ha := NewHostAuditLog("")
	aa := NewAgentAuditLog("")

	PlatformAudit.Append(PlatformAuditEntry{Actor: "sync-u", Method: "POST", Path: "/api/sync", Action: "sync", Status: 200})
	ha.Append(HostAuditEntry{Actor: "sync-u", HostID: "h-1", HostName: "n-1", HostIP: "10.0.0.1", SSHUser: "root", Action: "ssh_cmd", Command: "id"})
	aa.Append(AgentAuditEntry{Actor: "sync-u", SessionID: "s-sync", ToolName: "get_pods"})

	p, h, a := repo.counts()
	if p != 1 || h != 1 || a != 1 {
		t.Fatalf("expected sync fallback writes p=1 h=1 a=1 on full stream, got p=%d h=%d a=%d", p, h, a)
	}
	if repo.platSyncCalls.Load() != 1 || repo.hostSyncCalls.Load() != 1 || repo.agentSyncCalls.Load() != 1 {
		t.Fatalf("expected 1 sync call each, got p=%d h=%d a=%d",
			repo.platSyncCalls.Load(), repo.hostSyncCalls.Load(), repo.agentSyncCalls.Load())
	}
	if n, _ := rs.Client().XLen(context.Background(), store.RedisKeyAuditIngestStream).Result(); n != 2 {
		t.Fatalf("expected original 2 unconsumed stream entries preserved, got %d", n)
	}

	// Start real consumer; the 2 original unconsumed entries must now be committed and XDEL'd
	auditIngesterMu.Lock()
	globalAuditIngester = nil
	auditIngesterMu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startAuditIngesterWithConfig(ctx, auditIngesterConfig{
		batchSize:     10,
		flushInterval: 25 * time.Millisecond,
		reclaimIdle:   time.Second,
		reclaimEvery:  time.Second,
		maxRetries:    3,
	})
	waitUntil(t, 3*time.Second, "2 buffered stream entries committed and XDEL'd", func() bool {
		p, _, _ := repo.counts()
		xlen, _ := rs.Client().XLen(context.Background(), store.RedisKeyAuditIngestStream).Result()
		return p == 3 && xlen == 0
	})
}

func TestAuditAsyncIngester_LoopCtxCancelSetsStoppingAndSyncFallback(t *testing.T) {
	origRT := GetHARuntime()
	origPlat := PlatformAudit
	t.Cleanup(func() {
		ShutdownAuditIngester(context.Background())
		SetHARuntime(origRT)
		PlatformAudit = origPlat
	})

	// 1. Memory channel mode: cancelling loopCtx sets stopping=true before draining, routing late records to sync fallback
	SetHARuntime(nil)
	tmpDir := t.TempDir()
	PlatformAudit = NewPlatformAuditLog(filepath.Join(tmpDir, "platform.jsonl"))
	loopCtx, loopCancel := context.WithCancel(context.Background())
	startAuditIngesterWithConfig(loopCtx, auditIngesterConfig{
		batchSize:     100,
		flushInterval: 10 * time.Second,
		queueCap:      128,
	})
	ingMem := getGlobalAuditIngester()
	PlatformAudit.Append(PlatformAuditEntry{Actor: "before-cancel", Method: "POST", Path: "/api/p1", Action: "a1", Status: 200})
	loopCancel()

	select {
	case <-ingMem.doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for runMemChannelLoop to exit after loopCtx cancel")
	}
	ingMem.mu.RLock()
	stoppingMem := ingMem.stopping
	ingMem.mu.RUnlock()
	if !stoppingMem {
		t.Fatal("expected stopping=true after loopCtx cancel in mem channel loop")
	}

	PlatformAudit.Append(PlatformAuditEntry{Actor: "after-cancel", Method: "POST", Path: "/api/p2", Action: "a2", Status: 200})
	if tot, _ := PlatformAudit.List("", "", "", 1, 10); tot != 2 {
		t.Fatalf("expected both drained and late sync platform logs (tot=2), got %d", tot)
	}
	ShutdownAuditIngester(context.Background())

	// 2. Redis Stream mode: cancelling loopCtx sets stopping=true, drains stream, and routes late records synchronously to PG
	_, rs, repo := setupAuditIngesterRedisEnv(t)
	PlatformAudit = NewPlatformAuditLog("")
	ha := NewHostAuditLog("")
	aa := NewAgentAuditLog("")

	streamCtx, streamCancel := context.WithCancel(context.Background())
	startAuditIngesterWithConfig(streamCtx, auditIngesterConfig{
		batchSize:     10,
		flushInterval: 40 * time.Millisecond,
		reclaimIdle:   time.Second,
		reclaimEvery:  time.Second,
		maxRetries:    3,
	})
	ingStream := getGlobalAuditIngester()
	waitUntil(t, 2*time.Second, "stream consumer group created", func() bool {
		_, err := rs.Client().XInfoGroups(context.Background(), store.RedisKeyAuditIngestStream).Result()
		return err == nil
	})
	streamCancel()

	select {
	case <-ingStream.doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for runRedisStreamLoop to exit after loopCtx cancel")
	}
	ingStream.mu.RLock()
	stoppingStream := ingStream.stopping
	ingStream.mu.RUnlock()
	if !stoppingStream {
		t.Fatal("expected stopping=true after loopCtx cancel in redis stream loop")
	}

	PlatformAudit.Append(PlatformAuditEntry{Actor: "late-p", Method: "POST", Path: "/api/late", Action: "late", Status: 200})
	ha.Append(HostAuditEntry{Actor: "late-h", HostID: "h1", HostName: "n1", HostIP: "1.1.1.1", SSHUser: "root", Action: "ssh_cmd", Command: "ls"})
	aa.Append(AgentAuditEntry{Actor: "late-a", SessionID: "s1", ToolName: "get_pods"})

	p, h, a := repo.counts()
	if p != 1 || h != 1 || a != 1 {
		t.Fatalf("expected late records written synchronously after loopCtx cancel (1,1,1), got (%d,%d,%d)", p, h, a)
	}
	if repo.platSyncCalls.Load() != 1 || repo.hostSyncCalls.Load() != 1 || repo.agentSyncCalls.Load() != 1 {
		t.Fatalf("expected sync PG calls (1,1,1) after stopping=true, got (%d,%d,%d)",
			repo.platSyncCalls.Load(), repo.hostSyncCalls.Load(), repo.agentSyncCalls.Load())
	}
	if xlen, _ := rs.Client().XLen(context.Background(), store.RedisKeyAuditIngestStream).Result(); xlen != 0 {
		t.Fatalf("expected late records not written to stream after stopping=true, XLEN=%d", xlen)
	}
}

type xackFailOnceHook struct {
	failRemaining atomic.Int32
	failedCalls   atomic.Int32
}

func (h *xackFailOnceHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

func (h *xackFailOnceHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		name := strings.ToLower(cmd.Name())
		isAckCmd := name == "xack"
		if !isAckCmd && (name == "evalsha" || name == "eval") {
			args := cmd.Args()
			if len(args) > 1 {
				arg1 := strings.TrimSpace(strings.ToLower(toAuditHookArgStr(args[1])))
				if arg1 == strings.ToLower(auditStreamAckAndDelScript.Hash()) || strings.Contains(arg1, "xack") {
					isAckCmd = true
				}
			}
		}
		if isAckCmd && h.failRemaining.Add(-1) >= 0 {
			h.failedCalls.Add(1)
			err := errors.New("injected xack failure")
			cmd.SetErr(err)
			return err
		}
		return next(ctx, cmd)
	}
}

func toAuditHookArgStr(v any) string {
	s, _ := v.(string)
	return s
}

func (h *xackFailOnceHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		return next(ctx, cmds)
	}
}

func TestAuditAsyncIngester_RedeliveryIdempotentDeduplication(t *testing.T) {
	_, rs, repo := setupAuditIngesterRedisEnv(t)
	hook := &xackFailOnceHook{}
	hook.failRemaining.Store(1)
	rs.Client().AddHook(hook)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startAuditIngesterWithConfig(ctx, auditIngesterConfig{
		batchSize:     10,
		flushInterval: 20 * time.Millisecond,
		reclaimIdle:   20 * time.Millisecond,
		reclaimEvery:  25 * time.Millisecond,
		maxRetries:    3,
	})

	PlatformAudit = NewPlatformAuditLog("")
	ha := NewHostAuditLog("")
	aa := NewAgentAuditLog("")

	PlatformAudit.Append(PlatformAuditEntry{Actor: "alice", Method: "POST", Path: "/api/k8s/scale", Action: "scale", Status: 200})
	ha.Append(HostAuditEntry{Actor: "alice", HostID: "h-1", HostName: "node-1", HostIP: "10.0.0.1", SSHUser: "root", Action: "ssh_cmd", Command: "uptime"})
	aa.Append(AgentAuditEntry{Actor: "alice", SessionID: "sess-dup", ToolName: "get_pods"})

	waitUntil(t, 4*time.Second, "redelivery after XACK failure completes with idempotent deduplication", func() bool {
		if hook.failedCalls.Load() < 1 || repo.platBatchCalls.Load() < 2 {
			return false
		}
		pend, err := rs.Client().XPending(context.Background(), store.RedisKeyAuditIngestStream, store.RedisAuditIngestGroup).Result()
		if err != nil || pend.Count != 0 {
			return false
		}
		xlen, err := rs.Client().XLen(context.Background(), store.RedisKeyAuditIngestStream).Result()
		return err == nil && xlen == 0
	})

	p, h, a := repo.counts()
	if p != 1 || h != 1 || a != 1 {
		t.Fatalf("expected idempotent deduplicated counts (1,1,1) after XACK failure + XCLAIM redelivery, got (%d,%d,%d)", p, h, a)
	}
	repo.mu.Lock()
	platEventID := repo.platform[0].EventID
	hostID := repo.host[0].ID
	agentEventID := repo.agent[0].EventID
	repo.mu.Unlock()
	if !strings.HasPrefix(platEventID, "pa-") || !strings.HasPrefix(hostID, "ha-") || !strings.HasPrefix(agentEventID, "aa-") {
		t.Fatalf("expected generated IDs pa-/ha-/aa-, got plat=%q host=%q agent=%q", platEventID, hostID, agentEventID)
	}
}

func TestAuditAsyncIngester_PrunesLegacyAckedHistoryPreservingPendingAndUnconsumed(t *testing.T) {
	_, rs, repo := setupAuditIngesterRedisEnv(t)
	auditStreamMaxLenOverride.Store(6)
	t.Cleanup(func() {
		auditStreamMaxLenOverride.Store(0)
		lastAuditStreamPruneNs.Store(0)
	})
	ctx := context.Background()
	client := rs.Client()

	if err := ensureAuditStreamGroup(ctx, client); err != nil {
		t.Fatalf("ensureAuditStreamGroup failed: %v", err)
	}
	// Seed 4 acked (not XDEL'd) legacy entries + 1 pending + 1 unconsumed (total XLEN = 6 == maxLen)
	for i := 0; i < 6; i++ {
		raw, _ := json.Marshal(platformEntryToStore(PlatformAuditEntry{
			Actor:  "legacy",
			Method: "POST",
			Path:   "/api/legacy",
			Action: "legacy",
			Status: 200,
		}))
		if err := client.XAdd(ctx, &redis.XAddArgs{
			Stream: store.RedisKeyAuditIngestStream,
			Values: map[string]any{"type": auditKindPlatform, "payload": string(raw)},
		}).Err(); err != nil {
			t.Fatalf("XAdd #%d failed: %v", i, err)
		}
	}
	streams, err := client.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    store.RedisAuditIngestGroup,
		Consumer: "legacy-pod",
		Streams:  []string{store.RedisKeyAuditIngestStream, ">"},
		Count:    5,
		Block:    -1,
	}).Result()
	if err != nil || len(streams) == 0 || len(streams[0].Messages) != 5 {
		t.Fatalf("expected 5 delivered messages, got streams=%+v err=%v", streams, err)
	}
	var ackedIDs []string
	for i := 0; i < 4; i++ {
		ackedIDs = append(ackedIDs, streams[0].Messages[i].ID)
	}
	pendingID := streams[0].Messages[4].ID
	if err := client.XAck(ctx, store.RedisKeyAuditIngestStream, store.RedisAuditIngestGroup, ackedIDs...).Err(); err != nil {
		t.Fatalf("legacy XAck failed: %v", err)
	}

	pruned, err := pruneAckedAuditStreamHistory(ctx, client)
	if err != nil {
		t.Fatalf("pruneAckedAuditStreamHistory failed: %v", err)
	}
	if pruned != 4 {
		t.Fatalf("expected 4 acked legacy entries pruned, got %d", pruned)
	}
	xlen, err := client.XLen(ctx, store.RedisKeyAuditIngestStream).Result()
	if err != nil || xlen != 2 {
		t.Fatalf("expected 2 entries remaining (1 pending + 1 unconsumed), got XLEN=%d err=%v", xlen, err)
	}
	pend, err := client.XPending(ctx, store.RedisKeyAuditIngestStream, store.RedisAuditIngestGroup).Result()
	if err != nil || pend.Count != 1 || pend.Lower != pendingID {
		t.Fatalf("expected pending entry %s preserved, got %+v err=%v", pendingID, pend, err)
	}

	// New bounded XADD now has capacity and admits without sync PG fallback
	freshRaw, _ := json.Marshal(platformEntryToStore(PlatformAuditEntry{Actor: "fresh", Method: "POST", Path: "/api/fresh", Action: "fresh", Status: 200}))
	if err := xaddAuditStream(client, auditKindPlatform, freshRaw); err != nil {
		t.Fatalf("expected xaddAuditStream to succeed after legacy history prune, got %v", err)
	}
	if repo.platSyncCalls.Load() != 0 {
		t.Fatalf("expected 0 sync fallback calls, got %d", repo.platSyncCalls.Load())
	}
}

type xaddReplyLostHook struct {
	dropNext atomic.Bool
}

func (h *xaddReplyLostHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

func (h *xaddReplyLostHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		name := strings.ToLower(cmd.Name())
		if err == nil && (name == "evalsha" || name == "eval") && h.dropNext.Load() {
			args := cmd.Args()
			if len(args) > 1 {
				arg1 := strings.TrimSpace(strings.ToLower(toAuditHookArgStr(args[1])))
				if arg1 == strings.ToLower(auditStreamBoundedXAddScript.Hash()) || strings.Contains(arg1, "xadd") {
					h.dropNext.Store(false)
					lostErr := errors.New("simulated i/o timeout after xadd committed")
					cmd.SetErr(lostErr)
					return lostErr
				}
			}
		}
		return err
	}
}

func (h *xaddReplyLostHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		return next(ctx, cmds)
	}
}

func TestAuditAsyncIngester_XAddReplyLostSyncFallbackSharesEventID(t *testing.T) {
	_, rs, repo := setupAuditIngesterRedisEnv(t)
	hook := &xaddReplyLostHook{}
	rs.Client().AddHook(hook)

	// Mark stream ingester active without consumer yet so we control exact ordering
	auditIngesterMu.Lock()
	globalAuditIngester = &auditAsyncIngester{running: true, useStream: true}
	auditIngesterMu.Unlock()
	t.Cleanup(func() {
		auditIngesterMu.Lock()
		globalAuditIngester = nil
		auditIngesterMu.Unlock()
	})

	PlatformAudit = NewPlatformAuditLog("")
	ha := NewHostAuditLog("")
	aa := NewAgentAuditLog("")

	hook.dropNext.Store(true)
	PlatformAudit.Append(PlatformAuditEntry{Actor: "alice", Method: "POST", Path: "/api/scale", Action: "scale", Status: 200})
	hook.dropNext.Store(true)
	ha.Append(HostAuditEntry{Actor: "alice", HostID: "h-1", HostName: "node-1", HostIP: "10.0.0.1", SSHUser: "root", Action: "ssh_cmd", Command: "id"})
	hook.dropNext.Store(true)
	aa.Append(AgentAuditEntry{Actor: "alice", SessionID: "s-lost", ToolName: "get_pods"})

	p, h, a := repo.counts()
	if p != 1 || h != 1 || a != 1 {
		t.Fatalf("expected immediate sync fallback writes (1,1,1), got (%d,%d,%d)", p, h, a)
	}
	if xlen, _ := rs.Client().XLen(context.Background(), store.RedisKeyAuditIngestStream).Result(); xlen != 3 {
		t.Fatalf("expected all 3 committed XADD entries in stream despite lost reply, got XLEN=%d", xlen)
	}

	// Start real stream consumer: redelivery of the 3 stream entries must deduplicate against the sync rows via identical EventID/ID
	auditIngesterMu.Lock()
	globalAuditIngester = nil
	auditIngesterMu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startAuditIngesterWithConfig(ctx, auditIngesterConfig{
		batchSize:     10,
		flushInterval: 20 * time.Millisecond,
		reclaimIdle:   time.Second,
		reclaimEvery:  time.Second,
		maxRetries:    3,
	})

	waitUntil(t, 3*time.Second, "stream entries consumed and XDEL'd", func() bool {
		xlen, err := rs.Client().XLen(context.Background(), store.RedisKeyAuditIngestStream).Result()
		return err == nil && xlen == 0
	})

	p2, h2, a2 := repo.counts()
	if p2 != 1 || h2 != 1 || a2 != 1 {
		t.Fatalf("expected deduplicated counts (1,1,1) when stream entry shares EventID with sync fallback, got (%d,%d,%d)", p2, h2, a2)
	}
}

func TestAuditAsyncIngester_PrunesAckedEntriesAfterHeadPending(t *testing.T) {
	_, rs, repo := setupAuditIngesterRedisEnv(t)
	auditStreamMaxLenOverride.Store(12)
	t.Cleanup(func() {
		auditStreamMaxLenOverride.Store(0)
		lastAuditStreamPruneNs.Store(0)
	})
	ctx := context.Background()
	client := rs.Client()

	if err := ensureAuditStreamGroup(ctx, client); err != nil {
		t.Fatalf("ensureAuditStreamGroup failed: %v", err)
	}
	// Seed 12 entries (== maxLen):
	// #0 pending (head blocker under old prefix algorithm), #1..#5 acked, #6 pending, #7..#10 acked, #11 unconsumed
	for i := 0; i < 12; i++ {
		raw, _ := json.Marshal(platformEntryToStore(PlatformAuditEntry{
			Actor:  "mixed",
			Method: "POST",
			Path:   "/api/mixed",
			Action: "mixed",
			Status: 200,
		}))
		if err := client.XAdd(ctx, &redis.XAddArgs{
			Stream: store.RedisKeyAuditIngestStream,
			Values: map[string]any{"type": auditKindPlatform, "payload": string(raw)},
		}).Err(); err != nil {
			t.Fatalf("XAdd #%d failed: %v", i, err)
		}
	}
	streams, err := client.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    store.RedisAuditIngestGroup,
		Consumer: "mixed-pod",
		Streams:  []string{store.RedisKeyAuditIngestStream, ">"},
		Count:    11,
		Block:    -1,
	}).Result()
	if err != nil || len(streams) == 0 || len(streams[0].Messages) != 11 {
		t.Fatalf("expected 11 delivered messages, got streams=%+v err=%v", streams, err)
	}
	msgs := streams[0].Messages
	var ackedIDs []string
	for i := 0; i < len(msgs); i++ {
		if i == 0 || i == 6 {
			continue
		}
		ackedIDs = append(ackedIDs, msgs[i].ID)
	}
	if err := client.XAck(ctx, store.RedisKeyAuditIngestStream, store.RedisAuditIngestGroup, ackedIDs...).Err(); err != nil {
		t.Fatalf("XAck failed: %v", err)
	}

	pruned, err := pruneAckedAuditStreamHistory(ctx, client)
	if err != nil {
		t.Fatalf("pruneAckedAuditStreamHistory failed: %v", err)
	}
	if pruned != 9 {
		t.Fatalf("expected 9 acked entries pruned behind head pending, got %d", pruned)
	}
	xlen, err := client.XLen(ctx, store.RedisKeyAuditIngestStream).Result()
	if err != nil || xlen != 3 {
		t.Fatalf("expected 3 entries remaining (2 pending + 1 unconsumed), got XLEN=%d err=%v", xlen, err)
	}
	pendList, err := client.XPendingExt(ctx, &redis.XPendingExtArgs{
		Stream: store.RedisKeyAuditIngestStream,
		Group:  store.RedisAuditIngestGroup,
		Start:  "-",
		End:    "+",
		Count:  10,
	}).Result()
	if err != nil || len(pendList) != 2 || pendList[0].ID != msgs[0].ID || pendList[1].ID != msgs[6].ID {
		t.Fatalf("expected both pending entries (%s, %s) preserved, got %+v err=%v", msgs[0].ID, msgs[6].ID, pendList, err)
	}

	// Subsequent bounded XADD succeeds without sync PG fallback
	freshRaw, _ := json.Marshal(platformEntryToStore(PlatformAuditEntry{Actor: "fresh-after-head-pending", Method: "POST", Path: "/api/fresh", Action: "fresh", Status: 200}))
	if err := xaddAuditStream(client, auditKindPlatform, freshRaw); err != nil {
		t.Fatalf("expected xaddAuditStream to admit after tail prune, got %v", err)
	}
	if repo.platSyncCalls.Load() != 0 {
		t.Fatalf("expected 0 sync fallback calls, got %d", repo.platSyncCalls.Load())
	}
}
