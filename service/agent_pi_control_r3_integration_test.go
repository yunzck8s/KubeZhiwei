package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

type r3CapturedSidecar struct {
	URL     string
	Logs    *bytes.Buffer
	MockBFF *httptest.Server
	Audits  func() []AgentAuditEntry
	SvcPtr  *atomic.Pointer[AgentService]
}

func startR3PiSidecar(t *testing.T, sidecarToken, mcpToken string, extraEnv ...string) *r3CapturedSidecar {
	t.Helper()
	tmpDir := t.TempDir()
	var svcPtr atomic.Pointer[AgentService]
	var auditMu sync.Mutex
	var audits []AgentAuditEntry

	mockBFF := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/agent/mcp":
			if s := svcPtr.Load(); s != nil {
				s.MCPHandler().ServeHTTP(w, r)
				return
			}
			http.Error(w, "not ready", http.StatusServiceUnavailable)
		case "/api/agent/internal/audit":
			var entry AgentAuditEntry
			if json.NewDecoder(r.Body).Decode(&entry) == nil {
				auditMu.Lock()
				audits = append(audits, entry)
				auditMu.Unlock()
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			const routerPrefix = "/api/agent/internal/llm-router/"
			if strings.HasPrefix(r.URL.Path, routerPrefix) {
				if s := svcPtr.Load(); s != nil && s.LLMRouter != nil {
					tail := strings.TrimPrefix(r.URL.Path, routerPrefix)
					if slash := strings.IndexByte(tail, '/'); slash > 0 {
						s.LLMRouter.ServeHTTPProxy(w, r, tail[:slash], tail[slash:])
						return
					}
				}
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mockBFF.Close)

	port := pickFreeLoopbackPort(t)
	rawURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	logs := &bytes.Buffer{}
	cmd := exec.Command("node", "--import", "tsx", "src/index.ts")
	cmd.Dir = filepath.Join("..", "agent-sidecar")
	cmd.Stdout = logs
	cmd.Stderr = logs
	env := append(os.Environ(),
		fmt.Sprintf("PORT=%d", port),
		"SIDECAR_TOKEN="+sidecarToken,
		"WORKSPACE_BASE="+filepath.Join(tmpDir, "workspaces"),
		"CLAUDE_CONFIG_DIR="+filepath.Join(tmpDir, "claude-config"),
		"PI_SESSIONS_BASE="+filepath.Join(tmpDir, "pi-sessions"),
		"AGENT_HARNESS=claude",
		"AGENT_ALLOW_DUAL_ENGINE=1",
		"K8S_MCP_ENABLED=false",
		"KUBEA_MCP_URL="+mockBFF.URL+"/api/agent/mcp",
		"KUBEA_MCP_TOKEN="+mcpToken,
		"KUBEA_BFF_URL="+mockBFF.URL,
		"TOOL_CONFIRM_TIMEOUT_MS=60000",
		"STREAM_STALL_MS=60000",
	)
	env = append(env, extraEnv...)
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sidecar: %v", err)
	}
	procErr := make(chan error, 1)
	go func() { procErr <- cmd.Wait() }()
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-procErr:
		case <-time.After(3 * time.Second):
		}
		if t.Failed() {
			t.Logf("sidecar logs:\n%s", logs.String())
		}
	})
	waitForSidecarHealth(t, rawURL, procErr)
	return &r3CapturedSidecar{
		URL:     rawURL,
		Logs:    logs,
		MockBFF: mockBFF,
		SvcPtr:  &svcPtr,
		Audits: func() []AgentAuditEntry {
			auditMu.Lock()
			defer auditMu.Unlock()
			return append([]AgentAuditEntry(nil), audits...)
		},
	}
}

func TestPiControlSecretOOBCrossProcessR3(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to run cross-process Secret OOB R3 test")
	}

	const (
		sidecarTok    = "r3-oob-sidecar-tok"
		mcpTok        = "r3-oob-mcp-tok"
		secretVal     = "SUPER_SECRET_SENTINEL_R3_999"
		secretCallID  = "call_oob_r3_1"
		targetCluster = "TST-1"
	)

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		bodyStr := string(raw)
		const prepare = "mcp__kubea__k8s_prepare_secret_update"
		var request struct {
			Tools []struct {
				Function struct{ Name string }
			}
			Messages []struct {
				Role    string
				Content any
			}
		}
		if err := json.Unmarshal(raw, &request); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		available := false
		for _, tool := range request.Tools {
			available = available || tool.Function.Name == prepare
		}
		if !available {
			writeOpenAIToolCallSSE(w, "find_secret_prepare", "ToolSearch", `{"query":"mcp__kubea__k8s_prepare_secret_update"}`)
			return
		}
		if len(request.Messages) > 0 && strings.Contains(fmt.Sprint(request.Messages[len(request.Messages)-1].Content), "sha256_prefix") {
			writeOpenAITextSSE(w, "secret-updated-ok")
			return
		}
		if strings.Contains(bodyStr, "update secret API_KEY") {
			// Deliberately omit "cluster" to verify Go SetTurnDefaultCluster solidifies it from session.
			writeOpenAIToolCallSSE(w, secretCallID, prepare, `{"namespace":"prod","name":"app-secret","keys":["API_KEY"]}`)
			return
		}
		if strings.Contains(bodyStr, "STOPPED_TURN_PROBE") {
			writeOpenAIToolCallSSE(w, "call_oob_stop_1", prepare, `{"namespace":"prod","name":"app-secret","keys":["API_KEY"]}`)
			return
		}
		writeOpenAITextSSE(w, "secret-updated-ok")
	}))
	defer mockLLM.Close()

	sc := startR3PiSidecar(t, sidecarTok, mcpTok)
	savedHA := GetHARuntime()
	savedPlatformAudit := PlatformAudit
	savedOOB := AgentSecretOOB
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		PlatformAudit = savedPlatformAudit
		AgentSecretOOB = savedOOB
	})

	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo})
	PlatformAudit = NewPlatformAuditLog(filepath.Join(t.TempDir(), "platform_audit.jsonl"))
	alice := seedIAMUserWithPerms(t, repo, "u-alice", "alice", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		targetCluster: {
			ClusterPermissions:   []string{"agent.chat"},
			NamespacePermissions: map[string][]string{"prod": {"secret.write"}},
		},
	})

	fc := k8sfake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "app-secret", Namespace: "prod"},
		Data:       map[string][]byte{"EXISTING": []byte("keep")},
	})
	oob := NewAgentSecretOOBStore()
	oob.clientFn = func(string) (kubernetes.Interface, error) { return fc, nil }
	AgentSecretOOB = oob

	svc := setupDualSidecarTestService(t, sc.URL, sidecarTok)
	svc.cfg.MCPToken = mcpTok
	svc.cfg.LLMRouterBaseURL = sc.MockBFF.URL
	svc.Runner = NewClaudeSidecarRunner(sc.URL, sidecarTok)
	sc.SvcPtr.Store(svc)

	prov, err := svc.Providers.Create(AgentProvider{
		Template:    AgentTemplateCustom,
		Name:        "MockOOB",
		APIProtocol: AgentAPIProtocolOpenAICompletions,
		BaseURL:     mockLLM.URL + "/v1",
		APIKey:      "sk-mock-oob",
		Models:      []AgentModel{{ID: "mock-model", Label: "Mock Model", ContextWindow: 128000, EffortLevels: []string{"low"}}},
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}

	sess := svc.Sessions.CreateWithMeta("u-alice", "OOB R3", "", targetCluster, "prod", "", "", "", "", "")
	execScope := BuildAgentExecutionScope(alice, targetCluster)
	execScope.AllowPlatformShell = false

	// 1. Stopped turn commit must fail with 0 K8s writes.
	stopTurn, err := Turns.Start(&AgentChatRequest{
		SessionID:      sess.ID,
		Message:        "STOPPED_TURN_PROBE",
		ProviderID:     prov.ID,
		ModelID:        "mock-model",
		OwnerUserID:    "u-alice",
		SourceCluster:  targetCluster,
		ExecutionScope: execScope,
	}, "OOB Stop")
	if err != nil {
		t.Fatalf("start stopTurn: %v", err)
	}
	stopTID := stopTurn.TurnID()
	_, stopSub, unsubStop := stopTurn.Subscribe()
	defer unsubStop()
	_ = waitForTurnEvent(t, stopSub, "tool_confirm_request", 15*time.Second)
	stopPrep, err := oob.PrepareSecretChange(context.Background(), alice, PrepareSecretChangeRequest{
		SessionID: sess.ID, TurnID: stopTID, ToolUseID: "call_oob_stop_1", Namespace: "prod", Name: "app-secret", Keys: []string{"API_KEY"},
	})
	if err != nil {
		t.Fatalf("PrepareSecretChange(stopTurn) failed: %v", err)
	}
	if stopPrep.Cluster != targetCluster {
		t.Fatalf("expected omitted cluster solidified to %q, got %q", targetCluster, stopPrep.Cluster)
	}
	if err := Turns.StopTurn(sess.ID, stopTID); err != nil {
		t.Fatalf("StopTurn failed: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !stopTurn.Done() && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := oob.CommitSecretChange(context.Background(), alice, stopPrep.TicketID, CommitSecretChangeRequest{
		TurnID: stopTID, Values: map[string]string{"API_KEY": secretVal},
	}); !errors.Is(err, ErrK8sOpsConflict) {
		t.Fatalf("expected ErrK8sOpsConflict committing on stopped turn, got %v", err)
	}
	secAfterStop, _ := fc.CoreV1().Secrets("prod").Get(context.Background(), "app-secret", metav1.GetOptions{})
	if _, wrote := secAfterStop.Data["API_KEY"]; wrote {
		t.Fatal("stopped turn commit unexpectedly wrote K8s Secret")
	}

	// 2. Legal turn: omitted cluster resolved from session, mismatched turn_id rejected with 0 writes, legal commit + confirm succeeds.
	turn, err := Turns.Start(&AgentChatRequest{
		SessionID:      sess.ID,
		Message:        "update secret API_KEY",
		ProviderID:     prov.ID,
		ModelID:        "mock-model",
		OwnerUserID:    "u-alice",
		SourceCluster:  targetCluster,
		ExecutionScope: execScope,
	}, "OOB Legal")
	if err != nil {
		t.Fatalf("start legal turn: %v", err)
	}
	tid := turn.TurnID()
	_, sub, unsub := turn.Subscribe()
	defer unsub()
	evReq := waitForTurnEvent(t, sub, "tool_confirm_request", 15*time.Second)

	prep, err := oob.PrepareSecretChange(context.Background(), alice, PrepareSecretChangeRequest{
		SessionID: sess.ID, TurnID: tid, ToolUseID: secretCallID, Namespace: "prod", Name: "app-secret", Keys: []string{"API_KEY"},
	})
	if err != nil {
		t.Fatalf("PrepareSecretChange(legal) failed: %v", err)
	}
	if prep.Cluster != targetCluster {
		t.Fatalf("expected omitted cluster solidified to %q, got %q", targetCluster, prep.Cluster)
	}
	if _, err := oob.CommitSecretChange(context.Background(), alice, prep.TicketID, CommitSecretChangeRequest{
		TurnID: "wrong-turn-id", Values: map[string]string{"API_KEY": secretVal},
	}); !errors.Is(err, ErrK8sOpsConflict) {
		t.Fatalf("expected ErrK8sOpsConflict for mismatched turn_id commit, got %v", err)
	}
	secAfterMismatch, _ := fc.CoreV1().Secrets("prod").Get(context.Background(), "app-secret", metav1.GetOptions{})
	if _, wrote := secAfterMismatch.Data["API_KEY"]; wrote {
		t.Fatal("mismatched turn_id commit unexpectedly wrote K8s Secret")
	}

	commitResp, err := oob.CommitSecretChange(context.Background(), alice, prep.TicketID, CommitSecretChangeRequest{
		TurnID: tid, Values: map[string]string{"API_KEY": secretVal},
	})
	if err != nil || !commitResp.Committed {
		t.Fatalf("legal CommitSecretChange failed: resp=%+v err=%v", commitResp, err)
	}
	if err := svc.ConfirmToolWithAnswersForActor(context.Background(), "u-alice", sess.ID, tid, secretCallID, "allow", secretVal, map[string]string{"ticket_id": prep.TicketID}); err != nil {
		t.Fatalf("ConfirmToolWithAnswersForActor(legal OOB) failed: %v", err)
	}
	_ = waitForTurnEvent(t, sub, "done", 15*time.Second)

	secFinal, _ := fc.CoreV1().Secrets("prod").Get(context.Background(), "app-secret", metav1.GetOptions{})
	if string(secFinal.Data["API_KEY"]) != secretVal {
		t.Fatalf("expected K8s Secret updated with API_KEY, got keys=%v", secFinal.Data)
	}

	// Zero plaintext sentinel checks across Sidecar logs, SSE, PlatformAudit, and Agent.Audit.
	if strings.Contains(sc.Logs.String(), secretVal) {
		t.Fatal("secret plaintext leaked into sidecar logs")
	}
	if strings.Contains(string(evReq.Data), secretVal) {
		t.Fatal("secret plaintext leaked into SSE tool_confirm_request")
	}
	backlog, _, u := turn.Subscribe()
	u()
	for _, ev := range backlog {
		if strings.Contains(string(ev.Data), secretVal) {
			t.Fatalf("secret plaintext leaked into SSE event %s", ev.Event)
		}
	}
	_, pAudits := PlatformAudit.List("", "POST", "Secret", 1, 20)
	pAuditBytes, _ := json.Marshal(pAudits)
	if strings.Contains(string(pAuditBytes), secretVal) {
		t.Fatal("secret plaintext leaked into PlatformAudit")
	}
	sAuditBytes, _ := json.Marshal(sc.Audits())
	if strings.Contains(string(sAuditBytes), secretVal) {
		t.Fatal("secret plaintext leaked into sidecar tool audit")
	}
}

func TestPiControlNonZeroPiDoneAndAllLateReconcile(t *testing.T) {
	s, router, p1ID, _ := setupUsageIntegrationService(t)
	tmp := t.TempDir()
	reports, err := NewAgentAlertReportStore(filepath.Join(tmp, "reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	rep, _, err := reports.Start("fp-r3-late", "2026-12-22T00:00:00Z", "LateAlert", "warning", map[string]string{"alertname": "LateAlert"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	schedStore, err := NewAgentScheduleStore(filepath.Join(tmp, "schedules.json"), filepath.Join(tmp, "runs.json"))
	if err != nil {
		t.Fatal(err)
	}
	sched, err := schedStore.CreateSchedule(AgentSchedule{Name: "LateSched", Prompt: "check", Cron: "0 9 * * *", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	run, err := schedStore.CreateRun(sched, "manual")
	if err != nil {
		t.Fatal(err)
	}

	sess := s.Sessions.CreateWithMeta("u-alice", "non-zero done all-late", "", "", "", "", p1ID, "P1", "m1", "")
	var capturedAcc *TurnUsageAccumulator
	var capturedTurnID string
	s.Runner = &stubUsageRunner{
		fn: func(_ context.Context, payload any, emit func(AgentSSEEvent) error) error {
			tok := extractTurnTokenFromPayload(t, payload)
			router.mu.RLock()
			entry := router.routes[tok]
			router.mu.RUnlock()
			capturedAcc = entry.UsageAcc
			capturedTurnID = entry.TurnID
			if err := emit(AgentSSEEvent{Event: "init", Data: json.RawMessage(`{"sdk_session_id":"pi:sess-r3-late"}`)}); err != nil {
				return err
			}
			// Non-zero provisional Pi done usage with 0 on-time router steps must NOT enter DB totals.
			return emit(AgentSSEEvent{Event: "done", Data: json.RawMessage(`{"usage":{"input_tokens":999,"output_tokens":888},"total_cost_usd":9.99}`)})
		},
	}

	ctx := WithExtraUsageReconciler(context.Background(), NewReportLateUsageReconciler(reports, rep.ID))
	ctx = WithExtraUsageReconciler(ctx, NewScheduleLateUsageReconciler(schedStore, run.ID))
	if err := s.Chat(ctx, &AgentChatRequest{
		SessionID:   sess.ID,
		Message:     "all-late",
		OwnerUserID: "u-alice",
		TurnID:      "turn-r3-all-late",
	}, func(string, json.RawMessage) {}); err != nil {
		t.Fatalf("Chat failed: %v", err)
	}

	// Immediately after done (before late step), DB totals must be 0 (not 999/888/9.99).
	if got := s.Sessions.Get(sess.ID); got.TotalInputTokens != 0 || got.TotalOutputTokens != 0 || got.TotalCostUSD != 0 {
		t.Fatalf("provisional Pi done usage leaked into session: %+v", got)
	}

	lateRec := TurnStepRecord{
		TurnID: capturedTurnID, LedgerID: "led-r3-1", StepKey: "step-r3-1", RoleKind: "main",
		InputTokens: 100, CacheReadTokens: 20, OutputTokens: 30, CostAmount: 0.5, CostCurrency: "USD",
		Inserted: true, Priced: true, Late: true,
	}
	capturedAcc.RecordStepResult(lateRec)
	capturedAcc.RecordStepResult(lateRec) // duplicate must be ignored

	gotSess := s.Sessions.Get(sess.ID)
	gotRep := reports.Get(rep.ID)
	gotRun := schedStore.GetRun(run.ID)
	if gotSess.TotalInputTokens != 120 || gotSess.TotalOutputTokens != 30 || !almostEqual(gotSess.TotalCostUSD, 0.5, 1e-9) {
		t.Fatalf("session totals = (%d,%d,%v), want (120,30,0.5)", gotSess.TotalInputTokens, gotSess.TotalOutputTokens, gotSess.TotalCostUSD)
	}
	if gotRep.InputTokens != 120 || gotRep.OutputTokens != 30 || !almostEqual(gotRep.CostUSD, 0.5, 1e-9) {
		t.Fatalf("report totals = (%d,%d,%v), want (120,30,0.5)", gotRep.InputTokens, gotRep.OutputTokens, gotRep.CostUSD)
	}
	if gotRun.InputTokens != 120 || gotRun.OutputTokens != 30 || !almostEqual(gotRun.CostUSD, 0.5, 1e-9) {
		t.Fatalf("schedule run totals = (%d,%d,%v), want (120,30,0.5)", gotRun.InputTokens, gotRun.OutputTokens, gotRun.CostUSD)
	}
}

func TestPiControlMainAndSubagentAuditCompositeID(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to run cross-process composite audit ID test")
	}
	const (
		sidecarTok = "r3-audit-sidecar-tok"
		mcpTok     = "r3-audit-mcp-tok"
	)
	var step atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		bodyStr := string(raw)
		switch {
		case strings.Contains(bodyStr, "SUBAGENT_UNIQUE_PROMPT_R3") && !strings.Contains(bodyStr, `"role":"tool"`):
			// Subagent stream reuses the exact same tool call ID "call_1".
			writeOpenAIToolCallSSE(w, "call_1", "mcp__kubea__list_active_alerts", `{}`)
		case step.Add(1) == 1:
			// Main stream invokes Agent tool with ID "call_1".
			writeOpenAIToolCallSSE(w, "call_1", "Agent", `{"subagent_type":"obs-investigator","description":"check alerts","prompt":"SUBAGENT_UNIQUE_PROMPT_R3"}`)
		default:
			writeOpenAITextSSE(w, "audit-done")
		}
	}))
	defer mockLLM.Close()

	sc := startR3PiSidecar(t, sidecarTok, mcpTok)
	svc := setupDualSidecarTestService(t, sc.URL, sidecarTok)
	svc.cfg.MCPToken = mcpTok
	svc.cfg.LLMRouterBaseURL = sc.MockBFF.URL
	svc.Runner = NewClaudeSidecarRunner(sc.URL, sidecarTok)
	sc.SvcPtr.Store(svc)

	prov, err := svc.Providers.Create(AgentProvider{
		Template: AgentTemplateCustom, Name: "MockAudit", APIProtocol: AgentAPIProtocolOpenAICompletions,
		BaseURL: mockLLM.URL + "/v1", APIKey: "sk-mock-audit",
		Models: []AgentModel{{ID: "mock-model", Label: "Mock Model", ContextWindow: 128000, EffortLevels: []string{"low"}}}, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sess := svc.Sessions.CreateWithOwner("u-alice", "Audit Composite", "", "", "", "", "")
	if err := svc.Chat(context.Background(), &AgentChatRequest{
		SessionID: sess.ID, Message: "run subagent", ProviderID: prov.ID, ModelID: "mock-model", OwnerUserID: "u-alice",
		ExecutionScope: &AgentExecutionScope{UserID: "u-alice", Actor: "u-alice", AllowedMCPTools: []string{"mcp__kubea__list_active_alerts"}},
	}, func(string, json.RawMessage) {}); err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	gotAudits := sc.Audits()
	var agentAudit, subAudit *AgentAuditEntry
	for i := range gotAudits {
		a := &gotAudits[i]
		if a.ToolName == "Agent" && a.ParentToolUseID == "" {
			agentAudit = a
		}
		if a.ToolName == "mcp__kubea__list_active_alerts" && a.ParentToolUseID == "call_1" {
			subAudit = a
		}
	}
	if agentAudit == nil || subAudit == nil {
		t.Fatalf("expected distinct Agent and subagent(parent=call_1) audits, got %+v", gotAudits)
	}
	if subAudit.AuditEventID == "" {
		t.Fatalf("expected non-empty composite AuditEventID on subagent audit, got %+v", subAudit)
	}
	if agentAudit.AuditEventID != "" && agentAudit.AuditEventID == subAudit.AuditEventID {
		t.Fatalf("main and subagent audits collided on AuditEventID %q", agentAudit.AuditEventID)
	}
}

func TestPiControlBoundMissingTranscriptReturnsHistoryNotFound(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to run cross-process history_not_found test")
	}
	sc := startR3PiSidecar(t, "r3-hist-tok", "r3-hist-mcp")
	svc := setupDualSidecarTestService(t, sc.URL, "r3-hist-tok")
	sc.SvcPtr.Store(svc)

	sess := svc.Sessions.CreateWithOwner("u-alice", "Missing Transcript", "", "", "", "", "")
	if err := svc.Sessions.touchAfterTurn(sess.ID, "pi:missing-transcript-r3", "", "", "", "", 0, 0, 0, nil); err != nil {
		t.Fatal(err)
	}
	_, err := svc.SessionMessagesAuthorized(context.Background(), sess.ID, SessionMessagesAuth{})
	var herrObj *SessionHistoryError
	if !errors.As(err, &herrObj) || herrObj.Code != "history_not_found" || herrObj.Status != http.StatusNotFound {
		t.Fatalf("expected SessionHistoryError(404 history_not_found), got %v", err)
	}
	notFoundPayload := json.RawMessage(`{"messages":[],"status":"not_found"}`)
	msgs, herr, _, status, _ := ExtractSessionMessagesDetails(notFoundPayload, true, false)
	if status != "not_found" || herr != "history_not_found" || string(msgs) != "[]" {
		t.Fatalf("expected not_found / history_not_found, got status=%q herr=%q msgs=%s", status, herr, string(msgs))
	}
	if _, herrUnbound, _, _, _ := ExtractSessionMessagesDetails(notFoundPayload, false, false); herrUnbound != "" {
		t.Fatalf("brand-new unbound session must allow empty not_found, got %q", herrUnbound)
	}
	if _, herrPreFlush, _, _, _ := ExtractSessionMessagesDetails(notFoundPayload, true, true); herrPreFlush != "" {
		t.Fatalf("active first turn pre-flush must allow empty not_found, got %q", herrPreFlush)
	}
}

func TestPiControlMissingExecutionScopeFailClosed(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to run cross-process missing execution_scope test")
	}
	const (
		sidecarTok = "r3-scope-tok"
		mcpTok     = "r3-scope-mcp"
	)
	var toolMu sync.Mutex
	var capturedToolNames []string
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		toolMu.Lock()
		for _, tool := range req.Tools {
			capturedToolNames = append(capturedToolNames, tool.Function.Name)
		}
		toolMu.Unlock()
		writeOpenAITextSSE(w, "scope-checked")
	}))
	defer mockLLM.Close()

	sc := startR3PiSidecar(t, sidecarTok, mcpTok)
	svc := setupDualSidecarTestService(t, sc.URL, sidecarTok)
	svc.cfg.MCPToken = mcpTok
	sc.SvcPtr.Store(svc)

	// Send direct POST /chat with NO execution_scope and non-Shell message.
	body, _ := json.Marshal(map[string]any{
		"session_id": "s-no-scope-r3",
		"turn_id":    "turn-no-scope-r3",
		"user_id":    "u-local",
		"message":    "diagnose pods",
		"credentials": map[string]any{
			"api_protocol": AgentAPIProtocolOpenAICompletions,
			"auth_style":   "api_key",
			"base_url":     mockLLM.URL + "/v1",
			"api_key":      "sk-test",
			"model":        "mock-model",
		},
	})
	req, _ := http.NewRequest(http.MethodPost, sc.URL+"/chat", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+sidecarTok)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST /chat failed: %v", err)
	}
	sseRaw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /chat status = %d body=%s, want 200", resp.StatusCode, string(sseRaw))
	}

	banned := map[string]bool{
		"Bash": true, "Write": true, "Edit": true, "MultiEdit": true, "NotebookEdit": true,
		"mcp__kubea__k8s_rollout_restart":       true,
		"mcp__kubea__k8s_prepare_secret_update": true,
		"mcp__kubea__host_exec":                 true,
	}
	toolMu.Lock()
	defer toolMu.Unlock()
	if len(capturedToolNames) == 0 {
		t.Fatalf("expected mockLLM to capture exposed tool names; sse=%s", string(sseRaw))
	}
	for _, name := range capturedToolNames {
		if banned[name] || strings.HasPrefix(name, "mcp__kubernetes__") {
			t.Fatalf("missing execution_scope leaked forbidden tool %q (all=%v)", name, capturedToolNames)
		}
	}
}
