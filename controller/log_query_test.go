package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

// 回归：前端日志查询页不携带 cluster 参数（AppContext 恒为 ”），
// /api/k8s/logs/query 必须归一到已注册集群，而不是 400 "cluster 不能为空"。
func TestQueryLogsAcceptsEmptyCluster(t *testing.T) {
	// force backend 跳过版本探测；空 cluster 归一后仍为空也无所谓——force 模式下不使用集群版本
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"_msg":"hello","_time":"2026-09-21T01:00:00.000000000Z","kubernetes.pod_namespace":"vmks","kubernetes.pod_name":"p","kubernetes.container_name":"c","stream":"stdout"}`)
	}))
	t.Cleanup(srv.Close)

	saved := service.LogQuery
	t.Cleanup(func() { service.LogQuery = saved })
	service.InitLogQueryService(&config.LogOOMAutoDumpConfig{
		ForceBackend: "vlog_cluster",
		Backends: config.LogBackendsConfig{
			VLogCluster: config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5},
		},
	})

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/logs/query?namespace=vmks", nil)

	LogQuery.QueryLogs(ctx)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200（body: %s）", rec.Code, rec.Body.String())
	}
	var body struct {
		Msg  string `json:"msg"`
		Data struct {
			Total int `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if body.Data.Total != 1 {
		t.Fatalf("data.total = %d, want 1（body: %s）", body.Data.Total, rec.Body.String())
	}
}

func TestQueryLogs_EmptyReturnsMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		// empty response
	}))
	t.Cleanup(srv.Close)

	saved := service.LogQuery
	t.Cleanup(func() { service.LogQuery = saved })
	service.InitLogQueryService(&config.LogOOMAutoDumpConfig{
		ForceBackend: "vlog_cluster",
		Backends: config.LogBackendsConfig{
			VLogCluster: config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5},
		},
	})

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/logs/query?namespace=vmks", nil)

	LogQuery.QueryLogs(ctx)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200（body: %s）", rec.Code, rec.Body.String())
	}
	var body struct {
		Msg  string `json:"msg"`
		Data struct {
			Total   int                 `json:"total"`
			Message string              `json:"message"`
			Entries []*service.LogEntry `json:"entries"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if body.Msg != "此区间没有日志输出" {
		t.Errorf("msg = %q, want 此区间没有日志输出", body.Msg)
	}
	if body.Data.Message != "此区间没有日志输出" {
		t.Errorf("data.message = %q, want 此区间没有日志输出", body.Data.Message)
	}
	if body.Data.Total != 0 {
		t.Errorf("data.total = %d, want 0", body.Data.Total)
	}
	if body.Data.Entries == nil {
		t.Errorf("data.entries is nil, want empty slice []")
	}
}

func TestQueryLogs_KeywordExprValidationAndContextEndpoints(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"_msg":"anchor line","_time":"2026-11-02T08:00:00.123456789Z","kubernetes.pod_namespace":"vmks","kubernetes.pod_name":"p1","kubernetes.container_name":"c1","app":"mysql","host":"master1","instance":"mysqld","log_type":"error","stream":"stdout"}`)
	}))
	t.Cleanup(srv.Close)

	saved := service.LogQuery
	t.Cleanup(func() { service.LogQuery = saved })
	cfg := &config.LogOOMAutoDumpConfig{
		ForceBackend: "vlog_cluster",
		Backends: config.LogBackendsConfig{
			VLogCluster: config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5},
		},
	}
	service.InitLogQueryService(cfg)

	gin.SetMode(gin.TestMode)

	// 1. 非法正则 keyword_expr（含前端 camelCase matchMode）必须返回 400 Bad Request
	recBad := httptest.NewRecorder()
	ctxBad, _ := gin.CreateTestContext(recBad)
	ctxBad.Request = httptest.NewRequest(http.MethodGet, `/api/k8s/logs/query?namespace=vmks&keyword_expr=%7B%22type%22%3A%22term%22%2C%22value%22%3A%22%5Bunclosed%22%2C%22matchMode%22%3A%22regex%22%7D`, nil)
	LogQuery.QueryLogs(ctxBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid regex status = %d, want 400 (body=%s)", recBad.Code, recBad.Body.String())
	}

	// 1b. 前端实际序列化的多级 AND/OR + camelCase keyword_expr 必须返回 200 OK
	frontendExpr := `{"type":"and","children":[{"type":"or","children":[{"type":"term","value":"ERROR","matchMode":"contains","caseSensitive":true},{"type":"term","value":"anchor line","matchMode":"phrase","caseSensitive":false}]}]}`
	recAndOr := httptest.NewRecorder()
	ctxAndOr, _ := gin.CreateTestContext(recAndOr)
	reqAndOr := httptest.NewRequest(http.MethodGet, "/api/k8s/logs/query", nil)
	qAndOr := reqAndOr.URL.Query()
	qAndOr.Set("namespace", "vmks")
	qAndOr.Set("keyword_expr", frontendExpr)
	qAndOr.Set("excludes", `["health","kube-probe"]`)
	reqAndOr.URL.RawQuery = qAndOr.Encode()
	ctxAndOr.Request = reqAndOr
	LogQuery.QueryLogs(ctxAndOr)
	if recAndOr.Code != http.StatusOK {
		t.Fatalf("frontend AND/OR keyword_expr status = %d, want 200 (body=%s)", recAndOr.Code, recAndOr.Body.String())
	}

	// 2. K8s 上下文接口（同时验证 anchor_msg 兼容及前端契约字段 entries / anchor_index / next_skip_*）
	recK8sCtx := httptest.NewRecorder()
	ctxK8s, _ := gin.CreateTestContext(recK8sCtx)
	ctxK8s.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/logs/context?namespace=vmks&pod=p1&container=c1&anchor_ts=2026-11-02T08:00:00.123456789Z&anchor_msg=anchor+line&before=5&after=5", nil)
	LogQuery.QueryLogContext(ctxK8s)
	if recK8sCtx.Code != http.StatusOK {
		t.Fatalf("K8s context status = %d, want 200 (body=%s)", recK8sCtx.Code, recK8sCtx.Body.String())
	}
	var k8sCtxBody struct {
		Data struct {
			Entries        []service.LogEntry `json:"entries"`
			AnchorIndex    int                `json:"anchor_index"`
			NextSkipBefore int                `json:"next_skip_before"`
			NextSkipAfter  int                `json:"next_skip_after"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recK8sCtx.Body.Bytes(), &k8sCtxBody); err != nil {
		t.Fatalf("unmarshal K8s context response error = %v", err)
	}
	if len(k8sCtxBody.Data.Entries) == 0 || k8sCtxBody.Data.AnchorIndex < 0 || k8sCtxBody.Data.Entries[k8sCtxBody.Data.AnchorIndex].Message != "anchor line" {
		t.Fatalf("unexpected K8s context JSON payload: %+v", k8sCtxBody.Data)
	}
}

func TestQueryLogContext_AnchorOccurrenceDisambiguation(t *testing.T) {
	ts := "2026-11-02T08:00:00.999999999Z"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		for _, msg := range []string{"L0", "DUP", "L2", "L3", "L4", "DUP", "L6"} {
			fmt.Fprintf(w, `{"_time":%q,"_msg":%q,"kubernetes.pod_namespace":"vmks","kubernetes.pod_name":"p1","kubernetes.container_name":"c1","stream":"stdout","app":"mysql","host":"master1","instance":"mysqld","log_type":"error"}`+"\n", ts, msg)
		}
	}))
	t.Cleanup(srv.Close)

	saved := service.LogQuery
	t.Cleanup(func() { service.LogQuery = saved })
	cfg := &config.LogOOMAutoDumpConfig{
		ForceBackend: "vlog_cluster",
		Backends: config.LogBackendsConfig{
			VLogCluster: config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5},
		},
	}
	service.InitLogQueryService(cfg)
	gin.SetMode(gin.TestMode)

	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/logs/context?namespace=vmks&pod=p1&container=c1&anchor_ts="+ts+"&anchor_msg=DUP&anchor_occurrence=1&before=2&after=2", nil)
	LogQuery.QueryLogContext(ctx)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var body struct {
		Data struct {
			Entries     []service.LogEntry `json:"entries"`
			AnchorIndex int                `json:"anchor_index"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal error = %v", err)
	}
	// Expect [L3, L4, DUP(occ=1), L6] -> anchor_index=2, entries[3]="L6"
	if body.Data.AnchorIndex != 2 || len(body.Data.Entries) != 4 || body.Data.Entries[3].Message != "L6" {
		t.Fatalf("unexpected anchor_occurrence=1 result: %+v", body.Data)
	}
}
