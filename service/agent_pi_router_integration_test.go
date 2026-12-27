package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 需在 agent-sidecar 完成 npm ci，使用真实 Pi SDK、Go Router 和本地模拟上游。
func TestPiSDKRouterIntegration(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to exercise Pi SDK against the Go router")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch r.URL.Path {
		case "/v1/chat/completions":
			var body struct{ Model string }
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "main-model" || r.Header.Get("Authorization") != "Bearer upstream-main" {
				t.Error("invalid main model or upstream authentication")
			}
			_, _ = io.WriteString(w, "data: "+`{"id":"one","model":"main-model","choices":[{"index":0,"delta":{"role":"assistant","content":"main-ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
		case "/v1beta/models/sub-model:streamGenerateContent":
			if r.Header.Get("x-goog-api-key") != "upstream-sub" || r.URL.Query().Get("alt") != "sse" {
				t.Error("invalid subagent authentication or stream query")
			}
			_, _ = io.WriteString(w, "data: "+`{"candidates":[{"content":{"role":"model","parts":[{"text":"sub-ok"}]},"finishReason":"STOP"}]}`+"\n\n")
		default:
			t.Errorf("unexpected upstream path %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	router := NewAgentLLMRouter(nil, nil, nil)
	turn, token, err := router.RegisterTurn(&LLMRouteEntry{
		MainCreds: &AgentCredentials{APIProtocol: AgentAPIProtocolOpenAICompletions, BaseURL: upstream.URL + "/v1", Model: "main-model", APIKey: "upstream-main"},
		SubCreds:  &AgentCredentials{APIProtocol: AgentAPIProtocolGoogleGenerativeAI, BaseURL: upstream.URL + "/v1beta", Model: "sub-model", APIKey: "upstream-sub"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer router.UnregisterTurn(turn)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		router.ServeHTTPProxy(w, r, turn, strings.TrimPrefix(r.URL.Path, "/router"))
	}))
	defer proxy.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "--experimental-strip-types", "--input-type=module", "-e", `
import {buildPiModel, createProtocolStreamFn} from './src/harness/pi/models.ts';
const stream = createProtocolStreamFn({apiKey:process.env.PI_TEST_TOKEN, maxRetries:0});
for (const [role,apiProtocol] of [['main','openai-completions'],['sub','google-generative-ai']]) {
  const model = buildPiModel({role, apiProtocol, usingLlmRouter:true, baseUrl:process.env.PI_TEST_URL});
  const result = await stream(model,{messages:[{role:'user',content:'ping',timestamp:Date.now()}]},{}).result();
  if (!result.content.some(b => b.text === role+'-ok')) throw Error(role+' provider did not return expected text');
}
`)
	cmd.Dir = filepath.Join("..", "agent-sidecar")
	cmd.Env = append(os.Environ(), "PI_TEST_URL="+proxy.URL+"/router", "PI_TEST_TOKEN="+token)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Pi SDK request: %v %s", err, strings.ReplaceAll(string(out), token, "[redacted]"))
	}
}
