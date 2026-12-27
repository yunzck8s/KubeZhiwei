package controller

import (
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestGrafanaRoutesAuthAndReadonlyAccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldToken := config.AdminToken
	config.AdminToken = "test-admin-token"
	t.Cleanup(func() { config.AdminToken = oldToken })

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	paths := []string{
		"/api/k8s/grafana/status?cluster=devtest",
		"/api/k8s/grafana/dashboards?cluster=devtest",
		"/api/k8s/grafana/dashboard?cluster=devtest&uid=demo",
		"/api/k8s/grafana/var-values?cluster=devtest&uid=demo&var=namespace",
		"/api/k8s/grafana/panel-query?cluster=devtest&uid=demo&panel_id=1",
	}

	// 1. 未认证请求一律 401
	for _, p := range paths {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s without token expected 401, got %d", p, w.Code)
		}
	}

	// 2. 只读账号（readonly token）访问全部 5 个只读 GET 端点均不得返回 401/403
	roHeader := "Bearer " + config.ReadonlyToken()
	for _, p := range paths {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("Authorization", roHeader)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
			t.Fatalf("readonly token GET %s must be allowed by TokenAuth, got %d (%s)", p, w.Code, w.Body.String())
		}
	}

	// 3. status 在未连接集群时也应优雅返回 HTTP 200 (available=false)
	{
		req := httptest.NewRequest(http.MethodGet, "/api/k8s/grafana/status?cluster=nonexistent-cluster", nil)
		req.Header.Set("Authorization", roHeader)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/k8s/grafana/status expected 200, got %d (%s)", w.Code, w.Body.String())
		}
	}

	// 4. 参数校验：缺少 uid / 非法 panel_id / 非法 vars JSON 均返回 400
	badCases := []string{
		"/api/k8s/grafana/dashboard?cluster=devtest",
		"/api/k8s/grafana/var-values?cluster=devtest&uid=demo",
		"/api/k8s/grafana/panel-query?cluster=devtest&uid=demo&panel_id=abc",
		"/api/k8s/grafana/panel-query?cluster=devtest&uid=demo&panel_id=1&vars=%7Bbad",
	}
	for _, p := range badCases {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("Authorization", roHeader)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("bad request GET %s expected 400, got %d (%s)", p, w.Code, w.Body.String())
		}
	}
}

func TestParseGrafanaVarsParamsAndUnixSec(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// 兼容 JSON map[string][]string + var-<name> 基底覆盖
	q := url.Values{}
	q.Set("var-cluster", "devtest")
	q.Set("vars", `{"namespace":["default","kube-system"],"pod":["__all__"]}`)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/grafana/panel-query?"+q.Encode(), nil)

	got, err := parseGrafanaVarsParams(ctx)
	if err != nil {
		t.Fatalf("parseGrafanaVarsParams unexpected error: %v", err)
	}
	want := map[string][]string{
		"cluster":   {"devtest"},
		"namespace": {"default", "kube-system"},
		"pod":       {"__all__"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseGrafanaVarsParams = %#v, want %#v", got, want)
	}

	// 兼容单值字符串 JSON 对象 {"node":"10.0.12.101:9100"}
	q2 := url.Values{}
	q2.Set("vars", `{"node":"10.0.12.101:9100","port":9100}`)
	ctx2, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx2.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/grafana/panel-query?"+q2.Encode(), nil)
	got2, err := parseGrafanaVarsParams(ctx2)
	if err != nil {
		t.Fatalf("parseGrafanaVarsParams loose JSON unexpected error: %v", err)
	}
	if !reflect.DeepEqual(got2["node"], []string{"10.0.12.101:9100"}) || !reflect.DeepEqual(got2["port"], []string{"9100"}) {
		t.Fatalf("unexpected loose JSON vars: %#v", got2)
	}

	// 毫秒时间戳自动归一为秒
	sec, err := parseOptionalUnixSec("1700000000123")
	if err != nil || sec != 1700000000 {
		t.Fatalf("parseOptionalUnixSec(ms) = %d, err=%v, want 1700000000", sec, err)
	}

	// nocache 解析：同时支持查询串与 POST JSON body
	ctxQuery, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctxQuery.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/grafana/panel-query?nocache=1", nil)
	if !parseGrafanaNoCache(ctxQuery) {
		t.Fatalf("expected parseGrafanaNoCache(?nocache=1) = true")
	}

	ctxPostBool, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctxPostBool.Request = httptest.NewRequest(http.MethodPost, "/api/k8s/grafana/panel-query", strings.NewReader(`{"nocache":true}`))
	if !parseGrafanaNoCache(ctxPostBool) {
		t.Fatalf("expected parseGrafanaNoCache(POST bool) = true")
	}

	ctxPostStr, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctxPostStr.Request = httptest.NewRequest(http.MethodPost, "/api/k8s/grafana/panel-query", strings.NewReader(`{"nocache":"yes"}`))
	if !parseGrafanaNoCache(ctxPostStr) {
		t.Fatalf("expected parseGrafanaNoCache(POST string) = true")
	}

	ctxFalse, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctxFalse.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/grafana/panel-query?nocache=0", nil)
	if parseGrafanaNoCache(ctxFalse) {
		t.Fatalf("expected parseGrafanaNoCache(?nocache=0) = false")
	}
}
