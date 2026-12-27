package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/yunzck8s/KubeZhiwei/config"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestUnifiedHelpers_ExtractFieldsTraceAndStatus(t *testing.T) {
	// 1. 嵌套 JSON 扁平化至 3 层 + builtin 过滤 + 64 键上限 + 512 字节 UTF-8 截断
	longVal := strings.Repeat("中", 200) // 600 bytes
	labels := map[string]string{
		"_msg":                     "ignored",
		"_time":                    "ignored",
		"_stream":                  "ignored",
		"kubernetes.pod_namespace": "prod",
		"custom_lbl":               "v1",
	}
	for i := 0; i < 70; i++ {
		labels[fmt.Sprintf("kubernetes.node_labels.k%02d", i)] = "nv"
	}
	msg := fmt.Sprintf(`{"level":"ERROR","traceId":"4bf92f3577b34da6a3ce929d0e0e4736","http":{"status":502,"meta":{"region":"cn","extra":{"deep":1}}},"long_txt":%q}`, longVal)
	fields, traceID := ExtractStructuredFields(labels, msg)
	if len(fields) != maxUnifiedFields {
		t.Fatalf("len(fields) = %d, want %d", len(fields), maxUnifiedFields)
	}
	if fields["http.status"] != "502" || fields["http.meta.region"] != "cn" || !strings.Contains(fields["http.meta.extra"], `"deep":1`) {
		t.Fatalf("unexpected flattened JSON fields: %+v", fields)
	}
	if fields["custom_lbl"] != "v1" {
		t.Fatalf("custom label dropped before node_labels: %+v", fields)
	}
	if _, exists := fields["_msg"]; exists || fields["kubernetes.pod_namespace"] != "" {
		t.Fatalf("builtin keys leaked into fields")
	}
	if len(fields["long_txt"]) > maxUnifiedFieldValBytes {
		t.Fatalf("value exceeded 512 bytes: %d", len(fields["long_txt"]))
	}
	if traceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("traceID = %q", traceID)
	}
	if got := ExtractTraceID(nil, "req failed trace_id=abcdef1234567890 status=500"); got != "abcdef1234567890" {
		t.Fatalf("ExtractTraceID from message = %q", got)
	}
	if got := ExtractTraceID(map[string]string{"trace_id": "null"}, ""); got != "" {
		t.Fatalf("invalid trace_id 'null' extracted: %q", got)
	}

	// 2. InferLogStatus 优先级验证
	cases := []struct {
		msg, stream string
		fields      map[string]string
		want        string
	}{
		{`{"level":"error","msg":"ok"}`, "stdout", nil, LogStatusError},
		{`{"severity":"WARNING"}`, "stdout", map[string]string{"severity": "WARNING"}, LogStatusWarn},
		{`2026-11-20 WARN retry after error`, "stdout", nil, LogStatusWarn},
		{`java.lang.OutOfMemoryError: Java heap space`, "stdout", nil, LogStatusError},
		{`2026-11-20 DEBUG sql params`, "stderr", nil, LogStatusDebug},
		{`2026-11-20 INFO server listening`, "stderr", nil, LogStatusInfo},
		{`GET /healthz 200`, "stdout", nil, LogStatusOK},
		{`unstructured stderr line`, "stderr", nil, LogStatusWarn},
		{`plain stdout line`, "stdout", nil, LogStatusInfo},
	}
	for _, tc := range cases {
		if got := InferLogStatus(tc.msg, tc.stream, tc.fields); got != tc.want {
			t.Errorf("InferLogStatus(%q, %q) = %q, want %q", tc.msg, tc.stream, got, tc.want)
		}
	}
}

func TestLogQueryService_ResolverAndResolveBackend(t *testing.T) {
	var nilSvc *LogQueryService
	if nilSvc.Resolver() != nil {
		t.Fatal("nil LogQueryService.Resolver() should return nil")
	}
	if _, err := nilSvc.ResolveBackend(context.Background(), "c1"); err == nil {
		t.Fatal("nil LogQueryService.ResolveBackend() should fail")
	}
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	client := fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))
	r := logTestResolver(&config.LogOOMAutoDumpConfig{}, client)
	svc := &LogQueryService{resolver: r}
	if svc.Resolver() != r {
		t.Fatal("Resolver() mismatch")
	}
	b, err := svc.ResolveBackend(context.Background(), "")
	if err != nil || b.Type() != BackendVLogCluster {
		t.Fatalf("ResolveBackend() = %v, err=%v", b, err)
	}
}

func TestLogUnifiedService_GetMeta(t *testing.T) {
	savedK8s, savedAgent := K8s, Agent
	t.Cleanup(func() { K8s, Agent = savedK8s, savedAgent })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"c1": {}}, defaultCluster: "c1"}

	// 1. VLog primary + ProviderStore non-shell creds -> AINLQAvailable true
	store, err := NewAgentProviderStore(filepath.Join(t.TempDir(), "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Create(AgentProvider{
		Name: "DeepSeek", Template: AgentTemplateDeepseek, BaseURL: "https://api.deepseek.com/anthropic",
		AuthStyle: AgentAuthAPIKey, APIKey: "sk-test-key", Models: []AgentModel{{ID: "deepseek-chat", Label: "DS", ContextWindow: 65536}},
	})
	if err != nil {
		t.Fatal(err)
	}
	Agent = &AgentService{Providers: store}

	vlogFake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"values":[]}`)
	}))
	defer vlogFake.Close()
	mwVLog, _ := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: vlogFake.URL, Timeout: 5})

	rVLog := logTestResolver(&config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogFake.URL, Timeout: 5}},
	}, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471)))
	metaVLog, err := NewLogUnifiedService(rVLog, mwVLog).GetMeta(context.Background(), "")
	if err != nil {
		t.Fatalf("GetMeta(vlog) error = %v", err)
	}
	if metaVLog.PrimaryBackend != string(BackendVLogCluster) || !metaVLog.MiddlewareVLogAvailable ||
		!metaVLog.Capabilities.ExactFacets || !metaVLog.Capabilities.DynamicFieldAnalytics || !metaVLog.Capabilities.AINLQAvailable {
		t.Fatalf("unexpected VLog meta: %+v", metaVLog)
	}

	// 2. Loki primary + reachable vs unreachable MW VLog
	Agent = nil
	rLoki := logTestResolver(&config.LogOOMAutoDumpConfig{}, fake.NewSimpleClientset(logTestService("prometheus", "loki", 3100)))
	svcLoki := NewLogUnifiedService(rLoki, mwVLog)
	metaLoki, err := svcLoki.GetMeta(context.Background(), "c1")
	if err != nil {
		t.Fatalf("GetMeta(loki) error = %v", err)
	}
	if metaLoki.PrimaryBackend != string(BackendLokiStandalone) || !metaLoki.MiddlewareVLogAvailable ||
		metaLoki.Capabilities.ExactFacets || metaLoki.Capabilities.DynamicFieldAnalytics || metaLoki.Capabilities.AINLQAvailable {
		t.Fatalf("unexpected Loki meta: %+v", metaLoki)
	}

	// Unreachable MW VLog
	downVLog, _ := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: "http://127.0.0.1:1", Timeout: 1})
	metaDown, err := NewLogUnifiedService(rLoki, downVLog).GetMeta(context.Background(), "c1")
	if err != nil || metaDown.MiddlewareVLogAvailable {
		t.Fatalf("expected unreachable MW VLog false, got meta=%+v err=%v", metaDown, err)
	}
}

func TestLogUnifiedService_VLogQueryPagination(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	k8sClient := fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}
	t1 := time.Date(2026, 11, 20, 8, 10, 0, 0, time.UTC)
	tSame := time.Date(2026, 11, 20, 8, 9, 0, 0, time.UTC) // 同纳秒 3 条测试 tie-breaker
	allRows := []string{
		fmt.Sprintf(`{"_time":%q,"_msg":"{\"level\":\"error\",\"http.status\":502,\"trace_id\":\"t12345678\"}","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"order-0","kubernetes.container_name":"app","kubernetes.pod_node_name":"worker1","kubernetes.pod_labels.app":"order","stream":"stdout"}`, t1.Format(time.RFC3339Nano)),
		fmt.Sprintf(`{"_time":%q,"_msg":"order slow cmd 1","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"order-1","kubernetes.container_name":"app","stream":"stdout"}`, tSame.Format(time.RFC3339Nano)),
		fmt.Sprintf(`{"_time":%q,"_msg":"order slow cmd 2","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"order-1","kubernetes.container_name":"app","stream":"stdout"}`, tSame.Format(time.RFC3339Nano)),
		fmt.Sprintf(`{"_time":%q,"_msg":"order slow cmd 3","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"order-1","kubernetes.container_name":"app","stream":"stdout"}`, tSame.Format(time.RFC3339Nano)),
	}

	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Join(allRows, "\n"))
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, k8sClient), nil)

	// 第 1 页 limit=2：包含 t1 与第一条 tSame，因此 nextCursor 带 |1 游标防漏同纳秒条目
	p1, err := svc.Query(context.Background(), "prod", UnifiedQueryRequest{Start: tSame.Add(-time.Minute), End: t1.Add(time.Minute), Limit: 2})
	if err != nil {
		t.Fatalf("Query p1 error = %v", err)
	}
	if p1.Total != 2 || !p1.HasMore || !strings.Contains(p1.NextCursor, "|1") {
		t.Fatalf("unexpected p1 pagination: total=%d hasMore=%v cursor=%q", p1.Total, p1.HasMore, p1.NextCursor)
	}
	if p1.Entries[0].Source != LogSourceKubernetes || p1.Entries[0].Target != "prod/order-0/app" || p1.Entries[0].Status != LogStatusError {
		t.Fatalf("unexpected K8s entry: %+v", p1.Entries[0])
	}
	if p1.Entries[1].Source != LogSourceKubernetes || p1.Entries[1].Message != "order slow cmd 1" {
		t.Fatalf("unexpected second entry: %+v", p1.Entries[1])
	}

	// 第 2 页续拉：应精准返回剩下的 2 条 tSame
	p2, err := svc.Query(context.Background(), "prod", UnifiedQueryRequest{Start: tSame.Add(-time.Minute), End: t1.Add(time.Minute), Limit: 2, Cursor: p1.NextCursor})
	if err != nil {
		t.Fatalf("Query p2 error = %v", err)
	}
	if p2.Total != 2 || p2.HasMore || p2.Entries[0].Message != "order slow cmd 2" || p2.Entries[1].Message != "order slow cmd 3" {
		t.Fatalf("unexpected p2 entries: total=%d hasMore=%v msgs=[%s,%s]", p2.Total, p2.HasMore, p2.Entries[0].Message, p2.Entries[1].Message)
	}
}

func TestLogUnifiedService_LokiQueryAndUnknownSource(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"legacy": {}}, defaultCluster: "legacy"}

	now := time.Now().UTC().Truncate(time.Second)
	var lokiCalls atomic.Int32
	lokiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lokiCalls.Add(1)
		resp := fmt.Sprintf(`{"status":"success","data":{"resultType":"streams","result":[{"stream":{"namespace":"prod","pod":"api-0","container":"api","app":"api","node_name":"n1"},"values":[["%d","ERROR boom from loki"]]}]}}`, now.Add(-2*time.Second).UnixNano())
		_, _ = io.WriteString(w, resp)
	}))
	defer lokiSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{LokiStandalone: config.LogBackendEndpointConfig{Endpoint: lokiSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("prometheus", "loki", 3100))), nil)

	res, err := svc.Query(context.Background(), "", UnifiedQueryRequest{Start: now.Add(-time.Minute), End: now.Add(time.Minute)})
	if err != nil {
		t.Fatalf("Query(loki) error = %v", err)
	}
	if res.Total != 1 || res.Entries[0].Source != LogSourceKubernetes || len(res.SourcesQueried) != 1 || res.SourcesQueried[0] != LogSourceKubernetes {
		t.Fatalf("unexpected Loki result: %+v", res)
	}

	before := lokiCalls.Load()
	empty, err := svc.Query(context.Background(), "", UnifiedQueryRequest{Query: "source:middleware", Start: now.Add(-time.Minute), End: now.Add(time.Minute)})
	if err != nil || empty.Total != 0 || empty.Entries == nil || lokiCalls.Load() != before {
		t.Fatalf("non-Kubernetes source should return nothing without querying Loki: resp=%+v err=%v", empty, err)
	}
}

func TestLogUnifiedService_HistogramFacetsOutliersAndFields(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	end := time.Now().UTC().Truncate(time.Minute)
	start := end.Add(-15 * time.Minute)
	b1 := start.Add(5 * time.Minute).Unix()
	b2 := start.Add(10 * time.Minute).Unix()

	var statsQueries atomic.Int32
	var fieldValuesCalls atomic.Int32
	reStatsByField := regexp.MustCompile(`stats by \(([^)]+)\)`)
	extractByField := func(q string) string {
		m := reStatsByField.FindStringSubmatch(q)
		if len(m) < 2 {
			return ""
		}
		return strings.Trim(strings.TrimSpace(m[1]), `"`)
	}
	vecResult := func(field string, hits []FieldValueHit) []any {
		out := make([]any, 0, len(hits))
		for _, h := range hits {
			out = append(out, map[string]any{
				"metric": map[string]string{field: h.Value},
				"value":  []any{end.Unix(), fmt.Sprintf("%d", h.Hits)},
			})
		}
		return out
	}
	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		switch r.URL.Path {
		case "/select/logsql/stats_query_range":
			statsQueries.Add(1)
			if !strings.Contains(q, "| stats") {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			var val1, val2 string
			switch {
			case strings.Contains(q, "OutOfMemoryError"):
				val1, val2 = "2", "8"
			case strings.Contains(q, "WARN"):
				val1, val2 = "1", "2"
			default:
				val1, val2 = "10", "20"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "matrix",
					"result":     []any{map[string]any{"metric": map[string]string{}, "values": [][]any{{b1, val1}, {b2, val2}}}},
				},
			})
		case "/select/logsql/stats_query":
			if !strings.Contains(q, "| stats") {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			if field := extractByField(q); field != "" {
				isErrFilter := strings.Contains(q, "OutOfMemoryError")
				var items []FieldValueHit
				switch field {
				case "kubernetes.pod_name":
					if isErrFilter {
						items = []FieldValueHit{{Value: "order-service-7b8d", Hits: 8}, {Value: "api-0", Hits: 2}}
					} else {
						items = []FieldValueHit{{Value: "order-service-7b8d", Hits: 60}, {Value: "api-0", Hits: 20}}
					}
				case "kubernetes.pod_namespace":
					if isErrFilter {
						items = []FieldValueHit{{Value: "prod", Hits: 4}, {Value: "staging", Hits: 3}, {Value: "dev", Hits: 3}}
					} else {
						items = []FieldValueHit{{Value: "prod", Hits: 80}}
					}
				case "kubernetes.pod_labels.app":
					if isErrFilter {
						items = []FieldValueHit{{Value: "order-service", Hits: 4}, {Value: "payment", Hits: 3}, {Value: "auth", Hits: 3}}
					} else {
						items = []FieldValueHit{{Value: "order-service", Hits: 80}}
					}
				case "kubernetes.pod_node_name":
					if isErrFilter {
						items = []FieldValueHit{{Value: "node-1", Hits: 4}, {Value: "node-2", Hits: 3}, {Value: "node-3", Hits: 3}}
					} else {
						items = []FieldValueHit{{Value: "node-1", Hits: 80}}
					}
				case "http.status":
					items = []FieldValueHit{{Value: "500", Hits: 30}, {Value: "200", Hits: 20}}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "success",
					"data": map[string]any{
						"resultType": "vector",
						"result":     vecResult(field, items),
					},
				})
				return
			}
			cnt := "100"
			switch {
			case strings.Contains(q, "OutOfMemoryError") && !strings.Contains(q, "WARN") && !strings.Contains(q, "DEBUG"):
				cnt = "10"
			case strings.Contains(q, "WARN"):
				cnt = "15"
			case strings.Contains(q, "DEBUG"):
				cnt = "5"
			case strings.Contains(q, "healthcheck"):
				cnt = "10"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "vector",
					"result":     []any{map[string]any{"metric": map[string]string{}, "value": []any{end.Unix(), cnt}}},
				},
			})
		case "/select/logsql/field_names":
			_, _ = io.WriteString(w, `{"values":[{"value":"kubernetes.pod_namespace","hits":80},{"value":"http.status","hits":50}]}`)
		case "/select/logsql/field_values":
			fieldValuesCalls.Add(1)
			http.Error(w, "field_values must not be called", http.StatusGone)
		}
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))), nil)

	// 1. Histogram
	hist, err := svc.Histogram(context.Background(), "prod", "", start, end, 45)
	if err != nil {
		t.Fatalf("Histogram() error = %v", err)
	}
	if hist.Total != 30 || hist.Accuracy != "exact" || len(hist.Buckets) == 0 || statsQueries.Load() != 3 {
		t.Fatalf("unexpected histogram: total=%d buckets=%d queries=%d", hist.Total, len(hist.Buckets), statsQueries.Load())
	}

	// 2. Facets + Outliers (8/10 = 80% ERROR from Pod order-service-7b8d)
	facets, err := svc.Facets(context.Background(), "prod", "", start, end, 10)
	if err != nil {
		t.Fatalf("Facets() error = %v", err)
	}
	if facets.Accuracy != "exact" || facets.Total != 100 || len(facets.Outliers) == 0 {
		t.Fatalf("unexpected facets: acc=%s total=%d outliers=%+v", facets.Accuracy, facets.Total, facets.Outliers)
	}
	if !strings.Contains(facets.Outliers[0].Message, "order-service-7b8d") {
		t.Fatalf("expected order-service-7b8d outlier insight, got: %+v", facets.Outliers)
	}

	// 3. Fields
	fResp, err := svc.Fields(context.Background(), "prod", "@http.status", "", start, end, 10)
	if err != nil {
		t.Fatalf("Fields() error = %v", err)
	}
	if len(fResp.Values) != 2 || fResp.Values[0].Value != "500" {
		t.Fatalf("unexpected field values: %+v", fResp.Values)
	}
	if fieldValuesCalls.Load() != 0 {
		t.Fatalf("expected 0 /select/logsql/field_values calls, got %d", fieldValuesCalls.Load())
	}
}

func TestLogUnifiedService_LokiSampledFacetsAndTailStream(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"loki": {}}, defaultCluster: "loki"}

	now := time.Now().UTC()
	var lines [][]string
	for i := 0; i < 6; i++ {
		pod := "payment-0"
		if i == 5 {
			pod = "cart-0"
		}
		lines = append(lines, []string{fmt.Sprintf("%d", now.Add(-time.Duration(i)*time.Second).UnixNano()), fmt.Sprintf(`{"level":"error","env":"prod","msg":"fail %d"}`, i)})
		_ = pod
	}
	lokiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loki/api/v1/query_range":
			if strings.Contains(r.URL.Query().Get("query"), "count_over_time") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "success",
					"data": map[string]any{
						"resultType": "matrix",
						"result":     []any{map[string]any{"metric": map[string]string{}, "values": [][]any{{now.Unix(), "6"}}}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "streams",
					"result": []any{
						map[string]any{"stream": map[string]string{"namespace": "prod", "pod": "payment-0", "app": "payment-api"}, "values": lines[:2]},
						map[string]any{"stream": map[string]string{"namespace": "staging", "pod": "payment-0", "app": "payment-worker"}, "values": lines[2:4]},
						map[string]any{"stream": map[string]string{"namespace": "canary", "pod": "payment-0", "app": "payment-grpc"}, "values": lines[4:5]},
						map[string]any{"stream": map[string]string{"namespace": "dev", "pod": "cart-0", "app": "cart"}, "values": lines[5:]},
					},
				},
			})
		case "/loki/api/v1/label/namespace/values":
			_, _ = io.WriteString(w, `{"status":"success","data":["prod","staging"]}`)
		}
	}))
	defer lokiSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{LokiCluster: config.LogBackendEndpointConfig{Endpoint: lokiSrv.URL, TenantID: "t1", Timeout: 5}},
	}
	lokiClient, _ := NewLokiClient(&config.LokiConfig{Endpoint: lokiSrv.URL, Mode: "microservices", TenantID: "t1", Timeout: 5})
	if h, v := lokiClient.TenantHeader(); h != "X-Scope-OrgID" || v != "t1" || lokiClient.Endpoint() != lokiSrv.URL {
		t.Fatalf("unexpected LokiClient metadata: %s %s %s", h, v, lokiClient.Endpoint())
	}

	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("prometheus", "loki-distributed-gateway", 80))), nil)
	facets, err := svc.Facets(context.Background(), "", "", now.Add(-10*time.Minute), now, 10)
	if err != nil {
		t.Fatalf("Loki Facets() error = %v", err)
	}
	if facets.Accuracy != "sampled" || facets.SampleSize != 6 || len(facets.Outliers) == 0 || facets.Outliers[0].Value != "payment-0" {
		t.Fatalf("unexpected Loki sampled facets: %+v", facets)
	}

	hist, err := svc.Histogram(context.Background(), "", "", now.Add(-10*time.Minute), now, 30)
	if err != nil || hist.Total == 0 {
		t.Fatalf("Loki Histogram() = %+v, err=%v", hist, err)
	}

	fields, err := svc.Fields(context.Background(), "", "namespace", "", now.Add(-10*time.Minute), now, 10)
	if err != nil || len(fields.Values) < 2 {
		t.Fatalf("Loki Fields() = %+v, err=%v", fields, err)
	}

	// OpenTailStream test
	tailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/select/logsql/tail" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, fmt.Sprintf(`{"_time":%q,"_msg":"tail line","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"p1"}`+"\n", now.Format(time.RFC3339Nano)))
	}))
	defer tailSrv.Close()
	vc, _ := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: tailSrv.URL, Timeout: 5})
	rc, err := vc.OpenTailStream(context.Background(), "*")
	if err != nil {
		t.Fatalf("OpenTailStream() error = %v", err)
	}
	defer rc.Close()
	entries, err := ParseVLogUnifiedLines(rc)
	if err != nil || len(entries) != 1 || entries[0].Message != "tail line" {
		t.Fatalf("ParseVLogUnifiedLines(tail) = %+v, err=%v", entries, err)
	}
}

func TestLogUnifiedService_LokiFields(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"loki": {}}, defaultCluster: "loki"}

	now := time.Now().UTC()
	var lokiCalls atomic.Int32
	lokiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lokiCalls.Add(1)
		switch r.URL.Path {
		case "/loki/api/v1/query_range":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "streams",
					"result": []any{
						map[string]any{
							"stream": map[string]string{"namespace": "prod", "pod": "api-0", "app": "order"},
							"values": [][]string{{fmt.Sprintf("%d", now.UnixNano()), `{"level":"info","k8s_tag":"blue","msg":"ok"}`}},
						},
					},
				},
			})
		case "/loki/api/v1/label/app/values":
			_, _ = io.WriteString(w, `{"status":"success","data":["order"]}`)
		default:
			_, _ = io.WriteString(w, `{"status":"success","data":[]}`)
		}
	}))
	defer lokiSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{LokiCluster: config.LogBackendEndpointConfig{Endpoint: lokiSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("prometheus", "loki-distributed-gateway", 80))), nil)

	// 1. source:middleware matches no source -> default catalog & empty values without calling Loki
	noMWResp, err := svc.Fields(context.Background(), "", "@mw_latency", "source:middleware", now.Add(-10*time.Minute), now, 10)
	if err != nil || lokiCalls.Load() != 0 || len(noMWResp.Values) != 0 || noMWResp.Fields == nil {
		t.Fatalf("unexpected source:middleware response: resp=%+v err=%v lokiCalls=%d", noMWResp, err, lokiCalls.Load())
	}

	// 2. Loki dynamic fields and label values
	resp, err := svc.Fields(context.Background(), "", "service", "", now.Add(-10*time.Minute), now, 10)
	if err != nil {
		t.Fatalf("Fields(service) error = %v", err)
	}
	var hasK8sTag, hasOrder bool
	for _, f := range resp.Fields {
		if f.Name == "@k8s_tag" {
			hasK8sTag = true
		}
	}
	for _, v := range resp.Values {
		if v.Value == "order" {
			hasOrder = true
		}
	}
	if !hasK8sTag || !hasOrder {
		t.Fatalf("unexpected Loki Fields: fields=%+v values=%+v", resp.Fields, resp.Values)
	}
}

func TestLogUnifiedService_PatternsUTF8FilterAndSavedViewsSizeCap(t *testing.T) {
	// >maxKeywordTermLen (512 runes) forces buildPatternFilterExpr fallback to truncateUTF8Bytes(..., 64)
	// with byte 64 landing mid-rune ("aa" + 20*3 + 2 bytes of 21st '中').
	longChineseToken := "aa" + strings.Repeat("中", 520)
	patterns := ClusterLogPatterns([]*UnifiedLogEntry{
		{Timestamp: time.Now().UTC(), Status: LogStatusError, Message: longChineseToken},
	}, 10)
	if len(patterns) != 1 {
		t.Fatalf("expected 1 pattern, got %d", len(patterns))
	}
	expr := patterns[0].FilterExpr
	if expr == "/.*/" || !utf8.ValidString(expr) {
		t.Fatalf("pattern FilterExpr must be valid truncated UTF-8 regex (not /.*/), got: %q", expr)
	}
	if _, err := ParseUnifiedLogDSL(expr, nil, nil); err != nil {
		t.Fatalf("pattern FilterExpr %q failed ParseUnifiedLogDSL: %v", expr, err)
	}
	inner := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(expr, "/"), "/"), `\/`, "/")
	if _, err := regexp.Compile(inner); err != nil {
		t.Fatalf("pattern regex compile failed: %v", err)
	}

	// Saved views 512 KiB ConfigMap write cap
	cols := make([]string, 20)
	for i := range cols {
		cols[i] = fmt.Sprintf("col_%02d_%s", i, strings.Repeat("x", 115))
	}
	seedViews := make([]LogSavedView, 0, 96)
	for i := 0; i < 96; i++ {
		seedViews = append(seedViews, LogSavedView{
			ID:          fmt.Sprintf("v-%03d", i),
			Name:        fmt.Sprintf("视图-%03d", i),
			Description: strings.Repeat("描", 250),
			Query:       strings.Repeat("q", 2048),
			TimeRange:   "15m",
			ViewMode:    "list",
			Columns:     cols,
		})
	}
	seedRaw, err := json.Marshal(logSavedViewsPayload{Views: seedViews})
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: runtimeStateConfigMapName, Namespace: resolveRuntimeStateNamespace()},
		Data:       map[string]string{RuntimeStateKeyLogSavedViews: string(seedRaw)},
	})
	mgr := NewLogSavedViewsManager(filepath.Join(t.TempDir(), "views.json"))
	mgr.SetRuntimeClient(client)
	if _, _, err := mgr.Create(LogSavedView{
		ID:          "v-overflow",
		Name:        "超限视图",
		Description: strings.Repeat("描", 250),
		Query:       strings.Repeat("z", 2048),
		Columns:     cols,
	}); !errors.Is(err, ErrLogViewValidation) {
		t.Fatalf("expected ErrLogViewValidation when > 512 KiB, got %v", err)
	}
}

func TestLogUnifiedService_VLogFacetsConcurrencyAndPruning(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	end := time.Now().UTC().Truncate(time.Minute)
	start := end.Add(-15 * time.Minute)

	var inFlight, maxInFlight atomic.Int32
	var statsCount, outlierFieldCount, podFieldCount, mwFieldCount, dimQueryCount, fieldValuesCalls atomic.Int32
	reStatsByField := regexp.MustCompile(`stats by \(([^)]+)\)`)
	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)
		time.Sleep(10 * time.Millisecond)

		_ = r.ParseForm()
		q := r.Form.Get("query")
		switch r.URL.Path {
		case "/select/logsql/stats_query":
			if m := reStatsByField.FindStringSubmatch(q); len(m) == 2 {
				dimQueryCount.Add(1)
				field := strings.Trim(strings.TrimSpace(m[1]), `"`)
				if field == "app" || field == "host" {
					mwFieldCount.Add(1)
				}
				if field == "kubernetes.pod_name" {
					podFieldCount.Add(1)
				}
				if strings.Contains(q, "limit 5") && strings.Contains(q, "OutOfMemoryError") {
					outlierFieldCount.Add(1)
				}
				var result []any
				if field == "kubernetes.pod_name" {
					result = []any{
						map[string]any{"metric": map[string]string{field: "api-0"}, "value": []any{end.Unix(), "8"}},
						map[string]any{"metric": map[string]string{field: "web-0"}, "value": []any{end.Unix(), "2"}},
					}
				} else {
					result = []any{
						map[string]any{"metric": map[string]string{field: "prod"}, "value": []any{end.Unix(), "10"}},
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "success",
					"data":   map[string]any{"resultType": "vector", "result": result},
				})
				return
			}
			statsCount.Add(1)
			cnt := "100"
			switch {
			case strings.Contains(q, "OutOfMemoryError") && !strings.Contains(q, "WARN") && !strings.Contains(q, "DEBUG"):
				cnt = "10"
			case strings.Contains(q, "WARN"):
				cnt = "15"
			case strings.Contains(q, "DEBUG"):
				cnt = "5"
			case strings.Contains(q, "healthcheck"):
				cnt = "1"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "vector",
					"result":     []any{map[string]any{"metric": map[string]string{}, "value": []any{end.Unix(), cnt}}},
				},
			})
		case "/select/logsql/field_names":
			_, _ = io.WriteString(w, `{"values":[{"value":"kubernetes.pod_namespace","hits":100},{"value":"trace_id","hits":10}]}`)
		case "/select/logsql/field_values":
			fieldValuesCalls.Add(1)
			http.Error(w, "field_values must not be called", http.StatusGone)
		}
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))), nil)

	// 1. 全量空查询：验证并发峰值为 <= 4、不查询非 K8s 字段
	if _, err := svc.Facets(context.Background(), "prod", "", start, end, 10); err != nil {
		t.Fatalf("Facets(empty) error = %v", err)
	}
	if peak := maxInFlight.Load(); peak > vlogFacetMaxConcurrency {
		t.Fatalf("Facets maxInFlight = %d, want <= %d", peak, vlogFacetMaxConcurrency)
	}
	if mwFieldCount.Load() != 0 {
		t.Fatalf("expected no app/host dim queries, got %d", mwFieldCount.Load())
	}
	if outlierFieldCount.Load() != 3 {
		t.Fatalf("Outliers should query 3 limit=5 K8s dims (pod/host/namespace) when mw=0, got %d", outlierFieldCount.Load())
	}
	if dimQueryCount.Load() != 14 {
		t.Fatalf("empty Facets should execute 7 phase-1 + 1 dynamic (trace_id) + 6 outlier dim queries = 14, got %d", dimQueryCount.Load())
	}
	if fieldValuesCalls.Load() != 0 {
		t.Fatalf("expected 0 /select/logsql/field_values calls, got %d", fieldValuesCalls.Load())
	}

	// 2. status:error 单状态筛选：状态计数仅 1 次 stats_query，Outliers 直接复用 dimMap（0 次额外 limit=5 探测）
	statsCount.Store(0)
	outlierFieldCount.Store(0)
	podFieldCount.Store(0)
	dimQueryCount.Store(0)
	errFacets, err := svc.Facets(context.Background(), "prod", "status:error", start, end, 10)
	if err != nil {
		t.Fatalf("Facets(status:error) error = %v", err)
	}
	if statsCount.Load() != 1 {
		t.Fatalf("single status query should execute 1 stats_query (total), got %d", statsCount.Load())
	}
	if outlierFieldCount.Load() != 0 || podFieldCount.Load() != 1 || dimQueryCount.Load() != 8 {
		t.Fatalf("status:error should reuse dimMap for Outliers without extra queries (7 phase-1 + 1 dynamic): outlier=%d pod=%d dimQueries=%d", outlierFieldCount.Load(), podFieldCount.Load(), dimQueryCount.Load())
	}
	if len(errFacets.Outliers) == 0 {
		t.Fatalf("expected reused Outliers insight for status:error, got empty")
	}

	// 3. Fields(..., "source", ...) 仅发 1 次 stats_query
	statsCount.Store(0)
	if _, err := svc.Fields(context.Background(), "prod", "source", "", start, end, 10); err != nil {
		t.Fatalf("Fields(source) error = %v", err)
	}
	if statsCount.Load() != 1 {
		t.Fatalf("Fields(source) should execute 1 stats_query call, got %d", statsCount.Load())
	}

	// 4. ns:prod status:error（仅 K8s 单状态）：stats_query 仅 1 次（无 middleware-binary），并发峰值始终 <= 4
	statsCount.Store(0)
	maxInFlight.Store(0)
	if _, err := svc.Facets(context.Background(), "prod", "ns:prod status:error", start, end, 10); err != nil {
		t.Fatalf("Facets(ns:prod status:error) error = %v", err)
	}
	if peak := maxInFlight.Load(); peak > vlogFacetMaxConcurrency {
		t.Fatalf("Facets(ns:prod status:error) maxInFlight = %d, want <= %d", peak, vlogFacetMaxConcurrency)
	}
	if statsCount.Load() != 1 {
		t.Fatalf("K8s-only single status query should execute 1 stats_query, got %d", statsCount.Load())
	}

	// 5. 已取消的 ctx 调 Facets 应显式返回 context.Canceled（不静默返回空 200）
	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.Facets(cCtx, "prod", "", start, end, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Facets() error = %v, want context.Canceled", err)
	}
}

func TestLogUnifiedService_VLogFieldValuesStatsQueryScoping(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	end := time.Now().UTC().Truncate(time.Minute)
	start := end.Add(-15 * time.Minute)
	reStatsByField := regexp.MustCompile(`stats by \(([^)]+)\)`)

	var queries []string
	var fieldValuesCalls atomic.Int32
	qCh := make(chan string, 100)
	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		switch r.URL.Path {
		case "/select/logsql/field_values":
			fieldValuesCalls.Add(1)
			http.Error(w, "field_values must not be called", http.StatusGone)
		case "/select/logsql/field_names":
			_, _ = io.WriteString(w, `{"values":[{"value":"kubernetes.pod_labels.k8s-app","hits":42}]}`)
		case "/select/logsql/stats_query":
			qCh <- q
			if m := reStatsByField.FindStringSubmatch(q); len(m) == 2 {
				field := strings.Trim(strings.TrimSpace(m[1]), `"`)
				var result []any
				switch field {
				case "kubernetes.pod_labels.app":
					result = []any{
						map[string]any{"metric": map[string]string{field: "web-ism"}, "value": []any{end.Unix(), "1200"}},
						map[string]any{"metric": map[string]string{field: "   "}, "value": []any{end.Unix(), "99"}},
						map[string]any{"metric": map[string]string{field: "zero-svc"}, "value": []any{end.Unix(), "0"}},
					}
				case "kubernetes.pod_labels.app.kubernetes.io/name":
					result = []any{
						map[string]any{"metric": map[string]string{field: "metrics-server"}, "value": []any{end.Unix(), "800"}},
					}
				case "kubernetes.pod_labels.k8s-app":
					result = []any{
						map[string]any{"metric": map[string]string{field: "kube-dns"}, "value": []any{end.Unix(), "500"}},
					}
				case "kubernetes.pod_node_name":
					result = []any{
						map[string]any{"metric": map[string]string{field: "master1"}, "value": []any{end.Unix(), "10000"}},
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "success",
					"data":   map[string]any{"resultType": "vector", "result": result},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data":   map[string]any{"resultType": "vector", "result": []any{map[string]any{"metric": map[string]string{}, "value": []any{end.Unix(), "10588"}}}},
			})
		}
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))), nil)

	// 1. 互斥的 K8s 三种服务标签在合并前都不能裁剪分区结果。
	svcResp, err := svc.Fields(context.Background(), "prod", "service", "", start, end, 5)
	if err != nil {
		t.Fatalf("Fields(service) error = %v", err)
	}
	close(qCh)
	for q := range qCh {
		queries = append(queries, q)
	}
	if fieldValuesCalls.Load() != 0 {
		t.Fatalf("expected 0 field_values calls, got %d", fieldValuesCalls.Load())
	}
	if len(svcResp.Values) != 3 || svcResp.Values[0].Value != "web-ism" || svcResp.Values[0].Hits != 1200 ||
		svcResp.Values[1].Value != "metrics-server" || svcResp.Values[2].Value != "kube-dns" {
		t.Fatalf("unexpected merged service values: %+v", svcResp.Values)
	}
	var sawK8sApp, sawStdName, sawK8sAppShort bool
	for _, q := range queries {
		switch {
		case strings.Contains(q, "stats by (kubernetes.pod_labels.app)"):
			sawK8sApp = strings.Contains(q, `NOT service_type:="middleware-binary"`) && !strings.Contains(q, " limit ")
		case strings.Contains(q, `stats by ("kubernetes.pod_labels.app.kubernetes.io/name")`):
			sawStdName = strings.Contains(q, `NOT service_type:="middleware-binary"`) && strings.Contains(q, `kubernetes.pod_labels.app:""`) && !strings.Contains(q, " limit ")
		case strings.Contains(q, `stats by ("kubernetes.pod_labels.k8s-app")`):
			sawK8sAppShort = strings.Contains(q, `NOT service_type:="middleware-binary"`) &&
				strings.Contains(q, `kubernetes.pod_labels.app:""`) &&
				strings.Contains(q, `"kubernetes.pod_labels.app.kubernetes.io/name":""`) &&
				!strings.Contains(q, " limit ")
		case strings.Contains(q, "stats by (app)"):
			t.Fatalf("unexpected non-Kubernetes stats query: %s", q)
		}
	}
	if !sawK8sApp || !sawStdName || !sawK8sAppShort {
		t.Fatalf("missing expected disjoint service stats queries: app=%v std=%v k8s-app=%v queries=%v",
			sawK8sApp, sawStdName, sawK8sAppShort, queries)
	}
	// kubernetes.pod_labels.k8s-app should map into catalog "service" rather than dynamic "@kubernetes.pod_labels.k8s-app"
	for _, f := range svcResp.Fields {
		if f.Name == "@kubernetes.pod_labels.k8s-app" {
			t.Fatalf("kubernetes.pod_labels.k8s-app leaked as dynamic field: %+v", svcResp.Fields)
		}
	}

	// 2. host queries are scoped to Kubernetes rows
	qCh = make(chan string, 20)
	hostResp, err := svc.Fields(context.Background(), "prod", "host", "", start, end, 10)
	if err != nil {
		t.Fatalf("Fields(host) error = %v", err)
	}
	close(qCh)
	var sawK8sHost bool
	for q := range qCh {
		if strings.Contains(q, "stats by (kubernetes.pod_node_name)") && strings.Contains(q, `NOT service_type:="middleware-binary"`) {
			sawK8sHost = true
		}
		if strings.Contains(q, "stats by (host)") {
			t.Fatalf("unexpected non-Kubernetes host query: %s", q)
		}
	}
	if !sawK8sHost {
		t.Fatal("expected a Kubernetes-scoped host query")
	}
	if len(hostResp.Values) != 1 || hostResp.Values[0].Value != "master1" || hostResp.Values[0].Hits != 10000 {
		t.Fatalf("unexpected master1 host hits: %+v", hostResp.Values)
	}

	// 3. Outlier share defensively clamps to <= 1.0 under concurrent window drift
	outliers := detectOutliersFromDimHits(100, []dimHitsPair{
		{dim: "host", label: "节点", hits: []FieldValueHit{{Value: "master1", Hits: 175}}},
	})
	if len(outliers) != 1 || outliers[0].ErrorCount != 100 || outliers[0].Share != 1.0 {
		t.Fatalf("expected clamped outlier (100/100, share=1.0), got: %+v", outliers)
	}
}

func TestLogUnifiedService_VLogFieldIdentQuotingAndSearch(t *testing.T) {
	// 1. formatLogsQLFieldIdent quotes empty, special chars, and reserved keywords (case-insensitive)
	mustQuote := []string{"", "a-b", "a/b", "a b", "and", "OR", "Not", "in", "if", "as", "by", "stats", "SORT", "limit", "offset", "filter", "fields", "keep", "delete", "copy", "rename", "top", "first", "last", "uniq", "desc", "ASC"}
	for _, f := range mustQuote {
		want := fmt.Sprintf("%q", f)
		if got := formatLogsQLFieldIdent(f); got != want {
			t.Errorf("formatLogsQLFieldIdent(%q) = %q, want %q", f, got, want)
		}
	}
	for _, f := range []string{"kubernetes.pod_name", "http.status", "app_1", "host"} {
		if got := formatLogsQLFieldIdent(f); got != f {
			t.Errorf("formatLogsQLFieldIdent(%q) = %q, want unquoted", f, got)
		}
	}

	// 2. GetFieldValuesWindowSearch regex escaping & sole non-__name__ label fallback
	var lastQ string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		lastQ = r.Form.Get("query")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "vector",
				"result": []any{
					map[string]any{"metric": map[string]string{"__name__": "hits", "alt_label": "web-ism-api"}, "value": []any{1700000000, "42"}},
					map[string]any{"metric": map[string]string{"a": "ambig1", "b": "ambig2"}, "value": []any{1700000000, "99"}},
				},
			},
		})
	}))
	defer srv.Close()
	vc, _ := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5})
	end := time.Now().UTC()
	hits, err := vc.GetFieldValuesWindowSearch(context.Background(), "*", "service", "web-ism.foo", end.Add(-time.Minute), end, 10)
	if err != nil {
		t.Fatalf("GetFieldValuesWindowSearch() error = %v", err)
	}
	if !strings.Contains(lastQ, `service:~"(?i)web-ism\\.foo"`) || !strings.Contains(lastQ, "| stats by (service) count() as hits | sort by (hits desc) limit 10") {
		t.Fatalf("unexpected search statsQL: %s", lastQ)
	}
	if len(hits) != 1 || hits[0].Value != "web-ism-api" || hits[0].Hits != 42 {
		t.Fatalf("unexpected parsed hits (ambiguous multi-label row must be skipped): %+v", hits)
	}

	// 3. FieldsWithSearch rejects >128 runes
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}
	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))), nil)
	if _, err := svc.FieldsWithSearch(context.Background(), "prod", "service", strings.Repeat("中", 129), "", end.Add(-time.Minute), end, 10); !IsKeywordValidationError(err) {
		t.Fatalf("expected KeywordValidationError for 129 runes, got %v", err)
	}

	// 4. source search filters before limit
	srcHits, err := svc.FieldsWithSearch(context.Background(), "prod", "source", "mid", "", end.Add(-time.Minute), end, 1)
	if err != nil {
		t.Fatalf("FieldsWithSearch(source, mid) error = %v", err)
	}
	if len(srcHits.Values) != 1 || srcHits.Values[0].Value != LogSourceMiddleware {
		t.Fatalf("expected middleware filtered before limit=1, got %+v", srcHits.Values)
	}

	// 5. Loki FieldsWithSearch scopes GetLabelValues with namespace stream selector and filters cross-namespace values
	var labelQueries []string
	lokiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loki/api/v1/query_range":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "streams", "result": []any{}}})
		case "/loki/api/v1/label/app/values":
			labelQueries = append(labelQueries, "app:"+r.URL.Query().Get("query"))
			_, _ = io.WriteString(w, `{"status":"success","data":["order-api","web-ism-core"]}`)
		case "/loki/api/v1/label/app_kubernetes_io_name/values":
			labelQueries = append(labelQueries, "app_kubernetes_io_name:"+r.URL.Query().Get("query"))
			_, _ = io.WriteString(w, `{"status":"success","data":["metrics-server","Web-ISM-Gateway"]}`)
		case "/loki/api/v1/label/namespace/values":
			labelQueries = append(labelQueries, "namespace:"+r.URL.Query().Get("query"))
			// Simulate an older Loki server ignoring query selector and returning unauthorized namespaces
			_, _ = io.WriteString(w, `{"status":"success","data":["allowed-ns","secret-ns","excluded-ns"]}`)
		default:
			_, _ = io.WriteString(w, `{"status":"success","data":[]}`)
		}
	}))
	defer lokiSrv.Close()
	lokiCfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{LokiStandalone: config.LogBackendEndpointConfig{Endpoint: lokiSrv.URL, Timeout: 5}},
	}
	lokiSvc := NewLogUnifiedService(logTestResolver(lokiCfg, fake.NewSimpleClientset(logTestService("prometheus", "loki", 3100))), nil)
	lokiRes, err := lokiSvc.FieldsWithSearch(context.Background(), "prod", "service", "web-ism", "ns:allowed-ns", end.Add(-time.Minute), end, 10)
	if err != nil {
		t.Fatalf("Loki FieldsWithSearch() error = %v", err)
	}
	if len(lokiRes.Values) != 2 {
		t.Fatalf("expected 2 Loki service matches across app + app_kubernetes_io_name, got %+v", lokiRes.Values)
	}
	if len(labelQueries) != 2 || labelQueries[0] != `app:{namespace="allowed-ns"}` || labelQueries[1] != `app_kubernetes_io_name:{namespace="allowed-ns"}` {
		t.Fatalf("expected namespace-scoped Loki GetLabelValues selectors, got %v", labelQueries)
	}

	labelQueries = nil
	nsRes, err := lokiSvc.FieldsWithSearch(context.Background(), "prod", "namespace", "", "ns:allowed-ns -ns:excluded-ns", end.Add(-time.Minute), end, 10)
	if err != nil {
		t.Fatalf("Loki FieldsWithSearch(namespace) error = %v", err)
	}
	if len(nsRes.Values) != 1 || nsRes.Values[0].Value != "allowed-ns" {
		t.Fatalf("expected defense-in-depth namespace filter to leave only allowed-ns, got %+v", nsRes.Values)
	}
	if len(labelQueries) != 1 || labelQueries[0] != `namespace:{namespace="allowed-ns",namespace!="excluded-ns"}` {
		t.Fatalf("expected namespace selector on label/namespace/values, got %v", labelQueries)
	}
}
