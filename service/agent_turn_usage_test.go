package service

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func almostEqual(a, b, eps float64) bool {
	return math.Abs(a-b) <= eps
}

func TestTurnUsageAccumulator_IdempotencyCurrencyAndStates(t *testing.T) {
	acc := NewTurnUsageAccumulator()

	// Main step priced in USD
	acc.RecordStepResult(TurnStepRecord{
		StepKey:      "s1",
		RoleKind:     "main",
		InputTokens:  1000,
		OutputTokens: 200,
		CostAmount:   0.5,
		CostCurrency: "USD",
		Inserted:     true,
		Priced:       true,
	})
	// Duplicate ledger result (Inserted=false) must NOT be double-counted
	acc.RecordStepResult(TurnStepRecord{
		StepKey:      "s1-retry",
		RoleKind:     "main",
		InputTokens:  1000,
		OutputTokens: 200,
		CostAmount:   0.5,
		CostCurrency: "USD",
		Inserted:     false,
		Priced:       true,
	})
	// Duplicate StepKey even with Inserted=true must NOT be double-counted
	acc.RecordStepResult(TurnStepRecord{
		StepKey:      "s1",
		RoleKind:     "main",
		InputTokens:  999,
		CostAmount:   9.9,
		CostCurrency: "USD",
		Inserted:     true,
		Priced:       true,
	})
	// Subagent fallback step priced at actual main creds in CNY (7.2 CNY == 1.0 USD)
	acc.RecordStepResult(TurnStepRecord{
		StepKey:          "s2",
		RoleKind:         "subagent",
		SubagentFallback: true,
		InputTokens:      500,
		CacheReadTokens:  100,
		CacheWriteTokens: 50,
		OutputTokens:     100,
		CostAmount:       7.2,
		CostCurrency:     "CNY",
		Inserted:         true,
		Priced:           true,
	})
	// Genuinely free priced step
	acc.RecordStepResult(TurnStepRecord{
		StepKey:      "s3-free",
		RoleKind:     "main",
		InputTokens:  100,
		CostAmount:   0,
		CostCurrency: "CNY",
		Inserted:     true,
		Priced:       true,
	})

	snap := acc.CloseAndWait(5 * time.Second)
	if snap.TotalSteps != 3 || snap.DuplicateSteps != 2 || snap.PricedSteps != 2 || snap.FreeSteps != 1 {
		t.Fatalf("unexpected step counts: %+v", snap)
	}
	if !almostEqual(snap.TotalCostUSD, 1.5, 1e-9) {
		t.Fatalf("TotalCostUSD = %v, want 1.5 (0.5 USD + 7.2/7.2 USD)", snap.TotalCostUSD)
	}
	if !almostEqual(snap.MainCostUSD, 0.5, 1e-9) || !almostEqual(snap.SubagentCostUSD, 1.0, 1e-9) {
		t.Fatalf("role attribution wrong: main=%v sub=%v", snap.MainCostUSD, snap.SubagentCostUSD)
	}
	if snap.TotalInputTokens() != 1750 || snap.OutputTokens != 300 {
		t.Fatalf("tokens wrong: in=%d out=%d", snap.TotalInputTokens(), snap.OutputTokens)
	}
	if snap.CostStatus != TurnCostStatusPriced {
		t.Fatalf("CostStatus = %q, want %q", snap.CostStatus, TurnCostStatusPriced)
	}

	// Idempotent delta claim prevents duplicate touchAfterTurn increments
	d1 := acc.ClaimUnappliedDelta()
	if !d1.HasNewUsage || d1.NewSteps != 3 || d1.InputTokens != 1750 || !almostEqual(d1.CostUSD, 1.5, 1e-9) {
		t.Fatalf("first delta = %+v", d1)
	}
	d2 := acc.ReconcileDelta()
	if d2.HasNewUsage || d2.NewSteps != 0 || d2.CostUSD != 0 {
		t.Fatalf("second delta must be empty for idempotency, got %+v", d2)
	}

	// Distinguish unpriced vs free vs write-failed
	unpricedAcc := NewTurnUsageAccumulator()
	unpricedAcc.RecordStepResult(TurnStepRecord{StepKey: "u1", Inserted: true, Priced: false, InputTokens: 10})
	if got := unpricedAcc.Snapshot().CostStatus; got != TurnCostStatusUnpriced {
		t.Fatalf("unpriced status = %q, want %q", got, TurnCostStatusUnpriced)
	}
	freeAcc := NewTurnUsageAccumulator()
	freeAcc.RecordStepResult(TurnStepRecord{StepKey: "f1", Inserted: true, Priced: true, CostAmount: 0, CostCurrency: "CNY"})
	if got := freeAcc.Snapshot().CostStatus; got != TurnCostStatusFree {
		t.Fatalf("free status = %q, want %q", got, TurnCostStatusFree)
	}
	failAcc := NewTurnUsageAccumulator()
	failAcc.RecordStepResult(TurnStepRecord{StepKey: "w1", WriteFailed: true, InputTokens: 500, CostAmount: 9.9, CostCurrency: "USD"})
	fs := failAcc.Snapshot()
	if fs.CostStatus != TurnCostStatusWriteFailed || fs.TotalSteps != 0 || fs.TotalCostUSD != 0 || !fs.Incomplete {
		t.Fatalf("write-failed snapshot wrong: %+v", fs)
	}
}

func TestTurnUsageAccumulator_CloseWaitTimeoutAndLateReconciliation(t *testing.T) {
	acc := NewTurnUsageAccumulator()
	finish, ok := acc.BeginStep()
	if !ok {
		t.Fatal("expected BeginStep before close to succeed")
	}

	snap := acc.CloseAndWait(40 * time.Millisecond)
	if !snap.Closed || !snap.Incomplete || snap.PendingSteps != 1 || snap.CostStatus != TurnCostStatusIncomplete {
		t.Fatalf("expected timeout incomplete snapshot, got %+v", snap)
	}
	if _, okAfter := acc.BeginStep(); okAfter {
		t.Fatal("expected BeginStep after terminal close to be rejected")
	}

	// Late step completes after timeout
	acc.RecordStepResult(TurnStepRecord{
		StepKey:      "late-1",
		RoleKind:     "main",
		InputTokens:  300,
		OutputTokens: 50,
		CostAmount:   0.25,
		CostCurrency: "USD",
		Inserted:     true,
		Priced:       true,
	})
	finish()
	finish() // idempotent sync.Once release

	delta := acc.ReconcileDelta()
	if !delta.HasNewUsage || delta.NewSteps != 1 || delta.Snapshot.LateSteps != 1 || delta.Snapshot.PendingSteps != 0 {
		t.Fatalf("late reconciliation delta wrong: %+v", delta)
	}
	if dup := acc.ReconcileDelta(); dup.HasNewUsage {
		t.Fatalf("duplicate reconciliation must be a no-op, got %+v", dup)
	}
}

func TestPatchTerminalUsageEvent_PreservesUnknownAndSkipsErrorTerminals(t *testing.T) {
	snap := TurnUsageSnapshot{
		InputTokens:     100,
		CacheReadTokens: 20,
		OutputTokens:    40,
		TotalCostUSD:    0.75,
		CostByCurrency:  map[string]float64{"USD": 0.75},
		TotalSteps:      1,
		PricedSteps:     1,
		CostStatus:      TurnCostStatusPriced,
	}

	// 1. Router enabled + zero cost done event: mutate ev.Data BEFORE switchTerminal, preserving unknown fields
	ev := AgentSSEEvent{
		Event: "done",
		Data:  json.RawMessage(`{"total_cost_usd":0,"custom_flag":"keep-me","usage":{"input_tokens":1,"extra_usage":"u-keep"}}`),
	}
	switchTerminal := &ev
	inTok, outTok, cost := PatchTerminalUsageEvent(&ev, snap, true)
	if inTok != 120 || outTok != 40 || !almostEqual(cost, 0.75, 1e-9) {
		t.Fatalf("patched return = (%d,%d,%v)", inTok, outTok, cost)
	}
	var m map[string]any
	if err := json.Unmarshal(switchTerminal.Data, &m); err != nil {
		t.Fatal(err)
	}
	if m["custom_flag"] != "keep-me" || !almostEqual(m["total_cost_usd"].(float64), 0.75, 1e-9) {
		t.Fatalf("switchTerminal payload wrong: %s", string(switchTerminal.Data))
	}
	if um := m["usage"].(map[string]any); um["extra_usage"] != "u-keep" || int64(um["input_tokens"].(float64)) != 100 {
		t.Fatalf("usage unknown field lost: %+v", um)
	}

	// 2. Legacy positive cost must NOT be overwritten or double-counted
	legacy := AgentSSEEvent{
		Event: "done",
		Data:  json.RawMessage(`{"total_cost_usd":1.23,"usage":{"input_tokens":10,"output_tokens":5}}`),
	}
	in2, out2, cost2 := PatchTerminalUsageEvent(&legacy, snap, true)
	if in2 != 10 || out2 != 5 || !almostEqual(cost2, 1.23, 1e-9) {
		t.Fatalf("legacy positive cost should stay intact: (%d,%d,%v)", in2, out2, cost2)
	}

	// 3. Error / stopped / session_storage_failed NEVER forge done
	for _, term := range []string{"error", "stopped", "session_storage_failed"} {
		acc := NewTurnUsageAccumulator()
		acc.RecordStepResult(TurnStepRecord{StepKey: "e1", InputTokens: 50, OutputTokens: 10, CostAmount: 0.1, CostCurrency: "USD", Inserted: true, Priced: true})
		errEv := AgentSSEEvent{Event: term, Data: json.RawMessage(`{"code":"` + term + `"}`)}
		_, delta := SettleTerminalUsage(acc, &errEv, term, true, time.Second)
		if errEv.Event != term || string(errEv.Data) != `{"code":"`+term+`"}` {
			t.Fatalf("terminal %s must not be rewritten or forged: %+v", term, errEv)
		}
		if !delta.HasNewUsage || !almostEqual(delta.CostUSD, 0.1, 1e-9) {
			t.Fatalf("terminal %s should still settle accrued usage: %+v", term, delta)
		}
	}
}

func TestLLMRouter_RegisterTurnSharesUsageAccPointerAndWaitOnFlush(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg-1","model":"gpt-4o","usage":{"input_tokens":1000,"output_tokens":500}}`))
	}))
	defer upstream.Close()

	tmp := t.TempDir()
	providers := mustNewProviderStore(t, filepath.Join(tmp, "providers.json"))
	quota := NewAgentQuotaService(providers, nil, nil, filepath.Join(tmp, "quota.json"))
	router := NewAgentLLMRouter(providers, quota, nil)
	router.client = upstream.Client()
	created, err := providers.Create(AgentProvider{
		Name:        "main",
		Template:    AgentTemplateCustom,
		APIProtocol: AgentAPIProtocolAnthropicMessages,
		AuthStyle:   AgentAuthAPIKey,
		BaseURL:     upstream.URL,
		APIKey:      "sk-test",
		Enabled:     true,
		OwnerScope:  AgentProviderOwnerScopePlatform,
		ShareMode:   AgentProviderShareModeAllUsers,
		Models:      []AgentModel{{ID: "gpt-4o", Label: "GPT-4o", ContextWindow: 128000}},
		ModelPricing: map[string]AgentModelPrice{
			"gpt-4o": {Currency: "CNY", InputPer1M: 7.2, OutputPer1M: 14.4},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	sharedAcc := NewTurnUsageAccumulator()
	var emittedStep map[string]any
	tt, auth, err := router.RegisterTurn(&LLMRouteEntry{
		SessionID: "sess-1",
		TurnID:    "turn-1",
		UserID:    "u-1",
		RoleKind:  "main",
		MainCreds: &AgentCredentials{
			ProviderID:  created.ID,
			Template:    AgentTemplateCustom,
			APIProtocol: AgentAPIProtocolAnthropicMessages,
			BaseURL:     upstream.URL,
			APIKey:      "sk-test",
			Model:       "gpt-4o",
		},
		UsageAcc: sharedAcc,
		Emit: func(event string, data json.RawMessage) {
			if event == "step_usage" {
				_ = json.Unmarshal(data, &emittedStep)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer router.UnregisterTurn(tt)

	req := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+tt+"/v1/messages", strings.NewReader(`{"model":"__kubea_main__","messages":[]}`))
	req.Header.Set("Authorization", "Bearer "+auth)
	rr := httptest.NewRecorder()
	router.ServeHTTPProxy(rr, req, tt, "/v1/messages")

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	snap := sharedAcc.CloseAndWait(5 * time.Second)
	// 1000 * 7.2 / 1e6 + 500 * 14.4 / 1e6 = 0.0072 + 0.0072 = 0.0144 CNY = 0.002 USD
	if snap.TotalSteps != 1 || !almostEqual(snap.TotalCostUSD, 0.002, 1e-9) {
		t.Fatalf("shared UsageAcc did not receive expected cost: %+v", snap)
	}
	if emittedStep == nil || emittedStep["inserted"] != true || emittedStep["priced"] != true {
		t.Fatalf("step_usage missing inserted/priced flags: %+v", emittedStep)
	}
}

func TestUnattendedFlows_RecordAccruedUsageOnFailureAndFallback(t *testing.T) {
	// 1. runUnattendedChatWithUsage preserves cache/in/out/cost on error and avoids double-counting done
	_, sid, u, err := runUnattendedChatWithUsage(
		context.Background(),
		func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
			emit("resolved", json.RawMessage(`{"session_id":"s-fail"}`))
			emit("step_usage", json.RawMessage(`{"step_id":"st-1","inserted":true,"input_tokens":100,"cache_read_input_tokens":50,"cache_creation_input_tokens":20,"output_tokens":30,"cost_amount":7.2,"cost_currency":"CNY"}`))
			emit("step_usage", json.RawMessage(`{"step_id":"st-1","inserted":true,"input_tokens":100,"output_tokens":30,"cost_amount":7.2,"cost_currency":"CNY"}`)) // dup
			emit("step_usage", json.RawMessage(`{"step_id":"st-fail","write_failed":true,"input_tokens":999,"cost_usd":9.9}`))                                    // write failed
			emit("error", json.RawMessage(`{"code":"upstream_error","message":"boom"}`))
			return errors.New("stream aborted")
		},
		func(context.Context, string, string, string, string) error { return nil },
		&AgentChatRequest{},
	)
	if err == nil || sid != "s-fail" {
		t.Fatalf("expected error with sid=s-fail, got sid=%s err=%v", sid, err)
	}
	if u.totalInputTokens() != 170 || u.OutputTokens != 30 || !almostEqual(u.CostUSD, 1.0, 1e-9) {
		t.Fatalf("accrued failure usage wrong: %+v", u)
	}

	// 2. AgentInvestigator fallback chain accumulates usage into FailWithUsage
	tmp := t.TempDir()
	reports, err := NewAgentAlertReportStore(filepath.Join(tmp, "reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := reports.Start("fp-1", "2026-12-21T00:00:00Z", "HighErr", "critical", map[string]string{"alertname": "HighErr"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := reports.FailWithUsage(r.ID, "all failed", "s-1", "p-b", "m-b", "low", 250, 60, 0.42); err != nil {
		t.Fatal(err)
	}
	got := reports.Get(r.ID)
	if got == nil || got.Status != AlertReportFailed || got.InputTokens != 250 || got.OutputTokens != 60 || !almostEqual(got.CostUSD, 0.42, 1e-9) || got.ProviderName != "p-b" {
		t.Fatalf("FailWithUsage report wrong: %+v", got)
	}

	// 3. Concurrent BeginStep/StepDone safety smoke
	acc := NewTurnUsageAccumulator()
	var wg sync.WaitGroup
	var accepted atomic.Int64
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			done, ok := acc.BeginStep()
			if ok {
				accepted.Add(1)
				defer done()
			}
		}()
	}
	wg.Wait()
	if s := acc.CloseAndWait(time.Second); s.PendingSteps != 0 || accepted.Load() != 8 {
		t.Fatalf("concurrent BeginStep/StepDone wrong: accepted=%d snap=%+v", accepted.Load(), s)
	}
}

func TestTurnUsageAccumulator_BeginStepAfterCloseInvokesLateReconcilerOnce(t *testing.T) {
	acc := NewTurnUsageAccumulator()
	var calls int
	var gotTurnID, gotLedgerID string
	var gotDelta TurnUsageDelta
	acc.RegisterLateReconciler("turn-late", func(turnID, ledgerID string, delta TurnUsageDelta, _ TurnStepRecord) {
		calls++
		gotTurnID = turnID
		gotLedgerID = ledgerID
		gotDelta = delta
	})

	_ = acc.CloseAndWait(20 * time.Millisecond)

	// Step arriving after CloseAndWait: BeginStep returns false and exposes incomplete status
	finishLate, ok := acc.BeginStep()
	if ok {
		t.Fatal("expected BeginStep after CloseAndWait to return false")
	}
	finishLate()
	if snap := acc.Snapshot(); !snap.Incomplete || snap.CostStatus != TurnCostStatusIncomplete {
		t.Fatalf("expected incomplete status after late BeginStep, got %+v", snap)
	}

	// Failed or duplicate late steps must NOT trigger reconciler
	acc.RecordStepResult(TurnStepRecord{TurnID: "turn-late", LedgerID: "led-fail", StepKey: "s-fail", WriteFailed: true, Late: true})
	acc.RecordStepResult(TurnStepRecord{TurnID: "turn-late", LedgerID: "led-dup", StepKey: "s-dup", Inserted: false, Late: true})
	if calls != 0 {
		t.Fatalf("reconciler must not fire for write-failed or duplicate steps, got %d calls", calls)
	}

	// Valid late step fires reconciler exactly once and advances applied baseline
	rec := TurnStepRecord{
		TurnID:       "turn-late",
		LedgerID:     "led-1",
		StepKey:      "s-late-1",
		RoleKind:     "main",
		InputTokens:  200,
		OutputTokens: 50,
		CostAmount:   7.2,
		CostCurrency: "CNY",
		Inserted:     true,
		Priced:       true,
		Late:         true,
	}
	acc.RecordStepResult(rec)
	acc.RecordStepResult(rec) // duplicate replay must be suppressed
	if calls != 1 || gotTurnID != "turn-late" || gotLedgerID != "led-1" || gotDelta.InputTokens != 200 || gotDelta.OutputTokens != 50 || !almostEqual(gotDelta.CostUSD, 1.0, 1e-9) {
		t.Fatalf("late reconciler mismatch: calls=%d turn=%q ledger=%q delta=%+v", calls, gotTurnID, gotLedgerID, gotDelta)
	}
	if d := acc.ClaimUnappliedDelta(); d.HasNewUsage {
		t.Fatalf("ClaimUnappliedDelta must not double-apply already reconciled late step: %+v", d)
	}

	// Verify report late-usage reconciliation is idempotent by turnID+ledgerID
	tmp := t.TempDir()
	reports, err := NewAgentAlertReportStore(filepath.Join(tmp, "reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	rep, _, err := reports.Start("fp-late", "2026-12-21T00:00:00Z", "LateAlert", "warning", map[string]string{"alertname": "LateAlert"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = reports.Complete(rep.ID, "s-1", "p", "m", "low", "ok", 100, 20, 0.5)
	repHook := NewReportLateUsageReconciler(reports, rep.ID)
	repHook("turn-late", "led-1", gotDelta, rec)
	repHook("turn-late", "led-1", gotDelta, rec) // idempotent repeat
	after := reports.Get(rep.ID)
	if after == nil || after.InputTokens != 300 || after.OutputTokens != 70 || !almostEqual(after.CostUSD, 1.5, 1e-9) {
		t.Fatalf("report late usage not idempotently applied: %+v", after)
	}
}

func TestLLMRouter_RepeatedSubagentFallbackAndNoSubCredsRecordSubagentRole(t *testing.T) {
	mainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg-main","model":"gpt-4o","usage":{"input_tokens":1000,"output_tokens":0}}`))
	}))
	defer mainSrv.Close()
	subFailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"down"}`))
	}))
	defer subFailSrv.Close()

	tmp := t.TempDir()
	providers := mustNewProviderStore(t, filepath.Join(tmp, "providers.json"))
	quota := NewAgentQuotaService(providers, nil, nil, filepath.Join(tmp, "quota.json"))
	router := NewAgentLLMRouter(providers, quota, nil)
	router.client = mainSrv.Client()
	created, err := providers.Create(AgentProvider{
		Name:        "main",
		Template:    AgentTemplateCustom,
		APIProtocol: AgentAPIProtocolAnthropicMessages,
		AuthStyle:   AgentAuthAPIKey,
		BaseURL:     mainSrv.URL,
		APIKey:      "sk-main",
		Enabled:     true,
		OwnerScope:  AgentProviderOwnerScopePlatform,
		ShareMode:   AgentProviderShareModeAllUsers,
		Models:      []AgentModel{{ID: "gpt-4o", Label: "GPT-4o", ContextWindow: 128000}},
		ModelPricing: map[string]AgentModelPrice{
			"gpt-4o": {Currency: "CNY", InputPer1M: 7.2, OutputPer1M: 14.4},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Case 1: 1st and 2nd repeated subagent fallback BOTH record role_kind="subagent" priced at MainCreds
	acc1 := NewTurnUsageAccumulator()
	var steps1 []map[string]any
	tt1, auth1, err := router.RegisterTurn(&LLMRouteEntry{
		SessionID: "sess-fb",
		TurnID:    "turn-fb",
		UserID:    "u-1",
		RoleKind:  "main",
		MainCreds: &AgentCredentials{ProviderID: created.ID, Template: AgentTemplateCustom, APIProtocol: AgentAPIProtocolAnthropicMessages, BaseURL: mainSrv.URL, APIKey: "sk-main", Model: "gpt-4o"},
		SubCreds:  &AgentCredentials{ProviderID: created.ID, Template: AgentTemplateCustom, APIProtocol: AgentAPIProtocolAnthropicMessages, BaseURL: subFailSrv.URL, APIKey: "sk-sub", Model: "mini-down"},
		UsageAcc:  acc1,
		Emit: func(ev string, data json.RawMessage) {
			if ev == "step_usage" {
				var m map[string]any
				_ = json.Unmarshal(data, &m)
				steps1 = append(steps1, m)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer router.UnregisterTurn(tt1)

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+tt1+"/v1/messages", strings.NewReader(`{"model":"__kubea_sub__","messages":[]}`))
		req.Header.Set("Authorization", "Bearer "+auth1)
		rr := httptest.NewRecorder()
		router.ServeHTTPProxy(rr, req, tt1, "/v1/messages")
		if rr.Code != http.StatusOK {
			t.Fatalf("attempt %d status=%d body=%s", i+1, rr.Code, rr.Body.String())
		}
	}
	if len(steps1) != 2 {
		t.Fatalf("expected 2 emitted step_usage events, got %d", len(steps1))
	}
	for i, s := range steps1 {
		if s["role_kind"] != "subagent" || s["subagent_fallback"] != true || s["recorded"] != true || s["ledger_id"] == "" {
			t.Fatalf("fallback attempt %d wrong role/flags: %+v", i+1, s)
		}
	}
	snap1 := acc1.Snapshot()
	if snap1.MainCostUSD != 0 || !almostEqual(snap1.SubagentCostUSD, 0.002, 1e-9) {
		t.Fatalf("repeated fallback cost attribution wrong: %+v", snap1)
	}

	// Case 2: Turn with NO SubCreds at all still attributes __kubea_sub__ to role_kind="subagent"
	acc2 := NewTurnUsageAccumulator()
	var steps2 []map[string]any
	tt2, auth2, err := router.RegisterTurn(&LLMRouteEntry{
		SessionID: "sess-nosub",
		TurnID:    "turn-nosub",
		UserID:    "u-1",
		RoleKind:  "main",
		MainCreds: &AgentCredentials{ProviderID: created.ID, Template: AgentTemplateCustom, APIProtocol: AgentAPIProtocolAnthropicMessages, BaseURL: mainSrv.URL, APIKey: "sk-main", Model: "gpt-4o"},
		SubCreds:  nil,
		UsageAcc:  acc2,
		Emit: func(ev string, data json.RawMessage) {
			if ev == "step_usage" {
				var m map[string]any
				_ = json.Unmarshal(data, &m)
				steps2 = append(steps2, m)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer router.UnregisterTurn(tt2)

	req := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+tt2+"/v1/messages", strings.NewReader(`{"model":"__kubea_sub__","messages":[]}`))
	req.Header.Set("Authorization", "Bearer "+auth2)
	rr := httptest.NewRecorder()
	router.ServeHTTPProxy(rr, req, tt2, "/v1/messages")
	if rr.Code != http.StatusOK || len(steps2) != 1 || steps2[0]["role_kind"] != "subagent" || steps2[0]["subagent_fallback"] != true {
		t.Fatalf("no-sub-creds attribution wrong: code=%d steps=%+v", rr.Code, steps2)
	}
}

func TestLLMRouter_StepUsageSuppressedForDuplicate(t *testing.T) {
	tmp := t.TempDir()
	providers := mustNewProviderStore(t, filepath.Join(tmp, "providers.json"))
	quota := NewAgentQuotaService(providers, nil, nil, filepath.Join(tmp, "quota.json"))
	router := NewAgentLLMRouter(providers, quota, nil)
	created, err := providers.Create(AgentProvider{
		Name:         "main",
		Template:     AgentTemplateCustom,
		APIProtocol:  AgentAPIProtocolAnthropicMessages,
		AuthStyle:    AgentAuthAPIKey,
		BaseURL:      "https://api.example.com",
		APIKey:       "sk-main",
		Enabled:      true,
		OwnerScope:   AgentProviderOwnerScopePlatform,
		ShareMode:    AgentProviderShareModeAllUsers,
		Models:       []AgentModel{{ID: "gpt-4o", Label: "GPT-4o", ContextWindow: 128000}},
		ModelPricing: map[string]AgentModelPrice{"gpt-4o": {Currency: "USD", InputPer1M: 1, OutputPer1M: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var emitted []map[string]any
	entry := &LLMRouteEntry{
		SessionID: "sess-dup",
		TurnID:    "",
		UserID:    "u-1",
		RoleKind:  "main",
		MainCreds: &AgentCredentials{ProviderID: created.ID, Template: AgentTemplateCustom, APIProtocol: AgentAPIProtocolAnthropicMessages, Model: "gpt-4o"},
		UsageAcc:  NewTurnUsageAccumulator(),
		Emit: func(ev string, data json.RawMessage) {
			if ev == "step_usage" {
				var m map[string]any
				_ = json.Unmarshal(data, &m)
				emitted = append(emitted, m)
			}
		},
	}
	// Same raw msgID with empty TurnID produces identical stepID -> 2nd call has Inserted=false
	router.recordAndEmitStepUsage(context.Background(), entry, entry.MainCreds, false, "dup-msg-1", "gpt-4o", anthropicUsagePayload{InputTokens: 100, OutputTokens: 20})
	router.recordAndEmitStepUsage(context.Background(), entry, entry.MainCreds, false, "dup-msg-1", "gpt-4o", anthropicUsagePayload{InputTokens: 100, OutputTokens: 20})
	if len(emitted) != 1 {
		t.Fatalf("expected duplicate step_usage to be suppressed, got %d: %+v", len(emitted), emitted)
	}
	if emitted[0]["ledger_id"] != "dup-msg-1" || emitted[0]["recorded"] != true || emitted[0]["inserted"] != true {
		t.Fatalf("emitted step_usage missing ledger_id/recorded: %+v", emitted[0])
	}
}

func TestR3_BoundedStepID_UnpricedNilCost_AndReconcileRetry(t *testing.T) {
	// 1. Bounded stepID <= 64 and never leaks TurnToken
	short := buildBoundedStepID("t-1", 1, "msg-abc")
	if short != "t-1:1:msg-abc" || len(short) > 64 {
		t.Fatalf("unexpected short stepID: %q", short)
	}
	longMsg := strings.Repeat("x", 80)
	hashed := buildBoundedStepID("12345678-1234-1234-1234-123456789012", 1, longMsg)
	if !strings.HasPrefix(hashed, "stp_") || len(hashed) != 52 {
		t.Fatalf("unexpected hashed stepID: %q (len=%d)", hashed, len(hashed))
	}
	noMsg := buildBoundedStepID("turn-uuid-1", 2, "")
	if noMsg != "turn-uuid-1:step:2" {
		t.Fatalf("unexpected no-msg stepID: %q", noMsg)
	}

	// 2. Unpriced step_usage emits cost_amount=nil and priced=false
	tmp := t.TempDir()
	providers := mustNewProviderStore(t, filepath.Join(tmp, "providers.json"))
	quota := NewAgentQuotaService(providers, nil, nil, filepath.Join(tmp, "quota.json"))
	router := NewAgentLLMRouter(providers, quota, nil)
	var emitted map[string]any
	entry := &LLMRouteEntry{
		SessionID: "s-u", TurnID: "t-u", TurnToken: "SECRET-TURN-TOKEN", UserID: "u-1", RoleKind: "main",
		MainCreds: &AgentCredentials{ProviderID: "", Template: "unpriced-private-tpl", APIProtocol: AgentAPIProtocolAnthropicMessages, Model: "unknown-model-xyz"},
		UsageAcc:  NewTurnUsageAccumulator(),
		Emit: func(ev string, data json.RawMessage) {
			if ev == "step_usage" {
				_ = json.Unmarshal(data, &emitted)
			}
		},
	}
	router.recordAndEmitStepUsage(context.Background(), entry, entry.MainCreds, false, "", "unknown-model-xyz", anthropicUsagePayload{InputTokens: 10, OutputTokens: 5})
	if emitted == nil || emitted["priced"] != false || emitted["cost_amount"] != nil || emitted["cost_usd"] != nil {
		t.Fatalf("unpriced step_usage must emit priced=false and nil cost, got %+v", emitted)
	}
	if strings.Contains(emitted["step_id"].(string), "SECRET-TURN-TOKEN") {
		t.Fatalf("step_id leaked TurnToken: %v", emitted["step_id"])
	}

	// 2b. Priced free step (InputPer1M=0, OutputPer1M=0) emits priced=true and cost_amount=0
	freeProv, err := providers.Create(AgentProvider{
		Name: "free", Template: AgentTemplateCustom, APIProtocol: AgentAPIProtocolAnthropicMessages,
		AuthStyle: AgentAuthAPIKey, BaseURL: "https://api.example.com", APIKey: "sk-f", Enabled: true,
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers,
		Models:       []AgentModel{{ID: "free-model", Label: "Free", ContextWindow: 128000}},
		ModelPricing: map[string]AgentModelPrice{"free-model": {Currency: "USD", InputPer1M: 0, OutputPer1M: 0}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var freeEmitted map[string]any
	freeEntry := &LLMRouteEntry{
		SessionID: "s-f", TurnID: "t-f", TurnToken: "FREE-TURN-TOKEN", UserID: "u-1", RoleKind: "main",
		MainCreds: &AgentCredentials{ProviderID: freeProv.ID, Template: AgentTemplateCustom, APIProtocol: AgentAPIProtocolAnthropicMessages, Model: "free-model"},
		UsageAcc:  NewTurnUsageAccumulator(),
		Emit: func(ev string, data json.RawMessage) {
			if ev == "step_usage" {
				_ = json.Unmarshal(data, &freeEmitted)
			}
		},
	}
	router.recordAndEmitStepUsage(context.Background(), freeEntry, freeEntry.MainCreds, false, "", "free-model", anthropicUsagePayload{InputTokens: 10, OutputTokens: 5})
	if freeEmitted == nil || freeEmitted["priced"] != true || freeEmitted["cost_amount"] != float64(0) {
		t.Fatalf("free priced step_usage must emit priced=true and cost_amount=0, got %+v", freeEmitted)
	}

	// 3. SettleTerminalUsage marks incomplete when router has 0 recorded steps but non-zero Pi done usage
	zeroAcc := NewTurnUsageAccumulator()
	doneEv := AgentSSEEvent{Event: "done", Data: json.RawMessage(`{"usage":{"input_tokens":500,"output_tokens":100},"total_cost_usd":0.12}`)}
	snap, _ := SettleTerminalUsage(zeroAcc, &doneEv, "done", true, 20*time.Millisecond)
	if !snap.Incomplete || snap.CostStatus != TurnCostStatusIncomplete {
		t.Fatalf("expected incomplete when router has 0 steps with non-zero done usage, got %+v", snap)
	}
	if !ShouldSkipPiDoneUsageFallback(true) || ShouldSkipPiDoneUsageFallback(false) {
		t.Fatal("ShouldSkipPiDoneUsageFallback mismatch")
	}

	// 4. ReconcileRecordedSteps retries after transient error and succeeds on second attempt
	recAcc := NewTurnUsageAccumulator()
	attempts := 0
	recAcc.AddReconcilerWithError("t-retry", func(turnID, ledgerID string, delta TurnUsageDelta, _ TurnStepRecord) error {
		attempts++
		if attempts == 1 {
			return errors.New("transient db error")
		}
		return nil
	})
	recAcc.RecordStepResult(TurnStepRecord{
		TurnID: "t-retry", LedgerID: "led-r", StepKey: "sk-r", InputTokens: 50, OutputTokens: 10,
		CostAmount: 1.0, CostCurrency: "USD", Inserted: true, Priced: true,
	})
	if failed := recAcc.ReconcileRecordedSteps(context.Background()); failed != 1 {
		t.Fatalf("first ReconcileRecordedSteps expected 1 failure, got %d", failed)
	}
	if failed := recAcc.ReconcileRecordedSteps(context.Background()); failed != 0 {
		t.Fatalf("second ReconcileRecordedSteps expected 0 failures, got %d", failed)
	}
	if failed := recAcc.ReconcileRecordedSteps(context.Background()); failed != 0 || attempts != 2 {
		t.Fatalf("third ReconcileRecordedSteps should be no-op: failed=%d attempts=%d", failed, attempts)
	}

	// 5. Extra usage reconciler wired through context in runUnattendedChatWithUsage
	tmp2 := t.TempDir()
	reports, err := NewAgentAlertReportStore(filepath.Join(tmp2, "reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	rep, _, err := reports.Start("fp-ctx", "2026-12-22T00:00:00Z", "CtxAlert", "warning", map[string]string{"alertname": "CtxAlert"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctxWithRec := WithExtraUsageReconciler(context.Background(), NewReportLateUsageReconciler(reports, rep.ID))
	_, _, u, err := runUnattendedChatWithUsage(
		ctxWithRec,
		func(_ context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
			emit("message_delta", json.RawMessage(`{"text":"final report"}`))
			emit("step_usage", json.RawMessage(`{"turn_id":"t-ctx","step_id":"st-ctx","ledger_id":"led-ctx","recorded":true,"inserted":true,"priced":true,"input_tokens":80,"output_tokens":20,"cost_amount":7.2,"cost_currency":"CNY"}`))
			emit("done", json.RawMessage(`{"usage":{"input_tokens":1,"output_tokens":1},"total_cost_usd":0.01}`))
			return nil
		},
		func(context.Context, string, string, string, string) error { return nil },
		&AgentChatRequest{},
	)
	if err != nil || !u.Reconciled {
		t.Fatalf("expected reconciled unattended usage, got u=%+v err=%v", u, err)
	}
	if err := reports.CompletePreservingUsage(rep.ID, "s-ctx", "p", "m", "low", "final md"); err != nil {
		t.Fatal(err)
	}
	gotRep := reports.Get(rep.ID)
	if gotRep == nil || gotRep.InputTokens != 80 || gotRep.OutputTokens != 20 || !almostEqual(gotRep.CostUSD, 1.0, 1e-9) {
		t.Fatalf("CompletePreservingUsage lost reconciled report usage: %+v", gotRep)
	}
}
