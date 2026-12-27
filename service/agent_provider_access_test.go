package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestZhiweiRefactor_BackgroundExemptAndPersonalOwnerExempt2A(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	pstore := mustNewProviderStore(t, filepath.Join(dir, "providers.json"))
	qSvc := NewAgentQuotaService(pstore, nil, nil, filepath.Join(dir, "quota.json"))
	pstore.SetQuotaService(qSvc)

	// 1. Platform provider with exhausted pool blocks human chat, exempts system:investigate & system:schedule,
	//    and excludes system:* usage from pool aggregation.
	platProv, err := pstore.Create(AgentProvider{
		Name: "Plat Pool", Template: AgentTemplateDeepseek, BaseURL: "https://api.deepseek.com/anthropic", APIKey: "sk-plat",
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers, Enabled: true,
		Models: []AgentModel{{ID: "m1", Label: "M1", ContextWindow: 128000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := qSvc.UpsertQuotaPool(ctx, store.AgentProviderQuotaPoolRecord{
		ProviderID: platProv.ID, QuotaMode: store.AgentQuotaModeTurns, Period: store.AgentQuotaPeriodDaily, QuotaLimit: 2, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	// Background task records 3 turns: pool usage MUST remain 0 for humans because system:* is excluded.
	for i := 0; i < 3; i++ {
		if _, err := qSvc.RecordStepUsage(ctx, StepUsageInput{
			ProviderID: platProv.ID, CallerUserID: "system:investigate", SessionID: "s-inv", TurnID: "bg-" + string(rune('a'+i)),
			StepID: "bg-step-" + string(rune('a'+i)), ModelID: "m1", StepCount: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	aliceSt, err := qSvc.GetUserQuotaStatus(ctx, platProv.ID, "u-alice")
	if err != nil || !aliceSt.Allowed || aliceSt.PoolUsed != 0 {
		t.Fatalf("expected system:* excluded from pool usage (pool_used=0), got st=%+v err=%v", aliceSt, err)
	}
	// Human consumes 2 turns -> pool exhausted
	for i := 0; i < 2; i++ {
		if _, err := qSvc.RecordStepUsage(ctx, StepUsageInput{
			ProviderID: platProv.ID, CallerUserID: "u-alice", SessionID: "s-h", TurnID: "h-" + string(rune('a'+i)),
			StepID: "h-step-" + string(rune('a'+i)), ModelID: "m1", StepCount: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	aliceBlocked, _ := qSvc.GetUserQuotaStatus(ctx, platProv.ID, "u-alice")
	if aliceBlocked.Allowed || aliceBlocked.Reason != "pool_quota_exceeded" {
		t.Fatalf("expected human blocked by exhausted platform pool, got %+v", aliceBlocked)
	}
	if _, rerr := qSvc.PreCheckAndReserve(ctx, ReserveQuotaRequest{ProviderID: platProv.ID, UserID: "u-alice", TurnID: "h-block"}); !errors.Is(rerr, ErrQuotaExceeded) {
		t.Fatalf("expected human PreCheckAndReserve ErrQuotaExceeded, got %v", rerr)
	}
	for _, sysUID := range []string{"system:investigate", "system:schedule"} {
		sysSt, serr := qSvc.GetUserQuotaStatus(ctx, platProv.ID, sysUID)
		if serr != nil || !sysSt.Allowed || sysSt.PoolExhausted {
			t.Fatalf("expected %s exempt from exhausted platform pool, got st=%+v err=%v", sysUID, sysSt, serr)
		}
		if res, rerr := qSvc.PreCheckAndReserve(ctx, ReserveQuotaRequest{ProviderID: platProv.ID, UserID: sysUID, TurnID: "sys-" + sysUID}); rerr != nil || !res.Allowed {
			t.Fatalf("expected %s reserve allowed, got res=%+v err=%v", sysUID, res, rerr)
		}
	}

	// 2. Personal provider with exhausted guest pool excludes owner usage and never blocks owner.
	persProv, err := pstore.Create(AgentProvider{
		Name: "Alice Personal", Template: AgentTemplateDeepseek, BaseURL: "https://api.deepseek.com/anthropic", APIKey: "sk-alice",
		OwnerScope: AgentProviderOwnerScopePersonal, OwnerUserID: "u-alice", ShareMode: AgentProviderShareModeSpecificUsers, Enabled: true,
		Models: []AgentModel{{ID: "m1", Label: "M1", ContextWindow: 128000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := qSvc.ReplaceProviderSharing(ctx, persProv.ID, &store.AgentProviderQuotaPoolRecord{
		ProviderID: persProv.ID, QuotaMode: store.AgentQuotaModeTurns, Period: store.AgentQuotaPeriodDaily, QuotaLimit: 1, Enabled: true,
	}, true, []store.AgentProviderShareRecord{
		{ProviderID: persProv.ID, TargetUserID: "u-bob", QuotaMode: store.AgentQuotaModeTurns, Period: store.AgentQuotaPeriodDaily, QuotaLimit: 5, Enabled: true},
	}); err != nil {
		t.Fatal(err)
	}
	// Owner uses 3 turns -> must NOT fill guest pool
	for i := 0; i < 3; i++ {
		_, _ = qSvc.RecordStepUsage(ctx, StepUsageInput{
			ProviderID: persProv.ID, CallerUserID: "u-alice", TurnID: "own-" + string(rune('a'+i)), StepID: "own-s-" + string(rune('a'+i)), ModelID: "m1",
		})
	}
	bobBefore, _ := qSvc.GetUserQuotaStatus(ctx, persProv.ID, "u-bob")
	if !bobBefore.Allowed || bobBefore.PoolUsed != 0 {
		t.Fatalf("expected owner usage excluded from personal guest pool, got %+v", bobBefore)
	}
	// Guest consumes 1 turn -> guest pool full -> Bob blocked, Alice still exempt & unlimited
	_, _ = qSvc.RecordStepUsage(ctx, StepUsageInput{
		ProviderID: persProv.ID, CallerUserID: "u-bob", TurnID: "bob-1", StepID: "bob-s-1", ModelID: "m1",
	})
	bobAfter, _ := qSvc.GetUserQuotaStatus(ctx, persProv.ID, "u-bob")
	if bobAfter.Allowed || bobAfter.Reason != "pool_quota_exceeded" {
		t.Fatalf("expected Bob blocked by personal pool exhaustion, got %+v", bobAfter)
	}
	aliceOwn, _ := qSvc.GetUserQuotaStatus(ctx, persProv.ID, "u-alice")
	if !aliceOwn.Allowed || !aliceOwn.Unlimited || aliceOwn.PoolExhausted {
		t.Fatalf("expected personal owner exempt and never blocked by pool, got %+v", aliceOwn)
	}
	if res, rerr := qSvc.PreCheckAndReserve(ctx, ReserveQuotaRequest{ProviderID: persProv.ID, UserID: "u-alice", TurnID: "own-ok"}); rerr != nil || !res.Allowed {
		t.Fatalf("expected personal owner reserve allowed even when pool full, got res=%+v err=%v", res, rerr)
	}
}

func TestZhiweiRefactor_SpecificUsersNoWildcardCrossModeAndPricing(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	pstore := mustNewProviderStore(t, filepath.Join(dir, "providers.json"))
	qSvc := NewAgentQuotaService(pstore, nil, nil, filepath.Join(dir, "quota.json"))
	pstore.SetQuotaService(qSvc)

	prov, err := pstore.Create(AgentProvider{
		Name: "Strict Sharing", Template: AgentTemplateDeepseek, BaseURL: "https://api.deepseek.com/anthropic", APIKey: "sk-strict",
		OwnerScope: AgentProviderOwnerScopePersonal, OwnerUserID: "u-alice", ShareMode: AgentProviderShareModeSpecificUsers, Enabled: true,
		Models: []AgentModel{
			{ID: "deepseek-v4-pro", Label: "Pro", ContextWindow: 128000},
			{ID: "deepseek-v4-flash", Label: "Flash", ContextWindow: 128000},
		},
		ModelPricing: map[string]AgentModelPrice{
			"deepseek-v4-pro": {Currency: "CNY", InputPer1M: 10.0, OutputPer1M: 20.0},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Inject a stale "*" share record; specific_users MUST still reject Charlie and forbid wildcard fallback.
	if _, _, err := qSvc.ReplaceProviderSharing(ctx, prov.ID, &store.AgentProviderQuotaPoolRecord{
		ProviderID: prov.ID, QuotaMode: store.AgentQuotaModeTurns, Period: store.AgentQuotaPeriodDaily, QuotaLimit: 10, Enabled: true,
	}, true, []store.AgentProviderShareRecord{
		{ProviderID: prov.ID, TargetUserID: "*", QuotaMode: store.AgentQuotaModeTurns, Period: store.AgentQuotaPeriodDaily, QuotaLimit: 5, Enabled: true},
		{ProviderID: prov.ID, TargetUserID: "u-bob", QuotaMode: store.AgentQuotaModeCost, Currency: "CNY", Period: store.AgentQuotaPeriodDaily, QuotaLimit: 5.0, Enabled: true},
	}); err != nil {
		t.Fatal(err)
	}
	if dec, _ := EvaluateProviderAccess(ctx, qSvc, prov, NewProviderAccessActor("u-charlie"), ""); dec.Allowed || dec.Reason != "not_shared_with_user" {
		t.Fatalf("specific_users must NOT fall back to wildcard '*', got %+v", dec)
	}
	if _, _, merr := pstore.CanUserAccessProviderModel("u-charlie", prov.ID, "deepseek-v4-pro"); merr == nil {
		t.Fatal("CanUserAccessProviderModel must deny u-charlie under specific_users even with stale '*'")
	}

	// Cross-mode precheck: pool=turns (limit=10) + share=cost (limit=5 CNY), and PricingModelID overrides aliased upstream ModelID.
	if res, err := qSvc.PreCheckAndReserve(ctx, ReserveQuotaRequest{ProviderID: prov.ID, UserID: "u-bob", TurnID: "cm-1"}); err != nil || !res.Allowed || res.PoolReserved != 1 || res.UserReserved != 0.01 {
		t.Fatalf("unexpected cross-mode reserve: res=%+v err=%v", res, err)
	}
	recRes, err := qSvc.RecordStepUsage(ctx, StepUsageInput{
		ProviderID:     prov.ID,
		CallerUserID:   "u-bob",
		TurnID:         "cm-1",
		StepID:         "cm-1:1:msg_1",
		ModelID:        "deepseek-v4-pro-202609", // upstream dated alias not in ModelPricing
		PricingModelID: "deepseek-v4-pro",        // configured ID IS in ModelPricing (10 CNY/1M input)
		InputTokens:    500_000,                  // 5.0 CNY -> exhausts Bob's 5 CNY cost share!
	})
	if err != nil {
		t.Fatal(err)
	}
	if recRes.Ledger.CostAmount < 4.99 || !recRes.QuotaExceeded || recRes.ExceededReason != "user_quota_exceeded" {
		t.Fatalf("expected PricingModelID match & user_quota_exceeded, got %+v", recRes)
	}

	// CST (UTC+8) rollover check: 2026-12-09 00:30 CST == 2026-12-08 16:30 UTC -> daily start is 2026-12-08 16:00 UTC!
	cstNow := time.Date(2026, 12, 8, 16, 30, 0, 0, time.UTC)
	dailyStart := QuotaPeriodStart(store.AgentQuotaPeriodDaily, cstNow)
	if dailyStart == nil || dailyStart.Format(time.RFC3339) != "2026-12-08T16:00:00Z" {
		t.Fatalf("expected CST daily start 2026-12-08T16:00:00Z, got %v", dailyStart)
	}
}

func TestZhiweiRefactor_ChatLifecycleQuotaSSEAndSubagentSemantics(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	runner := &captureReviewRunner{}
	pstore := mustNewProviderStore(t, filepath.Join(dir, "providers.json"))
	qSvc := NewAgentQuotaService(pstore, nil, nil, filepath.Join(dir, "quota.json"))
	pstore.SetQuotaService(qSvc)
	prefs := NewAgentPrefsService(nil, filepath.Join(dir, "prefs.json"))
	svc := &AgentService{
		cfg:       &config.AgentConfig{Enabled: true, SidecarURL: "http://127.0.0.1:19192"},
		Sessions:  mustNewSessionStore(t, filepath.Join(dir, "sessions.json")),
		Providers: pstore,
		Quota:     qSvc,
		Prefs:     prefs,
		Runner:    runner,
	}

	pMain, _ := pstore.Create(AgentProvider{
		Name: "Main Plat", Template: AgentTemplateDeepseek, BaseURL: "https://api.deepseek.com/anthropic", APIKey: "sk-m",
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers, Enabled: true,
		Models: []AgentModel{{ID: "main-m1", Label: "Main1", ContextWindow: 128000, EffortLevels: []string{AgentEffortLow, AgentEffortHigh}}},
	})
	pSub, _ := pstore.Create(AgentProvider{
		Name: "Sub Plat", Template: AgentTemplateDeepseek, BaseURL: "https://api.deepseek.com/anthropic", APIKey: "sk-s",
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers, Enabled: true,
		Models: []AgentModel{{ID: "sub-m1", Label: "Sub1", ContextWindow: 128000, EffortLevels: []string{AgentEffortLow, AgentEffortMedium, AgentEffortHigh}}},
	})
	_, _ = qSvc.UpsertQuotaPool(ctx, store.AgentProviderQuotaPoolRecord{
		ProviderID: pMain.ID, QuotaMode: store.AgentQuotaModeTurns, Period: store.AgentQuotaPeriodDaily, QuotaLimit: 3, Enabled: true,
	})
	_, _ = prefs.Patch(ctx, "u-alice", UserAIPreferencesPatch{
		SubagentEnabled:    accessBoolPtr(true),
		SubagentProviderID: accessStrPtr(pSub.ID),
		SubagentModelID:    accessStrPtr("sub-m1"),
	})

	// 1. Default subagent effort when omitted in ResolveChatForUser is AgentEffortLow.
	_, sc, _, err := pstore.ResolveChatForUser("u-alice",
		AgentModelRef{ProviderID: pMain.ID, ModelID: "main-m1"},
		AgentModelRef{ProviderID: pSub.ID, ModelID: "sub-m1"},
	)
	if err != nil || sc == nil || sc.Effort != AgentEffortLow {
		t.Fatalf("expected default subagent effort low, got sc=%+v err=%v", sc, err)
	}

	// 2. Failed Turn 1 must NOT lock session binding or overwrite Prefs.LastProviderID.
	runner.turnFailed = true
	_ = svc.Chat(ctx, &AgentChatRequest{
		OwnerUserID: "u-alice", ProviderID: pMain.ID, ModelID: "main-m1", Message: "fail turn 1",
	}, func(string, json.RawMessage) {})
	sessions := svc.Sessions.ListForOwner("u-alice")
	if len(sessions) != 1 || sessions[0].ProviderID != "" {
		t.Fatalf("expected failed Turn 1 session to remain unbound, got %+v", sessions)
	}
	if pf, _ := prefs.Get(ctx, "u-alice"); pf.LastProviderID != "" {
		t.Fatalf("expected failed Turn 1 not to set LastProviderID, got %+v", pf)
	}

	// 3. subagent_enabled=false disables subagent and does not reserve subagent quota or bind SubagentProviderID; follow-main leaves SubagentProviderID empty.
	runner.turnFailed = false
	off := false
	var subOffSessID string
	err = svc.Chat(ctx, &AgentChatRequest{
		OwnerUserID: "u-alice", ProviderID: pMain.ID, ModelID: "main-m1", Message: "run with sub off",
		SubagentEnabled: &off, SubagentProviderID: pSub.ID, SubagentModelID: "sub-m1",
	}, func(ev string, data json.RawMessage) {
		if ev == "resolved" {
			var r struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(data, &r)
			subOffSessID = r.SessionID
		}
	})
	if err != nil {
		t.Fatalf("chat with subagent_enabled=false failed: %v", err)
	}
	if runner.lastPayload.SubagentConfig == nil || runner.lastPayload.SubagentConfig.Enabled == nil || *runner.lastPayload.SubagentConfig.Enabled {
		t.Fatalf("expected SubagentConfig.Enabled=false, got %+v", runner.lastPayload.SubagentConfig)
	}
	sessAfter := svc.Sessions.Get(subOffSessID)
	if sessAfter == nil || sessAfter.SubagentEnabled == nil || *sessAfter.SubagentEnabled {
		t.Fatalf("expected session SubagentEnabled=false persisted, got %+v", sessAfter)
	}
	if sessAfter.SubagentProviderID != "" {
		t.Fatalf("expected SubagentProviderID empty when subagent disabled, got %q", sessAfter.SubagentProviderID)
	}

	// Follow-main session (no subagent pref, subagent enabled) must leave SubagentProviderID empty instead of copying mainCreds.
	_, _ = prefs.Patch(ctx, "u-bob", UserAIPreferencesPatch{SubagentEnabled: accessBoolPtr(true)})
	if err := svc.Chat(ctx, &AgentChatRequest{
		OwnerUserID: "u-bob", ProviderID: pMain.ID, ModelID: "main-m1", Message: "follow main test",
	}, func(string, json.RawMessage) {}); err != nil {
		t.Fatalf("follow-main chat failed: %v", err)
	}
	bobSess := svc.Sessions.ListForOwner("u-bob")[0]
	if bobSess.SubagentProviderID != "" || bobSess.SubagentModelID != "" {
		t.Fatalf("expected follow-main session to leave SubagentProviderID/ModelID empty, got %+v", bobSess)
	}

	// 4. Exhaust pMain pool -> next Chat emits structured quota_exhausted SSE event before error return.
	for i := 0; i < 3; i++ {
		_, _ = qSvc.RecordStepUsage(ctx, StepUsageInput{
			ProviderID: pMain.ID, CallerUserID: "u-alice", TurnID: "full-" + string(rune('a'+i)), StepID: "full-s-" + string(rune('a'+i)), ModelID: "main-m1",
		})
	}
	var quotaEvData string
	qErr := svc.Chat(ctx, &AgentChatRequest{
		OwnerUserID: "u-alice", ProviderID: pMain.ID, ModelID: "main-m1", Message: "blocked by pool",
	}, func(event string, data json.RawMessage) {
		if event == "quota_exhausted" {
			quotaEvData = string(data)
		}
	})
	if !errors.Is(qErr, ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded, got %v", qErr)
	}
	if quotaEvData == "" || !strings.Contains(quotaEvData, `"quota_scope":"pool"`) || !strings.Contains(quotaEvData, "共享总配额池") {
		t.Fatalf("expected structured quota_exhausted SSE with pool scope, got %q", quotaEvData)
	}

	// 5. UpdateSettings and Scheduler reject personal/disabled providers.
	pPers, _ := pstore.Create(AgentProvider{
		Name: "Alice Priv", Template: AgentTemplateDeepseek, BaseURL: "https://api.deepseek.com/anthropic", APIKey: "sk-p",
		OwnerScope: AgentProviderOwnerScopePersonal, OwnerUserID: "u-alice", Enabled: true,
		Models: []AgentModel{{ID: "m1", Label: "M1", ContextWindow: 128000}},
	})
	if err := pstore.UpdateSettings(AgentSceneSettings{Investigate: AgentModelRef{ProviderID: pPers.ID, ModelID: "m1"}}); err == nil {
		t.Fatal("expected UpdateSettings to reject personal provider")
	}
	schedStore, err := NewAgentScheduleStore(filepath.Join(dir, "schedules.json"), filepath.Join(dir, "runs.json"))
	if err != nil {
		t.Fatal(err)
	}
	sched := NewAgentScheduler(svc, schedStore)
	if _, err := sched.CreateSchedule(AgentSchedule{
		Name: "Bad Personal Sched", Enabled: false, Cron: "0 9 * * *", Prompt: "check",
		ProviderID: pPers.ID, ModelID: "m1",
	}); err == nil || !strings.Contains(err.Error(), "个人供应商") {
		t.Fatalf("expected CreateSchedule to reject personal provider, got %v", err)
	}

	// 6. Store load normalizes stale platform owner_user_id -> "" and AllowModelSwitch + SubagentFollowMain reverts bound submodel back to follow-main.
	rawPath := filepath.Join(dir, "legacy-platform-owner.json")
	if werr := os.WriteFile(rawPath, []byte(`{"providers":[{"id":"p-legacy","name":"Plat","template":"deepseek","base_url":"https://api.deepseek.com/anthropic","api_key":"sk-x","owner_scope":"platform","owner_user_id":"admin-1","enabled":true,"models":[{"id":"m1","label":"M1","context_window":128000}]}],"effort_v2_migrated":true}`), 0o600); werr != nil {
		t.Fatal(werr)
	}
	reloaded, rerr := NewAgentProviderStore(rawPath)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if gotLegacy, gerr := reloaded.Get("p-legacy"); gerr != nil || gotLegacy.OwnerUserID != "" {
		t.Fatalf("expected platform OwnerUserID cleared on load, got %+v (%v)", gotLegacy, gerr)
	}

	pFresh, err := pstore.Create(AgentProvider{
		Name: "Fresh Main", Template: AgentTemplateDeepseek, BaseURL: "https://api.deepseek.com/anthropic", APIKey: "sk-fresh",
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers, Enabled: true,
		Models: []AgentModel{{ID: "m1", Label: "M1", ContextWindow: 128000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var boundSubSessID string
	_, _ = prefs.Patch(ctx, "u-alice", UserAIPreferencesPatch{
		LastProviderID: accessStrPtr(pFresh.ID), LastModelID: accessStrPtr("m1"),
		SubagentEnabled: accessBoolPtr(true), SubagentProviderID: accessStrPtr(pSub.ID), SubagentModelID: accessStrPtr("sub-m1"),
	})
	if err := svc.Chat(ctx, &AgentChatRequest{
		OwnerUserID: "u-alice", ProviderID: pFresh.ID, ModelID: "m1", Message: "bind explicit sub",
		SubagentEnabled: accessBoolPtr(true), SubagentProviderID: pSub.ID, SubagentModelID: "sub-m1",
	}, func(event string, data json.RawMessage) {
		if event == "resolved" {
			var r struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(data, &r)
			boundSubSessID = r.SessionID
		}
	}); err != nil {
		t.Fatalf("bind explicit sub failed: %v", err)
	}
	if err := svc.Chat(ctx, &AgentChatRequest{
		SessionID: boundSubSessID, OwnerUserID: "u-alice", ProviderID: pFresh.ID, ModelID: "m1",
		Message: "switch sub back to follow-main", AllowModelSwitch: true,
		SubagentEnabled: accessBoolPtr(true), SubagentFollowMain: true,
	}, func(string, json.RawMessage) {}); err != nil {
		t.Fatalf("switch back to follow-main failed: %v", err)
	}
	revertedSess := svc.Sessions.Get(boundSubSessID)
	if revertedSess == nil || revertedSess.SubagentEnabled == nil || !*revertedSess.SubagentEnabled || revertedSess.SubagentProviderID != "" || revertedSess.SubagentModelID != "" {
		t.Fatalf("expected bound session reverted to follow-main (enabled=true, empty subprovider), got %+v", revertedSess)
	}
}

func accessBoolPtr(v bool) *bool    { return &v }
func accessStrPtr(v string) *string { return &v }
