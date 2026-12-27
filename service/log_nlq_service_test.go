package service

import (
	"context"
	"encoding/json"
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

	"github.com/yunzck8s/KubeZhiwei/config"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func setupTestDirectLLMProvider(t *testing.T, modelID string) {
	t.Helper()
	savedAgent := Agent
	t.Cleanup(func() { Agent = savedAgent })

	store, err := NewAgentProviderStore(filepath.Join(t.TempDir(), "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Create(AgentProvider{
		Name:      "TestLLM",
		Template:  AgentTemplateDeepseek,
		BaseURL:   "https://llm.example.test/anthropic",
		AuthStyle: AgentAuthAPIKey,
		APIKey:    "sk-nlq-test",
		Models:    []AgentModel{{ID: modelID, Label: modelID, ContextWindow: 65536}},
	})
	if err != nil {
		t.Fatal(err)
	}
	Agent = &AgentService{Providers: store}
}

func TestNLQ_ValidationAndMissingCredentials(t *testing.T) {
	savedK8s, savedAgent := K8s, Agent
	t.Cleanup(func() { K8s, Agent = savedK8s, savedAgent })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}
	Agent = nil

	r := logTestResolver(&config.LogOOMAutoDumpConfig{}, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471)))
	svc := NewLogUnifiedService(r, nil)

	if _, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "   "}); !IsKeywordValidationError(err) {
		t.Fatalf("empty prompt err = %v, want KeywordValidationError", err)
	}
	if _, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: strings.Repeat("查", nlqMaxPromptRunes+1)}); !IsKeywordValidationError(err) {
		t.Fatalf("oversized prompt err = %v, want KeywordValidationError", err)
	}
	if _, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "查报错"}); err == nil || !strings.Contains(err.Error(), "未配置可用的大模型供应商凭据") {
		t.Fatalf("missing creds err = %v", err)
	}
	if _, err := svc.SummarizeErrors(context.Background(), "prod", LogSummarizeRequest{Query: "status:error"}); err == nil || !strings.Contains(err.Error(), "未配置可用的大模型供应商凭据") {
		t.Fatalf("summarize missing creds err = %v", err)
	}
}

func TestNLQ_TranslateRefineAnalyticsAndGroundingCache(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}
	setupTestDirectLLMProvider(t, "deepseek-chat")

	k8sClient := fake.NewSimpleClientset(
		logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "billing"}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "billing", Name: "order-service"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-alpha"}},
	)
	var mwProbeCalls atomic.Int32
	reStatsByField := regexp.MustCompile(`stats by \(([^)]+)\)`)
	mwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mwProbeCalls.Add(1)
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/select/logsql/stats_query":
			q := r.Form.Get("query")
			var result []any
			if m := reStatsByField.FindStringSubmatch(q); len(m) == 2 {
				field := strings.Trim(strings.TrimSpace(m[1]), `"`)
				switch field {
				case "host":
					result = []any{map[string]any{"metric": map[string]string{"host": "mw-node-01"}, "value": []any{time.Now().Unix(), "10"}}}
				case "instance":
					result = []any{map[string]any{"metric": map[string]string{"instance": "redis-6379"}, "value": []any{time.Now().Unix(), "10"}}}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data":   map[string]any{"resultType": "vector", "result": result},
			})
		default:
			http.Error(w, "field_values must not be called", http.StatusGone)
		}
	}))
	defer mwSrv.Close()
	mwVLog, _ := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: mwSrv.URL, Timeout: 5})

	var capturedPrompts []string
	var callIdx atomic.Int32
	swapHTTPTransport(t, agentDirectHTTPClient, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body.Messages) > 0 {
			capturedPrompts = append(capturedPrompts, body.Messages[0].Content)
		}
		idx := callIdx.Add(1)
		var outJSON string
		switch idx {
		case 1:
			outJSON = `{"query":"ns:billing service:order-service status:error","explanation":"筛选 billing 命名空间下 order-service 的错误日志","time_range":{"preset":"1h"},"view_mode":"list"}`
		case 2:
			outJSON = `{"query":"ns:billing service:order-service status:error -service:redis","explanation":"在原条件基础上排除 redis","time_range":{"preset":"24h"},"view_mode":"list"}`
		default:
			outJSON = `{"query":"status:error","explanation":"按服务统计近 1 小时错误 Top 10","time_range":{"preset":"1h"},"view_mode":"analytics","analytics":{"chart_type":"toplist","group_by":["service"],"metric":"count"}}`
		}
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rec).Encode(map[string]any{
			"content": []map[string]string{{"type": "text", "text": outJSON}},
		})
		return rec.Result(), nil
	}))

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: mwSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, k8sClient), mwVLog)

	// 1. Fresh translation + grounding check
	r1, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "查近1小时 billing 命名空间 order-service 报错"})
	if err != nil {
		t.Fatalf("TranslateNLQ #1 failed: %v", err)
	}
	if r1.Query != "ns:billing service:order-service status:error" || r1.TimeRange == nil || r1.TimeRange.Preset != "1h" || r1.ViewMode != "list" || r1.Model != "deepseek-chat" || r1.Warnings == nil {
		t.Fatalf("unexpected r1: %+v", r1)
	}
	if !strings.Contains(capturedPrompts[0], "billing") || !strings.Contains(capturedPrompts[0], "order-service") ||
		!strings.Contains(capturedPrompts[0], "worker-alpha") || !strings.Contains(capturedPrompts[0], "mw-node-01") ||
		!strings.Contains(capturedPrompts[0], "redis-6379") {
		t.Fatalf("grounding missing expected cluster entities:\n%s", capturedPrompts[0])
	}
	if mwProbeCalls.Load() != 2 {
		t.Fatalf("expected 2 initial MW probe calls, got %d", mwProbeCalls.Load())
	}

	// 2. Refine mode + 60s grounding cache hit (zero additional MW probe calls!)
	r2, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{
		Prompt:       "再排除 redis，时间拉长到 24 小时",
		CurrentQuery: r1.Query,
		CurrentRange: "1h",
		CurrentView:  "list",
	})
	if err != nil {
		t.Fatalf("TranslateNLQ #2 failed: %v", err)
	}
	if !strings.Contains(r2.Query, "-service:redis") || r2.TimeRange == nil || r2.TimeRange.Preset != "24h" {
		t.Fatalf("unexpected r2: %+v", r2)
	}
	if !strings.Contains(capturedPrompts[1], r1.Query) {
		t.Fatalf("refine prompt missing current_query: %s", capturedPrompts[1])
	}
	if mwProbeCalls.Load() != 2 {
		t.Fatalf("grounding cache did not hit; mwProbeCalls=%d, want 2", mwProbeCalls.Load())
	}

	// 3. Analytics view-switch intent
	r3, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "按 service 统计近 1 小时错误 Top 10"})
	if err != nil {
		t.Fatalf("TranslateNLQ #3 failed: %v", err)
	}
	if r3.ViewMode != "analytics" || r3.Analytics == nil || r3.Analytics.ChartType != "toplist" || len(r3.Analytics.GroupBy) != 1 || r3.Analytics.GroupBy[0] != "service" {
		t.Fatalf("unexpected analytics intent: %+v", r3)
	}
}

func TestNLQ_ZeroTrustCompileGuardRetryAndFallback(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	savedCaller, savedCreds := nlqDirectLLMCaller, nlqDirectCredsFunc
	t.Cleanup(func() { nlqDirectLLMCaller, nlqDirectCredsFunc = savedCaller, savedCreds })
	nlqDirectCredsFunc = func() []*AgentCredentials {
		return []*AgentCredentials{{ProviderID: "p1", Model: "glm-5[1m]"}}
	}

	r := logTestResolver(&config.LogOOMAutoDumpConfig{}, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471)))
	svc := NewLogUnifiedService(r, nil)

	// Case A: invalid regex on attempt 1 -> LLM fixes on retry 1
	var attempt int
	nlqDirectLLMCaller = func(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
		attempt++
		if attempt == 1 {
			return "```json\n{\"query\":\"service:order /[unclosed/\",\"explanation\":\"bad\"}\n```", nil
		}
		if !strings.Contains(req.UserPrompt, "语法修正要求") {
			t.Fatalf("retry prompt missing validation error feedback: %s", req.UserPrompt)
		}
		return `{"query":"service:order \"timeout\"","explanation":"已修正为精确词组匹配"}`, nil
	}
	resA, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "查 order 超时"})
	if err != nil {
		t.Fatalf("retry recovery failed: %v", err)
	}
	if attempt != 2 || resA.Query != `service:order "timeout"` || len(resA.Warnings) != 0 || resA.Model != "glm-5" {
		t.Fatalf("unexpected retry result: attempts=%d res=%+v", attempt, resA)
	}

	// Case B: still invalid after 1 retry -> deterministic sanitizer downgrade + warning
	attempt = 0
	nlqDirectLLMCaller = func(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
		attempt++
		return `{"query":"ns:prod OR pod:web-0","explanation":"cross facet or"}`, nil
	}
	resB, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "查 prod 或 web-0"})
	if err != nil {
		t.Fatalf("fallback failed: %v", err)
	}
	if attempt != 2 || len(resB.Warnings) == 0 {
		t.Fatalf("expected 2 attempts and fallback warning, got attempts=%d res=%+v", attempt, resB)
	}
	if _, parseErr := ParseUnifiedLogDSL(resB.Query, nil, nil); parseErr != nil {
		t.Fatalf("fallback query %q still fails ParseUnifiedLogDSL: %v", resB.Query, parseErr)
	}
}

func TestSummarize_PrioritizesErrorDeduplicatesAndFallbacks(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	savedCaller, savedCreds := nlqDirectLLMCaller, nlqDirectCredsFunc
	t.Cleanup(func() { nlqDirectLLMCaller, nlqDirectCredsFunc = savedCaller, savedCreds })
	nlqDirectCredsFunc = func() []*AgentCredentials {
		return []*AgentCredentials{{ProviderID: "p1", Model: "deepseek-v4"}}
	}

	now := time.Now().UTC().Truncate(time.Second)
	var seenQueries []string
	var mode string
	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		seenQueries = append(seenQueries, q)
		switch mode {
		case "empty":
			return
		case "no_err_then_info":
			if strings.Contains(q, "OutOfMemoryError") {
				return
			}
			_, _ = io.WriteString(w, fmt.Sprintf(`{"_time":%q,"_msg":"INFO fallback message","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"api-0","kubernetes.pod_labels.app":"api"}`+"\n", now.Format(time.RFC3339Nano)))
		default:
			var lines []string
			for i := 0; i < 12; i++ {
				lines = append(lines, fmt.Sprintf(`{"_time":%q,"_msg":"ERROR 10.0.0.%d OutOfMemoryError req-%d","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"order-0","kubernetes.pod_labels.app":"order"}`,
					now.Add(-time.Duration(i)*time.Second).Format(time.RFC3339Nano), i+1, 100+i))
			}
			lines = append(lines, fmt.Sprintf(`{"_time":%q,"_msg":"ERROR Redis connection refused at 192.168.1.5:6379","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"order-0","kubernetes.pod_labels.app":"order"}`, now.Format(time.RFC3339Nano)))
			_, _ = io.WriteString(w, strings.Join(lines, "\n"))
		}
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))), nil)

	// 1. Prioritizes status:error, deduplicates 12 similar OOM lines into [×12]
	var gotSummaryPrompt string
	nlqDirectLLMCaller = func(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
		gotSummaryPrompt = req.UserPrompt
		return `{"summary":"order 服务存在 OOM 及 Redis 连接失败。","suggestions":["检查 JVM 堆配置","核查 Redis 连通性"],"deep_dive_prompt":"请排查 order 服务 OOM 与 Redis 超时"}`, nil
	}
	res, err := svc.SummarizeErrors(context.Background(), "prod", LogSummarizeRequest{
		Query: "service:order", StartRaw: now.Add(-15 * time.Minute).Format(time.RFC3339), EndRaw: now.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("SummarizeErrors() failed: %v", err)
	}
	if res.AnalyzedCount != 13 || len(res.TopPatterns) != 2 || len(res.Suggestions) != 2 || res.Model != "deepseek-v4" {
		t.Fatalf("unexpected summarize response: %+v", res)
	}
	if !strings.Contains(gotSummaryPrompt, "[×12]") || !strings.Contains(seenQueries[0], "OutOfMemoryError") {
		t.Fatalf("expected deduplication [×12] and prioritized status:error; prompt=%s queries=%v", gotSummaryPrompt, seenQueries)
	}

	// 2. Fallback to general logs when 0 errors + plain-text LLM output fallback
	mode = "no_err_then_info"
	nlqDirectLLMCaller = func(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
		return "当前仅观察到 INFO 级别心跳日志，未发现明显异常。", nil
	}
	res2, err := svc.SummarizeErrors(context.Background(), "prod", LogSummarizeRequest{Query: "ns:prod"})
	if err != nil || res2.AnalyzedCount != 1 || res2.Suggestions == nil || !strings.Contains(res2.Summary, "INFO 级别心跳") {
		t.Fatalf("plain-text / zero-error fallback unexpected: %+v, err=%v", res2, err)
	}

	// 3. Zero logs -> no LLM call & non-nil slices in JSON
	mode = "empty"
	nlqDirectLLMCaller = func(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
		t.Fatal("LLM should not be called when 0 logs match")
		return "", nil
	}
	res3, err := svc.SummarizeErrors(context.Background(), "prod", LogSummarizeRequest{Query: ""})
	if err != nil || res3.AnalyzedCount != 0 {
		t.Fatalf("empty summarize unexpected: %+v, err=%v", res3, err)
	}
	rawJSON, _ := json.Marshal(res3)
	if strings.Contains(string(rawJSON), ":null") {
		t.Fatalf("response contains null slices: %s", rawJSON)
	}
}

func TestNLQ_SanitizesAnalyticsGroupByAndDowngradesInvalidUniq(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	savedCaller, savedCreds := nlqDirectLLMCaller, nlqDirectCredsFunc
	t.Cleanup(func() { nlqDirectLLMCaller, nlqDirectCredsFunc = savedCaller, savedCreds })
	nlqDirectCredsFunc = func() []*AgentCredentials {
		return []*AgentCredentials{{ProviderID: "p1", Model: "deepseek-chat"}}
	}

	r := logTestResolver(&config.LogOOMAutoDumpConfig{}, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471)))
	svc := NewLogUnifiedService(r, nil)

	// 1. Invalid/empty group_by dropped + alias/dot normalized + invalid uniq metric_field downgraded to count with warning
	nlqDirectLLMCaller = func(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
		return `{"query":"status:error","explanation":"统计去重数","view_mode":"analytics","analytics":{"chart_type":"toplist","group_by":["app","  ","bad dim!","http.status","app"],"metric":"uniq","metric_field":"invalid field!"}}`, nil
	}
	res1, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "按服务和状态码统计去重"})
	if err != nil {
		t.Fatalf("TranslateNLQ() error = %v", err)
	}
	if res1.Analytics == nil || res1.Analytics.Metric != "count" || res1.Analytics.MetricField != "" {
		t.Fatalf("expected metric downgraded to count with empty field, got %+v", res1.Analytics)
	}
	if len(res1.Analytics.GroupBy) != 2 || res1.Analytics.GroupBy[0] != "service" || res1.Analytics.GroupBy[1] != "@http.status" {
		t.Fatalf("unexpected sanitized group_by: %+v", res1.Analytics.GroupBy)
	}
	if len(res1.Warnings) == 0 {
		t.Fatalf("expected warning when uniq downgraded to count, got none")
	}

	// 2. Empty metric_field with metric:"uniq" -> downgraded to count with warning
	nlqDirectLLMCaller = func(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
		return `{"query":"status:error","analytics":{"chart_type":"timeseries","group_by":["ns"],"metric":"uniq","metric_field":"   "}}`, nil
	}
	res2, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "按命名空间统计"})
	if err != nil {
		t.Fatalf("TranslateNLQ() error = %v", err)
	}
	if res2.Analytics == nil || res2.Analytics.Metric != "count" || len(res2.Analytics.GroupBy) != 1 || res2.Analytics.GroupBy[0] != "namespace" || len(res2.Warnings) == 0 {
		t.Fatalf("unexpected res2: %+v", res2)
	}

	// 3. Valid metric:"uniq" + valid metric_field -> preserved and normalized with zero warnings
	nlqDirectLLMCaller = func(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
		return `{"query":"status:error","analytics":{"chart_type":"toplist","group_by":["app"],"metric":"uniq","metric_field":"http.status"}}`, nil
	}
	res3, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "按服务统计唯一状态码数"})
	if err != nil {
		t.Fatalf("TranslateNLQ() error = %v", err)
	}
	if res3.Analytics == nil || res3.Analytics.Metric != "uniq" || res3.Analytics.MetricField != "@http.status" || len(res3.Warnings) != 0 {
		t.Fatalf("unexpected res3: %+v", res3)
	}
}

func TestNLQ_ActionableExportSummarizeLiveTailAndValidation(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	savedCaller, savedCreds := nlqDirectLLMCaller, nlqDirectCredsFunc
	t.Cleanup(func() { nlqDirectLLMCaller, nlqDirectCredsFunc = savedCaller, savedCreds })
	nlqDirectCredsFunc = func() []*AgentCredentials {
		return []*AgentCredentials{{ProviderID: "p1", Model: "deepseek-chat"}}
	}

	r := logTestResolver(&config.LogOOMAutoDumpConfig{}, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471)))
	svc := NewLogUnifiedService(r, nil)

	// 1. Export action with custom today RFC3339 range & local/UTC clock grounding
	var seenPrompt string
	nlqDirectLLMCaller = func(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
		seenPrompt = req.UserPrompt
		return `{"query":"ns:app-crm status:error","explanation":"筛选 app-crm 今天错误日志并准备导出 txt","action":"export","time_range":{"preset":"custom","start":"2026-12-07T00:00:00+08:00","end":"2026-12-07T14:00:00+08:00"},"view_mode":"analytics","export":{"format":"TXT","order":"DESC","limit":200000,"filename_hint":"../app/eam-errors"}}`, nil
	}
	resExp, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "下载 app-crm 今天的错误日志，格式 txt"})
	if err != nil {
		t.Fatalf("TranslateNLQ export failed: %v", err)
	}
	if !strings.Contains(seenPrompt, "当前时间: 本地 ") || !strings.Contains(seenPrompt, "UTC ") {
		t.Fatalf("prompt missing local/UTC clock injection: %s", seenPrompt)
	}
	if resExp.Action != "export" || resExp.ViewMode != "list" || resExp.TimeRange == nil || resExp.TimeRange.Preset != "custom" {
		t.Fatalf("unexpected export action response: %+v", resExp)
	}
	if resExp.Export == nil || resExp.Export.Format != "txt" || resExp.Export.Order != "desc" || resExp.Export.Limit != LogExportMaxLimit || strings.Contains(resExp.Export.FilenameHint, "/") || strings.Contains(resExp.Export.FilenameHint, "..") {
		t.Fatalf("unexpected normalized export intent: %+v", resExp.Export)
	}

	// 2. Summarize & live_tail actions
	nlqDirectLLMCaller = func(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
		return `{"query":"status:error","explanation":"总结报错","action":"summarize"}`, nil
	}
	resSum, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "总结错误原因"})
	if err != nil || resSum.Action != "summarize" || resSum.Export != nil {
		t.Fatalf("unexpected summarize response: err=%v res=%+v", err, resSum)
	}

	nlqDirectLLMCaller = func(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
		return `{"query":"service:gateway status:error","explanation":"实时追踪网关错误","action":"live_tail"}`, nil
	}
	resTail, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "实时追踪网关报错"})
	if err != nil || resTail.Action != "live_tail" || resTail.ViewMode != "list" {
		t.Fatalf("unexpected live_tail response: err=%v res=%+v", err, resTail)
	}

	// 3. Unknown action falls back to query with warning; invalid export format falls back to txt with warning
	nlqDirectLLMCaller = func(ctx context.Context, creds *AgentCredentials, req DirectLLMRequest) (string, error) {
		return `{"query":"status:error","action":"delete_all"}`, nil
	}
	resBad, err := svc.TranslateNLQ(context.Background(), "prod", LogNLQRequest{Prompt: "删除日志"})
	if err != nil || resBad.Action != "query" || len(resBad.Warnings) == 0 {
		t.Fatalf("expected fallback to query with warning, got err=%v res=%+v", err, resBad)
	}
}
