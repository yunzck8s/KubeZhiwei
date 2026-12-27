package service

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
)

func TestAgentChatSendsIndependentModelProtocols(t *testing.T) {
	dir := t.TempDir()
	runner := &captureReviewRunner{}
	svc := &AgentService{
		cfg:       &config.AgentConfig{Enabled: true, SidecarURL: "http://127.0.0.1:19192"},
		Sessions:  mustNewSessionStore(t, filepath.Join(dir, "sessions.json")),
		Providers: mustNewProviderStore(t, filepath.Join(dir, "providers.json")),
		LLMRouter: NewAgentLLMRouter(nil, nil, nil),
		Runner:    runner,
	}
	provider := func(name, protocol string) *AgentProvider {
		p, err := svc.Providers.Create(AgentProvider{
			Name: name, Template: AgentTemplateCustom, BaseURL: "https://example.com", APIKey: "mock-upstream",
			AuthStyle: AgentAuthAPIKey, APIProtocol: protocol, OwnerScope: AgentProviderOwnerScopePlatform,
			Enabled: true, ShareMode: AgentProviderShareModeAllUsers,
			Models: []AgentModel{{ID: name, Label: name, ContextWindow: 64000}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	main := provider("main", AgentAPIProtocolOpenAICompletions)
	sub := provider("sub", AgentAPIProtocolGoogleGenerativeAI)
	enabled := true
	err := svc.Chat(context.Background(), &AgentChatRequest{
		Message: "hello", OwnerUserID: "user", ProviderID: main.ID, ModelID: "main",
		SubagentProviderID: sub.ID, SubagentModelID: "sub", SubagentEnabled: &enabled,
	}, func(string, json.RawMessage) {})
	if err != nil {
		t.Fatal(err)
	}
	body := runner.lastPayload
	if body.Credentials.APIProtocol != main.APIProtocol || body.SubagentConfig == nil || body.SubagentConfig.APIProtocol != sub.APIProtocol || body.SubagentConfig.ContextWindow != 64000 {
		t.Fatal("missing or incorrect main/subagent protocol or context window")
	}
	if body.Credentials.APIKey != "" || body.Credentials.BaseURL != "" || body.LLMRouterURL == "" || body.LLMRouterToken == "" {
		t.Fatal("real upstream credentials must be replaced by router credentials")
	}
}

func TestDirectResponsesAndGemini(t *testing.T) {
	for _, tc := range []struct {
		protocol, version, path, authHeader, authValue, field, reply string
	}{
		{AgentAPIProtocolOpenAIResponses, "/v1", "/v1/responses", "Authorization", "Bearer mock", "input", "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n"},
		{AgentAPIProtocolOpenAIResponses, "", "/v1/responses", "Authorization", "Bearer mock", "input", `{"output":[{"content":[{"type":"output_text","text":"ok"}]}]}`},
		{AgentAPIProtocolGoogleGenerativeAI, "/v1beta", "/v1beta/models/model:generateContent", "x-goog-api-key", "mock", "contents", `{"candidates":[{"content":{"parts":[{"thought":true,"text":"hidden"},{"text":"ok"}]}}]}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if r.URL.Path != tc.path || r.Header.Get(tc.authHeader) != tc.authValue || json.NewDecoder(r.Body).Decode(&body) != nil || body[tc.field] == nil {
					t.Errorf("wrong protocol request at %s", r.URL.Path)
				}
				_, _ = io.WriteString(w, tc.reply)
			}))
			defer srv.Close()
			got, err := CallAnthropicDirect(context.Background(), &AgentCredentials{APIProtocol: tc.protocol, BaseURL: srv.URL + tc.version, APIKey: "mock", Model: "model"}, DirectLLMRequest{SystemPrompt: "brief", UserPrompt: "say ok", HTTPClient: srv.Client()})
			if err != nil || got != "ok" {
				t.Fatalf("direct response = %q, err=%v", got, err)
			}
		})
	}
}

func TestOpenAIUsageNormalizationAndPricingAntiDoubleBill(t *testing.T) {
	// Fixed fixture per Astra billing check:
	// prompt_tokens=1000 includes cached_tokens=600; completion_tokens=300 includes reasoning_tokens=120.
	raw := []byte(`{"id":"chatcmpl-fix-1","model":"deepseek-v4-pro","usage":{"prompt_tokens":1000,"completion_tokens":300,"prompt_tokens_details":{"cached_tokens":600},"completion_tokens_details":{"reasoning_tokens":120}}}`)
	id, model, u, _ := parseProtocolUsagePacket(AgentAPIProtocolOpenAICompletions, "", raw)
	if id != "chatcmpl-fix-1" || model != "deepseek-v4-pro" {
		t.Fatalf("unexpected metadata: id=%q model=%q", id, model)
	}
	if u.InputTokens != 400 || u.CacheReadInputTokens != 600 || u.CacheCreationInputTokens != 0 || u.OutputTokens != 300 {
		t.Fatalf("unexpected normalized OpenAI usage: %+v (want input=400 cache_read=600 cache_write=0 output=300)", u)
	}

	gotWT := CalculateWeightedTokens(u.InputTokens, u.CacheCreationInputTokens, u.CacheReadInputTokens, u.OutputTokens, 4.0)
	wantWT := 400*1.0 + 0*1.25 + 600*0.1 + 300*4.0 // 1660.0
	if math.Abs(gotWT-wantWT) > 1e-9 {
		t.Fatalf("CalculateWeightedTokens = %v, want %v", gotWT, wantWT)
	}

	offPeakCST := time.Date(2026, 12, 9, 3, 0, 0, 0, shanghaiLoc)
	gotCost, gotCur := CalculateTokenCost(AgentTemplateDeepseekOpenAI, "deepseek-v4-pro", nil, u.InputTokens, u.CacheCreationInputTokens, u.CacheReadInputTokens, u.OutputTokens, offPeakCST)
	wantCost := (400*2.0 + 600*0.2 + 300*8.0) / 1_000_000.0 // 0.00332 CNY
	if gotCur != "CNY" || math.Abs(gotCost-wantCost) > 1e-12 {
		t.Fatalf("CalculateTokenCost = (%v %s), want (%v CNY)", gotCost, gotCur, wantCost)
	}

	// Responses API fixture with identical semantics
	respRaw := []byte(`{"type":"response.completed","response":{"id":"resp-1","model":"gpt-test","usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":600},"output_tokens":300,"output_tokens_details":{"reasoning_tokens":120}}}}`)
	rid, rmodel, ru, rterm := parseProtocolUsagePacket(AgentAPIProtocolOpenAIResponses, "response.completed", respRaw)
	if !rterm || rid != "resp-1" || rmodel != "gpt-test" || ru.InputTokens != 400 || ru.CacheReadInputTokens != 600 || ru.OutputTokens != 300 {
		t.Fatalf("unexpected responses usage: id=%q model=%q term=%v usage=%+v", rid, rmodel, rterm, ru)
	}

	// Clamping negative and cached > prompt
	clamped := normalizeOpenAIUsage(100, 250, -5)
	if clamped.InputTokens != 0 || clamped.CacheReadInputTokens != 100 || clamped.OutputTokens != 0 {
		t.Fatalf("clamping failed: %+v", clamped)
	}

	// Gemini usageMetadata: separate thoughtsTokenCount vs already included in totalTokenCount
	gemSep := normalizeGeminiUsage(1000, 600, 180, 120, 1300)
	if gemSep.InputTokens != 400 || gemSep.CacheReadInputTokens != 600 || gemSep.OutputTokens != 300 {
		t.Fatalf("gemini separate thoughts failed: %+v", gemSep)
	}
	gemInc := normalizeGeminiUsage(1000, 600, 300, 120, 1300)
	if gemInc.InputTokens != 400 || gemInc.CacheReadInputTokens != 600 || gemInc.OutputTokens != 300 {
		t.Fatalf("gemini included thoughts double-counted: %+v", gemInc)
	}
}

func TestLLMRouterMultiProtocolStreamingAndIsolation(t *testing.T) {
	type capturedEvt struct {
		event string
		data  map[string]any
	}
	capture := func() (*[]capturedEvt, *sync.Mutex, func(string, json.RawMessage)) {
		var mu sync.Mutex
		evts := make([]capturedEvt, 0)
		return &evts, &mu, func(event string, raw json.RawMessage) {
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			mu.Lock()
			evts = append(evts, capturedEvt{event: event, data: m})
			mu.Unlock()
		}
	}

	t.Run("anthropic-messages", func(t *testing.T) {
		var gotPath, gotAuth, gotModel string
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("x-api-key")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotModel, _ = body["model"].(string)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg-a1\",\"model\":\"claude-x\",\"usage\":{\"input_tokens\":50,\"cache_read_input_tokens\":10}}}\n\n")
			_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":25}}\n\n")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		}))
		defer up.Close()

		evts, mu, emit := capture()
		router := NewAgentLLMRouter(nil, nil, nil)
		tt, at, err := router.RegisterTurn(&LLMRouteEntry{
			SessionID: "s-ant", TurnID: "t-ant", UserID: "u-1",
			MainCreds: &AgentCredentials{
				ProviderID: "p-ant", BaseURL: up.URL, APIProtocol: AgentAPIProtocolAnthropicMessages,
				AuthStyle: AgentAuthAPIKey, APIKey: "sk-ant-real", Model: "claude-x",
			},
			Emit: emit,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer router.UnregisterTurn(tt)

		req := httptest.NewRequest(http.MethodPost, "/internal/llm-router/"+tt+"/v1/messages", strings.NewReader(`{"model":"__kubea_main__","stream":true}`))
		req.Header.Set("Authorization", "Bearer "+at)
		rec := httptest.NewRecorder()
		router.ServeHTTPProxy(rec, req, tt, "/v1/messages")
		if rec.Code != http.StatusOK || gotPath != "/v1/messages" || gotAuth != "sk-ant-real" || gotModel != "claude-x" {
			t.Fatalf("unexpected proxy result: code=%d path=%q auth=%q model=%q body=%s", rec.Code, gotPath, gotAuth, gotModel, rec.Body.String())
		}
		mu.Lock()
		defer mu.Unlock()
		if len(*evts) != 1 || (*evts)[0].event != "step_usage" || (*evts)[0].data["input_tokens"] != float64(50) || (*evts)[0].data["output_tokens"] != float64(25) {
			t.Fatalf("unexpected events: %+v", *evts)
		}
	})

	t.Run("openai-completions-injects-include-usage-and-no-double-bill", func(t *testing.T) {
		var gotPath, gotAuth string
		var gotBody map[string]any
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"chat-1\",\"model\":\"deepseek-v4-pro\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"id\":\"chat-1\",\"model\":\"deepseek-v4-pro\",\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":300,\"prompt_tokens_details\":{\"cached_tokens\":600},\"completion_tokens_details\":{\"reasoning_tokens\":120}}}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		defer up.Close()

		evts, mu, emit := capture()
		router := NewAgentLLMRouter(nil, nil, nil)
		tt, at, err := router.RegisterTurn(&LLMRouteEntry{
			SessionID: "s-oai", TurnID: "t-oai", UserID: "u-1",
			MainCreds: &AgentCredentials{
				ProviderID: "p-oai", BaseURL: up.URL + "/v1", APIProtocol: AgentAPIProtocolOpenAICompletions,
				AuthStyle: AgentAuthAPIKey, APIKey: "sk-oai-real", Model: "deepseek-v4-pro",
			},
			Emit: emit,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer router.UnregisterTurn(tt)

		// Wrong endpoint rejected strictly
		badReq := httptest.NewRequest(http.MethodPost, "/internal/llm-router/"+tt+"/v1/messages", strings.NewReader(`{"model":"__kubea_main__"}`))
		badReq.Header.Set("Authorization", "Bearer "+at)
		badRec := httptest.NewRecorder()
		router.ServeHTTPProxy(badRec, badReq, tt, "/v1/messages")
		if badRec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for protocol mismatch, got %d", badRec.Code)
		}

		req := httptest.NewRequest(http.MethodPost, "/internal/llm-router/"+tt+"/v1/chat/completions", strings.NewReader(`{"model":"__kubea_main__","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+at)
		rec := httptest.NewRecorder()
		router.ServeHTTPProxy(rec, req, tt, "/v1/chat/completions")
		if rec.Code != http.StatusOK {
			t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body.String())
		}
		if gotPath != "/v1/chat/completions" {
			t.Fatalf("expected /v1/chat/completions (no double /v1), got %q", gotPath)
		}
		if gotAuth != "Bearer sk-oai-real" {
			t.Fatalf("expected Bearer auth enforced for OpenAI, got %q", gotAuth)
		}
		if gotBody["model"] != "deepseek-v4-pro" {
			t.Fatalf("sentinel not rewritten: %v", gotBody["model"])
		}
		so, ok := gotBody["stream_options"].(map[string]any)
		if !ok || so["include_usage"] != true {
			t.Fatalf("expected stream_options.include_usage=true auto-injected, got %#v", gotBody["stream_options"])
		}
		mu.Lock()
		defer mu.Unlock()
		if len(*evts) != 1 {
			t.Fatalf("expected 1 step_usage event, got %+v", *evts)
		}
		d := (*evts)[0].data
		if d["input_tokens"] != float64(400) || d["cache_read_input_tokens"] != float64(600) ||
			d["cache_creation_input_tokens"] != float64(0) || d["output_tokens"] != float64(300) {
			t.Fatalf("unexpected normalized step_usage event: %+v", d)
		}
	})

	t.Run("openai-responses", func(t *testing.T) {
		var gotPath, gotAuth, gotModel string
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotModel, _ = body["model"].(string)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-99\",\"model\":\"gpt-resp\",\"usage\":{\"input_tokens\":1000,\"input_tokens_details\":{\"cached_tokens\":600},\"output_tokens\":300,\"output_tokens_details\":{\"reasoning_tokens\":120}}}}\n\n")
		}))
		defer up.Close()

		evts, mu, emit := capture()
		router := NewAgentLLMRouter(nil, nil, nil)
		tt, at, err := router.RegisterTurn(&LLMRouteEntry{
			SessionID: "s-resp", TurnID: "t-resp", UserID: "u-1",
			MainCreds: &AgentCredentials{
				ProviderID: "p-resp", BaseURL: up.URL + "/v1", APIProtocol: AgentAPIProtocolOpenAIResponses,
				APIKey: "sk-resp-real", Model: "gpt-resp",
			},
			Emit: emit,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer router.UnregisterTurn(tt)

		req := httptest.NewRequest(http.MethodPost, "/internal/llm-router/"+tt+"/v1/responses", strings.NewReader(`{"model":"__kubea_main__","stream":true}`))
		req.Header.Set("Authorization", "Bearer "+at)
		rec := httptest.NewRecorder()
		router.ServeHTTPProxy(rec, req, tt, "/v1/responses")
		if rec.Code != http.StatusOK || gotPath != "/v1/responses" || gotAuth != "Bearer sk-resp-real" || gotModel != "gpt-resp" {
			t.Fatalf("unexpected responses proxy result: code=%d path=%q auth=%q model=%q", rec.Code, gotPath, gotAuth, gotModel)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(*evts) != 1 || (*evts)[0].data["input_tokens"] != float64(400) || (*evts)[0].data["cache_read_input_tokens"] != float64(600) || (*evts)[0].data["output_tokens"] != float64(300) {
			t.Fatalf("unexpected responses events: %+v", *evts)
		}
	})

	t.Run("google-generative-ai", func(t *testing.T) {
		var gotPath, gotQuery, gotKey string
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			gotKey = r.Header.Get("x-goog-api-key")
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"responseId\":\"gem-1\",\"modelVersion\":\"gemini-2.5-pro\",\"usageMetadata\":{\"promptTokenCount\":1000,\"cachedContentTokenCount\":600,\"candidatesTokenCount\":180,\"thoughtsTokenCount\":120,\"totalTokenCount\":1300}}\n\n")
		}))
		defer up.Close()

		evts, mu, emit := capture()
		router := NewAgentLLMRouter(nil, nil, nil)
		tt, at, err := router.RegisterTurn(&LLMRouteEntry{
			SessionID: "s-gem", TurnID: "t-gem", UserID: "u-1",
			MainCreds: &AgentCredentials{
				ProviderID: "p-gem", BaseURL: up.URL + "/v1beta", APIProtocol: AgentAPIProtocolGoogleGenerativeAI,
				AuthStyle: AgentAuthAPIKey, APIKey: "goog-real-key", Model: "gemini-2.5-pro",
			},
			Emit: emit,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer router.UnregisterTurn(tt)

		req := httptest.NewRequest(http.MethodPost, "/internal/llm-router/"+tt+"/v1beta/models/__kubea_main__:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[]}`))
		req.Header.Set("x-goog-api-key", at)
		rec := httptest.NewRecorder()
		router.ServeHTTPProxy(rec, req, tt, "/v1beta/models/__kubea_main__:streamGenerateContent")
		if rec.Code != http.StatusOK || gotPath != "/v1beta/models/gemini-2.5-pro:streamGenerateContent" || gotQuery != "alt=sse" || gotKey != "goog-real-key" {
			t.Fatalf("unexpected gemini proxy result: code=%d path=%q query=%q key=%q", rec.Code, gotPath, gotQuery, gotKey)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(*evts) != 1 || (*evts)[0].data["input_tokens"] != float64(400) || (*evts)[0].data["cache_read_input_tokens"] != float64(600) || (*evts)[0].data["output_tokens"] != float64(300) {
			t.Fatalf("unexpected gemini events: %+v", *evts)
		}
	})

	t.Run("mixed-protocol-subagent-routing", func(t *testing.T) {
		var mainHits, subHits int
		mainUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mainHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"m1","usage":{"prompt_tokens":10,"completion_tokens":5}}`)
		}))
		defer mainUp.Close()
		subUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			subHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"s1","usage":{"input_tokens":10,"output_tokens":5}}`)
		}))
		defer subUp.Close()

		router := NewAgentLLMRouter(nil, nil, nil)
		tt, at, err := router.RegisterTurn(&LLMRouteEntry{
			SessionID: "s-mix", TurnID: "t-mix", UserID: "u-1",
			MainCreds: &AgentCredentials{ProviderID: "p-m", BaseURL: mainUp.URL + "/v1", APIProtocol: AgentAPIProtocolOpenAICompletions, APIKey: "k-m", Model: "m-model"},
			SubCreds:  &AgentCredentials{ProviderID: "p-s", BaseURL: subUp.URL, APIProtocol: AgentAPIProtocolAnthropicMessages, AuthStyle: AgentAuthAPIKey, APIKey: "k-s", Model: "s-model"},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer router.UnregisterTurn(tt)

		r1 := httptest.NewRequest(http.MethodPost, "/internal/llm-router/"+tt+"/v1/messages", strings.NewReader(`{"model":"__kubea_sub__"}`))
		r1.Header.Set("Authorization", "Bearer "+at)
		rec1 := httptest.NewRecorder()
		router.ServeHTTPProxy(rec1, r1, tt, "/v1/messages")
		if rec1.Code != http.StatusOK || subHits != 1 || mainHits != 0 {
			t.Fatalf("expected sub Anthropic hit only, got code=%d sub=%d main=%d", rec1.Code, subHits, mainHits)
		}
	})
}

func TestCallDirectOpenAICompletions(t *testing.T) {
	var gotPath, gotAuth string
	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotPayload)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"你好\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"世界\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	got, err := CallAnthropicDirect(context.Background(), &AgentCredentials{
		BaseURL:     srv.URL + "/v1",
		APIProtocol: AgentAPIProtocolOpenAICompletions,
		APIKey:      "sk-direct-oai",
		AuthStyle:   AgentAuthAPIKey,
		Model:       "qwen3.8-flash",
	}, DirectLLMRequest{
		SystemPrompt: "你是助手",
		UserPrompt:   "打个招呼",
		HTTPClient:   srv.Client(),
	})
	if err != nil {
		t.Fatalf("CallAnthropicDirect(openai) failed: %v", err)
	}
	if got != "你好世界" {
		t.Fatalf("got %q, want 你好世界", got)
	}
	if gotPath != "/v1/chat/completions" || gotAuth != "Bearer sk-direct-oai" {
		t.Fatalf("unexpected request: path=%q auth=%q", gotPath, gotAuth)
	}
	msgs, ok := gotPayload["messages"].([]any)
	if !ok || len(msgs) != 2 {
		t.Fatalf("expected system+user messages, got %#v", gotPayload["messages"])
	}
}

func TestProviderRedactedForNonOwnerPreservesAPIProtocol(t *testing.T) {
	p := AgentProvider{
		ID:          "p-1",
		Name:        "Internal vLLM",
		Template:    AgentTemplateVLLM,
		BaseURL:     "http://secret-internal.local:8000/v1",
		APIProtocol: AgentAPIProtocolOpenAICompletions,
		APIKey:      "sk-super-secret-value",
		Models:      []AgentModel{{ID: "qwen", Label: "Qwen", ContextWindow: 32768}},
	}
	r := p.RedactedForNonOwner()
	if r.APIKey != "" || r.BaseURL != "" {
		t.Fatalf("RedactedForNonOwner leaked secrets: key=%q base=%q", r.APIKey, r.BaseURL)
	}
	if r.APIProtocol != AgentAPIProtocolOpenAICompletions {
		t.Fatalf("RedactedForNonOwner lost api_protocol: got %q", r.APIProtocol)
	}
	if def := (AgentProvider{}).RedactedForNonOwner(); def.APIProtocol != AgentAPIProtocolAnthropicMessages {
		t.Fatalf("empty api_protocol should default to anthropic-messages, got %q", def.APIProtocol)
	}
}

func TestFetchModelsMultiProtocolPresetsAndCustom(t *testing.T) {
	oaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" && r.URL.Path != "/compatible-mode/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "qwen3.8-flash"}}})
	}))
	defer oaiSrv.Close()

	for _, tc := range []struct {
		tpl   string
		proto string
		base  string
	}{
		{AgentTemplateVLLM, AgentAPIProtocolOpenAICompletions, oaiSrv.URL + "/v1"},
		{AgentTemplateOneAPI, AgentAPIProtocolOpenAICompletions, oaiSrv.URL},
		{AgentTemplateQwenOpenAI, AgentAPIProtocolOpenAICompletions, oaiSrv.URL + "/compatible-mode/v1"},
		{AgentTemplateDeepseekOpenAI, AgentAPIProtocolOpenAICompletions, oaiSrv.URL + "/v1"},
		{AgentTemplateCustom, AgentAPIProtocolOpenAICompletions, oaiSrv.URL + "/v1"},
	} {
		models, err := FetchAgentProviderModels(AgentProvider{Template: tc.tpl, APIProtocol: tc.proto, BaseURL: tc.base, APIKey: "sk-tok"})
		if err != nil || len(models) != 1 || models[0].ID != "qwen3.8-flash" {
			t.Fatalf("FetchAgentProviderModels(%s/%s) failed: models=%+v err=%v", tc.tpl, tc.proto, models, err)
		}
	}

	gemSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models" || r.Header.Get("x-goog-api-key") != "g-key" {
			http.Error(w, "bad req", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]string{{"name": "models/gemini-2.5-pro", "displayName": "Gemini 2.5 Pro"}}})
	}))
	defer gemSrv.Close()

	gm, err := FetchAgentProviderModels(AgentProvider{
		Template: AgentTemplateCustom, APIProtocol: AgentAPIProtocolGoogleGenerativeAI,
		BaseURL: gemSrv.URL, AuthStyle: AgentAuthAPIKey, APIKey: "g-key",
	})
	if err != nil || len(gm) != 1 || gm[0].ID != "gemini-2.5-pro" || gm[0].Label != "Gemini 2.5 Pro" {
		t.Fatalf("FetchAgentProviderModels(gemini) failed: models=%+v err=%v", gm, err)
	}
}

func TestSidecarSettingsHarnessEngineAndPiDisabled(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sidecar.json")
	st, err := NewAgentSidecarSettingsStore(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Set(SidecarSettings{HarnessEngine: "pi", PiDisabled: boolPtr(true)}); err != nil {
		t.Fatalf("valid harness_engine/pi_disabled rejected: %v", err)
	}
	p := st.Get().Payload()
	if p["harness_engine"] != "pi" || p["pi_disabled"] != true {
		t.Fatalf("unexpected payload: %v", p)
	}
	if err := st.Set(SidecarSettings{HarnessEngine: "invalid"}); err == nil {
		t.Fatalf("expected error for invalid harness_engine")
	}
	if err := st.Set(SidecarSettings{}); err != nil {
		t.Fatal(err)
	}
	p2 := st.Get().Payload()
	if p2["harness_engine"] != "pi" || p2["pi_disabled"] != true {
		t.Fatalf("R1 bridge must emit harness_engine=pi and preserve pi_disabled=true on implicit clear: %v", p2)
	}
	if err := st.SetWithOptions(SidecarSettings{PiDisabled: boolPtr(false)}, SetSidecarOptions{ExplicitPiDisabled: true}); err != nil {
		t.Fatal(err)
	}
	p3 := st.Get().Payload()
	if p3["harness_engine"] != "pi" || p3["pi_disabled"] != false {
		t.Fatalf("explicit pi_disabled=false must clear circuit breaker while keeping harness_engine=pi: %v", p3)
	}
}
