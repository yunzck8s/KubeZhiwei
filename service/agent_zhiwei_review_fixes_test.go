package service

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestZhiweiReviewFixes_SSRFValidationAndDialGuards(t *testing.T) {
	badURLs := []string{
		"",
		"   ",
		"ftp://api.example.com/v1",
		"https://user:pass@api.example.com/v1",
		"https://api.example.com/v1/{model}",
		"https://api.example.com/v1?foo=bar",
		"https://api.example.com/v1#frag",
		"https://api.example.com/v1\nX-Inject: 1",
	}
	for _, raw := range badURLs {
		if err := validateAgentProviderBaseURL(raw); err == nil {
			t.Fatalf("expected validateAgentProviderBaseURL(%q) to fail", raw)
		}
	}
	if err := validateAgentProviderBaseURL("https://api.deepseek.com/anthropic"); err != nil {
		t.Fatalf("expected valid URL to pass, got: %v", err)
	}

	origAllowLoopback := agentSSRFAllowLoopbackInTest
	agentSSRFAllowLoopbackInTest = false
	t.Cleanup(func() { agentSSRFAllowLoopbackInTest = origAllowLoopback })

	personalBlocked := []string{"127.0.0.1", "::1", "169.254.169.254", "10.0.0.1", "100.64.0.1", "0.0.0.0"}
	for _, rawIP := range personalBlocked {
		ip := net.ParseIP(rawIP)
		if ip == nil {
			t.Fatalf("failed to parse IP %q", rawIP)
		}
		if err := validateAgentDialIP(ip, false, false); err == nil {
			t.Fatalf("expected personal SSRF check to block %s", rawIP)
		}
	}
	// Even platform / private-allowed providers (e.g. Ollama) must block link-local metadata and unspecified IPs.
	for _, rawIP := range []string{"169.254.169.254", "0.0.0.0"} {
		if err := validateAgentDialIP(net.ParseIP(rawIP), true, true); err == nil {
			t.Fatalf("expected metadata/unspecified %s to remain blocked even when allowPrivate=true", rawIP)
		}
	}
	// Public internet IP passes.
	if err := validateAgentDialIP(net.ParseIP("1.1.1.1"), false, false); err != nil {
		t.Fatalf("expected public IP 1.1.1.1 to pass, got %v", err)
	}
}

func TestZhiweiReviewFixes_QuotaMultiCurrencyIdempotentReserveAndDeleteCascade(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	provStore, err := NewAgentProviderStore(filepath.Join(dir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := provStore.Create(AgentProvider{
		Name:       "MultiCurrency",
		Template:   AgentTemplateDeepseek,
		APIKey:     "sk-mc-1234",
		OwnerScope: AgentProviderOwnerScopePlatform,
		ShareMode:  AgentProviderShareModeAllUsers,
		Models: []AgentModel{
			{ID: "usd-model", Label: "USD", ContextWindow: 128000, EffortLevels: []string{AgentEffortMedium}},
			{ID: "cny-model", Label: "CNY", ContextWindow: 128000, EffortLevels: []string{AgentEffortMedium}},
		},
		ModelPricing: map[string]AgentModelPrice{
			"usd-model": {Currency: store.AgentQuotaCurrencyUSD, InputPer1M: 1.0},
			"cny-model": {Currency: store.AgentQuotaCurrencyCNY, InputPer1M: 2.0},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	qSvc := NewAgentQuotaService(provStore, nil, nil, filepath.Join(dir, "quota.json"))
	provStore.SetQuotaService(qSvc)

	if _, err := qSvc.UpsertQuotaPool(ctx, store.AgentProviderQuotaPoolRecord{
		ProviderID: p.ID, QuotaMode: store.AgentQuotaModeCost, Currency: store.AgentQuotaCurrencyCNY, QuotaLimit: 100, Period: store.AgentQuotaPeriodMonthly, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := qSvc.UpsertProviderShare(ctx, store.AgentProviderShareRecord{
		ProviderID: p.ID, TargetUserID: "u-alice", QuotaMode: store.AgentQuotaModeCost, Currency: store.AgentQuotaCurrencyCNY, QuotaLimit: 20, Period: store.AgentQuotaPeriodMonthly, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Idempotent reservation on same turnID: calling PreCheckAndReserve twice reserves once (Reserved == 0.01 CNY).
	if _, err := qSvc.PreCheckAndReserve(ctx, ReserveQuotaRequest{ProviderID: p.ID, UserID: "u-alice", TurnID: "t-dup"}); err != nil {
		t.Fatal(err)
	}
	if _, err := qSvc.PreCheckAndReserve(ctx, ReserveQuotaRequest{ProviderID: p.ID, UserID: "u-alice", TurnID: "t-dup"}); err != nil {
		t.Fatal(err)
	}
	stWith, err := qSvc.GetUserQuotaStatus(ctx, p.ID, "u-alice")
	if err != nil || stWith == nil || stWith.Reserved < 0.009 || stWith.Reserved > 0.011 {
		t.Fatalf("expected single idempotent reservation ~0.01 CNY, got %+v (err=%v)", stWith, err)
	}
	// Pre-step exclusion ignores own turn reservation.
	stExcl, err := qSvc.GetUserQuotaStatusExcludingTurn(ctx, p.ID, "u-alice", "t-dup")
	if err != nil || stExcl == nil || stExcl.Reserved != 0 {
		t.Fatalf("expected own turn reservation excluded, got %+v (err=%v)", stExcl, err)
	}
	_ = qSvc.ReleaseReservation(ctx, p.ID, "u-alice", "t-dup")

	// Mix USD + CNY usage and verify multi-currency normalization into CNY pool.
	if _, err := qSvc.RecordStepUsage(ctx, StepUsageInput{
		StepID: "s-usd", ProviderID: p.ID, CallerUserID: "u-alice", SessionID: "sess-1", TurnID: "t-usd", RoleKind: "main",
		ModelID: "usd-model", InputTokens: 1_000_000,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := qSvc.RecordStepUsage(ctx, StepUsageInput{
		StepID: "s-cny", ProviderID: p.ID, CallerUserID: "u-alice", SessionID: "sess-1", TurnID: "t-cny", RoleKind: "main",
		ModelID: "cny-model", InputTokens: 1_000_000,
	}); err != nil {
		t.Fatal(err)
	}
	analytics, err := qSvc.GetOwnerShareAnalytics(ctx, p.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	// $1.00 * defaultUsdToCnyRate (7.2) + ¥2.00 = ¥9.20
	if analytics.Total.CostAmount < 9.19 || analytics.Total.CostAmount > 9.21 {
		t.Fatalf("expected multi-currency total ~9.20 CNY, got %.4f", analytics.Total.CostAmount)
	}

	// Provider Delete must cascade delete quota pool & shares without deadlock.
	if err := provStore.Delete(p.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if pool, _ := qSvc.GetQuotaPool(ctx, p.ID); pool != nil {
		t.Fatalf("expected quota pool removed on provider delete, got %+v", pool)
	}
	if shares, _ := qSvc.ListProviderShares(ctx, p.ID); len(shares) != 0 {
		t.Fatalf("expected shares removed on provider delete, got %+v", shares)
	}
}

func TestZhiweiReviewFixes_PrefsUpdateLastModelNonClobbering(t *testing.T) {
	ctx := context.Background()
	svc := NewAgentPrefsService(nil, filepath.Join(t.TempDir(), "prefs.json"))
	if _, err := svc.Update(ctx, "u-1", store.UserAIPreferencesRecord{
		UserID:             "u-1",
		LastProviderID:     "p-old",
		LastModelID:        "m-old",
		LastEffort:         "low",
		SubagentEnabled:    true,
		SubagentProviderID: "p-sub",
		SubagentModelID:    "m-sub",
		SubagentEffort:     "high",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.UpdateLastModel(ctx, "u-1", "p-new", "m-new", "max"); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, "u-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.LastProviderID != "p-new" || got.LastModelID != "m-new" || got.LastEffort != "max" {
		t.Fatalf("last model not updated cleanly: %+v", got)
	}
	if !got.SubagentEnabled || got.SubagentProviderID != "p-sub" || got.SubagentModelID != "m-sub" || got.SubagentEffort != "high" {
		t.Fatalf("UpdateLastModel clobbered subagent fields: %+v", got)
	}
}

func TestZhiweiSeparateProviderReservationIsReconciled(t *testing.T) {
	t.Run("standalone", func(t *testing.T) {
		assertSeparateProviderReservationIsReconciled(t, nil)
	})
	t.Run("redis", func(t *testing.T) {
		mr := miniredis.RunT(t)
		rs := store.NewRedisStoreFromClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}), 2*time.Second)
		t.Cleanup(func() { _ = rs.Close() })
		assertSeparateProviderReservationIsReconciled(t, rs)
	})
}

func assertSeparateProviderReservationIsReconciled(t *testing.T, rs *store.RedisStore) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	providers := mustNewProviderStore(t, filepath.Join(dir, "providers.json"))
	quota := NewAgentQuotaService(providers, nil, rs, filepath.Join(dir, "quota.json"))
	addProvider := func(name string) string {
		t.Helper()
		p, err := providers.Create(AgentProvider{
			Name: name, Template: AgentTemplateDeepseek, BaseURL: "https://example.test", APIKey: "test",
			Enabled: true, OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers,
			Models: []AgentModel{{ID: "m", Label: "M", ContextWindow: 128000}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := quota.UpsertQuotaPool(ctx, store.AgentProviderQuotaPoolRecord{
			ProviderID: p.ID, Enabled: true, QuotaMode: store.AgentQuotaModeWeightedTokens,
			QuotaLimit: 1000, Period: store.AgentQuotaPeriodMonthly,
		}); err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	main, sub := addProvider("main"), addProvider("sub")
	entry := &LLMRouteEntry{
		TurnID: "turn-review", UserID: "u",
		MainCreds: &AgentCredentials{ProviderID: main, Model: "m"},
		SubCreds:  &AgentCredentials{ProviderID: sub, Model: "m"},
	}
	for _, provider := range []string{main, sub} {
		if _, err := quota.PreCheckAndReserve(ctx, ReserveQuotaRequest{
			ProviderID: provider, UserID: entry.UserID, TurnID: quotaReservationID(entry.TurnID, main, provider),
		}); err != nil {
			t.Fatal(err)
		}
	}
	router := NewAgentLLMRouter(providers, quota, nil)
	router.recordAndEmitStepUsage(ctx, entry, entry.SubCreds, true, "msg-review", "m", anthropicUsagePayload{InputTokens: 100})
	mainReserved, _ := quota.getTurnReservationAmounts(ctx, main, entry.TurnID)
	subReserved, _ := quota.getTurnReservationAmounts(ctx, sub, entry.TurnID+":sub")
	if mainReserved != 1000 || subReserved != 900 {
		t.Fatalf("expected main reserve 1000 and sub reserve 900, got main=%v sub=%v", mainReserved, subReserved)
	}
	if msg, _ := router.checkPreStepQuota(ctx, entry, entry.SubCreds); msg != "" {
		t.Fatalf("subagent was blocked by its own reservation: %s", msg)
	}
	if len(quota.ledger) != 1 || quota.ledger[0].TurnID != entry.TurnID {
		t.Fatalf("ledger must retain the business turn ID: %+v", quota.ledger)
	}
	for _, provider := range []string{main, sub} {
		if err := quota.ReleaseReservation(ctx, provider, entry.UserID, entry.reservationID(provider)); err != nil {
			t.Fatal(err)
		}
		if reserved, _ := quota.currentReserveAmounts(ctx, provider, entry.UserID); reserved != 0 {
			t.Fatalf("provider %s retains %v after release", provider, reserved)
		}
	}
}

func TestZhiweiReviewFixes_TurnBrokerRemotePublishEventRelay(t *testing.T) {
	rt, _, _, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	started := make(chan struct{})
	stopCh := make(chan struct{})

	brokerA := newAgentTurnBroker(
		func(_ context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
			emit("turn_start", json.RawMessage(`{"ok":true}`))
			close(started)
			<-stopCh
			return nil
		},
		nil,
	)
	defer func() {
		close(stopCh)
		brokerA.Close()
	}()

	lt, err := brokerA.Start(&AgentChatRequest{SessionID: "s-pub-relay", Message: "test"}, "Relay")
	if err != nil {
		t.Fatal(err)
	}
	<-started
	_, ch, unsub := lt.Subscribe()
	defer unsub()

	// Switch pod identity to pod-b and create remote brokerB referencing the same Redis.
	rtB := *rt
	rtB.PodName = "pod-b"
	SetHARuntime(&rtB)
	brokerB := newAgentTurnBroker(nil, nil)
	defer brokerB.Close()

	ctx := context.Background()
	stale := json.RawMessage(`{"id":"stale"}`)
	brokerB.PublishEvent(ctx, "s-pub-relay", "previous-turn", "experience_proposed", stale)
	if err := brokerB.relayPublishEvent(ctx, lt.ownerPod, "s-pub-relay", "previous-turn", "experience_proposed", stale); err == nil {
		t.Fatal("owner accepted event from a different turn")
	}
	if err := brokerB.relayCtrlCommand(ctx, lt.ownerPod, redisCtrlCommand{
		Kind: "publish_event", SessionID: "s-pub-relay", Event: "experience_proposed", EventData: stale,
	}); err == nil {
		t.Fatal("owner accepted unversioned event relay")
	}
	brokerB.PublishEvent(ctx, "s-pub-relay", lt.TurnID(), "experience_proposed", json.RawMessage(`{"id":"exp-1"}`))

	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Event == "experience_proposed" {
				if !strings.Contains(string(ev.Data), "exp-1") {
					t.Fatalf("received an event from a different turn: %s", ev.Data)
				}
				activeKey := store.RedisKeyAgentTurnActive("s-pub-relay")
				if err := rt.Redis.Client().Set(ctx, activeKey, "new-owner-turn", time.Minute).Err(); err != nil {
					t.Fatal(err)
				}
				if err := brokerB.relayPublishEvent(ctx, lt.ownerPod, "s-pub-relay", lt.TurnID(), "experience_proposed", stale); err == nil {
					t.Fatal("former owner accepted event after another turn took ownership")
				}
				if got := rt.Redis.Client().Get(ctx, activeKey).Val(); got != "new-owner-turn" {
					t.Fatalf("former owner changed the active turn to %q", got)
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for cross-pod publish_event relay to owner pod")
		}
	}
}

type captureReviewRunner struct {
	lastPayload sidecarChatPayload
	turnFailed  bool
}

func (r *captureReviewRunner) Name() string { return "capture-review-runner" }

func (r *captureReviewRunner) RunChatStream(_ context.Context, payload any, onEvent func(AgentSSEEvent) error) error {
	raw, _ := json.Marshal(payload)
	_ = json.Unmarshal(raw, &r.lastPayload)
	if r.turnFailed {
		return onEvent(AgentSSEEvent{Event: "error", Data: json.RawMessage(`{"message":"turn failed"}`)})
	}
	_ = onEvent(AgentSSEEvent{Event: "done", Data: json.RawMessage(`{"usage":{"input_tokens":1,"output_tokens":1},"total_cost_usd":0}`)})
	return nil
}

func (r *captureReviewRunner) AbortTurn(context.Context, string, string) error { return nil }

func TestZhiweiReviewFixes_AllowModelSwitchNativeAnthropicAndForkedContext(t *testing.T) {
	if !isNativeAnthropicEndpoint("https://api.anthropic.com", "") {
		t.Fatal("expected api.anthropic.com to be native")
	}
	if !isNativeAnthropicEndpoint("", "anthropic") {
		t.Fatal("expected empty baseURL + anthropic template to be native")
	}
	if isNativeAnthropicEndpoint("https://api.deepseek.com/anthropic", "anthropic") {
		t.Fatal("expected third-party baseURL to override template and return false")
	}
	if isNativeAnthropicEndpoint("", "custom") {
		t.Fatal("expected non-anthropic template with empty URL to return false")
	}

	dir := t.TempDir()
	svc := &AgentService{
		cfg:       &config.AgentConfig{Enabled: true, SidecarURL: "http://127.0.0.1:19192"},
		Sessions:  mustNewSessionStore(t, filepath.Join(dir, "sessions.json")),
		Providers: mustNewProviderStore(t, filepath.Join(dir, "providers.json")),
		Prefs:     NewAgentPrefsService(nil, filepath.Join(dir, "prefs.json")),
		Runner:    &captureReviewRunner{},
	}
	p1, err := svc.Providers.Create(AgentProvider{
		Name: "P1", Template: AgentTemplateDeepseek, BaseURL: "https://api.deepseek.com/anthropic", APIKey: "sk-1", OwnerUserID: "u-alice",
		OwnerScope: AgentProviderOwnerScopePersonal, Enabled: true,
		Models: []AgentModel{{ID: "m1", Label: "M1", ContextWindow: 128000, EffortLevels: []string{AgentEffortMedium}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := svc.Providers.Create(AgentProvider{
		Name: "P2", Template: AgentTemplateCustom, BaseURL: "https://api.anthropic.com", AuthStyle: AgentAuthAPIKey, APIKey: "sk-2",
		OwnerUserID: "u-alice", OwnerScope: AgentProviderOwnerScopePersonal, Enabled: true,
		Models: []AgentModel{{ID: "claude-opus-4-6", Label: "Claude", ContextWindow: 200000, EffortLevels: []string{AgentEffortHigh}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = svc.Prefs.Update(context.Background(), "u-alice", store.UserAIPreferencesRecord{
		UserID: "u-alice", LastProviderID: p1.ID, LastModelID: "m1", LastEffort: AgentEffortMedium,
	})
	sess := svc.Sessions.CreateWithMeta("u-alice", "Locked", "", "", "", "", p1.ID, p1.Name, "m1", AgentEffortMedium)

	// Without AllowModelSwitch: blocked
	if err := svc.Chat(context.Background(), &AgentChatRequest{
		SessionID: sess.ID, OwnerUserID: "u-alice", ProviderID: p2.ID, ModelID: "claude-opus-4-6", Message: "hi",
	}, func(string, json.RawMessage) {}); err == nil {
		t.Fatal("expected historical session model lock without AllowModelSwitch")
	}

	// With AllowModelSwitch: allowed, native Anthropic detected, and sticky Prefs not overwritten!
	runner := svc.Runner.(*captureReviewRunner)
	switchRequest := AgentChatRequest{
		SessionID: sess.ID, OwnerUserID: "u-alice", ProviderID: p2.ID, ModelID: "claude-opus-4-6",
		SubagentProviderID: p2.ID, SubagentModelID: "claude-opus-4-6", SubagentEffort: AgentEffortHigh,
		AllowModelSwitch: true, Message: "switch now",
	}
	runner.turnFailed = true
	if err := svc.Chat(context.Background(), &switchRequest, func(event string, _ json.RawMessage) {
		if event == "model_binding_committed" {
			t.Fatal("failed turn committed its model binding")
		}
	}); err != nil {
		t.Fatal(err)
	}
	if got := svc.Sessions.Get(sess.ID); got.ProviderID != p1.ID || got.ModelID != "m1" || got.SubagentProviderID != "" {
		t.Fatalf("failed turn changed the saved model binding: %+v", got)
	}
	runner.turnFailed = false
	committed := false
	if err := svc.Chat(context.Background(), &switchRequest, func(event string, data json.RawMessage) {
		switch event {
		case "model_binding_committed":
			got := svc.Sessions.Get(sess.ID)
			var binding struct {
				ProviderID      string `json:"provider_id"`
				Model           string `json:"model"`
				SubagentModelID string `json:"subagent_model_id"`
			}
			if err := json.Unmarshal(data, &binding); err != nil || binding.ProviderID != p2.ID ||
				binding.Model != "claude-opus-4-6" || binding.SubagentModelID != "" ||
				got.ProviderID != binding.ProviderID || got.ModelID != binding.Model || got.SubagentModelID != "" {
				t.Fatalf("commit event does not reflect durable state: payload=%s saved=%+v err=%v", data, got, err)
			}
			committed = true
		case "done":
			if !committed {
				t.Fatal("terminal arrived before the binding commit")
			}
		}
	}); err != nil {
		t.Fatalf("expected AllowModelSwitch=true to succeed, got: %v", err)
	}
	if !committed {
		t.Fatal("successful turn omitted model binding commit")
	}
	if err := svc.Chat(context.Background(), &AgentChatRequest{
		SessionID: sess.ID, OwnerUserID: "u-alice", ProviderID: p2.ID, ModelID: "claude-opus-4-6", Message: "follow up",
	}, nil); err != nil {
		t.Fatalf("expected the next turn to accept the committed model: %v", err)
	}
	if runner.lastPayload.Credentials.IsNativeAnthropic == nil || !*runner.lastPayload.Credentials.IsNativeAnthropic {
		t.Fatalf("expected IsNativeAnthropic=true for api.anthropic.com, got %+v", runner.lastPayload.Credentials.IsNativeAnthropic)
	}
	pref, _ := svc.Prefs.Get(context.Background(), "u-alice")
	if pref.LastProviderID != p1.ID || pref.LastModelID != "m1" {
		t.Fatalf("AllowModelSwitch should not overwrite sticky Prefs, got %+v", pref)
	}

	// Forked system session injects truncated parent summary (<= 6KB) on turn 1 when SdkSessionID == "",
	// and omits it once SdkSessionID is recorded on turn 2.
	parentSess := svc.Sessions.CreateWithMeta("system:investigate", "Alert Root Cause", AgentSessionKindInvestigate, "", "", "", p1.ID, p1.Name, "m1", AgentEffortMedium)
	svc.Sessions.TouchAfterTurn(parentSess.ID, "sdk-parent-1", p1.ID, p1.Name, "m1", AgentEffortMedium, 0, 0, 0)
	msgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/session/sdk-parent-1/messages" {
			http.NotFound(w, r)
			return
		}
		longBody := strings.Repeat("OOM诊断堆栈细节-", 600)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"messages": []map[string]string{
				{"role": "tool", "text": "memory-only-marker"},
				{"role": "assistant", "text": longBody},
			},
		})
	}))
	defer msgSrv.Close()
	svc.cfg.SidecarURL = msgSrv.URL
	svc.MemoryInbox = NewAgentMemoryInboxService(nil, nil)

	forked, ferr := svc.Sessions.ForkSystemSessionForUser(parentSess, "u-alice")
	if ferr != nil {
		t.Fatalf("ForkSystemSessionForUser failed: %v", ferr)
	}
	if err := svc.Chat(context.Background(), &AgentChatRequest{
		SessionID: forked.ID, OwnerUserID: "u-alice", ProviderID: p1.ID, ModelID: "m1", Message: "explain more",
		ExecutionScope: BuildAgentExecutionScope(makeServiceTestPrincipal("u-alice", "alice", true, nil), ""),
	}, func(string, json.RawMessage) {}); err != nil {
		t.Fatalf("forked turn 1 failed: %v", err)
	}
	if !strings.Contains(runner.lastPayload.SystemPromptExtra, parentSess.ID) || !strings.Contains(runner.lastPayload.SystemPromptExtra, "...(已截断)") {
		t.Fatalf("expected truncated parent context in SystemPromptExtra, got len=%d", len(runner.lastPayload.SystemPromptExtra))
	}
	if strings.Contains(runner.lastPayload.SystemPromptExtra, "memory-only-marker") {
		t.Fatal("fork included old tool result")
	}
	if len(runner.lastPayload.SystemPromptExtra) > 6200 {
		t.Fatalf("expected parent context <= 6144 bytes (+ minor padding), got %d", len(runner.lastPayload.SystemPromptExtra))
	}
	svc.Sessions.TouchAfterTurn(forked.ID, "pi:sdk-forked-1", p1.ID, p1.Name, "m1", AgentEffortMedium, 0, 0, 0)
	runner.lastPayload.SystemPromptExtra = ""
	if err := svc.Chat(context.Background(), &AgentChatRequest{
		SessionID: forked.ID, OwnerUserID: "u-alice", ProviderID: p1.ID, ModelID: "m1", Message: "turn 2",
	}, func(string, json.RawMessage) {}); err != nil {
		t.Fatalf("forked turn 2 failed: %v", err)
	}
	if strings.Contains(runner.lastPayload.SystemPromptExtra, parentSess.ID) {
		t.Fatalf("expected parent context skipped once SdkSessionID is set, got %q", runner.lastPayload.SystemPromptExtra)
	}
}

func TestZhiweiReviewFixes_PoolQuotaCrossModeBlockAndPlatformPrivateCreator(t *testing.T) {
	// 1. Exhausted cost/weighted_tokens pool MUST block a turns-mode user share even with active TurnID.
	if !shouldBlockPreStepQuota(&LLMRouteEntry{TurnID: "turn-1"}, &UserQuotaStatus{
		Allowed:       false,
		Reason:        "pool_quota_exceeded",
		QuotaMode:     store.AgentQuotaModeTurns,
		Limit:         10,
		Used:          2,
		PoolExhausted: true,
		PoolQuotaMode: store.AgentQuotaModeCost,
		PoolLimit:     100,
		PoolUsed:      101,
	}) {
		t.Fatal("expected exhausted cost pool to block turns-mode user share")
	}
	if shouldBlockPreStepQuota(&LLMRouteEntry{TurnID: "turn-2"}, &UserQuotaStatus{
		Allowed:       false,
		Reason:        "pool_quota_exceeded",
		QuotaMode:     store.AgentQuotaModeTurns,
		Limit:         10,
		Used:          2,
		PoolExhausted: true,
		PoolQuotaMode: store.AgentQuotaModeTurns,
		PoolLimit:     10,
		PoolUsed:      10,
	}) {
		t.Fatal("expected in-flight reserved turn (PoolUsed <= PoolLimit in turns mode) to finish step")
	}

	// 2. 1A semantic: Platform+private provider is strictly background-only (system:*); all humans (even creator/admin) are rejected with provider_private, and OwnerUserID is cleared.
	ctx := context.Background()
	dir := t.TempDir()
	pstore := mustNewProviderStore(t, filepath.Join(dir, "providers.json"))
	prov, err := pstore.Create(AgentProvider{
		Name: "Platform Private", Template: AgentTemplateDeepseek, BaseURL: "https://api.deepseek.com/anthropic", APIKey: "sk-priv",
		OwnerUserID: "u-creator", OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModePrivate, Enabled: true,
		Models: []AgentModel{{ID: "m1", Label: "M1", ContextWindow: 128000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if prov.OwnerUserID != "" {
		t.Fatalf("expected platform provider OwnerUserID cleared to empty, got %q", prov.OwnerUserID)
	}
	qSvc := NewAgentQuotaService(pstore, nil, nil, filepath.Join(dir, "quota.json"))

	creatorSt, err := qSvc.GetUserQuotaStatus(ctx, prov.ID, "u-creator")
	if err != nil || creatorSt.Allowed || creatorSt.Reason != "provider_private" {
		t.Fatalf("expected platform+private human creator rejected with provider_private, got st=%+v err=%v", creatorSt, err)
	}
	otherSt, err := qSvc.GetUserQuotaStatus(ctx, prov.ID, "u-other")
	if err != nil || otherSt.Allowed || otherSt.Reason != "provider_private" {
		t.Fatalf("expected non-creator rejected with provider_private, got st=%+v err=%v", otherSt, err)
	}
	for _, sysActor := range []string{"system:investigate", "system:schedule"} {
		sysSt, serr := qSvc.GetUserQuotaStatus(ctx, prov.ID, sysActor)
		if serr != nil || !sysSt.Allowed {
			t.Fatalf("expected platform+private allowed for %s, got st=%+v err=%v", sysActor, sysSt, serr)
		}
		if res, rerr := qSvc.PreCheckAndReserve(ctx, ReserveQuotaRequest{ProviderID: prov.ID, UserID: sysActor, TurnID: "t-priv-" + sysActor}); rerr != nil || !res.Allowed {
			t.Fatalf("expected reserve allowed for %s, got res=%+v err=%v", sysActor, res, rerr)
		}
	}
	_, oerr := qSvc.PreCheckAndReserve(ctx, ReserveQuotaRequest{ProviderID: prov.ID, UserID: "u-other", TurnID: "t-priv-deny"})
	if !errors.Is(oerr, ErrQuotaAccessDenied) {
		t.Fatalf("expected ErrQuotaAccessDenied for human on platform+private, got %v", oerr)
	}
}

func mustNewProviderStore(t *testing.T, path string) *AgentProviderStore {
	t.Helper()
	st, err := NewAgentProviderStore(path)
	if err != nil && !errors.Is(err, nil) {
		t.Fatal(err)
	}
	return st
}

func mustNewSessionStore(t *testing.T, path string) *AgentSessionStore {
	t.Helper()
	st, err := NewAgentSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}
