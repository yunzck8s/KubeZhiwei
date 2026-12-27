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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAgentLLMRouterPassthroughRewritingFallbackQuotaAndStepUsage(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	provStore, err := NewAgentProviderStore(filepath.Join(dir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	mainProv, err := provStore.Create(AgentProvider{
		Name:      "MainDS",
		Template:  AgentTemplateDeepseek,
		APIKey:    "sk-main-secret-999",
		BaseURL:   "https://placeholder.example",
		AuthStyle: AgentAuthAPIKey,
		Models: []AgentModel{
			{ID: "deepseek-v4-pro", Label: "DS Pro", ContextWindow: 128000, EffortLevels: []string{AgentEffortHigh}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	subProv, err := provStore.Create(AgentProvider{
		Name:      "SubMini",
		Template:  AgentTemplateCustom,
		APIKey:    "sk-sub-secret-888",
		BaseURL:   "https://placeholder-sub.example",
		AuthStyle: AgentAuthAuthToken,
		Models: []AgentModel{
			{ID: "mini-fast", Label: "Mini", ContextWindow: 64000, EffortLevels: []string{AgentEffortLow}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var mainCalls atomic.Int32
	var mainSawAuthHeader string
	var mainSawModel string
	var mainLeakedRouterTok bool
	upstreamMain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mainCalls.Add(1)
		mainSawAuthHeader = r.Header.Get("x-api-key")
		if r.Header.Get("Authorization") != "" {
			mainLeakedRouterTok = true
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mainSawModel, _ = body["model"].(string)

		if r.URL.Query().Get("mode") == "json" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"msg_json_1","model":"deepseek-v4-pro","usage":{"input_tokens":500,"cache_creation_input_tokens":100,"cache_read_input_tokens":50,"output_tokens":200}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_sse_1\",\"model\":\"deepseek-v4-pro\",\"usage\":{\"input_tokens\":1000,\"cache_creation_input_tokens\":400,\"cache_read_input_tokens\":200,\"output_tokens\":2}}}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":150}}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstreamMain.Close()

	var subShouldFail atomic.Bool
	var subCalls atomic.Int32
	var subSawBearer string
	var subSawModel string
	upstreamSub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subCalls.Add(1)
		subSawBearer = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		subSawModel, _ = body["model"].(string)
		if subShouldFail.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"429"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_sub_1","model":"mini-fast","usage":{"input_tokens":100,"output_tokens":50}}`)
	}))
	defer upstreamSub.Close()

	quotaSvc := NewAgentQuotaService(provStore, nil, nil, filepath.Join(dir, "quota.json"))
	// 设低廉权重限额，验证第 3 步被盘中配额拦截
	_, err = quotaSvc.UpsertQuotaPool(ctx, store.AgentProviderQuotaPoolRecord{
		ProviderID:   mainProv.ID,
		QuotaMode:    store.AgentQuotaModeWeightedTokens,
		Currency:     store.AgentQuotaCurrencyCNY,
		QuotaLimit:   2500,
		Period:       store.AgentQuotaPeriodMonthly,
		OutputWeight: 4.0,
		Enabled:      true,
	})
	if err != nil {
		t.Fatal(err)
	}

	userEvents := NewAgentUserEventsHub(nil, nil)
	_, alertCh, cancelSub := userEvents.Subscribe(makeServiceTestPrincipal("u-alice", "alice", false, nil))
	defer cancelSub()

	router := NewAgentLLMRouter(provStore, quotaSvc, userEvents)
	var emittedMu sync.Mutex
	emitted := map[string][]json.RawMessage{}
	turnTok, authTok, err := router.RegisterTurn(&LLMRouteEntry{
		SessionID: "s-router-1",
		TurnID:    "turn-router-1",
		UserID:    "u-alice",
		RoleKind:  "main",
		MainCreds: &AgentCredentials{
			ProviderID: mainProv.ID,
			BaseURL:    upstreamMain.URL,
			AuthStyle:  AgentAuthAPIKey,
			APIKey:     "sk-main-secret-999",
			Model:      "deepseek-v4-pro",
		},
		SubCreds: &AgentCredentials{
			ProviderID: subProv.ID,
			BaseURL:    upstreamSub.URL,
			AuthStyle:  AgentAuthAuthToken,
			APIKey:     "sk-sub-secret-888",
			Model:      "mini-fast",
		},
		Emit: func(ev string, data json.RawMessage) {
			emittedMu.Lock()
			emitted[ev] = append(emitted[ev], data)
			emittedMu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer router.UnregisterTurn(turnTok)

	// 1. Fail-closed 401 on wrong token or wrong turnToken
	for _, tc := range []struct {
		tt string
		ht string
	}{
		{"wrong-turn-tok", authTok},
		{turnTok, "wrong-auth-tok"},
		{turnTok, ""},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+tc.tt+"/v1/messages", strings.NewReader(`{"model":"__kubea_main__"}`))
		if tc.ht != "" {
			req.Header.Set("Authorization", "Bearer "+tc.ht)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTPProxy(rec, req, tc.tt, "/v1/messages")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for bad router auth (%v), got %d: %s", tc, rec.Code, rec.Body.String())
		}
	}

	// 2. Subagent sentinel routing + Authorization header injection
	subReq := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+turnTok+"/v1/messages", strings.NewReader(`{"model":"__kubea_sub__"}`))
	subReq.Header.Set("Authorization", "Bearer "+authTok)
	subRec := httptest.NewRecorder()
	router.ServeHTTPProxy(subRec, subReq, turnTok, "/v1/messages")
	if subRec.Code != http.StatusOK || subSawModel != "mini-fast" || subSawBearer != "Bearer sk-sub-secret-888" {
		t.Fatalf("subagent proxy mismatch: code=%d model=%q auth=%q", subRec.Code, subSawModel, subSawBearer)
	}

	// 3. Subagent 429 safe fallback before first byte -> main model
	subShouldFail.Store(true)
	fbReq := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+turnTok+"/v1/messages?mode=json", strings.NewReader(`{"model":"__kubea_sub__"}`))
	fbReq.Header.Set("Authorization", "Bearer "+authTok)
	fbRec := httptest.NewRecorder()
	router.ServeHTTPProxy(fbRec, fbReq, turnTok, "/v1/messages")
	if fbRec.Code != http.StatusOK || mainSawModel != "deepseek-v4-pro" || mainSawAuthHeader != "sk-main-secret-999" || mainLeakedRouterTok {
		t.Fatalf("subagent fallback failed: code=%d model=%q x-api-key=%q leaked=%v", fbRec.Code, mainSawModel, mainSawAuthHeader, mainLeakedRouterTok)
	}

	// 4. Main SSE streaming step: parses message_start + message_delta -> records weighted tokens and emits step_usage
	sseReq := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+turnTok+"/v1/messages", strings.NewReader(`{"model":"__kubea_main__","stream":true}`))
	sseReq.Header.Set("Authorization", "Bearer "+authTok)
	sseRec := httptest.NewRecorder()
	router.ServeHTTPProxy(sseRec, sseReq, turnTok, "/v1/messages")
	if sseRec.Code != http.StatusOK || !strings.Contains(sseRec.Body.String(), "message_stop") {
		t.Fatalf("SSE proxy failed: code=%d body=%s", sseRec.Code, sseRec.Body.String())
	}

	// Weighted tokens accumulated:
	// JSON step: 500 + 100*1.25 + 50*0.1 + 200*4 = 1430
	// SSE step: 1000 + 400*1.25 + 200*0.1 + 150*4 = 2120 -> Total = 3550 > 2500 (exhausted!)
	emittedMu.Lock()
	stepCount := len(emitted["step_usage"])
	emittedMu.Unlock()
	if stepCount < 3 {
		t.Fatalf("expected >= 3 step_usage events, got %d", stepCount)
	}

	// 5. Next step MUST fail pre-check with valid Anthropic JSON error + quota_exhausted SSE + quota_alert
	exReq := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+turnTok+"/v1/messages", strings.NewReader(`{"model":"__kubea_main__"}`))
	exReq.Header.Set("Authorization", "Bearer "+authTok)
	exRec := httptest.NewRecorder()
	router.ServeHTTPProxy(exRec, exReq, turnTok, "/v1/messages")
	if exRec.Code != http.StatusTooManyRequests || !strings.Contains(exRec.Body.String(), `"rate_limit_error"`) {
		t.Fatalf("expected 429 rate_limit_error when quota exhausted, got %d: %s", exRec.Code, exRec.Body.String())
	}
	emittedMu.Lock()
	qExhausted := len(emitted["quota_exhausted"])
	emittedMu.Unlock()
	if qExhausted == 0 {
		t.Fatal("expected quota_exhausted SSE event on LiveTurn")
	}
	select {
	case ev := <-alertCh:
		if ev.Type != "quota_alert" {
			t.Fatalf("expected quota_alert event, got %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for quota_alert on UserEventsHub")
	}
}

func TestAgentConcurrencyManagerPoolsAndMiniredis(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rs, err := store.NewRedisStore(ctx, config.RedisConfig{Addrs: []string{mr.Addr()}, Mode: "standalone"})
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()

	for _, tc := range []struct {
		name string
		rs   *store.RedisStore
	}{
		{name: "standalone", rs: nil},
		{name: "redis", rs: rs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := NewAgentConcurrencyManager(nil, nil, tc.rs)
			mgr.SetLimitsOverride(&AgentConcurrencyLimits{
				GlobalInteractiveMax: 4,
				GlobalBackgroundMax:  2,
				PerUserMax:           2,
				QueueTimeout:         150 * time.Millisecond,
			})

			l1, err := mgr.Acquire(ctx, ConcurrencyAcquireRequest{Pool: AgentConcurrencyPoolInteractive, UserID: "u-alice", TurnID: "t1"})
			if err != nil {
				t.Fatal(err)
			}
			defer l1.Release()
			l2, err := mgr.Acquire(ctx, ConcurrencyAcquireRequest{Pool: AgentConcurrencyPoolInteractive, UserID: "u-alice", TurnID: "t2"})
			if err != nil {
				t.Fatal(err)
			}

			// 3rd interactive for Alice hits PerUserMax=2
			_, err = mgr.Acquire(ctx, ConcurrencyAcquireRequest{Pool: AgentConcurrencyPoolInteractive, UserID: "u-alice", TurnID: "t3"})
			if !errors.Is(err, ErrAgentConcurrencyUserLimit) {
				t.Fatalf("expected ErrAgentConcurrencyUserLimit, got %v", err)
			}

			// Background pool is isolated and succeeds even while interactive user is full
			bg1, err := mgr.Acquire(ctx, ConcurrencyAcquireRequest{Pool: AgentConcurrencyPoolBackground, UserID: "system:investigate", TurnID: "bg1"})
			if err != nil {
				t.Fatalf("background pool must not be blocked by user interactive limit: %v", err)
			}
			defer bg1.Release()

			// Release t2 -> Alice acquires t3 cleanly
			l2.Release()
			l3, err := mgr.Acquire(ctx, ConcurrencyAcquireRequest{Pool: AgentConcurrencyPoolInteractive, UserID: "u-alice", TurnID: "t3"})
			if err != nil {
				t.Fatalf("expected acquire after release, got %v", err)
			}
			l3.Release()
		})
	}
}

func TestMemoryMCPToolsInteractiveAndUnattendedGuard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := &config.AgentConfig{
		Enabled:             true,
		MCPToken:            "test-mcp-tok",
		SidecarToken:        "test-sidecar-tok",
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar_settings.json"),
	}
	InitAgentService(cfg)
	t.Cleanup(Agent.Close)

	sess := Agent.Sessions.CreateWithOwner("u-alice", "Mem Session", "", "p1", "DS", "deepseek-v4-pro", AgentEffortHigh)
	turn := &LiveTurn{
		sessionID:   sess.ID,
		turnID:      "turn-mem-1",
		ownerUserID: "u-alice",
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{},
	}
	Turns.mu.Lock()
	Turns.turns[sess.ID] = turn
	Turns.mu.Unlock()
	_, evCh, unsub := turn.Subscribe()
	defer unsub()

	secret := AgentMCPScopeSigningSecret(Agent)
	aliceScope := &AgentExecutionScope{
		UserID:          "u-alice",
		Actor:           "alice",
		SessionID:       sess.ID,
		TurnID:          turn.TurnID(),
		AllowedClusters: []string{"TST-1", "PROD-1"},
		AllowedMCPTools: ComputeAllowedMCPTools(makeServiceTestPrincipal("u-alice", "alice", false, nil), "", "", false, false),
	}
	// 手动授权 6 个记忆工具以测试多集群未绑定 cluster 时非集群工具直行
	aliceScope.AllowedMCPTools = append(aliceScope.AllowedMCPTools,
		mcpToolPrefix+"personal_memory_list",
		mcpToolPrefix+"personal_memory_read",
		mcpToolPrefix+"search_troubleshooting_experience",
		mcpToolPrefix+"personal_memory_write",
		mcpToolPrefix+"personal_memory_delete",
		mcpToolPrefix+"propose_troubleshooting_experience",
	)
	aliceScope.MemoryPolicyRevision, aliceScope.MemoryPreferenceRevision = 1, 1
	Agent.memoryEvidence.Store(extractionKey{sess.ID, turn.TurnID()}, &turnEvidence{userID: "u-alice", message: "记住 core-db 必须人工变更"})
	aliceCtx := withAgentExecutionScope(WithMCPToolUseID(ctx, "save"), aliceScope)
	_ = secret

	// 1. Write, list, read personal memory
	res, _, err := Agent.toolPersonalMemoryWrite(aliceCtx, nil, agentPersonalMemoryWriteInput{
		Kind:  store.PersonalMemoryKindInstruction,
		Title: "禁止重启 core-db", EvidenceQuote: "core-db 必须人工变更",
		Content: "core-db 必须人工变更",
		Tags:    []string{"db"},
	})
	if err != nil {
		t.Fatal(err)
	}
	txt := extractMCPResultText(res)
	if strings.HasPrefix(txt, "ERROR:") {
		t.Fatalf("personal_memory_write failed: %s", txt)
	}
	var savedMem store.AgentPersonalMemoryRecord
	_ = json.Unmarshal([]byte(txt), &savedMem)

	readRes, _, _ := Agent.toolPersonalMemoryRead(aliceCtx, nil, agentPersonalMemoryReadInput{MemoryID: savedMem.ID})
	if !strings.Contains(extractMCPResultText(readRes), "core-db") {
		t.Fatalf("personal_memory_read mismatch: %s", extractMCPResultText(readRes))
	}

	// 2. Propose experience: redacts secrets AND broadcasts experience_proposed SSE to LiveTurn
	propRes, _, _ := Agent.toolProposeTroubleshootingExperience(aliceCtx, nil, agentProposeExperienceInput{
		Title:      "Redis 超时排障",
		Category:   "redis",
		Symptoms:   "conn failed postgres://user:Secret99@pg:5432/db",
		RootCause:  "连接池耗尽 Authorization: Bearer secret_abc123",
		Resolution: "扩容连接数",
	})
	propTxt := extractMCPResultText(propRes)
	if strings.HasPrefix(propTxt, "ERROR:") || strings.Contains(propTxt, "Secret99") || strings.Contains(propTxt, "secret_abc123") {
		t.Fatalf("propose_troubleshooting_experience failed or leaked secret: %s", propTxt)
	}
	select {
	case ev := <-evCh:
		if ev.Event != "memory_saved" {
			t.Fatalf("expected memory_saved SSE from personal_memory_write, got %s", ev.Event)
		}
	case <-time.After(time.Second):
		t.Fatal("expected memory_saved SSE broadcast on active LiveTurn")
	}
	select {
	case ev := <-evCh:
		if ev.Event != "experience_proposed" {
			t.Fatalf("expected experience_proposed SSE, got %s", ev.Event)
		}
	case <-time.After(time.Second):
		t.Fatal("expected experience_proposed SSE broadcast on active LiveTurn")
	}

	// Publish & search experience
	var propOut struct {
		ExperienceID string `json:"experience_id"`
	}
	_ = json.Unmarshal([]byte(propTxt), &propOut)
	draft, err := Agent.MemoryV2.GetExperience(ctx, propOut.ExperienceID)
	if err != nil {
		t.Fatal(err)
	}
	draft.Applicability, draft.VerificationSteps = "Redis 请求超时", "检查 Redis 时延"
	draft, err = Agent.MemoryV2.UpdateExperience(ctx, *draft)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Agent.MemoryV2.PublishExperience(ctx, *draft); err != nil {
		t.Fatal(err)
	}
	searchRes, _, _ := Agent.toolSearchTroubleshootingExperience(aliceCtx, nil, agentSearchExperienceInput{Keyword: "Redis"})
	if !strings.Contains(extractMCPResultText(searchRes), "Redis 超时排障") {
		t.Fatalf("search_troubleshooting_experience missed published record: %s", extractMCPResultText(searchRes))
	}

	// Delete personal memory
	Agent.memoryEvidence.Store(extractionKey{sess.ID, turn.TurnID()}, &turnEvidence{userID: "u-alice", message: "忘记禁止重启 core-db"})
	delRes, _, _ := Agent.toolPersonalMemoryDelete(WithMCPToolUseID(aliceCtx, "forget"), nil, agentPersonalMemoryDeleteInput{MemoryID: savedMem.ID, ExpectedRevision: savedMem.Revision, Reason: "本人请求", EvidenceQuote: "忘记禁止重启 core-db"})
	if !strings.Contains(extractMCPResultText(delRes), `"status":"invalidated"`) {
		t.Fatalf("personal_memory_delete failed: %s", extractMCPResultText(delRes))
	}

	// 3. Unattended investigate scope: read allowed, writes MUST be rejected!
	invScope := BuildSystemAgentExecutionScope(AgentSessionKindInvestigate, "TST-1", false, false)
	invCtx := withAgentExecutionScope(ctx, invScope)
	invSearch, _, _ := Agent.toolSearchTroubleshootingExperience(invCtx, nil, agentSearchExperienceInput{Keyword: "Redis"})
	if strings.HasPrefix(extractMCPResultText(invSearch), "ERROR:") {
		t.Fatalf("unattended investigate must allow search_troubleshooting_experience: %s", extractMCPResultText(invSearch))
	}
	for _, writeTxt := range []string{
		func() string {
			r, _, _ := Agent.toolPersonalMemoryWrite(invCtx, nil, agentPersonalMemoryWriteInput{Title: "x", Content: "y"})
			return extractMCPResultText(r)
		}(),
		func() string {
			r, _, _ := Agent.toolPersonalMemoryDelete(invCtx, nil, agentPersonalMemoryDeleteInput{MemoryID: "m1"})
			return extractMCPResultText(r)
		}(),
		func() string {
			r, _, _ := Agent.toolProposeTroubleshootingExperience(invCtx, nil, agentProposeExperienceInput{Title: "a", Symptoms: "b", RootCause: "c", Resolution: "d"})
			return extractMCPResultText(r)
		}(),
	} {
		if !strings.HasPrefix(writeTxt, "ERROR:") {
			t.Fatalf("unattended investigate MUST reject memory write tool, got: %s", writeTxt)
		}
	}
}

func extractMCPResultText(r *mcp.CallToolResult) string {
	if r == nil || len(r.Content) == 0 {
		return ""
	}
	if tc, ok := r.Content[0].(*mcp.TextContent); ok {
		return tc.Text
	}
	return ""
}

func TestChatModelLockContinueTurnsMemoryInjectionAndUserEventsIsolation(t *testing.T) {
	ctx := context.Background()
	var gotPayloads []map[string]any
	sidecar := newMockSidecar(t, "test-token", func(p map[string]any) { gotPayloads = append(gotPayloads, p) })
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	t.Cleanup(s.Close)

	p1, _ := s.Providers.Create(AgentProvider{
		Name: "P1", Template: AgentTemplateDeepseek, APIKey: "sk-1",
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers,
	})
	p2, _ := s.Providers.Create(AgentProvider{
		Name: "P2", Template: AgentTemplateDeepseek, APIKey: "sk-2",
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers,
	})

	// Seed 3-layer memory for Alice
	_ = s.MemoryV2.WritePlatformPolicy("# 平台规则\n严禁删除系统命名空间\n")
	_, _ = s.MemoryV2.WritePersonalMemory(ctx, "u-alice", store.AgentPersonalMemoryRecord{
		Kind: store.PersonalMemoryKindInstruction, Title: "偏好", Content: "先给出根因再给建议",
	})
	prop, _ := s.MemoryV2.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "OOMKill 排查经验", Category: "k8s", Symptoms: "exit 137", RootCause: "limit 过小", Resolution: "调大 memory limit",
		Applicability: "Pod OOM", VerificationSteps: "观察内存峰值",
	})
	_, _ = s.MemoryV2.PublishExperience(ctx, *prop)

	// Turn 1: create Alice session locked to p1/deepseek-v4-pro + subagent p2
	if _, err := collectEvents(s, &AgentChatRequest{
		Message: "帮我看下 OOMKill", ExecutionScope: BuildAgentExecutionScope(makeServiceTestPrincipal("u-alice", "alice", true, nil), ""),
		OwnerUserID:        "u-alice",
		ProviderID:         p1.ID,
		ModelID:            "deepseek-v4-pro",
		Effort:             AgentEffortHigh,
		SubagentProviderID: p2.ID,
		SubagentModelID:    "deepseek-v4-flash",
		SubagentEffort:     AgentEffortLow,
	}); err != nil {
		t.Fatal(err)
	}
	if len(gotPayloads) != 1 {
		t.Fatalf("expected 1 sidecar payload, got %d", len(gotPayloads))
	}
	pFirst := gotPayloads[0]
	sysExtra, _ := pFirst["system_prompt_extra"].(string)
	if !strings.Contains(sysExtra, "严禁删除系统命名空间") || !strings.Contains(sysExtra, "先给出根因再给建议") || !strings.Contains(sysExtra, "OOMKill 排查经验") {
		t.Fatalf("expected 3-layer memory injected into system_prompt_extra, got: %s", sysExtra)
	}
	if pFirst["user_id"] != "u-alice" {
		t.Fatalf("expected user_id=u-alice in sidecar payload, got %v", pFirst["user_id"])
	}

	sess := s.Sessions.List()[0]
	// Turn 2: tampering locked model MUST fail
	if _, err := collectEvents(s, &AgentChatRequest{
		SessionID:   sess.ID,
		OwnerUserID: "u-alice",
		ProviderID:  p2.ID,
		ModelID:     "deepseek-v4-pro",
		Message:     "换模型试试",
	}); err == nil || !strings.Contains(err.Error(), "当前会话已绑定模型") {
		t.Fatalf("expected locked model tampering error, got %v", err)
	}

	// Turn 3: continue_from_max_turns with empty message succeeds & boosts max_turns
	if _, err := collectEvents(s, &AgentChatRequest{
		SessionID:            sess.ID,
		OwnerUserID:          "u-alice",
		ContinueFromMaxTurns: true,
	}); err != nil {
		t.Fatalf("continue_from_max_turns failed: %v", err)
	}
	pCont := gotPayloads[1]
	if mt, _ := pCont["max_turns"].(float64); mt < float64(config.AgentDefaultAgentMaxTurns+50) {
		t.Fatalf("expected continued max_turns >= %d, got %v", config.AgentDefaultAgentMaxTurns+50, pCont["max_turns"])
	}

	// UserEventsHub strict isolation: super_admin MUST NOT see Alice's personal run
	super := makeServiceTestPrincipal("u-super", "super", true, nil)
	alice := makeServiceTestPrincipal("u-alice", "alice", false, nil)
	s.UserEvents.PublishRunEvent(ctx, "run_started", AgentRunSummary{
		SessionID: sess.ID, Title: "Alice 私有排查", Status: "running", StartedAt: time.Now().Format(time.RFC3339), OwnerUserID: "u-alice",
	})
	s.UserEvents.PublishRunEvent(ctx, "run_started", AgentRunSummary{
		SessionID: "s-inv-sys", Title: "系统分诊", Status: "running", StartedAt: time.Now().Format(time.RFC3339), OwnerUserID: "system:investigate", Kind: AgentSessionKindInvestigate,
	})
	superSnap := s.UserEvents.SnapshotForPrincipal(super)
	if len(superSnap) != 1 || superSnap[0].SessionID != "s-inv-sys" {
		t.Fatalf("super_admin snapshot must only see system run (strict personal isolation), got %+v", superSnap)
	}
	aliceSnap := s.UserEvents.SnapshotForPrincipal(alice)
	if len(aliceSnap) < 1 {
		t.Fatalf("alice snapshot must see her own run, got %+v", aliceSnap)
	}
}

func TestAgentLLMRouterPathAllowlistAndNoRedirect(t *testing.T) {
	dir := t.TempDir()
	provStore, err := NewAgentProviderStore(filepath.Join(dir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}

	var redirectTargetCalls atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectTargetCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	var upstreamCalls atomic.Int32
	var shouldRedirect atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if shouldRedirect.Load() {
			w.Header().Set("Location", redirectTarget.URL+"/steal-key")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"path":%q,"ok":true}`, r.URL.Path)
	}))
	defer upstream.Close()

	router := NewAgentLLMRouter(provStore, nil, nil)
	turnTok, authTok, err := router.RegisterTurn(&LLMRouteEntry{
		SessionID: "s-sec",
		TurnID:    "t-sec",
		UserID:    "u-alice",
		MainCreds: &AgentCredentials{
			ProviderID: "p-main",
			BaseURL:    upstream.URL,
			AuthStyle:  AgentAuthAPIKey,
			APIKey:     "sk-top-secret",
			Model:      "deepseek-v4-pro",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer router.UnregisterTurn(turnTok)

	// Disallowed methods and paths must be rejected BEFORE forwarding
	for _, tc := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, "/v1/messages", http.StatusNotFound},
		{http.MethodDelete, "/v1/messages", http.StatusNotFound},
		{http.MethodPost, "/v1/models", http.StatusNotFound},
		{http.MethodPost, "/admin/keys", http.StatusNotFound},
		{http.MethodPost, "/v1/../etc/passwd", http.StatusBadRequest},
		{http.MethodPost, "/v1/messages/../../secret", http.StatusBadRequest},
	} {
		req := httptest.NewRequest(tc.method, "/api/agent/internal/llm-router/"+turnTok+tc.path, strings.NewReader(`{"model":"__kubea_main__"}`))
		req.Header.Set("Authorization", "Bearer "+authTok)
		rec := httptest.NewRecorder()
		router.ServeHTTPProxy(rec, req, turnTok, tc.path)
		if rec.Code != tc.want {
			t.Fatalf("%s %s: expected %d, got %d (%s)", tc.method, tc.path, tc.want, rec.Code, rec.Body.String())
		}
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("rejected paths/methods must never reach upstream, got %d calls", upstreamCalls.Load())
	}

	// Allowed canonical endpoints (including leading duplicate slashes and count_tokens)
	for _, p := range []string{"//v1/messages", "/v1/messages/count_tokens"} {
		req := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+turnTok+p, strings.NewReader(`{"model":"__kubea_main__"}`))
		req.Header.Set("Authorization", "Bearer "+authTok)
		rec := httptest.NewRecorder()
		router.ServeHTTPProxy(rec, req, turnTok, p)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s: expected 200, got %d (%s)", p, rec.Code, rec.Body.String())
		}
	}

	// Upstream 302 redirect must NOT be followed (API key must never leak to redirect Target)
	shouldRedirect.Store(true)
	redirReq := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+turnTok+"/v1/messages", strings.NewReader(`{"model":"__kubea_main__"}`))
	redirReq.Header.Set("Authorization", "Bearer "+authTok)
	redirRec := httptest.NewRecorder()
	router.ServeHTTPProxy(redirRec, redirReq, turnTok, "/v1/messages")
	if redirRec.Code != http.StatusFound || redirectTargetCalls.Load() != 0 {
		t.Fatalf("expected 302 returned directly without following redirect (redirectTargetCalls=%d), got %d", redirectTargetCalls.Load(), redirRec.Code)
	}
}

func TestAgentPrefsPatchQuotaPoolFieldsAndBrokerPendingEvents(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// 1. Prefs Patch preserves subagent_enabled=false & subagent_model_id when updating only main model
	prefsSvc := NewAgentPrefsService(nil, filepath.Join(dir, "prefs.json"))
	falseVal := false
	subProv := "p-sub"
	subModel := "mini-fast"
	if _, err := prefsSvc.Patch(ctx, "u-alice", UserAIPreferencesPatch{
		SubagentEnabled:    &falseVal,
		SubagentProviderID: &subProv,
		SubagentModelID:    &subModel,
	}); err != nil {
		t.Fatal(err)
	}
	mainProv := "p-main"
	mainModel := "deepseek-v4-pro"
	merged, err := prefsSvc.Patch(ctx, "u-alice", UserAIPreferencesPatch{
		LastProviderID: &mainProv,
		LastModelID:    &mainModel,
	})
	if err != nil {
		t.Fatal(err)
	}
	if merged.SubagentEnabled || merged.SubagentProviderID != "p-sub" || merged.SubagentModelID != "mini-fast" {
		t.Fatalf("Prefs.Patch clobbered subagent settings: %+v", merged)
	}
	if merged.LastProviderID != "p-main" || merged.LastModelID != "deepseek-v4-pro" {
		t.Fatalf("Prefs.Patch missed main model update: %+v", merged)
	}

	// 2. UserQuotaStatus includes pool_limit & pool_used
	provStore, _ := NewAgentProviderStore(filepath.Join(dir, "providers.json"))
	prov, _ := provStore.Create(AgentProvider{
		Name: "SharedP", Template: AgentTemplateDeepseek, APIKey: "sk-1",
		OwnerScope: AgentProviderOwnerScopePersonal, OwnerUserID: "u-owner",
		ShareMode: AgentProviderShareModeSpecificUsers,
	})
	qSvc := NewAgentQuotaService(provStore, nil, nil, filepath.Join(dir, "quota.json"))
	_, _ = qSvc.UpsertQuotaPool(ctx, store.AgentProviderQuotaPoolRecord{
		ProviderID: prov.ID, QuotaMode: store.AgentQuotaModeTurns, QuotaLimit: 50, Period: store.AgentQuotaPeriodMonthly, Enabled: true,
	})
	_, _ = qSvc.UpsertProviderShare(ctx, store.AgentProviderShareRecord{
		ProviderID: prov.ID, TargetUserID: "u-alice", QuotaMode: store.AgentQuotaModeTurns, QuotaLimit: 10, Period: store.AgentQuotaPeriodDaily, Enabled: true,
	})
	_, _ = qSvc.RecordStepUsage(ctx, StepUsageInput{
		StepID: "s-pool-1", ProviderID: prov.ID, CallerUserID: "u-alice", SessionID: "sess-1", TurnID: "turn-1", ModelID: "deepseek-v4-pro",
	})
	st, err := qSvc.GetUserQuotaStatus(ctx, prov.ID, "u-alice")
	if err != nil {
		t.Fatal(err)
	}
	if st.PoolLimit != 50 || st.PoolUsed != 1 {
		t.Fatalf("expected pool_limit=50 pool_used=1, got %+v", st)
	}

	// 3. LiveTurn.trackPending emits run_updated with pending_confirms and finish emits run_done
	hub := NewAgentUserEventsHub(nil, nil)
	_, ch, cancel := hub.Subscribe(makeServiceTestPrincipal("u-alice", "alice", false, nil))
	defer cancel()
	broker := &agentTurnBroker{userEvents: hub}
	turn := &LiveTurn{
		sessionID:   "s-pending-evt",
		turnID:      "t-1",
		title:       "检查告警",
		ownerUserID: "u-alice",
		startedAt:   time.Now(),
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{},
		broker:      broker,
	}
	turn.publish("tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-1"}`))
	ev1 := <-ch
	if ev1.Type != "run_updated" || ev1.Run == nil || ev1.Run.PendingConfirms != 1 || ev1.Run.Status != "waiting_confirm" {
		t.Fatalf("expected run_updated with pending_confirms=1 waiting_confirm, got %+v", ev1)
	}
	turn.publish("tool_confirm_resolved", json.RawMessage(`{"tool_use_id":"tu-1"}`))
	ev2 := <-ch
	if ev2.Type != "run_updated" || ev2.Run == nil || ev2.Run.PendingConfirms != 0 || ev2.Run.Status != "running" {
		t.Fatalf("expected run_updated with pending_confirms=0 running, got %+v", ev2)
	}
	turn.finish()
	ev3 := <-ch
	if ev3.Type != "run_done" || ev3.Run == nil || ev3.Run.Status != "done" {
		t.Fatalf("expected run_done on finish, got %+v", ev3)
	}
}
