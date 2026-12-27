package controller

import (
	"encoding/json"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestNginxAnalyticsRoutes_AuthReadonlyAndDisconnected200(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldToken := config.AdminToken
	config.AdminToken = "test-admin-token"
	t.Cleanup(func() { config.AdminToken = oldToken })

	oldCH := service.ClickHouse
	service.ClickHouse = nil
	t.Cleanup(func() { service.ClickHouse = oldCH })

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	endpoints := []string{
		"/api/k8s/monitor/nginx-analytics/options?time_range=1h",
		"/api/k8s/monitor/nginx-analytics/overview?time_range=6h&step=5m&domain=__EMPTY__",
		"/api/k8s/monitor/nginx-analytics/upstreams?time_range=24h&step=auto",
		"/api/k8s/monitor/nginx-analytics/uris?group_by=top_path&sort_by=p95&limit=50",
		"/api/k8s/monitor/nginx-analytics/clients?status=non2xx",
	}

	// 1. 未认证请求必须返回 401
	for _, ep := range endpoints {
		req := httptest.NewRequest(http.MethodGet, ep, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s without token expected 401, got %d", ep, w.Code)
		}
	}

	// 2. readonly 只读账号访问全部 5 个接口且 ClickHouse == nil 时：
	//    必须返回 HTTP 200 + connected=false + 非空切片（无 ":null"）且不设业务错误码 code
	roHeader := "Bearer " + config.ReadonlyToken()
	for _, ep := range endpoints {
		req := httptest.NewRequest(http.MethodGet, ep, nil)
		req.Header.Set("Authorization", roHeader)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("readonly GET %s expected 200, got %d (%s)", ep, w.Code, w.Body.String())
		}
		body := w.Body.String()
		if strings.Contains(body, ":null") {
			t.Fatalf("GET %s response contains null slice: %s", ep, body)
		}
		var env struct {
			Msg  string         `json:"msg"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal %s failed: %v", ep, err)
		}
		if env.Data["connected"] != false || env.Data["error"] != service.NginxAnalyticsDisconnectedMsg {
			t.Fatalf("GET %s unexpected disconnected data: %+v", ep, env.Data)
		}
	}

	// 3. 非法查询参数返回 400 Bad Request
	badEndpoints := []string{
		"/api/k8s/monitor/nginx-analytics/overview?start=not-a-num",
		"/api/k8s/monitor/nginx-analytics/overview?step=-5",
		"/api/k8s/monitor/nginx-analytics/overview?step=invalid",
		"/api/k8s/monitor/nginx-analytics/uris?limit=0",
	}
	for _, ep := range badEndpoints {
		req := httptest.NewRequest(http.MethodGet, ep, nil)
		req.Header.Set("Authorization", roHeader)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("bad request GET %s expected 400, got %d (%s)", ep, w.Code, w.Body.String())
		}
	}

	// 4. nocache=1 参数绑定验证
	wNoCache := httptest.NewRecorder()
	cNoCache, _ := gin.CreateTestContext(wNoCache)
	cNoCache.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/monitor/nginx-analytics/overview?nocache=1", nil)
	filter, ok := bindNginxAnalyticsFilter(cNoCache)
	if !ok || !filter.NoCache {
		t.Fatalf("expected bindNginxAnalyticsFilter to parse nocache=1, got ok=%v filter=%+v", ok, filter)
	}
}
