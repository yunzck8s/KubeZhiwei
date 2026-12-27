package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDirectLLMPersonalProviderUsesScopedClient(t *testing.T) {
	creds := &AgentCredentials{
		OwnerScope: AgentProviderOwnerScopePersonal,
		BaseURL:    "https://personal-provider.example",
		Model:      "model",
	}
	legacyTransport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("personal provider used the caller-supplied transport")
		return nil, nil
	})
	swapHTTPTransport(t, agentTitleHTTPClient, legacyTransport)
	scopedCalls := 0
	swapHTTPTransport(t, agentPersonalDirectHTTPClient, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		scopedCalls++
		if r.URL.Path != "/v1/messages" {
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
		rec := httptest.NewRecorder()
		rec.Header().Set("Location", "/v1/alternate")
		rec.WriteHeader(http.StatusTemporaryRedirect)
		return rec.Result(), nil
	}))

	_, err := CallAnthropicDirect(context.Background(), creds, DirectLLMRequest{
		UserPrompt: "test prompt",
		HTTPClient: &http.Client{Transport: legacyTransport},
	})
	if !errors.Is(err, errAgentRedirectBlocked) {
		t.Fatalf("direct call error = %v, want redirect blocked", err)
	}
	_, err = summarizeSessionTitleViaLLM(context.Background(), creds, "test prompt", "")
	if !errors.Is(err, errAgentRedirectBlocked) {
		t.Fatalf("title call error = %v, want redirect blocked", err)
	}
	if scopedCalls != 2 {
		t.Fatalf("scoped transport calls = %d, want one per request", scopedCalls)
	}
}

func TestDirectLLMCallAnthropicSuccessSSEAndHeaders(t *testing.T) {
	t.Run("auth_token_anthropic_sse_and_default_client", func(t *testing.T) {
		var gotPath, gotAuth, gotXKey, gotVer, gotUA, gotAccept, gotCT, gotModel, gotSystem, gotUser string
		var gotStream bool
		var gotMaxTokens float64

		swapHTTPTransport(t, agentTitleHTTPClient, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotXKey = r.Header.Get("x-api-key")
			gotVer = r.Header.Get("anthropic-version")
			gotUA = r.Header.Get("User-Agent")
			gotAccept = r.Header.Get("Accept")
			gotCT = r.Header.Get("Content-Type")

			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode payload: %v", err)
			}
			gotModel, _ = body["model"].(string)
			gotSystem, _ = body["system"].(string)
			gotStream, _ = body["stream"].(bool)
			gotMaxTokens, _ = body["max_tokens"].(float64)
			if msgs, ok := body["messages"].([]any); ok && len(msgs) == 1 {
				if m0, ok := msgs[0].(map[string]any); ok {
					gotUser, _ = m0["content"].(string)
				}
			}

			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "text/event-stream")
			rec.WriteHeader(http.StatusOK)
			fmt.Fprint(rec, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"先分析\"}}\n\n")
			fmt.Fprint(rec, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"text\",\"text\":\"{\\\"query\\\":\"}}\n\n")
			fmt.Fprint(rec, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"\\\"status:error\\\"}\"}}\n\n")
			fmt.Fprint(rec, "data: [DONE]\n\n")
			return rec.Result(), nil
		}))

		got, err := CallAnthropicDirect(context.Background(), &AgentCredentials{
			BaseURL:   "https://relay.example.com/anthropic/",
			AuthStyle: AgentAuthAuthToken,
			APIKey:    "tok-123",
			Model:     "glm-5.2[1m]",
		}, DirectLLMRequest{
			SystemPrompt: "你是日志 NLQ 翻译器",
			UserPrompt:   "查最近 15 分钟报错",
		})
		if err != nil {
			t.Fatalf("CallAnthropicDirect failed: %v", err)
		}
		// Must preserve raw text (e.g. JSON quotes) without title sanitization
		if got != `{"query":"status:error"}` {
			t.Fatalf("got raw text %q, want JSON preserved", got)
		}
		if gotPath != "/anthropic/v1/messages" {
			t.Fatalf("path=%q, want /anthropic/v1/messages", gotPath)
		}
		if gotAuth != "Bearer tok-123" || gotXKey != "" {
			t.Fatalf("auth headers mismatch: auth=%q x-api-key=%q", gotAuth, gotXKey)
		}
		if gotVer != "2023-06-01" || gotUA != "claude-cli/1.0.0 (external, cli)" || gotAccept != "text/event-stream, application/json" || gotCT != "application/json" {
			t.Fatalf("headers mismatch: ver=%q ua=%q accept=%q ct=%q", gotVer, gotUA, gotAccept, gotCT)
		}
		if gotModel != "glm-5.2" || !gotStream || int(gotMaxTokens) != 2048 || gotSystem != "你是日志 NLQ 翻译器" || gotUser != "查最近 15 分钟报错" {
			t.Fatalf("payload mismatch: model=%q stream=%v max=%v sys=%q user=%q", gotModel, gotStream, gotMaxTokens, gotSystem, gotUser)
		}
	})

	t.Run("x_api_key_custom_client_and_openai_sse_delta", func(t *testing.T) {
		var gotXKey, gotAuth, gotPath string
		customClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				gotPath = r.URL.Path
				gotXKey = r.Header.Get("x-api-key")
				gotAuth = r.Header.Get("Authorization")
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(rec, "data: {\"choices\":[{\"delta\":{\"content\":\"根因是 \"}}]}\n\n")
				fmt.Fprint(rec, "data: {\"choices\":[{\"delta\":{\"content\":\"Redis 连接超时。\"}}]}\n\n")
				return rec.Result(), nil
			}),
		}

		got, err := CallAnthropicDirect(context.Background(), &AgentCredentials{
			BaseURL:   "https://api.example.com/v1",
			AuthStyle: AgentAuthAPIKey,
			APIKey:    "sk-abc",
			Model:     "deepseek-v4-pro",
		}, DirectLLMRequest{
			UserPrompt: "总结以下错误",
			MaxTokens:  1024,
			HTTPClient: customClient,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "根因是 Redis 连接超时。" || gotXKey != "sk-abc" || gotAuth != "" || gotPath != "/v1/messages" {
			t.Fatalf("unexpected result: got=%q xkey=%q auth=%q path=%q", got, gotXKey, gotAuth, gotPath)
		}
	})
}

func TestDirectLLMCallAnthropicJSONFallback(t *testing.T) {
	t.Run("anthropic_json", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "application/json")
				fmt.Fprint(rec, `{"content":[{"type":"thinking","thinking":"..."},{"type":"text","text":"  \"原始输出保留空格与引号\"  "}]}`)
				return rec.Result(), nil
			}),
		}
		got, err := CallAnthropicDirect(context.Background(), &AgentCredentials{
			BaseURL: "https://relay.example.com",
			Model:   "claude-sonnet",
		}, DirectLLMRequest{UserPrompt: "test", HTTPClient: client})
		if err != nil {
			t.Fatal(err)
		}
		if got != `  "原始输出保留空格与引号"  ` {
			t.Fatalf("expected raw text without title sanitization, got %q", got)
		}
	})

	t.Run("openai_json_fallback", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "application/json")
				fmt.Fprint(rec, `{"choices":[{"message":{"content":"fallback-ok"}}]}`)
				return rec.Result(), nil
			}),
		}
		got, err := CallAnthropicDirect(context.Background(), &AgentCredentials{
			BaseURL: "https://relay.example.com",
			Model:   "gpt-proxy",
		}, DirectLLMRequest{UserPrompt: "test", HTTPClient: client})
		if err != nil || got != "fallback-ok" {
			t.Fatalf("got=%q err=%v", got, err)
		}
	})
}

func TestDirectLLMErrorsAndTimeout(t *testing.T) {
	if _, err := CallAnthropicDirect(context.Background(), nil, DirectLLMRequest{UserPrompt: "hi"}); err == nil {
		t.Fatal("expected error for nil creds")
	}
	if _, err := CallAnthropicDirect(context.Background(), &AgentCredentials{Model: "m"}, DirectLLMRequest{UserPrompt: "hi"}); err == nil {
		t.Fatal("expected error for empty BaseURL")
	}
	if _, err := CallAnthropicDirect(context.Background(), &AgentCredentials{BaseURL: "https://x.test"}, DirectLLMRequest{UserPrompt: "hi"}); err == nil {
		t.Fatal("expected error for empty Model")
	}
	if _, err := CallAnthropicDirect(context.Background(), &AgentCredentials{BaseURL: "https://x.test", Model: "m"}, DirectLLMRequest{UserPrompt: "   "}); err == nil {
		t.Fatal("expected error for empty UserPrompt")
	}

	t.Run("http_non_2xx", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(rec, "rate limit exceeded")
				return rec.Result(), nil
			}),
		}
		_, err := CallAnthropicDirect(context.Background(), &AgentCredentials{
			BaseURL: "https://relay.example.com",
			Model:   "m",
		}, DirectLLMRequest{UserPrompt: "hi", HTTPClient: client})
		if err == nil || !strings.Contains(err.Error(), "429") || !strings.Contains(err.Error(), "rate limit exceeded") {
			t.Fatalf("expected 429 error with snippet, got %v", err)
		}
	})

	t.Run("sse_error_event", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(rec, "event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"upstream overloaded\"}}\n\n")
				return rec.Result(), nil
			}),
		}
		_, err := CallAnthropicDirect(context.Background(), &AgentCredentials{
			BaseURL: "https://relay.example.com",
			Model:   "m",
		}, DirectLLMRequest{UserPrompt: "hi", HTTPClient: client})
		if err == nil || !strings.Contains(err.Error(), "upstream overloaded") {
			t.Fatalf("expected SSE error, got %v", err)
		}
	})

	t.Run("thinking_only_returns_error", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(rec, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"hidden\"}}\n\n")
				return rec.Result(), nil
			}),
		}
		_, err := CallAnthropicDirect(context.Background(), &AgentCredentials{
			BaseURL: "https://relay.example.com",
			Model:   "m",
		}, DirectLLMRequest{UserPrompt: "hi", HTTPClient: client})
		if err == nil {
			t.Fatal("expected error when no text content returned")
		}
	})

	t.Run("request_timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(150 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		_, err := CallAnthropicDirect(context.Background(), &AgentCredentials{
			BaseURL: srv.URL,
			Model:   "m",
		}, DirectLLMRequest{
			UserPrompt: "hi",
			Timeout:    30 * time.Millisecond,
			HTTPClient: srv.Client(),
		})
		if err == nil {
			t.Fatal("expected timeout error")
		}
	})
}

func TestDirectLLMResolveCredentialsAndHasCredentials(t *testing.T) {
	prevAgent := Agent
	t.Cleanup(func() { Agent = prevAgent })

	Agent = nil
	if HasDirectLLMCredentials() {
		t.Fatal("HasDirectLLMCredentials must be false when Agent is nil")
	}
	Agent = &AgentService{}
	if HasDirectLLMCredentials() {
		t.Fatal("HasDirectLLMCredentials must be false when Providers is nil")
	}
	if got := ResolveDirectLLMCredentials(nil, nil); got != nil {
		t.Fatalf("expected nil for nil service, got %+v", got)
	}

	store, err := NewAgentProviderStore(filepath.Join(t.TempDir(), "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	Agent = &AgentService{Providers: store}
	if HasDirectLLMCredentials() {
		t.Fatal("HasDirectLLMCredentials must be false when no providers exist")
	}

	sub, err := store.Create(AgentProvider{Template: AgentTemplateBailianTokenPlan, APIKey: "sk-sub"})
	if err != nil {
		t.Fatal(err)
	}
	payg, err := store.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-payg"})
	if err != nil {
		t.Fatal(err)
	}
	if !HasDirectLLMCredentials() {
		t.Fatal("HasDirectLLMCredentials must be true when enabled provider exists")
	}

	_ = store.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: sub.ID, Effort: AgentEffortHigh},
	})
	pool := ResolveDirectLLMCredentials(Agent, &AgentSession{ProviderID: "shell"})
	if len(pool) != 2 || pool[0].ProviderID != payg.ID || pool[1].ProviderID != sub.ID {
		t.Fatalf("expected payg before subscription and shell skipped, got %+v", pool)
	}
}

func TestDirectLLMRetryableAndStopReasonAndResponsesSSE(t *testing.T) {
	retryCases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{context.Canceled, false},
		{errAgentRedirectBlocked, false},
		{errDirectLLMEmptyText, true},
		{io.EOF, true},
		{io.ErrUnexpectedEOF, true},
		{&directLLMStatusError{StatusCode: http.StatusBadRequest}, false},
		{&directLLMStatusError{StatusCode: http.StatusUnauthorized}, false},
		{&directLLMStatusError{StatusCode: http.StatusForbidden}, false},
		{&directLLMStatusError{StatusCode: http.StatusNotFound}, false},
		{&directLLMStatusError{StatusCode: http.StatusRequestTimeout}, true},
		{&directLLMStatusError{StatusCode: http.StatusTooManyRequests, Snippet: "rate limit"}, true},
		{&directLLMStatusError{StatusCode: http.StatusTooManyRequests, Snippet: "insufficient_quota"}, false},
		{&directLLMStatusError{StatusCode: http.StatusInternalServerError}, true},
		{&directLLMStatusError{StatusCode: http.StatusBadGateway}, true},
		{&directLLMStatusError{StatusCode: http.StatusServiceUnavailable}, true},
		{&directLLMStatusError{StatusCode: http.StatusGatewayTimeout}, true},
	}
	for _, tc := range retryCases {
		if got := isRetryableDirectLLMError(tc.err); got != tc.want {
			t.Fatalf("isRetryableDirectLLMError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}

	if r := readDirectStopReason([]byte(`{"stop_reason":"max_tokens"}`)); r != "max_tokens" {
		t.Fatalf("anthropic stop_reason=%q", r)
	}
	if r := readDirectStopReason([]byte("data: {\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n")); r != "end_turn" {
		t.Fatalf("anthropic sse stop_reason=%q", r)
	}
	if r := readDirectStopReason([]byte("data: {\"choices\":[{\"finish_reason\":\"length\"}]}\n\n")); r != "length" {
		t.Fatalf("openai finish_reason=%q", r)
	}
	if r := readDirectStopReason([]byte(`{"response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`)); r != "max_tokens" {
		t.Fatalf("responses incomplete stop_reason=%q", r)
	}

	got, err := parseAnthropicDirectResponse("text/event-stream", []byte("data: {\"type\":\"response.output_text.done\",\"text\":\"ok-done\"}\n\n"))
	if err != nil || got != "ok-done" {
		t.Fatalf("output_text.done got=%q err=%v", got, err)
	}
	if _, err := parseAnthropicDirectResponse("text/event-stream", []byte("data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"message\":\"upstream fail\"}}}\n\n")); err == nil || !strings.Contains(err.Error(), "upstream fail") {
		t.Fatalf("expected response.failed error, got %v", err)
	}
}
