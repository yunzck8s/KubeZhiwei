package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestRedisKeysZhiweiQuotaAndConcurrency(t *testing.T) {
	cases := map[string]string{
		RedisKeyAgentQuotaPoolReserve("p-1"):        "kubea:agent:quota:pool_reserve:{p-1}",
		RedisKeyAgentQuotaReserve("p-1", "u-1"):     "kubea:agent:quota:reserve:{p-1}:u-1",
		RedisKeyAgentQuotaTurnReserve("p-1", "t-1"): "kubea:agent:quota:turn:{p-1}:t-1",
		RedisKeyAgentUserConcurrency("u-1"):         "kubea:agent:{agent_conc}:user:u-1",
		RedisKeyAgentPoolConcurrency("interactive"): "kubea:agent:{agent_conc}:pool:interactive",
		RedisChannelAgentUserEvents("u-1"):          "kubea:pubsub:agent_user:u-1",
		RedisKeyAgentQuotaReserve("p{1}", "u{2}"):   "kubea:agent:quota:reserve:{p_1_}:u_2_",
		RedisKeyAgentQuotaPoolReserve("p{1}"):       "kubea:agent:quota:pool_reserve:{p_1_}",
		RedisKeyAgentUserConcurrency("u{1}"):        "kubea:agent:{agent_conc}:user:u_1_",
		RedisKeyAgentPoolConcurrency("bg{1}"):       "kubea:agent:{agent_conc}:pool:bg_1_",
	}
	for got, want := range cases {
		if got != want {
			t.Fatalf("redis key mismatch: got %q, want %q", got, want)
		}
	}
	if !RedisKeyHasSameHashTag(RedisKeyAgentPoolConcurrency("interactive"), RedisKeyAgentUserConcurrency("u-1")) {
		t.Fatalf("concurrency pool/user keys must share identical hash tag to prevent Valkey Cluster CROSSSLOT")
	}
	if !RedisKeyHasSameHashTag(RedisKeyAgentPoolConcurrency("bg{1}"), RedisKeyAgentUserConcurrency("u{1}")) {
		t.Fatalf("sanitized concurrency pool/user keys must preserve identical {agent_conc} hash tag")
	}
	// PoolReserve, QuotaReserve, and TurnReserve must share {providerID} hash tag for Redis Cluster Lua scripts
	poolKey := RedisKeyAgentQuotaPoolReserve("prov-99")
	userKey := RedisKeyAgentQuotaReserve("prov-99", "u-alice")
	turnKey := RedisKeyAgentQuotaTurnReserve("prov-99", "turn-7")
	for _, k := range []string{poolKey, userKey, turnKey} {
		if !strings.Contains(k, "{prov-99}") {
			t.Fatalf("key %q missing shared {prov-99} hash tag", k)
		}
	}
}

func TestAgentQuotaMemoryPrefsReposSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, _ := NewSecretCipher("zhiwei-repos-test-key")
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	// 1. AgentRepo UpsertProvider & UpdateSessionSubagent
	agentRepo := NewPostgresAgentRepo(pg, cipher)
	mock.ExpectExec("INSERT INTO agent_providers").
		WithArgs(
			"p-1", "MyDS", "deepseek", "deepseek", "https://api.deepseek.com/anthropic", "anthropic-messages", "api_key",
			encV2Matcher{}, "[]", true, "u-alice", "personal", "specific_users", `["deepseek-v4-pro"]`, `{"deepseek-v4-pro":{"input_per_1m":2}}`,
			sqlmock.AnyArg(), sqlmock.AnyArg(),
		).
		WillReturnResult(sqlmock.NewResult(1, 1))
	err = agentRepo.UpsertProvider(ctx, &AgentProviderRecord{
		ID:           "p-1",
		Name:         "MyDS",
		Template:     "deepseek",
		Logo:         "deepseek",
		BaseURL:      "https://api.deepseek.com/anthropic",
		AuthStyle:    "api_key",
		APIKey:       "sk-secret-123",
		Models:       []AgentModelSpec{},
		Enabled:      true,
		OwnerUserID:  "u-alice",
		OwnerScope:   "personal",
		ShareMode:    "specific_users",
		SharedModels: []string{"deepseek-v4-pro"},
		ModelPricing: json.RawMessage(`{"deepseek-v4-pro":{"input_per_1m":2}}`),
	})
	if err != nil {
		t.Fatalf("UpsertProvider failed: %v", err)
	}

	mock.ExpectExec("UPDATE agent_sessions").
		WithArgs("p-sub", "SubProv", "qwen3.8-flash", "low", "u-alice", "u-alice", "DeepSeek V4 Pro", "DeepSeek V4 Pro", "s-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := agentRepo.UpdateSessionSubagent(ctx, "s-1", "p-sub", "SubProv", "qwen3.8-flash", "low", "u-alice", "DeepSeek V4 Pro"); err != nil {
		t.Fatalf("UpdateSessionSubagent failed: %v", err)
	}
	mock.ExpectExec("UPDATE agent_sessions .* provider_id=.*subagent_provider_id=").
		WithArgs("sdk-1", "p-1", "Main", "main-model", "high", int64(7), int64(8), 0.5, sqlmock.AnyArg(),
			"p-sub", "SubProv", "sub-model", "low", false, "u-alice", "Main Model", sqlmock.AnyArg(), "s-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	enabledTrue := true
	if err := agentRepo.CommitSessionBinding(ctx, "s-1", "sdk-1", "p-1", "Main", "main-model", "high", 7, 8, 0.5,
		&AgentSessionSubagentBinding{Enabled: &enabledTrue, ProviderID: "p-sub", ProviderName: "SubProv", ModelID: "sub-model",
			Effort: "low", MainProviderOwnerID: "u-alice", MainModelLabel: "Main Model"}); err != nil {
		t.Fatalf("CommitSessionBinding failed: %v", err)
	}

	// 2. AgentQuotaRepo Pool, Share, Idempotent Ledger, SumUsage, AggregateUsageByCaller
	quotaRepo := NewPostgresAgentQuotaRepo(pg)
	mock.ExpectExec("INSERT INTO agent_provider_quota_pools").
		WithArgs("p-1", AgentQuotaModeCost, AgentQuotaCurrencyCNY, 100.0, AgentQuotaPeriodMonthly, 4.0, true, sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := quotaRepo.UpsertQuotaPool(ctx, &AgentProviderQuotaPoolRecord{
		ProviderID: "p-1", QuotaMode: AgentQuotaModeCost, Currency: "cny", QuotaLimit: 100.0, Period: AgentQuotaPeriodMonthly, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertQuotaPool failed: %v", err)
	}

	mock.ExpectExec("INSERT INTO agent_provider_shares").
		WithArgs("sh-1", "p-1", "u-bob", AgentQuotaModeWeightedTokens, AgentQuotaCurrencyCNY, 500000.0, AgentQuotaPeriodDaily, 4.0, true, sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := quotaRepo.UpsertProviderShare(ctx, &AgentProviderShareRecord{
		ID: "sh-1", ProviderID: "p-1", TargetUserID: "u-bob", QuotaMode: AgentQuotaModeWeightedTokens, QuotaLimit: 500000.0, Period: AgentQuotaPeriodDaily, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertProviderShare failed: %v", err)
	}

	// Idempotent insert: 1st inserts (true), 2nd conflicts (false)
	mock.ExpectExec("INSERT INTO agent_usage_ledger").
		WillReturnResult(sqlmock.NewResult(1, 1))
	inserted, err := quotaRepo.InsertUsageLedgerIdempotent(ctx, &AgentUsageLedgerRecord{
		ID: "turn-1:1", ProviderID: "p-1", ProviderOwnerID: "u-alice", CallerUserID: "u-bob",
		SessionID: "s-1", TurnID: "turn-1", RoleKind: "main", ModelID: "deepseek-v4-pro",
		InputTokens: 1000, CacheReadTokens: 200, CacheWriteTokens: 100, OutputTokens: 300,
		WeightedTokens: 2345.0, CostAmount: 0.015, CostCurrency: "CNY", StepCount: 1, CreatedAt: now,
	})
	if err != nil || !inserted {
		t.Fatalf("1st InsertUsageLedgerIdempotent = (%v, %v), want (true, nil)", inserted, err)
	}
	mock.ExpectExec("INSERT INTO agent_usage_ledger").
		WillReturnResult(sqlmock.NewResult(0, 0))
	insertedDup, err := quotaRepo.InsertUsageLedgerIdempotent(ctx, &AgentUsageLedgerRecord{
		ID: "turn-1:1", ProviderID: "p-1", CallerUserID: "u-bob", TurnID: "turn-1",
	})
	if err != nil || insertedDup {
		t.Fatalf("2nd InsertUsageLedgerIdempotent = (%v, %v), want (false, nil)", insertedDup, err)
	}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT")).
		WithArgs("p-1", "u-bob").
		WillReturnRows(sqlmock.NewRows([]string{"in", "cr", "cw", "out", "wt", "cost", "cost_usd", "cost_cny", "steps", "turns"}).
			AddRow(int64(1000), int64(200), int64(100), int64(300), 2345.0, 0.015, 0.0, 0.015, int64(3), int64(1)))
	agg, err := quotaRepo.SumUsage(ctx, "p-1", "u-bob", nil)
	if err != nil || agg.TurnCount != 1 || agg.StepCount != 3 || agg.WeightedTokens != 2345.0 {
		t.Fatalf("SumUsage = (%+v, %v)", agg, err)
	}

	// 3. AgentMemoryRepo: personal memory ownership guard & experience lifecycle
	memRepo := NewPostgresAgentMemoryRepo(pg)
	mock.ExpectBegin()
	mock.ExpectExec("SELECT pg_advisory_xact_lock").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("INSERT INTO agent_personal_memories").
		WillReturnRows(sqlmock.NewRows([]string{"created_at", "updated_at"}))
	mock.ExpectRollback()
	if err := memRepo.UpsertPersonalMemory(ctx, &AgentPersonalMemoryRecord{
		ID: "pm-owned-by-alice", UserID: "u-bob", Kind: PersonalMemoryKindNote, Content: "hijack",
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when updating another user's memory ID, got %v", err)
	}

	mock.ExpectQuery("INSERT INTO agent_troubleshooting_experiences").
		WillReturnRows(sqlmock.NewRows([]string{"revision"}).AddRow(int64(1)))
	draft := AgentTroubleshootingExperienceRecord{
		ID: "exp-1", Title: "OOM Exit 137", Category: "k8s", Symptoms: "CrashLoop", RootCause: "Heap", Resolution: "Increase limits",
		Tags: []string{"oom"}, Status: ExperienceStatusDraft, AuthorUserID: "u-alice",
	}
	if err := memRepo.CreateExperience(ctx, &draft); err != nil || draft.Revision != 1 {
		t.Fatalf("CreateExperience = (%+v, %v)", draft, err)
	}
	mock.ExpectQuery(regexp.QuoteMeta(`UPDATE agent_troubleshooting_experiences
			 SET status = $1,
			     verified_at = NOW(),
			     quarantined_at = NULL,
			     quarantine_reason = '',
			     expires_at = NOW() + INTERVAL '90 days',
			     updated_at = $2
			 WHERE id = $3 AND revision = $4 AND status = $5 AND author_user_id = $6
			   AND (status <> 'published' OR expires_at <= NOW())
			 RETURNING `+experienceColumns)).
		WithArgs(ExperienceStatusPublished, sqlmock.AnyArg(), draft.ID, draft.Revision, draft.Status, draft.AuthorUserID).
		WillReturnError(sql.ErrNoRows)
	if _, err := memRepo.UpdateExperienceStatus(ctx, draft, ExperienceStatusPublished); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale experience status update must conflict, got %v", err)
	}

	// 4. AgentPrefsRepo
	prefsRepo := NewPostgresAgentPrefsRepo(pg)
	mock.ExpectExec("INSERT INTO user_ai_preferences").
		WithArgs("u-alice", "p-1", "deepseek-v4-pro", "high", true, "p-1", "deepseek-v4-flash", "low", sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := prefsRepo.UpsertPreferences(ctx, &UserAIPreferencesRecord{
		UserID: "u-alice", LastProviderID: "p-1", LastModelID: "deepseek-v4-pro", LastEffort: "high",
		SubagentEnabled: true, SubagentProviderID: "p-1", SubagentModelID: "deepseek-v4-flash", SubagentEffort: "low",
	}); err != nil {
		t.Fatalf("UpsertPreferences failed: %v", err)
	}
	mock.ExpectQuery("SELECT user_id, last_provider_id").
		WithArgs("u-alice").
		WillReturnRows(sqlmock.NewRows([]string{
			"user_id", "last_provider_id", "last_model_id", "last_effort",
			"subagent_enabled", "subagent_provider_id", "subagent_model_id", "subagent_effort", "updated_at",
		}).AddRow("u-alice", "p-1", "deepseek-v4-pro", "high", true, "p-1", "deepseek-v4-flash", "low", now))
	pref, err := prefsRepo.GetPreferences(ctx, "u-alice")
	if err != nil || pref.LastModelID != "deepseek-v4-pro" || !pref.SubagentEnabled || pref.SubagentModelID != "deepseek-v4-flash" {
		t.Fatalf("GetPreferences = (%+v, %v)", pref, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}
