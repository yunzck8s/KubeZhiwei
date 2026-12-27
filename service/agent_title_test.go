package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func swapHTTPTransport(t *testing.T, client *http.Client, rt http.RoundTripper) {
	t.Helper()
	old := client.Transport
	t.Cleanup(func() { client.Transport = old })
	client.Transport = rt
}

func TestCleanInitialTitleAndSanitize(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		kind       string
		wantTitle  string
		wantSource string
	}{
		{
			name:       "strip_attachment_footer_and_colloquial_prefix",
			raw:        "你去看下mq队列积压原因\n\n[已上传附件至工作区：uploads/mq.png]",
			wantTitle:  "mq队列积压原因",
			wantSource: "",
		},
		{
			name:       "colloquial_cause_analysis",
			raw:        "我有个消息队列积压的告警，分析下原因",
			wantTitle:  "消息队列积压告警原因分析",
			wantSource: "",
		},
		{
			name:       "oom_autodump_multiline",
			raw:        "🔔 OOM自动Dump完成\n服务: app-system-pf\nPod: app-system-pf-abc",
			wantTitle:  "OOM Dump · app-system-pf",
			wantSource: "",
		},
		{
			name:       "shell_command",
			raw:        "! kubectl get pods -n default",
			wantTitle:  "终端：kubectl get pods -n defaul…",
			wantSource: AgentTitleSourceRule,
		},
		{
			name:       "trivial_greeting",
			raw:        "你是谁？",
			wantTitle:  "你是谁？",
			wantSource: AgentTitleSourceRule,
		},
		{
			name:       "investigate_multiline",
			raw:        "告警分诊：InstanceDown（warning，business-namespace-example/bpm）\n\n请按 alert-triage 手册的流程分析",
			kind:       AgentSessionKindInvestigate,
			wantTitle:  "告警分诊：InstanceDown（warning，business-namespace-exa…",
			wantSource: AgentTitleSourceRule,
		},
		{
			name:       "schedule_multiline",
			raw:        "定时巡检：集群与业务定时巡检\n补充说明",
			kind:       AgentSessionKindSchedule,
			wantTitle:  "定时巡检：集群与业务定时巡检",
			wantSource: AgentTitleSourceRule,
		},
		{
			name:       "alert_quote_template",
			raw:        "请深入诊断当前触发中的告警「PodCrashLooping」，给出根因与止血建议",
			wantTitle:  "PodCrashLooping 告警诊断",
			wantSource: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotTitle, gotSrc := CleanInitialTitle(tc.raw, tc.kind)
			if gotTitle != tc.wantTitle || gotSrc != tc.wantSource {
				t.Fatalf("CleanInitialTitle(%q) = (%q, %q), want (%q, %q)",
					tc.raw, gotTitle, gotSrc, tc.wantTitle, tc.wantSource)
			}
		})
	}

	dirty := "会话标题：「MQ 队列积压原因排查」。\n附注：已省略口语"
	if got := sanitizeGeneratedTitle(dirty); got != "MQ 队列积压原因排查" {
		t.Fatalf("sanitizeGeneratedTitle(%q) = %q, want %q", dirty, got, "MQ 队列积压原因排查")
	}
	withParen := "\"ord-core OOM (exit 137)\"。"
	if got := sanitizeGeneratedTitle(withParen); got != "ord-core OOM (exit 137)" {
		t.Fatalf("sanitizeGeneratedTitle(%q) = %q, want balanced parens preserved", withParen, got)
	}
}

func TestSessionRenameAndSmartTitlePreserveOrder(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sessions.json")
	rawSeed := `[
  {
    "id": "s-old-human",
    "title": "你去看下mq队列积压...",
    "created_at": "2026-10-20T10:00:00Z",
    "updated_at": "2026-10-20T10:05:00Z"
  },
  {
    "id": "s-old-inv",
    "title": "告警分诊：InstanceDown\n\n请按 alert-triage 手册",
    "kind": "investigate",
    "created_at": "2026-10-21T10:00:00Z",
    "updated_at": "2026-10-21T10:05:00Z"
  }
]`
	if err := os.WriteFile(file, []byte(rawSeed), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := NewAgentSessionStore(file)
	if err != nil {
		t.Fatal(err)
	}

	// 历史分诊多行标题加载时自动截为干净首行且不改 UpdatedAt
	inv := store.Get("s-old-inv")
	if inv == nil || inv.Title != "告警分诊：InstanceDown" || inv.UpdatedAt != "2026-10-21T10:05:00Z" {
		t.Fatalf("历史分诊标题清洗结果异常: %+v", inv)
	}

	// AI 智能总结不改变 UpdatedAt
	if !store.SetSmartTitle("s-old-human", "MQ 队列积压原因排查", AgentTitleSourceAI) {
		t.Fatal("SetSmartTitle 应成功更新")
	}
	human := store.Get("s-old-human")
	if human.Title != "MQ 队列积压原因排查" || human.TitleSource != AgentTitleSourceAI || human.UpdatedAt != "2026-10-20T10:05:00Z" {
		t.Fatalf("SetSmartTitle 结果或 UpdatedAt 异常: %+v", human)
	}

	// 用户手动重命名后，后续 AI 总结不得覆盖
	renamed, err := store.Rename("s-old-human", "  生产 MQ 积压事故复盘  ")
	if err != nil {
		t.Fatalf("Rename 失败: %v", err)
	}
	if renamed.Title != "生产 MQ 积压事故复盘" || renamed.TitleSource != AgentTitleSourceManual || renamed.UpdatedAt != "2026-10-20T10:05:00Z" {
		t.Fatalf("Rename 结果异常: %+v", renamed)
	}
	if store.SetSmartTitle("s-old-human", "不应覆盖的标题", AgentTitleSourceAI) {
		t.Fatal("manual 标题不应被 SetSmartTitle 覆盖")
	}
}

func TestSummarizeSessionTitleViaLLM(t *testing.T) {
	t.Run("sse_stream_with_thinking_and_1m_model", func(t *testing.T) {
		var gotAuth, gotVer, gotModel, gotPath string
		var gotStream bool
		var gotMaxTokens float64
		swapHTTPTransport(t, agentTitleHTTPClient, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotVer = r.Header.Get("anthropic-version")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotModel, _ = body["model"].(string)
			gotStream, _ = body["stream"].(bool)
			gotMaxTokens, _ = body["max_tokens"].(float64)

			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "text/event-stream")
			rec.WriteHeader(http.StatusOK)
			fmt.Fprint(rec, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"先分析一下用户问题\"}}\n\n")
			fmt.Fprint(rec, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"标题：「近期 K8s \"}}\n\n")
			fmt.Fprint(rec, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"Warning 事件排查」。\"}}\n\n")
			return rec.Result(), nil
		}))

		title, err := summarizeSessionTitleViaLLM(context.Background(), &AgentCredentials{
			BaseURL:   "https://relay.example.com/anthropic/",
			AuthStyle: AgentAuthAuthToken,
			APIKey:    "tok-secret",
			Model:     "kimi-k3[1m]",
		}, "最近 1 小时有哪些 Warning 级别的 K8s 事件？", "")
		if err != nil {
			t.Fatalf("summarizeSessionTitleViaLLM 失败: %v", err)
		}
		if title != "近期 K8s Warning 事件排查" {
			t.Fatalf("标题结果错误: %q", title)
		}
		if gotPath != "/anthropic/v1/messages" || gotAuth != "Bearer tok-secret" || gotVer != "2023-06-01" || gotModel != "kimi-k3" || !gotStream || int(gotMaxTokens) != 1536 {
			t.Fatalf("请求头或参数错误: path=%q auth=%q ver=%q model=%q stream=%v max_tokens=%v", gotPath, gotAuth, gotVer, gotModel, gotStream, gotMaxTokens)
		}
	})

	t.Run("plain_json_fallback", func(t *testing.T) {
		var gotKey, gotPath string
		swapHTTPTransport(t, agentTitleHTTPClient, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotPath = r.URL.Path
			gotKey = r.Header.Get("x-api-key")
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			fmt.Fprint(rec, `{"content":[{"type":"thinking","thinking":"思考中"},{"type":"text","text":"\"集群监控架构梳理\""}]}`)
			return rec.Result(), nil
		}))

		title, err := summarizeSessionTitleViaLLM(context.Background(), &AgentCredentials{
			BaseURL:   "https://relay.example.com/v1",
			AuthStyle: AgentAuthAPIKey,
			APIKey:    "sk-abc",
			Model:     "deepseek-v4-pro",
		}, "看下集群的监控架构", "")
		if err != nil {
			t.Fatalf("JSON 响应解析失败: %v", err)
		}
		if title != "集群监控架构梳理" || gotKey != "sk-abc" || gotPath != "/v1/messages" {
			t.Fatalf("结果或鉴权头不符: title=%q key=%q path=%q", title, gotKey, gotPath)
		}
	})
}

func TestResolveTitleCredsDefersSubscriptions(t *testing.T) {
	s := setupChatTestService(t, "http://sidecar.local")
	subBailian, err := s.Providers.Create(AgentProvider{Template: AgentTemplateBailianTokenPlan, APIKey: "sk-tp"})
	if err != nil {
		t.Fatal(err)
	}
	subCoding, err := s.Providers.Create(AgentProvider{Template: AgentTemplateBailianCodingPlan, APIKey: "sk-sp"})
	if err != nil {
		t.Fatal(err)
	}
	// 仅配置订阅套餐时，仍可作为兜底候选返回
	onlySub := s.resolveTitleCredsCandidates(&AgentSession{ProviderID: subBailian.ID})
	if len(onlySub) != 2 || onlySub[0].ProviderID != subBailian.ID {
		t.Fatalf("仅有订阅套餐时应保留兜底候选，实际: %+v", onlySub)
	}

	// 新增按量计费供应商后，即使 ChatDefault 与会话本身指向订阅套餐，候选池也优先排按量计费
	payg, err := s.Providers.Create(AgentProvider{Template: AgentTemplateBailianPayg, APIKey: "sk-payg"})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Providers.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: subCoding.ID, ModelID: "qwen3.7-plus", Effort: AgentEffortHigh},
	})
	pool := s.resolveTitleCredsCandidates(&AgentSession{ProviderID: subBailian.ID})
	if len(pool) != 3 || pool[0].ProviderID != payg.ID || pool[1].ProviderID != subBailian.ID || pool[2].ProviderID != subCoding.ID {
		t.Fatalf("按量供应商应优先于订阅套餐，实际顺序: %+v", pool)
	}
}

func TestAgentChatLiveTitleUpdatedAndShellUpgrade(t *testing.T) {
	swapHTTPTransport(t, agentSidecarHTTPClient, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		msg, _ := payload["message"].(string)

		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			fmt.Fprint(pw, "event: init\ndata: {\"sdk_session_id\":\"pi:sdk-live-1\",\"session_id\":\"x\"}\n\n")
			if !hasBangPrefix(msg) {
				time.Sleep(60 * time.Millisecond)
			}
			fmt.Fprint(pw, "event: message_delta\ndata: {\"text\":\"队列积压 1200 条\"}\n\n")
			fmt.Fprint(pw, "event: done\ndata: {\"usage\":{\"input_tokens\":50,\"output_tokens\":20},\"total_cost_usd\":0.001}\n\n")
		}()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       pr,
		}, nil
	}))

	s := setupChatTestService(t, "http://sidecar.local")
	p, err := s.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-test"})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Providers.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	})

	var summaryCalls atomic.Int32
	s.titleSummarizer = func(ctx context.Context, creds *AgentCredentials, userMsg, assistantMsg string) (string, error) {
		summaryCalls.Add(1)
		return "MQ 队列积压原因排查", nil
	}

	// 1. 首轮发送 ! ls：规则标题「终端：ls」，不调用 LLM
	if _, err := collectEvents(s, &AgentChatRequest{Message: "! ls"}); err != nil {
		t.Fatal(err)
	}
	sess := s.Sessions.List()[0]
	if sess.Title != "终端：ls" || sess.TitleSource != AgentTitleSourceRule || summaryCalls.Load() != 0 {
		t.Fatalf("Shell 首轮标题不符: sess=%+v calls=%d", sess, summaryCalls.Load())
	}

	// 2. 同一会话发起真实提问：自动升级为 AI 总结标题，并在流式期间收到 title_updated
	events, err := collectEvents(s, &AgentChatRequest{
		SessionID:  sess.ID,
		ProviderID: p.ID,
		ModelID:    "deepseek-v4-pro",
		Effort:     AgentEffortHigh,
		Message:    "你去看下 mq 队列积压了多少，什么原因",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events["title_updated"]) != 1 {
		t.Fatalf("期望流式期间收到 1 条 title_updated 事件，实际: %v", events["title_updated"])
	}
	sess = s.Sessions.Get(sess.ID)
	if sess.Title != "MQ 队列积压原因排查" || sess.TitleSource != AgentTitleSourceAI || summaryCalls.Load() != 1 {
		t.Fatalf("AI 总结升级结果不符: sess=%+v calls=%d", sess, summaryCalls.Load())
	}

	// 3. 第三轮继续追问：TitleSource 已是 ai，不再重复调用总结器
	if _, err := collectEvents(s, &AgentChatRequest{
		SessionID:  sess.ID,
		ProviderID: p.ID,
		ModelID:    "deepseek-v4-pro",
		Effort:     AgentEffortHigh,
		Message:    "再帮我看下消费者 Pod 日志",
	}); err != nil {
		t.Fatal(err)
	}
	if summaryCalls.Load() != 1 {
		t.Fatalf("已定稿 ai 标题的会话不应重复总结，实际调用次数: %d", summaryCalls.Load())
	}
}

func hasBangPrefix(s string) bool {
	return len(s) > 0 && s[0] == '!'
}

func TestTriggerTitleBackfill(t *testing.T) {
	swapHTTPTransport(t, agentSidecarHTTPClient, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		fmt.Fprint(rec, `{"messages":[{"role":"user","text":"你去看下mq队列积压了多少，什么原因"},{"role":"assistant","text":"order.sync 队列积压 4.2 万条"}]}`)
		return rec.Result(), nil
	}))

	s := setupChatTestService(t, "http://sidecar.local")
	_, err := s.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-backfill"})
	if err != nil {
		t.Fatal(err)
	}
	// 注意：故意不设置 ChatDefault，验证 resolveTitleCreds 的第 3 级兜底（首个已启用 Provider）

	s.Sessions.mu.Lock()
	s.Sessions.sessions["s-shell"] = &AgentSession{
		ID:        "s-shell",
		Title:     "! ls",
		UpdatedAt: "2026-10-15T10:00:00Z",
	}
	s.Sessions.sessions["s-hi"] = &AgentSession{
		ID:        "s-hi",
		Title:     "你好",
		UpdatedAt: "2026-10-16T10:00:00Z",
	}
	s.Sessions.sessions["s-mq"] = &AgentSession{
		ID:           "s-mq",
		SdkSessionID: "sdk-mq",
		Title:        "你去看下mq队列积压...",
		UpdatedAt:    "2026-10-17T10:00:00Z",
	}
	_ = s.Sessions.saveLocked()
	s.Sessions.mu.Unlock()

	var llmCalls atomic.Int32
	s.titleSummarizer = func(ctx context.Context, creds *AgentCredentials, userMsg, assistantMsg string) (string, error) {
		llmCalls.Add(1)
		if assistantMsg == "" {
			t.Errorf("回填应携带 sidecar 历史里的助手摘要")
		}
		return "order.sync 队列积压排查", nil
	}

	queued := s.TriggerTitleBackfill(true)
	if queued != 1 {
		t.Fatalf("应仅排队 1 条需调模型的会话（其余 2 条同步规则归整），实际 queued=%d", queued)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cur := s.Sessions.Get("s-mq"); cur != nil && cur.TitleSource == AgentTitleSourceAI {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	sh := s.Sessions.Get("s-shell")
	hi := s.Sessions.Get("s-hi")
	mq := s.Sessions.Get("s-mq")
	if sh.Title != "终端：ls" || sh.TitleSource != AgentTitleSourceRule || sh.UpdatedAt != "2026-10-15T10:00:00Z" {
		t.Fatalf("存量 Shell 会话归整异常: %+v", sh)
	}
	if hi.Title != "你好" || hi.TitleSource != AgentTitleSourceRule || hi.UpdatedAt != "2026-10-16T10:00:00Z" {
		t.Fatalf("存量寒暄会话归整异常: %+v", hi)
	}
	if mq.Title != "order.sync 队列积压排查" || mq.TitleSource != AgentTitleSourceAI || mq.UpdatedAt != "2026-10-17T10:00:00Z" {
		t.Fatalf("存量真实会话回填异常: %+v", mq)
	}
	if llmCalls.Load() != 1 {
		t.Fatalf("LLM 应仅调用 1 次，实际 %d", llmCalls.Load())
	}
	if again := s.TriggerTitleBackfill(false); again != 0 {
		t.Fatalf("全部完成后再次触发应返回 0，实际 %d", again)
	}
}
