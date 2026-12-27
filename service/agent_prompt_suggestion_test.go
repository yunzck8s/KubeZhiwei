package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestSanitizePromptSuggestionAll15Guards(t *testing.T) {
	baseDigest := promptSuggestionTurnDigest{
		SessionID:      "s-1",
		TurnID:         "t-1",
		UserID:         "u-alice",
		PermissionMode: "auto",
		HasWriteTools:  true,
		UserMessage:    "查看 payment-api Pod 日志",
	}

	cases := []struct {
		name   string
		raw    string
		digest promptSuggestionTurnDigest
		want   string
	}{
		// Guard 1: <think> stripping (closed + unclosed trailing)
		{
			name:   "closed think tag stripped",
			raw:    "<think>先分析一下 payment-api 状态\n应该查重启事件</think>\n{\"suggestion\":\"查看 payment-api 最近事件\"}",
			digest: baseDigest,
			want:   "查看 payment-api 最近事件",
		},
		{
			name:   "closed think tag uppercase case-insensitive",
			raw:    "<THINK>internal reasoning</THINK>{\"suggestion\":\"检查 payment-api 内存限制\"}",
			digest: baseDigest,
			want:   "检查 payment-api 内存限制",
		},
		{
			name:   "unclosed trailing think tag stripped",
			raw:    "{\"suggestion\":\"查看 order-svc 日志\"}<think>没写完的推理",
			digest: baseDigest,
			want:   "查看 order-svc 日志",
		},
		{
			name:   "only unclosed think tag returns empty",
			raw:    "<think>推理一直没结束",
			digest: baseDigest,
			want:   "",
		},

		// Guard 2: JSON parsing & fallback
		{
			name:   "valid JSON empty suggestion stays silent",
			raw:    `{"suggestion":""}`,
			digest: baseDigest,
			want:   "",
		},
		{
			name:   "valid JSON fenced code block",
			raw:    "```json\n{\"suggestion\":\"对比 payment-api 上个版本镜像\"}\n```",
			digest: baseDigest,
			want:   "对比 payment-api 上个版本镜像",
		},
		{
			name:   "valid JSON without suggestion key stays silent",
			raw:    `{"other":"foo"}`,
			digest: baseDigest,
			want:   "",
		},
		{
			name:   "plain non-JSON fallback first line",
			raw:    "查看 payment-api 的 Describe 事件\n第二行应该忽略",
			digest: baseDigest,
			want:   "查看 payment-api 的 Describe 事件",
		},

		// Guard 3: Surrounding quotes & prefixes
		{
			name:   "strip prefixes and quotes",
			raw:    `{"suggestion":"下一步：“查看 payment-api OOM 记录”"}`,
			digest: baseDigest,
			want:   "查看 payment-api OOM 记录",
		},
		{
			name:   "strip English Next prefix",
			raw:    `{"suggestion":"Next: \"check payment-api events\""}`,
			digest: baseDigest,
			want:   "check payment-api events",
		},
		{
			name:   "strip chinese 建议： prefix",
			raw:    `{"suggestion":"建议：排查 payment-api 数据库连接池"}`,
			digest: baseDigest,
			want:   "排查 payment-api 数据库连接池",
		},

		// Guard 4: Reject newline / CR / markdown
		{
			name:   "reject newline inside JSON string",
			raw:    `{"suggestion":"第一行\n第二行"}`,
			digest: baseDigest,
			want:   "",
		},
		{
			name:   "reject carriage return",
			raw:    "{\"suggestion\":\"第一行\\r第二行\"}",
			digest: baseDigest,
			want:   "",
		},
		{
			name:   "reject code fence inside suggestion",
			raw:    "{\"suggestion\":\"```kubectl get pods```\"}",
			digest: baseDigest,
			want:   "",
		},
		{
			name:   "reject bold markdown",
			raw:    `{"suggestion":"查看 **payment-api** 日志"}`,
			digest: baseDigest,
			want:   "",
		},
		{
			name:   "reject heading markdown",
			raw:    `{"suggestion":"## 查看日志"}`,
			digest: baseDigest,
			want:   "",
		},
		{
			name:   "reject bullet prefix",
			raw:    `{"suggestion":"- 查看 payment-api 日志"}`,
			digest: baseDigest,
			want:   "",
		},
		{
			name:   "reject numbered list prefix",
			raw:    `{"suggestion":"1. 查看 payment-api 日志"}`,
			digest: baseDigest,
			want:   "",
		},

		// Guard 5: Meta / silence tokens
		{name: "silence none", raw: `{"suggestion":"none"}`, digest: baseDigest, want: ""},
		{name: "silence null", raw: `{"suggestion":"NULL"}`, digest: baseDigest, want: ""},
		{name: "silence n/a", raw: `{"suggestion":"n/a"}`, digest: baseDigest, want: ""},
		{name: "silence 无建议", raw: `{"suggestion":"无建议"}`, digest: baseDigest, want: ""},
		{name: "silence 保持沉默", raw: `{"suggestion":"保持沉默"}`, digest: baseDigest, want: ""},
		{name: "silence done", raw: `{"suggestion":"done"}`, digest: baseDigest, want: ""},

		// Guard 6: Error leaks
		{name: "reject api error", raw: `{"suggestion":"API error occurred"}`, digest: baseDigest, want: ""},
		{name: "reject invalid api key", raw: `{"suggestion":"invalid api key provided"}`, digest: baseDigest, want: ""},
		{name: "reject rate limit", raw: `{"suggestion":"rate limit exceeded"}`, digest: baseDigest, want: ""},
		{name: "reject prompt is too long", raw: `{"suggestion":"prompt is too long"}`, digest: baseDigest, want: ""},
		{name: "reject http 502", raw: `{"suggestion":"HTTP 502 bad gateway"}`, digest: baseDigest, want: ""},
		{name: "reject upstream error", raw: `{"suggestion":"upstream timeout"}`, digest: baseDigest, want: ""},

		// Guard 7: Multi-sentence rejection
		{
			name:   "reject two chinese sentences",
			raw:    `{"suggestion":"先看日志。再查事件"}`,
			digest: baseDigest,
			want:   "",
		},
		{
			name:   "reject two sentences with question mark",
			raw:    `{"suggestion":"要看日志吗？还是看事件"}`,
			digest: baseDigest,
			want:   "",
		},
		{
			name:   "reject two english sentences",
			raw:    `{"suggestion":"Check pod logs. Then check events"}`,
			digest: baseDigest,
			want:   "",
		},

		// Guard 8: Strip trailing 。 but keep ? / ？
		{
			name:   "strip trailing chinese period",
			raw:    `{"suggestion":"查看 payment-api 的 CrashLoop 事件。"}`,
			digest: baseDigest,
			want:   "查看 payment-api 的 CrashLoop 事件",
		},
		{
			name:   "keep trailing question mark",
			raw:    `{"suggestion":"需要对比 payment-api 昨天的流量吗？"}`,
			digest: baseDigest,
			want:   "需要对比 payment-api 昨天的流量吗？",
		},

		// Guard 9: Length bounds
		{
			name:   "reject too short non-command",
			raw:    `{"suggestion":"日志"}`,
			digest: baseDigest,
			want:   "",
		},
		{
			name:   "allow short slash command",
			raw:    `{"suggestion":"/ps"}`,
			digest: baseDigest,
			want:   "/ps",
		},
		{
			name:   "reject too long >48 runes",
			raw:    fmt.Sprintf(`{"suggestion":"%s"}`, strings.Repeat("查", 49)),
			digest: baseDigest,
			want:   "",
		},
		{
			name:   "allow exact 48 runes",
			raw:    fmt.Sprintf(`{"suggestion":"%s"}`, strings.Repeat("查", 48)),
			digest: baseDigest,
			want:   strings.Repeat("查", 48),
		},

		// Guard 10: Evaluative / polite
		{name: "reject 谢谢", raw: `{"suggestion":"谢谢你的帮助"}`, digest: baseDigest, want: ""},
		{name: "reject 好的", raw: `{"suggestion":"好的，明白了"}`, digest: baseDigest, want: ""},
		{name: "reject thanks", raw: `{"suggestion":"Thanks for the analysis"}`, digest: baseDigest, want: ""},
		{name: "reject looks good", raw: `{"suggestion":"Looks good!"}`, digest: baseDigest, want: ""},
		{name: "reject great", raw: `{"suggestion":"Great"}`, digest: baseDigest, want: ""},
		{name: "reject 太棒了", raw: `{"suggestion":"太棒了！"}`, digest: baseDigest, want: ""},

		// Guard 11: Assistant voice
		{name: "reject 我可以", raw: `{"suggestion":"我可以帮你查 payment-api"}`, digest: baseDigest, want: ""},
		{name: "reject 让我", raw: `{"suggestion":"让我检查一下事件"}`, digest: baseDigest, want: ""},
		{name: "reject 建议您", raw: `{"suggestion":"建议您重启 payment-api"}`, digest: baseDigest, want: ""},
		{name: "reject let me", raw: `{"suggestion":"Let me check the logs"}`, digest: baseDigest, want: ""},
		{name: "reject i'll", raw: `{"suggestion":"I'll inspect payment-api"}`, digest: baseDigest, want: ""},
		{name: "reject you can", raw: `{"suggestion":"You can run kubectl logs"}`, digest: baseDigest, want: ""},
		{name: "reject sure,", raw: `{"suggestion":"Sure, let's check events"}`, digest: baseDigest, want: ""},

		// Guard 12: Vague boilerplate
		{name: "reject 继续排查", raw: `{"suggestion":"继续排查"}`, digest: baseDigest, want: ""},
		{name: "reject 下一步", raw: `{"suggestion":"下一步"}`, digest: baseDigest, want: ""},
		{name: "reject continue", raw: `{"suggestion":"continue"}`, digest: baseDigest, want: ""},
		{name: "reject next step", raw: `{"suggestion":"Next step"}`, digest: baseDigest, want: ""},

		// Guard 13: Duplicate of clean user message
		{
			name:   "reject normalized duplicate of user message",
			raw:    `{"suggestion":"查看 payment-api pod 日志！"}`,
			digest: baseDigest,
			want:   "",
		},

		// Guard 14: Readonly mutation guard
		{
			name:   "readonly rejects chinese 重启",
			raw:    `{"suggestion":"重启 payment-api Deployment"}`,
			digest: promptSuggestionTurnDigest{PermissionMode: "readonly", HasWriteTools: false, UserMessage: "排查 OOM"},
			want:   "",
		},
		{
			name:   "no-write rejects kubectl delete",
			raw:    `{"suggestion":"kubectl delete pod payment-api-abc"}`,
			digest: promptSuggestionTurnDigest{PermissionMode: "auto", HasWriteTools: false, UserMessage: "排查 OOM"},
			want:   "",
		},
		{
			name:   "readonly rejects helm upgrade",
			raw:    `{"suggestion":"helm upgrade payment ./chart"}`,
			digest: promptSuggestionTurnDigest{PermissionMode: "readonly", HasWriteTools: true, UserMessage: "排查 OOM"},
			want:   "",
		},
		{
			name:   "readonly allows read-only suggestion",
			raw:    `{"suggestion":"查看 payment-api 上次退出码"}`,
			digest: promptSuggestionTurnDigest{PermissionMode: "readonly", HasWriteTools: false, UserMessage: "排查 OOM"},
			want:   "查看 payment-api 上次退出码",
		},
		{
			name:   "writable allows restart suggestion",
			raw:    `{"suggestion":"重启 payment-api Deployment"}`,
			digest: baseDigest,
			want:   "重启 payment-api Deployment",
		},

		// Guard 15: SanitizeAuditText redacts credentials
		{
			name:   "redact token in suggestion",
			raw:    `{"suggestion":"curl --token=supersecret123 /healthz"}`,
			digest: baseDigest,
			want:   "curl --token=***REDACTED*** /healthz",
		},
		// Embedded JSON + matched outer pairs + URL query ?
		{
			name:   "preserve embedded JSON inside suggestion",
			raw:    `{"suggestion":"curl -d '{\"ok\":true}' http://api/check"}`,
			digest: baseDigest,
			want:   `curl -d '{"ok":true}' http://api/check`,
		},
		{
			name:   "preserve plain text with embedded JSON object lacking suggestion key",
			raw:    `curl -d '{"ok":true}' http://api/check`,
			digest: baseDigest,
			want:   `curl -d '{"ok":true}' http://api/check`,
		},
		{
			name:   "preserve trailing single quote in kubectl selector",
			raw:    `{"suggestion":"kubectl get pods -l 'app=order-svc'"}`,
			digest: baseDigest,
			want:   `kubectl get pods -l 'app=order-svc'`,
		},
		{
			name:   "preserve trailing double quote in grep command",
			raw:    `{"suggestion":"kubectl logs deploy/api | grep \"OOM\""}`,
			digest: baseDigest,
			want:   `kubectl logs deploy/api | grep "OOM"`,
		},
		{
			name:   "preserve trailing chinese corner bracket",
			raw:    `{"suggestion":"排查报错「CrashLoopBackOff」"}`,
			digest: baseDigest,
			want:   `排查报错「CrashLoopBackOff」`,
		},
		{
			name:   "allow URL query parameter question mark",
			raw:    `{"suggestion":"curl https://svc/health?detail=1"}`,
			digest: baseDigest,
			want:   `curl https://svc/health?detail=1`,
		},
		{
			name:   "reject english multi-sentence with question mark and space",
			raw:    `{"suggestion":"Check pod logs? Check events"}`,
			digest: baseDigest,
			want:   ``,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizePromptSuggestion(tc.raw, tc.digest)
			if got != tc.want {
				t.Fatalf("sanitizePromptSuggestion(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestPromptSuggestionCollectorAndHeadTailTruncation(t *testing.T) {
	var c promptSuggestionCollector
	for i := 0; i < 15; i++ {
		c.ObserveSSE("tool_call_start", json.RawMessage(fmt.Sprintf(
			`{"id":"tu-%d","name":"k8s_get_pods","input":{"namespace":"prod","pod":"api-%d","command":"echo --password=mysecret"}}`,
			i, i,
		)))
	}
	c.ObserveSSE("tool_call_result", json.RawMessage(`{"tool_use_id":"tu-1","is_error":true,"preview":"OOMKilled exit 137"}`))
	c.ObserveSSE("tool_permission_denied", json.RawMessage(`{"tool_use_id":"tu-2","tool_name":"k8s_delete_pod","reason":"readonly mode"}`))
	c.ObserveSSE("max_turns_paused", json.RawMessage(`{}`))

	head := strings.Repeat("H", 400)
	mid := strings.Repeat("M", 500)
	tail := strings.Repeat("T", 1600)
	longReply := head + mid + tail

	sess := &AgentSession{ID: "s-1", OwnerUserID: "u-alice", SourceCluster: "c1", SourceNamespace: "prod"}
	req := &AgentChatRequest{
		Message:        "排查 api 服务异常 [已上传附件至工作区：dump.log]",
		PermissionMode: "auto",
		Context:        &AgentChatContext{Cluster: "qatest", Namespace: "orders"},
	}
	scope := &AgentExecutionScope{
		ScopeVersion:    AgentScopeVersionV2,
		HasAnyWriteTool: false,
		ReadOnlyCeiling: true,
	}

	digest := c.Build(sess, "t-1", "u-alice", req, "prod-east", scope, longReply)
	if len(digest.Tools) != promptSuggestionMaxTools {
		t.Fatalf("expected tools capped at %d, got %d", promptSuggestionMaxTools, len(digest.Tools))
	}
	if !digest.MaxTurnsPaused {
		t.Fatal("expected MaxTurnsPaused=true")
	}
	if digest.Cluster != "prod-east" || digest.Namespace != "orders" {
		t.Fatalf("unexpected cluster/namespace: %q/%q", digest.Cluster, digest.Namespace)
	}
	if digest.HasWriteTools {
		t.Fatal("expected HasWriteTools=false when ReadOnlyCeiling=true")
	}
	if strings.Contains(digest.UserMessage, "已上传附件") {
		t.Fatalf("expected attachment note stripped, got %q", digest.UserMessage)
	}
	if !digest.Tools[1].IsError || !strings.Contains(digest.Tools[1].ErrorSnippet, "OOMKilled") {
		t.Fatalf("expected tool 1 error captured, got %+v", digest.Tools[1])
	}
	if !digest.Tools[2].IsError || !strings.Contains(digest.Tools[2].ErrorSnippet, "denied: readonly mode") {
		t.Fatalf("expected tool 2 denied captured, got %+v", digest.Tools[2])
	}
	if strings.Contains(digest.Tools[0].Target, "mysecret") {
		t.Fatalf("expected secret redacted from tool target, got %q", digest.Tools[0].Target)
	}
	wantReply := head + "\n...\n" + tail
	if digest.AssistantReply != wantReply {
		t.Fatalf("head+tail truncation mismatch: len=%d want=%d prefix=%q suffix=%q",
			len([]rune(digest.AssistantReply)), len([]rune(wantReply)),
			digest.AssistantReply[:10], digest.AssistantReply[len(digest.AssistantReply)-10:])
	}
	prompt := buildPromptSuggestionUserPrompt(digest)
	if !strings.Contains(prompt, "MaxTurnsPaused: true") || !strings.Contains(prompt, "HasWriteTools: false") {
		t.Fatalf("user prompt missing expected metadata:\n%s", prompt)
	}
}

func TestPromptSuggestionUserEventsStrictSelfOnly(t *testing.T) {
	hub := NewAgentUserEventsHub(nil, nil)
	alice := &store.Principal{User: store.UserSummary{ID: "u-alice"}}
	bob := &store.Principal{User: store.UserSummary{ID: "u-bob"}}
	superAdmin := &store.Principal{User: store.UserSummary{ID: "u-admin", IsSuperAdmin: true}}

	_, aliceCh, cancelAlice := hub.Subscribe(alice)
	defer cancelAlice()
	_, bobCh, cancelBob := hub.Subscribe(bob)
	defer cancelBob()
	_, adminCh, cancelAdmin := hub.Subscribe(superAdmin)
	defer cancelAdmin()

	hub.PublishPromptSuggestion(context.Background(), "u-alice", AgentPromptSuggestionEvent{
		SessionID:  "s-1",
		TurnID:     "t-1",
		Suggestion: "查看 payment-api 内存趋势",
	})

	select {
	case ev := <-aliceCh:
		if ev.Type != "prompt_suggestion" || ev.PromptSuggestion == nil || ev.PromptSuggestion.Suggestion != "查看 payment-api 内存趋势" {
			t.Fatalf("unexpected alice event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("alice did not receive prompt_suggestion")
	}

	select {
	case ev := <-bobCh:
		t.Fatalf("bob MUST NOT receive alice prompt_suggestion, got %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}
	select {
	case ev := <-adminCh:
		t.Fatalf("superadmin MUST NOT receive alice prompt_suggestion, got %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}
}

func TestResolvePromptSuggestionCredsOrderAndSubscription(t *testing.T) {
	sub := &AgentCredentials{ProviderID: "p-sub", Model: "claude-haiku", OwnerScope: AgentProviderOwnerScopePlatform}
	main := &AgentCredentials{ProviderID: "p-main", Model: "minimax-m2", OwnerScope: AgentProviderOwnerScopePlatform}
	dupSub := &AgentCredentials{ProviderID: "p-sub", Model: "claude-haiku", OwnerScope: AgentProviderOwnerScopePlatform}
	shell := &AgentCredentials{ProviderID: "shell", Model: "bash"}
	bobBYOK := &AgentCredentials{ProviderID: "p-bob", Model: "gpt-4o", OwnerScope: AgentProviderOwnerScopePersonal, OwnerUserID: "u-bob"}
	aliceBYOK := &AgentCredentials{ProviderID: "p-alice", Model: "claude-sonnet", OwnerScope: AgentProviderOwnerScopePersonal, OwnerUserID: "u-alice"}

	got := resolvePromptSuggestionCreds(nil, &AgentSession{ID: "s-1", OwnerUserID: "u-alice"}, "u-alice", main, sub)
	if len(got) != 2 || got[0].ProviderID != "p-sub" || got[1].ProviderID != "p-main" {
		t.Fatalf("expected [p-sub p-main], got %+v", got)
	}

	// Dedup by ProviderID + Model, skip shell
	got2 := resolvePromptSuggestionCreds(nil, nil, "u-alice", dupSub, sub)
	if len(got2) != 1 || got2[0].ProviderID != "p-sub" {
		t.Fatalf("expected deduped [p-sub], got %+v", got2)
	}
	got3 := resolvePromptSuggestionCreds(nil, nil, "u-alice", main, shell)
	if len(got3) != 1 || got3[0].ProviderID != "p-main" {
		t.Fatalf("expected shell skipped and subscription main retained, got %+v", got3)
	}
	// Personal BYOK strictly isolated by actorUserID
	got4 := resolvePromptSuggestionCreds(nil, &AgentSession{ID: "s-1", OwnerUserID: "u-alice"}, "u-alice", bobBYOK, aliceBYOK)
	if len(got4) != 1 || got4[0].ProviderID != "p-alice" {
		t.Fatalf("expected foreign BYOK dropped and own BYOK retained, got %+v", got4)
	}
	// System actor returns nil
	if got5 := resolvePromptSuggestionCreds(nil, &AgentSession{ID: "s-1", OwnerUserID: "system:investigate"}, "system:investigate", main, sub); len(got5) != 0 {
		t.Fatalf("expected nil creds for system actor, got %+v", got5)
	}
}

func TestPromptSuggestionSystemSessionIsolation(t *testing.T) {
	provStore, err := NewAgentProviderStore(t.TempDir() + "/providers.json")
	if err != nil {
		t.Fatalf("NewAgentProviderStore failed: %v", err)
	}
	// Platform private (system-only) provider must NOT be usable by human actor in system:investigate session
	sysPriv, err := provStore.Create(AgentProvider{
		Name:       "System Private",
		Template:   AgentTemplateCustom,
		BaseURL:    "https://api.example.com",
		AuthStyle:  AgentAuthAPIKey,
		APIKey:     "sk-sys-test-123456",
		OwnerScope: AgentProviderOwnerScopePlatform,
		ShareMode:  AgentProviderShareModePrivate,
		Enabled:    true,
		Models:     []AgentModel{{ID: "sys-model", ContextWindow: 128000}},
	})
	if err != nil {
		t.Fatalf("create platform private provider failed: %v", err)
	}
	// Foreign personal BYOK provider owned by alice
	if _, err := provStore.Create(AgentProvider{
		Name:        "Alice BYOK",
		Template:    AgentTemplateCustom,
		BaseURL:     "https://api.example.com",
		AuthStyle:   AgentAuthAPIKey,
		APIKey:      "sk-alice-test-123456",
		OwnerScope:  AgentProviderOwnerScopePersonal,
		OwnerUserID: "u-alice",
		ShareMode:   AgentProviderShareModePrivate,
		Enabled:     true,
		Models:      []AgentModel{{ID: "alice-model", ContextWindow: 128000}},
	}); err != nil {
		t.Fatalf("create alice BYOK provider failed: %v", err)
	}
	// Platform all-users provider IS usable by Bob
	shared, err := provStore.Create(AgentProvider{
		Name:       "Shared Platform",
		Template:   AgentTemplateCustom,
		BaseURL:    "https://api.example.com",
		AuthStyle:  AgentAuthAPIKey,
		APIKey:     "sk-shared-test-123456",
		OwnerScope: AgentProviderOwnerScopePlatform,
		ShareMode:  AgentProviderShareModeAllUsers,
		Enabled:    true,
		Models:     []AgentModel{{ID: "shared-model", ContextWindow: 128000}},
	})
	if err != nil {
		t.Fatalf("create shared provider failed: %v", err)
	}

	s := &AgentService{Providers: provStore}
	invSess := &AgentSession{
		ID:          "s-inv",
		Kind:        AgentSessionKindInvestigate,
		OwnerUserID: "system:investigate",
		ProviderID:  sysPriv.ID,
		ModelID:     "sys-model",
	}
	got := resolvePromptSuggestionCreds(s, invSess, "u-bob", nil, nil)
	if len(got) != 1 || got[0].ProviderID != shared.ID {
		ids := make([]string, 0, len(got))
		for _, c := range got {
			ids = append(ids, c.ProviderID)
		}
		t.Fatalf("human user in system:investigate session must only see [%s], got %v", shared.ID, ids)
	}
}

func TestPromptSuggestionExplicitSilenceStopsFallback(t *testing.T) {
	var mu sync.Mutex
	var called []string

	s := &AgentService{
		UserEvents: NewAgentUserEventsHub(nil, nil),
		promptSuggester: func(_ context.Context, creds *AgentCredentials, _ promptSuggestionTurnDigest) (string, error) {
			mu.Lock()
			called = append(called, creds.ProviderID)
			mu.Unlock()
			if creds.ProviderID == "p-sub" {
				return `{"suggestion":""}`, nil
			}
			return `{"suggestion":"不该调用的后备建议"}`, nil
		},
	}

	digest := promptSuggestionTurnDigest{
		SessionID:       "s-1",
		TurnID:          "t-1",
		UserID:          "u-alice",
		UserMessage:     "帮我排查 payment-api 为什么重启",
		AssistantReply:  strings.Repeat("已排查完根因为 OOM。", 5),
		HasWriteTools:   true,
		SessionSnapshot: &AgentSession{ID: "s-1", OwnerUserID: "u-alice"},
	}
	sub := &AgentCredentials{ProviderID: "p-sub", Model: "m1"}
	main := &AgentCredentials{ProviderID: "p-main", Model: "m2"}

	s.generatePostTurnPromptSuggestionAsync(digest, main, sub, true)

	mu.Lock()
	defer mu.Unlock()
	if len(called) != 1 || called[0] != "p-sub" {
		t.Fatalf("explicit silence must stop fallback; called=%v", called)
	}
	if got := s.GetPromptSuggestionForUser(context.Background(), "s-1", "u-alice"); got != nil {
		t.Fatalf("expected no cached suggestion on silence, got %+v", got)
	}

	// Upstream error DOES fall back to next credential
	called = nil
	s.promptSuggester = func(_ context.Context, creds *AgentCredentials, _ promptSuggestionTurnDigest) (string, error) {
		called = append(called, creds.ProviderID)
		if creds.ProviderID == "p-sub" {
			return "", errors.New("upstream 503")
		}
		return `{"suggestion":"查看 payment-api 内存曲线"}`, nil
	}
	digest.TurnID = "t-2"
	s.generatePostTurnPromptSuggestionAsync(digest, main, sub, true)
	if len(called) != 2 || called[0] != "p-sub" || called[1] != "p-main" {
		t.Fatalf("upstream error must fallback to main; called=%v", called)
	}
	got := s.GetPromptSuggestionForUser(context.Background(), "s-1", "u-alice")
	if got == nil || got.Suggestion != "查看 payment-api 内存曲线" {
		t.Fatalf("expected fallback suggestion cached, got %+v", got)
	}
}

func TestPromptSuggestionSkipGatesAndDedup(t *testing.T) {
	var calls atomic.Int32
	s := &AgentService{
		promptSuggester: func(_ context.Context, _ *AgentCredentials, _ promptSuggestionTurnDigest) (string, error) {
			calls.Add(1)
			return `{"suggestion":"查看 order-api 日志"}`, nil
		},
	}
	main := &AgentCredentials{ProviderID: "p-main", Model: "m1"}
	base := promptSuggestionTurnDigest{
		SessionID:       "s-1",
		TurnID:          "t-1",
		UserID:          "u-alice",
		UserMessage:     "排查 order-api 延迟升高问题",
		AssistantReply:  strings.Repeat("已定位到数据库慢查询导致延迟升高。", 4),
		HasWriteTools:   true,
		SessionSnapshot: &AgentSession{ID: "s-1", OwnerUserID: "u-alice"},
	}

	// system user
	d := base
	d.UserID = "system:schedule"
	s.generatePostTurnPromptSuggestionAsync(d, main, nil, false)

	// trivial greeting
	d = base
	d.UserMessage = "你好"
	s.generatePostTurnPromptSuggestionAsync(d, main, nil, false)

	// empty reply
	d = base
	d.AssistantReply = "   "
	s.generatePostTurnPromptSuggestionAsync(d, main, nil, false)

	// 0-tool short reply (< 30 runes)
	d = base
	d.Tools = nil
	d.AssistantReply = "当前一切正常，无需处理。"
	s.generatePostTurnPromptSuggestionAsync(d, main, nil, false)

	if calls.Load() != 0 {
		t.Fatalf("skip gates should block all calls, got %d", calls.Load())
	}

	// Valid call runs once; duplicate (sessionID, turnID) skipped
	s.generatePostTurnPromptSuggestionAsync(base, main, nil, false)
	s.generatePostTurnPromptSuggestionAsync(base, main, nil, false)
	if calls.Load() != 1 {
		t.Fatalf("expected exactly 1 call after dedup, got %d", calls.Load())
	}
}

func TestPromptSuggestionStaleTurnGuardAndCacheClear(t *testing.T) {
	broker := &agentTurnBroker{
		turns: map[string]*LiveTurn{
			"s-1": {sessionID: "s-1", turnID: "t-newer"},
		},
	}
	s := &AgentService{
		Broker:     broker,
		UserEvents: NewAgentUserEventsHub(nil, nil),
		promptSuggester: func(_ context.Context, _ *AgentCredentials, _ promptSuggestionTurnDigest) (string, error) {
			return `{"suggestion":"查看 payment-api 最新指标"}`, nil
		},
	}
	alice := &store.Principal{User: store.UserSummary{ID: "u-alice"}}
	_, ch, cancel := s.UserEvents.Subscribe(alice)
	defer cancel()

	main := &AgentCredentials{ProviderID: "p-main", Model: "m1"}
	digest := promptSuggestionTurnDigest{
		SessionID:       "s-1",
		TurnID:          "t-old",
		UserID:          "u-alice",
		UserMessage:     "排查 payment-api 502 错误",
		AssistantReply:  strings.Repeat("发现 upstream 连接重置。", 4),
		HasWriteTools:   true,
		SessionSnapshot: &AgentSession{ID: "s-1", OwnerUserID: "u-alice"},
	}

	// Newer turn active -> MUST abort without caching or publishing
	s.generatePostTurnPromptSuggestionAsync(digest, main, nil, false)
	if got := s.GetPromptSuggestionForUser(context.Background(), "s-1", "u-alice"); got != nil {
		t.Fatalf("stale turn must not cache suggestion, got %+v", got)
	}
	select {
	case ev := <-ch:
		t.Fatalf("stale turn must not publish event, got %+v", ev)
	case <-time.After(60 * time.Millisecond):
	}

	// Current turn matches -> caches + readable only by same user + Clear deletes it
	digest.TurnID = "t-newer"
	s.generatePostTurnPromptSuggestionAsync(digest, main, nil, false)
	if got := s.GetPromptSuggestionForUser(context.Background(), "s-1", "u-alice"); got == nil || got.TurnID != "t-newer" {
		t.Fatalf("expected active turn suggestion cached, got %+v", got)
	}
	if got := s.GetPromptSuggestionForUser(context.Background(), "s-1", "u-bob"); got != nil {
		t.Fatalf("bob must not read alice cached suggestion, got %+v", got)
	}
	s.ClearPromptSuggestion(context.Background(), "s-1", "u-alice")
	if got := s.GetPromptSuggestionForUser(context.Background(), "s-1", "u-alice"); got != nil {
		t.Fatalf("expected suggestion cleared, got %+v", got)
	}

	// Finished Turn 2 in broker.Get(sid) (ActiveTurnID == "") still blocks stale Turn 1
	brokerFinished := &agentTurnBroker{
		turns: map[string]*LiveTurn{
			"s-2": {sessionID: "s-2", turnID: "t-2-done", done: true, endedAt: time.Now()},
		},
	}
	s.Broker = brokerFinished
	digest2 := digest
	digest2.SessionID = "s-2"
	digest2.TurnID = "t-1-stale"
	s.generatePostTurnPromptSuggestionAsync(digest2, main, nil, false)
	if got := s.GetPromptSuggestionForUser(context.Background(), "s-2", "u-alice"); got != nil {
		t.Fatalf("finished newer turn must block stale suggestion, got %+v", got)
	}
}

func TestPromptSuggestionCacheClearCycleNoLiveEviction(t *testing.T) {
	var cache promptSuggestionCache
	now := time.Now()
	liveEv := AgentPromptSuggestionEvent{SessionID: "s-live", TurnID: "t-live", Suggestion: "查看 live-pod 状态"}
	for i := 0; i < promptSuggestionMemCap+100; i++ {
		cache.setMem("s-live", "u-alice", liveEv, now)
		cache.deleteMem("s-live", "u-alice")
	}
	// Insert final live entry after >512 clear+set cycles
	cache.setMem("s-live", "u-alice", liveEv, now)
	// Insert one unrelated entry: must NOT evict s-live
	cache.setMem("s-other", "u-alice", AgentPromptSuggestionEvent{SessionID: "s-other", TurnID: "t-2", Suggestion: "查看 other-pod 状态"}, now)
	got := cache.getMem("s-live", "u-alice", now)
	if got == nil || got.Suggestion != liveEv.Suggestion {
		t.Fatalf("expected live entry preserved after clear+set cycles, got %+v", got)
	}
}

func TestPromptSuggestionFallbackAttemptCapAndMidLoopStaleness(t *testing.T) {
	broker := &agentTurnBroker{
		turns: map[string]*LiveTurn{
			"s-cap": {sessionID: "s-cap", turnID: "t-1"},
		},
	}
	var calls int
	s := &AgentService{
		Broker: broker,
		promptSuggester: func(_ context.Context, _ *AgentCredentials, _ promptSuggestionTurnDigest) (string, error) {
			calls++
			// Simulate Turn 2 starting while attempt 1 is in flight
			broker.mu.Lock()
			broker.turns["s-cap"] = &LiveTurn{sessionID: "s-cap", turnID: "t-2"}
			broker.mu.Unlock()
			return "", errors.New("timeout")
		},
	}
	c1 := &AgentCredentials{ProviderID: "p-1", Model: "m1"}
	c2 := &AgentCredentials{ProviderID: "p-2", Model: "m2"}
	d := promptSuggestionTurnDigest{
		SessionID:       "s-cap",
		TurnID:          "t-1",
		UserID:          "u-alice",
		UserMessage:     "排查 api 服务超时问题",
		AssistantReply:  strings.Repeat("检查 upstream 延迟。", 5),
		HasWriteTools:   true,
		SessionSnapshot: &AgentSession{ID: "s-cap", OwnerUserID: "u-alice"},
	}
	s.generatePostTurnPromptSuggestionAsync(d, c2, c1, true)
	if calls != 1 {
		t.Fatalf("expected fallback loop aborted after turn became stale, calls=%d", calls)
	}
}
