package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

type cr01CapturedChat struct {
	TurnID         string `json:"turn_id"`
	SessionID      string `json:"session_id"`
	ExecutionScope struct {
		TurnID string `json:"turn_id"`
	} `json:"execution_scope"`
}

type cr01DeleteRecord struct {
	TurnID string
	Status int
	DoneAt time.Time
}

type cr01MockStatusRecorder struct {
	http.ResponseWriter
	status int
	onDone func(status int, doneAt time.Time)
	once   sync.Once
}

func (r *cr01MockStatusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *cr01MockStatusRecorder) Write(p []byte) (int, error) {
	r.once.Do(func() {
		if r.onDone != nil {
			r.onDone(r.status, time.Now())
		}
	})
	return r.ResponseWriter.Write(p)
}

func (r *cr01MockStatusRecorder) Flush() {
	if fl, ok := r.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func pickFreeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback: %v", err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func waitForSidecarHealth(t *testing.T, baseURL string, procErr <-chan error) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	client := &http.Client{Timeout: 500 * time.Millisecond}
	for time.Now().Before(deadline) {
		select {
		case err := <-procErr:
			t.Fatalf("sidecar exited before becoming healthy: %v", err)
		default:
		}
		resp, err := client.Get(baseURL + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("sidecar did not become healthy at %s within 20s", baseURL)
}

func sendDirectSidecarJSON(t *testing.T, method, rawURL, token string, payload any) (int, map[string]any) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal %s %s: %v", method, rawURL, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, rawURL, body)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, rawURL, err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do request %s %s: %v", method, rawURL, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func writeOpenAIToolCallSSE(w http.ResponseWriter, callID, toolName, argsJSON string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fl, _ := w.(http.Flusher)
	chunks := []string{
		fmt.Sprintf(`{"id":"chatcmpl-1","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%q,"arguments":""}}]},"finish_reason":null}]}`, callID, toolName),
		fmt.Sprintf(`{"id":"chatcmpl-1","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":%q}}]},"finish_reason":null}]}`, argsJSON),
		`{"id":"chatcmpl-1","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	}
	for _, c := range chunks {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
		if fl != nil {
			fl.Flush()
		}
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	if fl != nil {
		fl.Flush()
	}
}

func writeOpenAITextSSE(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fl, _ := w.(http.Flusher)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", fmt.Sprintf(`{"id":"chatcmpl-2","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, text))
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	if fl != nil {
		fl.Flush()
	}
}

func assertConfirmErrCode(t *testing.T, err error, wantStatus int, wantCode, label string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected HTTP %d %s, got nil", label, wantStatus, wantCode)
	}
	status, code, ok := ConfirmErrorHTTPStatus(err)
	if !ok || status != wantStatus || code != wantCode {
		t.Fatalf("%s: expected HTTP %d %s, got status=%d code=%q ok=%v err=%v", label, wantStatus, wantCode, status, code, ok, err)
	}
}

func assertSidecarHTTPErr(t *testing.T, err error, wantStatus int, wantSubstr, label string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected HTTP %d (%s), got nil", label, wantStatus, wantSubstr)
	}
	var scErr *SidecarHTTPError
	if errors.As(err, &scErr) {
		if scErr.StatusCode != wantStatus || !strings.Contains(scErr.Error(), wantSubstr) {
			t.Fatalf("%s: expected HTTP %d containing %q, got status=%d err=%v", label, wantStatus, wantSubstr, scErr.StatusCode, scErr)
		}
		return
	}
	status, code, ok := ConfirmErrorHTTPStatus(err)
	if ok && status == wantStatus && (code == wantSubstr || strings.Contains(err.Error(), wantSubstr)) {
		return
	}
	t.Fatalf("%s: expected HTTP %d containing %q, got %v", label, wantStatus, wantSubstr, err)
}

func waitForTurnEvent(t *testing.T, ch <-chan TurnEvent, eventName string, timeout time.Duration) TurnEvent {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var seen []string
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("event channel closed while waiting for %q; seen=%v", eventName, seen)
			}
			seen = append(seen, ev.Event+":"+string(ev.Data))
			if ev.Event == eventName {
				return ev
			}
		case <-timer.C:
			t.Fatalf("timed out after %s waiting for SSE event %q; seen=%v", timeout, eventName, seen)
		}
	}
}

func TestPiControlCrossProcessCR01(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to run cross-process Go -> Sidecar CR-01 control test")
	}

	tmpDir := t.TempDir()
	sidecarToken := "cr01-sidecar-token"
	mcpToken := "cr01-mcp-token"
	reusedToolUseID := "call_reused_cr01_1"
	askArgsJSON := `{"questions":[{"question":"Choose one?","header":"Confirm","options":[{"label":"Option A"},{"label":"Option B"}]}]}`

	var llmCalls atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		bodyStr := string(raw)
		n := llmCalls.Add(1)
		if strings.Contains(bodyStr, "The user responded:") && strings.Contains(bodyStr, "Option A") {
			writeOpenAITextSSE(w, "turn-b-ok")
			return
		}
		if strings.Contains(bodyStr, "TURN_A_START") || strings.Contains(bodyStr, "TURN_B_START") || n >= 1 {
			writeOpenAIToolCallSSE(w, reusedToolUseID, "AskUserQuestion", askArgsJSON)
			return
		}
		writeOpenAITextSSE(w, "fallback-ok")
	}))
	defer mockLLM.Close()

	var svcPtr atomic.Pointer[AgentService]
	var auditMu sync.Mutex
	var auditCount int
	mockBFF := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/agent/mcp":
			if s := svcPtr.Load(); s != nil {
				s.MCPHandler().ServeHTTP(w, r)
				return
			}
			http.Error(w, "not ready", http.StatusServiceUnavailable)
		case "/api/agent/internal/audit":
			auditMu.Lock()
			auditCount++
			auditMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			const routerPrefix = "/api/agent/internal/llm-router/"
			if strings.HasPrefix(r.URL.Path, routerPrefix) {
				if s := svcPtr.Load(); s != nil && s.LLMRouter != nil {
					tail := strings.TrimPrefix(r.URL.Path, routerPrefix)
					slash := strings.IndexByte(tail, '/')
					if slash > 0 {
						turnToken := tail[:slash]
						subPath := tail[slash:]
						s.LLMRouter.ServeHTTPProxy(w, r, turnToken, subPath)
						return
					}
				}
			}
			http.NotFound(w, r)
		}
	}))
	defer mockBFF.Close()

	port := pickFreeLoopbackPort(t)
	rawSidecarURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	sidecarLogs := &bytes.Buffer{}
	sidecarCmd := exec.Command("node", "--import", "tsx", "src/index.ts")
	sidecarCmd.Dir = filepath.Join("..", "agent-sidecar")
	sidecarCmd.Stdout = sidecarLogs
	sidecarCmd.Stderr = sidecarLogs
	sidecarCmd.Env = append(os.Environ(),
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
	if err := sidecarCmd.Start(); err != nil {
		t.Fatalf("start sidecar: %v", err)
	}
	procErr := make(chan error, 1)
	go func() {
		procErr <- sidecarCmd.Wait()
	}()
	t.Cleanup(func() {
		if sidecarCmd.Process != nil {
			_ = sidecarCmd.Process.Kill()
		}
		select {
		case <-procErr:
		case <-time.After(3 * time.Second):
		}
		if t.Failed() {
			t.Logf("sidecar logs:\n%s", sidecarLogs.String())
		}
	})
	waitForSidecarHealth(t, rawSidecarURL, procErr)

	targetURL, _ := url.Parse(rawSidecarURL)
	rp := httputil.NewSingleHostReverseProxy(targetURL)
	rp.FlushInterval = -1

	var proxyMu sync.Mutex
	var capturedChats []cr01CapturedChat
	var deleteRecords []cr01DeleteRecord
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/chat" {
			raw, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var capReq cr01CapturedChat
			if json.Unmarshal(raw, &capReq) == nil {
				proxyMu.Lock()
				capturedChats = append(capturedChats, capReq)
				proxyMu.Unlock()
			}
			rp.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/session/") {
			turnIDQuery := r.URL.Query().Get("turn_id")
			var recOnce sync.Once
			record := func(status int, doneAt time.Time) {
				recOnce.Do(func() {
					proxyMu.Lock()
					deleteRecords = append(deleteRecords, cr01DeleteRecord{
						TurnID: turnIDQuery,
						Status: status,
						DoneAt: doneAt,
					})
					proxyMu.Unlock()
				})
			}
			rec := &cr01MockStatusRecorder{ResponseWriter: w, status: http.StatusOK, onDone: record}
			rp.ServeHTTP(rec, r)
			record(rec.status, time.Now())
			return
		}
		rp.ServeHTTP(w, r)
	}))
	defer proxy.Close()

	svc := setupDualSidecarTestService(t, proxy.URL, sidecarToken)
	svc.cfg.MCPToken = mcpToken
	svc.cfg.LLMRouterBaseURL = mockBFF.URL
	svc.Runner = NewClaudeSidecarRunner(proxy.URL, sidecarToken)
	svcPtr.Store(svc)

	prov, err := svc.Providers.Create(AgentProvider{
		Template:    AgentTemplateCustom,
		Name:        "MockOpenAI",
		APIProtocol: AgentAPIProtocolOpenAICompletions,
		BaseURL:     mockLLM.URL + "/v1",
		APIKey:      "sk-mock-upstream",
		Models:      []AgentModel{{ID: "mock-model", Label: "Mock Model", ContextWindow: 128000, EffortLevels: []string{"low"}}},
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}

	sess := svc.Sessions.CreateWithOwner("u-alice", "CR-01 Session", "", "", "", "", "")
	alice := &store.Principal{User: store.UserSummary{ID: "u-alice"}}

	// --- Turn A: (a) turn_id parity, (b) confirm, (c) steer/follow_up, (d) stop ---
	turnA, err := Turns.Start(&AgentChatRequest{
		SessionID:   sess.ID,
		Message:     "TURN_A_START",
		ProviderID:  prov.ID,
		ModelID:     "mock-model",
		OwnerUserID: "u-alice",
	}, "CR-01 Turn A")
	if err != nil {
		t.Fatalf("start Turn A: %v", err)
	}
	turnAID := turnA.TurnID()
	_, subA, unsubA := turnA.Subscribe()
	defer unsubA()

	evConfirmA := waitForTurnEvent(t, subA, "tool_confirm_request", 15*time.Second)
	var confirmPayloadA struct {
		ToolUseID string `json:"tool_use_id"`
	}
	if err := json.Unmarshal(evConfirmA.Data, &confirmPayloadA); err != nil {
		t.Fatalf("unmarshal Turn A tool_confirm_request: %v", err)
	}
	if confirmPayloadA.ToolUseID != reusedToolUseID {
		t.Fatalf("Turn A tool_use_id = %q, want %q", confirmPayloadA.ToolUseID, reusedToolUseID)
	}

	// (a) Verify POST /chat carries identical top-level turn_id and execution_scope.turn_id.
	proxyMu.Lock()
	if len(capturedChats) != 1 {
		proxyMu.Unlock()
		t.Fatalf("expected 1 captured POST /chat, got %d", len(capturedChats))
	}
	chatA := capturedChats[0]
	proxyMu.Unlock()
	if chatA.TurnID != turnAID || chatA.ExecutionScope.TurnID != turnAID {
		t.Fatalf("(a) POST /chat turn_id mismatch: broker=%q top=%q scope=%q", turnAID, chatA.TurnID, chatA.ExecutionScope.TurnID)
	}

	// (b) Stale turn_id confirm rejected with 409 turn_mismatch on both Go and Sidecar HTTP.
	err = svc.ConfirmToolWithAnswersForActor(context.Background(), "u-alice", sess.ID, "stale-turn-id", reusedToolUseID, "allow", "", map[string]string{"Choose one?": "Option A"})
	assertConfirmErrCode(t, err, http.StatusConflict, "turn_mismatch", "(b) Go stale confirm")
	stCode, stBody := sendDirectSidecarJSON(t, http.MethodPost, proxy.URL+"/session/"+sess.ID+"/confirm", sidecarToken, map[string]any{
		"tool_use_id": reusedToolUseID,
		"turn_id":     "stale-turn-id",
		"decision":    "allow",
	})
	if stCode != http.StatusConflict || stBody["error"] != "turn_mismatch" {
		t.Fatalf("(b) direct Sidecar stale confirm = %d %v, want 409 turn_mismatch", stCode, stBody)
	}

	// (c) Stale steer & follow_up rejected with 409 turn_mismatch; matching steer & follow_up succeed.
	err = svc.SteerChat(WithTargetTurnID(context.Background(), "stale-turn-id"), alice, sess.ID, "stale steer", AgentSteerModeSteer)
	assertSidecarHTTPErr(t, err, http.StatusConflict, "turn_mismatch", "(c) stale steer")
	err = svc.SteerChat(WithTargetTurnID(context.Background(), "stale-turn-id"), alice, sess.ID, "stale follow", AgentSteerModeFollowUp)
	assertSidecarHTTPErr(t, err, http.StatusConflict, "turn_mismatch", "(c) stale follow_up")

	if err := svc.SteerChat(WithTargetTurnID(context.Background(), turnAID), alice, sess.ID, "steer-msg-a", AgentSteerModeSteer); err != nil {
		t.Fatalf("(c) matching steer failed: %v", err)
	}
	evQ1 := waitForTurnEvent(t, subA, "queue_update", 5*time.Second)
	if !strings.Contains(string(evQ1.Data), "steer-msg-a") {
		t.Fatalf("(c) expected queue_update containing steer-msg-a, got %s", string(evQ1.Data))
	}
	if err := svc.SteerChat(WithTargetTurnID(context.Background(), turnAID), alice, sess.ID, "follow-msg-a", AgentSteerModeFollowUp); err != nil {
		t.Fatalf("(c) matching follow_up failed: %v", err)
	}
	evQ2 := waitForTurnEvent(t, subA, "queue_update", 5*time.Second)
	if !strings.Contains(string(evQ2.Data), "follow-msg-a") {
		t.Fatalf("(c) expected queue_update containing follow-msg-a, got %s", string(evQ2.Data))
	}

	// (d) Stale stop rejected with 409 turn_mismatch without killing Turn A.
	err = Turns.StopTurn(sess.ID, "stale-turn-id")
	assertConfirmErrCode(t, err, http.StatusConflict, "turn_mismatch", "(d) Go stale stop")
	stCode, stBody = sendDirectSidecarJSON(t, http.MethodDelete, proxy.URL+"/session/"+sess.ID+"?turn_id=stale-turn-id", sidecarToken, nil)
	if stCode != http.StatusConflict || stBody["error"] != "turn_mismatch" {
		t.Fatalf("(d) direct Sidecar stale stop = %d %v, want 409 turn_mismatch", stCode, stBody)
	}
	if turnA.Done() {
		t.Fatalf("(d) Turn A should still be running after stale stop requests")
	}

	// Matching stop terminates named Sidecar turn before emitting stopped.
	if err := Turns.StopTurn(sess.ID, turnAID); err != nil {
		t.Fatalf("(d) matching StopTurn failed: %v", err)
	}
	evStopped := waitForTurnEvent(t, subA, "stopped", 10*time.Second)
	stoppedAt := time.Now()
	var stoppedPayload struct {
		TurnID string `json:"turn_id"`
	}
	_ = json.Unmarshal(evStopped.Data, &stoppedPayload)
	if stoppedPayload.TurnID != turnAID {
		t.Fatalf("(d) stopped event turn_id = %q, want %q", stoppedPayload.TurnID, turnAID)
	}
	proxyMu.Lock()
	var matchedDelete *cr01DeleteRecord
	for i := range deleteRecords {
		if deleteRecords[i].TurnID == turnAID && deleteRecords[i].Status == http.StatusOK {
			rec := deleteRecords[i]
			matchedDelete = &rec
		}
	}
	proxyMu.Unlock()
	if matchedDelete == nil {
		t.Fatalf("(d) expected Sidecar DELETE /session/%s?turn_id=%s -> 200 before stopped, records=%+v", sess.ID, turnAID, deleteRecords)
	}
	if matchedDelete.DoneAt.After(stoppedAt) {
		t.Fatalf("(d) Sidecar DELETE completed (%v) after stopped event (%v)", matchedDelete.DoneAt, stoppedAt)
	}

	// Wait for Turn A to fully settle before starting Turn B.
	deadline := time.Now().Add(10 * time.Second)
	for !turnA.Done() && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if !turnA.Done() {
		t.Fatalf("(d) Turn A did not finish after StopTurn")
	}

	// --- Turn B: (e) delayed Turn A requests with reused tool_use_id ---
	turnB, err := Turns.Start(&AgentChatRequest{
		SessionID:   sess.ID,
		Message:     "TURN_B_START",
		ProviderID:  prov.ID,
		ModelID:     "mock-model",
		OwnerUserID: "u-alice",
	}, "CR-01 Turn B")
	if err != nil {
		t.Fatalf("start Turn B: %v", err)
	}
	turnBID := turnB.TurnID()
	if turnBID == turnAID {
		t.Fatalf("expected Turn B to receive a distinct turn_id, got %q", turnBID)
	}
	_, subB, unsubB := turnB.Subscribe()
	defer unsubB()

	evConfirmB := waitForTurnEvent(t, subB, "tool_confirm_request", 15*time.Second)
	var confirmPayloadB struct {
		ToolUseID string `json:"tool_use_id"`
	}
	if err := json.Unmarshal(evConfirmB.Data, &confirmPayloadB); err != nil {
		t.Fatalf("unmarshal Turn B tool_confirm_request: %v", err)
	}
	if confirmPayloadB.ToolUseID != reusedToolUseID {
		t.Fatalf("Turn B tool_use_id = %q, want reused %q", confirmPayloadB.ToolUseID, reusedToolUseID)
	}

	// (a) Verify Turn B POST /chat parity as well.
	proxyMu.Lock()
	chatB := capturedChats[len(capturedChats)-1]
	proxyMu.Unlock()
	if chatB.TurnID != turnBID || chatB.ExecutionScope.TurnID != turnBID {
		t.Fatalf("(a) Turn B POST /chat turn_id mismatch: broker=%q top=%q scope=%q", turnBID, chatB.TurnID, chatB.ExecutionScope.TurnID)
	}

	// (b0) Missing turn_id rejected with 400 turn_id_required on Go and Sidecar HTTP without disturbing Turn B.
	assertConfirmErrCode(t, svc.ConfirmToolWithAnswersForActor(context.Background(), "u-alice", sess.ID, "", reusedToolUseID, "deny", "missing", nil), http.StatusBadRequest, "turn_id_required", "(b0) Go missing turn_id confirm")
	assertConfirmErrCode(t, svc.SteerChat(context.Background(), alice, sess.ID, "missing steer", AgentSteerModeSteer), http.StatusBadRequest, "turn_id_required", "(b0) Go missing turn_id steer")
	assertConfirmErrCode(t, svc.SteerChat(context.Background(), alice, sess.ID, "missing follow", AgentSteerModeFollowUp), http.StatusBadRequest, "turn_id_required", "(b0) Go missing turn_id follow_up")
	assertConfirmErrCode(t, Turns.StopTurn(sess.ID, ""), http.StatusBadRequest, "turn_id_required", "(b0) Go missing turn_id stop")

	stCode, stBody = sendDirectSidecarJSON(t, http.MethodPost, proxy.URL+"/session/"+sess.ID+"/confirm", sidecarToken, map[string]any{
		"tool_use_id": reusedToolUseID,
		"decision":    "deny",
	})
	if stCode != http.StatusBadRequest || stBody["error"] != "turn_id_required" {
		t.Fatalf("(b0) direct Sidecar missing turn_id confirm = %d %v, want 400 turn_id_required", stCode, stBody)
	}
	stCode, stBody = sendDirectSidecarJSON(t, http.MethodPost, proxy.URL+"/session/"+sess.ID+"/steer", sidecarToken, map[string]any{
		"message": "missing turn steer",
		"mode":    "steer",
	})
	if stCode != http.StatusBadRequest || stBody["error"] != "turn_id_required" {
		t.Fatalf("(b0) direct Sidecar missing turn_id steer = %d %v, want 400 turn_id_required", stCode, stBody)
	}
	stCode, stBody = sendDirectSidecarJSON(t, http.MethodPost, proxy.URL+"/session/"+sess.ID+"/steer", sidecarToken, map[string]any{
		"message": "missing turn follow_up",
		"mode":    "follow_up",
	})
	if stCode != http.StatusBadRequest || stBody["error"] != "turn_id_required" {
		t.Fatalf("(b0) direct Sidecar missing turn_id follow_up = %d %v, want 400 turn_id_required", stCode, stBody)
	}
	stCode, stBody = sendDirectSidecarJSON(t, http.MethodDelete, proxy.URL+"/session/"+sess.ID, sidecarToken, nil)
	if stCode != http.StatusBadRequest || stBody["error"] != "turn_id_required" {
		t.Fatalf("(b0) direct Sidecar missing turn_id stop = %d %v, want 400 turn_id_required", stCode, stBody)
	}
	if turnB.Done() {
		t.Fatalf("(b0) Turn B was disturbed by missing turn_id requests")
	}

	// (e) Delayed Turn A confirm / steer / stop (Go + direct Sidecar) all rejected cleanly without disturbing Turn B.
	err = svc.ConfirmToolWithAnswersForActor(context.Background(), "u-alice", sess.ID, turnAID, reusedToolUseID, "deny", "late turn A", nil)
	assertConfirmErrCode(t, err, http.StatusConflict, "turn_mismatch", "(e) delayed Turn A Go confirm")
	stCode, stBody = sendDirectSidecarJSON(t, http.MethodPost, proxy.URL+"/session/"+sess.ID+"/confirm", sidecarToken, map[string]any{
		"tool_use_id": reusedToolUseID,
		"turn_id":     turnAID,
		"decision":    "deny",
	})
	if stCode != http.StatusConflict || stBody["error"] != "turn_mismatch" {
		t.Fatalf("(e) delayed Turn A Sidecar confirm = %d %v, want 409 turn_mismatch", stCode, stBody)
	}
	err = svc.SteerChat(WithTargetTurnID(context.Background(), turnAID), alice, sess.ID, "late turn A steer", AgentSteerModeSteer)
	assertSidecarHTTPErr(t, err, http.StatusConflict, "turn_mismatch", "(e) delayed Turn A Go steer")
	err = Turns.StopTurn(sess.ID, turnAID)
	assertConfirmErrCode(t, err, http.StatusConflict, "turn_mismatch", "(e) delayed Turn A Go stop")
	stCode, stBody = sendDirectSidecarJSON(t, http.MethodDelete, proxy.URL+"/session/"+sess.ID+"?turn_id="+url.QueryEscape(turnAID), sidecarToken, nil)
	if stCode != http.StatusConflict || stBody["error"] != "turn_mismatch" {
		t.Fatalf("(e) delayed Turn A Sidecar stop = %d %v, want 409 turn_mismatch", stCode, stBody)
	}
	if turnB.Done() {
		t.Fatalf("(e) Turn B was disturbed by delayed Turn A requests")
	}

	// Matching confirm for Turn B succeeds and completes Turn B cleanly.
	if err := svc.ConfirmToolWithAnswersForActor(context.Background(), "u-alice", sess.ID, turnBID, reusedToolUseID, "allow", "", map[string]string{"Choose one?": "Option A"}); err != nil {
		t.Fatalf("(b)/(e) matching Turn B confirm failed: %v", err)
	}
	var turnBText strings.Builder
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
waitDoneB:
	for {
		select {
		case ev, ok := <-subB:
			if !ok {
				t.Fatalf("Turn B event channel closed before done")
			}
			if ev.Event == "message_delta" {
				var d struct {
					Text string `json:"text"`
				}
				if json.Unmarshal(ev.Data, &d) == nil {
					turnBText.WriteString(d.Text)
				}
			}
			if ev.Event == "done" {
				break waitDoneB
			}
			if ev.Event == "error" || ev.Event == "stopped" {
				t.Fatalf("Turn B terminated unexpectedly with %s: %s", ev.Event, string(ev.Data))
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for Turn B done")
		}
	}
	if !strings.Contains(turnBText.String(), "turn-b-ok") {
		t.Fatalf("Turn B reply = %q, want substring %q", turnBText.String(), "turn-b-ok")
	}
}

// (f) Verify agent_chat.go RegisterLateReconciler wiring reconciles a late step arriving after CloseAndWait idempotently.
func TestPiControlLateReconcilerIdempotent(t *testing.T) {
	s, router, p1ID, _ := setupUsageIntegrationService(t)
	sess := s.Sessions.CreateWithMeta("u-alice", "late reconcile", "", "", "", "", p1ID, "P1", "m1", "")

	var capturedAcc *TurnUsageAccumulator
	var capturedTurnID string
	s.Runner = &stubUsageRunner{
		fn: func(_ context.Context, payload any, emit func(AgentSSEEvent) error) error {
			tok := extractTurnTokenFromPayload(t, payload)
			router.mu.RLock()
			entry := router.routes[tok]
			router.mu.RUnlock()
			if entry == nil || entry.UsageAcc == nil {
				t.Fatal("expected UsageAcc on LLMRouteEntry")
			}
			capturedAcc = entry.UsageAcc
			capturedTurnID = entry.TurnID
			if err := emit(AgentSSEEvent{Event: "init", Data: json.RawMessage(`{"sdk_session_id":"pi:sess-late-1"}`)}); err != nil {
				return err
			}
			return emit(AgentSSEEvent{Event: "done", Data: json.RawMessage(`{"usage":{"input_tokens":0,"output_tokens":0},"total_cost_usd":0}`)})
		},
	}

	if err := s.Chat(context.Background(), &AgentChatRequest{
		SessionID:   sess.ID,
		Message:     "trigger late reconciliation",
		OwnerUserID: "u-alice",
		TurnID:      "turn-late-reconcile-1",
	}, func(string, json.RawMessage) {}); err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if capturedAcc == nil || capturedTurnID == "" {
		t.Fatalf("expected captured UsageAcc and TurnID")
	}

	lateRec := TurnStepRecord{
		TurnID:          capturedTurnID,
		LedgerID:        "ledger-late-001",
		StepKey:         "step-late-001",
		RoleKind:        "main",
		InputTokens:     120,
		CacheReadTokens: 30,
		OutputTokens:    40,
		CostAmount:      0.25,
		CostCurrency:    "USD",
		Inserted:        true,
		Priced:          true,
		Late:            true,
	}
	// First late arrival after CloseAndWait must reconcile into AgentSessionStore.
	capturedAcc.RecordStepResult(lateRec)
	// Duplicate delivery of the same (turnID, ledgerID) must be a no-op.
	capturedAcc.RecordStepResult(lateRec)

	updated := s.Sessions.Get(sess.ID)
	if updated == nil {
		t.Fatal("session disappeared")
	}
	if updated.TotalInputTokens != 150 || updated.TotalOutputTokens != 40 || !almostEqual(updated.TotalCostUSD, 0.25, 1e-9) {
		t.Fatalf("late reconciliation totals = (in=%d out=%d cost=%v), want (150, 40, 0.25)",
			updated.TotalInputTokens, updated.TotalOutputTokens, updated.TotalCostUSD)
	}
	if snap := capturedAcc.Snapshot(); !snap.Incomplete || snap.LateSteps < 1 {
		t.Fatalf("expected snapshot marked incomplete with late step, got %+v", snap)
	}
}
