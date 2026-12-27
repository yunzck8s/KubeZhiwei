package service

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

type slaCacheTestConn struct {
	driver.Conn
	version         atomic.Int64
	queriesMu       sync.Mutex
	queries         []string
	budget30dHits   atomic.Int32
	ifaceBudgetHits atomic.Int32
	svcBudgetHits   atomic.Int32
	trendHits       atomic.Int32
	topHits         atomic.Int32
	domainsHits     atomic.Int32
	pathsHits       atomic.Int32
	activeHits      atomic.Int32
	evalHits        atomic.Int32
}

func (c *slaCacheTestConn) resetCounts() {
	c.queriesMu.Lock()
	c.queries = nil
	c.queriesMu.Unlock()
	c.budget30dHits.Store(0)
	c.ifaceBudgetHits.Store(0)
	c.svcBudgetHits.Store(0)
	c.trendHits.Store(0)
	c.topHits.Store(0)
	c.domainsHits.Store(0)
	c.pathsHits.Store(0)
	c.activeHits.Store(0)
	c.evalHits.Store(0)
}

func (c *slaCacheTestConn) recordQuery(query string) {
	c.queriesMu.Lock()
	c.queries = append(c.queries, query)
	c.queriesMu.Unlock()
}

func (c *slaCacheTestConn) QueryRow(_ context.Context, query string, _ ...any) driver.Row {
	c.recordQuery(query)
	return &slaCacheTestRow{}
}

type slaCacheTestRow struct {
	driver.Row
}

func (r *slaCacheTestRow) Scan(dest ...any) error {
	// Used by scoped 30d total (2), GetOverview rawQ (3), and fetchRawMetrics (4)
	switch len(dest) {
	case 2:
		*dest[0].(*uint64) = 1500
		*dest[1].(*uint64) = 1470
	case 3:
		*dest[0].(*uint64) = 2
		*dest[1].(*uint64) = 3
		*dest[2].(*float64) = 0.05
	case 4:
		*dest[0].(*uint64) = 100
		*dest[1].(*uint64) = 98
		*dest[2].(*float64) = 12.5
		*dest[3].(*[]float64) = []float64{0.05, 0.09, 0.15, 0.25}
	}
	return nil
}

func (c *slaCacheTestConn) Query(_ context.Context, query string, _ ...any) (driver.Rows, error) {
	c.recordQuery(query)
	v := uint64(c.version.Load())
	switch {
	case strings.Contains(query, "SELECT DISTINCT domain"):
		c.domainsHits.Add(1)
		return &multiSliceTestRows{rows: [][]any{
			{"api.example.com"},
		}}, nil
	case strings.Contains(query, "SELECT DISTINCT path"):
		c.pathsHits.Add(1)
		return &multiSliceTestRows{rows: [][]any{
			{"/api/v1/orders"},
		}}, nil
	case strings.Contains(query, "AS time_bucket"):
		c.trendHits.Add(1)
		return &multiSliceTestRows{rows: [][]any{
			{time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC), float64(10 + v), float64(1.0), float64(2.0), float64(0.1), float64(0.05), float64(0.08), float64(0.12), float64(0.2), float64(0.99)},
		}}, nil
	case strings.Contains(query, "GROUP BY path HAVING total_count >= 5"):
		c.topHits.Add(1)
		return &multiSliceTestRows{rows: [][]any{
			{"/api/v1/orders", uint64(100 + v), uint64(98), float64(10.0), []float64{0.05, 0.08, 0.12, 0.20}},
		}}, nil
	case strings.Contains(query, "SELECT path, sum(total_requests) AS total"):
		c.activeHits.Add(1)
		return &multiSliceTestRows{rows: [][]any{
			{"/api/v1/orders", uint64(200)},
		}}, nil
	case strings.Contains(query, "GROUP BY domain, path HAVING total >= 5") && strings.Contains(query, "quantilesMerge"):
		return &multiSliceTestRows{rows: [][]any{
			{"api.example.com", "/api/v1/orders", uint64(200), uint64(198), float64(20.0), []float64{0.05, 0.08, 0.12, 0.20}},
			{"", "/api/v1/orders", uint64(100), uint64(95), float64(10.0), []float64{0.04, 0.07, 0.11, 0.18}},
		}}, nil
	case strings.Contains(query, "GROUP BY domain, path HAVING total >= 5"):
		return &multiSliceTestRows{rows: [][]any{
			{"api.example.com", "/api/v1/orders", uint64(200), uint64(198)},
		}}, nil
	case strings.Contains(query, "GROUP BY domain, path") && strings.Contains(query, "HAVING total >="):
		return &multiSliceTestRows{}, nil
	case strings.Contains(query, "HAVING cur_total > 0") && strings.Contains(query, "GROUP BY domain, path"):
		c.evalHits.Add(1)
		return &multiSliceTestRows{}, nil
	case strings.Contains(query, "GROUP BY domain, path, status"):
		return &multiSliceTestRows{}, nil
	case strings.Contains(query, "GROUP BY domain, path") && !strings.Contains(query, "bucket_idx"):
		if !strings.Contains(query, "AND path = ?") && !strings.Contains(query, "AND path IN ?") {
			return nil, fmt.Errorf("unexpected unbounded GROUP BY domain, path query: %s", query)
		}
		c.ifaceBudgetHits.Add(1)
		return &multiSliceTestRows{rows: [][]any{
			{"api.example.com", "/api/v1/orders", uint64(1000), uint64(990)},
			{"", "/api/v1/orders", uint64(500), uint64(480)},
		}}, nil
	case strings.Contains(query, "GROUP BY domain") && !strings.Contains(query, "HAVING total > 0") && !strings.Contains(query, "domain, path"):
		c.budget30dHits.Add(1)
		return &multiSliceTestRows{rows: [][]any{
			{"api.example.com", uint64(1000), uint64(990)},
			{"", uint64(500), uint64(480)},
		}}, nil
	case strings.Contains(query, "GROUP BY domain HAVING total > 0"):
		return &multiSliceTestRows{rows: [][]any{
			{"api.example.com", uint64(200 + v), uint64(198), float64(20.0), []float64{0.05, 0.08, 0.12, 0.20}},
		}}, nil
	case strings.Contains(query, "GROUP BY service") && strings.Contains(query, "groupUniqArray(domain)") && !strings.Contains(query, "bucket_idx"):
		return &multiSliceTestRows{rows: [][]any{
			{"orders", uint64(300), uint64(293), float64(30.0), []float64{0.05, 0.08, 0.12, 0.20}, []string{"", "api.example.com"}},
		}}, nil
	case strings.Contains(query, "GROUP BY service") && !strings.Contains(query, "bucket_idx") && !strings.Contains(query, "HAVING service != '' AND total >="):
		c.svcBudgetHits.Add(1)
		return &multiSliceTestRows{rows: [][]any{
			{"orders", uint64(1500), uint64(1470)},
		}}, nil
	case strings.Contains(query, "GROUP BY domain, path, bucket_idx"):
		c.evalHits.Add(1)
		return &multiSliceTestRows{}, nil
	default:
		return &multiSliceTestRows{}, nil
	}
}

func newTestSLAAlertClickHouse(t *testing.T, conn driver.Conn) (*ClickHouseService, *SLASettingsManager) {
	t.Helper()
	mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "sla_settings.json"))
	s := mgr.GetLocal()
	s.ServiceMappings = []config.ServiceRouteMappingConfig{{PathPrefix: "/api/v1/orders", Service: "orders"}}
	if _, err := mgr.UpdateLocal(s); err != nil {
		t.Fatalf("UpdateLocal failed: %v", err)
	}
	ch := &ClickHouseService{
		conn:        conn,
		config:      &config.AppConfig{},
		slaSettings: mgr,
	}
	return ch, mgr
}

func TestSLACache_EmptyDomainSentinelSeparation(t *testing.T) {
	_, _ = setupQueryCacheTestRedis(t)
	conn := &slaCacheTestConn{}
	ch, _ := newTestSLAAlertClickHouse(t, conn)
	ctx := context.Background()

	// 1. Trend: "" vs EmptyDomainSentinel must never share cache entries
	if _, err := ch.GetTrendContext(ctx, "", "/api/v1/orders", "1h", ""); err != nil {
		t.Fatalf("GetTrendContext('') failed: %v", err)
	}
	if _, err := ch.GetTrendContext(ctx, "", "/api/v1/orders", "1h", ""); err != nil {
		t.Fatalf("GetTrendContext('') cached hit failed: %v", err)
	}
	if conn.trendHits.Load() != 1 {
		t.Fatalf("expected 1 ClickHouse query for '' trend, got %d", conn.trendHits.Load())
	}

	if _, err := ch.GetTrendContext(ctx, EmptyDomainSentinel, "/api/v1/orders", "1h", ""); err != nil {
		t.Fatalf("GetTrendContext(EmptyDomainSentinel) failed: %v", err)
	}
	if _, err := ch.GetTrendContext(ctx, EmptyDomainSentinel, "/api/v1/orders", "1h", ""); err != nil {
		t.Fatalf("GetTrendContext(EmptyDomainSentinel) cached hit failed: %v", err)
	}
	if conn.trendHits.Load() != 2 {
		t.Fatalf("expected separate cache miss for EmptyDomainSentinel trend (total 2), got %d", conn.trendHits.Load())
	}

	// Verify SQL for "" did not enforce domain = '' while EmptyDomainSentinel did
	if strings.Contains(conn.queries[0], "AND domain = ''") {
		t.Fatalf("all-domains query must not filter domain = '', SQL: %s", conn.queries[0])
	}
	if !strings.Contains(conn.queries[1], "AND domain = ''") {
		t.Fatalf("EmptyDomainSentinel query must filter domain = '', SQL: %s", conn.queries[1])
	}

	// 2. V8 GetMonitorDomains & GetMonitorPaths: bounded to 7d + sentinel separation
	conn.resetCounts()
	domains, err := ch.GetMonitorDomainsContext(ctx)
	if err != nil || len(domains) != 1 {
		t.Fatalf("GetMonitorDomainsContext failed: domains=%v err=%v", domains, err)
	}
	if _, err := ch.GetMonitorDomainsContext(ctx); err != nil {
		t.Fatalf("GetMonitorDomainsContext second call failed: %v", err)
	}
	if conn.domainsHits.Load() != 1 {
		t.Fatalf("expected GetMonitorDomains cached on 2nd call, hits=%d", conn.domainsHits.Load())
	}
	if !strings.Contains(conn.queries[0], "INTERVAL 7 DAY") || !strings.Contains(conn.queries[0], "domain != ''") {
		t.Fatalf("GetMonitorDomains SQL must bound to 7 DAY and exclude empty domain: %s", conn.queries[0])
	}

	conn.resetCounts()
	if _, err := ch.GetMonitorPathsContext(ctx, ""); err != nil {
		t.Fatalf("GetMonitorPathsContext('') failed: %v", err)
	}
	if _, err := ch.GetMonitorPathsContext(ctx, EmptyDomainSentinel); err != nil {
		t.Fatalf("GetMonitorPathsContext(EmptyDomainSentinel) failed: %v", err)
	}
	if _, err := ch.GetMonitorPathsContext(ctx, EmptyDomainSentinel); err != nil {
		t.Fatalf("GetMonitorPathsContext(EmptyDomainSentinel) 2nd call failed: %v", err)
	}
	if conn.pathsHits.Load() != 2 {
		t.Fatalf("expected 2 path queries ('' vs __EMPTY__, 3rd call cached), got %d", conn.pathsHits.Load())
	}
	if !strings.Contains(conn.queries[1], "INTERVAL 7 DAY") || !strings.Contains(conn.queries[1], "AND domain = ''") {
		t.Fatalf("GetMonitorPaths(EmptyDomainSentinel) SQL must bound to 7 DAY and filter domain='': %s", conn.queries[1])
	}

	// 3. DomainAllowlist change must produce a separate cache key
	ch.config.Monitor.DomainAllowlist = []string{"example.com"}
	if _, err := ch.GetMonitorDomainsContext(ctx); err != nil {
		t.Fatalf("GetMonitorDomainsContext(allowlist) failed: %v", err)
	}
	if conn.domainsHits.Load() != 1 {
		t.Fatalf("expected new cache miss when DomainAllowlist changes, got domainsHits=%d", conn.domainsHits.Load())
	}
}

func TestSLACache_SharedBudget30dAcrossEndpoints(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)
	conn := &slaCacheTestConn{}
	ch, _ := newTestSLAAlertClickHouse(t, conn)
	ctx := context.Background()

	// 1. GetOverview populates shared budget30d_domains cache (GROUP BY domain)
	ovAll, err := ch.GetOverviewContext(ctx, "", "", "24h")
	if err != nil {
		t.Fatalf("GetOverviewContext('') failed: %v", err)
	}
	if ovAll.BudgetTotalRequests != 1500 || ovAll.BudgetConsumedErrors != 30 {
		t.Fatalf("expected combined 30d budget (1500 total, 30 err), got total=%d err=%d", ovAll.BudgetTotalRequests, ovAll.BudgetConsumedErrors)
	}
	for _, k := range mr.Keys() {
		if strings.Contains(k, ":budget30d:") {
			t.Fatalf("unexpected legacy unbounded :budget30d: cache key %s", k)
		}
	}

	// 2. GetInterfaceSLOsWithPath uses targeted path-filtered 30d query (never unbounded GROUP BY domain, path)
	ifaces, err := ch.GetInterfaceSLOsWithPathContext(ctx, "", "", "", "24h", 50)
	if err != nil || len(ifaces) != 2 {
		t.Fatalf("GetInterfaceSLOsWithPathContext failed: len=%d err=%v", len(ifaces), err)
	}
	if conn.ifaceBudgetHits.Load() != 1 {
		t.Fatalf("expected 1 targeted interface budget query for 24h, got %d", conn.ifaceBudgetHits.Load())
	}

	// 3. GetServiceSLOs uses targeted GROUP BY service 30d query
	svcs, err := ch.GetServiceSLOsContext(ctx, "", "24h", 50)
	if err != nil || len(svcs) != 1 {
		t.Fatalf("GetServiceSLOsContext failed: len=%d err=%v", len(svcs), err)
	}
	if svcs[0].BudgetTotalRequests != 1500 || svcs[0].BudgetConsumedErrors != 30 {
		t.Fatalf("expected service 30d budget 1500/30, got %d/%d", svcs[0].BudgetTotalRequests, svcs[0].BudgetConsumedErrors)
	}
	if conn.svcBudgetHits.Load() != 1 {
		t.Fatalf("expected 1 targeted service budget query for 24h, got %d", conn.svcBudgetHits.Load())
	}

	// 4. GetDomainSLOSummaries reuses shared budget30d_domains cache + targeted error-only path check
	domSums, err := ch.GetDomainSLOSummariesContext(ctx, "24h")
	if err != nil || len(domSums) != 1 || domSums[0].Domain != "api.example.com" {
		t.Fatalf("GetDomainSLOSummariesContext failed: %+v err=%v", domSums, err)
	}

	// 5. GetOverview(EmptyDomainSentinel) reuses shared budget30d_domains cache and isolates only domain=''
	ovEmpty, err := ch.GetOverviewContext(ctx, EmptyDomainSentinel, "", "24h")
	if err != nil {
		t.Fatalf("GetOverviewContext(EmptyDomainSentinel) failed: %v", err)
	}
	if ovEmpty.BudgetTotalRequests != 500 || ovEmpty.BudgetConsumedErrors != 20 {
		t.Fatalf("expected EmptyDomainSentinel 30d budget (500 total, 20 err), got total=%d err=%d", ovEmpty.BudgetTotalRequests, ovEmpty.BudgetConsumedErrors)
	}

	if conn.budget30dHits.Load() != 1 {
		t.Fatalf("expected shared budget30d_domains ClickHouse query to run once across overview & domain summaries, got %d", conn.budget30dHits.Load())
	}

	// 6. 30d window reuses Step 1 results directly for interfaces & services (0 extra budget queries)
	ifaceBefore := conn.ifaceBudgetHits.Load()
	svcBefore := conn.svcBudgetHits.Load()
	if _, err := ch.GetInterfaceSLOsWithPathContext(ctx, "", "", "", "30d", 50); err != nil {
		t.Fatalf("GetInterfaceSLOsWithPathContext(30d) failed: %v", err)
	}
	if _, err := ch.GetServiceSLOsContext(ctx, "", "30d", 50); err != nil {
		t.Fatalf("GetServiceSLOsContext(30d) failed: %v", err)
	}
	if conn.ifaceBudgetHits.Load() != ifaceBefore || conn.svcBudgetHits.Load() != svcBefore {
		t.Fatalf("expected 0 extra 30d budget queries for 30d timeRange, got iface +%d svc +%d",
			conn.ifaceBudgetHits.Load()-ifaceBefore, conn.svcBudgetHits.Load()-svcBefore)
	}

	// 7. Scoped single-path and service-filtered GetOverview use targeted 30d total query (no budget30d_domains scan)
	if ovPath, err := ch.GetOverviewContext(ctx, "", "/api/v1/orders", "24h"); err != nil || ovPath.BudgetTotalRequests != 1500 {
		t.Fatalf("GetOverviewContext(path) failed: ov=%+v err=%v", ovPath, err)
	}
	if ovSvc, err := ch.GetOverviewWithPathsContext(ctx, "", "", []string{"/api/v1/orders", "/api/v1/pay"}, true, "24h"); err != nil || ovSvc.BudgetTotalRequests != 1500 {
		t.Fatalf("GetOverviewWithPathsContext(paths) failed: ov=%+v err=%v", ovSvc, err)
	}
	if conn.budget30dHits.Load() != 1 {
		t.Fatalf("scoped overview must not trigger extra budget30d_domains query, got %d", conn.budget30dHits.Load())
	}
}

func TestSLACache_NoCacheAndBumpDomainVersion(t *testing.T) {
	_, _ = setupQueryCacheTestRedis(t)
	conn := &slaCacheTestConn{}
	ch, _ := newTestSLAAlertClickHouse(t, conn)
	ctx := context.Background()

	// Seed top cache (v=0 -> count=100)
	res1, err := ch.GetTopContext(ctx, "", "", "1h")
	if err != nil || len(res1.SlowPaths) != 1 || res1.SlowPaths[0].Count != 100 {
		t.Fatalf("initial GetTopContext unexpected: %+v err=%v", res1, err)
	}

	// Bump version on underlying mock and read with nocache -> bypasses & refills cache
	conn.version.Store(5)
	res2, err := ch.GetTopContext(WithSLANoCache(ctx, true), "", "", "1h")
	if err != nil || res2.SlowPaths[0].Count != 105 {
		t.Fatalf("nocache GetTopContext expected 105, got %+v err=%v", res2, err)
	}

	// Subsequent normal read hits the refilled 105 without querying ClickHouse
	res3, err := ch.GetTopContext(ctx, "", "", "1h")
	if err != nil || res3.SlowPaths[0].Count != 105 || conn.topHits.Load() != 2 {
		t.Fatalf("expected refilled cache hit (count=105, topHits=2), got %+v topHits=%d err=%v", res3, conn.topHits.Load(), err)
	}

	// BumpQueryCacheDomainVersion invalidates SLA domain cache immediately
	conn.version.Store(9)
	BumpQueryCacheDomainVersion(ctx, "sla")
	res4, err := ch.GetTopContext(ctx, "", "", "1h")
	if err != nil || res4.SlowPaths[0].Count != 109 || conn.topHits.Load() != 3 {
		t.Fatalf("expected recompute after BumpQueryCacheDomainVersion (count=109, topHits=3), got %+v topHits=%d err=%v", res4, conn.topHits.Load(), err)
	}
}

func TestSLACache_AlertEvalHitAndFallback(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)
	conn := &slaCacheTestConn{}
	ch, mgr := newTestSLAAlertClickHouse(t, conn)
	ctx := context.Background()

	s := mgr.GetLocal()
	s.AlertEnabled = true
	if _, err := mgr.UpdateLocal(s); err != nil {
		t.Fatalf("UpdateLocal(AlertEnabled=true) failed: %v", err)
	}

	alertSvc := NewNginxMonitorAlertService(ch, nil, nil, nil)
	alertSvc.settingsGetter = mgr.GetLocal

	// 1. Leader publishes SLAAlertEvalSummary -> EvaluateCurrentRules(ctx, "") hits QueryCacheReadRaw with 0 CH queries
	leaderSummary := &SLAAlertEvalSummary{
		AlertEnabled:   true,
		EvaluatedAt:    "2026-11-25T08:00:00Z",
		TotalTriggered: 2,
		Rules:          []SLARulePosture{{RuleID: "r1", Name: "test"}},
	}
	publishSLAAlertEvalSummaryWithMeta(ctx, leaderSummary, 60*time.Second, s, ch.domainAllowlistSignature())
	if !mr.Exists(store.RedisKeySLAAlertEvalSummary()) {
		t.Fatalf("expected %s to exist in Valkey", store.RedisKeySLAAlertEvalSummary())
	}
	const legacySummaryKey = "kubea:sla:{eval}:summary"
	if mr.Exists(legacySummaryKey) {
		t.Fatalf("new envelope publisher must not write to legacy unversioned key %s", legacySummaryKey)
	}
	if _, ok := QueryCacheReadRaw[*SLAAlertEvalSummary](ctx, legacySummaryKey); ok {
		t.Fatalf("legacy unversioned key %s must remain unreadable miss during rolling upgrade", legacySummaryKey)
	}

	got, err := alertSvc.EvaluateCurrentRules(ctx, "")
	if err != nil || got.TotalTriggered != 2 || conn.evalHits.Load() != 0 {
		t.Fatalf("expected raw cache hit with 0 ClickHouse queries, got %+v evalHits=%d err=%v", got, conn.evalHits.Load(), err)
	}

	// 2. nocache=1 falls back to QueryCacheGetOrCompute and recomputes from ClickHouse
	gotNoCache, err := alertSvc.EvaluateCurrentRules(WithSLANoCache(ctx, true), "")
	if err != nil || gotNoCache.TotalTriggered != 0 || conn.evalHits.Load() == 0 {
		t.Fatalf("expected nocache fallback compute, got %+v evalHits=%d err=%v", gotNoCache, conn.evalHits.Load(), err)
	}

	// 3. domain != "" bypasses leader raw key and caches per-domain via QueryCacheGetOrCompute
	conn.resetCounts()
	if _, err := alertSvc.EvaluateCurrentRules(ctx, "api.example.com"); err != nil {
		t.Fatalf("EvaluateCurrentRules(domain) failed: %v", err)
	}
	firstDomainHits := conn.evalHits.Load()
	if firstDomainHits == 0 {
		t.Fatalf("expected ClickHouse query on domain-filtered alert-eval miss")
	}
	if _, err := alertSvc.EvaluateCurrentRules(ctx, "api.example.com"); err != nil {
		t.Fatalf("EvaluateCurrentRules(domain) cached call failed: %v", err)
	}
	if conn.evalHits.Load() != firstDomainHits {
		t.Fatalf("expected domain-filtered alert-eval hit cache, hits %d -> %d", firstDomainHits, conn.evalHits.Load())
	}

	// 4. alert_enabled=false skips leader raw key and caches disabled posture via QueryCacheGetOrCompute
	s.AlertEnabled = false
	if _, err := mgr.UpdateLocal(s); err != nil {
		t.Fatalf("UpdateLocal(AlertEnabled=false) failed: %v", err)
	}
	conn.resetCounts()
	gotDisabled, err := alertSvc.EvaluateCurrentRules(ctx, "")
	if err != nil || gotDisabled.AlertEnabled {
		t.Fatalf("expected alert_enabled=false fallback posture, got %+v err=%v", gotDisabled, err)
	}
	if conn.evalHits.Load() == 0 {
		t.Fatalf("expected ClickHouse query when alert_enabled=false")
	}
	hitsAfterDisabled := conn.evalHits.Load()
	if _, err := alertSvc.EvaluateCurrentRules(ctx, ""); err != nil {
		t.Fatalf("second disabled alert-eval failed: %v", err)
	}
	if conn.evalHits.Load() != hitsAfterDisabled {
		t.Fatalf("expected second alert_enabled=false call to hit QueryCacheGetOrCompute cache")
	}
}

func TestSLACache_WindowAlignmentAndActivePathsSeparation(t *testing.T) {
	_, _ = setupQueryCacheTestRedis(t)
	conn := &slaCacheTestConn{}
	ch, _ := newTestSLAAlertClickHouse(t, conn)
	ctx := context.Background()

	now := time.Date(2026, 11, 25, 8, 7, 43, 0, time.UTC)
	_, end1h, ttl1h := slaTimeRangeCacheWindow("1h", now)
	if ttl1h != 60*time.Second || !end1h.Equal(time.Date(2026, 11, 25, 8, 7, 0, 0, time.UTC)) {
		t.Fatalf("unexpected 1h window alignment: end=%v ttl=%v", end1h, ttl1h)
	}
	_, end6h, ttl6h := slaTimeRangeCacheWindow("6h", now)
	if ttl6h != 60*time.Second || !end6h.Equal(time.Date(2026, 11, 25, 8, 7, 0, 0, time.UTC)) {
		t.Fatalf("unexpected 6h window alignment: end=%v ttl=%v", end6h, ttl6h)
	}
	for _, rng := range []string{"24h", "7d", "30d"} {
		_, endLong, ttlLong := slaTimeRangeCacheWindow(rng, now)
		if ttlLong != 5*time.Minute || !endLong.Equal(time.Date(2026, 11, 25, 8, 5, 0, 0, time.UTC)) {
			t.Fatalf("unexpected %s window alignment: end=%v ttl=%v", rng, endLong, ttlLong)
		}
	}

	// listActivePaths distinguishes "" vs EmptyDomainSentinel
	start := end1h.Add(-time.Hour)
	p1, err := ch.listActivePaths(ctx, start, end1h, "", 100)
	if err != nil || !reflect.DeepEqual(p1, []string{"/api/v1/orders"}) {
		t.Fatalf("listActivePaths('') failed: %v err=%v", p1, err)
	}
	if _, err := ch.listActivePaths(ctx, start, end1h, "", 100); err != nil {
		t.Fatalf("listActivePaths('') 2nd call failed: %v", err)
	}
	if _, err := ch.listActivePaths(ctx, start, end1h, EmptyDomainSentinel, 100); err != nil {
		t.Fatalf("listActivePaths(EmptyDomainSentinel) failed: %v", err)
	}
	if conn.activeHits.Load() != 2 {
		t.Fatalf("expected 2 listActivePaths queries ('' vs __EMPTY__), got %d", conn.activeHits.Load())
	}
}

type scopedBudgetTestConn struct {
	slaCacheTestConn
	budgetQueries []string
	budgetArgs    [][]any
}

func (c *scopedBudgetTestConn) Query(ctx context.Context, query string, args ...any) (driver.Rows, error) {
	if strings.Contains(query, "GROUP BY domain") &&
		!strings.Contains(query, "domain, path") &&
		!strings.Contains(query, "HAVING total") {
		c.recordQuery(query)
		c.budget30dHits.Add(1)
		c.budgetQueries = append(c.budgetQueries, query)
		c.budgetArgs = append(c.budgetArgs, append([]any(nil), args...))

		switch {
		case strings.Contains(query, "AND domain = ''"):
			return &multiSliceTestRows{rows: [][]any{
				{"", uint64(420), uint64(400)},
			}}, nil
		case strings.Contains(query, "AND domain = ?"):
			return &multiSliceTestRows{rows: [][]any{
				{"other.internal", uint64(310), uint64(300)},
			}}, nil
		default:
			return &multiSliceTestRows{rows: [][]any{
				{"api.allowed.com", uint64(1000), uint64(990)},
				{"www.allowed.com", uint64(200), uint64(195)},
			}}, nil
		}
	}
	if strings.Contains(query, "GROUP BY domain, path") &&
		!strings.Contains(query, "bucket_idx") &&
		!strings.Contains(query, "quantilesMerge") &&
		!strings.Contains(query, "HAVING total >=") {
		if !strings.Contains(query, "AND path = ?") && !strings.Contains(query, "AND path IN ?") {
			return nil, fmt.Errorf("unexpected unbounded GROUP BY domain, path query: %s", query)
		}
		c.recordQuery(query)
		c.ifaceBudgetHits.Add(1)
		switch {
		case strings.Contains(query, "AND domain = ''"):
			return &multiSliceTestRows{rows: [][]any{
				{"", "/api/v1/orders", uint64(420), uint64(400)},
			}}, nil
		case strings.Contains(query, "AND domain = ?"):
			return &multiSliceTestRows{rows: [][]any{
				{"other.internal", "/api/v1/orders", uint64(310), uint64(300)},
			}}, nil
		default:
			return &multiSliceTestRows{rows: [][]any{
				{"api.allowed.com", "/api/v1/orders", uint64(1000), uint64(990)},
			}}, nil
		}
	}
	if strings.Contains(query, "GROUP BY service") && !strings.Contains(query, "groupUniqArray") && !strings.Contains(query, "bucket_idx") && !strings.Contains(query, "HAVING service != '' AND total >=") {
		c.recordQuery(query)
		c.svcBudgetHits.Add(1)
		return &multiSliceTestRows{rows: [][]any{
			{"orders", uint64(310), uint64(300)},
		}}, nil
	}
	if strings.Contains(query, "GROUP BY domain, path") && strings.Contains(query, "quantilesMerge") {
		c.recordQuery(query)
		return &multiSliceTestRows{rows: [][]any{
			{"", "/api/v1/orders", uint64(420), uint64(400), float64(42.0), []float64{0.04, 0.07, 0.11, 0.18}},
			{"other.internal", "/api/v1/orders", uint64(310), uint64(300), float64(31.0), []float64{0.04, 0.07, 0.11, 0.18}},
			{"api.allowed.com", "/api/v1/orders", uint64(1000), uint64(990), float64(100.0), []float64{0.05, 0.08, 0.12, 0.20}},
		}}, nil
	}
	return c.slaCacheTestConn.Query(ctx, query, args...)
}

func TestSLACache_Budget30dScopeWithAllowlist(t *testing.T) {
	_, _ = setupQueryCacheTestRedis(t)
	conn := &scopedBudgetTestConn{}
	ch, _ := newTestSLAAlertClickHouse(t, conn)
	ch.config.Monitor.DomainAllowlist = []string{"allowed.com"}
	ctx := context.Background()

	// 1. Global ("") populates allowlist-filtered budget30d
	ovGlobal, err := ch.GetOverviewContext(ctx, "", "", "24h")
	if err != nil {
		t.Fatalf("GetOverviewContext('') failed: %v", err)
	}
	if ovGlobal.BudgetTotalRequests != 1200 || ovGlobal.BudgetConsumedErrors != 15 {
		t.Fatalf("expected global allowlist 30d budget 1200/15, got %d/%d", ovGlobal.BudgetTotalRequests, ovGlobal.BudgetConsumedErrors)
	}
	if conn.budget30dHits.Load() != 1 {
		t.Fatalf("expected 1 budget30d query for global, got %d", conn.budget30dHits.Load())
	}

	// 2. Allowlisted domain ("api.allowed.com") reuses global budget30d cache key without new ClickHouse query
	ovAllowed, err := ch.GetOverviewContext(ctx, "api.allowed.com", "", "24h")
	if err != nil {
		t.Fatalf("GetOverviewContext('api.allowed.com') failed: %v", err)
	}
	if ovAllowed.BudgetTotalRequests != 1000 || ovAllowed.BudgetConsumedErrors != 10 {
		t.Fatalf("expected api.allowed.com 30d budget 1000/10 from global cache, got %d/%d", ovAllowed.BudgetTotalRequests, ovAllowed.BudgetConsumedErrors)
	}
	if conn.budget30dHits.Load() != 1 {
		t.Fatalf("expected api.allowed.com to reuse global budget30d key, got hits=%d", conn.budget30dHits.Load())
	}

	// 3. EmptyDomainSentinel ("__EMPTY__") uses buildDomainScopeSQL (AND domain = '') instead of allowlist SQL
	ovEmpty, err := ch.GetOverviewContext(ctx, EmptyDomainSentinel, "", "24h")
	if err != nil {
		t.Fatalf("GetOverviewContext(EmptyDomainSentinel) failed: %v", err)
	}
	if ovEmpty.BudgetTotalRequests != 420 || ovEmpty.BudgetConsumedErrors != 20 {
		t.Fatalf("expected __EMPTY__ 30d budget 420/20, got %d/%d", ovEmpty.BudgetTotalRequests, ovEmpty.BudgetConsumedErrors)
	}
	if conn.budget30dHits.Load() != 2 {
		t.Fatalf("expected separate budget30d query for __EMPTY__, got hits=%d", conn.budget30dHits.Load())
	}
	emptySQL := conn.budgetQueries[1]
	if !strings.Contains(emptySQL, "AND domain = ''") || strings.Contains(emptySQL, "domain LIKE ?") {
		t.Fatalf("expected __EMPTY__ budget30d SQL to use buildDomainScopeSQL, got: %s", emptySQL)
	}

	// 4. Non-allowlisted exact domain ("other.internal") uses buildDomainScopeSQL (AND domain = ?) instead of allowlist SQL
	ovOther, err := ch.GetOverviewContext(ctx, "other.internal", "", "24h")
	if err != nil {
		t.Fatalf("GetOverviewContext('other.internal') failed: %v", err)
	}
	if ovOther.BudgetTotalRequests != 310 || ovOther.BudgetConsumedErrors != 10 {
		t.Fatalf("expected other.internal 30d budget 310/10, got %d/%d", ovOther.BudgetTotalRequests, ovOther.BudgetConsumedErrors)
	}
	if conn.budget30dHits.Load() != 3 {
		t.Fatalf("expected separate budget30d query for other.internal, got hits=%d", conn.budget30dHits.Load())
	}
	otherSQL := conn.budgetQueries[2]
	if !strings.Contains(otherSQL, "AND domain = ?") || strings.Contains(otherSQL, "domain LIKE ?") {
		t.Fatalf("expected other.internal budget30d SQL to use buildDomainScopeSQL, got: %s", otherSQL)
	}
	foundDomainArg := false
	for _, a := range conn.budgetArgs[2] {
		if s, ok := a.(string); ok && s == "other.internal" {
			foundDomainArg = true
			break
		}
	}
	if !foundDomainArg {
		t.Fatalf("expected other.internal arg in budget30d SQL args, got %#v", conn.budgetArgs[2])
	}

	// 5. Interface & Service SLO endpoints execute scoped 30d queries for __EMPTY__ and other.internal without touching budget30d_domains
	ifacesEmpty, err := ch.GetInterfaceSLOsWithPathContext(ctx, EmptyDomainSentinel, "", "", "24h", 50)
	if err != nil || len(ifacesEmpty) == 0 {
		t.Fatalf("GetInterfaceSLOsWithPathContext(__EMPTY__) failed: len=%d err=%v", len(ifacesEmpty), err)
	}
	ifacesOtherPath, err := ch.GetInterfaceSLOsWithPathContext(ctx, "other.internal", "", "/api/v1/orders", "24h", 50)
	if err != nil || len(ifacesOtherPath) == 0 {
		t.Fatalf("GetInterfaceSLOsWithPathContext('other.internal', pathFilter) failed: len=%d err=%v", len(ifacesOtherPath), err)
	}
	svcsOther, err := ch.GetServiceSLOsContext(ctx, "other.internal", "24h", 50)
	if err != nil || len(svcsOther) == 0 || svcsOther[0].BudgetTotalRequests != 310 {
		t.Fatalf("GetServiceSLOsContext('other.internal') expected 310 budget, got %+v err=%v", svcsOther, err)
	}
	if conn.budget30dHits.Load() != 3 || conn.ifaceBudgetHits.Load() != 2 || conn.svcBudgetHits.Load() != 1 {
		t.Fatalf("expected scoped budget queries (domains=3, iface=2, svc=1), got domains=%d iface=%d svc=%d",
			conn.budget30dHits.Load(), conn.ifaceBudgetHits.Load(), conn.svcBudgetHits.Load())
	}
}

func TestSLACache_AlertEvalEnvelopeInvalidation(t *testing.T) {
	_, _ = setupQueryCacheTestRedis(t)
	conn := &slaCacheTestConn{}
	ch, mgr := newTestSLAAlertClickHouse(t, conn)
	ctx := context.Background()

	s := mgr.GetLocal()
	s.AlertEnabled = true
	if _, err := mgr.UpdateLocal(s); err != nil {
		t.Fatalf("UpdateLocal failed: %v", err)
	}

	alertSvc := NewNginxMonitorAlertService(ch, nil, nil, nil)
	alertSvc.settingsGetter = mgr.GetLocal

	leaderSummary := &SLAAlertEvalSummary{
		AlertEnabled:   true,
		EvaluatedAt:    "2026-11-25T08:00:00Z",
		TotalTriggered: 3,
		Rules:          []SLARulePosture{{RuleID: "r1", Name: "test"}},
	}

	// 1. Publish with matching metadata -> cache hit
	publishSLAAlertEvalSummaryWithMeta(ctx, leaderSummary, 60*time.Second, s, ch.domainAllowlistSignature())
	got, err := alertSvc.EvaluateCurrentRules(ctx, "")
	if err != nil || got.TotalTriggered != 3 || conn.evalHits.Load() != 0 {
		t.Fatalf("expected leader summary hit with 0 CH queries, got %+v evalHits=%d err=%v", got, conn.evalHits.Load(), err)
	}

	// 2. BumpQueryCacheDomainVersion("sla") invalidates cached leader summary -> recompute
	BumpQueryCacheDomainVersion(ctx, slaQueryCacheDomain)
	gotAfterBump, err := alertSvc.EvaluateCurrentRules(ctx, "")
	if err != nil || gotAfterBump.TotalTriggered != 0 || conn.evalHits.Load() == 0 {
		t.Fatalf("expected recompute after BumpQueryCacheDomainVersion, got %+v evalHits=%d err=%v", gotAfterBump, conn.evalHits.Load(), err)
	}

	// 3. Re-publish under new domain version -> hits again
	conn.resetCounts()
	publishSLAAlertEvalSummaryWithMeta(ctx, leaderSummary, 60*time.Second, s, ch.domainAllowlistSignature())
	gotRepublished, err := alertSvc.EvaluateCurrentRules(ctx, "")
	if err != nil || gotRepublished.TotalTriggered != 3 || conn.evalHits.Load() != 0 {
		t.Fatalf("expected republished summary hit, got %+v evalHits=%d err=%v", gotRepublished, conn.evalHits.Load(), err)
	}

	// 4. Changing settings threshold invalidates cached leader summary -> recompute
	s.Error5xxRateP1 = 0.08
	if _, err := mgr.UpdateLocal(s); err != nil {
		t.Fatalf("UpdateLocal(threshold) failed: %v", err)
	}
	gotAfterSettings, err := alertSvc.EvaluateCurrentRules(ctx, "")
	if err != nil || gotAfterSettings.TotalTriggered != 0 || conn.evalHits.Load() == 0 {
		t.Fatalf("expected recompute after settings threshold change, got %+v evalHits=%d err=%v", gotAfterSettings, conn.evalHits.Load(), err)
	}

	// 5. Changing domain allowlist invalidates cached leader summary -> recompute
	conn.resetCounts()
	publishSLAAlertEvalSummaryWithMeta(ctx, leaderSummary, 60*time.Second, s, ch.domainAllowlistSignature())
	ch.config.Monitor.DomainAllowlist = []string{"other.com"}
	gotAfterAllowlist, err := alertSvc.EvaluateCurrentRules(ctx, "")
	if err != nil || gotAfterAllowlist.TotalTriggered != 0 || conn.evalHits.Load() == 0 {
		t.Fatalf("expected recompute after allowlist change, got %+v evalHits=%d err=%v", gotAfterAllowlist, conn.evalHits.Load(), err)
	}
}

func TestSLACache_IgnoredPathsKeySwitchAndShortCircuitWithWSOff(t *testing.T) {
	_, _ = setupQueryCacheTestRedis(t)
	conn := &slaCacheTestConn{}
	ch, mgr := newTestSLAAlertClickHouse(t, conn)
	ctx := context.Background()

	// 1. Seed top cache with empty IgnoredPaths
	res1, err := ch.GetTopContext(ctx, "", "", "1h")
	if err != nil || len(res1.SlowPaths) != 1 || conn.topHits.Load() != 1 {
		t.Fatalf("initial GetTopContext failed: %+v topHits=%d err=%v", res1, conn.topHits.Load(), err)
	}

	// 2. Updating IgnoredPaths (even with IgnoreWebSocket=false) changes cache key -> recomputes
	conn.version.Store(4)
	s := mgr.GetLocal()
	s.IgnoreWebSocket = false
	s.IgnoredPaths = []string{"/ossProxy/*"}
	if _, err := mgr.UpdateLocal(s); err != nil {
		t.Fatalf("UpdateLocal(IgnoredPaths) failed: %v", err)
	}
	res2, err := ch.GetTopContext(ctx, "", "", "1h")
	if err != nil || res2.SlowPaths[0].Count != 104 || conn.topHits.Load() != 2 {
		t.Fatalf("expected cache miss & recompute after IgnoredPaths update, got %+v topHits=%d err=%v", res2, conn.topHits.Load(), err)
	}

	// 3. Single-path queries matching IgnoredPaths short-circuit with 0 CH queries even when IgnoreWebSocket=false
	conn.resetCounts()
	ov, err := ch.GetOverviewContext(ctx, "", "/ossProxy/media/hls/1", "1h")
	if err != nil || ov.TotalRequests != 0 {
		t.Fatalf("GetOverviewContext on ignored path should short-circuit, got %+v err=%v", ov, err)
	}
	if len(conn.queries) != 0 {
		t.Fatalf("expected 0 ClickHouse queries on ignored path short-circuit, got %d", len(conn.queries))
	}
}

type domainHealthyPathBudgetConn struct {
	slaCacheTestConn
	budgetQueries []string
	batchSizes    []int
}

func (c *domainHealthyPathBudgetConn) Query(ctx context.Context, query string, args ...any) (driver.Rows, error) {
	if strings.Contains(query, "GROUP BY domain HAVING total > 0") {
		return &multiSliceTestRows{rows: [][]any{
			{"api.healthy.com", uint64(200), uint64(200), float64(10.0), []float64{0.02, 0.04, 0.08, 0.12}},
		}}, nil
	}
	if strings.Contains(query, "GROUP BY domain") && !strings.Contains(query, "domain, path") && !strings.Contains(query, "HAVING total") {
		return &multiSliceTestRows{rows: [][]any{
			{"api.healthy.com", uint64(10000), uint64(9995)},
		}}, nil
	}
	if strings.Contains(query, "GROUP BY domain, path HAVING total >= 5") {
		return &multiSliceTestRows{rows: [][]any{
			{"api.healthy.com", "/api/v1/ok-now-breached-30d", uint64(100), uint64(100)},
		}}, nil
	}
	if strings.Contains(query, "GROUP BY domain, path") && !strings.Contains(query, "bucket_idx") {
		c.budgetQueries = append(c.budgetQueries, query)
		if len(args) > 0 {
			if batch, ok := args[len(args)-1].([]string); ok {
				c.batchSizes = append(c.batchSizes, len(batch))
			} else {
				c.batchSizes = append(c.batchSizes, 1)
			}
		}
		return &multiSliceTestRows{rows: [][]any{
			{"api.healthy.com", "/api/v1/ok-now-breached-30d", uint64(1000), uint64(990)},
		}}, nil
	}
	return c.slaCacheTestConn.Query(ctx, query, args...)
}

func TestSLACache_DomainSummariesHealthyShortWindow30dBreachAndBatching(t *testing.T) {
	_, _ = setupQueryCacheTestRedis(t)
	conn := &domainHealthyPathBudgetConn{}
	ch, _ := newTestSLAAlertClickHouse(t, conn)
	ctx := context.Background()

	// 1. Short window is 100% healthy, but 30d interface budget is breached -> must query targeted path with HAVING total > success
	sums, err := ch.GetDomainSLOSummariesContext(ctx, "24h")
	if err != nil || len(sums) != 1 || sums[0].BreachCount != 1 {
		t.Fatalf("expected BreachCount=1 from 30d budget breach on healthy short window, got %+v err=%v", sums, err)
	}
	if len(conn.budgetQueries) != 1 || !strings.Contains(conn.budgetQueries[0], "HAVING total > success") || !strings.Contains(conn.budgetQueries[0], "AND domain != ''") {
		t.Fatalf("expected targeted domain-summary 30d budget query with HAVING total > success and domain != '', got %v", conn.budgetQueries)
	}

	// 2. queryInterfaceBudgets30d chunks >1000 unique paths into bounded batches
	conn.budgetQueries = nil
	conn.batchSizes = nil
	manyPaths := make([]string, 0, maxPathsPerBudgetBatch+5)
	for i := 0; i < maxPathsPerBudgetBatch+5; i++ {
		manyPaths = append(manyPaths, fmt.Sprintf("/api/v1/p/%04d", i))
	}
	if _, err := ch.queryInterfaceBudgets30d(ctx, time.Now(), "", manyPaths, false, false); err != nil {
		t.Fatalf("queryInterfaceBudgets30d multi-batch failed: %v", err)
	}
	if len(conn.batchSizes) != 2 || conn.batchSizes[0] != maxPathsPerBudgetBatch || conn.batchSizes[1] != 5 {
		t.Fatalf("expected batches [1000, 5], got %v", conn.batchSizes)
	}
}
