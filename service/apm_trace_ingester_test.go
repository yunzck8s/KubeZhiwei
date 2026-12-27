package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"errors"
	"github.com/yunzck8s/KubeZhiwei/config"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/gin-gonic/gin"
	"google.golang.org/protobuf/encoding/protowire"
)

func protoAppendKVString(dst []byte, fieldNum protowire.Number, k, v string) []byte {
	var av []byte
	av = protowire.AppendTag(av, 1, protowire.BytesType)
	av = protowire.AppendString(av, v)

	var kv []byte
	kv = protowire.AppendTag(kv, 1, protowire.BytesType)
	kv = protowire.AppendString(kv, k)
	kv = protowire.AppendTag(kv, 2, protowire.BytesType)
	kv = protowire.AppendBytes(kv, av)

	dst = protowire.AppendTag(dst, fieldNum, protowire.BytesType)
	dst = protowire.AppendBytes(dst, kv)
	return dst
}

func protoAppendKVInt(dst []byte, fieldNum protowire.Number, k string, v int64) []byte {
	var av []byte
	av = protowire.AppendTag(av, 3, protowire.VarintType)
	av = protowire.AppendVarint(av, uint64(v))

	var kv []byte
	kv = protowire.AppendTag(kv, 1, protowire.BytesType)
	kv = protowire.AppendString(kv, k)
	kv = protowire.AppendTag(kv, 2, protowire.BytesType)
	kv = protowire.AppendBytes(kv, av)

	dst = protowire.AppendTag(dst, fieldNum, protowire.BytesType)
	dst = protowire.AppendBytes(dst, kv)
	return dst
}

func protoAppendKVBoolAndDouble(dst []byte, fieldNum protowire.Number) []byte {
	var avBool []byte
	avBool = protowire.AppendTag(avBool, 2, protowire.VarintType)
	avBool = protowire.AppendVarint(avBool, 1)
	var kvBool []byte
	kvBool = protowire.AppendTag(kvBool, 1, protowire.BytesType)
	kvBool = protowire.AppendString(kvBool, "cache.hit")
	kvBool = protowire.AppendTag(kvBool, 2, protowire.BytesType)
	kvBool = protowire.AppendBytes(kvBool, avBool)
	dst = protowire.AppendTag(dst, fieldNum, protowire.BytesType)
	dst = protowire.AppendBytes(dst, kvBool)

	var avDbl []byte
	avDbl = protowire.AppendTag(avDbl, 4, protowire.Fixed64Type)
	avDbl = protowire.AppendFixed64(avDbl, math.Float64bits(0.95))
	var kvDbl []byte
	kvDbl = protowire.AppendTag(kvDbl, 1, protowire.BytesType)
	kvDbl = protowire.AppendString(kvDbl, "sample.ratio")
	kvDbl = protowire.AppendTag(kvDbl, 2, protowire.BytesType)
	kvDbl = protowire.AppendBytes(kvDbl, avDbl)
	dst = protowire.AppendTag(dst, fieldNum, protowire.BytesType)
	dst = protowire.AppendBytes(dst, kvDbl)
	return dst
}

// buildTestOtlpTraceProtobuf 构造真实 OTLP ExportTraceServiceRequest 二进制报文（含全零根 ParentSpanId、子 Span、Event、Link 与 Status）
func buildTestOtlpTraceProtobuf(serviceName string, startNano, durNano uint64, gzipCompress bool) []byte {
	traceID, _ := hex.DecodeString("110a46381af91594f851fa6a69c0d4e4")
	rootSpanID, _ := hex.DecodeString("7d3550ac5a226a55")
	childSpanID, _ := hex.DecodeString("c25ba2e1550b8fe5")
	linkedTraceID, _ := hex.DecodeString("3d731e66a5c06615e4454e9982bf7d81")
	linkedSpanID, _ := hex.DecodeString("6711b2f2453dfd2d")

	// Resource
	var res []byte
	res = protoAppendKVString(res, 1, "service.name", serviceName)
	res = protoAppendKVString(res, 1, "k8s.namespace.name", "default")
	res = protoAppendKVString(res, 1, "k8s.pod.name", serviceName+"-9c46f98f8-9ztn2")

	// InstrumentationScope
	var scope []byte
	scope = protowire.AppendTag(scope, 1, protowire.BytesType)
	scope = protowire.AppendString(scope, "io.opentelemetry.tomcat-10.0")
	scope = protowire.AppendTag(scope, 2, protowire.BytesType)
	scope = protowire.AppendString(scope, "2.28.1-alpha")

	// Span 1: Root SERVER span (parent_span_id 为 8 字节全 0，验证归一为空串 "")
	var spRoot []byte
	spRoot = protowire.AppendTag(spRoot, 1, protowire.BytesType)
	spRoot = protowire.AppendBytes(spRoot, traceID)
	spRoot = protowire.AppendTag(spRoot, 2, protowire.BytesType)
	spRoot = protowire.AppendBytes(spRoot, rootSpanID)
	spRoot = protowire.AppendTag(spRoot, 4, protowire.BytesType)
	spRoot = protowire.AppendBytes(spRoot, make([]byte, 8)) // 8 zero bytes -> ""
	spRoot = protowire.AppendTag(spRoot, 5, protowire.BytesType)
	spRoot = protowire.AppendString(spRoot, "POST /mainApi/app-system-pf/login")
	spRoot = protowire.AppendTag(spRoot, 6, protowire.VarintType)
	spRoot = protowire.AppendVarint(spRoot, 2) // SPAN_KIND_SERVER
	spRoot = protowire.AppendTag(spRoot, 7, protowire.Fixed64Type)
	spRoot = protowire.AppendFixed64(spRoot, startNano)
	spRoot = protowire.AppendTag(spRoot, 8, protowire.Fixed64Type)
	spRoot = protowire.AppendFixed64(spRoot, startNano+durNano)
	spRoot = protoAppendKVInt(spRoot, 9, "http.status_code", 500)
	spRoot = protoAppendKVBoolAndDouble(spRoot, 9)

	// Event (exception)
	var ev []byte
	ev = protowire.AppendTag(ev, 1, protowire.Fixed64Type)
	ev = protowire.AppendFixed64(ev, startNano+durNano/2)
	ev = protowire.AppendTag(ev, 2, protowire.BytesType)
	ev = protowire.AppendString(ev, "exception")
	ev = protoAppendKVString(ev, 3, "exception.message", "upstream timeout")
	spRoot = protowire.AppendTag(spRoot, 11, protowire.BytesType)
	spRoot = protowire.AppendBytes(spRoot, ev)

	// Link
	var lk []byte
	lk = protowire.AppendTag(lk, 1, protowire.BytesType)
	lk = protowire.AppendBytes(lk, linkedTraceID)
	lk = protowire.AppendTag(lk, 2, protowire.BytesType)
	lk = protowire.AppendBytes(lk, linkedSpanID)
	lk = protoAppendKVString(lk, 4, "link.reason", "async-dispatch")
	spRoot = protowire.AppendTag(spRoot, 13, protowire.BytesType)
	spRoot = protowire.AppendBytes(spRoot, lk)

	// Status = ERROR
	var st []byte
	st = protowire.AppendTag(st, 2, protowire.BytesType)
	st = protowire.AppendString(st, "Internal Server Error")
	st = protowire.AppendTag(st, 3, protowire.VarintType)
	st = protowire.AppendVarint(st, 2) // STATUS_CODE_ERROR
	spRoot = protowire.AppendTag(spRoot, 15, protowire.BytesType)
	spRoot = protowire.AppendBytes(spRoot, st)

	// Span 2: Child CLIENT span
	var spChild []byte
	spChild = protowire.AppendTag(spChild, 1, protowire.BytesType)
	spChild = protowire.AppendBytes(spChild, traceID)
	spChild = protowire.AppendTag(spChild, 2, protowire.BytesType)
	spChild = protowire.AppendBytes(spChild, childSpanID)
	spChild = protowire.AppendTag(spChild, 4, protowire.BytesType)
	spChild = protowire.AppendBytes(spChild, rootSpanID)
	spChild = protowire.AppendTag(spChild, 5, protowire.BytesType)
	spChild = protowire.AppendString(spChild, "SELECT app_user")
	spChild = protowire.AppendTag(spChild, 6, protowire.VarintType)
	spChild = protowire.AppendVarint(spChild, 3) // SPAN_KIND_CLIENT
	spChild = protowire.AppendTag(spChild, 7, protowire.Fixed64Type)
	spChild = protowire.AppendFixed64(spChild, startNano+1000)
	spChild = protowire.AppendTag(spChild, 8, protowire.Fixed64Type)
	spChild = protowire.AppendFixed64(spChild, startNano+501000)

	// ScopeSpans
	var ss []byte
	ss = protowire.AppendTag(ss, 1, protowire.BytesType)
	ss = protowire.AppendBytes(ss, scope)
	ss = protowire.AppendTag(ss, 2, protowire.BytesType)
	ss = protowire.AppendBytes(ss, spRoot)
	ss = protowire.AppendTag(ss, 2, protowire.BytesType)
	ss = protowire.AppendBytes(ss, spChild)

	// ResourceSpans (故意将 scope_spans 放在 resource 之前，验证 wire 乱序容错)
	var rs []byte
	rs = protowire.AppendTag(rs, 2, protowire.BytesType)
	rs = protowire.AppendBytes(rs, ss)
	rs = protowire.AppendTag(rs, 1, protowire.BytesType)
	rs = protowire.AppendBytes(rs, res)

	// ExportTraceServiceRequest
	var req []byte
	req = protowire.AppendTag(req, 1, protowire.BytesType)
	req = protowire.AppendBytes(req, rs)

	if !gzipCompress {
		return req
	}
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	_, _ = gw.Write(req)
	_ = gw.Close()
	return gz.Bytes()
}

func TestParseOtlpTracesPayload_ProtobufGzipAndJSON(t *testing.T) {
	baseNano := uint64(1731400000_123456789)
	durNano := uint64(25_000_000) // 25ms

	gzProto := buildTestOtlpTraceProtobuf("app-frame-gateway", baseNano, durNano, true)
	rows, err := ParseOtlpTracesPayload(gzProto, "application/x-protobuf", "")
	if err != nil {
		t.Fatalf("解析 Gzip OTLP Protobuf 失败: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("期望解析出 2 条 Span, got %d", len(rows))
	}

	root := rows[0]
	if root.ServiceName != "app-frame-gateway" || root.ResourceAttributes["k8s.namespace.name"] != "default" {
		t.Fatalf("ResourceAttributes 解析错误: svc=%q attrs=%v", root.ServiceName, root.ResourceAttributes)
	}
	if root.TraceID != "110a46381af91594f851fa6a69c0d4e4" || root.SpanID != "7d3550ac5a226a55" {
		t.Fatalf("TraceID/SpanID 解析错误: trace=%q span=%q", root.TraceID, root.SpanID)
	}
	if root.ParentSpanID != "" {
		t.Fatalf("全 0 的 8 字节 parent_span_id 必须归一为空字符串以保证 Root=1 判定正确, got %q", root.ParentSpanID)
	}
	if root.SpanKind != "SPAN_KIND_SERVER" || root.StatusCode != "STATUS_CODE_ERROR" || root.StatusMessage != "Internal Server Error" {
		t.Fatalf("SpanKind/Status 解析错误: kind=%q code=%q msg=%q", root.SpanKind, root.StatusCode, root.StatusMessage)
	}
	if root.DurationNs != durNano || root.Timestamp.UnixNano() != int64(baseNano) {
		t.Fatalf("时间戳或耗时错误: ts=%d dur=%d", root.Timestamp.UnixNano(), root.DurationNs)
	}
	if root.ScopeName != "io.opentelemetry.tomcat-10.0" || root.ScopeVersion != "2.28.1-alpha" {
		t.Fatalf("Scope 解析错误: %q %q", root.ScopeName, root.ScopeVersion)
	}
	if root.SpanAttributes["http.status_code"] != "500" || root.SpanAttributes["cache.hit"] != "true" || root.SpanAttributes["sample.ratio"] != "0.95" {
		t.Fatalf("SpanAttributes 解析错误: %v", root.SpanAttributes)
	}
	if len(root.EventsName) != 1 || root.EventsName[0] != "exception" || root.EventsAttributes[0]["exception.message"] != "upstream timeout" {
		t.Fatalf("Events 解析错误: names=%v attrs=%v", root.EventsName, root.EventsAttributes)
	}
	if len(root.LinksTraceID) != 1 || root.LinksTraceID[0] != "3d731e66a5c06615e4454e9982bf7d81" || root.LinksSpanID[0] != "6711b2f2453dfd2d" {
		t.Fatalf("Links 解析错误: trace=%v span=%v", root.LinksTraceID, root.LinksSpanID)
	}

	child := rows[1]
	if child.ParentSpanID != "7d3550ac5a226a55" || child.SpanKind != "SPAN_KIND_CLIENT" || child.StatusCode != "STATUS_CODE_UNSET" {
		t.Fatalf("子 Span 解析错误: parent=%q kind=%q status=%q", child.ParentSpanID, child.SpanKind, child.StatusCode)
	}

	// 验证 OTLP JSON 格式兼容（含字符串纳秒、全 0 parentSpanId、枚举数字与字符串混排）
	jsonPayload := []byte(`{
		"resourceSpans": [{
			"resource": {
				"attributes": [
					{"key": "service.name", "value": {"stringValue": "app-system-pf"}},
					{"key": "k8s.namespace.name", "value": {"stringValue": "default"}}
				]
			},
			"scopeSpans": [{
				"scope": {"name": "spring-webmvc", "version": "6.0"},
				"spans": [{
					"traceId": "AABBCCDDEEFF00112233445566778899",
					"spanId": "1122334455667788",
					"parentSpanId": "0000000000000000",
					"name": "GET /cache/param-value",
					"kind": "SPAN_KIND_SERVER",
					"startTimeUnixNano": "1731400000000000000",
					"endTimeUnixNano": "1731400000012000000",
					"attributes": [{"key": "http.response.status_code", "value": {"intValue": "200"}}],
					"status": {"code": 1}
				}]
			}]
		}]
	}`)
	jRows, err := ParseOtlpTracesPayload(jsonPayload, "application/json", "")
	if err != nil || len(jRows) != 1 {
		t.Fatalf("解析 OTLP JSON 失败: err=%v len=%d", err, len(jRows))
	}
	if jRows[0].TraceID != "aabbccddeeff00112233445566778899" || jRows[0].ParentSpanID != "" ||
		jRows[0].DurationNs != 12_000_000 || jRows[0].StatusCode != "STATUS_CODE_OK" {
		t.Fatalf("OTLP JSON 字段映射错误: %+v", jRows[0])
	}
}

func TestApmTraceIngester_BatchFlushRequeueAndOtlpHttpContract(t *testing.T) {
	failNextSend := true
	mockConn := &mockApmCHConn{
		queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
			return &fakeCHRows{items: [][]any{
				{"otel_traces"},
				{"otel_traces_distributed"},
			}}, nil
		},
		queryRowFn: func(ctx context.Context, query string, args ...any) driver.Row {
			if strings.Contains(query, "name = 'Duration'") {
				return fakeCHRow{scanFn: func(dest ...any) error {
					*(dest[0].(*string)) = "UInt64"
					return nil
				}}
			}
			return fakeCHRow{}
		},
	}

	var openCalls int
	resolver := NewApmClickHouseResolver(&config.ApmConfig{
		ClickHouseAddr:     "127.0.0.1:9000",
		ClickHouseDatabase: "coroot_8e40m1yv",
	}, nil, nil, nil)
	resolver.SetOpenConnForTest(func(opt *clickhouse.Options) (ApmClickHouseConn, error) {
		openCalls++
		if failNextSend && openCalls == 1 {
			return nil, errors.New("simulated transient CH dial timeout")
		}
		return mockConn, nil
	})

	ingester := NewApmTraceIngester(resolver, &config.ApmConfig{})
	defer ingester.Close()

	payload := buildTestOtlpTraceProtobuf("app-ord-core", uint64(time.Now().UnixNano()), 5_000_000, true)
	n, err := ingester.Ingest(context.Background(), "TST-1", "application/x-protobuf", "", payload)
	if err != nil || n != 2 {
		t.Fatalf("Ingest 失败: n=%d err=%v", n, err)
	}

	// 第一次刷盘模拟 ClickHouse 瞬断，验证 Span 未丢失并保留在缓冲队列中
	if fErr := ingester.FlushCluster(context.Background(), "TST-1"); fErr == nil {
		t.Fatal("模拟 ClickHouse 拨号失败时 FlushCluster 应返回错误")
	}
	failNextSend = false

	// 第二次刷盘恢复成功，验证写入 `coroot_8e40m1yv`.`otel_traces_distributed` 且 Duration 为 uint64
	if fErr := ingester.FlushCluster(context.Background(), "TST-1"); fErr != nil {
		t.Fatalf("ClickHouse 恢复后重刷失败: %v", fErr)
	}
	var traceBatch *fakeCHBatch
	for sqlKey, b := range mockConn.batches {
		if strings.Contains(sqlKey, "`coroot_8e40m1yv`.`otel_traces_distributed`") {
			traceBatch = b
		}
	}
	if traceBatch == nil || !traceBatch.sent || len(traceBatch.appended) != 2 {
		t.Fatalf("期望 2 条重入队 Span 成功写入 otel_traces_distributed, got batch=%+v", traceBatch)
	}
	if _, isUInt64 := traceBatch.appended[0][12].(uint64); !isUInt64 {
		t.Fatalf("UInt64 表模式下 Duration 列应以 uint64 写入, got %T", traceBatch.appended[0][12])
	}

	// 验证 HTTP 协议响应契约：Protobuf 请求必须返回 200 + application/x-protobuf + 0 字节空响应体（绝不能返回 JSON）
	gin.SetMode(gin.TestMode)
	prevSvc := ApmSvc
	prevAdmin := config.AdminToken
	config.AdminToken = "test-admin-token"
	ApmSvc = &ApmService{
		baseCfg:       &config.ApmConfig{CollectorToken: "trace-tok-123"},
		chResolver:    resolver,
		traceIngester: ingester,
	}
	defer func() {
		ApmSvc = prevSvc
		config.AdminToken = prevAdmin
	}()

	r := gin.New()
	r.POST("/v1/traces", GinTraceIngestHandler())
	r.POST("/api/v1/traces", GinAuthenticatedTraceIngestHandler())

	// 无有效令牌时受 collector_token 拦截返回 401
	wUnauth := httptest.NewRecorder()
	reqUnauth := httptest.NewRequest(http.MethodPost, "/v1/traces", bytes.NewReader(payload))
	reqUnauth.Header.Set("Content-Type", "application/x-protobuf")
	r.ServeHTTP(wUnauth, reqUnauth)
	if wUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("配置了 collector_token 时未带令牌应返回 401, got %d", wUnauth.Code)
	}

	// 携带合法 Bearer collector_token 上报 Protobuf，响应体必须为 0 字节二进制以通过 OTel SDK proto.Unmarshal
	wProto := httptest.NewRecorder()
	reqProto := httptest.NewRequest(http.MethodPost, "/api/v1/traces", bytes.NewReader(payload))
	reqProto.Header.Set("Content-Type", "application/x-protobuf")
	reqProto.Header.Set("Authorization", "Bearer trace-tok-123")
	reqProto.Header.Set("X-Kubea-Cluster", "TST-1")
	r.ServeHTTP(wProto, reqProto)
	if wProto.Code != http.StatusOK {
		t.Fatalf("合法令牌上报 /api/v1/traces 应返回 200, got %d body=%s", wProto.Code, wProto.Body.String())
	}
	if !strings.HasPrefix(wProto.Header().Get("Content-Type"), "application/x-protobuf") {
		t.Fatalf("OTLP Protobuf 响应 Content-Type 错误: %q", wProto.Header().Get("Content-Type"))
	}
	if wProto.Body.Len() != 0 {
		t.Fatalf("OTLP Protobuf 响应体必须为空 ExportTraceServiceResponse 二进制 (0 bytes)，避免 Java/Go SDK proto.Unmarshal 报错, got %d bytes: %q", wProto.Body.Len(), wProto.Body.String())
	}
}
