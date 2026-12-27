package service

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

type spyAuditRepo struct {
	fakeAuditRepo
	platCalls    atomic.Int32
	hostCalls    atomic.Int32
	summaryCalls atomic.Int32

	prunePlatCalls  atomic.Int32
	pruneHostCalls  atomic.Int32
	pruneAgentCalls atomic.Int32

	prunePlatErr  error
	pruneHostErr  error
	pruneAgentErr error
	lastCutoff    time.Time
}

func (r *spyAuditRepo) ListPlatformLogs(ctx context.Context, f store.AuditPlatformFilter) ([]store.AuditPlatformLog, int, error) {
	r.platCalls.Add(1)
	return r.fakeAuditRepo.ListPlatformLogs(ctx, f)
}

func (r *spyAuditRepo) ListHostLogs(ctx context.Context, f store.AuditHostFilter) ([]store.AuditHostLog, int, error) {
	r.hostCalls.Add(1)
	return r.fakeAuditRepo.ListHostLogs(ctx, f)
}

func (r *spyAuditRepo) CountHostLogsSummary(ctx context.Context, since time.Time) (int, int, error) {
	r.summaryCalls.Add(1)
	return r.fakeAuditRepo.CountHostLogsSummary(ctx, since)
}

func (r *spyAuditRepo) PrunePlatformLogsBefore(ctx context.Context, before time.Time) (int64, error) {
	r.prunePlatCalls.Add(1)
	r.lastCutoff = before
	if r.prunePlatErr != nil {
		return 0, r.prunePlatErr
	}
	return r.fakeAuditRepo.PrunePlatformLogsBefore(ctx, before)
}

func (r *spyAuditRepo) PruneHostLogsBefore(ctx context.Context, before time.Time) (int64, error) {
	r.pruneHostCalls.Add(1)
	if r.pruneHostErr != nil {
		return 0, r.pruneHostErr
	}
	return r.fakeAuditRepo.PruneHostLogsBefore(ctx, before)
}

func (r *spyAuditRepo) PruneAgentLogsBefore(ctx context.Context, before time.Time) (int64, error) {
	r.pruneAgentCalls.Add(1)
	if r.pruneAgentErr != nil {
		return 0, r.pruneAgentErr
	}
	return r.fakeAuditRepo.PruneAgentLogsBefore(ctx, before)
}

type spyAgentCleanerRepo struct {
	*testMemAgentRepo
	cleanCalls atomic.Int32
	cleanErr   error
	deleted    int64
	lastCutoff time.Time
}

func (r *spyAgentCleanerRepo) DeleteExpiredSystemSessions(_ context.Context, cutoff time.Time) (int64, error) {
	r.cleanCalls.Add(1)
	r.lastCutoff = cutoff
	if r.cleanErr != nil {
		return 0, r.cleanErr
	}
	return r.deleted, nil
}

func resetAuditRetentionStateForTest() {
	auditRetentionMu.Lock()
	lastAuditRetentionRun = time.Time{}
	auditRetentionMu.Unlock()
}

func TestRunDailyAuditRetention_PrunesTablesSystemSessionsAndErrorsJoin(t *testing.T) {
	origRT := GetHARuntime()
	origWH := config.GetWebhookConfig()
	t.Cleanup(func() {
		SetHARuntime(origRT)
		config.SetWebhookConfig(origWH)
		resetAuditRetentionStateForTest()
	})

	now := time.Now().UTC()
	oldTs := now.Add(-100 * 24 * time.Hour)
	freshTs := now.Add(-5 * 24 * time.Hour)

	audit := &spyAuditRepo{}
	_ = audit.AppendPlatformLog(context.Background(), store.AuditPlatformLog{Ts: oldTs, Actor: "a", Method: "POST", Path: "/p1", Action: "x"})
	_ = audit.AppendPlatformLog(context.Background(), store.AuditPlatformLog{Ts: freshTs, Actor: "a", Method: "POST", Path: "/p2", Action: "x"})
	_ = audit.AppendHostLog(context.Background(), store.AuditHostLog{ID: "h-old", Ts: oldTs, Actor: "a", Action: "exec", Command: "ls"})
	_ = audit.AppendHostLog(context.Background(), store.AuditHostLog{ID: "h-new", Ts: freshTs, Actor: "a", Action: "exec", Command: "ls"})
	_ = audit.AppendAgentLog(context.Background(), store.AuditAgentLog{Ts: oldTs, SessionID: "s1", ToolName: "t1"})
	_ = audit.AppendAgentLog(context.Background(), store.AuditAgentLog{Ts: freshTs, SessionID: "s2", ToolName: "t2"})

	agentRepo := &spyAgentCleanerRepo{testMemAgentRepo: newTestMemAgentRepo(), deleted: 4}
	SetHARuntime(&HARuntime{Audit: audit, Agent: agentRepo})
	config.SetWebhookConfig(&config.AppConfig{})
	resetAuditRetentionStateForTest()

	if err := RunDailyAuditRetention(context.Background()); err != nil {
		t.Fatalf("RunDailyAuditRetention failed: %v", err)
	}
	if len(audit.platform) != 1 || len(audit.host) != 1 || len(audit.agent) != 1 {
		t.Fatalf("expected 1 remaining row per audit table, got plat=%d host=%d agent=%d",
			len(audit.platform), len(audit.host), len(audit.agent))
	}
	if agentRepo.cleanCalls.Load() != 1 {
		t.Fatalf("expected DeleteExpiredSystemSessions called once, got %d", agentRepo.cleanCalls.Load())
	}

	// Second call within 24h is throttled
	if err := RunDailyAuditRetention(context.Background()); err != nil {
		t.Fatalf("throttled RunDailyAuditRetention failed: %v", err)
	}
	if audit.prunePlatCalls.Load() != 1 || agentRepo.cleanCalls.Load() != 1 {
		t.Fatalf("expected 24h throttle to skip second run, got plat=%d sess=%d",
			audit.prunePlatCalls.Load(), agentRepo.cleanCalls.Load())
	}

	// Disabled (<= 0) skips pruning
	resetAuditRetentionStateForTest()
	zero := 0
	disabledCfg := &config.AppConfig{Audit: config.AuditConfig{AuditRetentionDays: &zero, SystemSessionRetentionDays: &zero}}
	if err := runDailyAuditRetention(context.Background(), disabledCfg); err != nil {
		t.Fatalf("disabled runDailyAuditRetention failed: %v", err)
	}
	if audit.prunePlatCalls.Load() != 1 || agentRepo.cleanCalls.Load() != 1 {
		t.Fatalf("disabled retention must not invoke prune/delete")
	}

	// Per-table errors are joined without short-circuiting other tables
	resetAuditRetentionStateForTest()
	errPlat := errors.New("plat boom")
	errSess := errors.New("sess boom")
	audit.prunePlatErr = errPlat
	agentRepo.cleanErr = errSess
	err := RunDailyAuditRetention(context.Background())
	if !errors.Is(err, errPlat) || !errors.Is(err, errSess) {
		t.Fatalf("expected errors.Join to wrap both errors, got %v", err)
	}
	if audit.pruneHostCalls.Load() != 2 || audit.pruneAgentCalls.Load() != 2 {
		t.Fatalf("expected host & agent pruning to continue despite platform error")
	}
	if !strings.Contains(err.Error(), "audit_platform_logs") || !strings.Contains(err.Error(), "agent_sessions") {
		t.Fatalf("unexpected joined error string: %v", err)
	}
}

func TestHostAudit_SummaryCountsCachingAndDirectUserIDQuery(t *testing.T) {
	origRT := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(origRT) })

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	audit := &spyAuditRepo{}
	_ = audit.AppendHostLog(context.Background(), store.AuditHostLog{ID: "h1", UserID: "u-1", Actor: "alice", HostID: "host-1", RiskLevel: "normal"})
	_ = audit.AppendHostLog(context.Background(), store.AuditHostLog{ID: "h2", UserID: "u-2", Actor: "bob", HostID: "host-1", RiskLevel: "high_risk_blocked"})
	_ = audit.AppendHostLog(context.Background(), store.AuditHostLog{ID: "h3", UserID: "u-2", Actor: "bob", HostID: "host-1", RiskLevel: "warning"})
	_ = audit.AppendPlatformLog(context.Background(), store.AuditPlatformLog{UserID: "u-1", Actor: "alice", Method: "POST", Path: "/p1", Action: "a1"})
	_ = audit.AppendPlatformLog(context.Background(), store.AuditPlatformLog{UserID: "u-2", Actor: "bob", Method: "POST", Path: "/p2", Action: "a2"})

	SetHARuntime(&HARuntime{Audit: audit, Redis: rs})

	// 1. SummaryCounts queries PG once, populates Valkey key kubea:audit:{host_cnt}:summary and in-process cache
	ha1 := NewHostAuditLog("")
	tot, hr := ha1.SummaryCounts(context.Background())
	if tot != 3 || hr != 2 || audit.summaryCalls.Load() != 1 {
		t.Fatalf("first SummaryCounts = (%d, %d) calls=%d, want (3, 2) calls=1", tot, hr, audit.summaryCalls.Load())
	}
	if !mr.Exists("kubea:audit:{host_cnt}:summary") {
		t.Fatal("expected Valkey key kubea:audit:{host_cnt}:summary to be populated")
	}
	// Second call hits in-process cache (no PG query)
	tot2, hr2 := ha1.SummaryCounts(context.Background())
	if tot2 != 3 || hr2 != 2 || audit.summaryCalls.Load() != 1 {
		t.Fatalf("cached SummaryCounts = (%d, %d) calls=%d, want (3, 2) calls=1", tot2, hr2, audit.summaryCalls.Load())
	}
	// Fresh HostAuditLog instance (simulating second replica) hits Valkey cache (still 1 PG query)
	ha2 := NewHostAuditLog("")
	tot3, hr3 := ha2.SummaryCounts(context.Background())
	if tot3 != 3 || hr3 != 2 || audit.summaryCalls.Load() != 1 {
		t.Fatalf("Valkey-cached SummaryCounts = (%d, %d) calls=%d, want (3, 2) calls=1", tot3, hr3, audit.summaryCalls.Load())
	}

	// 2. Direct SQL UserID queries (no 200-row O(N^2) loop)
	hTot, hItems := ha1.ListWithUserFilter("u-2", store.AuditHostFilter{Page: 1, PageSize: 1})
	if hTot != 2 || len(hItems) != 2 || audit.hostCalls.Load() != 1 {
		t.Fatalf("HostAudit.ListWithUserFilter = (total=%d, len=%d, calls=%d), want single repo call", hTot, len(hItems), audit.hostCalls.Load())
	}
	pa := NewPlatformAuditLog("")
	pTot, pItems := pa.ListWithUserFilter("u-2", store.AuditPlatformFilter{Page: 1, PageSize: 1})
	if pTot != 1 || len(pItems) != 1 || pItems[0].UserID != "u-2" || audit.platCalls.Load() != 1 {
		t.Fatalf("PlatformAudit.ListWithUserFilter = (total=%d, items=%+v, calls=%d), want single repo call", pTot, pItems, audit.platCalls.Load())
	}
}
