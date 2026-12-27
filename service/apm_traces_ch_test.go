package service

import (
	"context"
	"encoding/json"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestApmTracesEngine_ValidationFiltersWaterfallAndEbpfTranslation(t *testing.T) {
	if err := ValidateApmTraceID("4bf92f3577b34da6a3ce929d0e0e4736"); err != nil {
		t.Fatalf("合法 trace_id 被误拒: %v", err)
	}
	for _, bad := range []string{"", "bad/trace", "../etc", "abc; DROP TABLE", "id with space"} {
		if err := ValidateApmTraceID(bad); err == nil {
			t.Fatalf("非法 trace_id %q 应被拒绝", bad)
		}
	}

	durMin := 50.0
	w := &ApmWorld{
		AuxServiceNames: []string{"otel-collector", "prometheus"},
		AuxPodIPs:       []string{"10.244.0.5"},
		Apps: map[string]*ApmAppSnapshot{
			"TST-1:prod:StatefulSet:mysql": {
				ID:          "TST-1:prod:StatefulSet:mysql",
				Namespace:   "prod",
				Kind:        "StatefulSet",
				Name:        "mysql",
				ServiceVIPs: []string{"10.96.50.10"},
				ListenPorts: []string{"3306"},
				Instances:   []*ApmInstanceSnapshot{{PodIP: "10.244.2.15"}},
			},
		},
		VIPToAppIDs:   map[string][]string{"10.96.50.10:3306": {"TST-1:prod:StatefulSet:mysql"}, "10.96.50.10": {"TST-1:prod:StatefulSet:mysql"}},
		PodIPToAppID:  map[string]string{"10.244.2.15": "TST-1:prod:StatefulSet:mysql"},
		ListenToAppID: map[ApmListenAddr]string{{IP: "10.244.2.15", Port: "3306"}: "TST-1:prod:StatefulSet:mysql"},
		IPToFQDN:      map[string]string{"93.184.216.34": "api.stripe.com"},
	}

	otelConds, otelArgs := buildTraceSQLFilters("otel", CorootTraceQueryOptions{
		ExcludeAux: true,
		ErrorsOnly: true,
		DurFromMs:  &durMin,
		Filters:    []CorootTraceFilter{{Field: "ServiceName", Op: "=", Value: "order-svc"}},
	}, w, true, false, false)
	joinedOtel := strings.Join(otelConds, " AND ")
	if !strings.Contains(joinedOtel, "NOT startsWith(ServiceName, '/')") ||
		!strings.Contains(joinedOtel, "ServiceName = @flt_0") ||
		!strings.Contains(joinedOtel, "ServiceName NOT IN (@auxSvcs)") ||
		!strings.Contains(joinedOtel, "SpanAttributes['net.sock.peer.addr'] NOT IN (@auxIPs)") ||
		strings.Contains(joinedOtel, "ResourceAttributes['net.sock.peer.addr']") ||
		!strings.Contains(joinedOtel, "(Duration >= @durFrom OR StatusCode = 'STATUS_CODE_ERROR')") {
		t.Fatalf("OTel 过滤条件生成不符: %s (args=%d)", joinedOtel, len(otelArgs))
	}

	otelColConds, _ := buildTraceSQLFilters("otel", CorootTraceQueryOptions{ExcludeAux: true}, w, false, false, true)
	if !strings.Contains(strings.Join(otelColConds, " AND "), "NetSockPeerAddr NOT IN (@auxIPs)") {
		t.Fatalf("包含 NetSockPeerAddr 物化列时应优先使用列过滤: %v", otelColConds)
	}

	ebpfConds, _ := buildTraceSQLFilters("ebpf", CorootTraceQueryOptions{ExcludeAux: true}, w, false, false, false)
	if !strings.Contains(strings.Join(ebpfConds, " AND "), "startsWith(ServiceName, '/')") {
		t.Fatalf("eBPF 过滤条件缺少 startsWith(ServiceName, '/'): %v", ebpfConds)
	}

	// 验证 eBPF 目标 IP:Port -> K8s 服务名 / 外部域名反解
	if got := resolveEbpfTargetService("10.96.50.10", "3306", w); got != "mysql" {
		t.Fatalf("VIP 反解应得 mysql, got %q", got)
	}
	if got := resolveEbpfTargetService("93.184.216.34", "443", w); got != "api.stripe.com" {
		t.Fatalf("外部域名反解应得 api.stripe.com, got %q", got)
	}
	sc := buildEbpfAppMatchScope(w.Apps["TST-1:prod:StatefulSet:mysql"], w)
	if sc == nil || len(sc.serverIPs) != 2 {
		t.Fatalf("单应用双向 eBPF 匹配范围缺少 VIP + PodIP: %+v", sc)
	}

	// 验证瀑布树净自耗时（合并重叠子区间）、关键路径与叶子错误根因标记
	baseTs := time.UnixMilli(1700000000000)
	rawSpans := []rawClickHouseSpan{
		{
			Timestamp:    baseTs,
			TraceID:      "tr-1",
			SpanID:       "root",
			ParentSpanID: "",
			SpanName:     "POST /checkout",
			SpanKind:     "SPAN_KIND_SERVER",
			ServiceName:  "api-gateway",
			DurationNs:   100 * 1e6, // 0..100ms
			StatusCode:   "STATUS_CODE_ERROR",
		},
		{
			Timestamp:    baseTs.Add(10 * time.Millisecond),
			TraceID:      "tr-1",
			SpanID:       "c1",
			ParentSpanID: "root",
			SpanName:     "CreateOrder",
			SpanKind:     "SPAN_KIND_SERVER",
			ServiceName:  "order-svc",
			DurationNs:   50 * 1e6, // 10..60ms
			StatusCode:   "STATUS_CODE_OK",
		},
		{
			Timestamp:     baseTs.Add(40 * time.Millisecond),
			TraceID:       "tr-1",
			SpanID:        "c2",
			ParentSpanID:  "root",
			SpanName:      "ChargeCard",
			SpanKind:      "SPAN_KIND_CLIENT",
			ServiceName:   "payment-svc",
			DurationNs:    55 * 1e6, // 40..95ms（与 c1 在 40..60ms 重叠，合并覆盖 10..95ms = 85ms，root 自耗时应为 15ms！）
			StatusCode:    "STATUS_CODE_ERROR",
			StatusMessage: "card declined",
			ResourceAttrs: map[string]string{"k8s.namespace.name": "prod", "k8s.pod.name": "payment-svc-abc"},
			SpanAttrs:     map[string]string{"db.statement": "INSERT INTO charges VALUES (1)"},
		},
	}

	detail := BuildTraceDetailFromRawSpans("TST-1", "tr-1", rawSpans, w)
	if detail.SpanCount != 3 || detail.ErrorCount != 2 || detail.TotalDurationMs != 100 {
		t.Fatalf("瀑布汇总统计不符: %+v", detail)
	}
	rootSpan := detail.Spans[0]
	if rootSpan.SelfDurationMs != 15 || rootSpan.IsLeafError || !rootSpan.OnCriticalPath {
		t.Fatalf("Root Span 自耗时/叶子错误/关键路径计算不符: %+v", rootSpan)
	}
	leafSpan := detail.Spans[2]
	if !leafSpan.IsLeafError || !leafSpan.OnCriticalPath || leafSpan.CodeLang != "sql" {
		t.Fatalf("Leaf Span 根因标记或代码高亮提取不符: %+v", leafSpan)
	}
}

func TestApmTracesEngine_HistogramMVTruncatesStartMinuteAndCastsDurationToInt64(t *testing.T) {
	from := time.Date(2026, 11, 12, 12, 0, 37, 0, time.UTC)
	to := time.Date(2026, 11, 12, 12, 15, 37, 0, time.UTC)
	mvCreated := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)

	var capturedHeatmapSQL string
	var capturedHmFrom time.Time
	var capturedListSQLs []string

	mockConn := &mockApmCHConn{
		queryRowFn: func(ctx context.Context, query string, args ...any) driver.Row {
			switch {
			case strings.Contains(query, "SELECT metadata_modification_time FROM system.tables"):
				return fakeCHRow{scanFn: func(dest ...any) error {
					*(dest[0].(*time.Time)) = mvCreated
					return nil
				}}
			case strings.Contains(query, "SELECT toUInt64(count(1))"):
				return fakeCHRow{scanFn: func(dest ...any) error {
					*(dest[0].(*uint64)) = 1
					return nil
				}}
			case strings.Contains(query, "addSeconds(max(End), 1)"):
				return fakeCHRow{scanFn: func(dest ...any) error {
					*(dest[0].(*time.Time)) = from
					*(dest[1].(*time.Time)) = to
					return nil
				}}
			}
			return fakeCHRow{}
		},
		queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
			if strings.Contains(query, "otel_traces_histogram") {
				capturedHeatmapSQL = query
				for _, a := range args {
					if nv, ok := a.(driver.NamedDateValue); ok && nv.Name == "hmFrom" {
						capturedHmFrom = nv.Value
					}
				}
				return &fakeCHRows{items: [][]any{
					{from.Truncate(time.Minute), float64(10), uint64(5), uint64(1)},
				}}, nil
			}
			capturedListSQLs = append(capturedListSQLs, query)
			if strings.Contains(query, "SELECT TraceId FROM") {
				return &fakeCHRows{items: [][]any{{"tr-abc"}}}, nil
			}
			if strings.Contains(query, "AS maxSpanNs") {
				return &fakeCHRows{items: [][]any{
					{"tr-abc", "sp-1", "order-svc", "GET /orders", from, int64(25_000_000), int64(25_000_000), uint64(2), uint64(0), []string{"order-svc", "mysql"}, "", "GET", "200", "", "prod", "order-svc-1"},
				}}, nil
			}
			return &fakeCHRows{}, nil
		},
	}

	ch := &ResolvedApmClickHouse{
		Cluster:            "TST-1",
		Conn:               mockConn,
		Database:           "kubea_apm",
		HasOtelTraces:      true,
		HasHistogramMV:     true,
		HasTraceIdTs:       true,
		HasNetSockPeerAddr: true,
		existingTables: map[string]bool{
			"otel_traces":           true,
			"otel_traces_histogram": true,
			"otel_traces_trace_id_ts": true,
		},
	}

	engine := NewApmTracesEngine(nil)
	hm, err := engine.buildTraceHeatmap(context.Background(), ch, "otel", CorootTraceQueryOptions{}, from, to, nil)
	if err != nil {
		t.Fatalf("buildTraceHeatmap 失败: %v", err)
	}
	if !capturedHmFrom.Equal(from.Truncate(time.Minute)) {
		t.Fatalf("MV 查询 hmFrom 应按分钟向下取整以保留首个分钟桶: got %v, want %v", capturedHmFrom, from.Truncate(time.Minute))
	}
	if !strings.Contains(capturedHeatmapSQL, "SpanKind IN ('SPAN_KIND_SERVER', 'SPAN_KIND_CONSUMER')") {
		t.Fatalf("MV 热力图过滤条件应兼容下游 SERVER/CONSUMER Span: %s", capturedHeatmapSQL)
	}
	if hm == nil || len(hm.TimestampsMs) == 0 {
		t.Fatalf("热力图返回为空: %+v", hm)
	}

	items, total, err := engine.queryOtelTracesPage(context.Background(), ch, "TST-1", CorootTraceQueryOptions{}, from, to, 1, 20, nil)
	if err != nil || total != 1 || len(items) != 1 {
		t.Fatalf("queryOtelTracesPage 失败: err=%v total=%d items=%+v", err, total, items)
	}
	joinedListSQL := strings.Join(capturedListSQLs, "\n")
	if !strings.Contains(joinedListSQL, "toInt64(max(Duration)) AS maxSpanNs") || !strings.Contains(joinedListSQL, "toInt64(Duration)") {
		t.Fatalf("OTel 聚合 SQL 必须显式转换 toInt64(Duration) 以兼容标准 otel-collector UInt64 列:\n%s", joinedListSQL)
	}
}

func TestApmTracesEngine_ErrorCausesExcludesUpstreamPassThroughAndProbesEbpfFallback(t *testing.T) {
	from := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 12, 11, 0, 0, 0, time.UTC)

	errSQL, errArgs := buildErrorCausesQuery(
		"`kubea_apm`.`otel_traces_distributed`",
		CorootTraceQueryOptions{
			Filters: []CorootTraceFilter{{Field: "ServiceName", Op: "=", Value: "api-gateway"}},
		},
		from,
		to,
		nil,
		true,
	)
	for _, must := range []string{
		"(TraceId, SpanId) GLOBAL NOT IN (SELECT TraceId, ParentSpanId FROM `kubea_apm`.`otel_traces_distributed`",
		"StatusCode = 'STATUS_CODE_ERROR' AND ParentSpanId != ''",
		"m['exception.message']",
		"m['exception.type']",
		"Events.Attributes",
		"SpanAttributes['http.status_code']",
		"SpanAttributes['http.response.status_code']",
		"ServiceName = @flt_0",
	} {
		if !strings.Contains(errSQL, must) {
			t.Fatalf("buildErrorCausesQuery 缺少关键叶子错误根因/异常事件提取片段 %q:\n%s", must, errSQL)
		}
	}
	if strings.Count(errSQL, "ServiceName = @flt_0") != 1 {
		t.Fatalf("子查询不应携带外层 ServiceName 过滤条件（否则无法剔除跨服务下游错误透传）:\n%s", errSQL)
	}
	if len(errArgs) < 3 {
		t.Fatalf("buildErrorCausesQuery 参数绑定不足: %d", len(errArgs))
	}

	// 验证当 OTel 通道为空且同窗口存在 eBPF 流量时 GetTracesOverview 返回 EbpfAvailable = true
	var sawEbpfProbe bool
	mockConn := &mockApmCHConn{
		queryRowFn: func(ctx context.Context, query string, args ...any) driver.Row {
			if strings.Contains(query, "startsWith(ServiceName, '/') LIMIT 1") {
				sawEbpfProbe = true
				return fakeCHRow{scanFn: func(dest ...any) error {
					*(dest[0].(*uint8)) = 1
					return nil
				}}
			}
			return fakeCHRow{}
		},
		queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
			return &fakeCHRows{}, nil
		},
	}

	resolver := NewApmClickHouseResolver(&config.ApmConfig{ClickHouseAddr: "127.0.0.1:9000", ClickHouseDatabase: "kubea_apm"}, nil, nil, nil)
	resolver.SetOpenConnForTest(func(*clickhouse.Options) (ApmClickHouseConn, error) {
		return &mockApmCHConn{
			queryRowFn: mockConn.queryRowFn,
			queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
				if strings.Contains(query, "SELECT name FROM system.tables") {
					return &fakeCHRows{items: [][]any{{"otel_traces"}}}, nil
				}
				return mockConn.queryFn(ctx, query, args...)
			},
		}, nil
	})

	engine := NewApmTracesEngine(resolver)
	ov, err := engine.GetTracesOverview(context.Background(), "TST-1", CorootTraceQueryOptions{Source: "otel", From: "now-1h"}, nil)
	if err != nil {
		t.Fatalf("GetTracesOverview 失败: %v", err)
	}
	if !sawEbpfProbe || !ov.EbpfAvailable {
		t.Fatalf("空 OTel 下应探测并返回 EbpfAvailable=true, got sawProbe=%v ebpfAvailable=%v", sawEbpfProbe, ov.EbpfAvailable)
	}
}

func TestApmTracesEngine_ZeroErrorsOverviewNeverSerializesNullSlices(t *testing.T) {
	resolver := NewApmClickHouseResolver(&config.ApmConfig{ClickHouseAddr: "127.0.0.1:9000", ClickHouseDatabase: "kubea_apm"}, nil, nil, nil)
	resolver.SetOpenConnForTest(func(*clickhouse.Options) (ApmClickHouseConn, error) {
		return &mockApmCHConn{
			queryRowFn: func(ctx context.Context, query string, args ...any) driver.Row {
				return fakeCHRow{}
			},
			queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "SELECT name FROM system.tables"):
					return &fakeCHRows{items: [][]any{{"otel_traces"}}}, nil
				case strings.Contains(query, "SELECT ServiceName, SpanName, toFloat64(roundDown"):
					// overallTotal > 0 但 overallFailed == 0
					return &fakeCHRows{items: [][]any{{"frontend", "GET /api/products", float64(25), uint64(42), uint64(0)}}}, nil
				default:
					return &fakeCHRows{}, nil
				}
			},
		}, nil
	})

	engine := NewApmTracesEngine(resolver)
	ov, err := engine.GetTracesOverview(context.Background(), "TST-1", CorootTraceQueryOptions{Source: "otel", From: "now-1h"}, nil)
	if err != nil {
		t.Fatalf("GetTracesOverview 失败: %v", err)
	}
	raw, err := json.Marshal(ov)
	if err != nil {
		t.Fatalf("json.Marshal 失败: %v", err)
	}
	jsonStr := string(raw)
	for _, forbidden := range []string{
		`"services":null`,
		`"routes":null`,
		`"errorCauses":null`,
		`"attrDiffs":null`,
	} {
		if strings.Contains(jsonStr, forbidden) {
			t.Fatalf("GetTracesOverview JSON 序列化包含非法 null 数组字段 %s: %s", forbidden, jsonStr)
		}
	}
}

func TestApmTracesEngine_HasApplicationTraces_OtelAndEbpfFallback(t *testing.T) {
	now := time.Unix(1_700_003_600, 0)
	from := now.Add(-1 * time.Hour)
	app := &ApmAppSnapshot{
		ID:          "TST-1:default:Deployment:app-frame-auth",
		Namespace:   "default",
		Kind:        "Deployment",
		Name:        "app-frame-auth",
		ServiceVIPs: []string{"10.97.97.179"},
		Instances:   []*ApmInstanceSnapshot{{PodName: "app-frame-auth-abc", PodIP: "10.244.0.252"}},
	}

	engine := NewApmTracesEngine(nil)

	// 1. OTel 命中
	chOtel := &ResolvedApmClickHouse{
		Cluster:        "TST-1",
		Database:       "coroot_8e40m1yv",
		HasOtelTraces:  true,
		existingTables: map[string]bool{"otel_traces": true},
		Conn: &mockApmCHConn{
			queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "SELECT DISTINCT ServiceName"):
					return &fakeCHRows{items: [][]any{{"app-frame-auth"}}}, nil
				case strings.Contains(query, "ServiceName = @svc LIMIT 1"):
					return &fakeCHRows{items: [][]any{{uint8(1)}}}, nil
				default:
					return &fakeCHRows{}, nil
				}
			},
		},
	}
	if !engine.HasApplicationTraces(context.Background(), chOtel, app, nil, from, now) {
		t.Fatalf("OTel 命中时 HasApplicationTraces 应返回 true")
	}

	// 2. OTel 未命中但 eBPF 命中
	chEbpf := &ResolvedApmClickHouse{
		Cluster:        "TST-1",
		Database:       "coroot_8e40m1yv",
		HasOtelTraces:  true,
		existingTables: map[string]bool{"otel_traces": true},
		Conn: &mockApmCHConn{
			queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
				if strings.Contains(query, "startsWith(ServiceName, '/')") && strings.Contains(query, "LIMIT 1") {
					return &fakeCHRows{items: [][]any{{uint8(1)}}}, nil
				}
				return &fakeCHRows{}, nil
			},
		},
	}
	if !engine.HasApplicationTraces(context.Background(), chEbpf, app, nil, from, now) {
		t.Fatalf("eBPF 命中时 HasApplicationTraces 应返回 true")
	}

	// 3. 双通道均无数据
	chMiss := &ResolvedApmClickHouse{
		Cluster:        "TST-1",
		Database:       "coroot_8e40m1yv",
		HasOtelTraces:  true,
		existingTables: map[string]bool{"otel_traces": true},
		Conn:           &mockApmCHConn{},
	}
	if engine.HasApplicationTraces(context.Background(), chMiss, app, nil, from, now) {
		t.Fatalf("无链路数据时 HasApplicationTraces 应返回 false")
	}
}

func TestApmTraces_EbpfSpanCountHeatmapRawQuantilesAndDecoupledBuildWorld(t *testing.T) {
	from := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 12, 12, 15, 0, 0, time.UTC)

	mockConn := &mockApmCHConn{
		queryRowFn: func(ctx context.Context, query string, args ...any) driver.Row {
			if strings.Contains(query, "SELECT toUInt64(count(1))") {
				return fakeCHRow{scanFn: func(dest ...any) error {
					*(dest[0].(*uint64)) = 1
					return nil
				}}
			}
			return fakeCHRow{}
		},
		queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "SELECT name FROM system.tables"):
				return &fakeCHRows{items: [][]any{{"otel_traces"}}}, nil
			case strings.Contains(query, "SELECT TraceId, toUInt64(count(1))"):
				return &fakeCHRows{items: [][]any{{"tr-ebpf-1", uint64(4)}}}, nil
			case strings.Contains(query, "toStartOfInterval(Timestamp"):
				return &fakeCHRows{items: [][]any{
					{from, float64(25), uint64(6), uint64(1)},
				}}, nil
			case strings.Contains(query, "ParentSpanId, SpanName, SpanKind"):
				return &fakeCHRows{items: [][]any{
					{
						from, "tr-ebpf-1", "sp-ebpf-1", "", "SELECT 1", "SPAN_KIND_CLIENT", "/k8s/biz/order-api",
						int64(30_000_000), "STATUS_CODE_OK", "",
						map[string]string{"container.id": "/k8s/biz/order-api-abc/app"},
						map[string]string{"db.system": "mysql", "net.peer.name": "10.96.10.10", "net.peer.port": "3306"},
						[]time.Time{}, []string{}, []map[string]string{},
					},
				}}, nil
			case strings.Contains(query, "ResourceAttributes, SpanAttributes"):
				return &fakeCHRows{items: [][]any{
					{
						from, "tr-ebpf-1", "sp-ebpf-1", "SELECT 1", "/k8s/biz/order-api",
						int64(30_000_000), "STATUS_CODE_OK", "",
						map[string]string{"container.id": "/k8s/biz/order-api-abc/app"},
						map[string]string{"db.system": "mysql", "net.peer.name": "10.96.10.10", "net.peer.port": "3306"},
					},
				}}, nil
			default:
				return &fakeCHRows{}, nil
			}
		},
	}

	resolver := NewApmClickHouseResolver(&config.ApmConfig{ClickHouseAddr: "127.0.0.1:9000", ClickHouseDatabase: "kubea_apm"}, nil, nil, nil)
	resolver.SetOpenConnForTest(func(*clickhouse.Options) (ApmClickHouseConn, error) {
		return mockConn, nil
	})

	// 1. 验证 GetApplicationTracing(channel="ebpf") 同时生成热力图(含 raw_counts / p50_ms / p95_ms) 与聚合 span_count
	engine := NewApmTracesEngine(resolver)
	app := &ApmAppSnapshot{
		ID: "TST-1:biz:Deployment:order-api", Namespace: "biz", Kind: "Deployment", Name: "order-api",
		ServiceVIPs: []string{"10.96.10.9"}, Instances: []*ApmInstanceSnapshot{{PodName: "order-api-abc", PodIP: "10.244.1.9"}},
	}
	res, err := engine.GetApplicationTracing(context.Background(), "TST-1", app, CorootTraceQueryOptions{
		Source: "ebpf", From: from.Format(time.RFC3339), To: to.Format(time.RFC3339),
	}, nil)
	if err != nil {
		t.Fatalf("GetApplicationTracing(ebpf) 失败: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].SpanCount != 4 || res.Items[0].SpanCountSnake != 4 {
		t.Fatalf("eBPF span_count 未按 TraceId 聚合真实计数 (4): %+v", res.Items)
	}
	if res.Heatmap == nil || len(res.Heatmap.Buckets) != 12 || len(res.Heatmap.P50Ms) == 0 || len(res.Heatmap.P95Ms) == 0 {
		t.Fatalf("eBPF 模式应返回含 P50/P95 的热力图: %+v", res.Heatmap)
	}
	var sumRaw int64
	for _, v := range res.Heatmap.Buckets[3].RawCounts {
		sumRaw += v
	}
	if sumRaw != 6 {
		t.Fatalf("Heatmap Bucket[3] RawCounts 期望累加 6，实际 %d", sumRaw)
	}

	// 2. 验证 GetTracesOverview / GetTracesList / GetTraceDetail 不触发同步全量 BuildWorld PromQL
	var promCalls atomic.Int32
	cs := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "biz", Name: "order-api-abc"},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.1.9"},
	})
	dsStore := NewApmDatasourceStore(nil, "default", t.TempDir()+"/ds.json")
	_ = dsStore.Upsert(UpsertApmDatasourceInput{Scope: "default", MetricsEndpoint: "http://vm.local:8428"})
	mr := NewApmMetricsResolver(&config.ApmConfig{}, dsStore, func(string) (kubernetes.Interface, error) { return cs, nil })
	mr.SetHTTPClientForTest(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			promCalls.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"success","data":{"resultType":"vector","result":[]}}`)), Request: req}, nil
		}),
	})
	wb := NewApmWorldBuilder(mr, func(string) (kubernetes.Interface, error) { return cs, nil })
	svc := NewApmService(&config.ApmConfig{}, dsStore, mr, resolver, wb)
	defer svc.Close()

	if _, err := svc.GetTracesOverview(context.Background(), "TST-1", CorootTraceQueryOptions{Source: "ebpf", From: "now-15m", To: "now"}); err != nil {
		t.Fatalf("GetTracesOverview 失败: %v", err)
	}
	if _, err := svc.GetTracesList(context.Background(), "TST-1", CorootTraceQueryOptions{Source: "ebpf", From: "now-15m", To: "now"}); err != nil {
		t.Fatalf("GetTracesList 失败: %v", err)
	}
	if _, err := svc.GetTraceDetail(context.Background(), "TST-1", "tr-ebpf-1", "now-15m", "now"); err != nil {
		t.Fatalf("GetTraceDetail 失败: %v", err)
	}
	if promCalls.Load() != 0 {
		t.Fatalf("Trace 概览/列表/详情必须与同步全量 BuildWorld PromQL 解耦, got promCalls=%d", promCalls.Load())
	}
}
