package controller

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func setupTestLogExplorer(t *testing.T, handler http.HandlerFunc) (*gin.Engine, string, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	oldAdminToken := config.AdminToken
	config.AdminToken = "explorer-admin-token"
	t.Cleanup(func() { config.AdminToken = oldAdminToken })

	vlogSrv := httptest.NewServer(handler)
	t.Cleanup(vlogSrv.Close)

	savedUnified := service.LogUnified
	savedQuery := service.LogQuery
	savedMgr := LogExplorer.viewsMgr
	t.Cleanup(func() {
		service.LogUnified = savedUnified
		service.LogQuery = savedQuery
		LogExplorer.viewsMgr = savedMgr
		service.GlobalLogSavedViews().SetRuntimeClient(nil)
	})

	service.LogQuery = nil
	service.InitLogUnifiedService(&config.LogOOMAutoDumpConfig{
		ForceBackend: string(service.BackendVLogCluster),
		Backends: config.LogBackendsConfig{
			VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5},
		},
	})

	mgr := service.NewLogSavedViewsManager(filepath.Join(t.TempDir(), "log_saved_views.json"))
	mgr.SetRuntimeClient(fake.NewSimpleClientset())
	LogExplorer.viewsMgr = mgr
	service.GlobalLogSavedViews().SetRuntimeClient(fake.NewSimpleClientset())

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)
	return r, config.AdminToken, config.ReadonlyToken()
}

func defaultTestVLogHandler() http.HandlerFunc {
	now := time.Now().UTC().Truncate(time.Second)
	return func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/select/logsql/query":
			fmt.Fprintf(w, `{"_time":%q,"_msg":"ERROR payment timeout trace_id=4bf92f3577b34da6","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"order-0","kubernetes.container_name":"app","kubernetes.pod_node_name":"worker-1","kubernetes.pod_labels.app":"order","stream":"stderr"}`+"\n", now.Format(time.RFC3339Nano))
		case "/select/logsql/stats_query_range":
			q := r.Form.Get("query")
			metric := map[string]string{}
			if strings.Contains(q, "by (") {
				metric = map[string]string{"kubernetes.pod_labels.app": "order"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "matrix",
					"result":     []any{map[string]any{"metric": metric, "values": [][]any{{now.Unix(), "5"}}}},
				},
			})
		case "/select/logsql/stats_query":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "vector",
					"result":     []any{map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app": "order"}, "value": []any{now.Unix(), "5"}}},
				},
			})
		case "/select/logsql/field_names":
			_, _ = io.WriteString(w, `{"values":[{"value":"kubernetes.pod_namespace","hits":10},{"value":"http.status","hits":5}]}`)
		case "/select/logsql/field_values":
			http.Error(w, "field_values must not be called", http.StatusGone)
		case "/select/logsql/tail":
			fmt.Fprintf(w, `{"_time":%q,"_msg":"tail live line","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"order-0","kubernetes.container_name":"app","kubernetes.pod_labels.app":"order","stream":"stdout"}`+"\n", now.Format(time.RFC3339Nano))
		default:
			http.NotFound(w, r)
		}
	}
}

func doExplorerReq(r http.Handler, method, target, token string, body any) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestLogExplorer_TokenAuthAndReadonlyBoundaries(t *testing.T) {
	r, _, roToken := setupTestLogExplorer(t, defaultTestVLogHandler())
	// 覆盖默认 GlobalLogSavedViews() 路径验证只读 GET
	LogExplorer.viewsMgr = nil

	getRoutes := []string{
		"/api/k8s/logs/meta",
		"/api/k8s/logs/unified/query?q=status:error",
		"/api/k8s/logs/unified/histogram?buckets=12",
		"/api/k8s/logs/unified/facets?limit=5",
		"/api/k8s/logs/unified/fields?field=service",
		"/api/k8s/logs/unified/patterns?sample_limit=50&max_patterns=10",
		"/api/k8s/logs/unified/analytics?group_by=service,status",
		"/api/k8s/logs/views",
	}
	for _, path := range getRoutes {
		if rec := doExplorerReq(r, http.MethodGet, path, "", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated GET %s status=%d, want 401", path, rec.Code)
		}
		rec := doExplorerReq(r, http.MethodGet, path, roToken, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("readonly GET %s status=%d, want 200 (body=%s)", path, rec.Code, rec.Body.String())
		}
	}

	writeCases := []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/api/k8s/logs/nlq", map[string]any{"prompt": "查错误日志"}},
		{http.MethodPost, "/api/k8s/logs/summarize", map[string]any{"q": "status:error"}},
		{http.MethodPost, "/api/k8s/logs/views", map[string]any{"name": "readonly-attempt", "query": "status:error"}},
		{http.MethodPut, "/api/k8s/logs/views/v1", map[string]any{"name": "readonly-attempt", "query": "status:error"}},
		{http.MethodDelete, "/api/k8s/logs/views/v1", nil},
	}
	for _, tc := range writeCases {
		if rec := doExplorerReq(r, tc.method, tc.path, "", tc.body); rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s %s status=%d, want 401", tc.method, tc.path, rec.Code)
		}
		rec := doExplorerReq(r, tc.method, tc.path, roToken, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("readonly %s %s status=%d, want 403 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestLogExplorer_QueryValidationAnalyticsParamsAndNonNilSlices(t *testing.T) {
	emptyHandler := func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/select/logsql/query":
			w.WriteHeader(http.StatusOK)
		case "/select/logsql/stats_query_range":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": []any{}}})
		case "/select/logsql/stats_query":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": []any{}}})
		case "/select/logsql/field_names":
			_, _ = io.WriteString(w, `{"values":[]}`)
		case "/select/logsql/field_values":
			http.Error(w, "field_values must not be called", http.StatusGone)
		}
	}
	r, adminToken, _ := setupTestLogExplorer(t, emptyHandler)

	// 1. 非法 DSL 返回 400
	badQ := url.QueryEscape(`("unclosed`)
	for _, path := range []string{
		"/api/k8s/logs/unified/query?q=" + badQ,
		"/api/k8s/logs/unified/histogram?q=" + badQ,
		"/api/k8s/logs/unified/facets?q=" + badQ,
		"/api/k8s/logs/unified/fields?q=" + badQ,
		"/api/k8s/logs/unified/patterns?q=" + badQ,
		"/api/k8s/logs/unified/analytics?q=" + badQ,
	} {
		rec := doExplorerReq(r, http.MethodGet, path, adminToken, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid DSL %s status=%d, want 400 (body=%s)", path, rec.Code, rec.Body.String())
		}
	}

	// 非法 start / keyword_expr / excludes 参数返回 400
	if rec := doExplorerReq(r, http.MethodGet, "/api/k8s/logs/unified/query?start=not-a-time", adminToken, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid start status=%d, want 400", rec.Code)
	}
	if rec := doExplorerReq(r, http.MethodGet, "/api/k8s/logs/unified/query?keyword_expr=bad-json", adminToken, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid keyword_expr status=%d, want 400", rec.Code)
	}

	// 2. group_by 同时支持 CSV (group_by=service,status) 与重复参数 (group_by=service&group_by=status)
	for _, target := range []string{
		"/api/k8s/logs/unified/analytics?chart_type=table&group_by=service,status",
		"/api/k8s/logs/unified/analytics?chart_type=table&group_by=service&group_by=status",
	} {
		rec := doExplorerReq(r, http.MethodGet, target, adminToken, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d (body=%s)", target, rec.Code, rec.Body.String())
		}
		var env struct {
			Data service.UnifiedAnalyticsResponse `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if len(env.Data.GroupBy) != 2 || env.Data.GroupBy[0] != "service" || env.Data.GroupBy[1] != "status" {
			t.Fatalf("%s parsed group_by=%v, want [service status]", target, env.Data.GroupBy)
		}
	}

	// 3. 空结果场景下所有切片字段均非 nil（序列化不得包含 :null）
	for _, path := range []string{
		"/api/k8s/logs/unified/query?excludes=" + url.QueryEscape(`["health"]`),
		"/api/k8s/logs/unified/histogram",
		"/api/k8s/logs/unified/facets",
		"/api/k8s/logs/unified/fields?field=service",
		"/api/k8s/logs/unified/patterns",
		"/api/k8s/logs/unified/analytics",
		"/api/k8s/logs/views",
	} {
		rec := doExplorerReq(r, http.MethodGet, path, adminToken, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d (body=%s)", path, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), ":null") {
			t.Fatalf("GET %s returned null slice in JSON: %s", path, rec.Body.String())
		}
	}

	// 4. service.LogUnified == nil 时返回 500
	savedUnified := service.LogUnified
	service.LogUnified = nil
	t.Cleanup(func() { service.LogUnified = savedUnified })
	if rec := doExplorerReq(r, http.MethodGet, "/api/k8s/logs/meta", adminToken, nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("nil LogUnified status=%d, want 500", rec.Code)
	}
}

func TestLogExplorer_NLQAndSummarize(t *testing.T) {
	r, adminToken, _ := setupTestLogExplorer(t, defaultTestVLogHandler())
	savedAgent := service.Agent
	t.Cleanup(func() { service.Agent = savedAgent })

	// 1. 未配置 LLM 凭据 -> 503
	service.Agent = nil
	if rec := doExplorerReq(r, http.MethodPost, "/api/k8s/logs/nlq", adminToken, map[string]any{"prompt": "查近1小时报错"}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing creds /nlq status=%d, want 503 (body=%s)", rec.Code, rec.Body.String())
	}
	if rec := doExplorerReq(r, http.MethodPost, "/api/k8s/logs/summarize", adminToken, map[string]any{"q": "status:error"}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing creds /summarize status=%d, want 503 (body=%s)", rec.Code, rec.Body.String())
	}

	// 2. 配置假 Anthropic /v1/messages 服务验证完整 200 闭环与参数校验 400
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		text := `{"query":"status:error","explanation":"筛选全集群错误日志","time_range":{"preset":"1h"},"view_mode":"list"}`
		if len(body.Messages) > 0 && strings.Contains(body.Messages[0].Content, "代表性日志组") {
			text = `{"summary":"order 服务出现超时异常。","suggestions":["检查下游支付连接池"],"deep_dive_prompt":"排查 order 服务超时"}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content": []map[string]string{{"type": "text", "text": text}},
		})
	}))
	t.Cleanup(llmSrv.Close)

	store, err := service.NewAgentProviderStore(filepath.Join(t.TempDir(), "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Create(service.AgentProvider{
		Name:      "MockAnthropic",
		Template:  service.AgentTemplateCustom,
		BaseURL:   llmSrv.URL,
		AuthStyle: service.AgentAuthAPIKey,
		APIKey:    "sk-explorer-test",
		Models:    []service.AgentModel{{ID: "mock-model", Label: "Mock", ContextWindow: 65536}},
	})
	if err != nil {
		t.Fatal(err)
	}
	service.Agent = &service.AgentService{Providers: store}

	if rec := doExplorerReq(r, http.MethodPost, "/api/k8s/logs/nlq", adminToken, map[string]any{"prompt": "   "}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty prompt /nlq status=%d, want 400", rec.Code)
	}
	if rec := doExplorerReq(r, http.MethodPost, "/api/k8s/logs/summarize", adminToken, map[string]any{"q": `("unclosed`}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid DSL /summarize status=%d, want 400", rec.Code)
	}

	nlqRec := doExplorerReq(r, http.MethodPost, "/api/k8s/logs/nlq", adminToken, map[string]any{"prompt": "查近1小时报错"})
	if nlqRec.Code != http.StatusOK || strings.Contains(nlqRec.Body.String(), ":null") {
		t.Fatalf("POST /nlq status=%d body=%s", nlqRec.Code, nlqRec.Body.String())
	}

	sumRec := doExplorerReq(r, http.MethodPost, "/api/k8s/logs/summarize", adminToken, map[string]any{"q": "service:order"})
	if sumRec.Code != http.StatusOK || strings.Contains(sumRec.Body.String(), ":null") || !strings.Contains(sumRec.Body.String(), "order 服务出现超时异常") {
		t.Fatalf("POST /summarize status=%d body=%s", sumRec.Code, sumRec.Body.String())
	}
}

func TestLogExplorer_SavedViewsCRUDImmutableAndPersistenceError(t *testing.T) {
	r, adminToken, _ := setupTestLogExplorer(t, defaultTestVLogHandler())

	// 1. 创建 -> 更新 -> 列表 -> 删除
	createRec := doExplorerReq(r, http.MethodPost, "/api/k8s/logs/views", adminToken, map[string]any{
		"name": "订单异常视图", "query": "service:order status:error", "time_range": "1h", "view_mode": "list", "columns": []string{"service", "pod"},
	})
	if createRec.Code != http.StatusOK {
		t.Fatalf("CreateView status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var createEnv struct {
		Data struct {
			View service.LogSavedView `json:"view"`
		} `json:"data"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &createEnv); err != nil {
		t.Fatal(err)
	}
	id := createEnv.Data.View.ID
	if id == "" || createEnv.Data.View.Builtin {
		t.Fatalf("unexpected created view: %+v", createEnv.Data.View)
	}

	if rec := doExplorerReq(r, http.MethodPut, "/api/k8s/logs/views/"+id, adminToken, map[string]any{
		"name": "订单模式视图", "query": "service:order", "time_range": "6h", "view_mode": "patterns",
	}); rec.Code != http.StatusOK {
		t.Fatalf("UpdateView status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. 内置视图不可修改/删除/ID 冲突 -> 403；不存在 -> 404；参数不合法 -> 400
	if rec := doExplorerReq(r, http.MethodPut, "/api/k8s/logs/views/builtin-errors-15m", adminToken, map[string]any{"name": "hack", "query": "x"}); rec.Code != http.StatusForbidden {
		t.Fatalf("UpdateView builtin status=%d, want 403", rec.Code)
	}
	if rec := doExplorerReq(r, http.MethodDelete, "/api/k8s/logs/views/builtin-errors-15m", adminToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("DeleteView builtin status=%d, want 403", rec.Code)
	}
	if rec := doExplorerReq(r, http.MethodPost, "/api/k8s/logs/views", adminToken, map[string]any{"id": "builtin-custom", "name": "hack", "query": "x"}); rec.Code != http.StatusForbidden {
		t.Fatalf("CreateView builtin id conflict status=%d, want 403", rec.Code)
	}
	if rec := doExplorerReq(r, http.MethodPut, "/api/k8s/logs/views/not-exist", adminToken, map[string]any{"name": "x", "query": "x"}); rec.Code != http.StatusNotFound {
		t.Fatalf("UpdateView missing status=%d, want 404", rec.Code)
	}
	if rec := doExplorerReq(r, http.MethodDelete, "/api/k8s/logs/views/not-exist", adminToken, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("DeleteView missing status=%d, want 404", rec.Code)
	}
	if rec := doExplorerReq(r, http.MethodPost, "/api/k8s/logs/views", adminToken, map[string]any{"name": "   "}); rec.Code != http.StatusBadRequest {
		t.Fatalf("CreateView invalid name status=%d, want 400", rec.Code)
	}

	if rec := doExplorerReq(r, http.MethodDelete, "/api/k8s/logs/views/"+id, adminToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("DeleteView status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. ConfigMap 持久化失败 -> 500
	failClient := fake.NewSimpleClientset()
	failClient.PrependReactor("create", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "kubea-runtime-state", errors.New("forbidden"))
	})
	failMgr := service.NewLogSavedViewsManager(filepath.Join(t.TempDir(), "fail_views.json"))
	failMgr.SetRuntimeClient(failClient)
	LogExplorer.viewsMgr = failMgr

	if rec := doExplorerReq(r, http.MethodPost, "/api/k8s/logs/views", adminToken, map[string]any{"name": "持久化失败测试", "query": "status:error"}); rec.Code != http.StatusInternalServerError {
		t.Fatalf("ConfigMap persistence failure status=%d, want 500 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestLogExplorer_TailWS(t *testing.T) {
	r, _, roToken := setupTestLogExplorer(t, defaultTestVLogHandler())
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	// 1. 无 token 握手被 TokenAuth 拒绝 (401)
	_, resp, err := websocket.DefaultDialer.Dial(wsBase+"/ws/logs/tail?q=ns:prod", nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated WS dial resp=%+v err=%v, want 401", resp, err)
	}

	// 2. 携带 ?token=<readonly> 建连成功并接收 status + entries JSON 帧及正常 Close(1000)
	conn, resp, err := websocket.DefaultDialer.Dial(wsBase+"/ws/logs/tail?q="+url.QueryEscape("ns:prod")+"&tail_lines=50&token="+url.QueryEscape(roToken), nil)
	if err != nil {
		t.Fatalf("readonly WS dial failed: err=%v resp=%+v", err, resp)
	}
	defer conn.Close()

	var frames []service.LogTailFrame
	var closeErr error
	for {
		_, payload, rErr := conn.ReadMessage()
		if rErr != nil {
			closeErr = rErr
			break
		}
		var f service.LogTailFrame
		if uErr := json.Unmarshal(payload, &f); uErr != nil {
			t.Fatalf("invalid WS JSON frame %q: %v", string(payload), uErr)
		}
		frames = append(frames, f)
	}
	if len(frames) < 2 || frames[0].Type != service.LogTailTypeStatus || frames[0].Mode != service.LogTailModeVLogTail {
		t.Fatalf("expected status vlog_tail first, got frames=%+v", frames)
	}
	if frames[1].Type != service.LogTailTypeEntries || len(frames[1].Entries) != 1 || frames[1].Entries[0].Message != "tail live line" {
		t.Fatalf("expected entries frame with tail live line, got frames=%+v", frames)
	}
	if !websocket.IsCloseError(closeErr, websocket.CloseNormalClosure) {
		t.Fatalf("expected CloseNormalClosure (1000), got %v", closeErr)
	}

	// 3. 非法 DSL 推送 error 帧
	errConn, _, err := websocket.DefaultDialer.Dial(wsBase+"/ws/logs/tail?q="+url.QueryEscape(`("unclosed`)+"&token="+url.QueryEscape(roToken), nil)
	if err != nil {
		t.Fatalf("WS dial for invalid DSL failed: %v", err)
	}
	defer errConn.Close()
	_, payload, rErr := errConn.ReadMessage()
	if rErr != nil {
		t.Fatalf("expected error frame before close, got read err=%v", rErr)
	}
	var errFrame service.LogTailFrame
	if err := json.Unmarshal(payload, &errFrame); err != nil || errFrame.Type != service.LogTailTypeError || errFrame.Message == "" {
		t.Fatalf("expected error frame, got %q (err=%v)", string(payload), err)
	}
}

func TestLogExplorer_PlatformAuditClassification(t *testing.T) {
	for _, p := range []string{"/api/k8s/logs/nlq", "/api/k8s/logs/summarize"} {
		if _, _, _, _, ok := service.ClassifyAuditRequest(http.MethodPost, p, nil, []byte(`{}`)); ok {
			t.Fatalf("POST %s should be excluded from platform audit", p)
		}
	}

	act, kind, _, name, ok := service.ClassifyAuditRequestWithRoute(
		http.MethodPost, "/api/k8s/logs/views", "/api/k8s/logs/views", nil, []byte(`{"name":"异常视图"}`),
	)
	if !ok || act != "创建日志保存视图" || kind != "LogSavedView" || name != "异常视图" {
		t.Fatalf("unexpected create view audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}

	act, kind, _, name, ok = service.ClassifyAuditRequestWithRoute(
		http.MethodPut, "/api/k8s/logs/views/:id", "/api/k8s/logs/views/view-12", nil, nil,
	)
	if !ok || act != "更新日志保存视图" || kind != "LogSavedView" || name != "view-12" {
		t.Fatalf("unexpected update view audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}

	act, kind, _, name, ok = service.ClassifyAuditRequestWithRoute(
		http.MethodDelete, "/api/k8s/logs/views/:id", "/api/k8s/logs/views/view-12", nil, nil,
	)
	if !ok || act != "删除日志保存视图" || kind != "LogSavedView" || name != "view-12" {
		t.Fatalf("unexpected delete view audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}

	act, kind, _, _, ok = service.ClassifyAuditRequest(
		http.MethodDelete, "/api/k8s/logs/views/view-99", nil, nil,
	)
	if !ok || act != "删除日志保存视图" || kind != "LogSavedView" {
		t.Fatalf("unexpected fallback delete view audit: ok=%v act=%q kind=%q", ok, act, kind)
	}

	act, kind, _, name, ok = service.ClassifyAuditRequestWithRoute(
		http.MethodGet, "/api/k8s/logs/export", "/api/k8s/logs/export",
		url.Values{"cluster": {"prod"}, "format": {"csv"}, "filename": {"crm-err.csv"}}, nil,
	)
	if !ok || act != "导出统一日志" || kind != "LogExport" || name != "crm-err.csv" {
		t.Fatalf("unexpected export audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}
}

func TestLogExplorer_ExportLogsAuthValidationCorsAndFormats(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	vlogHandler := func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.URL.Path != "/select/logsql/query" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"_time":%q,"_msg":"ERROR db timeout","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"order-0","kubernetes.container_name":"app","kubernetes.pod_labels.app":"order","stream":"stderr"}`+"\n", now.Add(-2*time.Second).Format(time.RFC3339Nano))
		fmt.Fprintf(w, `{"_time":%q,"_msg":"INFO order ok","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"order-0","kubernetes.container_name":"app","kubernetes.pod_labels.app":"order","stream":"stdout"}`+"\n", now.Add(-1*time.Second).Format(time.RFC3339Nano))
	}
	_, adminToken, roToken := setupTestLogExplorer(t, vlogHandler)

	// Mount middle.Cors() to verify Content-Type explicitly overrides Cors default application/json!
	r := gin.New()
	r.Use(middle.Cors(), middle.TokenAuth())
	Router.InitApiRouter(r)

	// 1. Unauthenticated -> 401; readonly -> 200 (log.read)
	if rec := doExplorerReq(r, http.MethodGet, "/api/k8s/logs/export", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated export status=%d, want 401", rec.Code)
	}
	recRO := doExplorerReq(r, http.MethodGet, "/api/k8s/logs/export?format=txt&filename=ro-check", roToken, nil)
	if recRO.Code != http.StatusOK {
		t.Fatalf("readonly export status=%d, want 200 (body=%s)", recRO.Code, recRO.Body.String())
	}
	if ct := recRO.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatalf("txt Content-Type=%q, want text/plain; charset=utf-8", ct)
	}
	if cd := recRO.Header().Get("Content-Disposition"); !strings.Contains(cd, `filename="ro-check.txt"`) {
		t.Fatalf("Content-Disposition=%q, want ro-check.txt", cd)
	}

	// 2. Invalid params rejected BEFORE HTTP 200 headers
	badPaths := []string{
		"/api/k8s/logs/export?format=xlsx",
		"/api/k8s/logs/export?order=sideways",
		"/api/k8s/logs/export?limit=-10",
		"/api/k8s/logs/export?q=" + url.QueryEscape(`("unclosed`),
		"/api/k8s/logs/export?start=" + url.QueryEscape(now.Format(time.RFC3339)) + "&end=" + url.QueryEscape(now.Add(-time.Minute).Format(time.RFC3339)),
	}
	for _, bp := range badPaths {
		rec := doExplorerReq(r, http.MethodGet, bp, adminToken, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad export %s status=%d, want 400 (body=%s)", bp, rec.Code, rec.Body.String())
		}
		if cd := rec.Header().Get("Content-Disposition"); cd != "" {
			t.Fatalf("bad export %s must not emit Content-Disposition header, got %q", bp, cd)
		}
	}

	// 3. CSV format with BOM + CORS override
	recCSV := doExplorerReq(r, http.MethodGet, "/api/k8s/logs/export?format=csv&limit=1&order=desc", adminToken, nil)
	if recCSV.Code != http.StatusOK || recCSV.Header().Get("Content-Type") != "text/csv; charset=utf-8" {
		t.Fatalf("csv export status=%d ct=%q", recCSV.Code, recCSV.Header().Get("Content-Type"))
	}
	if !bytes.HasPrefix(recCSV.Body.Bytes(), []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("csv response missing UTF-8 BOM")
	}
	if !strings.Contains(recCSV.Body.String(), "INFO order ok") || !strings.Contains(recCSV.Body.String(), "已达到条数上限") {
		t.Fatalf("csv body missing expected desc row or truncation notice:\n%s", recCSV.Body.String())
	}

	// 4. JSONL format + CORS override
	recJSONL := doExplorerReq(r, http.MethodGet, "/api/k8s/logs/export?format=jsonl", adminToken, nil)
	if recJSONL.Code != http.StatusOK || recJSONL.Header().Get("Content-Type") != "application/x-ndjson; charset=utf-8" {
		t.Fatalf("jsonl export status=%d ct=%q", recJSONL.Code, recJSONL.Header().Get("Content-Type"))
	}
	if !strings.Contains(recJSONL.Body.String(), `"message":"ERROR db timeout"`) {
		t.Fatalf("jsonl body missing expected message:\n%s", recJSONL.Body.String())
	}

	// 5. Namespace RBAC enforcement (forbidden namespace -> 403)
	// Setup HA principal simulation via context test or AuthorizeAndScopeLogDSL already checked; verify 403 path via gin test engine with injected Principal.
	rbacRouter := gin.New()
	rbacRouter.Use(func(c *gin.Context) {
		p := &store.Principal{
			User: store.UserSummary{ID: "u-ns", Username: "ns-user"},
			ClusterGrants: map[string]*store.ClusterGrant{
				"prod": {
					NamespacePermissions: map[string][]string{
						"allowed-ns": {"log.read"},
					},
				},
			},
		}
		p.Normalize()
		middle.SetPrincipal(c, p)
		c.Next()
	})
	Router.InitApiRouter(rbacRouter)
	rec403 := doExplorerReq(rbacRouter, http.MethodGet, "/api/k8s/logs/export?cluster=prod&q="+url.QueryEscape("ns:secret-ns"), "", nil)
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("unauthorized namespace export status=%d, want 403 (body=%s)", rec403.Code, rec403.Body.String())
	}

	// 6. Sources other than Kubernetes match nothing: the export is empty and the backend is not queried
	savedUnified := service.LogUnified
	t.Cleanup(func() { service.LogUnified = savedUnified })
	var lokiCalls atomic.Int32
	lokiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lokiCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(lokiSrv.Close)
	lokiCfg := &config.LogOOMAutoDumpConfig{
		ForceBackend: string(service.BackendLokiStandalone),
		Backends:     config.LogBackendsConfig{LokiStandalone: config.LogBackendEndpointConfig{Endpoint: lokiSrv.URL, Timeout: 5}},
	}
	service.LogUnified = service.NewLogUnifiedService(service.NewLogBackendResolver(lokiCfg), nil)
	recNoMW := doExplorerReq(r, http.MethodGet, "/api/k8s/logs/export?q=source:middleware&format=jsonl", adminToken, nil)
	if recNoMW.Code != http.StatusOK || strings.Contains(recNoMW.Body.String(), `"message"`) || lokiCalls.Load() != 0 {
		t.Fatalf("middleware export should be empty: status=%d lokiCalls=%d body=%s", recNoMW.Code, lokiCalls.Load(), recNoMW.Body.String())
	}

	// 7. 500 error responses must sanitize raw internal error details
	gin.SetMode(gin.TestMode)
	errRec := httptest.NewRecorder()
	errCtx, _ := gin.CreateTestContext(errRec)
	respondLogExplorerError(errCtx, errors.New("pq: password authentication failed for internal-db:5432"))
	if errRec.Code != http.StatusInternalServerError || strings.Contains(errRec.Body.String(), "pq:") || strings.Contains(errRec.Body.String(), "internal-db") {
		t.Fatalf("500 response leaked raw internal error: code=%d body=%s", errRec.Code, errRec.Body.String())
	}
}

func TestLogExplorer_GetFieldsSearchAndValidation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var seenQueries []string
	var fieldValuesHit bool
	r, adminToken, roToken := setupTestLogExplorer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/select/logsql/field_names":
			_, _ = io.WriteString(w, `{"values":[{"value":"kubernetes.pod_labels.app","hits":10}]}`)
		case "/select/logsql/field_values":
			fieldValuesHit = true
			http.Error(w, "field_values must not be called", http.StatusGone)
		case "/select/logsql/stats_query":
			q := r.Form.Get("query")
			seenQueries = append(seenQueries, q)
			var result []any
			if strings.Contains(q, "stats by (kubernetes.pod_labels.app)") {
				result = []any{map[string]any{"metric": map[string]string{"kubernetes.pod_labels.app": "web-ism-api"}, "value": []any{now.Unix(), "15"}}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data":   map[string]any{"resultType": "vector", "result": result},
			})
		}
	})

	rec := doExplorerReq(r, http.MethodGet, "/api/k8s/logs/unified/fields?field=service&search=web-ism", roToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET fields search status=%d body=%s", rec.Code, rec.Body.String())
	}
	if fieldValuesHit {
		t.Fatal("GET /api/k8s/logs/unified/fields must not call /select/logsql/field_values")
	}
	var env struct {
		Data service.UnifiedFieldsResponse `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Data.Values) != 1 || env.Data.Values[0].Value != "web-ism-api" || env.Data.Values[0].Hits != 15 {
		t.Fatalf("unexpected search response: %+v", env.Data.Values)
	}
	foundCaseInsensitive := false
	for _, q := range seenQueries {
		if strings.Contains(q, `kubernetes.pod_labels.app:~"(?i)web-ism"`) {
			foundCaseInsensitive = true
		}
	}
	if !foundCaseInsensitive {
		t.Fatalf("expected case-insensitive regex in stats_query, got: %v", seenQueries)
	}

	// Regex metacharacters escaped
	seenQueries = nil
	recMeta := doExplorerReq(r, http.MethodGet, "/api/k8s/logs/unified/fields?field=service&search="+url.QueryEscape("foo.bar"), adminToken, nil)
	if recMeta.Code != http.StatusOK {
		t.Fatalf("GET fields regex escape status=%d body=%s", recMeta.Code, recMeta.Body.String())
	}
	foundEscaped := false
	for _, q := range seenQueries {
		if strings.Contains(q, `"(?i)foo\\.bar"`) {
			foundEscaped = true
		}
	}
	if !foundEscaped {
		t.Fatalf("expected escaped regex metacharacter in stats_query, got: %v", seenQueries)
	}

	// >128 runes -> 400
	tooLong := url.QueryEscape(strings.Repeat("a", 129))
	rec400 := doExplorerReq(r, http.MethodGet, "/api/k8s/logs/unified/fields?field=service&search="+tooLong, adminToken, nil)
	if rec400.Code != http.StatusBadRequest {
		t.Fatalf("search > 128 runes status=%d, want 400 (body=%s)", rec400.Code, rec400.Body.String())
	}
}
