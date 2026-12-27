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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestP2BuiltinPluginsCatalogDefaultsEnabled(t *testing.T) {
	dir := t.TempDir()
	scStore, err := NewAgentSidecarSettingsStore(filepath.Join(dir, "sc.json"))
	if err != nil {
		t.Fatal(err)
	}
	pluginSvc := NewAgentPluginSettingsService(nil, scStore, filepath.Join(dir, "plugins.json"))
	list, err := pluginSvc.ListPlugins(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		AgentPluginIDExpertRegistry:     false,
		AgentPluginIDEvidenceVerifier:   false,
		AgentPluginIDGrayzoneClassifier: false,
	}
	for _, p := range list.Plugins {
		if _, ok := want[p.PluginID]; ok {
			if !p.DefaultEnabled || !p.Enabled {
				t.Fatalf("plugin %s must default to enabled, got default=%v enabled=%v", p.PluginID, p.DefaultEnabled, p.Enabled)
			}
			want[p.PluginID] = true
		}
	}
	for id, seen := range want {
		if !seen {
			t.Fatalf("missing P2 plugin %s in BuiltinAgentPluginCatalog", id)
		}
	}
}

func TestSubagentTasksServiceValidationAndOwnership(t *testing.T) {
	dir := t.TempDir()
	sessStore, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := sessStore.CreateWithOwner("u-alice", "", "", "", "", "", "")
	svc := NewAgentSubagentTaskService(nil, sessStore, filepath.Join(dir, "tasks.json"))
	ctx := context.Background()

	// Invalid inputs rejected
	for _, bad := range []SubagentTaskUpsertRequest{
		{TaskID: "bad id!", SessionID: sess.ID, TurnID: "t-1", SubagentType: "k8s-inspector", Status: "queued"},
		{TaskID: "t1", SessionID: sess.ID, TurnID: "t-1", SubagentType: "k8s-inspector", Status: "bogus"},
		{TaskID: "t1", SessionID: sess.ID, TurnID: "t-1", SubagentType: "k8s-inspector", Status: "queued", DependsOn: []string{"t1"}},
		{TaskID: "t1", SessionID: sess.ID, TurnID: "t-1", SubagentType: "k8s-inspector", Status: "queued", Usage: json.RawMessage(`[]`)},
	} {
		if _, err := svc.UpsertTask(ctx, bad); !errors.Is(err, ErrSubagentTaskValidation) {
			t.Fatalf("expected ErrSubagentTaskValidation for %+v, got %v", bad, err)
		}
	}

	// Valid upsert + ownership conflict check
	saved, err := svc.UpsertTask(ctx, SubagentTaskUpsertRequest{
		TaskID:       "sub_task-1",
		SessionID:    sess.ID,
		TurnID:       "turn-1",
		SubagentType: "k8s-inspector",
		DependsOn:    []string{"sub_task-0"},
		Status:       "running",
		EvidenceRefs: []string{"art_1"},
		Usage:        json.RawMessage(`{"input_tokens":42}`),
		ArtifactKey:  "pods-report",
	})
	if err != nil || saved.OwnerUserID != "u-alice" || saved.Status != "running" {
		t.Fatalf("UpsertTask = (%+v, %v)", saved, err)
	}
	if _, err := svc.UpsertTask(ctx, SubagentTaskUpsertRequest{
		TaskID:       "sub_task-1",
		SessionID:    sess.ID,
		TurnID:       "turn-other",
		SubagentType: "k8s-inspector",
		Status:       "completed",
	}); !errors.Is(err, ErrSubagentTaskConflict) {
		t.Fatalf("expected ErrSubagentTaskConflict on cross-turn overwrite, got %v", err)
	}
	if err := svc.ValidateTaskBoundToTurn(ctx, "sub_task-1", sess.ID, "turn-other"); !errors.Is(err, ErrSubagentTaskConflict) {
		t.Fatalf("expected ValidateTaskBoundToTurn conflict, got %v", err)
	}
	if err := svc.ValidateTaskBoundToTurn(ctx, "sub_task-1", sess.ID, "turn-1"); err != nil {
		t.Fatalf("expected ValidateTaskBoundToTurn ok, got %v", err)
	}
	if err := svc.ValidateTaskBoundToTurn(ctx, "sub_task-new", sess.ID, "turn-1"); err != nil {
		t.Fatalf("expected unknown task_id allowed before async upsert, got %v", err)
	}
	items, err := svc.ListTasksForSession(ctx, sess.ID, "turn-1", 10)
	if err != nil || len(items) != 1 || items[0].TaskID != "sub_task-1" {
		t.Fatalf("ListTasksForSession = (%+v, %v)", items, err)
	}
	req := SubagentTaskUpsertRequest{TaskID: "sub_task-1", SessionID: sess.ID, TurnID: "turn-1", SubagentType: "k8s-inspector", Status: "failed"}
	if _, err := svc.UpsertTask(ctx, req); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"queued", "running", "completed"} {
		req.Status = status
		if _, err := svc.UpsertTask(ctx, req); !errors.Is(err, ErrSubagentTaskConflict) {
			t.Fatalf("late update %s: %v", status, err)
		}
	}
	if got, err := svc.GetTask(ctx, req.TaskID); err != nil || got.Status != "failed" {
		t.Fatalf("terminal state changed: %+v %v", got, err)
	}
}

func TestEvidenceReviewGateAndWeComNotifyBlocking(t *testing.T) {
	dir := t.TempDir()
	scStore, err := NewAgentSidecarSettingsStore(filepath.Join(dir, "sc.json"))
	if err != nil {
		t.Fatal(err)
	}
	pluginSvc := NewAgentPluginSettingsService(nil, scStore, filepath.Join(dir, "plugins.json"))
	sessStore, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := sessStore.CreateWithOwner("u-alice", "", "", "", "", "", "")
	taskSvc := NewAgentSubagentTaskService(nil, sessStore, filepath.Join(dir, "tasks.json"))
	reviewSvc := NewAgentEvidenceReviewService(taskSvc, pluginSvc)
	ctx := context.Background()

	// 1. Non-mandatory by default -> gate allows
	if err := reviewSvc.VerifySubmissionGate(ctx, sess.ID, "turn-1", "wecom_notification", "draft"); err != nil {
		t.Fatalf("expected non-mandatory gate to allow, got %v", err)
	}

	// 2. Enable evidence-verifier with mandatory=true
	enabled := true
	if _, err := pluginSvc.UpdatePlugin(ctx, AgentPluginIDEvidenceVerifier, AgentPluginUpdateRequest{
		Enabled: &enabled,
		Config:  map[string]any{"mandatory": true, "require_refs": true},
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	if !reviewSvc.IsMandatoryEnabled(ctx) {
		t.Fatal("expected IsMandatoryEnabled=true")
	}

	// 3. Missing review -> fail closed
	var gateErr *EvidenceGateError
	if err := reviewSvc.VerifySubmissionGate(ctx, sess.ID, "turn-1", "wecom_notification", "body v1"); !errors.As(err, &gateErr) || gateErr.Code != "evidence_review_missing" {
		t.Fatalf("expected evidence_review_missing, got %v", err)
	}

	// 4. Record revise -> fail closed
	sha1 := EvidenceReviewSHA256Hex("body v1")
	r1, err := reviewSvc.RecordReview(ctx, EvidenceReviewCreateRequest{
		SessionID: sess.ID, TurnID: "turn-1", TargetKind: "wecom_notification",
		ContentSHA256: sha1, Verdict: "revise", Findings: []string{"missing timestamp"},
	})
	if err != nil || r1.Revision != 1 {
		t.Fatalf("RecordReview r1 = (%+v, %v)", r1, err)
	}
	if err := reviewSvc.VerifySubmissionGate(ctx, sess.ID, "turn-1", "wecom_notification", "body v1"); !errors.As(err, &gateErr) || gateErr.Code != "evidence_review_not_passed" {
		t.Fatalf("expected evidence_review_not_passed, got %v", err)
	}

	// 5. Record pass -> allows exact content, rejects mutated content
	r2, err := reviewSvc.RecordReview(ctx, EvidenceReviewCreateRequest{
		SessionID: sess.ID, TurnID: "turn-1", TargetKind: "wecom_notification",
		ContentSHA256: sha1, Verdict: "pass", EvidenceRefs: []string{"art_ev1"},
	})
	if err != nil || r2.Revision != 2 {
		t.Fatalf("RecordReview r2 = (%+v, %v)", r2, err)
	}
	if err := reviewSvc.VerifySubmissionGate(ctx, sess.ID, "turn-1", "wecom_notification", "body v1"); err != nil {
		t.Fatalf("expected exact reviewed content allowed, got %v", err)
	}
	if err := reviewSvc.VerifySubmissionGate(ctx, sess.ID, "turn-1", "wecom_notification", "body v1 mutated"); !errors.As(err, &gateErr) || gateErr.Code != "evidence_review_content_mutated" {
		t.Fatalf("expected evidence_review_content_mutated, got %v", err)
	}

	// 6. Wire into send_wecom_notification: 0 external sends when blocked, 1 send after pass
	var wecomCalls atomic.Int32
	fakeWeCom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wecomCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer fakeWeCom.Close()

	prevTurns := Turns
	Turns = nil
	t.Cleanup(func() { Turns = prevTurns })
	prevNotify := NotifyStore
	ns := newTestNotifierStore(t)
	if _, err := ns.Add("wechat", fakeWeCom.URL+"?key=secret-key", "TestGroup"); err != nil {
		t.Fatal(err)
	}
	NotifyStore = ns
	t.Cleanup(func() { NotifyStore = prevNotify })

	svc := &AgentService{
		Sessions:        sessStore,
		PluginSettings:  pluginSvc,
		SubagentTasks:   taskSvc,
		EvidenceReviews: reviewSvc,
	}
	scopeCtx := withAgentExecutionScope(context.Background(), &AgentExecutionScope{
		UserID:          "u-alice",
		SessionID:       sess.ID,
		TurnID:          "turn-1",
		IsSuperAdmin:    true,
		AllowedMCPTools: []string{mcpToolPrefix + "send_wecom_notification"},
	})
	resBlocked, _, err := svc.toolSendWeComNotification(scopeCtx, &mcp.CallToolRequest{}, agentSendWeComNotificationInput{
		Mode: "markdown", Title: "Patrol", Content: "unreviewed body",
	})
	if err != nil || !strings.HasPrefix(extractMCPText(resBlocked), "ERROR:") {
		t.Fatalf("expected blocked send_wecom_notification, got err=%v res=%s", err, extractMCPText(resBlocked))
	}
	if wecomCalls.Load() != 0 {
		t.Fatalf("expected 0 external wecom calls when blocked, got %d", wecomCalls.Load())
	}

	resOK, _, err := svc.toolSendWeComNotification(scopeCtx, &mcp.CallToolRequest{}, agentSendWeComNotificationInput{
		Mode: "markdown", Title: "Patrol", Content: "body v1",
	})
	if err != nil || strings.HasPrefix(extractMCPText(resOK), "ERROR:") {
		t.Fatalf("expected allowed send_wecom_notification after pass review, got err=%v res=%s", err, extractMCPText(resOK))
	}
	if wecomCalls.Load() != 1 {
		t.Fatalf("expected 1 external wecom call after pass review, got %d", wecomCalls.Load())
	}
}

func TestLLMRouterP2_TaskAttributionAndCrossProtocolFallback(t *testing.T) {
	dir := t.TempDir()
	provStore, err := NewAgentProviderStore(filepath.Join(dir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var gotSubTaskHeader atomic.Value
	var subStatus atomic.Int32
	subStatus.Store(http.StatusTooManyRequests)

	subUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSubTaskHeader.Store(r.Header.Get(SubagentTaskIDHeader))
		st := int(subStatus.Load())
		if st >= 400 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(st)
			_, _ = fmt.Fprintf(w, `{"error":{"message":"upstream %d"}}`, st)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"cmpl-1\",\"model\":\"sub-oai\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"cmpl-1\",\"model\":\"sub-oai\",\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer subUp.Close()

	mainUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get(SubagentTaskIDHeader); h != "" {
			t.Errorf("upstream main provider must not receive %s header, got %q", SubagentTaskIDHeader, h)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg-m1\",\"model\":\"main-ant\",\"usage\":{\"input_tokens\":80,\"output_tokens\":0}}}\n\n")
		_, _ = fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":30}}\n\n")
		_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer mainUp.Close()

	mainProv, err := provStore.Create(AgentProvider{
		Name: "MainAnt", Template: AgentTemplateCustom, BaseURL: mainUp.URL,
		APIProtocol: AgentAPIProtocolAnthropicMessages, AuthStyle: AgentAuthAPIKey, APIKey: "sk-main", Enabled: true,
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers,
		Models: []AgentModel{{ID: "main-ant", Label: "main-ant", ContextWindow: 128000, EffortLevels: []string{AgentEffortHigh}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	subProv, err := provStore.Create(AgentProvider{
		Name: "SubOAI", Template: AgentTemplateCustom, BaseURL: subUp.URL,
		APIProtocol: AgentAPIProtocolOpenAICompletions, AuthStyle: AgentAuthAuthToken, APIKey: "sk-sub", Enabled: true,
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers,
		Models: []AgentModel{{ID: "sub-oai", Label: "sub-oai", ContextWindow: 64000, EffortLevels: []string{AgentEffortLow}}},
	})
	if err != nil {
		t.Fatal(err)
	}

	quotaSvc := NewAgentQuotaService(provStore, nil, nil, filepath.Join(dir, "quota.json"))
	taskSvc := NewAgentSubagentTaskService(nil, nil, filepath.Join(dir, "tasks.json"))
	router := NewAgentLLMRouter(provStore, quotaSvc, nil)
	router.SetSubagentTasks(taskSvc)
	router.client = &http.Client{Timeout: 5 * time.Second}

	ctx := context.Background()
	_, _ = taskSvc.UpsertTask(ctx, SubagentTaskUpsertRequest{
		TaskID: "task-a1", SessionID: "s-1", TurnID: "turn-1",
		SubagentType: "k8s-inspector", Status: "running",
	})

	var mu sync.Mutex
	emitted := make(map[string][]json.RawMessage)
	turnTok, authTok, err := router.RegisterTurn(&LLMRouteEntry{
		SessionID:       "s-1",
		TurnID:          "turn-1",
		UserID:          "u-alice",
		RoleKind:        "main",
		MainCreds:       &AgentCredentials{ProviderID: mainProv.ID, BaseURL: mainUp.URL, APIKey: "sk-main", Model: "main-ant", APIProtocol: AgentAPIProtocolAnthropicMessages},
		SubCreds:        &AgentCredentials{ProviderID: subProv.ID, BaseURL: subUp.URL, APIKey: "sk-sub", Model: "sub-oai", APIProtocol: AgentAPIProtocolOpenAICompletions},
		MainAPIProtocol: AgentAPIProtocolAnthropicMessages,
		SubAPIProtocol:  AgentAPIProtocolOpenAICompletions,
		Emit: func(event string, data json.RawMessage) {
			mu.Lock()
			emitted[event] = append(emitted[event], append(json.RawMessage(nil), data...))
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	callRouter := func(subPath, body, taskHeader string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+turnTok+subPath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+authTok)
		req.Header.Set("Content-Type", "application/json")
		if taskHeader != "" {
			req.Header.Set(SubagentTaskIDHeader, taskHeader)
		}
		w := httptest.NewRecorder()
		router.ServeHTTPProxy(w, req, turnTok, subPath)
		return w
	}

	// 1. Invalid header rejected 400
	if w := callRouter("/v1/chat/completions", `{"model":"`+LLMRouterSubSentinel+`"}`, "bad header!!"); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid task header, got %d (%s)", w.Code, w.Body.String())
	}

	// 2. Task bound to a different turn rejected 403
	_, _ = taskSvc.UpsertTask(ctx, SubagentTaskUpsertRequest{
		TaskID: "task-other", SessionID: "s-other", TurnID: "turn-other",
		SubagentType: "k8s-inspector", Status: "running",
	})
	if w := callRouter("/v1/chat/completions", `{"model":"`+LLMRouterSubSentinel+`"}`, "task-other"); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-turn task header, got %d (%s)", w.Code, w.Body.String())
	}

	// 3. Cross-protocol upstream 429 triggers 424 protocol_mismatch_fallback & never leaks header upstream
	w424 := callRouter("/v1/chat/completions", `{"model":"`+LLMRouterSubSentinel+`","stream":true}`, "task-a1")
	if w424.Code != http.StatusFailedDependency || w424.Header().Get(LLMFallbackHeader) != ProtocolMismatchFallbackCode {
		t.Fatalf("expected 424 protocol_mismatch_fallback, got %d hdr=%q body=%s", w424.Code, w424.Header().Get(LLMFallbackHeader), w424.Body.String())
	}
	if v, _ := gotSubTaskHeader.Load().(string); v != "" {
		t.Fatalf("upstream sub provider must not receive %s, got %q", SubagentTaskIDHeader, v)
	}
	var fbBody struct {
		Error          string `json:"error"`
		TargetProtocol string `json:"target_protocol"`
		TargetModel    string `json:"target_model"`
	}
	_ = json.Unmarshal(w424.Body.Bytes(), &fbBody)
	if fbBody.Error != ProtocolMismatchFallbackCode || fbBody.TargetProtocol != AgentAPIProtocolAnthropicMessages || fbBody.TargetModel != "main-ant" {
		t.Fatalf("unexpected fallback body: %+v", fbBody)
	}

	// 4. Retry on main model WITH X-Kubea-Subagent-Task-Id preserves task_id on step_usage & ledger with role_kind=subagent
	wMain := callRouter("/v1/messages", `{"model":"`+LLMRouterMainSentinel+`","stream":true}`, "task-a1")
	if wMain.Code != http.StatusOK || wMain.Header().Get(LLMFallbackHeader) != "" {
		t.Fatalf("expected 200 without fallback on main retry, got %d hdr=%q body=%s", wMain.Code, wMain.Header().Get(LLMFallbackHeader), wMain.Body.String())
	}
	mu.Lock()
	stepEvents := emitted["step_usage"]
	fbEvents := emitted["subagent_fallback"]
	mu.Unlock()
	if len(fbEvents) != 1 || !strings.Contains(string(fbEvents[0]), `"task_id":"task-a1"`) {
		t.Fatalf("expected subagent_fallback event with task_id, got %v", fbEvents)
	}
	if len(stepEvents) != 1 || !strings.Contains(string(stepEvents[0]), `"task_id":"task-a1"`) || !strings.Contains(string(stepEvents[0]), `"role_kind":"subagent"`) {
		t.Fatalf("expected step_usage event preserving task_id=task-a1 & role_kind=subagent, got %s", string(stepEvents[0]))
	}
	quotaSvc.mu.Lock()
	ledLen := len(quotaSvc.ledger)
	var lastLed store.AgentUsageLedgerRecord
	if ledLen > 0 {
		lastLed = quotaSvc.ledger[ledLen-1]
	}
	quotaSvc.mu.Unlock()
	if ledLen != 1 || lastLed.TaskID != "task-a1" || lastLed.RoleKind != "subagent" {
		t.Fatalf("expected ledger row with task_id=task-a1 & role_kind=subagent, got len=%d rec=%+v", ledLen, lastLed)
	}

	// 5. Sub-model streaming 200 succeeds -> NO fallback header, task_id recorded
	subStatus.Store(http.StatusOK)
	wSub := callRouter("/v1/chat/completions", `{"model":"`+LLMRouterSubSentinel+`","stream":true}`, "task-a1")
	if wSub.Code != http.StatusOK || wSub.Header().Get(LLMFallbackHeader) != "" {
		t.Fatalf("expected 200 streaming without fallback, got %d", wSub.Code)
	}

	// 6. Platform permission denial (not_shared_with_user) NEVER triggers protocol_mismatch_fallback
	_, _ = quotaSvc.UpsertQuotaPool(ctx, store.AgentProviderQuotaPoolRecord{
		ProviderID: subProv.ID, QuotaMode: store.AgentQuotaModeCost, Currency: store.AgentQuotaCurrencyUSD,
		QuotaLimit: 10, Period: store.AgentQuotaPeriodTotal, Enabled: true,
	})
	_, _ = provStore.Update(subProv.ID, AgentProvider{
		ID: subProv.ID, Name: "SubOAI", Template: AgentTemplateCustom, BaseURL: subUp.URL,
		APIProtocol: AgentAPIProtocolOpenAICompletions, AuthStyle: AgentAuthAuthToken, APIKey: "sk-sub", Enabled: true,
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeSpecificUsers,
		Models: []AgentModel{{ID: "sub-oai", Label: "sub-oai", ContextWindow: 64000, EffortLevels: []string{AgentEffortLow}}},
	})
	wDeny := callRouter("/v1/chat/completions", `{"model":"`+LLMRouterSubSentinel+`","stream":true}`, "task-a1")
	if wDeny.Code != http.StatusTooManyRequests || wDeny.Header().Get(LLMFallbackHeader) != "" {
		t.Fatalf("platform denial must NOT trigger protocol_mismatch_fallback, got %d hdr=%q", wDeny.Code, wDeny.Header().Get(LLMFallbackHeader))
	}

	// 7. Sub-model individual quota exhausted while main permitted -> triggers 424 protocol_mismatch_fallback
	_, _ = provStore.Update(subProv.ID, AgentProvider{
		ID: subProv.ID, Name: "SubOAI", Template: AgentTemplateCustom, BaseURL: subUp.URL,
		APIProtocol: AgentAPIProtocolOpenAICompletions, AuthStyle: AgentAuthAuthToken, APIKey: "sk-sub", Enabled: true,
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers,
		Models: []AgentModel{{ID: "sub-oai", Label: "sub-oai", ContextWindow: 64000, EffortLevels: []string{AgentEffortLow}}},
	})
	_, _ = quotaSvc.RecordStepUsage(ctx, StepUsageInput{
		StepID: "pre-exhaust-sub", ProviderID: subProv.ID, CallerUserID: "u-alice",
		SessionID: "s-0", TurnID: "t-0", InputTokens: 500000, OutputTokens: 500000,
	})
	_, _ = quotaSvc.UpsertQuotaPool(ctx, store.AgentProviderQuotaPoolRecord{
		ProviderID: subProv.ID, QuotaMode: store.AgentQuotaModeWeightedTokens,
		QuotaLimit: 10, Period: store.AgentQuotaPeriodTotal, Enabled: true,
	})
	wSubQuota := callRouter("/v1/chat/completions", `{"model":"`+LLMRouterSubSentinel+`","stream":true}`, "task-a1")
	if wSubQuota.Code != http.StatusFailedDependency || wSubQuota.Header().Get(LLMFallbackHeader) != ProtocolMismatchFallbackCode {
		t.Fatalf("expected 424 fallback when sub quota exhausted and main ok, got %d hdr=%q body=%s", wSubQuota.Code, wSubQuota.Header().Get(LLMFallbackHeader), wSubQuota.Body.String())
	}

	// 8. Main model total budget exhausted -> NEVER triggers fallback (returns 429)
	_, _ = quotaSvc.UpsertQuotaPool(ctx, store.AgentProviderQuotaPoolRecord{
		ProviderID: mainProv.ID, QuotaMode: store.AgentQuotaModeWeightedTokens,
		QuotaLimit: 10, Period: store.AgentQuotaPeriodTotal, Enabled: true,
	})
	wMainQuota := callRouter("/v1/chat/completions", `{"model":"`+LLMRouterSubSentinel+`","stream":true}`, "task-a1")
	if wMainQuota.Code != http.StatusTooManyRequests || wMainQuota.Header().Get(LLMFallbackHeader) != "" {
		t.Fatalf("main total budget exhausted must NOT trigger fallback, got %d hdr=%q", wMainQuota.Code, wMainQuota.Header().Get(LLMFallbackHeader))
	}

	// 9. SSRF block is NEVER eligible for cross-protocol fallback
	if isEligibleCrossProtocolUpstreamFailure(nil, errAgentSSRFBlocked) {
		t.Fatal("errAgentSSRFBlocked must never trigger cross-protocol fallback")
	}
}

func TestTargetedSteerRelaysTargetTaskIDAndPropagates409(t *testing.T) {
	var gotBody map[string]any
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/steer") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"task_not_active","msg":"target subagent task is not active"}`))
	}))
	defer sidecar.Close()

	runner := NewClaudeSidecarRunner(sidecar.URL, "tok")
	ctx := WithTargetTaskID(WithTargetTurnID(context.Background(), "turn-1"), "task-sub-42")
	status, err := runner.SteerTurnAt(ctx, "s-1", sidecar.URL, "focus on OOM", AgentSteerModeSteer)
	if status != http.StatusConflict {
		t.Fatalf("expected 409 from SteerTurnAt, got %d err=%v", status, err)
	}
	st, code, ok := SidecarStatusCode(err)
	if !ok || st != http.StatusConflict || code != "task_not_active" {
		t.Fatalf("expected 409 task_not_active preserved, got ok=%v st=%d code=%q err=%v", ok, st, code, err)
	}
	if gotBody["target_task_id"] != "task-sub-42" || gotBody["turn_id"] != "turn-1" {
		t.Fatalf("unexpected steer payload sent to sidecar: %+v", gotBody)
	}

	// dispatchCtrlCommand propagates TargetTaskID cleanly
	var capturedTaskID string
	broker := newAgentTurnBroker(nil, nil)
	broker.steerRemote = func(c context.Context, sessionID, message, mode string) error {
		capturedTaskID = targetTaskIDFromContext(c)
		return newSidecarHTTPError(http.StatusConflict, []byte(`{"error":"task_not_active"}`))
	}
	lt := &LiveTurn{sessionID: "s-1", turnID: "turn-1", ownerPod: currentPodName(), subs: map[int]chan TurnEvent{}, pending: map[string]string{}}
	broker.turns["s-1"] = lt
	dErr := broker.dispatchCtrlCommand(redisCtrlCommand{
		Kind: "steer_turn", SessionID: "s-1", TurnID: "turn-1",
		TargetTaskID: "task-sub-99", Message: "check logs", Mode: AgentSteerModeSteer,
	})
	if capturedTaskID != "task-sub-99" {
		t.Fatalf("expected dispatchCtrlCommand to forward TargetTaskID, got %q", capturedTaskID)
	}
	if st2, code2, ok2 := ConfirmErrorHTTPStatus(dErr); !ok2 || st2 != http.StatusConflict || code2 != "task_not_active" {
		t.Fatalf("expected 409 task_not_active from dispatchCtrlCommand, got ok=%v st=%d code=%q err=%v", ok2, st2, code2, dErr)
	}
}

func TestP2SlashCommandsCapabilitiesAndForwarding(t *testing.T) {
	dir := t.TempDir()
	scStore, err := NewAgentSidecarSettingsStore(filepath.Join(dir, "sc.json"))
	if err != nil {
		t.Fatal(err)
	}
	pluginSvc := NewAgentPluginSettingsService(nil, scStore, filepath.Join(dir, "plugins.json"))
	sessStore, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := sessStore.CreateWithOwner("u-alice", "", "", "", "", "", "")

	var gotCmds []string
	var mu sync.Mutex
	fakeSidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		gotCmds = append(gotCmds, fmt.Sprint(body["command"]))
		mu.Unlock()
		if body["command"] == "/review" {
			creds, ok := body["credentials"].(map[string]any)
			if !ok || creds["model"] != "review-model" || creds["api_key"] == "fixture-only" || body["llm_router_token"] == nil || body["llm_router_url"] == nil {
				t.Error("review command missing bounded route or exposed provider key")
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"summary":"ok:%s","data":{"command":%q}}`, body["command"], body["command"])
	}))
	defer fakeSidecar.Close()

	svc := &AgentService{
		cfg:             &config.AgentConfig{SidecarURL: fakeSidecar.URL, SidecarToken: "tok"},
		Sessions:        sessStore,
		PluginSettings:  pluginSvc,
		SidecarSettings: scStore,
	}
	ctx := context.Background()

	// All three commands are available until explicitly disabled.
	caps, err := svc.SessionCapabilities(ctx, sess)
	if err != nil {
		t.Fatal(err)
	}
	avail := map[string]bool{}
	for _, c := range caps.SlashCommands {
		avail[c.Name] = c.Available
	}
	if !avail["/memory"] || !avail["/agents"] || !avail["/review"] {
		t.Fatalf("unexpected default P2 slash availability: %+v", avail)
	}
	off := false
	if _, err := pluginSvc.UpdatePlugin(ctx, AgentPluginIDExpertRegistry, AgentPluginUpdateRequest{Enabled: &off}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ExecuteSessionCommand(ctx, sess, nil, AgentSessionCommandRequest{Command: "/agents"}); !errors.Is(err, ErrPluginValidation) {
		t.Fatalf("expected disabled /agents rejected with ErrPluginValidation, got %v", err)
	}

	// The two model-side commands use the sidecar. Personal memory is self-only at the BFF.
	svc.Providers, err = NewAgentProviderStore(filepath.Join(dir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	provider, err := svc.Providers.Create(AgentProvider{
		Name: "review", Template: AgentTemplateCustom, BaseURL: fakeSidecar.URL,
		APIProtocol: AgentAPIProtocolAnthropicMessages, AuthStyle: AgentAuthAPIKey, APIKey: "fixture-only", Enabled: true,
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers,
		Models: []AgentModel{{ID: "review-model", ContextWindow: 128000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sess.ProviderID, sess.ModelID = provider.ID, "review-model"
	svc.LLMRouter = NewAgentLLMRouter(svc.Providers, nil, nil)
	svc.MemoryV2 = NewAgentMemoryV2Service(svc, nil, filepath.Join(dir, "mem.json"))
	svc.MemoryInbox = NewAgentMemoryInboxService(nil, svc.MemoryV2)
	principal := &store.Principal{User: store.UserSummary{ID: "u-alice"}}
	on := true
	for _, pid := range []string{AgentPluginIDExpertRegistry, AgentPluginIDEvidenceVerifier} {
		if _, err := pluginSvc.UpdatePlugin(ctx, pid, AgentPluginUpdateRequest{Enabled: &on}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	for _, cmd := range []string{"/agents", "/review", "/compact"} {
		resp, err := svc.ExecuteSessionCommand(ctx, sess, principal, AgentSessionCommandRequest{Command: cmd})
		if err != nil || resp.HandledBy != "sidecar" || resp.Summary != "ok:"+cmd {
			t.Fatalf("ExecuteSessionCommand(%s) = (%+v, %v)", cmd, resp, err)
		}
	}
	if resp, err := svc.ExecuteSessionCommand(ctx, sess, principal, AgentSessionCommandRequest{Command: "/memory"}); err != nil || resp.HandledBy != "go" || resp.Data.(map[string]any)["personal_count"] != 0 {
		t.Fatalf("self memory lookup failed: %v %v", resp, err)
	}
	if _, err := svc.ExecuteSessionCommand(ctx, sess, &store.Principal{User: store.UserSummary{ID: "u-bob"}}, AgentSessionCommandRequest{Command: "/memory"}); err == nil {
		t.Fatal("another user must not read the owner's memory")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(gotCmds) != 3 {
		t.Fatalf("expected 3 commands forwarded to sidecar, got %v", gotCmds)
	}
}

func TestEvidenceReviewClockSkewRevisionPriorityAndTurnFencing(t *testing.T) {
	dir := t.TempDir()
	scStore, err := NewAgentSidecarSettingsStore(filepath.Join(dir, "sc.json"))
	if err != nil {
		t.Fatal(err)
	}
	pluginSvc := NewAgentPluginSettingsService(nil, scStore, filepath.Join(dir, "plugins.json"))
	on := true
	if _, err := pluginSvc.UpdatePlugin(context.Background(), AgentPluginIDEvidenceVerifier, AgentPluginUpdateRequest{
		Enabled: &on, Config: map[string]any{"mandatory": true},
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	sessStore, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := sessStore.CreateWithOwner("u-alice", "", "", "", "", "", "")
	taskSvc := NewAgentSubagentTaskService(nil, sessStore, filepath.Join(dir, "tasks.json"))
	reviewSvc := NewAgentEvidenceReviewService(taskSvc, pluginSvc)
	sha := EvidenceReviewSHA256Hex("report text")

	// Simulate HA clock skew: revision 1 has a LATER timestamp than revision 2
	fastClock := time.Date(2026, 12, 23, 12, 0, 10, 0, time.UTC)
	slowClock := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	taskSvc.nowFn = func() time.Time { return fastClock }
	if _, err := reviewSvc.RecordReview(context.Background(), EvidenceReviewCreateRequest{
		SessionID: sess.ID, TurnID: "turn-skew", TargetKind: "report", ContentSHA256: sha, Verdict: "pass",
	}); err != nil {
		t.Fatal(err)
	}
	taskSvc.nowFn = func() time.Time { return slowClock }
	if _, err := reviewSvc.RecordReview(context.Background(), EvidenceReviewCreateRequest{
		SessionID: sess.ID, TurnID: "turn-skew", TargetKind: "report", ContentSHA256: sha, Verdict: "revise",
	}); err != nil {
		t.Fatal(err)
	}
	var gateErr *EvidenceGateError
	if err := reviewSvc.VerifySubmissionGate(context.Background(), sess.ID, "turn-skew", "report", "report text"); !errors.As(err, &gateErr) || gateErr.Code != "evidence_review_not_passed" {
		t.Fatalf("expected revision=2 (revise) to outrank skewed revision=1 (pass), got %v", err)
	}

	// Active-turn fencing rejects mismatched turn_id while turn is running
	prevTurns := Turns
	broker := newAgentTurnBroker(nil, nil)
	broker.turns[sess.ID] = &LiveTurn{sessionID: sess.ID, turnID: "turn-active", subs: map[int]chan TurnEvent{}, pending: map[string]string{}}
	Turns = broker
	t.Cleanup(func() { Turns = prevTurns })
	if _, err := reviewSvc.RecordReview(context.Background(), EvidenceReviewCreateRequest{
		SessionID: sess.ID, TurnID: "turn-wrong", TargetKind: "report", ContentSHA256: sha, Verdict: "pass",
	}); !errors.Is(err, ErrSubagentTaskConflict) {
		t.Fatalf("expected ErrSubagentTaskConflict for mismatched active turn, got %v", err)
	}
}

func TestLLMRouterSameProtocolPlatformDenialDoesNotFallback(t *testing.T) {
	dir := t.TempDir()
	provStore, err := NewAgentProviderStore(filepath.Join(dir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mainCalls atomic.Int32
	mainUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mainCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer mainUp.Close()
	mainProv, err := provStore.Create(AgentProvider{
		Name: "MainAnt", Template: AgentTemplateCustom, BaseURL: mainUp.URL,
		APIProtocol: AgentAPIProtocolAnthropicMessages, AuthStyle: AgentAuthAPIKey, APIKey: "sk-main", Enabled: true,
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeAllUsers,
		Models: []AgentModel{{ID: "main-ant", Label: "main-ant", ContextWindow: 128000, EffortLevels: []string{AgentEffortHigh}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	subProv, err := provStore.Create(AgentProvider{
		Name: "SubAnt", Template: AgentTemplateCustom, BaseURL: mainUp.URL,
		APIProtocol: AgentAPIProtocolAnthropicMessages, AuthStyle: AgentAuthAPIKey, APIKey: "sk-sub", Enabled: true,
		OwnerScope: AgentProviderOwnerScopePlatform, ShareMode: AgentProviderShareModeSpecificUsers,
		Models: []AgentModel{{ID: "sub-ant", Label: "sub-ant", ContextWindow: 128000, EffortLevels: []string{AgentEffortLow}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	quotaSvc := NewAgentQuotaService(provStore, nil, nil, filepath.Join(dir, "quota.json"))
	router := NewAgentLLMRouter(provStore, quotaSvc, nil)
	turnTok, authTok, err := router.RegisterTurn(&LLMRouteEntry{
		SessionID:       "s-1",
		TurnID:          "t-1",
		UserID:          "u-bob",
		MainCreds:       &AgentCredentials{ProviderID: mainProv.ID, BaseURL: mainUp.URL, APIKey: "sk-main", Model: "main-ant", APIProtocol: AgentAPIProtocolAnthropicMessages},
		SubCreds:        &AgentCredentials{ProviderID: subProv.ID, BaseURL: mainUp.URL, APIKey: "sk-sub", Model: "sub-ant", APIProtocol: AgentAPIProtocolAnthropicMessages},
		MainAPIProtocol: AgentAPIProtocolAnthropicMessages,
		SubAPIProtocol:  AgentAPIProtocolAnthropicMessages,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+turnTok+"/v1/messages", strings.NewReader(`{"model":"`+LLMRouterSubSentinel+`"}`))
	req.Header.Set("Authorization", "Bearer "+authTok)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTPProxy(w, req, turnTok, "/v1/messages")
	if w.Code != http.StatusTooManyRequests || mainCalls.Load() != 0 {
		t.Fatalf("same-protocol platform denial must NOT fallback to main, got status=%d mainCalls=%d body=%s", w.Code, mainCalls.Load(), w.Body.String())
	}
}

func extractMCPText(res *mcp.CallToolResult) string {
	if res == nil || len(res.Content) == 0 {
		return ""
	}
	if tc, ok := res.Content[0].(*mcp.TextContent); ok {
		return tc.Text
	}
	return ""
}
