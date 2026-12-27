package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestAnalytics_VLogTimeseriesGapNullsAndDynamicFields(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	start := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Minute)
	b0 := start.Unix()
	b2 := start.Add(2 * time.Minute).Unix() // 故意跳过 08:01 断采空桶 -> 必须为 null

	var mu sync.Mutex
	var rangeQueries []string
	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		switch r.URL.Path {
		case "/select/logsql/stats_query_range":
			if !strings.Contains(q, "| stats") {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			mu.Lock()
			rangeQueries = append(rangeQueries, q)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "matrix",
					"result": []any{
						map[string]any{
							"metric": map[string]string{"http.status": "502"},
							"values": [][]any{{b0, "5"}, {b2, "0"}},
						},
					},
				},
			})
		case "/select/logsql/field_names":
			_, _ = io.WriteString(w, `{"values":[{"value":"kubernetes.pod_namespace","hits":10},{"value":"http.status","hits":5}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))), nil)

	resp, err := svc.Analytics(context.Background(), "prod", UnifiedAnalyticsRequest{
		ChartType: "timeseries",
		GroupBy:   []string{"@http.status"},
		Start:     start,
		End:       end,
		Step:      "1m",
	})
	if err != nil {
		t.Fatalf("Analytics(VLog timeseries) error = %v", err)
	}
	if resp.StepMs != 60000 || resp.Total != 5 || resp.Limited || len(resp.Series) != 1 {
		t.Fatalf("unexpected analytics response: %+v", resp)
	}
	ser := resp.Series[0]
	if ser.Labels["@http.status"] != "502" || len(ser.Points) != 3 {
		t.Fatalf("unexpected series points/labels: %+v", ser)
	}
	if ser.Points[0].Value == nil || *ser.Points[0].Value != 5 {
		t.Fatalf("bucket 0 want 5, got %+v", ser.Points[0].Value)
	}
	if ser.Points[1].Value != nil {
		t.Fatalf("gap bucket 1 must be nil for connectNulls:false, got %v", *ser.Points[1].Value)
	}
	if ser.Points[2].Value == nil || *ser.Points[2].Value != 0 {
		t.Fatalf("explicit 0 bucket 2 must be &0, got %+v", ser.Points[2].Value)
	}
	raw, _ := json.Marshal(ser.Points)
	if !strings.Contains(string(raw), `"value":null`) {
		t.Fatalf("gap bucket did not serialize as null: %s", raw)
	}
	if len(rangeQueries) != 1 || !strings.Contains(rangeQueries[0], "stats by (http.status) count()") {
		t.Fatalf("unexpected VLog range query: %v", rangeQueries)
	}
	foundDyn := false
	for _, d := range resp.SupportedDimensions {
		if d == "@http.status" {
			foundDyn = true
		}
	}
	if !foundDyn {
		t.Fatalf("expected @http.status in supported_dimensions: %v", resp.SupportedDimensions)
	}
}

func TestAnalytics_VLogStatusUniqAndTopList(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	end := time.Now().UTC().Truncate(time.Minute)
	start := end.Add(-15 * time.Minute)
	var mu sync.Mutex
	var instantQueries []string

	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		switch r.URL.Path {
		case "/select/logsql/stats_query":
			if !strings.Contains(q, "| stats") {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			mu.Lock()
			instantQueries = append(instantQueries, q)
			mu.Unlock()
			var results []any
			switch {
			case strings.Contains(q, `count_uniq(trace_id)`):
				results = []any{
					map[string]any{"metric": map[string]string{"kubernetes.pod_name": "order-0"}, "value": []any{end.Unix(), "14"}},
					map[string]any{"metric": map[string]string{"kubernetes.pod_name": "cart-0"}, "value": []any{end.Unix(), "6"}},
				}
			default:
				if strings.Contains(q, "OutOfMemoryError") && !strings.Contains(q, "NOT ((") {
					switch {
					case strings.Contains(q, "stats by (kubernetes.pod_labels.app)"):
						results = []any{
							map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app": "order"}, "value": []any{end.Unix(), "50"}},
							map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app": "auth"}, "value": []any{end.Unix(), "20"}},
							map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app": "pay"}, "value": []any{end.Unix(), "30"}},
						}
					case strings.Contains(q, `stats by ("kubernetes.pod_labels.app.kubernetes.io/name")`):
						results = []any{
							map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app.kubernetes.io/name": "metrics-server"}, "value": []any{end.Unix(), "0"}},
						}
					case strings.Contains(q, `stats by ("kubernetes.pod_labels.k8s-app")`):
						results = []any{
							map[string]any{"metric": map[string]string{"kubernetes.pod_labels.k8s-app": "kube-dns"}, "value": []any{end.Unix(), "0"}},
						}
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data":   map[string]any{"resultType": "vector", "result": results},
			})
		case "/select/logsql/field_names":
			_, _ = io.WriteString(w, `{"values":[]}`)
		}
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))), nil)

	// 1. status:error 限定 + source + service Top List（Limit=2 检查 Ratio 按总量 100 计算）
	topResp, err := svc.Analytics(context.Background(), "prod", UnifiedAnalyticsRequest{
		Query:     "status:error",
		ChartType: "toplist",
		GroupBy:   []string{"source", "status", "service"},
		Limit:     2,
		Start:     start,
		End:       end,
	})
	if err != nil {
		t.Fatalf("Analytics(VLog toplist) error = %v", err)
	}
	if topResp.Total != 100 || len(topResp.Rows) != 2 {
		t.Fatalf("unexpected toplist total=%v rows=%+v", topResp.Total, topResp.Rows)
	}
	if topResp.Rows[0].Dimensions["service"] != "order" || topResp.Rows[0].Dimensions["source"] != LogSourceKubernetes || topResp.Rows[0].Ratio != 0.5 {
		t.Fatalf("unexpected top row 0: %+v", topResp.Rows[0])
	}
	if topResp.Rows[1].Dimensions["service"] != "pay" || topResp.Rows[1].Dimensions["source"] != LogSourceKubernetes || topResp.Rows[1].Ratio != 0.3 {
		t.Fatalf("unexpected top row 1: %+v", topResp.Rows[1])
	}

	// 2. count_uniq(trace_id) Table 模式
	uniqResp, err := svc.Analytics(context.Background(), "prod", UnifiedAnalyticsRequest{
		ChartType:   "table",
		GroupBy:     []string{"pod"},
		Metric:      "uniq",
		MetricField: "@trace_id",
		Start:       start,
		End:         end,
	})
	if err != nil {
		t.Fatalf("Analytics(VLog uniq) error = %v", err)
	}
	if len(uniqResp.Rows) != 2 || uniqResp.Rows[0].Value != 14 || uniqResp.Rows[0].Dimensions["pod"] != "order-0" {
		t.Fatalf("unexpected uniq rows: %+v", uniqResp.Rows)
	}
	foundUniq := false
	for _, q := range instantQueries {
		if strings.Contains(q, "count_uniq(trace_id) as hits") {
			foundUniq = true
		}
	}
	if !foundUniq {
		t.Fatalf("expected count_uniq(trace_id) query, got: %v", instantQueries)
	}
	var sawSvcApp, sawSvcStd, sawSvcK8sApp bool
	for _, q := range instantQueries {
		if strings.Contains(q, "count_uniq(trace_id)") && strings.Contains(q, "kubernetes.pod_labels.") {
			t.Fatalf("metric=uniq must not expand K8s service slices: %s", q)
		}
		if strings.Contains(q, "stats by (kubernetes.pod_labels.app) count()") && strings.Contains(q, "kubernetes.pod_labels.app:*") {
			sawSvcApp = true
		}
		if strings.Contains(q, `stats by ("kubernetes.pod_labels.app.kubernetes.io/name") count()`) &&
			strings.Contains(q, `kubernetes.pod_labels.app:""`) &&
			strings.Contains(q, `"kubernetes.pod_labels.app.kubernetes.io/name":*`) {
			sawSvcStd = true
		}
		if strings.Contains(q, `stats by ("kubernetes.pod_labels.k8s-app") count()`) &&
			strings.Contains(q, `kubernetes.pod_labels.app:""`) &&
			strings.Contains(q, `"kubernetes.pod_labels.app.kubernetes.io/name":""`) &&
			!strings.Contains(q, `"kubernetes.pod_labels.k8s-app":*`) {
			sawSvcK8sApp = true
		}
	}
	if !sawSvcApp || !sawSvcStd || !sawSvcK8sApp {
		t.Fatalf("expected all 3 disjoint K8s service slices in instantQueries: app=%v std=%v k8s-app=%v queries=%v",
			sawSvcApp, sawSvcStd, sawSvcK8sApp, instantQueries)
	}
}

func TestAnalytics_VLogServiceThreeLabelMerge(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	start := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	end := start.Add(1 * time.Minute)
	b0 := start.Unix()

	var mu sync.Mutex
	var rangeQueries, instantQueries []string
	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		switch r.URL.Path {
		case "/select/logsql/field_names":
			_, _ = io.WriteString(w, `{"values":[]}`)
		case "/select/logsql/stats_query_range":
			mu.Lock()
			rangeQueries = append(rangeQueries, q)
			mu.Unlock()
			var result []any
			switch {
			case strings.Contains(q, "stats by (kubernetes.pod_labels.app)"):
				result = []any{map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app": "app-svc"}, "values": [][]any{{b0, "10"}}}}
				// Simulate VictoriaLogs emitting empty bucket ONLY if :* guard is missing
				if !strings.Contains(q, "kubernetes.pod_labels.app:*") {
					result = append(result, map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app": ""}, "values": [][]any{{b0, "55"}}})
				}
			case strings.Contains(q, `stats by ("kubernetes.pod_labels.app.kubernetes.io/name")`):
				result = []any{map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app.kubernetes.io/name": "std-svc"}, "values": [][]any{{b0, "20"}}}}
				if !strings.Contains(q, `"kubernetes.pod_labels.app.kubernetes.io/name":*`) {
					result = append(result, map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app.kubernetes.io/name": ""}, "values": [][]any{{b0, "35"}}})
				}
			case strings.Contains(q, `stats by ("kubernetes.pod_labels.k8s-app")`):
				result = []any{
					map[string]any{"metric": map[string]string{"kubernetes.pod_labels.k8s-app": "kube-dns"}, "values": [][]any{{b0, "30"}}},
					map[string]any{"metric": map[string]string{"kubernetes.pod_labels.k8s-app": ""}, "values": [][]any{{b0, "5"}}},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data":   map[string]any{"resultType": "matrix", "result": result},
			})
		case "/select/logsql/stats_query":
			mu.Lock()
			instantQueries = append(instantQueries, q)
			mu.Unlock()
			var result []any
			switch {
			case strings.Contains(q, "stats by (kubernetes.pod_labels.app)"):
				result = []any{map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app": "app-svc"}, "value": []any{end.Unix(), "10"}}}
				if !strings.Contains(q, "kubernetes.pod_labels.app:*") {
					result = append(result, map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app": ""}, "value": []any{end.Unix(), "55"}})
				}
			case strings.Contains(q, `stats by ("kubernetes.pod_labels.app.kubernetes.io/name")`):
				result = []any{map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app.kubernetes.io/name": "std-svc"}, "value": []any{end.Unix(), "20"}}}
				if !strings.Contains(q, `"kubernetes.pod_labels.app.kubernetes.io/name":*`) {
					result = append(result, map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app.kubernetes.io/name": ""}, "value": []any{end.Unix(), "35"}})
				}
			case strings.Contains(q, `stats by ("kubernetes.pod_labels.k8s-app")`):
				result = []any{
					map[string]any{"metric": map[string]string{"kubernetes.pod_labels.k8s-app": "kube-dns"}, "value": []any{end.Unix(), "30"}},
					map[string]any{"metric": map[string]string{"kubernetes.pod_labels.k8s-app": ""}, "value": []any{end.Unix(), "5"}},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data":   map[string]any{"resultType": "vector", "result": result},
			})
		}
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))), nil)

	for _, ct := range []string{"timeseries", "toplist", "table"} {
		resp, err := svc.Analytics(context.Background(), "prod", UnifiedAnalyticsRequest{
			ChartType: ct, GroupBy: []string{"service"}, Start: start, End: end, Step: "1m", Limit: 10,
		})
		if err != nil {
			t.Fatalf("Analytics(%s) error = %v", ct, err)
		}
		if resp.Total != 65 {
			t.Fatalf("Analytics(%s) total=%v, want 65 (10+20+30+5 unlabeled once)", ct, resp.Total)
		}
		if ct == "timeseries" {
			if len(resp.Series) != 4 || resp.Series[0].Labels["service"] != "kube-dns" || resp.Series[3].Labels["service"] != "" || resp.Series[3].Total != 5 {
				t.Fatalf("unexpected timeseries merge: %+v", resp.Series)
			}
		} else {
			if len(resp.Rows) != 4 || resp.Rows[0].Dimensions["service"] != "kube-dns" || resp.Rows[1].Dimensions["service"] != "std-svc" || resp.Rows[2].Dimensions["service"] != "app-svc" || resp.Rows[3].Dimensions["service"] != "" || resp.Rows[3].Value != 5 {
				t.Fatalf("unexpected %s merge: %+v", ct, resp.Rows)
			}
		}
	}
	if len(rangeQueries) == 0 || len(instantQueries) == 0 {
		t.Fatalf("expected both rangeQueries and instantQueries to be exercised")
	}
}

func TestAnalytics_LokiNativeLabelsAndHonestLimitations(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"loki": {}}, defaultCluster: "loki"}

	start := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Minute)
	var seenLokiQueries []string

	lokiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		seenLokiQueries = append(seenLokiQueries, q)
		switch r.URL.Path {
		case "/loki/api/v1/query_range":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "matrix",
					"result": []any{
						map[string]any{
							"metric": map[string]string{"namespace": "prod", "app": "order"},
							"values": [][]any{{start.Unix(), "12"}, {end.Unix(), "8"}},
						},
					},
				},
			})
		case "/loki/api/v1/query":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "vector",
					"result": []any{
						map[string]any{"metric": map[string]string{"namespace": "prod", "pod": "order-0"}, "value": []any{end.Unix(), "40"}},
						map[string]any{"metric": map[string]string{"namespace": "prod", "pod": "pay-0"}, "value": []any{end.Unix(), "10"}},
					},
				},
			})
		}
	}))
	defer lokiSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{
			LokiStandalone: config.LogBackendEndpointConfig{Endpoint: lokiSrv.URL, Timeout: 5},
		},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("prometheus", "loki", 3100))), nil)

	// 1. Loki 合法已索引流标签 timeseries（namespace + service->app）
	tsResp, err := svc.Analytics(context.Background(), "loki", UnifiedAnalyticsRequest{
		Query: "source:k8s", ChartType: "timeseries", GroupBy: []string{"namespace", "service"}, Start: start, End: end, Step: "1m", Limit: 5,
	})
	if err != nil {
		t.Fatalf("Loki timeseries error = %v", err)
	}
	if tsResp.Limited || tsResp.Total != 20 || len(tsResp.Series) != 1 || tsResp.Series[0].Labels["service"] != "order" {
		t.Fatalf("unexpected Loki timeseries: %+v", tsResp)
	}
	if tsResp.Series[0].Points[1].Value != nil {
		t.Fatalf("expected Loki gap bucket 1 to be nil, got %v", *tsResp.Series[0].Points[1].Value)
	}
	if !strings.Contains(seenLokiQueries[len(seenLokiQueries)-1], "topk(5, sum by (namespace, app)") {
		t.Fatalf("unexpected LogQL: %s", seenLokiQueries[len(seenLokiQueries)-1])
	}

	// 2. Loki 原生 toplist
	topResp, err := svc.Analytics(context.Background(), "loki", UnifiedAnalyticsRequest{
		Query: "source:k8s", ChartType: "toplist", GroupBy: []string{"ns", "pod"}, Start: start, End: end,
	})
	if err != nil || topResp.Limited || topResp.Total != 50 || topResp.Rows[0].Ratio != 0.8 {
		t.Fatalf("unexpected Loki toplist: %+v, err=%v", topResp, err)
	}

	// 3. Loki 诚实限制：@field / status / uniq 不得伪造统计总数
	for _, tc := range []UnifiedAnalyticsRequest{
		{GroupBy: []string{"@http.status"}, Start: start, End: end},
		{GroupBy: []string{"status"}, Start: start, End: end},
		{GroupBy: []string{"pod"}, Metric: "uniq", MetricField: "pod", Start: start, End: end},
	} {
		lim, err := svc.Analytics(context.Background(), "loki", tc)
		if err != nil {
			t.Fatalf("limited case should not error: %v", err)
		}
		if !lim.Limited || lim.LimitationReason == "" || lim.Total != 0 || len(lim.Series) != 0 || len(lim.Rows) != 0 {
			t.Fatalf("expected honest Limited:true with zero fabricated totals, got %+v", lim)
		}
		if len(lim.SupportedDimensions) != 6 {
			t.Fatalf("unexpected Loki supported_dimensions: %v", lim.SupportedDimensions)
		}
	}
}

func TestAnalytics_ValidationAndJSONNonNilContracts(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
	}))
	defer vlogSrv.Close()
	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))), nil)

	now := time.Now().UTC()
	badReqs := []UnifiedAnalyticsRequest{
		{ChartType: "pie", Start: now.Add(-time.Minute), End: now},
		{Metric: "sum", Start: now.Add(-time.Minute), End: now},
		{Metric: "uniq", Start: now.Add(-time.Minute), End: now},
		{GroupBy: []string{"@foo;drop"}, Start: now.Add(-time.Minute), End: now},
		{Step: "invalid", Start: now.Add(-time.Minute), End: now},
		{Start: now, End: now.Add(-time.Minute)},
	}
	for _, req := range badReqs {
		if _, err := svc.Analytics(context.Background(), "prod", req); !IsKeywordValidationError(err) {
			t.Errorf("expected KeywordValidationError for %+v, got %v", req, err)
		}
	}

	emptyResp, err := svc.Analytics(context.Background(), "prod", UnifiedAnalyticsRequest{
		Query: "source:k8s log_type:slow", ChartType: "table",
	})
	if err != nil {
		t.Fatalf("empty Analytics error = %v", err)
	}
	raw, _ := json.Marshal(emptyResp)
	if strings.Contains(string(raw), `:null`) {
		t.Fatalf("empty Analytics marshaled null slice: %s", raw)
	}
}
