package service

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestPricingCatalogAndWeightedTokens(t *testing.T) {
	catalog := BuiltinPricingCatalog()
	allTemplates := AgentProviderTemplates()
	if len(allTemplates) != 16 {
		t.Fatalf("expected 16 provider templates, got %d", len(allTemplates))
	}
	for _, tpl := range allTemplates {
		if _, ok := catalog[tpl.Template]; !ok {
			t.Fatalf("BuiltinPricingCatalog missing template %q", tpl.Template)
		}
	}

	// Recommended quota modes
	modeCases := map[string]struct {
		mode   string
		period string
	}{
		AgentTemplateBailianPayg:       {store.AgentQuotaModeCost, store.AgentQuotaPeriodMonthly},
		AgentTemplateDeepseek:          {store.AgentQuotaModeCost, store.AgentQuotaPeriodMonthly},
		AgentTemplateKimiPlatform:      {store.AgentQuotaModeCost, store.AgentQuotaPeriodMonthly},
		AgentTemplateGLMPlatform:       {store.AgentQuotaModeCost, store.AgentQuotaPeriodMonthly},
		AgentTemplateMinimaxPlatform:   {store.AgentQuotaModeCost, store.AgentQuotaPeriodMonthly},
		AgentTemplateBailianTokenPlan:  {store.AgentQuotaModeWeightedTokens, store.AgentQuotaPeriodMonthly},
		AgentTemplateBailianCodingPlan: {store.AgentQuotaModeTurns, store.AgentQuotaPeriodRolling5h},
		AgentTemplateKimiCoding:        {store.AgentQuotaModeTurns, store.AgentQuotaPeriodRolling5h},
		AgentTemplateGLMCoding:         {store.AgentQuotaModeTurns, store.AgentQuotaPeriodRolling5h},
		AgentTemplateMinimaxCoding:     {store.AgentQuotaModeTurns, store.AgentQuotaPeriodRolling5h},
		AgentTemplateOllama:            {store.AgentQuotaModeUnlimited, store.AgentQuotaPeriodTotal},
	}
	for tpl, want := range modeCases {
		gotMode, gotPeriod := RecommendedQuotaModeForTemplate(tpl)
		if gotMode != want.mode || gotPeriod != want.period {
			t.Fatalf("RecommendedQuotaModeForTemplate(%s) = (%q, %q), want (%q, %q)", tpl, gotMode, gotPeriod, want.mode, want.period)
		}
	}

	// Weighted tokens formula: in*1.0 + cache_write*1.25 + cache_read*0.1 + out*outputWeight(default 4.0)
	wt := CalculateWeightedTokens(1000, 400, 500, 200, 0)
	wantWT := 1000*1.0 + 400*1.25 + 500*0.1 + 200*4.0
	if wt != wantWT {
		t.Fatalf("CalculateWeightedTokens = %v, want %v", wt, wantWT)
	}
	if wtCustom := CalculateWeightedTokens(100, 0, 0, 100, 5.0); wtCustom != 600 {
		t.Fatalf("CalculateWeightedTokens(custom weight=5) = %v, want 600", wtCustom)
	}

	// DeepSeek peak multiplier & custom price override
	peakCST := time.Date(2026, 12, 9, 10, 0, 0, 0, shanghaiLoc)
	offPeakCST := time.Date(2026, 12, 9, 3, 0, 0, 0, shanghaiLoc)
	if !IsDeepSeekPeakHour(peakCST) || IsDeepSeekPeakHour(offPeakCST) {
		t.Fatalf("IsDeepSeekPeakHour mismatch for 10:00 vs 03:00 CST")
	}
	customDS := map[string]AgentModelPrice{
		"deepseek-v4-pro": {
			Currency: "CNY", InputPer1M: 2.0, CacheWritePer1M: 2.0, CacheReadPer1M: 0.2, OutputPer1M: 8.0,
			PeakHourMultiplier: 1.5,
		},
	}
	offCost, offCur := CalculateTokenCost(AgentTemplateDeepseek, "deepseek-v4-pro", customDS, 1_000_000, 0, 0, 0, offPeakCST)
	peakCost, peakCur := CalculateTokenCost(AgentTemplateDeepseek, "deepseek-v4-pro", customDS, 1_000_000, 0, 0, 0, peakCST)
	if offCur != "CNY" || peakCur != "CNY" || offCost != 2.0 || peakCost != 3.0 {
		t.Fatalf("DeepSeek peak multiplier mismatch: off=(%v %s) peak=(%v %s)", offCost, offCur, peakCost, peakCur)
	}
}

func TestQuotaEngineStandaloneAndMiniredis(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	provStore, err := NewAgentProviderStore(filepath.Join(dir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := provStore.Create(AgentProvider{
		Template:    AgentTemplateBailianCodingPlan,
		APIKey:      "sk-alice-secret-1234",
		OwnerUserID: "u-alice",
		OwnerScope:  AgentProviderOwnerScopePersonal,
		ShareMode:   AgentProviderShareModeSpecificUsers,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Standalone mutex fallback (turns + rolling_5h)
	quotaFile := filepath.Join(dir, "quota.json")
	qSvc := NewAgentQuotaService(provStore, nil, nil, quotaFile)
	provStore.SetQuotaService(qSvc)

	if _, err := qSvc.UpsertQuotaPool(ctx, store.AgentProviderQuotaPoolRecord{
		ProviderID: p.ID, QuotaMode: store.AgentQuotaModeTurns, Period: store.AgentQuotaPeriodRolling5h, QuotaLimit: 3, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := qSvc.UpsertProviderShare(ctx, store.AgentProviderShareRecord{
		ProviderID: p.ID, TargetUserID: "u-bob", QuotaMode: store.AgentQuotaModeTurns, Period: store.AgentQuotaPeriodRolling5h, QuotaLimit: 2, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Bob reserves 2 concurrent turns -> 3rd must fail with ErrQuotaExceeded
	r1, err := qSvc.PreCheckAndReserve(ctx, ReserveQuotaRequest{ProviderID: p.ID, UserID: "u-bob", TurnID: "t-1"})
	if err != nil || !r1.Allowed {
		t.Fatalf("1st reserve failed: (%+v, %v)", r1, err)
	}
	r2, err := qSvc.PreCheckAndReserve(ctx, ReserveQuotaRequest{ProviderID: p.ID, UserID: "u-bob", TurnID: "t-2"})
	if err != nil || !r2.Allowed {
		t.Fatalf("2nd reserve failed: (%+v, %v)", r2, err)
	}
	if _, err := qSvc.PreCheckAndReserve(ctx, ReserveQuotaRequest{ProviderID: p.ID, UserID: "u-bob", TurnID: "t-3"}); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded on 3rd concurrent turn, got %v", err)
	}

	// Release t-2 -> Bob can reserve t-3 again; duplicate ReleaseReservation is idempotent
	if err := qSvc.ReleaseReservation(ctx, p.ID, "u-bob", "t-2"); err != nil {
		t.Fatal(err)
	}
	if err := qSvc.ReleaseReservation(ctx, p.ID, "u-bob", "t-2"); err != nil {
		t.Fatal(err)
	}

	// RecordStepUsage for t-1 (2 steps, 1 turn): idempotent on duplicate StepID, reconciles t-1 reservation
	res1, err := qSvc.RecordStepUsage(ctx, StepUsageInput{
		StepID: "t-1:1", ProviderID: p.ID, CallerUserID: "u-bob", SessionID: "s-1", TurnID: "t-1",
		RoleKind: "main", ModelID: "qwen3.7-plus", InputTokens: 500, OutputTokens: 100,
	})
	if err != nil || !res1.Inserted {
		t.Fatalf("RecordStepUsage 1st = (%+v, %v)", res1, err)
	}
	resDup, err := qSvc.RecordStepUsage(ctx, StepUsageInput{
		StepID: "t-1:1", ProviderID: p.ID, CallerUserID: "u-bob", SessionID: "s-1", TurnID: "t-1",
		RoleKind: "main", ModelID: "qwen3.7-plus", InputTokens: 500, OutputTokens: 100,
	})
	if err != nil || resDup.Inserted {
		t.Fatalf("RecordStepUsage duplicate should be ignored: (%+v, %v)", resDup, err)
	}
	res2, err := qSvc.RecordStepUsage(ctx, StepUsageInput{
		StepID: "t-1:2", ProviderID: p.ID, CallerUserID: "u-bob", SessionID: "s-1", TurnID: "t-1",
		RoleKind: "subagent", ModelID: "qwen3.7-plus", InputTokens: 300, OutputTokens: 50,
	})
	if err != nil || !res2.Inserted {
		t.Fatalf("RecordStepUsage 2nd step = (%+v, %v)", res2, err)
	}

	// Bob has used 1 turn (t-1) out of 2, 0 reserved -> remaining 1
	st, err := qSvc.GetUserQuotaStatus(ctx, p.ID, "u-bob")
	if err != nil || !st.Allowed || st.Used != 1 || st.Remaining != 1 {
		t.Fatalf("GetUserQuotaStatus = (%+v, %v)", st, err)
	}

	// Owner analytics per-user breakdown
	analytics, err := qSvc.GetOwnerShareAnalytics(ctx, p.ID, nil)
	if err != nil || len(analytics.Users) != 1 || analytics.Users[0].UserID != "u-bob" || analytics.Users[0].TurnCount != 1 || analytics.Users[0].StepCount != 2 {
		t.Fatalf("GetOwnerShareAnalytics = (%+v, %v)", analytics, err)
	}

	// 2. Miniredis atomic Lua reservation, concurrency, reconciliation & release
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	pCost, err := provStore.Create(AgentProvider{
		Template:    AgentTemplateDeepseek,
		APIKey:      "sk-ds-alice-9999",
		OwnerUserID: "u-alice",
		OwnerScope:  AgentProviderOwnerScopePersonal,
		ShareMode:   AgentProviderShareModeAllUsers,
	})
	if err != nil {
		t.Fatal(err)
	}
	qRedis := NewAgentQuotaService(provStore, nil, rs, "")
	if _, err := qRedis.UpsertQuotaPool(ctx, store.AgentProviderQuotaPoolRecord{
		ProviderID: pCost.ID, QuotaMode: store.AgentQuotaModeWeightedTokens, Period: store.AgentQuotaPeriodMonthly, QuotaLimit: 5000, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := qRedis.UpsertProviderShare(ctx, store.AgentProviderShareRecord{
		ProviderID: pCost.ID, TargetUserID: "*", QuotaMode: store.AgentQuotaModeWeightedTokens, Period: store.AgentQuotaPeriodMonthly, QuotaLimit: 2500, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Concurrent pre-check: 4 goroutines try to reserve 1000 each against limit 2500 -> only 2 succeed!
	var wg sync.WaitGroup
	var okMu sync.Mutex
	okCount := 0
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, rerr := qRedis.PreCheckAndReserve(ctx, ReserveQuotaRequest{
				ProviderID:       pCost.ID,
				UserID:           "u-carol",
				TurnID:           "redis-turn-" + string(rune('a'+idx)),
				EstimatedReserve: 1000,
			})
			if rerr == nil && res != nil && res.Allowed {
				okMu.Lock()
				okCount++
				okMu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if okCount != 2 {
		t.Fatalf("expected exactly 2 concurrent reservations to succeed under limit 2500, got %d", okCount)
	}

	// Verify Redis keys exist and release cleans them
	if err := qRedis.ReleaseReservation(ctx, pCost.ID, "u-carol", "redis-turn-a"); err != nil {
		t.Fatal(err)
	}
	if err := qRedis.ReleaseReservation(ctx, pCost.ID, "u-carol", "redis-turn-b"); err != nil {
		t.Fatal(err)
	}
	if err := qRedis.ReleaseReservation(ctx, pCost.ID, "u-carol", "redis-turn-c"); err != nil {
		t.Fatal(err)
	}
	if err := qRedis.ReleaseReservation(ctx, pCost.ID, "u-carol", "redis-turn-d"); err != nil {
		t.Fatal(err)
	}
	stCarol, err := qRedis.GetUserQuotaStatus(ctx, pCost.ID, "u-carol")
	if err != nil || stCarol.Reserved != 0 || stCarol.Remaining != 2500 {
		t.Fatalf("after releasing all reservations: status = (%+v, %v)", stCarol, err)
	}
}

func TestProviderOwnershipSharingAndRouterForUser(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	provStore, err := NewAgentProviderStore(filepath.Join(dir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	qSvc := NewAgentQuotaService(provStore, nil, nil, "")
	provStore.SetQuotaService(qSvc)

	// 1. Alice's private provider (not shared)
	pPriv, err := provStore.Create(AgentProvider{
		Name:        "Alice Private",
		Template:    AgentTemplateDeepseek,
		BaseURL:     "https://private.internal.example/anthropic",
		APIKey:      "sk-alice-private-key",
		OwnerUserID: "u-alice",
		OwnerScope:  AgentProviderOwnerScopePersonal,
		ShareMode:   AgentProviderShareModePrivate,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 2. Alice's shared provider (specific_users: bob, only deepseek-v4-flash)
	pShared, err := provStore.Create(AgentProvider{
		Name:         "Alice Shared",
		Template:     AgentTemplateDeepseek,
		BaseURL:      "https://secret-proxy.internal/anthropic",
		APIKey:       "sk-alice-shared-secret-999",
		OwnerUserID:  "u-alice",
		OwnerScope:   AgentProviderOwnerScopePersonal,
		ShareMode:    AgentProviderShareModeSpecificUsers,
		SharedModels: []string{"deepseek-v4-flash"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := qSvc.UpsertProviderShare(ctx, store.AgentProviderShareRecord{
		ProviderID: pShared.ID, TargetUserID: "u-bob", QuotaMode: store.AgentQuotaModeTurns, QuotaLimit: 5, Period: store.AgentQuotaPeriodDaily, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	// 3. Platform provider
	pPlat, err := provStore.Create(AgentProvider{
		Name:       "Platform GLM",
		Template:   AgentTemplateGLMPlatform,
		BaseURL:    "https://open.bigmodel.cn/api/anthropic",
		APIKey:     "sk-platform-secret-777",
		OwnerScope: AgentProviderOwnerScopePlatform,
		ShareMode:  AgentProviderShareModeAllUsers,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Visibility for Bob (includePlatform=true): sees pShared (shared) and pPlat (platform), NOT pPriv
	bobList := provStore.ListVisibleForUser("u-bob", true)
	if len(bobList) != 2 {
		t.Fatalf("ListVisibleForUser(bob) = %d items, want 2: %+v", len(bobList), bobList)
	}
	for _, vp := range bobList {
		// Non-owner MUST have APIKey completely empty AND BaseURL redacted
		if vp.APIKey != "" {
			t.Fatalf("non-owner provider %s leaked api_key %q", vp.ID, vp.APIKey)
		}
		if vp.BaseURL != "" {
			t.Fatalf("non-owner provider %s leaked base_url %q", vp.ID, vp.BaseURL)
		}
		if vp.ID == pShared.ID {
			if vp.Ownership != "shared" || len(vp.Models) != 1 || vp.Models[0].ID != "deepseek-v4-flash" {
				t.Fatalf("shared provider projection mismatch: %+v", vp)
			}
			if vp.MyQuotaStatus == nil || vp.MyQuotaStatus.Limit != 5 {
				t.Fatalf("expected MyQuotaStatus on shared provider, got %+v", vp.MyQuotaStatus)
			}
		}
		if vp.ID == pPlat.ID && vp.Ownership != "platform" {
			t.Fatalf("platform provider ownership = %q, want platform", vp.Ownership)
		}
	}

	// Visibility for Alice (includePlatform=false): sees her 2 personal providers with masked key and real BaseURL
	alicePersonal := provStore.ListVisibleForUser("u-alice", false)
	if len(alicePersonal) != 2 {
		t.Fatalf("ListVisibleForUser(alice, false) = %d items, want 2", len(alicePersonal))
	}
	for _, vp := range alicePersonal {
		if vp.Ownership != "mine" || !strings.Contains(vp.APIKey, "****") || vp.BaseURL == "" {
			t.Fatalf("owner provider should have mine + masked key + base_url: %+v", vp)
		}
	}

	// Router: ResolveChat no longer falls back to ChatDefault
	_ = provStore.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: pPlat.ID, ModelID: "glm-5.3", Effort: AgentEffortHigh},
		Investigate: AgentModelRef{ProviderID: pPlat.ID, ModelID: "glm-5.3", Effort: AgentEffortLow},
	})
	if _, err := provStore.ResolveChat(AgentModelRef{}); err == nil {
		t.Fatal("ResolveChat(empty) must fail instead of falling back to ChatDefault")
	}
	if _, err := provStore.ResolveChat(AgentModelRef{ProviderID: pPlat.ID}); err == nil {
		t.Fatal("ResolveChat without model_id must fail")
	}
	if inv, err := provStore.ResolveInvestigate(); err != nil || len(inv) != 1 || inv[0].ProviderID != pPlat.ID {
		t.Fatalf("ResolveInvestigate should remain intact: (%+v, %v)", inv, err)
	}

	// ResolveChatForUser: Bob cannot access Alice's private provider or unshared model
	if _, _, _, err := provStore.ResolveChatForUser("u-bob", AgentModelRef{ProviderID: pPriv.ID, ModelID: "deepseek-v4-pro"}, AgentModelRef{}); err == nil {
		t.Fatal("Bob must not resolve Alice's private provider")
	}
	if _, _, _, err := provStore.ResolveChatForUser("u-bob", AgentModelRef{ProviderID: pShared.ID, ModelID: "deepseek-v4-pro"}, AgentModelRef{}); err == nil {
		t.Fatal("Bob must not resolve unshared model deepseek-v4-pro")
	}
	// Bob resolves shared model + unavailable subagent -> subagent falls back to main with reason
	mainC, subC, reason, err := provStore.ResolveChatForUser(
		"u-bob",
		AgentModelRef{ProviderID: pShared.ID, ModelID: "deepseek-v4-flash", Effort: AgentEffortHigh},
		AgentModelRef{ProviderID: pPriv.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortLow},
	)
	if err != nil {
		t.Fatalf("ResolveChatForUser failed: %v", err)
	}
	if mainC.Model != "deepseek-v4-flash" || subC.Model != "deepseek-v4-flash" || reason == "" {
		t.Fatalf("expected subagent fallback to main with reason: main=%+v sub=%+v reason=%q", mainC, subC, reason)
	}
}

func TestSessionStrictIsolationAndFork(t *testing.T) {
	dir := t.TempDir()
	sessStore, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}

	aliceSess := sessStore.CreateWithOwner("u-alice", "排查 Pod CrashLoop", "", "p-1", "DS", "deepseek-v4-pro", AgentEffortHigh)
	legacySess := sessStore.Create("旧版无归属会话", "", "p-1", "DS", "deepseek-v4-pro", AgentEffortHigh)
	invSess := sessStore.CreateWithMeta("system:investigate", "告警分诊：HighErr", AgentSessionKindInvestigate, "TST-1", "prod", "alert-1", "p-1", "DS", "deepseek-v4-pro", AgentEffortHigh)
	schedSess := sessStore.CreateWithMeta("system:schedule", "定时巡检：Daily", AgentSessionKindSchedule, "", "", "", "p-1", "DS", "deepseek-v4-pro", AgentEffortHigh)

	super := makeServiceTestPrincipal("u-super", "super", true, nil)
	breakglass := &store.Principal{User: store.UserSummary{ID: "u-bg"}, Breakglass: true}
	alice := makeServiceTestPrincipal("u-alice", "alice", false, nil)
	superOwnSess := sessStore.CreateWithOwner("u-super", "超管自己的会话", "", "p-1", "DS", "deepseek-v4-pro", AgentEffortHigh)

	// Even super_admin & breakglass MUST NOT read/chat/mutate Alice's or legacy personal sessions
	for _, admin := range []*store.Principal{super, breakglass} {
		if CanPrincipalReadSession(aliceSess, admin) || CanPrincipalChatOnSession(aliceSess, admin) || CanPrincipalMutateSession(aliceSess, admin) {
			t.Fatalf("admin %+v must NOT access another user's personal session", admin.User.ID)
		}
		if CanPrincipalReadSession(legacySess, admin) {
			t.Fatalf("admin %+v must NOT access empty-owner legacy personal session", admin.User.ID)
		}
		// Keep super_admin / breakglass access for system:investigate & system:schedule
		if !CanPrincipalReadSession(invSess, admin) || !CanPrincipalChatOnSession(invSess, admin) {
			t.Fatalf("admin %+v should keep access to investigate session", admin.User.ID)
		}
		if !CanPrincipalReadSession(schedSess, admin) || !CanPrincipalChatOnSession(schedSess, admin) {
			t.Fatalf("admin %+v should keep access to schedule session", admin.User.ID)
		}
	}
	if !CanPrincipalReadSession(aliceSess, alice) || !CanPrincipalReadSession(superOwnSess, super) {
		t.Fatal("users (including super_admin) must access their own personal sessions")
	}

	// ForkSystemSessionForUser
	forked, err := sessStore.ForkSystemSessionForUser(invSess, "u-alice")
	if err != nil {
		t.Fatalf("ForkSystemSessionForUser failed: %v", err)
	}
	if forked.OwnerUserID != "u-alice" || forked.Kind != "" || forked.ForkedFromSessionID != invSess.ID || forked.WorkspaceID == "" || forked.WorkspaceID == invSess.WorkspaceID {
		t.Fatalf("unexpected forked session: %+v", forked)
	}
	if !CanPrincipalReadSession(forked, alice) || CanPrincipalReadSession(forked, super) {
		t.Fatal("forked session must be private to u-alice only")
	}
	if _, err := sessStore.ForkSystemSessionForUser(aliceSess, "u-bob"); err == nil {
		t.Fatal("ForkSystemSessionForUser must reject forking personal session")
	}
}

func TestThreeLayerMemoryV2AndUserPrefs(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := &config.AgentConfig{Enabled: true, SessionsFile: filepath.Join(dir, "sessions.json")}
	config.ApplyAgentDefaults(cfg)
	agentSvc := &AgentService{cfg: cfg}

	memFile := filepath.Join(dir, "memory_v2.json")
	memSvc := NewAgentMemoryV2Service(agentSvc, nil, memFile)

	// Layer 1: Platform policy
	if err := memSvc.WritePlatformPolicy("# 平台规则\n禁止删除 kube-system 资源\n"); err != nil {
		t.Fatal(err)
	}

	// Layer 2: Troubleshooting experiences with SanitizeAuditText redaction
	proposed, err := memSvc.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title:         "MySQL 连接泄露排查",
		Applicability: "数据库连接耗尽", VerificationSteps: "核对连接池可用数",
		Category:     "database",
		Symptoms:     "连接池耗尽，DSN=postgres://kubea:SuperSecret99@pg:5432/db",
		RootCause:    "未使用 Authorization: Bearer tok_secret_abc123",
		Resolution:   "使用 --password=MyCmdPass123 重启并限流",
		ClusterScope: "PROD-1",
		Tags:         []string{"mysql", "pool"},
		AuthorUserID: "u-alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if proposed.Status != store.ExperienceStatusDraft {
		t.Fatalf("expected proposed status=draft, got %q", proposed.Status)
	}
	for _, secret := range []string{"SuperSecret99", "tok_secret_abc123", "MyCmdPass123"} {
		if strings.Contains(proposed.Symptoms+proposed.RootCause+proposed.Resolution, secret) {
			t.Fatalf("experience failed to redact secret %q: %+v", secret, proposed)
		}
	}
	published, err := memSvc.PublishExperience(ctx, *proposed)
	if err != nil {
		t.Fatal(err)
	}
	_ = memSvc.IncrementExperienceHit(ctx, proposed.ID)
	hits, err := memSvc.SearchExperiences(ctx, store.ExperienceStatusPublished, "", "连接泄露", 10)
	if err != nil || len(hits) != 1 || hits[0].HitCount != 1 {
		t.Fatalf("SearchExperiences = (%+v, %v)", hits, err)
	}

	// Layer 3: Personal memories strictly scoped by user_id
	pmAlice, err := memSvc.WritePersonalMemory(ctx, "u-alice", store.AgentPersonalMemoryRecord{
		Kind: store.PersonalMemoryKindInstruction, Title: "回答风格", Content: "优先给出 kubectl 命令", Tags: []string{"pref"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := memSvc.GetPersonalMemory(ctx, "u-bob", pmAlice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Bob must not read Alice's personal memory: %v", err)
	}
	if _, err := memSvc.WritePersonalMemory(ctx, "u-bob", store.AgentPersonalMemoryRecord{
		ID: pmAlice.ID, Kind: store.PersonalMemoryKindNote, Content: "overwrite",
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Bob must not overwrite Alice's personal memory: %v", err)
	}
	if err := memSvc.DeletePersonalMemory(ctx, "u-bob", pmAlice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Bob must not delete Alice's personal memory: %v", err)
	}

	// Reload from disk & BuildThreeLayerContextForUser
	memSvcReload := NewAgentMemoryV2Service(agentSvc, nil, memFile)
	ctxLayers, err := memSvcReload.BuildThreeLayerContextForUser(ctx, "u-alice", "PROD-1", "连接泄露")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ctxLayers.PlatformPolicy, "禁止删除") || len(ctxLayers.PersonalInstructions) != 1 || len(ctxLayers.Experiences) != 1 {
		t.Fatalf("BuildThreeLayerContextForUser mismatch: %+v", ctxLayers)
	}

	deprecated, err := memSvcReload.DeprecateExperience(ctx, *published)
	if err != nil {
		t.Fatal(err)
	}
	if err := memSvcReload.DeleteExperience(ctx, *deprecated); err != nil {
		t.Fatal(err)
	}

	// User AI Preferences CRUD
	prefsFile := filepath.Join(dir, "prefs.json")
	prefsSvc := NewAgentPrefsService(nil, prefsFile)
	defPref, err := prefsSvc.Get(ctx, "u-alice")
	if err != nil || !defPref.SubagentEnabled {
		t.Fatalf("default prefs should have SubagentEnabled=true: (%+v, %v)", defPref, err)
	}
	if _, err := prefsSvc.Update(ctx, "u-alice", store.UserAIPreferencesRecord{
		LastProviderID: "p-1", LastModelID: "deepseek-v4-pro", LastEffort: AgentEffortHigh,
		SubagentEnabled: true, SubagentProviderID: "p-2", SubagentModelID: "qwen3.8-flash", SubagentEffort: AgentEffortLow,
	}); err != nil {
		t.Fatal(err)
	}
	if err := prefsSvc.UpdateLastModel(ctx, "u-alice", "p-1", "deepseek-v4-flash", AgentEffortMedium); err != nil {
		t.Fatal(err)
	}
	prefsReload := NewAgentPrefsService(nil, prefsFile)
	gotPref, err := prefsReload.Get(ctx, "u-alice")
	if err != nil || gotPref.LastModelID != "deepseek-v4-flash" || gotPref.SubagentModelID != "qwen3.8-flash" || !gotPref.SubagentEnabled {
		t.Fatalf("reloaded prefs mismatch: (%+v, %v)", gotPref, err)
	}
}
