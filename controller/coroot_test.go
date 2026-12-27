package controller

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/column"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/gin-gonic/gin"
	"google.golang.org/protobuf/encoding/protowire"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

type roundTripFnCtrl func(*http.Request) (*http.Response, error)

func (f roundTripFnCtrl) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type ctrlFakeCHRow struct {
	scan func(dest ...any) error
}

func (r ctrlFakeCHRow) Err() error            { return nil }
func (r ctrlFakeCHRow) ScanStruct(any) error  { return nil }
func (r ctrlFakeCHRow) Scan(dest ...any) error {
	if r.scan != nil {
		return r.scan(dest...)
	}
	return sql.ErrNoRows
}

type ctrlFakeCHRows struct {
	items [][]any
	idx   int
}

func (r *ctrlFakeCHRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}
func (r *ctrlFakeCHRows) Scan(dest ...any) error {
	row := r.items[r.idx-1]
	for i := range dest {
		if i < len(row) {
			dv := reflect.ValueOf(dest[i])
			if dv.Kind() == reflect.Ptr && !dv.IsNil() {
				dv.Elem().Set(reflect.ValueOf(row[i]))
			}
		}
	}
	return nil
}
func (r *ctrlFakeCHRows) ScanStruct(any) error              { return nil }
func (r *ctrlFakeCHRows) ColumnTypes() []driver.ColumnType  { return nil }
func (r *ctrlFakeCHRows) Totals(...any) error               { return nil }
func (r *ctrlFakeCHRows) Columns() []string                 { return nil }
func (r *ctrlFakeCHRows) Close() error                      { return nil }
func (r *ctrlFakeCHRows) Err() error                        { return nil }

type ctrlFakeCHBatch struct {
	rows int
}

func (b *ctrlFakeCHBatch) Abort() error                    { return nil }
func (b *ctrlFakeCHBatch) Append(...any) error             { b.rows++; return nil }
func (b *ctrlFakeCHBatch) AppendStruct(any) error          { b.rows++; return nil }
func (b *ctrlFakeCHBatch) Column(int) driver.BatchColumn   { return nil }
func (b *ctrlFakeCHBatch) Flush() error                    { return nil }
func (b *ctrlFakeCHBatch) Send() error                     { return nil }
func (b *ctrlFakeCHBatch) IsSent() bool                    { return true }
func (b *ctrlFakeCHBatch) Rows() int                       { return b.rows }
func (b *ctrlFakeCHBatch) Columns() []column.Interface     { return nil }
func (b *ctrlFakeCHBatch) Close() error                    { return nil }

type ctrlFakeCHConn struct{}

func (c *ctrlFakeCHConn) Ping(context.Context) error { return nil }
func (c *ctrlFakeCHConn) Exec(context.Context, string, ...any) error {
	return nil
}
func (c *ctrlFakeCHConn) PrepareBatch(context.Context, string, ...driver.PrepareBatchOption) (driver.Batch, error) {
	return &ctrlFakeCHBatch{}, nil
}
func (c *ctrlFakeCHConn) Close() error { return nil }
func (c *ctrlFakeCHConn) QueryRow(_ context.Context, query string, _ ...any) driver.Row {
	if strings.Contains(query, "count(") {
		return ctrlFakeCHRow{scan: func(dest ...any) error {
			if len(dest) > 0 {
				if p, ok := dest[0].(*uint64); ok {
					*p = 1
				}
			}
			return nil
		}}
	}
	if strings.Contains(query, "min(Start)") || strings.Contains(query, "SELECT Min, Max FROM") {
		return ctrlFakeCHRow{scan: func(dest ...any) error {
			now := time.Now().UTC()
			if len(dest) >= 2 {
				if p0, ok := dest[0].(*time.Time); ok {
					*p0 = now.Add(-10 * time.Minute)
				}
				if p1, ok := dest[1].(*time.Time); ok {
					*p1 = now
				}
			}
			return nil
		}}
	}
	return ctrlFakeCHRow{}
}
func (c *ctrlFakeCHConn) Query(_ context.Context, query string, _ ...any) (driver.Rows, error) {
	now := time.Now().UTC()
	switch {
	case strings.Contains(query, "system.tables"):
		return &ctrlFakeCHRows{items: [][]any{
			{"default", "otel_traces", "MergeTree"},
			{"default", "otel_traces_trace_id_ts", "MergeTree"},
			{"default", "profiling_samples", "MergeTree"},
			{"default", "profiling_stacks", "MergeTree"},
		}}, nil
	case strings.Contains(query, "system.columns"):
		return &ctrlFakeCHRows{items: [][]any{{"NetSockPeerAddr"}}}, nil
	case strings.Contains(query, "DISTINCT Type"):
		return &ctrlFakeCHRows{items: [][]any{{"ebpf:cpu:nanoseconds"}}}, nil
	case strings.Contains(query, "SELECT DISTINCT ServiceName FROM"):
		return &ctrlFakeCHRows{items: [][]any{{"checkout-svc"}}}, nil
	case strings.Contains(query, "SELECT TraceId FROM"):
		return &ctrlFakeCHRows{items: [][]any{{"0123456789abcdef0123456789abcdef"}}}, nil
	case strings.Contains(query, "AS rootSpanId"):
		return &ctrlFakeCHRows{items: [][]any{
			{
				"0123456789abcdef0123456789abcdef",
				"rootspan01",
				"checkout-svc",
				"POST /checkout",
				now,
				int64(42_000_000),
				int64(42_000_000),
				uint64(3),
				uint64(0),
				[]string{"checkout-svc", "payment-svc"},
				"",
				"POST",
				"200",
				"",
				"prod",
				"checkout-svc-abc-1",
			},
		}}, nil
	case strings.Contains(query, "ParentSpanId") && strings.Contains(query, "SpanAttributes"):
		return &ctrlFakeCHRows{items: [][]any{
			{
				now, "0123456789abcdef0123456789abcdef", "rootspan01", "", "POST /checkout", "SPAN_KIND_SERVER",
				"checkout-svc", int64(42_000_000), "STATUS_CODE_OK", "",
				map[string]string{"service.name": "checkout-svc"},
				map[string]string{"http.route": "/checkout"},
				[]time.Time{}, []string{}, []map[string]string{},
			},
		}}, nil
	default:
		return &ctrlFakeCHRows{}, nil
	}
}

func buildMinimalPprofForCtrlTest() []byte {
	var str0 []byte // ""
	str0 = protowire.AppendTag(nil, 6, protowire.BytesType)
	str0 = protowire.AppendString(str0, "")
	str0 = protowire.AppendTag(str0, 6, protowire.BytesType)
	str0 = protowire.AppendString(str0, "ebpf:cpu:nanoseconds")
	str0 = protowire.AppendTag(str0, 6, protowire.BytesType)
	str0 = protowire.AppendString(str0, "nanoseconds")
	str0 = protowire.AppendTag(str0, 6, protowire.BytesType)
	str0 = protowire.AppendString(str0, "main.handle")

	var vt []byte
	vt = protowire.AppendTag(vt, 1, protowire.VarintType)
	vt = protowire.AppendVarint(vt, 1)
	vt = protowire.AppendTag(vt, 2, protowire.VarintType)
	vt = protowire.AppendVarint(vt, 2)

	var fn []byte
	fn = protowire.AppendTag(fn, 1, protowire.VarintType)
	fn = protowire.AppendVarint(fn, 1)
	fn = protowire.AppendTag(fn, 2, protowire.VarintType)
	fn = protowire.AppendVarint(fn, 3)

	var ln []byte
	ln = protowire.AppendTag(ln, 1, protowire.VarintType)
	ln = protowire.AppendVarint(ln, 1)

	var loc []byte
	loc = protowire.AppendTag(loc, 1, protowire.VarintType)
	loc = protowire.AppendVarint(loc, 1)
	loc = protowire.AppendTag(loc, 4, protowire.BytesType)
	loc = protowire.AppendBytes(loc, ln)

	var smp []byte
	smp = protowire.AppendTag(smp, 1, protowire.VarintType)
	smp = protowire.AppendVarint(smp, 1)
	smp = protowire.AppendTag(smp, 2, protowire.VarintType)
	smp = protowire.AppendVarint(smp, 10_000_000)

	var out []byte
	out = protowire.AppendTag(out, 1, protowire.BytesType)
	out = protowire.AppendBytes(out, vt)
	out = protowire.AppendTag(out, 2, protowire.BytesType)
	out = protowire.AppendBytes(out, smp)
	out = protowire.AppendTag(out, 4, protowire.BytesType)
	out = protowire.AppendBytes(out, loc)
	out = protowire.AppendTag(out, 5, protowire.BytesType)
	out = protowire.AppendBytes(out, fn)
	out = append(out, str0...)
	return out
}

func setupNativeApmTestRouter(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	origAdmin := config.AdminToken
	config.AdminToken = "test-admin-token"
	t.Cleanup(func() {
		config.AdminToken = origAdmin
	})

	replicas := int32(1)
	fakeCS := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "checkout-svc", Namespace: "prod"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "checkout", Image: "checkout:v1"}},
					},
				},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "checkout-svc-abc-1",
				Namespace: "prod",
				OwnerReferences: []metav1.OwnerReference{
					{Kind: "ReplicaSet", Name: "checkout-svc-abc"},
				},
			},
			Spec: corev1.PodSpec{
				NodeName:   "node-1",
				Containers: []corev1.Container{{Name: "checkout", Image: "checkout:v1"}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				PodIP: "10.244.1.9",
				ContainerStatuses: []corev1.ContainerStatus{
					{Name: "checkout", Ready: true},
				},
			},
		},
	)

	baseCfg := &config.ApmConfig{
		MetricsEndpoint:    "http://prom.mock:9090",
		ClickHouseAddr:     "127.0.0.1:9000",
		ClickHouseDatabase: "default",
		CollectorToken:     "secret-collector-tok",
	}
	baseCfg.ApplyApmDefaults()

	store := service.NewApmDatasourceStore(
		func() kubernetes.Interface { return fakeCS },
		"default",
		filepath.Join(t.TempDir(), "apm_ds.json"),
	)
	mr := service.NewApmMetricsResolver(baseCfg, store, func(string) (kubernetes.Interface, error) {
		return fakeCS, nil
	})
	mr.SetHTTPClientForTest(&http.Client{
		Transport: roundTripFnCtrl(func(req *http.Request) (*http.Response, error) {
			body := `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"machine_id":"m1","container_id":"/k8s/prod/checkout-svc-abc-1/checkout"},"value":[1700000000,"1"]}]}}`
			if strings.Contains(req.URL.RawQuery, "query_range") || strings.Contains(req.URL.Path, "query_range") {
				body = `{"status":"success","data":{"resultType":"matrix","result":[]}}`
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewBufferString(body)),
				Request:    req,
			}, nil
		}),
	})

	chr := service.NewApmClickHouseResolver(baseCfg, store, func(string) (kubernetes.Interface, error) {
		return fakeCS, nil
	}, nil)
	chr.SetOpenConnForTest(func(*clickhouse.Options) (service.ApmClickHouseConn, error) {
		return &ctrlFakeCHConn{}, nil
	})

	wb := service.NewApmWorldBuilder(mr, func(string) (kubernetes.Interface, error) {
		return fakeCS, nil
	})
	svc := service.NewApmService(baseCfg, store, mr, chr, wb)
	service.ApmSvc = svc
	service.CorootSvc = svc
	t.Cleanup(func() {
		svc.Close()
	})

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)
	return r
}

func doAuthReq(r *gin.Engine, method, target, token string, body []byte) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestNativeApmRoutesAndAliasParity(t *testing.T) {
	r := setupNativeApmTestRouter(t)
	admin := "test-admin-token"

	// 1. Status (/api/k8s/apm/status 与 /api/k8s/coroot/status 均返回一致结构)
	for _, path := range []string{"/api/k8s/apm/status?cluster=TST-1", "/api/k8s/coroot/status?cluster=TST-1"} {
		w := doAuthReq(r, http.MethodGet, path, admin, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s 状态码=%d body=%s", path, w.Code, w.Body.String())
		}
		var env struct {
			Data service.ApmStatusResponse `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("解析 %s 失败: %v", path, err)
		}
		if !env.Data.Connected || !env.Data.MetricsReady || !env.Data.ClickhouseReady {
			t.Fatalf("期望双数据源就绪, got: %+v", env.Data)
		}
		if env.Data.TraceIngestURL != "http://kubea-service.default.svc:19191/v1/traces" {
			t.Fatalf("TraceIngestURL 应指向 kubea-service ClusterIP DNS, got %q", env.Data.TraceIngestURL)
		}
		if env.Data.ProfileIngestURL != "http://kubea-service.default.svc:19191/v1/profiles" {
			t.Fatalf("ProfileIngestURL 应指向 kubea-service ClusterIP DNS, got %q", env.Data.ProfileIngestURL)
		}
	}

	// 2. Applications & ApplicationDetail & ServiceMap
	wApps := doAuthReq(r, http.MethodGet, "/api/k8s/apm/applications?cluster=TST-1&refresh=1", admin, nil)
	if wApps.Code != http.StatusOK || !strings.Contains(wApps.Body.String(), "checkout-svc") {
		t.Fatalf("GET applications 异常: code=%d body=%s", wApps.Code, wApps.Body.String())
	}

	wBadApp := doAuthReq(r, http.MethodGet, "/api/k8s/apm/application?cluster=TST-1", admin, nil)
	if wBadApp.Code != http.StatusBadRequest {
		t.Fatalf("缺失 app_id 应返回 400, got %d", wBadApp.Code)
	}
	wTraversal := doAuthReq(r, http.MethodGet, "/api/k8s/apm/application?cluster=TST-1&app_id=../etc/passwd", admin, nil)
	if wTraversal.Code != http.StatusBadRequest {
		t.Fatalf("非法 app_id 应返回 400, got %d", wTraversal.Code)
	}
	wDetail := doAuthReq(r, http.MethodGet, "/api/k8s/apm/application?cluster=TST-1&app_id=TST-1:prod:Deployment:checkout-svc", admin, nil)
	if wDetail.Code != http.StatusOK {
		t.Fatalf("GET application detail 失败: code=%d body=%s", wDetail.Code, wDetail.Body.String())
	}

	wMap := doAuthReq(r, http.MethodGet, "/api/k8s/apm/map?cluster=TST-1", admin, nil)
	if wMap.Code != http.StatusOK || !strings.Contains(wMap.Body.String(), "checkout-svc") {
		t.Fatalf("GET map 失败: code=%d body=%s", wMap.Code, wMap.Body.String())
	}

	// 3. Traces overview / list / detail / application tracing / application profiling
	wOv := doAuthReq(r, http.MethodGet, "/api/k8s/apm/traces/overview?cluster=TST-1&source=otel", admin, nil)
	if wOv.Code != http.StatusOK {
		t.Fatalf("GET traces/overview 失败: code=%d body=%s", wOv.Code, wOv.Body.String())
	}
	wList := doAuthReq(r, http.MethodGet, "/api/k8s/apm/traces/list?cluster=TST-1&source=otel&sort=duration_desc&page=1&page_size=20", admin, nil)
	if wList.Code != http.StatusOK || !strings.Contains(wList.Body.String(), "0123456789abcdef0123456789abcdef") {
		t.Fatalf("GET traces/list 失败: code=%d body=%s", wList.Code, wList.Body.String())
	}
	wBadTrace := doAuthReq(r, http.MethodGet, "/api/k8s/apm/traces/detail?cluster=TST-1&trace_id=bad%27%3BDROP", admin, nil)
	if wBadTrace.Code != http.StatusBadRequest {
		t.Fatalf("非法 trace_id 应返回 400, got %d", wBadTrace.Code)
	}
	wTrace := doAuthReq(r, http.MethodGet, "/api/k8s/apm/traces/detail?cluster=TST-1&trace_id=0123456789abcdef0123456789abcdef", admin, nil)
	if wTrace.Code != http.StatusOK || !strings.Contains(wTrace.Body.String(), "POST /checkout") {
		t.Fatalf("GET traces/detail 失败: code=%d body=%s", wTrace.Code, wTrace.Body.String())
	}

	wAppTr := doAuthReq(r, http.MethodGet, "/api/k8s/apm/application/tracing?cluster=TST-1&app_id=TST-1:prod:Deployment:checkout-svc&source=ebpf", admin, nil)
	if wAppTr.Code != http.StatusOK {
		t.Fatalf("GET application/tracing 失败: code=%d body=%s", wAppTr.Code, wAppTr.Body.String())
	}
	wProf := doAuthReq(r, http.MethodGet, "/api/k8s/apm/application/profiling?cluster=TST-1&app_id=TST-1:prod:Deployment:checkout-svc&diff=true&zoom_from=1700000000000&zoom_to=1700000300000", admin, nil)
	if wProf.Code != http.StatusOK {
		t.Fatalf("GET application/profiling 失败: code=%d body=%s", wProf.Code, wProf.Body.String())
	}
	wBadProf := doAuthReq(r, http.MethodGet, "/api/k8s/apm/application/profiling?cluster=TST-1&app_id=TST-1:prod:Deployment:checkout-svc&zoom_from=abc", admin, nil)
	if wBadProf.Code != http.StatusBadRequest {
		t.Fatalf("非法 zoom_from 应返回 400, got %d", wBadProf.Code)
	}

	// 4. 主端口 `/api/v1/profiles` 与 `/api/v1/traces` 令牌防护校验
	pprofBytes := buildMinimalPprofForCtrlTest()
	wNoAuthProf := doAuthReq(r, http.MethodPost, "/api/v1/profiles?service.name=checkout-svc", "", pprofBytes)
	if wNoAuthProf.Code != http.StatusUnauthorized {
		t.Fatalf("无令牌上报 /api/v1/profiles 应返回 401, got %d", wNoAuthProf.Code)
	}
	wAuthProf := doAuthReq(r, http.MethodPost, "/api/v1/profiles?service.name=checkout-svc&cluster=TST-1", "secret-collector-tok", pprofBytes)
	if wAuthProf.Code != http.StatusOK || !strings.Contains(wAuthProf.Body.String(), `"ingestedSamples":1`) {
		t.Fatalf("合法 collector_token 上报 /api/v1/profiles 失败: code=%d body=%s", wAuthProf.Code, wAuthProf.Body.String())
	}

	otlpJSON := []byte(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"checkout-svc"}}]},"scopeSpans":[{"spans":[{"traceId":"0123456789abcdef0123456789abcdef","spanId":"0123456789abcdef","name":"POST /checkout","kind":2,"startTimeUnixNano":"1700000000000000000","endTimeUnixNano":"1700000000010000000"}]}]}]}`)
	wNoAuthTr := doAuthReq(r, http.MethodPost, "/api/v1/traces?cluster=TST-1", "", otlpJSON)
	if wNoAuthTr.Code != http.StatusUnauthorized {
		t.Fatalf("无令牌上报 /api/v1/traces 应返回 401, got %d", wNoAuthTr.Code)
	}
	wAuthTr := doAuthReq(r, http.MethodPost, "/api/v1/traces?cluster=TST-1", "secret-collector-tok", otlpJSON)
	if wAuthTr.Code != http.StatusOK || strings.TrimSpace(wAuthTr.Body.String()) != "{}" {
		t.Fatalf("合法 collector_token 上报 /api/v1/traces 失败: code=%d body=%s", wAuthTr.Code, wAuthTr.Body.String())
	}
}

func TestNativeApmSettingsAndReadonlyBoundary(t *testing.T) {
	r := setupNativeApmTestRouter(t)
	admin := config.AdminToken
	readonly := config.ReadonlyToken()

	// 管理员保存带密码的 ClickHouse 覆盖配置
	putBody := []byte(`{"scope":"default","metricsEndpoint":"http://prom.mock:9090","clickhouseAddr":"127.0.0.1:9000","clickhouseDatabase":"default","clickhouseUser":"default","clickhousePassword":"my-super-secret-password"}`)
	wPut := doAuthReq(r, http.MethodPut, "/api/k8s/apm/settings?cluster=TST-1", admin, putBody)
	if wPut.Code != http.StatusOK {
		t.Fatalf("管理员 PUT settings 失败: code=%d body=%s", wPut.Code, wPut.Body.String())
	}
	if strings.Contains(wPut.Body.String(), "my-super-secret-password") {
		t.Fatal("settings 响应泄露了 ClickHouse 明文密码！")
	}
	if !strings.Contains(wPut.Body.String(), `"passwordSet":true`) {
		t.Fatalf("settings 响应应标识 passwordSet=true: %s", wPut.Body.String())
	}

	// 只读账号可正常 GET 状态、设置脱敏视图与拓扑，但写接口一律 403
	wRoGet := doAuthReq(r, http.MethodGet, "/api/k8s/apm/settings?cluster=TST-1", readonly, nil)
	if wRoGet.Code != http.StatusOK || strings.Contains(wRoGet.Body.String(), "my-super-secret-password") {
		t.Fatalf("只读账号 GET settings 失败或泄露密码: code=%d body=%s", wRoGet.Code, wRoGet.Body.String())
	}
	wRoPut := doAuthReq(r, http.MethodPut, "/api/k8s/apm/settings", readonly, putBody)
	if wRoPut.Code != http.StatusForbidden {
		t.Fatalf("只读账号 PUT settings 应返回 403, got %d", wRoPut.Code)
	}
	wRoTest := doAuthReq(r, http.MethodPost, "/api/k8s/apm/settings/test", readonly, []byte(`{"scope":"default"}`))
	if wRoTest.Code != http.StatusForbidden {
		t.Fatalf("只读账号 POST settings/test 应返回 403, got %d", wRoTest.Code)
	}
	wRoDel := doAuthReq(r, http.MethodDelete, "/api/k8s/apm/settings?scope=default", readonly, nil)
	if wRoDel.Code != http.StatusForbidden {
		t.Fatalf("只读账号 DELETE settings 应返回 403, got %d", wRoDel.Code)
	}

	// 管理员测试与清除
	wTest := doAuthReq(r, http.MethodPost, "/api/k8s/apm/settings/test", admin, []byte(`{"scope":"default"}`))
	if wTest.Code != http.StatusOK {
		t.Fatalf("管理员 POST settings/test 失败: code=%d body=%s", wTest.Code, wTest.Body.String())
	}
	wDel := doAuthReq(r, http.MethodDelete, "/api/k8s/apm/settings?scope=default", admin, nil)
	if wDel.Code != http.StatusOK {
		t.Fatalf("管理员 DELETE settings 失败: code=%d body=%s", wDel.Code, wDel.Body.String())
	}
}
