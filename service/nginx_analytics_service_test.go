package service

import (
	"context"
	"encoding/json"
	"github.com/yunzck8s/KubeZhiwei/config"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

type analyticsRecordedCall struct {
	sql  string
	args []any
}

type analyticsMockRow struct {
	driver.Row
	vals []any
	err  error
}

func (r analyticsMockRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(r.vals[i]))
	}
	return nil
}

type analyticsMockRows struct {
	driver.Rows
	rows [][]any
	idx  int
}

func (r *analyticsMockRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *analyticsMockRows) Scan(dest ...any) error {
	cur := r.rows[r.idx-1]
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(cur[i]))
	}
	return nil
}

func (r *analyticsMockRows) Close() error { return nil }
func (r *analyticsMockRows) Err() error   { return nil }

type analyticsMockQuerier struct {
	calls   []analyticsRecordedCall
	queryFn func(sql string, args []any) ([][]any, error)
	rowFn   func(sql string, args []any) ([]any, error)
}

func (m *analyticsMockQuerier) Query(_ context.Context, query string, args ...any) (driver.Rows, error) {
	m.calls = append(m.calls, analyticsRecordedCall{sql: query, args: args})
	if m.queryFn == nil {
		return &analyticsMockRows{}, nil
	}
	rows, err := m.queryFn(query, args)
	if err != nil {
		return nil, err
	}
	return &analyticsMockRows{rows: rows}, nil
}

func (m *analyticsMockQuerier) QueryRow(_ context.Context, query string, args ...any) driver.Row {
	m.calls = append(m.calls, analyticsRecordedCall{sql: query, args: args})
	if m.rowFn == nil {
		return analyticsMockRow{}
	}
	vals, err := m.rowFn(query, args)
	return analyticsMockRow{vals: vals, err: err}
}

func TestNginxAnalyticsService_DisconnectedContract(t *testing.T) {
	svc := NewNginxAnalyticsService(nil)
	ctx := context.Background()
	f := NginxAnalyticsFilter{TimeRange: "1h"}

	opts, err := svc.GetOptions(ctx, f)
	if err != nil || opts.Connected || opts.Error != NginxAnalyticsDisconnectedMsg {
		t.Fatalf("GetOptions disconnected mismatch: %+v, err=%v", opts, err)
	}
	ov, err := svc.GetOverview(ctx, f)
	if err != nil || ov.Connected || ov.Error != NginxAnalyticsDisconnectedMsg || len(ov.LatencyBuckets) != 6 {
		t.Fatalf("GetOverview disconnected mismatch: %+v, err=%v", ov, err)
	}
	up, err := svc.GetUpstreams(ctx, f)
	if err != nil || up.Connected || up.Error != NginxAnalyticsDisconnectedMsg {
		t.Fatalf("GetUpstreams disconnected mismatch: %+v, err=%v", up, err)
	}
	uris, err := svc.GetURIs(ctx, f)
	if err != nil || uris.Connected || uris.Error != NginxAnalyticsDisconnectedMsg {
		t.Fatalf("GetURIs disconnected mismatch: %+v, err=%v", uris, err)
	}
	clients, err := svc.GetClients(ctx, f)
	if err != nil || clients.Connected || clients.Error != NginxAnalyticsDisconnectedMsg {
		t.Fatalf("GetClients disconnected mismatch: %+v, err=%v", clients, err)
	}

	// 确保任何未连通响应 JSON 均不存在 ":null" 空指针切片
	for name, payload := range map[string]any{
		"options":   opts,
		"overview":  ov,
		"upstreams": up,
		"uris":      uris,
		"clients":   clients,
	} {
		raw, mErr := json.Marshal(payload)
		if mErr != nil {
			t.Fatalf("marshal %s failed: %v", name, mErr)
		}
		if strings.Contains(string(raw), ":null") {
			t.Fatalf("%s disconnected JSON contains null field: %s", name, string(raw))
		}
	}
}

func TestNginxAnalyticsService_ParameterizedSQL_EmptyDomainSentinel_AndAdaptiveStep(t *testing.T) {
	// 1. 自适应步长推导 (10 | 60 | 300 | 3600)
	stepCases := []struct {
		span int64
		req  int64
		want int64
	}{
		{900, 0, 10},       // 15m -> 10s
		{3600, 0, 60},      // 1h -> 60s
		{21600, 0, 300},    // 6h -> 300s
		{86400, 0, 300},    // 24h -> 300s
		{604800, 0, 3600},  // 7d -> 3600s
		{604800, 10, 900},  // 7d 请求过密 10s 自动抬升避免点数爆炸
		{3600, 300, 300},   // 显式指定合法步长保持不变
	}
	for _, tc := range stepCases {
		if got := resolveAnalyticsStepSeconds(tc.span, tc.req); got != tc.want {
			t.Fatalf("resolveAnalyticsStepSeconds(%d, %d) = %d, want %d", tc.span, tc.req, got, tc.want)
		}
	}

	cfg := &config.AppConfig{}
	cfg.Monitor.DomainAllowlist = []string{"example.com"}
	svc := NewNginxAnalyticsServiceWithQuerier(&analyticsMockQuerier{}, cfg)
	t0 := time.Unix(1700000000, 0).UTC()
	t1 := time.Unix(1700003600, 0).UTC()

	// 2. domain="" 时遵守 DomainAllowlist 参数化子句
	clauseAllow, argsAllow := svc.buildAnalyticsPrewhereAndWhere(t0, t1, NginxAnalyticsFilter{})
	if !strings.Contains(clauseAllow, "PREWHERE timestamp >= ? AND timestamp <= ? WHERE ((domain = ? OR domain LIKE ?))") {
		t.Fatalf("unexpected allowlist clause: %s", clauseAllow)
	}
	wantAllowArgs := []any{t0, t1, "example.com", "%.example.com"}
	if !reflect.DeepEqual(argsAllow, wantAllowArgs) {
		t.Fatalf("allowlist args = %#v, want %#v", argsAllow, wantAllowArgs)
	}

	// 3. domain="__EMPTY__" 精确匹配宿主机空域名 domain = ''（绝不把 __EMPTY__ 当普通字符串绑定）
	clauseEmpty, argsEmpty := svc.buildAnalyticsPrewhereAndWhere(t0, t1, NginxAnalyticsFilter{
		Domain: EmptyDomainSentinel,
		Status: "499",
	})
	if !strings.Contains(clauseEmpty, "domain = ''") || strings.Contains(clauseEmpty, EmptyDomainSentinel) {
		t.Fatalf("EmptyDomainSentinel SQL 错误: %s", clauseEmpty)
	}
	wantEmptyArgs := []any{t0, t1, int32(499)}
	if !reflect.DeepEqual(argsEmpty, wantEmptyArgs) {
		t.Fatalf("EmptyDomainSentinel + status=499 args = %#v, want %#v", argsEmpty, wantEmptyArgs)
	}

	// 4. 防 SQL 注入：恶意单引号与 UNION 片段一律进 args 占位符，绝不拼接进 SQL 文本
	malicious := NginxAnalyticsFilter{
		ServerIP: "10.0.0.1' OR 1=1 --",
		Domain:   "evil.com' UNION SELECT password FROM users --",
		Status:   "non2xx",
		Path:     "/api/v1' DROP TABLE nginx_access --",
		URIMode:  "top_path",
		ClientIP: "1.2.3.4' OR 'a'='a",
	}
	clauseInj, argsInj := svc.buildAnalyticsPrewhereAndWhere(t0, t1, malicious)
	for _, forbidden := range []string{"1=1", "UNION", "DROP TABLE", "'a'='a"} {
		if strings.Contains(clauseInj, forbidden) {
			t.Fatalf("检测到 SQL 注入片段泄漏进 SQL 文本 (%s): %s", forbidden, clauseInj)
		}
	}
	if !strings.Contains(clauseInj, "top_path = ?") || !strings.Contains(clauseInj, "(status < 200 OR status >= 300)") {
		t.Fatalf("uri_mode=top_path / non2xx 条件缺失: %s", clauseInj)
	}
	if len(argsInj) != 6 {
		t.Fatalf("expected 6 bound args, got %d: %#v", len(argsInj), argsInj)
	}
}

func TestNginxAnalyticsService_FiveEndpointsExecutionAndNaNSafety(t *testing.T) {
	startSec := int64(1700000040) // 对齐 60s 桶 -> 1700000040..1700000160 (3 个桶: 0000, 0060, 0120)
	endSec := int64(1700000160)

	mock := &analyticsMockQuerier{
		rowFn: func(sql string, _ []any) ([]any, error) {
			if strings.Contains(sql, "AS total_pv") {
				// GetOverview KPI 查询（注入 NaN 分位数验证 sanitizeFloat 防护）
				return []any{
					uint64(100), uint64(25), float64(0.12),
					[]float64{0.05, 0.35, math.NaN()}, float64(0.09),
					uint64(20480), uint64(102400),
					uint64(80), uint64(10), uint64(6), uint64(4), uint64(8),
					uint64(40), uint64(30), uint64(15), uint64(7), uint64(5), uint64(3),
				}, nil
			}
			// GetClients 总请求数
			return []any{uint64(100)}, nil
		},
		queryFn: func(sql string, _ []any) ([][]any, error) {
			switch {
			// --- GetOptions ---
			case strings.Contains(sql, "GROUP BY server_ip"):
				return [][]any{{"10.0.3.11", uint64(60)}, {"10.0.3.12", uint64(40)}}, nil
			case strings.Contains(sql, "GROUP BY domain"):
				return [][]any{{"", uint64(15)}, {"portal.example.com", uint64(85)}}, nil
			case strings.Contains(sql, "GROUP BY path"):
				return [][]any{{"/api/v1/orders", uint64(50)}}, nil
			case strings.Contains(sql, "GROUP BY client_ip"):
				return [][]any{{"192.168.10.8", uint64(30)}}, nil

			// --- GetOverview ---
			case strings.Contains(sql, "AS in_bytes"):
				return [][]any{
					{int64(1700000040), uint64(60), uint64(15), float64(0.10), []float64{0.04, 0.25, 0.60}, float64(0.08), uint64(12000), uint64(60000), uint64(0), uint64(50), uint64(5), uint64(3), uint64(2), uint64(5)},
				}, nil

			// --- GetUpstreams ---
			case strings.Contains(sql, "GROUP BY gw\n"):
				return [][]any{
					{"10.0.3.11", uint64(60), float64(0.11), []float64{0.30}, uint64(2)},
					{"10.0.3.12", uint64(40), float64(0.14), []float64{0.40}, uint64(2)},
				}, nil
			case strings.Contains(sql, "GROUP BY up\n"):
				return [][]any{
					{"10.244.1.25:8080", uint64(80), float64(0.09), []float64{0.28}, float64(0.11), uint64(4), uint64(4)},
					{"(本地直响)", uint64(20), float64(0.0), []float64{0.0}, float64(0.005), uint64(2), uint64(0)},
				}, nil
			case strings.Contains(sql, "GROUP BY bucket_ts, gw_grp"):
				return [][]any{
					{int64(1700000040), "10.0.3.11", uint64(30), float64(0.10)},
					{int64(1700000040), "10.0.3.12", uint64(10), float64(0.15)},
				}, nil
			case strings.Contains(sql, "GROUP BY bucket_ts, up_grp"):
				return [][]any{
					{int64(1700000040), "10.244.1.25:8080", uint64(30), float64(0.09)},
					{int64(1700000040), "(本地直响)", uint64(10), float64(0.005)},
				}, nil

			// --- GetURIs ---
			case strings.Contains(sql, "GROUP BY uri_key"):
				return [][]any{
					{"/api/v1/orders", uint64(50), uint64(12), float64(1024), uint64(51200), float64(0.18), []float64{0.08, 0.45, 0.92}, float64(1.35), uint64(42), uint64(5), uint64(3), uint64(6)},
				}, nil
			case strings.Contains(sql, "ORDER BY timestamp DESC"):
				return [][]any{
					{time.Unix(1700000100, 0).UTC(), "10.0.3.11", "portal.example.com", "POST", "/api/v1/orders", "id=9", int32(502), float64(0.85), float64(0.84), "10.244.1.25:8080", int64(512), "192.168.10.8", "广东省", "广州市", "Mozilla/5.0"},
				}, nil

			// --- GetClients ---
			case strings.Contains(sql, "GROUP BY cip"):
				return [][]any{
					{"192.168.10.8", "", "-", uint64(30), uint64(6000), uint64(30000), float64(0.12), uint64(2), uint64(1)},
				}, nil
			case strings.Contains(sql, "GROUP BY dim_name"):
				if strings.Contains(sql, "referer") {
					return [][]any{{"(直接访问)", uint64(60)}}, nil
				}
				return [][]any{{"GET", uint64(75)}, {"POST", uint64(25)}}, nil
			default:
				return [][]any{}, nil
			}
		},
	}

	svc := NewNginxAnalyticsServiceWithQuerier(mock, nil)
	f := NginxAnalyticsFilter{Start: startSec, End: endSec, Step: 60, GroupBy: "top_path", SortBy: "p95"}

	// 1. Options
	opts, err := svc.GetOptions(context.Background(), f)
	if err != nil {
		t.Fatalf("GetOptions error: %v", err)
	}
	if !opts.Connected || !opts.HasEmptyDomain || !reflect.DeepEqual(opts.Domains, []string{"portal.example.com"}) {
		t.Fatalf("GetOptions unexpected: %+v", opts)
	}

	// 2. Overview (90% successRate = (80+10)/100, NaN p99 -> 0)
	ov, err := svc.GetOverview(context.Background(), f)
	if err != nil {
		t.Fatalf("GetOverview error: %v", err)
	}
	if ov.KPI.SuccessRate != 90.0 || ov.KPI.P99LatencySec != 0 || ov.KPI.PeakQPS != 1.0 || ov.KPI.PeakOutBps != 1000.0 {
		t.Fatalf("GetOverview KPI mismatch: %+v", ov.KPI)
	}
	if len(ov.Series) != 3 {
		t.Fatalf("GetOverview Series bucket grid len = %d, want 3", len(ov.Series))
	}
	if _, mErr := json.Marshal(ov); mErr != nil {
		t.Fatalf("GetOverview JSON marshal failed (NaN leak?): %v", mErr)
	}

	// 3. Upstreams (75% + 25% share in bucket 0)
	up, err := svc.GetUpstreams(context.Background(), f)
	if err != nil {
		t.Fatalf("GetUpstreams error: %v", err)
	}
	if len(up.Gateways) != 2 || len(up.Upstreams) != 2 || up.Upstreams[1].Name != "(本地直响)" {
		t.Fatalf("GetUpstreams summary mismatch: %+v", up)
	}
	// startSec=1700000040 / 60 * 60 = 1700000040 -> first bucket index 0!
	if up.Gateways[0].SharePctSeries[0] != 75.0 || up.Gateways[1].SharePctSeries[0] != 25.0 {
		t.Fatalf("Gateway SharePctSeries mismatch: gw0=%v gw1=%v", up.Gateways[0].SharePctSeries, up.Gateways[1].SharePctSeries)
	}

	// 4. URIs
	uris, err := svc.GetURIs(context.Background(), f)
	if err != nil {
		t.Fatalf("GetURIs error: %v", err)
	}
	if uris.GroupBy != "top_path" || len(uris.Items) != 1 || uris.Items[0].ErrorRatePct != 16.0 || uris.Items[0].Error5xxPct != 6.0 {
		t.Fatalf("GetURIs items mismatch: %+v", uris)
	}
	if len(uris.SlowOrErrorSamples) != 1 || uris.SlowOrErrorSamples[0].Region != "广东省 广州市" {
		t.Fatalf("GetURIs samples mismatch: %+v", uris.SlowOrErrorSamples)
	}

	// 5. Clients
	cl, err := svc.GetClients(context.Background(), f)
	if err != nil {
		t.Fatalf("GetClients error: %v", err)
	}
	if len(cl.Clients) != 1 || cl.Clients[0].Region != "(未知)" || cl.Clients[0].City != "(未知)" {
		t.Fatalf("GetClients empty region/city normalization mismatch: %+v", cl.Clients)
	}
	if len(cl.Referers) != 1 || cl.Referers[0].Name != "(直接访问)" || cl.Referers[0].RatioPct != 60.0 {
		t.Fatalf("GetClients referer dimension mismatch: %+v", cl.Referers)
	}
}
