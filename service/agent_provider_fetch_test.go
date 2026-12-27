package service

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAgentProviderHTTPClientScope(t *testing.T) {
	platformPolicy := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for _, tc := range []struct {
		name         string
		scope        string
		template     string
		wantProxy    bool
		wantRedirect error
	}{
		{"personal", AgentProviderOwnerScopePersonal, AgentTemplateCustom, false, errAgentRedirectBlocked},
		{"personal Ollama", AgentProviderOwnerScopePersonal, AgentTemplateOllama, false, errAgentRedirectBlocked},
		{"platform", AgentProviderOwnerScopePlatform, AgentTemplateCustom, true, http.ErrUseLastResponse},
		{"platform Ollama", AgentProviderOwnerScopePlatform, AgentTemplateOllama, true, http.ErrUseLastResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newAgentHTTPClientForProvider(tc.scope, tc.template, time.Second, platformPolicy)
			transport, ok := client.Transport.(*http.Transport)
			if !ok || (transport.Proxy != nil) != tc.wantProxy || transport.DialContext == nil {
				t.Fatalf("unexpected transport policy for %s", tc.name)
			}
			req := httptest.NewRequest(http.MethodGet, "https://provider.example/v1/models", nil)
			if err := client.CheckRedirect(req, nil); !errors.Is(err, tc.wantRedirect) {
				t.Fatalf("redirect error = %v, want %v", err, tc.wantRedirect)
			}
		})
	}
}

// 记录式上游：按路径返回固定响应，并记录最后一次请求的 path 与认证头
type fetchStub struct {
	srv         *httptest.Server
	lastPath    string
	lastAuth    string
	lastAPIKey  string
	status      int
	contentType string
	body        string
}

func newFetchStub(t *testing.T, body string) *fetchStub {
	t.Helper()
	s := &fetchStub{status: http.StatusOK, contentType: "application/json", body: body}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.lastPath = r.URL.Path
		s.lastAuth = r.Header.Get("Authorization")
		s.lastAPIKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", s.contentType)
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.body))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func TestFetchAgentProviderModelsOllama(t *testing.T) {
	stub := newFetchStub(t, `{"models":[
		{"name":"qwen3-coder:latest","details":{"parameter_size":"30.5B"}},
		{"name":"gpt-oss:20b","details":{}}
	]}`)
	models, err := FetchAgentProviderModels(AgentProvider{
		Template:  AgentTemplateOllama,
		BaseURL:   stub.srv.URL,
		AuthStyle: AgentAuthAuthToken,
		APIKey:    "ollama",
	})
	if err != nil {
		t.Fatalf("拉取失败: %v", err)
	}
	if stub.lastPath != "/api/tags" {
		t.Errorf("请求路径应为 /api/tags，实际: %s", stub.lastPath)
	}
	if stub.lastAuth != "Bearer ollama" {
		t.Errorf("应带上配置的 Bearer 头（兼容前置代理），实际: %q", stub.lastAuth)
	}
	if len(models) != 2 {
		t.Fatalf("应返回 2 个模型，实际: %d", len(models))
	}
	m := models[0]
	if m.ID != "qwen3-coder:latest" || m.Label != "qwen3-coder:latest" {
		t.Errorf("id/label 应取模型 tag: %+v", m)
	}
	if !strings.Contains(m.Note, "30.5B") {
		t.Errorf("参数规模应写入 note: %q", m.Note)
	}
	// 未命中已知表：默认 65536 + [low, medium, high]
	if m.ContextWindow != AgentFetchedModelDefaultContextWindow {
		t.Errorf("未命中已知表应给默认 context_window=%d，实际: %d", AgentFetchedModelDefaultContextWindow, m.ContextWindow)
	}
	if len(m.EffortLevels) != 3 || m.EffortLevels[0] != AgentEffortLow || m.EffortLevels[1] != AgentEffortMedium || m.EffortLevels[2] != AgentEffortHigh {
		t.Errorf("未命中已知表应给默认 effort [low medium high]，实际: %v", m.EffortLevels)
	}
	if models[1].Note != "" {
		t.Errorf("无参数规模时 note 应为空，实际: %q", models[1].Note)
	}
}

func TestFetchAgentProviderModelsDeepseek(t *testing.T) {
	stub := newFetchStub(t, `{"data":[{"id":"deepseek-v4-pro"},{"id":"deepseek-v9-new"}]}`)
	models, err := FetchAgentProviderModels(AgentProvider{
		Template:  AgentTemplateDeepseek,
		BaseURL:   stub.srv.URL + "/anthropic", // 模拟用户配置带路径的 anthropic 端点
		AuthStyle: AgentAuthAPIKey,
		APIKey:    "sk-test",
	})
	if err != nil {
		t.Fatalf("拉取失败: %v", err)
	}
	// 列表接口在 origin 根上，不在 /anthropic 路径下
	if stub.lastPath != "/models" {
		t.Errorf("请求路径应为 /models（origin 推导），实际: %s", stub.lastPath)
	}
	// OpenAI 风格接口一律 Bearer，而非模板里的 x-api-key
	if stub.lastAuth != "Bearer sk-test" {
		t.Errorf("应使用 Bearer 鉴权，实际: %q", stub.lastAuth)
	}
	if len(models) != 2 {
		t.Fatalf("应返回 2 个模型，实际: %d", len(models))
	}
	// 命中已知表：准确元数据
	known := models[0]
	if known.ContextWindow != 1000000 || len(known.EffortLevels) != 4 {
		t.Errorf("已知模型应用准确元数据，实际: %+v", known)
	}
	// 未命中：默认值兜底
	if models[1].ContextWindow != AgentFetchedModelDefaultContextWindow {
		t.Errorf("未知模型应给默认 context_window，实际: %d", models[1].ContextWindow)
	}
}

func TestFetchAgentProviderModelsKimiPlatform(t *testing.T) {
	stub := newFetchStub(t, `{"data":[{"id":"kimi-k2.6"}]}`)
	models, err := FetchAgentProviderModels(AgentProvider{
		Template:  AgentTemplateKimiPlatform,
		BaseURL:   stub.srv.URL + "/anthropic",
		AuthStyle: AgentAuthAuthToken,
		APIKey:    "sk-test",
	})
	if err != nil {
		t.Fatalf("拉取失败: %v", err)
	}
	if stub.lastPath != "/v1/models" {
		t.Errorf("请求路径应为 /v1/models，实际: %s", stub.lastPath)
	}
	if len(models) != 1 || models[0].ID != "kimi-k2.6" {
		t.Fatalf("解析失败: %+v", models)
	}
	// kimi-k2.6 在已知表中（262144 + [low,medium,high]）
	if models[0].ContextWindow != 262144 {
		t.Errorf("已知模型应用准确 context_window，实际: %d", models[0].ContextWindow)
	}
}

func TestFetchAgentProviderModelsCustom(t *testing.T) {
	stub := newFetchStub(t, `{"data":[{"id":"claude-opus-5","display_name":"Claude Opus 5"}]}`)
	models, err := FetchAgentProviderModels(AgentProvider{
		Template:  AgentTemplateCustom,
		BaseURL:   stub.srv.URL,
		AuthStyle: AgentAuthAPIKey,
		APIKey:    "sk-test",
	})
	if err != nil {
		t.Fatalf("拉取失败: %v", err)
	}
	// Anthropic 标准：base_url + /v1/models，x-api-key 头
	if stub.lastPath != "/v1/models" {
		t.Errorf("请求路径应为 /v1/models，实际: %s", stub.lastPath)
	}
	if stub.lastAPIKey != "sk-test" {
		t.Errorf("api_key 鉴权应带 x-api-key 头，实际: %q", stub.lastAPIKey)
	}
	if len(models) != 1 || models[0].Label != "Claude Opus 5" {
		t.Fatalf("display_name 应作为 label: %+v", models)
	}
}

func TestFetchAgentProviderModelsKimiCodingUnsupported(t *testing.T) {
	_, err := FetchAgentProviderModels(AgentProvider{
		Template:  AgentTemplateKimiCoding,
		BaseURL:   "https://api.kimi.com/coding/",
		AuthStyle: AgentAuthAPIKey,
		APIKey:    "sk-test",
	})
	if err == nil || !strings.Contains(err.Error(), "手动添加") {
		t.Errorf("kimi-coding 应返回「请手动添加」错误，实际: %v", err)
	}
}

func TestFetchAgentProviderModelsErrors(t *testing.T) {
	// base_url 为空
	if _, err := FetchAgentProviderModels(AgentProvider{Template: AgentTemplateOllama}); err == nil {
		t.Error("base_url 为空应报错")
	}
	// 非法 template
	if _, err := FetchAgentProviderModels(AgentProvider{Template: "nope", BaseURL: "http://x"}); err == nil {
		t.Error("非法 template 应报错")
	}
	// 上游非 2xx：错误透传状态码与片段
	stub := newFetchStub(t, `{"error":"invalid api key"}`)
	stub.status = http.StatusUnauthorized
	_, err := FetchAgentProviderModels(AgentProvider{
		Template:  AgentTemplateCustom,
		BaseURL:   stub.srv.URL,
		AuthStyle: AgentAuthAPIKey,
		APIKey:    "bad",
	})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("上游 401 应透传，实际: %v", err)
	}
	// 上游返回非 JSON
	stub2 := newFetchStub(t, `<html>not json</html>`)
	if _, err := FetchAgentProviderModels(AgentProvider{Template: AgentTemplateCustom, BaseURL: stub2.srv.URL}); err == nil {
		t.Error("非 JSON 响应应报错")
	}
}

func TestAgentURLOrigin(t *testing.T) {
	got, err := agentURLOrigin("https://api.deepseek.com/anthropic")
	if err != nil || got != "https://api.deepseek.com" {
		t.Errorf("origin 推导失败: %q, %v", got, err)
	}
	if _, err := agentURLOrigin("not-a-url"); err == nil {
		t.Error("非法 base_url 应报错")
	}
}

// 已知表数据须与内置模板保持一致（种子来源）
func TestKnownAgentModelMetaSeededFromTemplates(t *testing.T) {
	known := knownAgentModelMeta()
	if len(known) == 0 {
		t.Fatal("已知表不应为空")
	}
	m, ok := known["deepseek-v4-pro"]
	if !ok || m.ContextWindow != 1000000 {
		t.Errorf("已知表应含 deepseek-v4-pro 准确元数据: %+v", m)
	}
	// 已知表条目本身应是合法模型定义，且不应残留仅团队版或 default_disabled 标记
	for id, km := range known {
		if km.ContextWindow <= 0 || len(km.EffortLevels) == 0 {
			t.Errorf("已知表条目 %s 元数据不完整: %+v", id, km)
		}
		if km.DefaultDisabled || strings.Contains(km.Note, "仅团队版") {
			t.Errorf("已知表条目 %s 不应携带套餐专属限制: %+v", id, km)
		}
	}
}

func TestFetchAgentProviderModelsBailianAndGLM(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		if r.URL.Path != "/api/v1/models" {
			t.Errorf("百炼模型列表路径应为 /api/v1/models，实际: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer sk-bailian-test" {
			t.Errorf("百炼模型列表应带 Bearer 鉴权头，实际: %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"output": {
				"models": [
					{
						"model": "qwen3.8-max",
						"name": "通义千问3.8-Max",
						"model_info": {"context_window": 1000000, "reasoning_max_input_tokens": 983616}
					},
					{
						"model": "qwen4-next-preview",
						"name": "通义千问4预览版",
						"model_info": {"context_window": 524288, "reasoning_max_input_tokens": 500000}
					}
				]
			}
		}`))
	}))
	t.Cleanup(srv.Close)

	models, err := FetchAgentProviderModels(AgentProvider{
		Template:  AgentTemplateBailianPayg,
		BaseURL:   srv.URL + "/apps/anthropic",
		AuthStyle: AgentAuthAuthToken,
		APIKey:    "sk-bailian-test",
	})
	if err != nil {
		t.Fatalf("百炼模型拉取失败: %v", err)
	}
	if !strings.Contains(gotQuery, "capabilities=TG") || !strings.Contains(gotQuery, "features=function-calling") {
		t.Errorf("百炼模型拉取查询参数缺失: %s", gotQuery)
	}
	if len(models) != 2 {
		t.Fatalf("期望拉取到 2 款模型，实际 %d", len(models))
	}
	if models[0].ID != "qwen3.8-max" || models[0].Label != "通义千问3.8-Max" || models[0].ContextWindow != 983616 {
		t.Errorf("百炼已知模型元数据不符: %+v", models[0])
	}
	if models[1].ID != "qwen4-next-preview" || models[1].ContextWindow != 500000 || len(models[1].EffortLevels) != 4 {
		t.Errorf("百炼新推理模型应采用 reasoning_max_input_tokens 与四档思考，实际: %+v", models[1])
	}

	// 未替换占位符拦截
	if _, err := FetchAgentProviderModels(AgentProvider{
		Template: AgentTemplateBailianPayg,
		BaseURL:  "https://ws-{WorkspaceId}.dashscope.aliyuncs.com/apps/anthropic",
		APIKey:   "sk-test",
	}); err == nil || !strings.Contains(err.Error(), "占位符") {
		t.Errorf("拉取模型时未替换 {WorkspaceId} 应报错，实际: %v", err)
	}

	// 百炼订阅套餐不支持在线拉取
	for _, subTpl := range []string{AgentTemplateBailianTokenPlan, AgentTemplateBailianCodingPlan} {
		if _, err := FetchAgentProviderModels(AgentProvider{
			Template: subTpl,
			BaseURL:  "https://coding.dashscope.aliyuncs.com/apps/anthropic",
			APIKey:   "sk-sp-test",
		}); err == nil || !strings.Contains(err.Error(), "手动添加") {
			t.Errorf("%s 应返回友好手动添加提示，实际: %v", subTpl, err)
		}
	}

	// 智谱开放平台按量拉取
	glmStub := newFetchStub(t, `{"data":[{"id":"glm-5.3"},{"id":"glm-new-lite"}]}`)
	glmModels, err := FetchAgentProviderModels(AgentProvider{
		Template:  AgentTemplateGLMPlatform,
		BaseURL:   glmStub.srv.URL + "/api/anthropic",
		AuthStyle: AgentAuthAuthToken,
		APIKey:    "glm-key",
	})
	if err != nil {
		t.Fatalf("智谱按量模型拉取失败: %v", err)
	}
	if glmStub.lastPath != "/api/paas/v4/models" || glmStub.lastAuth != "Bearer glm-key" {
		t.Errorf("智谱按量请求路径或鉴权不符: path=%s auth=%s", glmStub.lastPath, glmStub.lastAuth)
	}
	if len(glmModels) != 2 || glmModels[0].ContextWindow != 204800 {
		t.Errorf("智谱模型补全元数据不符: %+v", glmModels)
	}
}

func TestFetchBailianPaginationOfflineFilterAndErrorEnvelope(t *testing.T) {
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pageNo := r.URL.Query().Get("page_no")
		pages = append(pages, pageNo)
		w.Header().Set("Content-Type", "application/json")
		if pageNo == "1" {
			_, _ = w.Write([]byte(`{
				"success": true,
				"code": "",
				"output": {
					"total": 3,
					"models": [
						{"model": "qwen3.8-max", "name": "通义千问3.8-Max", "model_info": {"context_window": 1000000, "reasoning_max_input_tokens": 983616}},
						{"model": "qwen-retired-v1", "name": "已下线旧模型", "model_info": {"context_window": 32768}, "inference_offline_info": {"offline_time": "2024-05-01 00:00:00"}}
					]
				}
			}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"success": true,
			"code": "",
			"output": {
				"total": 3,
				"models": [
					{"model": "qwen-future-retire", "name": "未来下线模型", "model_info": {"max_input_tokens": 131072}, "inference_offline_info": {"offline_time": "2099-12-31"}}
				]
			}
		}`))
	}))
	t.Cleanup(srv.Close)

	models, err := FetchAgentProviderModels(AgentProvider{
		Template:  AgentTemplateBailianPayg,
		BaseURL:   srv.URL + "/apps/anthropic",
		AuthStyle: AgentAuthAuthToken,
		APIKey:    "sk-page-test",
	})
	if err != nil {
		t.Fatalf("百炼分页拉取失败: %v", err)
	}
	if len(pages) != 2 || pages[0] != "1" || pages[1] != "2" {
		t.Fatalf("期望自动拉取第 1、2 页，实际请求页序: %v", pages)
	}
	if len(models) != 2 || models[0].ID != "qwen3.8-max" || models[1].ID != "qwen-future-retire" {
		t.Fatalf("应过滤已下线模型并保留第 2 页模型，实际: %+v", models)
	}

	// DashScope 200 响应内携带业务错误码时应显式报错
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":false,"code":"InvalidApiKey","message":"Invalid API-key provided."}`))
	}))
	t.Cleanup(errSrv.Close)

	if _, err := FetchAgentProviderModels(AgentProvider{
		Template: AgentTemplateBailianPayg,
		BaseURL:  errSrv.URL + "/apps/anthropic",
		APIKey:   "sk-bad",
	}); err == nil || !strings.Contains(err.Error(), "InvalidApiKey") {
		t.Errorf("DashScope 业务错误应透出错误码，实际: %v", err)
	}
}

func TestResolveForModelFetchKeyFallbackAndOriginGuard(t *testing.T) {
	store := newTestProviderStore(t)
	savedBailian, err := store.Create(AgentProvider{
		Template: AgentTemplateBailianPayg,
		APIKey:   "sk-saved-bailian-secret",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 编辑模式下留空密钥：同源或切换至百炼官方业务空间/海外地域域名均可自动复用密钥
	resolved, err := store.ResolveForModelFetch(AgentProvider{
		ID:       savedBailian.ID,
		Template: AgentTemplateBailianPayg,
		BaseURL:  "https://ws-abc123.cn-beijing.maas.aliyuncs.com/apps/anthropic",
		APIKey:   "",
	})
	if err != nil || resolved.APIKey != "sk-saved-bailian-secret" {
		t.Fatalf("切换百炼官方业务空间域名时应允许复用已存密钥，实际: %+v, %v", resolved, err)
	}

	// 2. 编辑模式下将地址改为无关第三方站点且留空密钥：拦截以防密钥外泄
	if _, err := store.ResolveForModelFetch(AgentProvider{
		ID:       savedBailian.ID,
		Template: AgentTemplateBailianPayg,
		BaseURL:  "https://evil.example.com/apps/anthropic",
		APIKey:   "",
	}); err == nil || !strings.Contains(err.Error(), "重新填写接口密钥") {
		t.Errorf("跨第三方域名留空密钥拉取应被拦截，实际: %v", err)
	}

	// 3. 自定义供应商同源留空密钥拉取正常复用
	savedCustom, err := store.Create(AgentProvider{
		Template:  AgentTemplateCustom,
		BaseURL:   "https://gw.internal.corp/v1/anthropic",
		AuthStyle: AgentAuthAuthToken,
		APIKey:    "sk-corp-secret",
		Models: []AgentModel{
			{ID: "m1", Label: "M1", ContextWindow: 128000, EffortLevels: []string{AgentEffortLow, AgentEffortHigh}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	resCustom, err := store.ResolveForModelFetch(AgentProvider{
		ID:       savedCustom.ID,
		Template: AgentTemplateCustom,
		BaseURL:  "https://gw.internal.corp/v2/anthropic",
	})
	if err != nil || resCustom.APIKey != "sk-corp-secret" {
		t.Fatalf("同源自定义供应商留空密钥应复用已存密钥，实际: %+v, %v", resCustom, err)
	}
}
