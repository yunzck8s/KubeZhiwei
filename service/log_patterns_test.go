package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestDrainPreMasking_AllVariableKinds(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"2026-11-20T09:05:50Z", "<*>"},
		{"2026-11-20T09:05:50.123456+08:00", "<*>"},
		{"[2026-11-20", "<*>"},
		{"09:05:50.123]", "<*>"},
		{"550e8400-e29b-41d4-a716-446655440000", "<*>"},
		{"10.0.3.43:6379", "<*>"},
		{"192.168.1.0/24", "<*>"},
		{"[2001:db8::1]:8080", "<*>"},
		{"4bf92f3577b34da6", "<*>"},
		{"0xdeadbeef", "<*>"},
		{"123ms", "<*>"},
		{"42", "<*>"},
		{"512MB", "<*>"},
		{"/orders/12345", "/orders/<*>"},
		{"/api/v1/users/550e8400-e29b-41d4-a716-446655440000/items/abcdef123456?token=secret", "/api/v1/users/<*>/items/<*>?<*>"},
		{"http://10.0.0.1:8080/orders/9988?page=2", "http://<*>/orders/<*>?<*>"},
		{"latency=45.2ms", "latency=<*>"},
		{"trace_id=4bf92f3577b34da6", "trace_id=<*>"},
		{"localhost:8080", "localhost:<*>"},
		{`{"level":"error","latency":42}`, `{"level":"error","latency":<*>}`},
		{"order-service", "order-service"},
		{"[order-svc]", "[order-svc]"},
	}
	for _, tc := range cases {
		if got := maskLogToken(tc.in); got != tc.want {
			t.Errorf("maskLogToken(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDrainClustering_PrefixTreeTopValuesAndFilterExpr(t *testing.T) {
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	var entries []*UnifiedLogEntry

	// 12 条请求超时模板（测试超过 10 个变量值时 Top-10 截断与频率排序）
	for i := 0; i < 12; i++ {
		orderID := 10000 + (i % 11) // 10000 出现 2 次，其余各 1 次
		ip := fmt.Sprintf("10.0.3.%d:500%d", i+1, i)
		st := LogStatusError
		if i%3 == 0 {
			st = LogStatusWarn
		}
		entries = append(entries, &UnifiedLogEntry{
			Timestamp: now.Add(time.Duration(i) * time.Second),
			Status:    st,
			Service:   "order-svc",
			Message:   fmt.Sprintf("2026-11-20T09:00:%02dZ ERROR [order-svc] GET /orders/%d failed from %s latency=%dms", i, orderID, ip, 100+i),
		})
	}

	// 5 条同首词不同静态用户名的日志（测试 Drain 跨分支泛化与首值计数保留）
	for _, user := range []string{"alice", "alice", "bob", "carol", "dave"} {
		entries = append(entries, &UnifiedLogEntry{
			Timestamp: now,
			Status:    LogStatusWarn,
			Service:   "auth-svc",
			Message:   fmt.Sprintf("Failed %s to acquire distributed lock", user),
		})
	}

	// 3 条固定健康检查日志
	for i := 0; i < 3; i++ {
		entries = append(entries, &UnifiedLogEntry{
			Timestamp: now,
			Status:    LogStatusOK,
			Service:   "gateway",
			Message:   "INFO healthcheck /healthz ok",
		})
	}

	patterns := ClusterLogPatterns(entries, 50)
	if len(patterns) != 3 {
		t.Fatalf("expected 3 clusters, got %d: %+v", len(patterns), patterns)
	}
	if patterns[0].Count != 12 || patterns[1].Count != 5 || patterns[2].Count != 3 {
		t.Fatalf("unexpected cluster counts order: %d, %d, %d", patterns[0].Count, patterns[1].Count, patterns[2].Count)
	}
	if patterns[0].Ratio != 0.6 {
		t.Fatalf("ratio = %v, want 0.6", patterns[0].Ratio)
	}
	if patterns[0].StatusCounts[LogStatusError] != 8 || patterns[0].StatusCounts[LogStatusWarn] != 4 {
		t.Fatalf("unexpected status_counts: %+v", patterns[0].StatusCounts)
	}

	// 校验 PatternID 确定性
	patternsRepeat := ClusterLogPatterns(entries, 50)
	if patterns[0].PatternID != patternsRepeat[0].PatternID {
		t.Fatalf("PatternID not deterministic: %s vs %s", patterns[0].PatternID, patternsRepeat[0].PatternID)
	}

	// 校验 /orders/<*> 槽位 Top-10 与首个值计数=2
	var urlSlot *LogPatternToken
	for i := range patterns[0].Tokens {
		if patterns[0].Tokens[i].Text == "/orders/<*>" {
			urlSlot = &patterns[0].Tokens[i]
			break
		}
	}
	if urlSlot == nil || !urlSlot.IsVar || len(urlSlot.TopValues) != 10 {
		t.Fatalf("unexpected url slot: %+v", urlSlot)
	}
	if urlSlot.TopValues[0].Value != "/orders/10000" || urlSlot.TopValues[0].Count != 2 {
		t.Fatalf("unexpected top value for url slot: %+v", urlSlot.TopValues[0])
	}

	// 校验未预掩码变量簇保留首个原始值 alice(2)
	if patterns[1].Template != "Failed <*> to acquire distributed lock" {
		t.Fatalf("unexpected generalized template: %q", patterns[1].Template)
	}
	if len(patterns[1].Tokens[1].TopValues) != 4 || patterns[1].Tokens[1].TopValues[0].Value != "alice" || patterns[1].Tokens[1].TopValues[0].Count != 2 {
		t.Fatalf("unexpected generalized slot values: %+v", patterns[1].Tokens[1].TopValues)
	}

	// 校验所有 FilterExpr 均可通过 ParseUnifiedLogDSL 正反编译，且正则可匹配 Sample.Message
	for _, p := range patterns {
		if _, err := ParseUnifiedLogDSL(p.FilterExpr, nil, nil); err != nil {
			t.Fatalf("ParseUnifiedLogDSL(%q) failed: %v", p.FilterExpr, err)
		}
		if _, err := ParseUnifiedLogDSL("-"+p.FilterExpr, nil, nil); err != nil {
			t.Fatalf("ParseUnifiedLogDSL(-%q) failed: %v", p.FilterExpr, err)
		}
		parsed, _ := ParseUnifiedLogDSL(p.FilterExpr, nil, nil)
		if _, err := parsed.BuildUnifiedVLogLogsQL(); err != nil {
			t.Fatalf("BuildUnifiedVLogLogsQL(%q) failed: %v", p.FilterExpr, err)
		}
		if _, err := parsed.BuildK8sLogQL(); err != nil {
			t.Fatalf("BuildK8sLogQL(%q) failed: %v", p.FilterExpr, err)
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(p.FilterExpr, "/"), "/")
		inner = strings.ReplaceAll(inner, `\/`, "/")
		re, err := regexp.Compile(inner)
		if err != nil {
			t.Fatalf("regex compile %q failed: %v", inner, err)
		}
		if !re.MatchString(p.Sample.Message) {
			t.Fatalf("filter regex %q did not match sample %q", inner, p.Sample.Message)
		}
	}

	// 空输入与 maxPatterns 截断
	if empty := ClusterLogPatterns(nil, 10); empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty patterns slice, got %#v", empty)
	}
	if capped := ClusterLogPatterns(entries, 2); len(capped) != 2 {
		t.Fatalf("expected maxPatterns=2 cap, got %d", len(capped))
	}
}

func TestPatternService_VLogSampleOver1000AndLoki(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	now := time.Now().UTC().Truncate(time.Second)
	var seenLimit string
	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		seenLimit = r.Form.Get("limit")
		var rows []string
		for i := 0; i < 1501; i++ {
			rows = append(rows, fmt.Sprintf(`{"_time":%q,"_msg":"ERROR db timeout conn_id=%d","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"api-0"}`, now.Add(-time.Duration(i)*time.Millisecond).Format(time.RFC3339Nano), i))
		}
		_, _ = io.WriteString(w, strings.Join(rows, "\n"))
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))), nil)

	resp, err := svc.Patterns(context.Background(), "prod", UnifiedPatternsRequest{
		Start: now.Add(-time.Minute), End: now.Add(time.Minute), SampleLimit: 1500, MaxPatterns: 10,
	})
	if err != nil {
		t.Fatalf("Patterns(VLog) error = %v", err)
	}
	if seenLimit != "1501" {
		t.Fatalf("expected fetchLimit 1501 (>1000) sent to VLog, got %q", seenLimit)
	}
	if !resp.Truncated || resp.TotalSampled != 1500 || len(resp.Patterns) != 1 || resp.Patterns[0].Count != 1500 {
		t.Fatalf("unexpected VLog patterns resp: truncated=%v sampled=%d patterns=%+v", resp.Truncated, resp.TotalSampled, resp.Patterns)
	}

	// Loki 聚类合并及无数据 JSON 非 null 验证
	lokiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "streams",
				"result": []any{
					map[string]any{
						"stream": map[string]string{"namespace": "prod", "pod": "web-0"},
						"values": [][]string{
							{fmt.Sprintf("%d", now.UnixNano()), "GET /items/42 200"},
							{fmt.Sprintf("%d", now.Add(-time.Second).UnixNano()), "GET /items/99 200"},
						},
					},
				},
			},
		})
	}))
	defer lokiSrv.Close()
	lCfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{
			LokiStandalone: config.LogBackendEndpointConfig{Endpoint: lokiSrv.URL, Timeout: 5},
		},
	}
	lSvc := NewLogUnifiedService(logTestResolver(lCfg, fake.NewSimpleClientset(logTestService("prometheus", "loki", 3100))), nil)
	lResp, err := lSvc.Patterns(context.Background(), "prod", UnifiedPatternsRequest{Start: now.Add(-time.Minute), End: now.Add(time.Minute)})
	if err != nil {
		t.Fatalf("Patterns(Loki) error = %v", err)
	}
	if lResp.Truncated || lResp.TotalSampled != 2 || len(lResp.Patterns) != 1 || lResp.Patterns[0].Template != "GET /items/<*> <*>" {
		t.Fatalf("unexpected Loki patterns: %+v", lResp)
	}

	// 互斥 source 过滤返回非 nil 空数组
	emptyResp, err := svc.Patterns(context.Background(), "prod", UnifiedPatternsRequest{Query: "source:k8s log_type:slow"})
	if err != nil {
		t.Fatalf("empty Patterns error = %v", err)
	}
	rawJSON, _ := json.Marshal(emptyResp)
	if strings.Contains(string(rawJSON), `:null`) {
		t.Fatalf("Patterns response marshaled null slice: %s", rawJSON)
	}
}
