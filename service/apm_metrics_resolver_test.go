package service

import (
	"context"
	"errors"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParsePromFloatValue(t *testing.T) {
	tsMs, val, ok := parsePromFloatValue([2]any{float64(1700000000.5), "42.25"})
	if !ok || tsMs != 1700000000500 || val != 42.25 {
		t.Fatalf("unexpected result for float ts: ts=%d val=%v ok=%v", tsMs, val, ok)
	}

	tsMs, val, ok = parsePromFloatValue([2]any{"json-ignored", "NaN"})
	if !ok || tsMs != 0 || val != 0 {
		t.Fatalf("NaN should sanitize to 0: ts=%d val=%v ok=%v", tsMs, val, ok)
	}

	_, val, ok = parsePromFloatValue([2]any{float64(1700000001), "+Inf"})
	if !ok || val != 0 {
		t.Fatalf("+Inf should sanitize to 0: val=%v ok=%v", val, ok)
	}

	if _, _, ok := parsePromFloatValue([2]any{float64(1700000001), "not-a-number"}); ok {
		t.Fatal("expected ok=false for non-numeric string value")
	}
	if _, _, ok := parsePromFloatValue([2]any{float64(1700000001), 123}); ok {
		t.Fatal("expected ok=false for non-string value")
	}
}

func TestApmMetricsResolver_QueryInstantAndRangeWithTarget(t *testing.T) {
	var seenInstantPath, seenRangePath, seenStep string
	r := &ApmMetricsResolver{
		httpClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/api/v1/query":
					seenInstantPath = req.URL.Path
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"status":"success","data":{"resultType":"vector","result":[{"value":[1700000000,"NaN"]},{"metric":{"service":"order"},"value":[1700000001,"12.5"]}]}}`)),
					}, nil
				case "/api/v1/query_range":
					seenRangePath = req.URL.Path
					seenStep = req.URL.Query().Get("step")
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"status":"success","data":{"resultType":"matrix","result":[{"values":[[1700000000,"3.5"],[1700000015,"bad"]]}]}}`)),
					}, nil
				default:
					return nil, errors.New("unexpected path: " + req.URL.Path)
				}
			}),
		},
	}
	target := &ResolvedApmMetrics{directAPIV1URL: "http://prom.test/api/v1"}

	samples, err := r.queryInstantWithTarget(context.Background(), nil, target, "up", time.Unix(1700000000, 0))
	if err != nil {
		t.Fatalf("queryInstantWithTarget failed: %v", err)
	}
	if seenInstantPath != "/api/v1/query" || len(samples) != 2 {
		t.Fatalf("unexpected instant result: path=%q len=%d", seenInstantPath, len(samples))
	}
	if samples[0].Metric == nil || samples[0].Value != 0 || samples[1].Metric["service"] != "order" || samples[1].Value != 12.5 {
		t.Fatalf("unexpected samples: %+v", samples)
	}

	series, err := r.queryRangeWithTarget(context.Background(), nil, target, "up", time.Unix(1700000000, 0), time.Unix(1700000300, 0), 5*time.Second)
	if err != nil {
		t.Fatalf("queryRangeWithTarget failed: %v", err)
	}
	if seenRangePath != "/api/v1/query_range" || seenStep != "15" {
		t.Fatalf("expected min step clamped to 15s, got path=%q step=%q", seenRangePath, seenStep)
	}
	if len(series) != 1 || series[0].Metric == nil || len(series[0].Values) != 1 || series[0].Values[0].Value != 3.5 {
		t.Fatalf("unexpected range series: %+v", series)
	}
}

func TestApmMetricsResolver_ListMetricNamesCacheInvalidateAndFailOpen(t *testing.T) {
	var mode atomic.Int32 // 0=fail500, 1=vectorJSON, 2=valid1, 3=valid2
	var labelCalls atomic.Int32

	r := &ApmMetricsResolver{
		cacheTTL: 5 * time.Minute,
		httpClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/api/v1/label/__name__/values" {
					labelCalls.Add(1)
					if got := req.URL.Query().Get("match[]"); got != `{__name__=~"container_.*"}` {
						t.Errorf("unexpected match[] param: %q", got)
					}
					switch mode.Load() {
					case 0:
						return &http.Response{
							StatusCode: http.StatusInternalServerError,
							Body:       io.NopCloser(strings.NewReader("boom")),
						}, nil
					case 1:
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(`{"status":"success","data":{"resultType":"vector","result":[]}}`)),
						}, nil
					case 2:
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(`{"status":"success","data":["node_info","container_info"]}`)),
						}, nil
					default:
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(`{"status":"success","data":["node_info","container_info","container_http_requests_total"]}`)),
						}, nil
					}
				}
				return nil, errors.New("unexpected path: " + req.URL.Path)
			}),
		},
		cache: map[string]*ResolvedApmMetrics{
			"TST-1": {
				Cluster:        "TST-1",
				EndpointLabel:  "vmks/vmselect:8481",
				directAPIV1URL: "http://vm.test/api/v1",
				resolvedAt:     time.Now(),
			},
		},
		metricNamesCache: make(map[string]apmMetricNamesCacheEntry),
	}

	// 1. 失败或非数组响应均 fail-open 返回 nil 且不污染缓存
	mode.Store(0)
	if got := r.ListMetricNames(context.Background(), "TST-1", `{__name__=~"container_.*"}`); got != nil {
		t.Fatalf("expected nil on 500 error, got %v", got)
	}
	mode.Store(1)
	if got := r.ListMetricNames(context.Background(), "TST-1", `{__name__=~"container_.*"}`); got != nil {
		t.Fatalf("expected nil on non-array JSON, got %v", got)
	}
	if labelCalls.Load() != 2 {
		t.Fatalf("failed calls must not be cached: calls=%d", labelCalls.Load())
	}

	// 2. 成功后命中 5m 缓存，二次调用零网络请求
	mode.Store(2)
	names := r.ListMetricNames(context.Background(), "TST-1", `{__name__=~"container_.*"}`)
	if len(names) != 2 {
		t.Fatalf("expected 2 metric names, got %v", names)
	}
	names2 := r.ListMetricNames(context.Background(), "TST-1", `{__name__=~"container_.*"}`)
	if len(names2) != 2 || labelCalls.Load() != 3 {
		t.Fatalf("expected cached hit without extra HTTP call: calls=%d", labelCalls.Load())
	}

	// 3. InvalidateAll 清空目录缓存（重新放入 resolved target 模拟再次解析后刷新）
	mode.Store(3)
	r.InvalidateAll()
	r.mu.Lock()
	r.cache["TST-1"] = &ResolvedApmMetrics{
		Cluster:        "TST-1",
		EndpointLabel:  "vmks/vmselect:8481",
		directAPIV1URL: "http://vm.test/api/v1",
		resolvedAt:     time.Now(),
	}
	r.mu.Unlock()
	names3 := r.ListMetricNames(context.Background(), "TST-1", `{__name__=~"container_.*"}`)
	if _, ok := names3["container_http_requests_total"]; !ok || labelCalls.Load() != 4 {
		t.Fatalf("expected refreshed names after InvalidateAll: names=%v calls=%d", names3, labelCalls.Load())
	}
}

func TestApmMetricsResolver_HTTPPoolAndSingleflightCancelIsolation(t *testing.T) {
	created := NewApmMetricsResolver(&config.ApmConfig{}, nil, nil)
	tr, ok := created.httpClient.Transport.(*http.Transport)
	if !ok || tr == nil || tr.MaxIdleConnsPerHost != 4 {
		t.Fatalf("expected *http.Transport with MaxIdleConnsPerHost=4, got %T (%+v)", created.httpClient.Transport, created.httpClient.Transport)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	var ctxErrDuringHandler error

	r := &ApmMetricsResolver{
		cacheTTL: 5 * time.Minute,
		httpClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				close(entered)
				<-release
				ctxErrDuringHandler = req.Context().Err()
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"status":"success","data":["node_info","container_info"]}`)),
				}, nil
			}),
		},
		cache: map[string]*ResolvedApmMetrics{
			"TST-1": {
				Cluster:        "TST-1",
				EndpointLabel:  "vmks/vmselect:8481",
				directAPIV1URL: "http://vm.test/api/v1",
				resolvedAt:     time.Now(),
			},
		},
		metricNamesCache: make(map[string]apmMetricNamesCacheEntry),
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	res1Ch := make(chan map[string]struct{}, 1)
	go func() {
		res1Ch <- r.ListMetricNames(ctx1, "TST-1", `{__name__=~"container_.*"}`)
	}()

	<-entered
	var wg sync.WaitGroup
	wg.Add(1)
	res2Ch := make(chan map[string]struct{}, 1)
	go func() {
		defer wg.Done()
		res2Ch <- r.ListMetricNames(context.Background(), "TST-1", `{__name__=~"container_.*"}`)
	}()

	cancel1()
	if res1 := <-res1Ch; res1 != nil {
		t.Fatalf("canceled caller 1 expected nil, got %v", res1)
	}
	time.Sleep(40 * time.Millisecond)
	close(release)
	wg.Wait()

	if ctxErrDuringHandler != nil {
		t.Fatalf("singleflight underlying query ctx must not inherit caller1 cancel: %v", ctxErrDuringHandler)
	}
	res2 := <-res2Ch
	if _, ok := res2["container_info"]; !ok {
		t.Fatalf("waiter caller 2 should still receive metric names, got %v", res2)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected shared singleflight request (calls=1), got %d", calls.Load())
	}
}
