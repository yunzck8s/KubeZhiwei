package service

import (
	"context"
	"errors"
	"github.com/yunzck8s/KubeZhiwei/config"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

func TestGetRequestLogsOptionalTraceID(t *testing.T) {
	for _, tc := range []struct {
		name       string
		hasTraceID bool
		wantTrace  string
	}{
		{name: "missing column returns empty trace ID"},
		{name: "existing column preserves trace ID", hasTraceID: true, wantTrace: "trace-123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &requestLogTestConn{hasTraceID: tc.hasTraceID}
			service := &ClickHouseService{conn: conn}
			start := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
			got, err := service.GetRequestLogs("api.example.com", "/orders", start, start.Add(time.Hour), false, 2, 20)
			if err != nil {
				t.Fatalf("GetRequestLogs() error: %v", err)
			}
			want := RequestLogsResponse{
				Total: 21,
				Items: []NginxRequestLog{{
					Timestamp: start, Method: "GET", Status: 200, Path: "/orders", Query: "page=2",
					ResponseTime: 0.1, UpstreamTime: 0.08, RequestLength: 128, ResponseLength: 512,
					ClientIP: "192.0.2.1", TraceID: tc.wantTrace,
				}},
			}
			if !reflect.DeepEqual(*got, want) {
				t.Errorf("GetRequestLogs() = %+v, want %+v", *got, want)
			}
			wantArgs := []any{start, start.Add(time.Hour), "api.example.com", "/orders", 20, 20}
			if !reflect.DeepEqual(conn.queryArgs, wantArgs) {
				t.Errorf("query args = %v, want %v", conn.queryArgs, wantArgs)
			}
		})
	}
}

func TestGetRequestLogsColumnLookupFailure(t *testing.T) {
	wantErr := errors.New("column metadata unavailable")
	conn := &requestLogTestConn{columnErr: wantErr}
	service := &ClickHouseService{conn: conn}
	_, err := service.GetRequestLogs("", "", time.Now().Add(-time.Hour), time.Now(), false, 1, 20)
	if !errors.Is(err, wantErr) {
		t.Fatalf("GetRequestLogs() error = %v, want %v", err, wantErr)
	}
	if conn.queryArgs != nil {
		t.Fatal("request rows must not be queried after column lookup fails")
	}
}

type requestLogTestConn struct {
	driver.Conn
	hasTraceID bool
	columnErr  error
	queryArgs  []any
}

func (c *requestLogTestConn) QueryRow(_ context.Context, query string, _ ...any) driver.Row {
	if strings.Contains(query, "system.columns") {
		count := uint64(0)
		if c.hasTraceID {
			count = 1
		}
		return requestLogTestRow{count: count, err: c.columnErr}
	}
	return requestLogTestRow{count: 21}
}

func (c *requestLogTestConn) Query(_ context.Context, query string, args ...any) (driver.Rows, error) {
	c.queryArgs = args
	traceID := "trace-123"
	if strings.Contains(query, "'' AS trace_id") {
		traceID = ""
	} else if !c.hasTraceID {
		return nil, &clickhouse.Exception{Code: 47, Message: "Missing columns: 'trace_id'"}
	}
	return &requestLogTestRows{values: []any{
		time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC), "GET", int32(200), "/orders", "page=2",
		float32(0.1), float32(0.08), int32(128), int32(512), "192.0.2.1", traceID,
	}}, nil
}

type requestLogTestRow struct {
	driver.Row
	count uint64
	err   error
}

func (r requestLogTestRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*uint64) = r.count
	return nil
}

type requestLogTestRows struct {
	driver.Rows
	values []any
	read   bool
}

func (r *requestLogTestRows) Next() bool {
	if r.read {
		return false
	}
	r.read = true
	return true
}

func (r *requestLogTestRows) Scan(dest ...any) error {
	for i, value := range r.values {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(value))
	}
	return nil
}

func (r *requestLogTestRows) Close() error { return nil }

func (r *requestLogTestRows) Err() error { return nil }

func TestEnsureNginxAggSchemaChunkedBackfillResumable(t *testing.T) {
	conn := &aggSchemaTestConn{
		// 模拟 3 天回填窗口（idx=0, 1, 2）：idx=2 已存在，idx=1 原始表有数据待回填，idx=0 原始表为空
		filledChunks: map[int64]uint64{2: 120},
		rawDayChunks: map[int]bool{1: true},
	}
	ch := &ClickHouseService{conn: conn}
	if err := ch.EnsureNginxAggSchema(context.Background(), 3); err != nil {
		t.Fatalf("EnsureNginxAggSchema() error: %v", err)
	}
	// 即使实时 MV 已写入部分最新数据且 idx=2 已完成，仍必须仅精准回填缺失且原始表非空的 idx=1（共 1 次 INSERT）
	if conn.insertCount != 1 {
		t.Fatalf("期望仅对缺失且有原始数据的 1 个 24h 切片执行 INSERT，实际执行了 %d 次", conn.insertCount)
	}
	if conn.dropCount != 0 {
		t.Fatalf("v3 物化视图不应触发重建 DROP，实际执行了 %d 次", conn.dropCount)
	}
}

func TestEnsureNginxAggSchemaUpgradesV2ToV3SuccessStatus(t *testing.T) {
	conn := &aggSchemaTestConn{
		mvDDL:        "WHERE status != 101 AND status = 304",
		filledChunks: map[int64]uint64{0: 10},
	}
	ch := &ClickHouseService{conn: conn}
	if err := ch.EnsureNginxAggSchema(context.Background(), 1); err != nil {
		t.Fatalf("EnsureNginxAggSchema() v2->v3 upgrade error: %v", err)
	}
	if conn.dropCount != 2 {
		t.Fatalf("v2 物化视图（缺少 302）应触发 DROP VIEW + DROP TABLE 平滑重建，实际 dropCount=%d", conn.dropCount)
	}
	if !strings.Contains(conn.createMVSQL, "302") || !strings.Contains(conn.createMVSQL, "304") {
		t.Fatalf("新建物化视图必须同时包含 302 与 304 字面量以兼容旧版不回退: %s", conn.createMVSQL)
	}
}

func TestFetchSLAEvaluationInputIncludesYesterdayRESTPaths(t *testing.T) {
	now := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	conn := &slaEvalInputTestConn{}
	ch := &ClickHouseService{conn: conn}

	settings := DefaultMonitorSLASettings(nil)
	resolver := NewSLAServiceResolver(
		func() MonitorSLASettings { return settings },
		nil,
		nil,
	)
	alertSvc := NewNginxMonitorAlertService(ch, nil, nil, nil)
	alertSvc.resolver = resolver

	in, err := alertSvc.fetchSLAEvaluationInput(context.Background(), now, settings, "")
	if err != nil {
		t.Fatalf("fetchSLAEvaluationInput() error: %v", err)
	}
	// 今日路径是 /api/v1/orders/2001，昨日同时段路径是 /api/v1/orders/1001（单路径请求数 < 5 未进入 ifaceYesterday，但存在于 listActivePaths）
	// 传给 GetServiceYesterdayP95 的 paths 列表必须同时包含昨日 REST 路径 /api/v1/orders/1001！
	foundYdayREST := false
	for _, p := range conn.serviceYdayPaths {
		if p == "/api/v1/orders/1001" {
			foundYdayREST = true
			break
		}
	}
	if !foundYdayREST {
		t.Fatalf("GetServiceYesterdayP95 路径参数遗漏了昨日 REST ID 路径 /api/v1/orders/1001: %v", conn.serviceYdayPaths)
	}
	if ydayP95, ok := in.ServiceYdayP95["orders"]; !ok || ydayP95 != 0.12 {
		t.Fatalf("ServiceYdayP95[orders] = (%v, %v), 期望 (0.12, true)", ydayP95, ok)
	}
	if detail := in.InterfaceWindows["api.example.com|/api/v1/orders/2001"].StatusDetails; detail.Total499 != 2 || detail.Slow499 != 1 || detail.Total5xx != 1 || detail.Total4xxNo404 != 1 {
		t.Fatalf("接口状态码明细接入失败: %+v", detail)
	}
	if detail := in.ServiceWindows["orders"].StatusDetails; detail.Total499 != 3 || detail.Slow499 != 1 || detail.Total5xx != 3 || detail.Total4xxNo404 != 1 || detail.StatusCounts[404] != 2 {
		t.Fatalf("跨入口状态码计数未合并到服务窗口或静态404泄漏: %+v", detail)
	}
}

type aggSchemaTestConn struct {
	driver.Conn
	mvDDL        string
	filledChunks map[int64]uint64
	rawDayChunks map[int]bool
	insertCount  int
	dropCount    int
	createMVSQL  string
	chunkChecks  int
}

func (c *aggSchemaTestConn) Exec(_ context.Context, query string, _ ...any) error {
	if strings.Contains(query, "DROP VIEW") || strings.Contains(query, "DROP TABLE") {
		c.dropCount++
	}
	if strings.Contains(query, "CREATE MATERIALIZED VIEW") {
		c.createMVSQL = query
	}
	if strings.Contains(query, "INSERT INTO nginxlogs.nginx_access_agg_1m") {
		c.insertCount++
	}
	return nil
}

func (c *aggSchemaTestConn) QueryRow(_ context.Context, query string, _ ...any) driver.Row {
	switch {
	case strings.Contains(query, "system.tables") && strings.Contains(query, "count()"):
		return requestLogTestRow{count: 1}
	case strings.Contains(query, "system.columns"):
		return requestLogTestRow{count: 1}
	case strings.Contains(query, "create_table_query"):
		if c.mvDDL != "" {
			return stringTestRow{val: c.mvDDL}
		}
		return stringTestRow{val: "WHERE status != 101 AND status IN (301, 302, 303, 304, 307, 308)"}
	case strings.Contains(query, "FROM nginxlogs.nginx_access"):
		// 第一次是全局 [start, cutoff) LIMIT 1 检查，后续按 idx=1, 0 顺序检查缺失切片
		if c.chunkChecks == 0 {
			c.chunkChecks++
			return requestLogTestRow{count: 1}
		}
		// idx 顺序：idx=2 已填充跳过 -> 先查 idx=1（有数据），再查 idx=0（无数据）
		idx := 2 - c.chunkChecks
		c.chunkChecks++
		if c.rawDayChunks[idx] {
			return requestLogTestRow{count: 1}
		}
		return requestLogTestRow{count: 0}
	default:
		return requestLogTestRow{count: 0}
	}
}

func (c *aggSchemaTestConn) Query(_ context.Context, query string, _ ...any) (driver.Rows, error) {
	if strings.Contains(query, "GROUP BY chunk_idx") {
		var rows [][]any
		for k, v := range c.filledChunks {
			rows = append(rows, []any{k, v})
		}
		return &multiSliceTestRows{rows: rows}, nil
	}
	return &multiSliceTestRows{}, nil
}

type stringTestRow struct {
	driver.Row
	val string
}

func (r stringTestRow) Scan(dest ...any) error {
	*dest[0].(*string) = r.val
	return nil
}

type multiSliceTestRows struct {
	driver.Rows
	rows [][]any
	idx  int
}

func (r *multiSliceTestRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *multiSliceTestRows) Scan(dest ...any) error {
	cur := r.rows[r.idx-1]
	for i, val := range cur {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(val))
	}
	return nil
}

func (r *multiSliceTestRows) Close() error { return nil }
func (r *multiSliceTestRows) Err() error   { return nil }

type slaEvalInputTestConn struct {
	driver.Conn
	mu               sync.Mutex
	serviceYdayPaths []string
}

func (c *slaEvalInputTestConn) Query(_ context.Context, query string, args ...any) (driver.Rows, error) {
	switch {
	case strings.Contains(query, "GROUP BY domain, path, status"):
		return &multiSliceTestRows{rows: [][]any{
			{"api.example.com", "/api/v1/orders/2001", int32(499), uint64(2), uint64(1)},
			{"api.example.com", "/api/v1/orders/2001", int32(500), uint64(1), uint64(0)},
			{"api.example.com", "/api/v1/orders/2001", int32(400), uint64(1), uint64(0)},
			{"api.example.com", "/api/v1/orders/2001", int32(404), uint64(2), uint64(0)},
			{"api.example.com", "/favicon.ico", int32(404), uint64(50), uint64(0)},
			{"", "/api/v1/orders/2001", int32(499), uint64(1), uint64(0)},
			{"", "/api/v1/orders/2001", int32(500), uint64(2), uint64(0)},
		}}, nil
	case strings.Contains(query, "HAVING cur_total > 0") && strings.Contains(query, "GROUP BY domain, path"):
		// 今日评估窗有 /api/v1/orders/2001 与静态路径 /favicon.ico
		return &multiSliceTestRows{rows: [][]any{
			{"api.example.com", "/api/v1/orders/2001", uint64(20), uint64(16), []float64{0.25}, uint64(100), []float64{0.10}},
			{"api.example.com", "/favicon.ico", uint64(60), uint64(10), []float64{0.05}, uint64(200), []float64{0.05}},
			{"", "/api/v1/orders/2001", uint64(15), uint64(12), []float64{0.24}, uint64(80), []float64{0.11}},
		}}, nil
	case strings.Contains(query, "GROUP BY domain, path") && strings.Contains(query, "HAVING total >="):
		// 昨日单路径均 < 20 次，因此单接口昨日 P95 为空！
		return &multiSliceTestRows{}, nil
	case strings.Contains(query, "SELECT path, sum(total_requests) AS total"):
		// listActivePaths 返回昨日同时段活跃 REST 路径 /api/v1/orders/1001
		return &multiSliceTestRows{rows: [][]any{
			{"/api/v1/orders/1001", uint64(3)},
		}}, nil
	case strings.Contains(query, "HAVING service != '' AND cur_total > 0"):
		return &multiSliceTestRows{rows: [][]any{
			{"orders", uint64(35), uint64(28), []float64{0.25}, uint64(180), []float64{0.10}, []string{"api.example.com"}},
		}}, nil
	case strings.Contains(query, "GROUP BY service") && strings.Contains(query, "HAVING service != '' AND total >="):
		if len(args) > 0 {
			if paths, ok := args[0].([]string); ok {
				c.mu.Lock()
				c.serviceYdayPaths = append([]string(nil), paths...)
				c.mu.Unlock()
			}
		}
		return &multiSliceTestRows{rows: [][]any{
			{"orders", uint64(25), []float64{0.12}},
		}}, nil
	default:
		return &multiSliceTestRows{}, nil
	}
}

func TestEmptyDomainIncludedInInterfaceAndServiceSLOs(t *testing.T) {
	conn := &emptyDomainSLATestConn{}
	ch := &ClickHouseService{conn: conn}
	settings := DefaultMonitorSLASettings(nil)
	now := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)

	// 1. GetInterfaceSLOsFiltered("", ...): 窗口查询与 30d 预算查询均不得排除 domain = ''
	conn.reset()
	ifaces, err := ch.GetInterfaceSLOsFiltered("", "", "24h", 50)
	if err != nil {
		t.Fatalf("GetInterfaceSLOsFiltered() error: %v", err)
	}
	if len(conn.queries) != 2 {
		t.Fatalf("预期执行 2 条接口 SLO SQL，实际 %d 条", len(conn.queries))
	}
	for i, q := range conn.queries {
		if strings.Contains(q, "domain != ''") {
			t.Errorf("GetInterfaceSLOsFiltered SQL[%d] 不应硬编码排除空 domain:\n%s", i, q)
		}
	}
	if len(ifaces) != 1 || ifaces[0].Domain != "" || ifaces[0].Path != "/api/v1/orders" {
		t.Fatalf("期望返回 domain='' 的接口项，实际: %+v", ifaces)
	}
	if ifaces[0].BudgetTotalRequests != 1000 || ifaces[0].BudgetConsumedErrors != 10 {
		t.Errorf("空 domain 接口 30d 预算未对齐: total=%d consumed=%d", ifaces[0].BudgetTotalRequests, ifaces[0].BudgetConsumedErrors)
	}

	// 2. GetServiceSLOs("", ...): listActivePaths / 窗口聚合 / 30d 预算均包含空 domain，且 ServiceSLOItem.Entrances 剔除空串
	conn.reset()
	svcs, err := ch.GetServiceSLOs("", "24h", 50)
	if err != nil {
		t.Fatalf("GetServiceSLOs() error: %v", err)
	}
	for i, q := range conn.queries {
		if strings.Contains(q, "domain != ''") {
			t.Errorf("GetServiceSLOs SQL[%d] 不应硬编码排除空 domain:\n%s", i, q)
		}
	}
	if len(svcs) != 2 {
		t.Fatalf("期望聚合出 2 个微服务（混合入口 + 纯空入口），实际 %d: %+v", len(svcs), svcs)
	}
	svcByName := map[string]ServiceSLOItem{}
	for _, s := range svcs {
		svcByName[s.Service] = s
	}
	if got := svcByName["orders"].Entrances; !reflect.DeepEqual(got, []string{"api.example.com"}) {
		t.Errorf("orders.Entrances 应过滤掉空串并保留真实域名，实际: %#v", got)
	}
	if got := svcByName["payments"].Entrances; got == nil || len(got) != 0 {
		t.Errorf("纯空 domain 服务的 Entrances 应为非 nil 空切片 []string{}，实际: %#v", got)
	}

	// 3. 告警分桶序列与昨日同时段基线查询均包含空 domain，且 ServiceBucketSeries.Entrances 过滤空串
	conn.reset()
	ifaceSeries, err := ch.GetInterfaceBucketSeries(context.Background(), now.Add(-time.Hour), now, 1, settings)
	if err != nil {
		t.Fatalf("GetInterfaceBucketSeries() error: %v", err)
	}
	if _, ok := ifaceSeries["|/api/v1/orders"]; !ok {
		t.Errorf("GetInterfaceBucketSeries 未返回空 domain 接口序列 key '|/api/v1/orders': %v", ifaceSeries)
	}

	ifaceYday, err := ch.GetInterfaceYesterdayP95(context.Background(), now.Add(-24*time.Hour), now.Add(-24*time.Hour+5*time.Minute), 5, settings)
	if err != nil {
		t.Fatalf("GetInterfaceYesterdayP95() error: %v", err)
	}
	if v, ok := ifaceYday["|/api/v1/orders"]; !ok || v != 0.15 {
		t.Errorf("GetInterfaceYesterdayP95 未返回空 domain 基线: (%v, %v)", v, ok)
	}

	pathMap := map[string]string{"/api/v1/orders": "orders", "/api/v1/payments": "payments"}
	svcSeries, err := ch.GetServiceBucketSeries(context.Background(), now.Add(-time.Hour), now, 1, pathMap, settings)
	if err != nil {
		t.Fatalf("GetServiceBucketSeries() error: %v", err)
	}
	if s, ok := svcSeries["orders"]; !ok || !reflect.DeepEqual(s.Entrances, []string{"api.example.com"}) {
		t.Errorf("GetServiceBucketSeries orders.Entrances 未剔除空串: %+v", s)
	}
	if s, ok := svcSeries["payments"]; !ok || s.Entrances == nil || len(s.Entrances) != 0 {
		t.Errorf("GetServiceBucketSeries payments.Entrances 应为空切片: %+v", s)
	}

	svcYday, err := ch.GetServiceYesterdayP95(context.Background(), now.Add(-24*time.Hour), now.Add(-24*time.Hour+5*time.Minute), 5, pathMap, settings)
	if err != nil {
		t.Fatalf("GetServiceYesterdayP95() error: %v", err)
	}
	if v, ok := svcYday["orders"]; !ok || v != 0.18 {
		t.Errorf("GetServiceYesterdayP95 返回异常: (%v, %v)", v, ok)
	}

	for i, q := range conn.queries {
		if strings.Contains(q, "domain != ''") {
			t.Errorf("告警分桶/基线查询 SQL[%d] 不应硬编码排除空 domain:\n%s", i, q)
		}
	}

	// 4. 反向守卫：GetMonitorDomains 与 GetDomainSLOSummaries 仍必须保留 domain != ''，防止下拉框与入口卡片出现空项
	conn.reset()
	if _, err := ch.GetMonitorDomains(); err != nil {
		t.Fatalf("GetMonitorDomains() error: %v", err)
	}
	if len(conn.queries) != 1 || !strings.Contains(conn.queries[0], "domain != ''") {
		t.Fatalf("GetMonitorDomains 必须保留 domain != '' 过滤，实际 SQL: %v", conn.queries)
	}
}

type emptyDomainSLATestConn struct {
	driver.Conn
	queries []string
}

func (c *emptyDomainSLATestConn) reset() {
	c.queries = nil
}

func (c *emptyDomainSLATestConn) Query(_ context.Context, query string, _ ...any) (driver.Rows, error) {
	c.queries = append(c.queries, query)
	switch {
	case strings.Contains(query, "SELECT DISTINCT domain"):
		return &multiSliceTestRows{rows: [][]any{{"api.example.com"}}}, nil
	case strings.Contains(query, "GROUP BY domain, path HAVING total >= 5"):
		return &multiSliceTestRows{rows: [][]any{
			{"", "/api/v1/orders", uint64(200), uint64(198), float64(24.0), []float64{0.08, 0.12, 0.20, 0.35}},
		}}, nil
	case strings.Contains(query, "GROUP BY domain, path") && strings.Contains(query, "HAVING total >="):
		return &multiSliceTestRows{rows: [][]any{
			{"", "/api/v1/orders", uint64(30), []float64{0.15}},
		}}, nil
	case strings.Contains(query, "GROUP BY domain, path") && !strings.Contains(query, "bucket_idx"):
		return &multiSliceTestRows{rows: [][]any{
			{"", "/api/v1/orders", uint64(1000), uint64(990)},
		}}, nil
	case strings.Contains(query, "SELECT path, sum(total_requests) AS total"):
		return &multiSliceTestRows{rows: [][]any{
			{"/api/v1/orders", uint64(200)},
			{"/api/v1/payments", uint64(80)},
		}}, nil
	case strings.Contains(query, "GROUP BY service") && strings.Contains(query, "groupUniqArray(domain)") && !strings.Contains(query, "bucket_idx"):
		return &multiSliceTestRows{rows: [][]any{
			{"orders", uint64(200), uint64(198), float64(24.0), []float64{0.08, 0.12, 0.20, 0.35}, []string{"", "api.example.com"}},
			{"payments", uint64(80), uint64(80), float64(8.0), []float64{0.05, 0.08, 0.11, 0.19}, []string{"", "   "}},
		}}, nil
	case strings.Contains(query, "GROUP BY service") && strings.Contains(query, "HAVING service != '' AND total >="):
		return &multiSliceTestRows{rows: [][]any{
			{"orders", uint64(30), []float64{0.18}},
		}}, nil
	case strings.Contains(query, "GROUP BY service") && !strings.Contains(query, "bucket_idx"):
		return &multiSliceTestRows{rows: [][]any{
			{"orders", uint64(1000), uint64(990)},
			{"payments", uint64(400), uint64(400)},
		}}, nil
	case strings.Contains(query, "GROUP BY domain, path, bucket_idx"):
		return &multiSliceTestRows{rows: [][]any{
			{"", "/api/v1/orders", int64(59), uint64(25), uint64(24), []float64{0.20}},
		}}, nil
	case strings.Contains(query, "GROUP BY service, bucket_idx"):
		return &multiSliceTestRows{rows: [][]any{
			{"orders", int64(59), uint64(25), uint64(24), []float64{0.20}, []string{"", "api.example.com"}},
			{"payments", int64(59), uint64(12), uint64(12), []float64{0.10}, []string{""}},
		}}, nil
	default:
		return &multiSliceTestRows{}, nil
	}
}

func TestTrafficAnomaliesAndLargeRequestsExcludeWebSocket(t *testing.T) {
	cfg := &config.AppConfig{
		TrafficAlert: config.TrafficAlertConfig{
			TimeWindow:            5,
			RequestSizeThreshold:  1048576,
			ResponseSizeThreshold: 5242880,
			CountThreshold:        3,
		},
	}

	mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "sla_ws.json"))
	s := mgr.GetLocal()
	s.IgnoreWebSocket = true
	s.WebSocketPaths = []string{"/ws", "*/realtime/*"}
	if _, err := mgr.UpdateLocal(s); err != nil {
		t.Fatalf("UpdateLocal() error: %v", err)
	}

	conn := &trafficWSTestConn{}
	ch := &ClickHouseService{conn: conn, config: cfg, slaSettings: mgr}

	// 1. 开启 WebSocket 排除：CheckTrafficAnomalies 必须附带 status != 101 与路径排除，且占位符参数顺序严格对齐
	if _, err := ch.CheckTrafficAnomalies(); err != nil {
		t.Fatalf("CheckTrafficAnomalies() error: %v", err)
	}
	if !strings.Contains(conn.lastQuery, "status != 101") || !strings.Contains(conn.lastQuery, "lower(path) !=") || !strings.Contains(conn.lastQuery, "lower(path) NOT LIKE ?") {
		t.Fatalf("CheckTrafficAnomalies 未拼接 WebSocket 排除条件:\n%s", conn.lastQuery)
	}
	wantAnomalyArgs := []any{int64(1048576), int64(5242880), 5, "/ws", "%/realtime/%", 3, 3}
	if !reflect.DeepEqual(conn.lastArgs, wantAnomalyArgs) {
		t.Fatalf("CheckTrafficAnomalies 参数顺序不符:\ngot:  %#v\nwant: %#v", conn.lastArgs, wantAnomalyArgs)
	}

	// 2. 开启 WebSocket 排除：GetRecentLargeRequests 同样过滤 status != 101 与 WebSocket 路径，且 LIMIT 在末尾
	if _, err := ch.GetRecentLargeRequests("api.example.com", "/api", 10); err != nil {
		t.Fatalf("GetRecentLargeRequests() error: %v", err)
	}
	if !strings.Contains(conn.lastQuery, "status != 101") || !strings.Contains(conn.lastQuery, "lower(path) NOT LIKE ?") {
		t.Fatalf("GetRecentLargeRequests 未拼接 WebSocket 排除条件:\n%s", conn.lastQuery)
	}
	wantLargeArgs := []any{5, "api.example.com", "/api", int64(1048576), int64(5242880), "/ws", "%/realtime/%", 10}
	if !reflect.DeepEqual(conn.lastArgs, wantLargeArgs) {
		t.Fatalf("GetRecentLargeRequests 参数顺序不符:\ngot:  %#v\nwant: %#v", conn.lastArgs, wantLargeArgs)
	}

	// 3. 关闭 IgnoreWebSocket 开关后，不再附加过滤子句或多余参数
	s.IgnoreWebSocket = false
	if _, err := mgr.UpdateLocal(s); err != nil {
		t.Fatalf("UpdateLocal(disable) error: %v", err)
	}
	if _, err := ch.CheckTrafficAnomalies(); err != nil {
		t.Fatalf("CheckTrafficAnomalies(disabled) error: %v", err)
	}
	if strings.Contains(conn.lastQuery, "status != 101") {
		t.Fatalf("关闭 IgnoreWebSocket 后不应继续附带 status != 101:\n%s", conn.lastQuery)
	}
	wantDisabledArgs := []any{int64(1048576), int64(5242880), 5, 3, 3}
	if !reflect.DeepEqual(conn.lastArgs, wantDisabledArgs) {
		t.Fatalf("关闭 IgnoreWebSocket 后参数不符: got %#v, want %#v", conn.lastArgs, wantDisabledArgs)
	}
}

type trafficWSTestConn struct {
	driver.Conn
	lastQuery string
	lastArgs  []any
}

func (c *trafficWSTestConn) Query(_ context.Context, query string, args ...any) (driver.Rows, error) {
	c.lastQuery = query
	c.lastArgs = args
	return &multiSliceTestRows{}, nil
}

func TestEmptyDomainSentinelAndInterfacePathFilter(t *testing.T) {
	mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "sla_sentinel.json"))
	conn := &sentinelPathTestConn{}
	ch := &ClickHouseService{conn: conn, slaSettings: mgr}

	// 1. 单接口抽屉精确隔离空 domain：传入 EmptyDomainSentinel 时生成 AND domain = '' 而非跨全站查询或 domain = '__EMPTY__'
	if _, err := ch.GetTrend(EmptyDomainSentinel, "/api/v1/orders", "24h", ""); err != nil {
		t.Fatalf("GetTrend(EmptyDomainSentinel) error: %v", err)
	}
	if len(conn.queries) != 1 || !strings.Contains(conn.queries[0], "AND domain = ''") || strings.Contains(conn.queries[0], "AND domain = ?") {
		t.Fatalf("GetTrend(EmptyDomainSentinel) SQL 未精确过滤空 domain:\n%s", strings.Join(conn.queries, "\n"))
	}

	conn.reset()
	start := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	if _, err := ch.GetRequestLogs(EmptyDomainSentinel, "/api/v1/orders", start, start.Add(time.Hour), false, 1, 20); err != nil {
		t.Fatalf("GetRequestLogs(EmptyDomainSentinel) error: %v", err)
	}
	if len(conn.rowQueries) == 0 || !strings.Contains(conn.rowQueries[0], "AND domain = ''") {
		t.Fatalf("GetRequestLogs(EmptyDomainSentinel) count SQL 未精确过滤空 domain:\n%v", conn.rowQueries)
	}
	if len(conn.queries) != 1 || !strings.Contains(conn.queries[0], "AND domain = ''") {
		t.Fatalf("GetRequestLogs(EmptyDomainSentinel) select SQL 未精确过滤空 domain:\n%v", conn.queries)
	}

	// 2. GetInterfaceSLOsWithPath 传入精确 pathFilter：附带 AND path = ? 且使用 HAVING total > 0（不丢弃低频告警接口或 Top100 之外的长尾接口）
	conn.reset()
	items, err := ch.GetInterfaceSLOsWithPath("", "", "/api/v1/report/export", "24h", 100)
	if err != nil {
		t.Fatalf("GetInterfaceSLOsWithPath() error: %v", err)
	}
	if len(items) != 1 || items[0].Path != "/api/v1/report/export" || items[0].TotalRequests != 2 {
		t.Fatalf("GetInterfaceSLOsWithPath 应返回低频精确接口 (total=2)，实际: %+v", items)
	}
	if len(conn.queries) < 2 || !strings.Contains(conn.queries[0], "AND path = ?") || !strings.Contains(conn.queries[0], "HAVING total > 0") {
		t.Fatalf("GetInterfaceSLOsWithPath SQL 应包含 AND path = ? 与 HAVING total > 0:\n%s", conn.queries[0])
	}
	if !strings.Contains(conn.queries[1], "AND path = ?") {
		t.Fatalf("GetInterfaceSLOsWithPath 30d 预算 SQL 应同步包含 AND path = ?:\n%s", conn.queries[1])
	}

	// 3. GetInterfaceSLOsWithPath 命中 WebSocket 路径时直接返回空切片且不查询 ClickHouse
	conn.reset()
	wsItems, err := ch.GetInterfaceSLOsWithPath("", "", "/ws", "24h", 100)
	if err != nil {
		t.Fatalf("GetInterfaceSLOsWithPath(/ws) error: %v", err)
	}
	if len(wsItems) != 0 || len(conn.queries) != 0 {
		t.Fatalf("WebSocket 路径应被短路忽略，实际 items=%+v queries=%d", wsItems, len(conn.queries))
	}
}

type sentinelPathTestConn struct {
	driver.Conn
	queries    []string
	rowQueries []string
}

func (c *sentinelPathTestConn) reset() {
	c.queries = nil
	c.rowQueries = nil
}

func (c *sentinelPathTestConn) QueryRow(_ context.Context, query string, _ ...any) driver.Row {
	c.rowQueries = append(c.rowQueries, query)
	return requestLogTestRow{count: 0}
}

func (c *sentinelPathTestConn) Query(_ context.Context, query string, _ ...any) (driver.Rows, error) {
	c.queries = append(c.queries, query)
	switch {
	case strings.Contains(query, "GROUP BY domain, path HAVING total > 0"):
		return &multiSliceTestRows{rows: [][]any{
			{"", "/api/v1/report/export", uint64(2), uint64(2), float64(1.6), []float64{0.50, 0.70, 0.90, 0.95}},
		}}, nil
	case strings.Contains(query, "GROUP BY domain, path"):
		return &multiSliceTestRows{rows: [][]any{
			{"", "/api/v1/report/export", uint64(10), uint64(10)},
		}}, nil
	default:
		return &multiSliceTestRows{}, nil
	}
}

type computeTopTestConn struct {
	driver.Conn
	queries []string
	args    [][]any
	rows    [][]any
}

func (c *computeTopTestConn) Query(_ context.Context, query string, args ...any) (driver.Rows, error) {
	c.queries = append(c.queries, query)
	c.args = append(c.args, args)
	return &multiSliceTestRows{rows: c.rows}, nil
}

func TestComputeTopExcludesStaticNoiseAndIgnoredPaths(t *testing.T) {
	mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "sla_top.json"))
	s := mgr.GetLocal()
	s.IgnoredPaths = []string{"/ossProxy/*"}
	if _, err := mgr.UpdateLocal(s); err != nil {
		t.Fatalf("UpdateLocal() error: %v", err)
	}

	conn := &computeTopTestConn{
		rows: [][]any{
			{"/ossProxy/media/graph/HLS/SHY3_YT_4.jpg", uint64(6), uint64(0), float64(0.6), []float64{0.05, 0.08, 0.10, 0.12}},
			{"/ossProxy/media/graph/HLS/%E7%94%B5%E7%9F%B31", uint64(75), uint64(0), float64(7.5), []float64{0.05, 0.08, 0.10, 0.12}},
			{"/favicon.ico", uint64(50), uint64(0), float64(5.0), []float64{0.05, 0.08, 0.10, 0.12}},
			{"/api/v1/alpha", uint64(10), uint64(0), float64(2.0), []float64{0.10, 0.15, 0.20, 0.30}},
			{"/mainApi/mobile/Util/getQueryInfo", uint64(185), uint64(0), float64(55.5), []float64{0.10, 0.20, 0.45, 0.60}},
			{"/mainApi/orders/list", uint64(100), uint64(99), float64(80.0), []float64{0.40, 0.60, 0.90, 1.20}},
		},
	}
	ch := &ClickHouseService{conn: conn, slaSettings: mgr}

	// 1. 排行模式 (path == ""): 过滤静态资源 + IgnoredPaths，并按 ErrorRate -> ErrorCount 确定性排序
	resp, err := ch.computeTop(context.Background(), "", "", time.Now().Add(-time.Hour), time.Now(), mgr.GetLocal())
	if err != nil {
		t.Fatalf("computeTop() error: %v", err)
	}
	if len(conn.queries) != 1 || !strings.Contains(conn.queries[0], "lower(path) NOT LIKE ?") {
		t.Fatalf("computeTop SQL 应包含排除条件: %v", conn.queries)
	}
	foundOssProxyArg := false
	for _, a := range conn.args[0] {
		if a == "/ossproxy/%" {
			foundOssProxyArg = true
			break
		}
	}
	if !foundOssProxyArg {
		t.Fatalf("computeTop SQL 参数缺少 /ossproxy/%%: %#v", conn.args[0])
	}
	if len(resp.ErrorPaths) != 3 {
		t.Fatalf("ErrorPaths 应仅保留 3 个业务接口（排除 .jpg/.ico/ossProxy），实际: %+v", resp.ErrorPaths)
	}
	// 错误率同为 100% 时，ErrorCount=185 必须排在 ErrorCount=10 之前
	if resp.ErrorPaths[0].Path != "/mainApi/mobile/Util/getQueryInfo" || resp.ErrorPaths[1].Path != "/api/v1/alpha" {
		t.Fatalf("ErrorPaths 同错误率平局排序不符合 ErrorCount 降序预期: %+v", resp.ErrorPaths)
	}
	if resp.SlowPaths[0].Path != "/mainApi/orders/list" {
		t.Fatalf("SlowPaths 首位应为 P95 最高的 /mainApi/orders/list，实际: %+v", resp.SlowPaths)
	}

	// 2. 显式指定单 path 查询：命中 IgnoredPaths 时由 cachedGetTop 短路为空
	ignoredResp, err := ch.GetTopContext(context.Background(), "", "/ossProxy/media/graph/HLS/%E7%94%B5%E7%9F%B31", "1h")
	if err != nil {
		t.Fatalf("GetTopContext(ignored) error: %v", err)
	}
	if len(ignoredResp.ErrorPaths) != 0 || len(ignoredResp.SlowPaths) != 0 {
		t.Fatalf("显式查询被忽略路径应返回空列表，实际: %+v", ignoredResp)
	}

	// 3. 显式指定未被忽略的静态路径时仍可查
	staticConn := &computeTopTestConn{
		rows: [][]any{
			{"/favicon.ico", uint64(50), uint64(0), float64(5.0), []float64{0.05, 0.08, 0.10, 0.12}},
		},
	}
	chStatic := &ClickHouseService{conn: staticConn, slaSettings: mgr}
	staticResp, err := chStatic.computeTop(context.Background(), "", "/favicon.ico", time.Now().Add(-time.Hour), time.Now(), mgr.GetLocal())
	if err != nil || len(staticResp.ErrorPaths) != 1 || staticResp.ErrorPaths[0].Path != "/favicon.ico" {
		t.Fatalf("显式指定未被忽略单 path 应允许查询，实际: %+v err=%v", staticResp, err)
	}
}
