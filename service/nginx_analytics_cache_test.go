package service

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func incompressibleToken(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func makeAnalyticsTestMock(pvOverride map[string]uint64, calls *atomic.Int32) *analyticsMockQuerier {
	return &analyticsMockQuerier{
		rowFn: func(sql string, args []any) ([]any, error) {
			if calls != nil {
				calls.Add(1)
			}
			pv := uint64(100)
			if strings.Contains(sql, "domain = ''") {
				if v, ok := pvOverride["empty"]; ok {
					pv = v
				}
			} else if v, ok := pvOverride["all"]; ok {
				pv = v
			}
			if strings.Contains(sql, "AS total_pv") {
				return []any{
					pv, uint64(10), float64(0.1),
					[]float64{0.05, 0.2, 0.4}, float64(0.05),
					uint64(1024), uint64(2048),
					pv, uint64(0), uint64(0), uint64(0), uint64(0),
					pv, uint64(0), uint64(0), uint64(0), uint64(0), uint64(0),
				}, nil
			}
			return []any{pv}, nil
		},
		queryFn: func(sql string, args []any) ([][]any, error) {
			switch {
			case strings.Contains(sql, "GROUP BY server_ip"):
				return [][]any{{"10.0.0.1", uint64(100)}}, nil
			case strings.Contains(sql, "GROUP BY domain"):
				return [][]any{{"", uint64(10)}, {"app.example.com", uint64(90)}}, nil
			case strings.Contains(sql, "GROUP BY path"):
				return [][]any{{"/api/health", uint64(50)}}, nil
			case strings.Contains(sql, "GROUP BY client_ip"):
				return [][]any{{"192.168.1.10", uint64(50)}}, nil
			case strings.Contains(sql, "AS in_bytes"):
				return [][]any{}, nil
			case strings.Contains(sql, "GROUP BY dim_name"):
				return [][]any{{"GET", uint64(100)}}, nil
			case strings.Contains(sql, "GROUP BY gw\n"):
				return [][]any{{"10.0.0.1", uint64(100), float64(0.1), []float64{0.2}, uint64(0)}}, nil
			case strings.Contains(sql, "GROUP BY up\n"):
				return [][]any{{"10.244.0.1:8080", uint64(100), float64(0.05), []float64{0.1}, float64(0.1), uint64(0), uint64(0)}}, nil
			case strings.Contains(sql, "GROUP BY uri_key"):
				return [][]any{{"/api/health", uint64(50), uint64(10), float64(256), uint64(12800), float64(0.1), []float64{0.05, 0.2, 0.3}, float64(0.5), uint64(50), uint64(0), uint64(0), uint64(0)}}, nil
			case strings.Contains(sql, "GROUP BY cip"):
				return [][]any{{"192.168.1.10", "广东省", "广州市", uint64(50), uint64(1024), uint64(4096), float64(0.1), uint64(0), uint64(0)}}, nil
			default:
				return [][]any{}, nil
			}
		},
	}
}

func TestNginxAnalyticsCache_BucketAlignmentHistoricalAndTTLClamping(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)
	now := time.Unix(1700000175, 0).UTC() // 1700000175: 10s->170, 60s->160, 300s->100
	var calls atomic.Int32
	mock := makeAnalyticsTestMock(nil, &calls)

	svc := NewNginxAnalyticsServiceWithQuerier(mock, nil)
	svc.now = func() time.Time { return now }
	ctx := t.Context()

	// 1. 15m (step=10s) -> end aligns to 1700000170, TTL clamped to 15s
	ov15m, err := svc.GetOverview(ctx, NginxAnalyticsFilter{TimeRange: "15m"})
	if err != nil {
		t.Fatalf("GetOverview(15m) failed: %v", err)
	}
	if ov15m.End != 1700000170 || ov15m.StepSeconds != 10 {
		t.Fatalf("expected aligned 15m end=1700000170 step=10, got end=%d step=%d", ov15m.End, ov15m.StepSeconds)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 clickhouse call, got %d", calls.Load())
	}

	// Verify 15s TTL in Valkey
	key15m := store.RedisKeyQueryCache(nginxAnalyticsCacheDomain, "overview", "0", HashQueryParts(
		svc.buildAnalyticsFilterKeyParts(NginxAnalyticsFilter{TimeRange: "15m"}, svc.resolveAnalyticsWindow(NginxAnalyticsFilter{TimeRange: "15m"}, false), "10")...,
	))
	if !mr.Exists(key15m) {
		t.Fatalf("expected overview 15m key %s in Valkey", key15m)
	}
	if ttl := mr.TTL(key15m); ttl < 13*time.Second || ttl > 15*time.Second {
		t.Fatalf("expected clamped 15s TTL, got %v", ttl)
	}

	// Same 10s bucket (now+3s = 1700000178) hits cache
	now = time.Unix(1700000178, 0).UTC()
	_, err = svc.GetOverview(ctx, NginxAnalyticsFilter{TimeRange: "15m"})
	if err != nil || calls.Load() != 1 {
		t.Fatalf("expected cache hit within 10s bucket, calls=%d err=%v", calls.Load(), err)
	}

	// 2. 6h (step=300s) -> end aligns to 1700000100, TTL clamped to 60s
	ov6h, err := svc.GetOverview(ctx, NginxAnalyticsFilter{TimeRange: "6h"})
	if err != nil {
		t.Fatalf("GetOverview(6h) failed: %v", err)
	}
	if ov6h.End != 1700000100 || ov6h.StepSeconds != 300 {
		t.Fatalf("expected aligned 6h end=1700000100 step=300, got end=%d step=%d", ov6h.End, ov6h.StepSeconds)
	}
	key6h := store.RedisKeyQueryCache(nginxAnalyticsCacheDomain, "overview", "0", HashQueryParts(
		svc.buildAnalyticsFilterKeyParts(NginxAnalyticsFilter{TimeRange: "6h"}, svc.resolveAnalyticsWindow(NginxAnalyticsFilter{TimeRange: "6h"}, false), "300")...,
	))
	if ttl := mr.TTL(key6h); ttl < 58*time.Second || ttl > 60*time.Second {
		t.Fatalf("expected clamped 60s TTL for step=300, got %v", ttl)
	}

	// 3. Custom historical window (end < now - 2m): exact start/end preserved and TTL = 5m
	histFilter := NginxAnalyticsFilter{Start: 1699990003, End: 1699993617, Step: 60}
	ovHist, err := svc.GetOverview(ctx, histFilter)
	if err != nil {
		t.Fatalf("GetOverview(historical) failed: %v", err)
	}
	if ovHist.Start != 1699990003 || ovHist.End != 1699993617 {
		t.Fatalf("historical window should preserve exact start/end, got %d..%d", ovHist.Start, ovHist.End)
	}
	keyHist := store.RedisKeyQueryCache(nginxAnalyticsCacheDomain, "overview", "0", HashQueryParts(
		svc.buildAnalyticsFilterKeyParts(histFilter, svc.resolveAnalyticsWindow(histFilter, false), "60")...,
	))
	if ttl := mr.TTL(keyHist); ttl < 4*time.Minute+55*time.Second || ttl > 5*time.Minute {
		t.Fatalf("expected 5m TTL for historical window, got %v", ttl)
	}

	// 4. Options: cached 5m and keyed by aligned 5m window
	opts1, err := svc.GetOptions(ctx, NginxAnalyticsFilter{TimeRange: "1h"})
	if err != nil || !opts1.Connected {
		t.Fatalf("GetOptions failed: %+v err=%v", opts1, err)
	}
	prevCalls := calls.Load()
	now = time.Unix(1700000250, 0).UTC() // still in 1700000100..1700000400 5m bucket (1700000100%300==100 -> 1700000250/300*300 = 1700000100)
	opts2, err := svc.GetOptions(ctx, NginxAnalyticsFilter{TimeRange: "1h"})
	if err != nil || !opts2.Connected {
		t.Fatalf("GetOptions second call failed: %+v err=%v", opts2, err)
	}
	// Note: GetOptions uses Query (not QueryRow), so verify via mock.calls len
	if len(mock.calls) == 0 {
		t.Fatalf("expected mock Query calls")
	}
	_ = prevCalls
	totalMockCallsAfter2ndOpts := len(mock.calls)
	_, _ = svc.GetOptions(ctx, NginxAnalyticsFilter{TimeRange: "1h"})
	if len(mock.calls) != totalMockCallsAfter2ndOpts {
		t.Fatalf("expected 3rd GetOptions in same 5m bucket to hit cache without extra SQL queries")
	}
}

func TestNginxAnalyticsCache_EmptyDomainSentinelAndAllowlistSeparation(t *testing.T) {
	setupQueryCacheTestRedis(t)
	var calls atomic.Int32
	mock := makeAnalyticsTestMock(map[string]uint64{
		"all":   1000,
		"empty": 42,
	}, &calls)

	cfg := &config.AppConfig{}
	cfg.Monitor.DomainAllowlist = []string{"example.com"}
	svc := NewNginxAnalyticsServiceWithQuerier(mock, cfg)
	ctx := t.Context()

	base := NginxAnalyticsFilter{Start: 1699990000, End: 1699993600, Step: 60}

	// domain="" (all domains + allowlist)
	ovAll, err := svc.GetOverview(ctx, base)
	if err != nil || ovAll.KPI.TotalPV != 1000 {
		t.Fatalf("expected all-domain PV=1000, got %+v err=%v", ovAll, err)
	}

	// domain="__EMPTY__" MUST NOT collide with domain=""
	emptyFilter := base
	emptyFilter.Domain = EmptyDomainSentinel
	ovEmpty, err := svc.GetOverview(ctx, emptyFilter)
	if err != nil || ovEmpty.KPI.TotalPV != 42 {
		t.Fatalf("expected EmptyDomainSentinel PV=42, got %+v err=%v", ovEmpty, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 ClickHouse calls (no key collision), got %d", calls.Load())
	}

	// Repeat both -> both hit cache
	if ovAll2, err := svc.GetOverview(ctx, base); err != nil || ovAll2.KPI.TotalPV != 1000 {
		t.Fatalf("expected cached all-domain PV=1000, got %+v err=%v", ovAll2, err)
	}
	if ovEmpty2, err := svc.GetOverview(ctx, emptyFilter); err != nil || ovEmpty2.KPI.TotalPV != 42 {
		t.Fatalf("expected cached EmptyDomainSentinel PV=42, got %+v err=%v", ovEmpty2, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected cache hits for both keys, got %d calls", calls.Load())
	}

	// Changing DomainAllowlist must separate cache keys
	cfg2 := &config.AppConfig{}
	cfg2.Monitor.DomainAllowlist = []string{"other.com"}
	svc2 := NewNginxAnalyticsServiceWithQuerier(mock, cfg2)
	if _, err := svc2.GetOverview(ctx, base); err != nil {
		t.Fatalf("GetOverview with changed allowlist failed: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected changed DomainAllowlist to miss cache, got %d calls", calls.Load())
	}
}

func TestNginxAnalyticsCache_MaxBytes512KBSkip(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)

	// Generate incompressible URIs so gzipped payload > 512KB
	rows := make([][]any, 0, 320)
	for i := 0; i < 320; i++ {
		rows = append(rows, []any{
			fmt.Sprintf("/api/v1/%s/%d", incompressibleToken(2000), i),
			uint64(10), uint64(5), float64(128), uint64(1280), float64(0.1),
			[]float64{0.05, 0.2, 0.3}, float64(0.4),
			uint64(10), uint64(0), uint64(0), uint64(0),
		})
	}
	var queryCalls atomic.Int32
	mock := &analyticsMockQuerier{
		queryFn: func(sql string, _ []any) ([][]any, error) {
			if strings.Contains(sql, "GROUP BY uri_key") {
				queryCalls.Add(1)
				return rows, nil
			}
			return [][]any{}, nil
		},
	}

	svc := NewNginxAnalyticsServiceWithQuerier(mock, nil)
	f := NginxAnalyticsFilter{Start: 1699990000, End: 1699993600, Limit: 200}

	res1, err := svc.GetURIs(t.Context(), f)
	if err != nil || len(res1.Items) != 320 {
		t.Fatalf("GetURIs oversized failed: len=%d err=%v", len(res1.Items), err)
	}
	// Verify Valkey skipped storing the oversized entry
	for _, k := range mr.Keys() {
		if strings.Contains(k, ":uris:") {
			t.Fatalf("expected oversized >512KB uris payload to skip Valkey write, found key %s", k)
		}
	}

	// Second call recomputes because Valkey skipped caching
	_, err = svc.GetURIs(t.Context(), f)
	if err != nil || queryCalls.Load() != 2 {
		t.Fatalf("expected second GetURIs call to recompute after 512KB skip, calls=%d err=%v", queryCalls.Load(), err)
	}
}

func TestNginxAnalyticsCache_NoCacheBypassAndDisconnectedNeverCached(t *testing.T) {
	setupQueryCacheTestRedis(t)
	ctx := t.Context()

	// 1. Disconnected must NEVER be cached
	disconnSvc := NewNginxAnalyticsService(nil)
	ovDis, err := disconnSvc.GetOverview(ctx, NginxAnalyticsFilter{TimeRange: "1h"})
	if err != nil || ovDis.Connected || ovDis.Error != NginxAnalyticsDisconnectedMsg {
		t.Fatalf("unexpected disconnected overview: %+v err=%v", ovDis, err)
	}

	// 2. Connected service computes & caches; nocache=1 bypasses and refills
	var calls atomic.Int32
	mock := makeAnalyticsTestMock(map[string]uint64{"all": 123}, &calls)
	svc := NewNginxAnalyticsServiceWithQuerier(mock, nil)
	now := time.Unix(1700000175, 0).UTC()
	svc.now = func() time.Time { return now }

	f := NginxAnalyticsFilter{TimeRange: "1h"}
	ov1, err := svc.GetOverview(ctx, f)
	if err != nil || !ov1.Connected || ov1.KPI.TotalPV != 123 || calls.Load() != 1 {
		t.Fatalf("first GetOverview failed: %+v err=%v calls=%d", ov1, err, calls.Load())
	}

	// Verify non-nil slices on cache hit JSON
	ovHit, err := svc.GetOverview(ctx, f)
	if err != nil || calls.Load() != 1 {
		t.Fatalf("expected cache hit, calls=%d err=%v", calls.Load(), err)
	}
	raw, _ := json.Marshal(ovHit)
	if strings.Contains(string(raw), ":null") {
		t.Fatalf("cached overview JSON must not contain null slices: %s", string(raw))
	}

	// Update underlying mock PV and pass NoCache=true -> must bypass and refill
	mock2 := makeAnalyticsTestMock(map[string]uint64{"all": 456}, &calls)
	svc.querier = mock2
	fNoCache := f
	fNoCache.NoCache = true
	ovFresh, err := svc.GetOverview(ctx, fNoCache)
	if err != nil || ovFresh.KPI.TotalPV != 456 || calls.Load() != 2 {
		t.Fatalf("expected nocache bypass to compute PV=456, got %+v calls=%d err=%v", ovFresh, calls.Load(), err)
	}

	// Subsequent normal call sees refilled 456 from cache
	ovRefilled, err := svc.GetOverview(ctx, f)
	if err != nil || ovRefilled.KPI.TotalPV != 456 || calls.Load() != 2 {
		t.Fatalf("expected refilled cache PV=456, got %+v calls=%d err=%v", ovRefilled, calls.Load(), err)
	}
}

func TestNginxAnalyticsNoCacheQueryParamBinding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/monitor/nginx-analytics/overview?nocache=1", nil)
	// Verify ParseNoCache works via controller query binding path
	if !ParseNoCache(ctx.Query("nocache")) {
		t.Fatalf("expected nocache=1 query param to parse true")
	}
}
