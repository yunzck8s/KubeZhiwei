package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type stubUsageRunner struct {
	fn func(ctx context.Context, payload any, emit func(AgentSSEEvent) error) error
}

func (r *stubUsageRunner) Name() string { return "stub-usage" }
func (r *stubUsageRunner) RunChatStream(ctx context.Context, payload any, emit func(AgentSSEEvent) error) error {
	return r.fn(ctx, payload, emit)
}
func (r *stubUsageRunner) AbortTurn(context.Context, string, string) error { return nil }

func extractTurnTokenFromPayload(t *testing.T, payload any) string {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		LLMRouterURL string `json:"llm_router_url"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	idx := strings.LastIndex(p.LLMRouterURL, "/")
	if idx < 0 || idx+1 >= len(p.LLMRouterURL) {
		t.Fatalf("missing turn token in llm_router_url=%q", p.LLMRouterURL)
	}
	return p.LLMRouterURL[idx+1:]
}

func setupUsageIntegrationService(t *testing.T) (*AgentService, *AgentLLMRouter, string, string) {
	t.Helper()
	s := setupChatTestService(t, "http://127.0.0.1:19999")
	router := NewAgentLLMRouter(nil, nil, nil)
	s.LLMRouter = router

	p1, err := s.Providers.Create(AgentProvider{
		Template:    AgentTemplateCustom,
		Name:        "P1",
		APIProtocol: AgentAPIProtocolOpenAICompletions,
		BaseURL:     "http://127.0.0.1:1",
		APIKey:      "sk-1",
		Models:      []AgentModel{{ID: "m1", Label: "M1", ContextWindow: 128000, EffortLevels: []string{"low"}}},
		Enabled:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := s.Providers.Create(AgentProvider{
		Template:    AgentTemplateCustom,
		Name:        "P2",
		APIProtocol: AgentAPIProtocolOpenAICompletions,
		BaseURL:     "http://127.0.0.1:2",
		APIKey:      "sk-2",
		Models:      []AgentModel{{ID: "m2", Label: "M2", ContextWindow: 128000, EffortLevels: []string{"low"}}},
		Enabled:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, router, p1.ID, p2.ID
}

func TestAgentChat_TurnUsageAccumulator_SwitchTerminalAndDonePatched(t *testing.T) {
	s, router, p1ID, p2ID := setupUsageIntegrationService(t)
	sess := s.Sessions.CreateWithMeta("u-alice", "init", "", "", "", "", p1ID, "P1", "m1", "")

	s.Runner = &stubUsageRunner{
		fn: func(_ context.Context, payload any, emit func(AgentSSEEvent) error) error {
			tok := extractTurnTokenFromPayload(t, payload)
			router.mu.RLock()
			entry := router.routes[tok]
			router.mu.RUnlock()
			if entry == nil || entry.UsageAcc == nil {
				t.Fatal("expected LLMRouteEntry.UsageAcc shared pointer to be registered by AgentService.Chat")
			}
			// Simulate two billed steps: 1 USD main + 7.2 CNY (= 1 USD) subagent fallback
			entry.UsageAcc.RecordStepResult(TurnStepRecord{
				StepKey: "st-1", RoleKind: "main",
				InputTokens: 100, CacheReadTokens: 40, CacheWriteTokens: 10, OutputTokens: 20,
				CostAmount: 0.5, CostCurrency: "USD", Inserted: true, Priced: true,
			})
			entry.UsageAcc.RecordStepResult(TurnStepRecord{
				StepKey: "st-2", RoleKind: "subagent", SubagentFallback: true,
				InputTokens: 50, OutputTokens: 10,
				CostAmount: 7.2, CostCurrency: "CNY", Inserted: true, Priced: true,
			})
			if err := emit(AgentSSEEvent{eventOrDefault("init"), json.RawMessage(`{"sdk_session_id":"pi:sess-switch-1"}`)}); err != nil {
				return err
			}
			return emit(AgentSSEEvent{
				Event: "done",
				Data:  json.RawMessage(`{"usage":{"input_tokens":0,"output_tokens":0},"total_cost_usd":0,"unknown_ext":"preserve-me"}`),
			})
		},
	}

	var doneData json.RawMessage
	err := s.Chat(context.Background(), &AgentChatRequest{
		SessionID:        sess.ID,
		Message:          "check pods",
		ProviderID:       p2ID,
		ModelID:          "m2",
		AllowModelSwitch: true,
		OwnerUserID:      "u-alice",
	}, func(event string, data json.RawMessage) {
		if event == "done" {
			doneData = data
		}
	})
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}

	var patched map[string]any
	if err := json.Unmarshal(doneData, &patched); err != nil {
		t.Fatalf("invalid patched done JSON: %v", err)
	}
	if patched["unknown_ext"] != "preserve-me" {
		t.Fatalf("expected unknown field preserved, got %+v", patched)
	}
	if patched["cost_status"] != TurnCostStatusPriced {
		t.Fatalf("cost_status = %v, want priced", patched["cost_status"])
	}
	if got, _ := patched["total_cost_usd"].(float64); !almostEqual(got, 1.5, 1e-9) {
		t.Fatalf("patched total_cost_usd = %v, want 1.5", got)
	}
	usageObj, _ := patched["usage"].(map[string]any)
	if int64(usageObj["input_tokens"].(float64)) != 150 ||
		int64(usageObj["cache_read_input_tokens"].(float64)) != 40 ||
		int64(usageObj["cache_creation_input_tokens"].(float64)) != 10 ||
		int64(usageObj["output_tokens"].(float64)) != 30 {
		t.Fatalf("unexpected patched usage: %+v", usageObj)
	}

	updated := s.Sessions.Get(sess.ID)
	if updated.ProviderID != p2ID || updated.ModelID != "m2" {
		t.Fatalf("expected model switch committed to %s/m2, got %s/%s", p2ID, updated.ProviderID, updated.ModelID)
	}
	// TotalInputTokens = 150 + 40 + 10 = 200 (applied exactly once, no double count)
	if updated.TotalInputTokens != 200 || updated.TotalOutputTokens != 30 || !almostEqual(updated.TotalCostUSD, 1.5, 1e-9) {
		t.Fatalf("unexpected session totals: in=%d out=%d cost=%v", updated.TotalInputTokens, updated.TotalOutputTokens, updated.TotalCostUSD)
	}
}

func TestAgentChat_TurnUsageAccumulator_ErrorStorageFailedPausedStoppedAndStreamError(t *testing.T) {
	cases := []struct {
		name         string
		emitFn       func(acc *TurnUsageAccumulator, emit func(AgentSSEEvent) error) error
		wantErr      bool
		wantDone     bool
		wantCost     float64
		wantIn       int64
		wantOut      int64
		wantBound    bool
	}{
		{
			name: "session_storage_failed never forges done and preserves usage without binding",
			emitFn: func(acc *TurnUsageAccumulator, emit func(AgentSSEEvent) error) error {
				acc.RecordStepResult(TurnStepRecord{
					StepKey: "e1", RoleKind: "main", InputTokens: 80, CacheReadTokens: 20, OutputTokens: 15,
					CostAmount: 0.25, CostCurrency: "USD", Inserted: true, Priced: true,
				})
				return emit(AgentSSEEvent{
					Event: "error",
					Data:  json.RawMessage(`{"code":"session_storage_failed","message":"disk full"}`),
				})
			},
			wantDone:  false,
			wantCost:  0.25,
			wantIn:    100,
			wantOut:   15,
			wantBound: false,
		},
		{
			name: "stopped never forges done and preserves usage without binding",
			emitFn: func(acc *TurnUsageAccumulator, emit func(AgentSSEEvent) error) error {
				acc.RecordStepResult(TurnStepRecord{
					StepKey: "st1", RoleKind: "main", InputTokens: 60, OutputTokens: 12,
					CostAmount: 0.1, CostCurrency: "USD", Inserted: true, Priced: true,
				})
				return emit(AgentSSEEvent{Event: "stopped", Data: json.RawMessage(`{"reason":"user"}`)})
			},
			wantDone:  false,
			wantCost:  0.1,
			wantIn:    60,
			wantOut:   12,
			wantBound: false,
		},
		{
			name: "max_turns_paused patches event and persists usage",
			emitFn: func(acc *TurnUsageAccumulator, emit func(AgentSSEEvent) error) error {
				acc.RecordStepResult(TurnStepRecord{
					StepKey: "p1", RoleKind: "main", InputTokens: 90, CacheWriteTokens: 10, OutputTokens: 25,
					CostAmount: 0.4, CostCurrency: "USD", Inserted: true, Priced: true,
				})
				return emit(AgentSSEEvent{Event: "max_turns_paused", Data: json.RawMessage(`{"max_turns":10}`)})
			},
			wantDone:  false,
			wantCost:  0.4,
			wantIn:    100,
			wantOut:   25,
			wantBound: true,
		},
		{
			name: "stream error settles accrued usage into session",
			emitFn: func(acc *TurnUsageAccumulator, _ func(AgentSSEEvent) error) error {
				finish, ok := acc.BeginStep()
				if !ok {
					t.Fatal("expected BeginStep ok")
				}
				go func() {
					time.Sleep(10 * time.Millisecond)
					acc.RecordStepResult(TurnStepRecord{
						StepKey: "se1", RoleKind: "main", InputTokens: 70, OutputTokens: 5,
						CostAmount: 0.2, CostCurrency: "USD", Inserted: true, Priced: true,
					})
					finish()
				}()
				return errors.New("connection reset")
			},
			wantErr:   true,
			wantDone:  false,
			wantCost:  0.2,
			wantIn:    70,
			wantOut:   5,
			wantBound: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, router, p1ID, _ := setupUsageIntegrationService(t)
			sess := s.Sessions.CreateWithMeta("u-alice", "test", "", "", "", "", "", "", "", "")
			s.Runner = &stubUsageRunner{
				fn: func(_ context.Context, payload any, emit func(AgentSSEEvent) error) error {
					tok := extractTurnTokenFromPayload(t, payload)
					router.mu.RLock()
					entry := router.routes[tok]
					router.mu.RUnlock()
					if entry == nil || entry.UsageAcc == nil {
						t.Fatal("expected UsageAcc attached")
					}
					return tc.emitFn(entry.UsageAcc, emit)
				},
			}

			var sawDone bool
			var pausedData json.RawMessage
			err := s.Chat(context.Background(), &AgentChatRequest{
				SessionID:   sess.ID,
				Message:     "run",
				ProviderID:  p1ID,
				ModelID:     "m1",
				OwnerUserID: "u-alice",
			}, func(event string, data json.RawMessage) {
				if event == "done" {
					sawDone = true
				}
				if event == "max_turns_paused" {
					pausedData = data
				}
			})
			if tc.wantErr && err == nil {
				t.Fatal("expected error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if sawDone != tc.wantDone {
				t.Fatalf("sawDone = %v, want %v", sawDone, tc.wantDone)
			}
			if len(pausedData) > 0 {
				var m map[string]any
				if err := json.Unmarshal(pausedData, &m); err != nil {
					t.Fatal(err)
				}
				if got, _ := m["total_cost_usd"].(float64); !almostEqual(got, tc.wantCost, 1e-9) {
					t.Fatalf("paused total_cost_usd = %v, want %v", got, tc.wantCost)
				}
			}
			updated := s.Sessions.Get(sess.ID)
			if updated.TotalInputTokens != tc.wantIn || updated.TotalOutputTokens != tc.wantOut || !almostEqual(updated.TotalCostUSD, tc.wantCost, 1e-9) {
				t.Fatalf("session usage mismatch: got in=%d out=%d cost=%v, want in=%d out=%d cost=%v",
					updated.TotalInputTokens, updated.TotalOutputTokens, updated.TotalCostUSD,
					tc.wantIn, tc.wantOut, tc.wantCost)
			}
			if tc.wantBound && updated.ProviderID != p1ID {
				t.Fatalf("expected session bound to %s, got %q", p1ID, updated.ProviderID)
			}
			if !tc.wantBound && updated.ProviderID != "" {
				t.Fatalf("expected failed/unbound session NOT bound, got %q", updated.ProviderID)
			}
		})
	}
}

func eventOrDefault(name string) string { return name }
