package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

func TestC1_AllowLegacyRootRequiresVerifiedAuthAndMetadata(t *testing.T) {
	var mu sync.Mutex
	var gotQueries []string
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotQueries = append(gotQueries, r.URL.RawQuery)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"messages":[]}`))
	}))
	defer sidecar.Close()

	svc := setupDualSidecarTestService(t, sidecar.URL, "sec-tok")
	legacyUUID := "550e8400-e29b-41d4-a716-446655440000"

	personal := svc.Sessions.CreateWithOwner("u-alice", "Legacy Alice", "", "", "", "", "")
	_ = svc.Sessions.TouchAfterTurn(personal.ID, legacyUUID, "p1", "P1", "m1", "high", 1, 1, 0)

	piSess := svc.Sessions.CreateWithOwner("u-alice", "Pi Alice", "", "", "", "", "")
	_ = svc.Sessions.TouchAfterTurn(piSess.ID, "pi:abc-123", "p1", "P1", "m1", "high", 1, 1, 0)

	sysSess := svc.Sessions.CreateWithMeta("system:investigate", "Sys Inv", AgentSessionKindInvestigate, "TST-1", "prod", "alert-1", "", "", "", "")
	_ = svc.Sessions.TouchAfterTurn(sysSess.ID, legacyUUID, "p1", "P1", "m1", "high", 1, 1, 0)

	alice := &store.Principal{User: store.UserSummary{ID: "u-alice"}}
	bob := &store.Principal{User: store.UserSummary{ID: "u-bob"}}

	cases := []struct {
		name string
		sid  string
		auth SessionMessagesAuth
		want bool
	}{
		{"nil principal fail-closed", personal.ID, SessionMessagesAuth{}, false},
		{"non-owner bob denied", personal.ID, SessionMessagesAuth{Principal: bob}, false},
		{"owner alice legacy UUID allowed", personal.ID, SessionMessagesAuth{Principal: alice}, true},
		{"pi session never sets allow_legacy_root", piSess.ID, SessionMessagesAuth{Principal: alice}, false},
		{"fork_parent_context on personal session denied", personal.ID, SessionMessagesAuth{InternalPurpose: "fork_parent_context"}, false},
		{"fork_parent_context on system session allowed", sysSess.ID, SessionMessagesAuth{InternalPurpose: "fork_parent_context"}, true},
		{"title_backfill on human session with owner allowed", personal.ID, SessionMessagesAuth{InternalPurpose: "title_backfill"}, true},
		{"title_backfill on system session denied", sysSess.ID, SessionMessagesAuth{InternalPurpose: "title_backfill"}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			gotQueries = nil
			mu.Unlock()
			if _, err := svc.SessionMessagesAuthorized(context.Background(), tc.sid, tc.auth); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			mu.Lock()
			q := ""
			if len(gotQueries) > 0 {
				q = gotQueries[len(gotQueries)-1]
			}
			mu.Unlock()
			has := strings.Contains(q, "allow_legacy_root=1")
			if has != tc.want {
				t.Fatalf("allow_legacy_root=%v, want %v (query=%q)", has, tc.want, q)
			}
		})
	}
}

func TestC2_PendingToolNames_OOBPreRelayAndAskUserEmptyJSON(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	svc := setupDualSidecarTestService(t, "http://127.0.0.1:19192", "sec-tok")
	SetHARuntime(&HARuntime{Redis: rs})
	Turns.ensureCtrlSubscriber()
	time.Sleep(40 * time.Millisecond)

	// Fake K8s client for OOB prepare + commit
	oob := NewAgentSecretOOBStore()
	fc := k8sfake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "app-sec", Namespace: "prod"},
		Data:       map[string][]byte{"K": []byte("old")},
	})
	oob.clientFn = func(string) (kubernetes.Interface, error) { return fc, nil }
	prevOOB := AgentSecretOOB
	AgentSecretOOB = oob
	t.Cleanup(func() { AgentSecretOOB = prevOOB })

	sess := svc.Sessions.CreateWithOwner("u-alice", "OOB Test", "", "TST-1", "", "", "")
	alice := &store.Principal{User: store.UserSummary{ID: "u-alice", Username: "alice"}, IsSuperAdmin: true}

	// Register live turn with Secret OOB and AskUserQuestion pending entries
	turn := &LiveTurn{
		sessionID:      sess.ID,
		turnID:         "turn-oob-1",
		defaultCluster: "TST-1",
		ownerUserID:    "u-alice",
		startedAt:      time.Now(),
		subs:           map[int]chan TurnEvent{},
		pending:        map[string]string{},
		broker:         Turns,
	}
	turn.trackPending("tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-secret","name":"mcp__kubea__k8s_prepare_secret_update","input":{"cluster":"TST-1","namespace":"prod","name":"app-sec"}}`))
	turn.trackPending("tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-ask","name":"AskUserQuestion"}`))
	turn.trackPending("tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-bash","name":"Bash"}`))
	Turns.mu.Lock()
	Turns.turns[sess.ID] = turn
	Turns.mu.Unlock()
	_ = mr.Set(store.RedisKeyAgentTurnActive(sess.ID), "turn-oob-1")

	// Verify additive redisTurnMeta compatibility
	meta := turn.buildRedisMetaLocked(1)
	Turns.saveRemoteTurnMeta(sess.ID, meta)
	if meta.PendingToolNames["tu-secret"] != "mcp__kubea__k8s_prepare_secret_update" {
		t.Fatalf("expected PendingToolNames populated, got %+v", meta.PendingToolNames)
	}
	if len(meta.PendingTools) != 3 {
		t.Fatalf("expected legacy PendingTools kept, got %+v", meta.PendingTools)
	}
	legacyMeta := redisTurnMeta{PendingTools: []string{"tu-old"}}
	restored := restorePendingToolNames(legacyMeta)
	if _, ok := restored["tu-old"]; !ok {
		t.Fatalf("expected legacy PendingTools restored, got %+v", restored)
	}

	// 1. Secret OOB rejects extra keys, missing ticket, fake ticket, wrong user/session/tool
	if _, _, _, err := Turns.ValidateConfirmForTurn(context.Background(), "u-alice", sess.ID, "turn-oob-1", "tu-secret", "allow", "", map[string]string{"ticket_id": "oob-fake", "extra": "secret-sentinel"}); err == nil {
		t.Fatal("expected extra key rejected")
	} else if st, _, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusBadRequest {
		t.Fatalf("expected 400, got ok=%v st=%d err=%v", ok, st, err)
	}
	if _, _, _, err := Turns.ValidateConfirmForTurn(context.Background(), "u-alice", sess.ID, "turn-oob-1", "tu-secret", "allow", "", map[string]string{"ticket_id": "oob-fake"}); err == nil {
		t.Fatal("expected fake/uncommitted ticket rejected")
	}
	if _, _, _, err := Turns.ValidateConfirmForTurn(context.Background(), "u-alice", sess.ID, "turn-oob-1", "tu-secret", "allow", "", nil); err == nil {
		t.Fatal("expected missing ticket rejected")
	}

	// Prepare + commit valid receipt bound to sess.ID + turn-oob-1 + tu-secret
	prep, err := oob.PrepareSecretChange(context.Background(), alice, PrepareSecretChangeRequest{
		SessionID: sess.ID, TurnID: "turn-oob-1", ToolUseID: "tu-secret", Cluster: "TST-1", Namespace: "prod", Name: "app-sec", Keys: []string{"K"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oob.CommitSecretChange(context.Background(), alice, prep.TicketID, CommitSecretChangeRequest{TurnID: "turn-oob-1", Values: map[string]string{"K": "new-val"}}); err != nil {
		t.Fatal(err)
	}

	// Wrong user rejected (403)
	if _, _, _, err := Turns.ValidateConfirmForTurn(context.Background(), "u-bob", sess.ID, "turn-oob-1", "tu-secret", "allow", "", map[string]string{"ticket_id": prep.TicketID}); err == nil {
		t.Fatal("expected wrong user rejected")
	} else if st, _, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong user, got st=%d err=%v", st, err)
	}

	// Valid user/session/tool passes NON-CONSUMINGLY
	_, filtered, _, err := Turns.ValidateConfirmForTurn(context.Background(), "u-alice", sess.ID, "turn-oob-1", "tu-secret", "allow", "ok\nline", map[string]string{"ticket_id": prep.TicketID})
	if err != nil || filtered["ticket_id"] != prep.TicketID {
		t.Fatalf("expected valid ticket verified non-consumingly, got err=%v filtered=%+v", err, filtered)
	}

	// Receipt still exists for atomic MCP consumption with strict session/turn/tool binding
	if _, err := oob.ConsumeReceiptBound(context.Background(), prep.TicketID, "u-alice", sess.ID, "turn-other", "tu-secret", "TST-1", "prod", "app-sec"); err == nil {
		t.Fatal("expected ConsumeReceiptBound to reject wrong turn_id")
	}
	if _, err := oob.ConsumeReceiptBound(context.Background(), prep.TicketID, "u-alice", sess.ID, "turn-oob-1", "tu-other", "TST-1", "prod", "app-sec"); err == nil {
		t.Fatal("expected ConsumeReceiptBound to reject wrong tool_use_id")
	}
	if _, err := oob.ConsumeReceiptBound(context.Background(), prep.TicketID, "u-alice", sess.ID, "turn-oob-1", "tu-secret", "TST-1", "prod", "app-sec"); err != nil {
		t.Fatalf("expected ConsumeReceiptBound to succeed for exact binding: %v", err)
	}
	if _, err := oob.ConsumeReceiptBound(context.Background(), prep.TicketID, "u-alice", sess.ID, "turn-oob-1", "tu-secret", "TST-1", "prod", "app-sec"); err == nil {
		t.Fatal("expected replay rejected")
	}

	// Regular tool rejects extra answers (400)
	if _, _, _, err := Turns.ValidateConfirmForTurn(context.Background(), "u-alice", sess.ID, "turn-oob-1", "tu-bash", "allow", "", map[string]string{"x": "y"}); err == nil {
		t.Fatal("expected regular tool to reject answers")
	}
	// Unknown pending tool identity (legacy R0 metadata lacking tool name) MUST ALWAYS fail closed
	turn.mu.Lock()
	turn.pending["tu-unknown"] = ""
	Turns.saveRemoteTurnMeta(sess.ID, turn.buildRedisMetaLocked(2))
	turn.mu.Unlock()
	if _, _, _, err := Turns.ValidateConfirmForTurn(context.Background(), "u-alice", sess.ID, "turn-oob-1", "tu-unknown", "allow", "", map[string]string{"password": "leak"}); err == nil {
		t.Fatal("expected unknown pending tool identity to reject non-empty answers")
	} else if st, code, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusConflict || code != "confirm_tool_unknown" {
		t.Fatalf("expected 409 confirm_tool_unknown, got ok=%v st=%d code=%q err=%v", ok, st, code, err)
	}
	if _, _, _, err := Turns.ValidateConfirmForTurn(context.Background(), "u-alice", sess.ID, "turn-oob-1", "tu-unknown", "allow", "", map[string]string{}); err == nil {
		t.Fatal("expected unknown pending tool identity to fail closed even for empty {}")
	} else if st, code, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusConflict || code != "confirm_tool_unknown" {
		t.Fatalf("expected 409 confirm_tool_unknown for empty {}, got ok=%v st=%d code=%q err=%v", ok, st, code, err)
	}
	if _, _, _, err := Turns.ValidateConfirmForTurn(context.Background(), "u-alice", "s-no-turn", "turn-oob-1", "tu-secret", "allow", "", map[string]string{}); err == nil {
		t.Fatal("expected missing active turn to fail closed")
	} else if st, code, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusConflict || code != "confirm_no_active_turn" {
		t.Fatalf("expected 409 confirm_no_active_turn, got ok=%v st=%d code=%q err=%v", ok, st, code, err)
	}
	// Secret OOB deny MUST replace free-text reason with fixed safe constant
	cleanReason, denyAns, _, err := Turns.ValidateConfirmForTurn(context.Background(), "u-alice", sess.ID, "turn-oob-1", "tu-secret", "deny", "SECRET-SENTINEL\r\nway", map[string]string{"secret": "sentinel"})
	if err != nil || denyAns != nil || cleanReason != secretOOBSafeReasonDeny || strings.Contains(cleanReason, "SENTINEL") {
		t.Fatalf("expected Secret OOB deny to strip answers and use fixed safe reason, got reason=%q ans=%+v err=%v", cleanReason, denyAns, err)
	}

	// AskUserQuestion explicit {} MUST survive Redis JSON round-trip
	cmd := redisCtrlCommand{Kind: "confirm_tool", SessionID: sess.ID, TurnID: "turn-oob-1", ToolUseID: "tu-ask", Decision: "allow", Answers: map[string]string{}}
	raw, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"answers":{}`) {
		t.Fatalf("expected answers:{} preserved in Redis JSON, got %s", string(raw))
	}
	var decoded redisCtrlCommand
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Answers == nil || len(decoded.Answers) != 0 {
		t.Fatalf("expected non-nil empty Answers after Redis JSON decode, got %#v", decoded.Answers)
	}
	var nilCmd redisCtrlCommand
	nilRaw, _ := json.Marshal(nilCmd)
	var nilDecoded redisCtrlCommand
	_ = json.Unmarshal(nilRaw, &nilDecoded)
	if nilDecoded.Answers != nil {
		t.Fatalf("expected nil Answers preserved as nil, got %#v", nilDecoded.Answers)
	}
}

func TestH2_SessionMessagesLimitOverflowAndMetadata(t *testing.T) {
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bytes.Repeat([]byte("a"), maxSessionMessagesResponseBytes+10))
	}))
	defer sidecar.Close()

	svc := setupDualSidecarTestService(t, sidecar.URL, "sec-tok")
	sess := svc.Sessions.CreateWithOwner("u-alice", "Huge History", "", "", "", "", "")
	_ = svc.Sessions.TouchAfterTurn(sess.ID, "pi:huge-1", "p1", "P1", "m1", "high", 1, 1, 0)

	_, err := svc.SessionMessagesAuthorized(context.Background(), sess.ID, SessionMessagesAuth{
		Principal: &store.Principal{User: store.UserSummary{ID: "u-alice"}},
	})
	var herr *SessionHistoryError
	if !errors.As(err, &herr) || !herr.Truncated || herr.Code != "history_too_large" {
		t.Fatalf("expected history_too_large truncated error, got %v", err)
	}

	_, hErr, trunc := ExtractSessionMessagesMeta(json.RawMessage(`{invalid`))
	if hErr == "" || !strings.Contains(hErr, "invalid_history_payload") || trunc {
		t.Fatalf("expected invalid_history_payload error, got err=%q trunc=%v", hErr, trunc)
	}
	_, hErr2, trunc2 := ExtractSessionMessagesMeta(json.RawMessage(`{"messages":[],"status":"truncated","truncated":true}`))
	if hErr2 == "" || !trunc2 {
		t.Fatalf("expected truncated error propagated, got err=%q trunc=%v", hErr2, trunc2)
	}

	// Shell-only session (empty SdkSessionID) must NOT mask non-200/unreachable errors and must sanitize raw body text
	rawHTMLSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`<html><script>alert(1)</script>secret-stacktrace</html>`))
	}))
	defer rawHTMLSrv.Close()
	svcHTML := setupDualSidecarTestService(t, rawHTMLSrv.URL, "sec-tok")
	shellSess := svcHTML.Sessions.CreateWithOwner("u-alice", "Shell Only", "", "", "", "", "")
	_, err = svcHTML.SessionMessagesAuthorized(context.Background(), shellSess.ID, SessionMessagesAuth{
		Principal: &store.Principal{User: store.UserSummary{ID: "u-alice"}},
	})
	herr = nil
	if !errors.As(err, &herr) || herr.Code != "history_http_error" || herr.Status != http.StatusBadGateway {
		t.Fatalf("expected shell-only non-200 to return SessionHistoryError, got %v", err)
	}
	if strings.Contains(herr.Message, "secret-stacktrace") || strings.Contains(herr.Message, "<script>") {
		t.Fatalf("raw non-JSON sidecar body leaked into SessionHistoryError.Message: %q", herr.Message)
	}

	jsonErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"workspace_denied\nline2"}`))
	}))
	defer jsonErrSrv.Close()
	svcJSON := setupDualSidecarTestService(t, jsonErrSrv.URL, "sec-tok")
	shellSess2 := svcJSON.Sessions.CreateWithOwner("u-alice", "Shell Only 2", "", "", "", "", "")
	_, err = svcJSON.SessionMessagesAuthorized(context.Background(), shellSess2.ID, SessionMessagesAuth{
		Principal: &store.Principal{User: store.UserSummary{ID: "u-alice"}},
	})
	herr = nil
	if !errors.As(err, &herr) || herr.Code != "history_forbidden" || !strings.Contains(herr.Message, "workspace_denied") || strings.ContainsAny(herr.Message, "\r\n") {
		t.Fatalf("expected sanitized JSON error field, got %+v (err=%v)", herr, err)
	}
}

func TestH3_R1Bridge_BackupAndPiDisabledPreservation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sidecar_settings.json")
	orig := SidecarSettings{HarnessEngine: "claude", PiDisabled: boolPtr(true), AgentMaxTurns: intPtr(55)}
	rawOrig, _ := json.MarshalIndent(orig, "", "  ")
	if err := os.WriteFile(file, rawOrig, 0600); err != nil {
		t.Fatal(err)
	}

	st, err := NewAgentSidecarSettingsStore(file)
	if err != nil {
		t.Fatal(err)
	}
	// R1 bridge mode rejects switching harness_engine back to "claude" via API (no save-success illusion)
	if err := st.SetWithOptions(SidecarSettings{HarnessEngine: "claude", AgentMaxTurns: intPtr(66)}, SetSidecarOptions{ExplicitPiDisabled: false}); !errors.Is(err, ErrHarnessEngineSwitchBlocked) {
		t.Fatalf("expected ErrHarnessEngineSwitchBlocked for claude, got %v", err)
	}
	if st.Get().AgentMaxTurns == nil || *st.Get().AgentMaxTurns != 55 {
		t.Fatalf("rejected claude save must not mutate settings, got %+v", st.Get())
	}
	// Old-tab PUT omits pi_disabled and passes pi: backup captures pre-mutation claude snapshot, pi_disabled preserved, Payload always emits "pi"
	if err := st.SetWithOptions(SidecarSettings{HarnessEngine: "pi", AgentMaxTurns: intPtr(66)}, SetSidecarOptions{ExplicitPiDisabled: false}); err != nil {
		t.Fatal(err)
	}
	backup, found, err := st.GetLegacyBackup()
	if err != nil || !found || backup.Settings.HarnessEngine != "claude" || backup.Settings.PiDisabled == nil || !*backup.Settings.PiDisabled {
		t.Fatalf("expected pre-mutation legacy backup preserved, got found=%v backup=%+v err=%v", found, backup, err)
	}
	got := st.Get()
	if got.PiDisabled == nil || !*got.PiDisabled {
		t.Fatalf("old-tab PUT must not clear pi_disabled=true: %+v", got)
	}
	if got.Payload()["harness_engine"] != "pi" {
		t.Fatalf("R1 bridge Payload must always emit harness_engine=pi, got %v", got.Payload()["harness_engine"])
	}
	// Explicit null must NOT clear pi_disabled=true
	if err := st.SetWithOptions(SidecarSettings{AgentMaxTurns: intPtr(66)}, SetSidecarOptions{ExplicitPiDisabled: true, PiDisabledIsNull: true}); err != nil {
		t.Fatal(err)
	}
	if st.Get().PiDisabled == nil || !*st.Get().PiDisabled {
		t.Fatal("explicit null must not clear pi_disabled=true")
	}
	// Explicit false clears pi_disabled
	if err := st.SetWithOptions(SidecarSettings{PiDisabled: boolPtr(false), AgentMaxTurns: intPtr(66)}, SetSidecarOptions{ExplicitPiDisabled: true}); err != nil {
		t.Fatal(err)
	}
	if st.Get().PiDisabled == nil || *st.Get().PiDisabled {
		t.Fatalf("explicit false must clear pi_disabled, got %+v", st.Get())
	}
}

func TestH6_H7_M3_M5_TurnLeaseNonHAScopeSubagentNativeAndSteer409(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs})
	t.Cleanup(func() { SetHARuntime(prevRT) })

	// 1. Conditional lease renewal stops turn if ownership key is replaced
	_ = mr.Set(store.RedisKeyAgentTurnActive("s-lease"), "turn-lease-1")
	_ = mr.Set(store.RedisKeyAgentTurnMeta("s-lease"), `{"session_id":"s-lease","turn_id":"turn-lease-1"}`)
	turn := &LiveTurn{
		sessionID:          "s-lease",
		turnID:             "turn-lease-1",
		leaseStopCh:        make(chan struct{}),
		leaseRenewInterval: 20 * time.Millisecond,
	}
	var canceled atomic.Bool
	turnCtx, cancel := context.WithCancel(context.Background())
	go func() {
		<-turnCtx.Done()
		canceled.Store(true)
	}()
	turn.startLeaseRenewer(cancel)
	time.Sleep(50 * time.Millisecond)
	if canceled.Load() || turn.LeaseLost() {
		t.Fatal("lease renewer must keep turn alive while ownership matches")
	}
	// Simulate another pod stealing ownership
	_ = mr.Set(store.RedisKeyAgentTurnActive("s-lease"), "turn-other")
	deadline := time.Now().Add(500 * time.Millisecond)
	for !turn.LeaseLost() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	turn.stopLeaseRenewer()
	if !turn.LeaseLost() || !canceled.Load() {
		t.Fatal("expected turn canceled when HA ownership lease is lost")
	}

	// 2. Stale confirm_tool / steer_turn rejected with 409 turn_mismatch
	_ = mr.Set(store.RedisKeyAgentTurnActive("s-active"), "turn-new")
	broker := &agentTurnBroker{
		turns: map[string]*LiveTurn{
			"s-active": {sessionID: "s-active", turnID: "turn-new", pending: map[string]string{"tu-1": "Bash"}},
		},
		confirmRemote: func(context.Context, string, string, string, string, map[string]string) error { return nil },
		steerRemote:   func(context.Context, string, string, string) error { return nil },
	}
	broker.saveRemoteTurnMeta("s-active", broker.turns["s-active"].buildRedisMetaLocked(0))
	if err := broker.dispatchCtrlCommand(redisCtrlCommand{Kind: "confirm_tool", SessionID: "s-active", TurnID: "turn-old", ToolUseID: "tu-1"}); err == nil {
		t.Fatal("expected stale confirm_tool rejected")
	} else if st, code, ok := ConfirmErrorHTTPStatus(err); !ok || st != 409 || code != "turn_mismatch" {
		t.Fatalf("expected 409 turn_mismatch, got ok=%v st=%d code=%q err=%v", ok, st, code, err)
	}
	if err := broker.dispatchCtrlCommand(redisCtrlCommand{Kind: "confirm_tool", SessionID: "s-active", TurnID: "turn-new", ToolUseID: "tu-missing"}); err == nil {
		t.Fatal("expected unknown pending confirm_tool rejected")
	} else if st, code, ok := ConfirmErrorHTTPStatus(err); !ok || st != 409 || code != "confirm_not_pending" {
		t.Fatalf("expected 409 confirm_not_pending, got ok=%v st=%d code=%q err=%v", ok, st, code, err)
	}
	var gotRelayTurnID string
	broker.confirmRemote = func(ctx context.Context, _, _, _, _ string, _ map[string]string) error {
		gotRelayTurnID = targetTurnIDFromContext(ctx)
		return nil
	}
	if err := broker.dispatchCtrlCommand(redisCtrlCommand{Kind: "confirm_tool", SessionID: "s-active", TurnID: "turn-new", ToolUseID: "tu-1"}); err != nil {
		t.Fatalf("expected valid confirm_tool dispatched: %v", err)
	}
	if gotRelayTurnID != "turn-new" {
		t.Fatalf("expected confirmRemote context to carry turn_id=turn-new, got %q", gotRelayTurnID)
	}
	if err := broker.dispatchCtrlCommand(redisCtrlCommand{Kind: "steer_turn", SessionID: "s-active", TurnID: "turn-old", Message: "hi", Mode: "steer"}); err == nil {
		t.Fatal("expected stale steer_turn rejected")
	}

	// 3. Non-HA prepareTurnExecutionScope emits explicit AgentExecutionScope with AllowPlatformShell=false
	SetHARuntime(nil)
	var capturedPayload map[string]any
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat" {
			_ = json.NewDecoder(r.Body).Decode(&capturedPayload)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: init\ndata: {\"sdk_session_id\":\"pi:scope-1\"}\n\nevent: done\ndata: {\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}\n\n"))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/steer") {
			if r.URL.Query().Get("turn_id") != "turn-steer-9" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"steer_unavailable"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer sidecar.Close()

	svc := setupDualSidecarTestService(t, sidecar.URL, "sec-tok")
	prov, err := svc.Providers.Create(AgentProvider{
		Name: "Anthropic", Template: AgentTemplateCustom, AuthStyle: AgentAuthAPIKey, BaseURL: "https://api.anthropic.com",
		APIProtocol: AgentAPIProtocolAnthropicMessages, APIKey: "k", Enabled: true,
		Models: []AgentModel{{ID: "claude-sonnet-4", Label: "Sonnet", ContextWindow: 200000, EffortLevels: []string{"high"}}},
	})
	if err != nil {
		t.Fatalf("create main provider failed: %v", err)
	}
	subProv, err := svc.Providers.Create(AgentProvider{
		Name: "Proxy", Template: AgentTemplateCustom, AuthStyle: AgentAuthAPIKey, BaseURL: "https://proxy.example.com/anthropic",
		APIProtocol: AgentAPIProtocolAnthropicMessages, APIKey: "k2", Enabled: true,
		Models: []AgentModel{{ID: "glm-5", Label: "GLM", ContextWindow: 128000, EffortLevels: []string{"low"}}},
	})
	if err != nil {
		t.Fatalf("create sub provider failed: %v", err)
	}
	enabled := true
	err = svc.Chat(context.Background(), &AgentChatRequest{
		Message:            "diagnose",
		OwnerUserID:        "u-local",
		ProviderID:         prov.ID,
		ModelID:            "claude-sonnet-4",
		SubagentEnabled:    &enabled,
		SubagentProviderID: subProv.ID,
		SubagentModelID:    "glm-5",
	}, func(string, json.RawMessage) {})
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	scopeObj, ok := capturedPayload["execution_scope"].(map[string]any)
	if !ok || scopeObj["user_id"] != "u-local" {
		t.Fatalf("expected explicit non-HA execution_scope, got %+v", capturedPayload["execution_scope"])
	}
	if allowShell, _ := scopeObj["allow_platform_shell"].(bool); allowShell {
		t.Fatalf("expected non-HA execution_scope allow_platform_shell=false, got %+v", scopeObj)
	}
	subObj, ok := capturedPayload["subagent_config"].(map[string]any)
	if !ok || subObj["is_native_anthropic"] != false {
		t.Fatalf("expected subagent_config.is_native_anthropic=false for proxy endpoint, got %+v", capturedPayload["subagent_config"])
	}

	// 4. Steer carries turn_id and preserves 409 steer_unavailable
	sess := svc.Sessions.CreateWithOwner("u-local", "Steer 409", "", "", "", "", "")
	Turns.mu.Lock()
	Turns.turns[sess.ID] = &LiveTurn{
		sessionID:   sess.ID,
		turnID:      "turn-steer-9",
		ownerUserID: "u-local",
		startedAt:   time.Now(),
		subs:        map[int]chan TurnEvent{},
		broker:      Turns,
	}
	Turns.mu.Unlock()
	err = svc.SteerChat(WithTargetTurnID(context.Background(), "turn-steer-9"), &store.Principal{User: store.UserSummary{ID: "u-local"}}, sess.ID, "pivot", AgentSteerModeSteer)
	st, code, ok := SidecarStatusCode(err)
	if !ok || st != http.StatusConflict || code != "steer_unavailable" {
		t.Fatalf("expected 409 steer_unavailable with turn_id forwarded, got ok=%v st=%d code=%q err=%v", ok, st, code, err)
	}
}

func TestR2_CR01_TopLevelTurnID_TurnStart_AndReliableStop(t *testing.T) {
	var gotChatPayload map[string]any
	var stopStatus atomic.Int32
	stopStatus.Store(http.StatusConflict)
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/chat":
			_ = json.NewDecoder(r.Body).Decode(&gotChatPayload)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: init\ndata: {\"sdk_session_id\":\"pi:cr01-1\"}\n\nevent: done\ndata: {\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}\n\n"))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/session/"):
			st := int(stopStatus.Load())
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(st)
			if st == http.StatusConflict {
				_, _ = w.Write([]byte(`{"error":"turn_mismatch"}`))
			} else if st == http.StatusNotFound {
				_, _ = w.Write([]byte(`{"error":"turn_mismatch"}`))
			} else {
				_, _ = w.Write([]byte(`{"ok":true}`))
			}
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer sidecar.Close()

	svc := setupDualSidecarTestService(t, sidecar.URL, "sec-tok")
	prov, _ := svc.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-cr01"})
	if err := svc.Chat(context.Background(), &AgentChatRequest{
		Message:     "check turn id",
		OwnerUserID: "u-alice",
		TurnID:      "turn-auth-77",
		ProviderID:  prov.ID,
		ModelID:     "deepseek-v4-pro",
	}, func(string, json.RawMessage) {}); err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	scopeObj, _ := gotChatPayload["execution_scope"].(map[string]any)
	if gotChatPayload["turn_id"] != "turn-auth-77" || scopeObj["turn_id"] != "turn-auth-77" {
		t.Fatalf("expected matching top-level and execution_scope turn_id, got top=%v scope=%v", gotChatPayload["turn_id"], scopeObj["turn_id"])
	}

	// turn_start SSE & RunningTurn carry authoritative turn_id
	release := make(chan struct{})
	b := newAgentTurnBroker(
		func(_ context.Context, _ *AgentChatRequest, _ func(string, json.RawMessage)) error {
			<-release
			return nil
		},
		svc.stopSidecarSession,
	)
	b.stopUpstreamTurn = svc.stopSidecarSessionTurn
	defer b.Close()
	turn, err := b.Start(&AgentChatRequest{SessionID: "s-cr01", Message: "hi"}, "hi")
	if err != nil {
		t.Fatal(err)
	}
	backlog, _, _ := turn.Subscribe()
	if len(backlog) == 0 || backlog[0].Event != "turn_start" || !strings.Contains(string(backlog[0].Data), `"turn_id":"`+turn.TurnID()+`"`) {
		t.Fatalf("expected turn_start with turn_id=%s, got %+v", turn.TurnID(), backlog)
	}
	running := b.Running()
	if len(running) != 1 || running[0].TurnID != turn.TurnID() {
		t.Fatalf("expected RunningTurn.TurnID=%s, got %+v", turn.TurnID(), running)
	}

	// Upstream 409 turn_mismatch must fail AND MUST NOT emit stopped
	if err := b.StopTurn("s-cr01", turn.TurnID()); err == nil {
		t.Fatal("expected StopTurn to fail on upstream 409")
	} else if st, code, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusConflict || code != "turn_mismatch" {
		t.Fatalf("expected 409 turn_mismatch, got ok=%v st=%d code=%q err=%v", ok, st, code, err)
	}
	// Upstream conflict-404 must be treated as 409 turn_mismatch, never success
	stopStatus.Store(http.StatusNotFound)
	if err := b.StopTurn("s-cr01", turn.TurnID()); err == nil {
		t.Fatal("expected StopTurn to fail on conflict-404")
	} else if st, code, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusConflict || code != "turn_mismatch" {
		t.Fatalf("expected conflict-404 mapped to 409 turn_mismatch, got ok=%v st=%d code=%q err=%v", ok, st, code, err)
	}
	backlog, _, _ = turn.Subscribe()
	for _, ev := range backlog {
		if ev.Event == "stopped" {
			t.Fatalf("stopped MUST NOT be emitted before reliable upstream termination: %+v", backlog)
		}
	}

	// Reliable 200 emits stopped and cleans up
	stopStatus.Store(http.StatusOK)
	if err := b.StopTurn("s-cr01", turn.TurnID()); err != nil {
		t.Fatalf("expected StopTurn 200 to succeed: %v", err)
	}
	close(release)
	backlog, _, _ = turn.Subscribe()
	sawStopped := false
	for _, ev := range backlog {
		if ev.Event == "stopped" {
			sawStopped = true
		}
	}
	if !sawStopped {
		t.Fatalf("expected stopped event after reliable upstream 200, got %+v", backlog)
	}
}

func TestR2_CR02_TargetBinding_SafeReason_AndOwnerValidation(t *testing.T) {
	installOOBSession(t, "s-oob")
	oob := NewAgentSecretOOBStore()
	fc := k8sfake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "app-sec", Namespace: "prod"},
		Data:       map[string][]byte{"K": []byte("old")},
	})
	oob.clientFn = func(string) (kubernetes.Interface, error) { return fc, nil }
	prevOOB := AgentSecretOOB
	AgentSecretOOB = oob
	t.Cleanup(func() { AgentSecretOOB = prevOOB })

	prevTurns := Turns
	Turns = &agentTurnBroker{
		turns: map[string]*LiveTurn{
			"s-oob": {
				sessionID:      "s-oob",
				defaultCluster: "TST-1",
				turnID:         "turn-1",
				ownerUserID:    "u-alice",
				pending:        map[string]string{"tu-sec": "mcp__kubea__k8s_prepare_secret_update"},
				pendingMeta: map[string]PendingConfirmMeta{
					"tu-sec": {ToolName: "mcp__kubea__k8s_prepare_secret_update", Cluster: "TST-1", Namespace: "prod", SecretName: "app-sec"},
				},
			},
		},
		confirmRemote: func(context.Context, string, string, string, string, map[string]string) error { return nil },
	}
	t.Cleanup(func() { Turns = prevTurns })
	broker := Turns

	alice := &store.Principal{User: store.UserSummary{ID: "u-alice", Username: "alice"}, IsSuperAdmin: true}
	prep, err := oob.PrepareSecretChange(context.Background(), alice, PrepareSecretChangeRequest{
		SessionID: "s-oob", TurnID: "turn-1", ToolUseID: "tu-sec", Cluster: "TST-1", Namespace: "prod", Name: "app-sec", Keys: []string{"K"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oob.CommitSecretChange(context.Background(), alice, prep.TicketID, CommitSecretChangeRequest{TurnID: "turn-1", Values: map[string]string{"K": "val"}}); err != nil {
		t.Fatal(err)
	}

	// PendingConfirmMeta mismatch on namespace/secret_name rejected before relay
	broker.turns["s-oob"].pendingMeta["tu-sec"] = PendingConfirmMeta{ToolName: "mcp__kubea__k8s_prepare_secret_update", Cluster: "TST-1", Namespace: "other-ns", SecretName: "app-sec"}
	if _, _, _, err := broker.ValidateConfirmForTurn(context.Background(), "u-alice", "s-oob", "turn-1", "tu-sec", "allow", "SENSITIVE-REASON", map[string]string{"ticket_id": prep.TicketID}); err == nil {
		t.Fatal("expected target namespace mismatch rejected")
	}

	// Matching target passes with fixed safe reason (never leaking raw sentinel)
	broker.turns["s-oob"].pendingMeta["tu-sec"] = PendingConfirmMeta{ToolName: "mcp__kubea__k8s_prepare_secret_update", Cluster: "TST-1", Namespace: "prod", SecretName: "app-sec"}
	reason, ans, _, err := broker.ValidateConfirmForTurn(context.Background(), "u-alice", "s-oob", "turn-1", "tu-sec", "allow", "TOP-SECRET-VALUE", map[string]string{"ticket_id": prep.TicketID})
	if err != nil || reason != secretOOBSafeReasonAllow || strings.Contains(reason, "SECRET") || ans["ticket_id"] != prep.TicketID {
		t.Fatalf("expected fixed safe reason & ticket, got reason=%q ans=%+v err=%v", reason, ans, err)
	}
	// Strict receipt binding fails closed when cluster, receipt cluster, or turn_id is empty/mismatched
	strictReceipt := &AgentSecretOOBReceipt{UserID: "u-alice", SessionID: "s-oob", TurnID: "turn-1", ToolUseID: "tu-sec", Cluster: "TST-1", Namespace: "prod", Name: "app-sec"}
	if err := validateSecretReceiptBindingStrict(strictReceipt, "u-alice", "s-oob", "turn-1", "tu-sec", "", "prod", "app-sec", true); err == nil {
		t.Fatal("expected strict binding to fail closed on empty cluster")
	}
	if err := validateSecretReceiptBindingStrict(strictReceipt, "u-alice", "s-oob", "", "tu-sec", "TST-1", "prod", "app-sec", true); err == nil {
		t.Fatal("expected strict binding to fail closed on empty turn_id")
	}
	if err := validateSecretReceiptBindingStrict(strictReceipt, "u-alice", "s-oob", "turn-2", "tu-sec", "TST-1", "prod", "app-sec", true); err == nil {
		t.Fatal("expected strict binding to fail closed on mismatched turn_id")
	}
	strictReceiptNoCluster := &AgentSecretOOBReceipt{UserID: "u-alice", SessionID: "s-oob", TurnID: "turn-1", ToolUseID: "tu-sec", Cluster: "", Namespace: "prod", Name: "app-sec"}
	if err := validateSecretReceiptBindingStrict(strictReceiptNoCluster, "u-alice", "s-oob", "turn-1", "tu-sec", "TST-1", "prod", "app-sec", true); err == nil {
		t.Fatal("expected strict binding to fail closed on empty receipt cluster")
	}

	// Owner dispatch rejects R0 relay missing turn_id AND rejects wrong actor userID
	if err := broker.dispatchCtrlCommand(redisCtrlCommand{Kind: "confirm_tool", SessionID: "s-oob", ToolUseID: "tu-sec", Decision: "allow", ActorUserID: "u-alice"}); err == nil {
		t.Fatal("expected R0 relay missing turn_id rejected")
	}
	if err := broker.dispatchCtrlCommand(redisCtrlCommand{Kind: "confirm_tool", SessionID: "s-oob", TurnID: "turn-1", ToolUseID: "tu-sec", Decision: "allow", ActorUserID: "u-bob", Answers: map[string]string{"ticket_id": prep.TicketID}}); err == nil {
		t.Fatal("expected mismatched actor rejected on owner")
	}
	meta := broker.turns["s-oob"].buildRedisMetaLocked(1)
	if meta.PendingToolMeta["tu-sec"].Namespace != "prod" || meta.PendingToolMeta["tu-sec"].SecretName != "app-sec" {
		t.Fatalf("expected PendingToolMeta populated, got %+v", meta.PendingToolMeta)
	}
}

func TestR2_H01_LeaseLossKillsUpstreamAndFencesRedisWrites(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()
	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs})
	t.Cleanup(func() { SetHARuntime(prevRT) })

	sid := "s-h01"
	activeKey := store.RedisKeyAgentTurnActive(sid)
	metaKey := store.RedisKeyAgentTurnMeta(sid)
	eventsKey := turnEventsRedisKey(sid, "turn-old")
	_ = mr.Set(activeKey, "turn-old")
	_ = mr.Set(metaKey, `{"session_id":"s-h01","turn_id":"turn-old"}`)
	_, _ = mr.RPush(eventsKey, `{"seq":0}`)
	mr.SetTTL(eventsKey, 5*time.Second)

	var killedTurn atomic.Value
	broker := &agentTurnBroker{
		turns: map[string]*LiveTurn{},
		stopUpstreamTurn: func(_, tid string) error {
			killedTurn.Store(tid)
			return nil
		},
	}
	turn := &LiveTurn{
		sessionID:          sid,
		turnID:             "turn-old",
		broker:             broker,
		leaseStopCh:        make(chan struct{}),
		leaseRenewInterval: 20 * time.Millisecond,
	}
	// Renewal must extend eventsKey TTL as well as activeKey/metaKey
	ok, lost := turn.renewLeaseOnce(sid, "turn-old")
	if !ok || lost {
		t.Fatalf("expected renew ok=true lost=false, got ok=%v lost=%v", ok, lost)
	}
	if ttl := mr.TTL(eventsKey); ttl < time.Minute {
		t.Fatalf("expected eventsKey TTL extended by renewal script, got %v", ttl)
	}

	// Simulate new owner taking over
	_ = mr.Set(activeKey, "turn-new")
	_ = mr.Set(metaKey, `{"session_id":"s-h01","turn_id":"turn-new","done":false}`)
	_ = rdb.SAdd(context.Background(), store.RedisKeyAgentRunningTurns(), sid).Err()

	_, cancel := context.WithCancel(context.Background())
	turn.startLeaseRenewer(cancel)
	deadline := time.Now().Add(500 * time.Millisecond)
	for killedTurn.Load() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	turn.stopLeaseRenewer()
	if killedTurn.Load() != "turn-old" {
		t.Fatalf("expected lease loss to kill upstream turn-old, got %v", killedTurn.Load())
	}

	// Old owner late event, meta update, rekey snapshot, and finish MUST NOT overwrite new owner
	oldEventsBefore, _ := rdb.LRange(context.Background(), eventsKey, 0, -1).Result()
	turn.events = []TurnEvent{{Seq: 0, Event: "message_delta", Data: json.RawMessage(`{"text":"stale"}`)}}
	oldMeta := turn.buildRedisMetaLocked(2)
	turn.mirrorEventToRedis(sid, redisTurnPubEvent{TurnID: "turn-old", Seq: 1, Event: "message_delta"}, oldMeta, true)
	turn.mirrorMetaOnlyToRedis(sid, oldMeta)
	broker.saveRemoteTurnMeta(sid, oldMeta)
	turn.mirrorRekeySnapshot(sid)
	turn.mirrorFinishToRedis()

	if gotActive, _ := mr.Get(activeKey); gotActive != "turn-new" {
		t.Fatalf("old owner overwrote activeKey: %q", gotActive)
	}
	if gotMeta, _ := mr.Get(metaKey); !strings.Contains(gotMeta, `"turn-new"`) {
		t.Fatalf("old owner overwrote metaKey: %s", gotMeta)
	}
	if oldEventsAfter, _ := rdb.LRange(context.Background(), eventsKey, 0, -1).Result(); len(oldEventsAfter) != len(oldEventsBefore) || (len(oldEventsAfter) > 0 && oldEventsAfter[0] != oldEventsBefore[0]) {
		t.Fatalf("lost-lease mirrorRekeySnapshot overwrote eventsKey: before=%v after=%v", oldEventsBefore, oldEventsAfter)
	}
	if isMember, _ := rdb.SIsMember(context.Background(), store.RedisKeyAgentRunningTurns(), sid).Result(); !isMember {
		t.Fatal("old owner removed new owner from running set")
	}

	// turnRekeyIfOwnedScript must touch only {<sid>} keys, atomically replace events, and set TTL in ms
	rekeyEventsKey := turnEventsRedisKey("s-rekey-ttl", "turn-rekey")
	_, _ = mr.RPush(rekeyEventsKey, `{"seq":99}`)
	res, err := turnRekeyIfOwnedScript.Run(
		context.Background(),
		rdb,
		[]string{
			store.RedisKeyAgentTurnActive("s-rekey-ttl"),
			store.RedisKeyAgentTurnMeta("s-rekey-ttl"),
			rekeyEventsKey,
			store.RedisKeyAgentTurnActiveV1("s-rekey-ttl"),
			store.RedisKeyAgentTurnLeaseGen("s-rekey-ttl"),
			store.RedisKeyAgentTurnMetaV3("s-rekey-ttl"),
		},
		"turn-rekey",
		turnActiveTTL.Milliseconds(),
		`{"session_id":"s-rekey-ttl","turn_id":"turn-rekey"}`,
		turnRetain.Milliseconds(),
		turnRetain.Milliseconds(),
		"1",
		`{"session_id":"s-rekey-ttl","turn_id":"turn-rekey"}`,
		`{"seq":0}`,
	).Int64()
	if err != nil || res != 1 {
		t.Fatalf("turnRekeyIfOwnedScript failed: res=%d err=%v", res, err)
	}
	if ttl := mr.TTL(rekeyEventsKey); ttl <= turnRetain/2 || ttl > turnRetain {
		t.Fatalf("expected rekey eventsKey TTL within (%v, %v], got %v", turnRetain/2, turnRetain, ttl)
	}
	if got, _ := rdb.LRange(context.Background(), rekeyEventsKey, 0, -1).Result(); len(got) != 1 || got[0] != `{"seq":0}` {
		t.Fatalf("expected rekey to replace events atomically, got %v", got)
	}

	// Owned mirrorRekeySnapshot registers session in running set outside Lua
	ownedTurn := &LiveTurn{
		sessionID: "s-rekey-owned",
		turnID:    "turn-rekey-owned",
		startedAt: time.Now(),
		events:    []TurnEvent{{Seq: 0, Event: "message_delta", Data: json.RawMessage(`{"text":"ok"}`)}},
	}
	ownedTurn.mirrorRekeySnapshot("s-rekey-owned")
	if ownedTurn.LeaseLost() {
		t.Fatal("owned mirrorRekeySnapshot must not set leaseLost")
	}
	if isMember, _ := rdb.SIsMember(context.Background(), store.RedisKeyAgentRunningTurns(), "s-rekey-owned").Result(); !isMember {
		t.Fatal("owned mirrorRekeySnapshot must add session to running set after script succeeds")
	}
	ownedTurn.mirrorFinishToRedis()
	if isMember, _ := rdb.SIsMember(context.Background(), store.RedisKeyAgentRunningTurns(), "s-rekey-owned").Result(); isMember {
		t.Fatal("owned mirrorFinishToRedis must remove session from running set after script succeeds")
	}

	// Transient Redis error MUST NOT falsely set leaseLost
	badRDB := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	badRS := store.NewRedisStoreFromClient(badRDB, 100*time.Millisecond)
	defer badRS.Close()
	SetHARuntime(&HARuntime{Redis: badRS})
	errTurn := &LiveTurn{sessionID: "s-err", turnID: "turn-err", startedAt: time.Now()}
	errTurn.mirrorEventToRedis("s-err", redisTurnPubEvent{TurnID: "turn-err", Seq: 0, Event: "message_delta"}, errTurn.buildRedisMetaLocked(1), true)
	errTurn.mirrorRekeySnapshot("s-err")
	errTurn.mirrorFinishToRedis()
	if errTurn.LeaseLost() {
		t.Fatal("transient Redis error must not set leaseLost=true")
	}
	SetHARuntime(&HARuntime{Redis: rs})
}

func TestR2_H02_H07_H2_InitStrict_NonHATools_AndHistoryErrors(t *testing.T) {
	// H-02: empty init rejected on non-shell; plain UUID rejected on unbound R1 forced-Pi; active stop sent to sidecar
	var deleteHit atomic.Value
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleteHit.Store(r.URL.RequestURI())
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/chat" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: init\ndata: {\"sdk_session_id\":\"550e8400-e29b-41d4-a716-446655440000\"}\n\nevent: done\ndata: {}\n\n"))
			return
		}
	}))
	defer sidecar.Close()
	svc := setupDualSidecarTestService(t, sidecar.URL, "sec-tok")
	prov, _ := svc.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-h02"})
	var gotErr bool
	if err := svc.Chat(context.Background(), &AgentChatRequest{
		Message:     "diagnose",
		OwnerUserID: "u-alice",
		TurnID:      "turn-h02-bad",
		ProviderID:  prov.ID,
		ModelID:     "deepseek-v4-pro",
	}, func(ev string, _ json.RawMessage) {
		if ev == "error" {
			gotErr = true
		}
	}); err != nil {
		t.Fatalf("expected rejected init handled cleanly, got err=%v", err)
	}
	if !gotErr {
		t.Fatal("expected error event on plain UUID first bind")
	}
	if hit, _ := deleteHit.Load().(string); !strings.Contains(hit, "turn_id=turn-h02-bad") {
		t.Fatalf("expected active DELETE /session/:id?turn_id=turn-h02-bad on invalid init, got %q", hit)
	}
	unbound := &AgentSession{ID: "s-empty"}
	if _, ok, _ := svc.handleInitEventStrictForTurn(unbound, "t1", json.RawMessage(`{"sdk_session_id":""}`), nil, false); ok {
		t.Fatal("non-shell empty sdk_session_id must be rejected")
	}
	if _, ok, _ := svc.handleInitEventStrictForTurn(unbound, "t1", json.RawMessage(`{"sdk_session_id":""}`), nil, true); !ok {
		t.Fatal("shell empty sdk_session_id exception must stay allowed")
	}

	// H-07: non-HA scope populates curated read-only diagnostic tools, zero write/remediate/notify/secret/memory-write tools
	scope := buildNonHAExecutionScope(nil, nil)
	if len(scope.AllowedMCPTools) == 0 || scope.AllowPlatformShell || scope.AllowMemoryWrite {
		t.Fatalf("unexpected non-HA scope: %+v", scope)
	}
	forbidden := []string{"k8s_rollout_restart", "k8s_delete_pod", "k8s_prepare_secret_update", "remediate_", "send_wecom_notification", "host_exec", "personal_memory_write", "personal_memory_delete", "propose_troubleshooting_experience"}
	for _, tool := range scope.AllowedMCPTools {
		for _, bad := range forbidden {
			if strings.Contains(tool, bad) {
				t.Fatalf("forbidden tool %q leaked into non-HA readonly allowlist", tool)
			}
		}
	}

	// H2: bound not_found vs empty unbound; missing/null/non-array messages rejected
	if _, herr, _ := ExtractSessionMessagesMetaForSession(json.RawMessage(`{"messages":[],"status":"not_found"}`), true); herr != "history_not_found" {
		t.Fatalf("bound not_found must report history_not_found, got %q", herr)
	}
	if _, herr, _ := ExtractSessionMessagesMetaForSession(json.RawMessage(`{"messages":[],"status":"not_found"}`), false); herr != "" {
		t.Fatalf("empty unbound session must be valid empty, got %q", herr)
	}
	for _, raw := range []string{`{}`, `{"messages":null}`, `{"messages":"oops"}`} {
		if _, herr, _ := ExtractSessionMessagesMetaForSession(json.RawMessage(raw), false); herr == "" {
			t.Fatalf("expected history_error for invalid payload %s", raw)
		}
	}
}
