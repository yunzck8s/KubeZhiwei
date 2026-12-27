package service

import (
	"context"
	"encoding/json"
	"errors"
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

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func setupDualSidecarTestService(t *testing.T, defaultURL, token string) *AgentService {
	t.Helper()
	prevAgent := Agent
	prevTurns := Turns
	prevRT := GetHARuntime()
	SetHARuntime(nil)
	t.Cleanup(func() {
		if Turns != nil && Turns != prevTurns {
			Turns.Close()
		}
		if Agent != nil && Agent != prevAgent {
			Agent.Close()
		}
		Agent = prevAgent
		Turns = prevTurns
		SetHARuntime(prevRT)
	})

	dir := t.TempDir()
	cfg := &config.AgentConfig{
		Enabled:             true,
		SidecarURL:          defaultURL,
		SidecarToken:        token,
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar_settings.json"),
		SkillsStateFile:     filepath.Join(dir, "skills_state.json"),
		SkillsDir:           filepath.Join(dir, "skills"),
	}
	InitAgentService(cfg)
	return Agent
}

func TestValidateSidecarTargetURL_SSRFGuard(t *testing.T) {
	cfg := "http://kubea-sidecar:19192"
	allowed := []struct {
		name   string
		target string
		want   string
	}{
		{"empty falls back to configured", "", cfg},
		{"exact configured host", "http://kubea-sidecar:19192", "http://kubea-sidecar:19192"},
		{"loopback ipv4 any port", "http://127.0.0.1:45678", "http://127.0.0.1:45678"},
		{"loopback localhost", "http://localhost:19192", "http://localhost:19192"},
		{"loopback ipv6", "http://[::1]:19192", "http://[::1]:19192"},
		{"private cluster pod IP same port", "http://10.244.1.25:19192", "http://10.244.1.25:19192"},
		{"private 192.168 pod IP same port", "https://192.168.10.20:19192", "https://192.168.10.20:19192"},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			got, err := ValidateSidecarTargetURL(tc.target, cfg)
			if err != nil {
				t.Fatalf("expected allowed for %q, got error: %v", tc.target, err)
			}
			if got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}

	rejected := []struct {
		name   string
		target string
	}{
		{"external domain", "http://evil.example.com:19192"},
		{"public IP", "http://8.8.8.8:19192"},
		{"cloud metadata link-local", "http://169.254.169.254:19192"},
		{"private IP wrong port redis", "http://10.244.1.25:6379"},
		{"private IP wrong port pg", "http://10.244.1.25:5432"},
		{"file scheme", "file:///etc/passwd"},
		{"ftp scheme", "ftp://127.0.0.1:19192"},
		{"userinfo smuggling", "http://user:pass@127.0.0.1:19192"},
		{"query smuggling", "http://127.0.0.1:19192?evil=1"},
		{"fragment smuggling", "http://127.0.0.1:19192#frag"},
		{"unexpected path", "http://127.0.0.1:19192/admin"},
	}
	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			if got, err := ValidateSidecarTargetURL(tc.target, cfg); err == nil {
				t.Fatalf("expected error for %q, got allowed %q", tc.target, got)
			}
		})
	}
}

func TestDualSidecar_OwnerRoutingForConfirmSteerStop(t *testing.T) {
	var (
		mu          sync.Mutex
		defaultHits []string
		ownerHits   []string
		steerBody   map[string]string
	)
	defaultSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defaultHits = append(defaultHits, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer defaultSrv.Close()

	ownerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		hit := r.Method + " " + r.URL.Path
		if r.URL.RawQuery != "" {
			hit += "?" + r.URL.RawQuery
		}
		ownerHits = append(ownerHits, hit)
		if strings.HasSuffix(r.URL.Path, "/steer") {
			_ = json.Unmarshal(body, &steerBody)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ownerSrv.Close()

	svc := setupDualSidecarTestService(t, defaultSrv.URL, "sec-tok")
	sess := svc.Sessions.CreateWithOwner("u-alice", "Dual Sidecar Test", "", "", "", "", "")

	// Register a running local turn bound to ownerSrv (not defaultSrv)
	turnID := "turn-owner-1"
	Turns.mu.Lock()
	Turns.turns[sess.ID] = &LiveTurn{
		sessionID:   sess.ID,
		turnID:      turnID,
		ownerUserID: "u-alice",
		startedAt:   time.Now(),
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{"tool-1": "Bash"},
		broker:      Turns,
	}
	Turns.mu.Unlock()
	Turns.SetOwnerSidecar(sess.ID, turnID, ownerSrv.URL, "sidecar-pod-2")

	if got := Turns.OwnerSidecarURL(sess.ID); got != ownerSrv.URL {
		t.Fatalf("expected OwnerSidecarURL=%q, got %q", ownerSrv.URL, got)
	}

	actor := &store.Principal{User: store.UserSummary{ID: "u-alice"}}

	// 1. Confirm must hit ownerSrv (matching actor userID required under CR-02)
	if err := svc.ConfirmToolWithAnswersForActor(context.Background(), "u-alice", sess.ID, turnID, "tool-1", "allow", "", nil); err != nil {
		t.Fatalf("ConfirmToolWithAnswersForActor failed: %v", err)
	}
	// 2. Steer must hit ownerSrv
	if err := svc.SteerChat(WithTargetTurnID(context.Background(), turnID), actor, sess.ID, "check logs first", AgentSteerModeSteer); err != nil {
		t.Fatalf("SteerChat failed: %v", err)
	}
	// 2b. Stale turn_id StopTurn MUST fail closed (409 turn_mismatch) and NOT kill the active turn
	if Turns.stopUpstreamTurn == nil {
		t.Fatal("expected InitAgentService to wire Turns.stopUpstreamTurn")
	}
	if err := Turns.StopTurn(sess.ID, "turn-stale-999"); err == nil {
		t.Fatal("expected StopTurn with stale turn_id to fail")
	} else if st, code, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusConflict || code != "turn_mismatch" {
		t.Fatalf("expected 409 turn_mismatch for stale StopTurn, got ok=%v st=%d code=%q err=%v", ok, st, code, err)
	}
	// 3. Stop must hit ownerSrv WITH ?turn_id=
	if err := Turns.StopTurn(sess.ID, turnID); err != nil {
		t.Fatalf("StopTurn failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(defaultHits) != 0 {
		t.Fatalf("expected 0 hits on default sidecar, got %v", defaultHits)
	}
	if len(ownerHits) != 3 {
		t.Fatalf("expected 3 hits on owner sidecar, got %v", ownerHits)
	}
	if !strings.Contains(ownerHits[2], "DELETE ") || !strings.Contains(ownerHits[2], "turn_id="+turnID) {
		t.Fatalf("expected DELETE request with turn_id=%s, got %q", turnID, ownerHits[2])
	}
	if steerBody["message"] != "check logs first" || steerBody["mode"] != "steer" {
		t.Fatalf("unexpected steer payload: %+v", steerBody)
	}
}

func TestDeadOwnerSidecar_RetainsLeaseSafely(t *testing.T) {
	var defaultHits atomic.Int32
	defaultSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defaultHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer defaultSrv.Close()

	// Create and immediately close a server to get a guaranteed-dead loopback URL
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := deadSrv.URL
	deadSrv.Close()

	svc := setupDualSidecarTestService(t, defaultSrv.URL, "sec-tok")
	sess := svc.Sessions.CreateWithOwner("u-alice", "Dead Owner", "", "", "", "", "")
	turnID := "turn-dead-1"
	Turns.mu.Lock()
	Turns.turns[sess.ID] = &LiveTurn{
		sessionID:   sess.ID,
		turnID:      turnID,
		ownerUserID: "u-alice",
		startedAt:   time.Now(),
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{"tool-1": "Bash"},
		broker:      Turns,
	}
	Turns.mu.Unlock()
	Turns.SetOwnerSidecar(sess.ID, turnID, deadURL, "sidecar-dead")

	actor := &store.Principal{User: store.UserSummary{ID: "u-alice"}}

	// Steer fails cleanly and retains the pinned owner for retries
	err := svc.SteerChat(WithTargetTurnID(context.Background(), turnID), actor, sess.ID, "hello?", AgentSteerModeFollowUp)
	if err == nil || !strings.Contains(err.Error(), "无法连接 AI 执行服务") || strings.Contains(err.Error(), deadURL) {
		t.Fatalf("expected sanitized unreachable error on dead sidecar steer, got %v", err)
	}
	if got := Turns.OwnerSidecarURL(sess.ID); got != deadURL {
		t.Fatalf("expected pinned owner_sidecar_url retained after dead steer, got %q", got)
	}
	if defaultHits.Load() != 0 {
		t.Fatalf("expected dead owner request NOT to silently hit default sidecar")
	}

	// Retry directly against the pinned owner, without rebinding.
	err = Turns.StopTurn(sess.ID, turnID)
	if err == nil || !strings.Contains(err.Error(), "无法连接 AI 执行服务") || strings.Contains(err.Error(), deadURL) {
		t.Fatalf("expected sanitized unreachable error on dead sidecar stop, got %v", err)
	}
	if got := Turns.OwnerSidecarURL(sess.ID); got != deadURL {
		t.Fatalf("expected owner_sidecar_url retained after unreachable stop, got %q want %q", got, deadURL)
	}
}

func TestH3Guard_PiOnlyFirstBinding(t *testing.T) {
	t.Setenv("AGENT_ALLOW_DUAL_ENGINE", "1")
	const legacy = "550e8400-e29b-41d4-a716-446655440000"
	if shouldAcceptSdkSessionID("", legacy) || shouldAcceptSdkSessionID(legacy, legacy) {
		t.Fatal("legacy identifiers are read-only even with a stale environment")
	}
	svc := &AgentService{}
	for _, tc := range []struct {
		id    string
		shell bool
	}{{legacy, false}, {legacy, true}, {"pi:unexpected", true}} {
		data, _ := json.Marshal(map[string]string{"sdk_session_id": tc.id})
		if _, ok, _ := svc.handleInitEventStrictForTurn(&AgentSession{}, "t", data, nil, tc.shell); ok {
			t.Fatalf("unexpected first binding %q (shell=%v)", tc.id, tc.shell)
		}
	}
}

func TestH3Guard_SdkSessionIDNeverOverwritesLegacyClaudeWithPi(t *testing.T) {
	if !shouldAcceptSdkSessionID("", "pi:uuid-1") {
		t.Fatal("empty session must accept pi:<uuid>")
	}
	if !shouldAcceptSdkSessionID("pi:uuid-1", "pi:uuid-1") {
		t.Fatal("existing pi: session must accept identical pi:<uuid>")
	}
	if shouldAcceptSdkSessionID("pi:uuid-1", "pi:uuid-2") {
		t.Fatal("H1 guard must refuse pi:A -> pi:B swap")
	}
	if shouldAcceptSdkSessionID("pi:uuid-1", "550e8400-e29b-41d4-a716-446655440000") {
		t.Fatal("H1 guard must refuse reverse rebind pi: -> legacy UUID")
	}
	if shouldAcceptSdkSessionID("550e8400-e29b-41d4-a716-446655440000", "pi:uuid-1") {
		t.Fatal("H3 guard must refuse overwriting legacy Claude UUID with pi:<uuid>")
	}
	if shouldAcceptSdkSessionID("550e8400-e29b-41d4-a716-446655440000", "660e8400-e29b-41d4-a716-446655440001") {
		t.Fatal("H1 guard must refuse arbitrary legacy Claude UUID swap")
	}
	if shouldAcceptSdkSessionID("", "_shell_only_") || shouldAcceptSdkSessionID("_shell_only_", "pi:uuid-1") {
		t.Fatal("H1 guard must reject _shell_only_ sentinel")
	}

	// End-to-end through Chat(): H1 blocks legacy UUID send before sidecar / quota / touch
	svc := setupDualSidecarTestService(t, "http://127.0.0.1:19192", "sec-tok")
	prov, err := svc.Providers.Create(AgentProvider{
		Template: AgentTemplateDeepseek,
		APIKey:   "sk-test",
	})
	if err != nil {
		t.Fatalf("failed to create provider: %v", err)
	}
	legacyUUID := "550e8400-e29b-41d4-a716-446655440000"
	legacySess := svc.Sessions.CreateWithOwner("u-alice", "Legacy Claude", "", "", "", "", "")
	if err := svc.Sessions.TouchAfterTurn(legacySess.ID, legacyUUID, prov.ID, prov.Name, "deepseek-v4-pro", AgentEffortHigh, 1, 1, 0); err != nil {
		t.Fatalf("TouchAfterTurn failed: %v", err)
	}
	err = svc.Chat(context.Background(), &AgentChatRequest{
		SessionID:   legacySess.ID,
		OwnerUserID: "u-alice",
		Message:     "hi",
	}, func(string, json.RawMessage) {})
	if code, _, ok := IsChatAdmissionError(err); !ok || code != ErrCodeLegacySessionReadonly {
		t.Fatalf("expected legacy_session_readonly on legacy UUID send, got ok=%v code=%q err=%v", ok, code, err)
	}
	if afterLegacy := svc.Sessions.Get(legacySess.ID); afterLegacy.SdkSessionID != legacyUUID {
		t.Fatalf("legacy UUID must stay unchanged, got %q", afterLegacy.SdkSessionID)
	}

	// End-to-end through Chat() for an existing pi: session rejecting pi:A -> pi:B before broadcast/persist
	sess := svc.Sessions.CreateWithOwner("u-alice", "Pi Session", "", "", "", "", "")
	if err := svc.Sessions.TouchAfterTurn(sess.ID, "pi:uuid-1", prov.ID, prov.Name, "deepseek-v4-pro", AgentEffortHigh, 1, 1, 0); err != nil {
		t.Fatalf("TouchAfterTurn failed: %v", err)
	}

	var capturedSidecarURL string
	svc.Runner = &stubHeaderRunner{
		headerURL: "http://127.0.0.1:19193",
		events: []AgentSSEEvent{
			{Event: "init", Data: json.RawMessage(`{"sdk_session_id":"pi:should-be-blocked","sidecar_pod":"sc-pod-1"}`)},
			{Event: "message_delta", Data: json.RawMessage(`{"text":"should-not-leak"}`)},
			{Event: "queue_update", Data: json.RawMessage(`{"steering":["q1"],"follow_up":[]}`)},
			{Event: "max_turns_paused", Data: json.RawMessage(`{}`)},
			{Event: "done", Data: json.RawMessage(`{"usage":{"input_tokens":1,"output_tokens":1},"total_cost_usd":0}`)},
		},
		onHeader: func(u string) { capturedSidecarURL = u },
	}
	var gotDelta, gotQueueUpdate, gotPaused, gotDone, gotInit, gotError bool
	err = svc.Chat(context.Background(), &AgentChatRequest{
		SessionID:   sess.ID,
		OwnerUserID: "u-alice",
		Message:     "hi",
	}, func(ev string, data json.RawMessage) {
		switch ev {
		case "init":
			gotInit = true
		case "error":
			gotError = true
		case "message_delta":
			gotDelta = true
		case "queue_update":
			if strings.Contains(string(data), `"q1"`) {
				gotQueueUpdate = true
			}
		case "max_turns_paused":
			gotPaused = true
		case "done":
			gotDone = true
		}
	})
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if capturedSidecarURL != "http://127.0.0.1:19193" {
		t.Fatalf("expected X-Kubea-Sidecar-Url observer invoked, got %q", capturedSidecarURL)
	}
	if gotInit || !gotError {
		t.Fatalf("invalid init swap must be rejected before broadcast (gotInit=%v gotError=%v)", gotInit, gotError)
	}
	if gotDelta || gotQueueUpdate || gotPaused || gotDone {
		t.Fatalf("frames after invalid init MUST NOT be forwarded (delta=%v queue=%v paused=%v done=%v)", gotDelta, gotQueueUpdate, gotPaused, gotDone)
	}
	after := svc.Sessions.Get(sess.ID)
	if after.SdkSessionID != "pi:uuid-1" {
		t.Fatalf("H1 violation: pi:uuid-1 overwritten! got=%q", after.SdkSessionID)
	}

	// Valid matching init continues forwarding subsequent frames (queue_update + done)
	svc.Runner = &stubHeaderRunner{
		headerURL: "http://127.0.0.1:19193",
		events: []AgentSSEEvent{
			{Event: "init", Data: json.RawMessage(`{"sdk_session_id":"pi:uuid-1","sidecar_pod":"sc-pod-1"}`)},
			{Event: "queue_update", Data: json.RawMessage(`{"steering":["q1"],"follow_up":[]}`)},
			{Event: "done", Data: json.RawMessage(`{"usage":{"input_tokens":1,"output_tokens":1},"total_cost_usd":0}`)},
		},
	}
	gotQueueUpdate, gotDone, gotError = false, false, false
	if err := svc.Chat(context.Background(), &AgentChatRequest{
		SessionID:   sess.ID,
		OwnerUserID: "u-alice",
		Message:     "hi again",
	}, func(ev string, data json.RawMessage) {
		if ev == "queue_update" && strings.Contains(string(data), `"q1"`) {
			gotQueueUpdate = true
		}
		if ev == "done" {
			gotDone = true
		}
		if ev == "error" {
			gotError = true
		}
	}); err != nil {
		t.Fatalf("valid Chat failed: %v", err)
	}
	if gotError || !gotQueueUpdate || !gotDone {
		t.Fatalf("expected valid init to forward queue_update and done (err=%v queue=%v done=%v)", gotError, gotQueueUpdate, gotDone)
	}
}

func TestSteerTurn_RelayPropagates409AndValidatesInputs(t *testing.T) {
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"harness_unsupported"}`))
	}))
	defer sidecarSrv.Close()

	svc := setupDualSidecarTestService(t, sidecarSrv.URL, "sec-tok")
	sess := svc.Sessions.CreateWithOwner("u-alice", "Claude Session", "", "", "", "", "")

	alice := &store.Principal{User: store.UserSummary{ID: "u-alice"}}
	bob := &store.Principal{User: store.UserSummary{ID: "u-bob"}}

	// Invalid mode
	if err := svc.SteerChat(context.Background(), alice, sess.ID, "hi", "bad"); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid mode, got %v", err)
	}
	// Empty message
	if err := svc.SteerChat(context.Background(), alice, sess.ID, "   ", AgentSteerModeSteer); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("expected ErrValidation for empty message, got %v", err)
	}
	// Wrong owner RBAC
	if err := svc.SteerChat(context.Background(), bob, sess.ID, "hi", AgentSteerModeSteer); !IsForbiddenError(err) {
		t.Fatalf("expected forbidden for non-owner bob, got %v", err)
	}
	// 409 passthrough (requires active turn matching explicit turn_id)
	Turns.mu.Lock()
	Turns.turns[sess.ID] = &LiveTurn{
		sessionID:   sess.ID,
		turnID:      "turn-steer-409",
		ownerUserID: "u-alice",
		startedAt:   time.Now(),
		subs:        map[int]chan TurnEvent{},
		broker:      Turns,
	}
	Turns.mu.Unlock()
	err := svc.SteerChat(WithTargetTurnID(context.Background(), "turn-steer-409"), alice, sess.ID, "redirect", AgentSteerModeSteer)
	status, code, ok := SidecarStatusCode(err)
	if !ok || status != http.StatusConflict || code != "harness_unsupported" {
		t.Fatalf("expected 409 harness_unsupported, got ok=%v status=%d code=%q err=%v", ok, status, code, err)
	}
}

type stubHeaderRunner struct {
	headerURL string
	events    []AgentSSEEvent
	onHeader  func(string)
}

func (s *stubHeaderRunner) Name() string { return "stub-header" }

func (s *stubHeaderRunner) RunChatStream(ctx context.Context, _ any, onEvent func(AgentSSEEvent) error) error {
	if s.headerURL != "" {
		notifySidecarURLObserver(ctx, s.headerURL)
		if s.onHeader != nil {
			s.onHeader(s.headerURL)
		}
	}
	for _, ev := range s.events {
		if err := onEvent(ev); err != nil {
			return err
		}
	}
	return nil
}

func (s *stubHeaderRunner) AbortTurn(_ context.Context, _, _ string) error { return nil }

func TestSteerTurn_RedisRelayPropagates409AndSetsOwnerSidecarInMeta(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs})
	t.Cleanup(func() { SetHARuntime(prevRT) })

	var gotSteer atomic.Int32
	ownerSidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/steer") {
			gotSteer.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"harness_unsupported"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ownerSidecar.Close()

	svc := setupDualSidecarTestService(t, "http://127.0.0.1:19192", "sec-tok")
	// Restore HA Redis runtime after setupDualSidecarTestService resets it to nil
	SetHARuntime(&HARuntime{Redis: rs})
	Turns.ensureCtrlSubscriber()
	time.Sleep(50 * time.Millisecond)

	sess := svc.Sessions.CreateWithOwner("u-alice", "Remote Turn", "", "", "", "", "")
	ownerPod := currentPodName()

	// Seed active key + remote turn meta pointing to ownerPod and ownerSidecar
	if err := rs.Client().Set(context.Background(), store.RedisKeyAgentTurnActive(sess.ID), "turn-redis-1", turnActiveTTL).Err(); err != nil {
		t.Fatal(err)
	}
	meta := redisTurnMeta{
		SessionID:       sess.ID,
		TurnID:          "turn-redis-1",
		Title:           "Remote Turn",
		OwnerPod:        ownerPod,
		OwnerSidecarURL: ownerSidecar.URL,
		OwnerSidecarPod: "sidecar-pod-x",
		OwnerUserID:     "u-alice",
		StartedAtNs:     time.Now().UnixNano(),
		Done:            false,
	}
	Turns.saveRemoteTurnMeta(sess.ID, meta)

	// Verify backward-compatible JSON unmarshal omits unknown/optional fields cleanly
	legacyJSON := `{"session_id":"s-old","turn_id":"t-old","owner_pod":"pod-1","started_at_ns":1,"done":false}`
	var legacyMeta redisTurnMeta
	if err := json.Unmarshal([]byte(legacyJSON), &legacyMeta); err != nil {
		t.Fatalf("legacy turn meta unmarshal failed: %v", err)
	}
	if legacyMeta.OwnerSidecarURL != "" || legacyMeta.OwnerSidecarPod != "" {
		t.Fatalf("expected empty owner_sidecar_* for legacy meta, got %+v", legacyMeta)
	}

	// Verify OwnerSidecarURL resolves from Redis meta
	if got := Turns.OwnerSidecarURL(sess.ID); got != ownerSidecar.URL {
		t.Fatalf("expected OwnerSidecarURL from Redis=%q, got %q", ownerSidecar.URL, got)
	}

	// Relay steer over kubea:pubsub:turn_ctrl:<ownerPod>
	err := Turns.RelaySteer(WithTargetTurnID(WithTargetActorUserID(context.Background(), "u-alice"), "turn-redis-1"), ownerPod, sess.ID, "please check ingress", AgentSteerModeSteer)
	status, code, ok := SidecarStatusCode(err)
	if !ok || status != http.StatusConflict || code != "harness_unsupported" {
		t.Fatalf("expected relayed 409 harness_unsupported, got ok=%v status=%d code=%q err=%v", ok, status, code, err)
	}
	if gotSteer.Load() != 1 {
		t.Fatalf("expected owner sidecar hit once via relay, got %d", gotSteer.Load())
	}
}
