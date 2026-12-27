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

	"github.com/alicebob/miniredis/v2"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/redis/go-redis/v9"
)

type stubHAAgentProviderRepo struct {
	store.AgentRepository
	mu        sync.RWMutex
	providers map[string]store.AgentProviderRecord
}

func (s *stubHAAgentProviderRepo) ListProviders(_ context.Context) ([]store.AgentProviderRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]store.AgentProviderRecord, 0, len(s.providers))
	for _, p := range s.providers {
		out = append(out, p)
	}
	return out, nil
}

func (s *stubHAAgentProviderRepo) GetProvider(_ context.Context, id string) (*store.AgentProviderRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.providers[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := p
	return &cp, nil
}

func (s *stubHAAgentProviderRepo) UpsertProvider(_ context.Context, rec *store.AgentProviderRecord) error {
	s.mu.Lock()
	s.providers[rec.ID] = *rec
	s.mu.Unlock()
	return nil
}

func setupP3Miniredis(t *testing.T) (*miniredis.Miniredis, *store.RedisStore) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	t.Cleanup(func() { _ = rs.Close() })
	return mr, rs
}

func TestP3_ValkeyStatelessLLMRouter_CrossPodDecryptionDedupAndRevocation(t *testing.T) {
	mr, rs := setupP3Miniredis(t)
	cipher, err := store.NewSecretCipher("p3-stateless-router-master-secret")
	if err != nil {
		t.Fatal(err)
	}

	var (
		upstreamMu        sync.Mutex
		seenAuthHeaders   []string
		seenReqIDHeaders  []string
		upstreamCallCount int
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamMu.Lock()
		upstreamCallCount++
		seenAuthHeaders = append(seenAuthHeaders, r.Header.Get("x-api-key"))
		seenReqIDHeaders = append(seenReqIDHeaders, r.Header.Get(LLMRouterRequestIDHeader))
		upstreamMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","model":"claude-test","usage":{"input_tokens":120,"output_tokens":30}}`))
	}))
	defer upstream.Close()

	encKeyV1, err := cipher.Encrypt("sk-real-top-secret-key-v1")
	if err != nil {
		t.Fatal(err)
	}
	provRepo := &stubHAAgentProviderRepo{
		providers: map[string]store.AgentProviderRecord{
			"p-main": {
				ID:          "p-main",
				Name:        "MainProvider",
				Template:    AgentTemplateCustom,
				BaseURL:     upstream.URL,
				APIProtocol: AgentAPIProtocolAnthropicMessages,
				AuthStyle:   AgentAuthAPIKey,
				APIKey:      encKeyV1,
				Models:      []store.AgentModelSpec{{ID: "claude-test", Label: "Claude Test", ContextWindow: 200000}},
				Enabled:     true,
				OwnerScope:  AgentProviderOwnerScopePlatform,
				ShareMode:   AgentProviderShareModeAllUsers,
			},
		},
	}

	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs, Agent: provRepo, Cipher: cipher, PodName: "pod-a"})
	t.Cleanup(func() { SetHARuntime(prevRT) })

	provStore, err := NewAgentProviderStore(filepath.Join(t.TempDir(), "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	quotaSvc := NewAgentQuotaService(provStore, nil, rs, filepath.Join(t.TempDir(), "quota.json"))

	// Pod A router registers the turn
	routerA := NewAgentLLMRouter(provStore, quotaSvc, nil)
	routerA.SetRedisStore(rs)
	routerA.client = upstream.Client()

	// Pod B router has EMPTY local routes map (simulating ClusterIP routing to another Go Pod)
	routerB := NewAgentLLMRouter(provStore, quotaSvc, nil)
	routerB.SetRedisStore(rs)
	routerB.client = upstream.Client()

	// A completed chat leaves a generation but no active turn. Only the
	// short-lived /review and /compact routes own a separate command lease.
	t.Run("idle commands", func(t *testing.T) {
		ctx := t.Context()
		sid := "s-idle"
		if err := rs.Client().Set(ctx, store.RedisKeyAgentTurnLeaseGen(sid), "7", time.Hour).Err(); err != nil {
			t.Fatal(err)
		}
		for _, cmd := range []string{"/review", "/compact"} {
			tid := "idle-" + cmd[1:]
			entry := &LLMRouteEntry{
				SessionID: sid, TurnID: tid, UserID: "u-ops-1", RoleKind: "main", SessionCommand: cmd,
				MainCreds: &AgentCredentials{ProviderID: "p-main", Model: "claude-test", APIProtocol: AgentAPIProtocolAnthropicMessages},
			}
			token, auth, err := routerA.RegisterTurn(entry)
			if err != nil {
				t.Fatal(err)
			}
			check := func(want bool) {
				t.Helper()
				for _, r := range []*AgentLLMRouter{routerA, routerB} {
					got, ok := r.ValidateToken(token, auth)
					if ok != want || (ok && (got.SessionCommand != cmd || time.Until(got.ExpiresAt) > 30*time.Second)) {
						t.Fatalf("command %s valid=%v, want %v", cmd, ok, want)
					}
				}
			}
			check(true)
			if n, err := rs.Client().Exists(ctx, store.RedisKeyAgentTurnActive(sid)).Result(); err != nil || n != 0 {
				t.Fatal("idle command claimed a chat lease")
			}
			if err := rs.Client().Del(ctx, store.RedisKeyAgentTurnLLMToken(sid, tid)).Err(); err != nil {
				t.Fatal(err)
			}
			check(false)
			routerA.UnregisterTurn(token)
			check(false)
		}
	})

	// Seed active turn lease in Valkey {<sid>}
	ctx := context.Background()
	sid, tid := "s-ha-p3", "turn-ha-p3"
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnActive(sid), tid, time.Minute).Err()
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnLeaseGen(sid), "1", time.Hour).Err()

	var emittedStepUsage int32
	turnToken, authToken, err := routerA.RegisterTurn(&LLMRouteEntry{
		SessionID: sid,
		TurnID:    tid,
		UserID:    "u-ops-1",
		RoleKind:  "main",
		MainCreds: &AgentCredentials{
			ProviderID:  "p-main",
			OwnerScope:  AgentProviderOwnerScopePlatform,
			BaseURL:     upstream.URL,
			APIProtocol: AgentAPIProtocolAnthropicMessages,
			AuthStyle:   AgentAuthAPIKey,
			APIKey:      "sk-real-top-secret-key-v1",
			Model:       "claude-test",
		},
		LeaseGeneration: 1,
		Emit: func(event string, _ json.RawMessage) {
			if event == "step_usage" {
				atomic.AddInt32(&emittedStepUsage, 1)
			}
		},
	})
	if err != nil {
		t.Fatalf("RegisterTurn failed: %v", err)
	}

	// 1. Inspect raw Valkey payload: ZERO plaintext api_key / authToken / base_url
	rawMeta, err := mr.Get(store.RedisKeyAgentLLMRoute(turnToken))
	if err != nil {
		t.Fatalf("expected route metadata in Valkey, got err: %v", err)
	}
	for _, secret := range []string{"sk-real-top-secret-key-v1", authToken, upstream.URL, encKeyV1} {
		if strings.Contains(rawMeta, secret) {
			t.Fatalf("Valkey llm_route leaked forbidden secret %q in payload: %s", secret, rawMeta)
		}
	}
	if !strings.Contains(rawMeta, `"token_sha256"`) || !strings.Contains(rawMeta, `"auth_token_sha256"`) || !strings.Contains(rawMeta, `"lease_generation":1`) {
		t.Fatalf("Valkey llm_route missing required metadata fields: %s", rawMeta)
	}

	// 2. Reject any Sidecar-supplied upstream URL override (header or query)
	for _, tc := range []struct {
		name   string
		path   string
		header map[string]string
	}{
		{"header X-Kubea-Upstream-Url", "/v1/messages", map[string]string{"X-Kubea-Upstream-Url": "https://evil.example.com"}},
		{"header X-Base-Url", "/v1/messages", map[string]string{"X-Base-Url": "https://evil.example.com"}},
		{"query upstream_url", "/v1/messages?upstream_url=https://evil.example.com", nil},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+turnToken+tc.path, strings.NewReader(`{"model":"__kubea_main__","messages":[]}`))
		req.Header.Set("x-api-key", authToken)
		for k, v := range tc.header {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		routerB.ServeHTTPProxy(w, req, turnToken, "/v1/messages")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400 rejecting upstream URL override, got %d (%s)", tc.name, w.Code, w.Body.String())
		}
	}

	// 3. Cross-Pod request on Pod B succeeds: reloads & decrypts enc:v2: key in-process, strips X-Kubea-Request-Id
	req1 := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+turnToken+"/v1/messages", strings.NewReader(`{"model":"__kubea_main__","messages":[]}`))
	req1.Header.Set("x-api-key", authToken)
	req1.Header.Set(LLMRouterRequestIDHeader, "req-p3-dedupe-1")
	w1 := httptest.NewRecorder()
	routerB.ServeHTTPProxy(w1, req1, turnToken, "/v1/messages")
	if w1.Code != http.StatusOK {
		t.Fatalf("cross-Pod request on Pod B failed: %d %s", w1.Code, w1.Body.String())
	}

	// 4. Retry SAME X-Kubea-Request-Id on Pod A: must NOT double-bill in quota ledger!
	req1Retry := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+turnToken+"/v1/messages", strings.NewReader(`{"model":"__kubea_main__","messages":[]}`))
	req1Retry.Header.Set("x-api-key", authToken)
	req1Retry.Header.Set(LLMRouterRequestIDHeader, "req-p3-dedupe-1")
	w1Retry := httptest.NewRecorder()
	routerA.ServeHTTPProxy(w1Retry, req1Retry, turnToken, "/v1/messages")
	if w1Retry.Code != http.StatusOK {
		t.Fatalf("retry request on Pod A failed: %d %s", w1Retry.Code, w1Retry.Body.String())
	}
	quotaSvc.mu.Lock()
	ledgerCountAfterRetry := len(quotaSvc.ledger)
	quotaSvc.mu.Unlock()
	if ledgerCountAfterRetry != 1 {
		t.Fatalf("expected exactly 1 billed ledger entry for duplicate X-Kubea-Request-Id, got %d", ledgerCountAfterRetry)
	}

	// 5. Key rotation in PG store is immediately picked up on Pod B without re-registering turn
	encKeyV2, err := cipher.Encrypt("sk-rotated-key-v2")
	if err != nil {
		t.Fatal(err)
	}
	provRepo.mu.Lock()
	pRec := provRepo.providers["p-main"]
	pRec.APIKey = encKeyV2
	provRepo.providers["p-main"] = pRec
	provRepo.mu.Unlock()

	req2 := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+turnToken+"/v1/messages", strings.NewReader(`{"model":"__kubea_main__","messages":[]}`))
	req2.Header.Set("x-api-key", authToken)
	req2.Header.Set(LLMRouterRequestIDHeader, "req-p3-rotated-2")
	w2 := httptest.NewRecorder()
	routerB.ServeHTTPProxy(w2, req2, turnToken, "/v1/messages")
	if w2.Code != http.StatusOK {
		t.Fatalf("rotated key request on Pod B failed: %d %s", w2.Code, w2.Body.String())
	}
	upstreamMu.Lock()
	if len(seenAuthHeaders) < 3 || seenAuthHeaders[0] != "sk-real-top-secret-key-v1" || seenAuthHeaders[2] != "sk-rotated-key-v2" {
		t.Fatalf("unexpected upstream decrypted API keys: %v", seenAuthHeaders)
	}
	for _, h := range seenReqIDHeaders {
		if h != "" {
			t.Fatalf("X-Kubea-Request-Id must be stripped before upstream call, got %q", h)
		}
	}
	upstreamMu.Unlock()

	quotaSvc.mu.Lock()
	ledgerCountDistinct := len(quotaSvc.ledger)
	quotaSvc.mu.Unlock()
	if ledgerCountDistinct != 2 {
		t.Fatalf("expected 2 billed ledger entries for 2 distinct request IDs, got %d", ledgerCountDistinct)
	}

	// 6. Conflicting X-Kubea-Request-Id from another turn -> 409 conflict_error
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnActive("s-other"), "turn-other", time.Minute).Err()
	tok2, auth2, err := routerB.RegisterTurn(&LLMRouteEntry{
		SessionID: "s-other",
		TurnID:    "turn-other",
		UserID:    "u-ops-1",
		MainCreds: &AgentCredentials{
			ProviderID: "p-main", OwnerScope: AgentProviderOwnerScopePlatform,
			BaseURL: upstream.URL, APIProtocol: AgentAPIProtocolAnthropicMessages,
			AuthStyle: AgentAuthAPIKey, APIKey: "sk-rotated-key-v2", Model: "claude-test",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	conflictReq := httptest.NewRequest(http.MethodPost, "/api/agent/internal/llm-router/"+tok2+"/v1/messages", strings.NewReader(`{"model":"__kubea_main__","messages":[]}`))
	conflictReq.Header.Set("x-api-key", auth2)
	conflictReq.Header.Set(LLMRouterRequestIDHeader, "req-p3-dedupe-1")
	wConflict := httptest.NewRecorder()
	routerB.ServeHTTPProxy(wConflict, conflictReq, tok2, "/v1/messages")
	if wConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 on cross-turn X-Kubea-Request-Id reuse, got %d (%s)", wConflict.Code, wConflict.Body.String())
	}

	// 7. Turn stopping/cancelled in {<sid>} immediately revokes cross-Pod route
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnStopping(sid), tid, time.Minute).Err()
	if _, ok := routerB.ValidateToken(turnToken, authToken); ok {
		t.Fatal("cross-Pod ValidateToken must fail closed when turn is stopping")
	}
	_ = rs.Client().Del(ctx, store.RedisKeyAgentTurnStopping(sid)).Err()

	// 8. UnregisterTurn actively DELs {<turnToken>} key in Valkey
	routerA.UnregisterTurn(turnToken)
	if mr.Exists(store.RedisKeyAgentLLMRoute(turnToken)) {
		t.Fatal("UnregisterTurn must actively DEL kubea:agent:llm_route:{<turnToken>}:v1")
	}
	if _, ok := routerB.ValidateToken(turnToken, authToken); ok {
		t.Fatal("ValidateToken must fail after UnregisterTurn DEL")
	}
}

func TestP3_OwnerTakeover_ReplayCatchupAndStaleGenerationFencing(t *testing.T) {
	_, rs := setupP3Miniredis(t)
	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs, PodName: "pod-new"})
	t.Cleanup(func() { SetHARuntime(prevRT) })

	var seenReplayGen string
	var seenAfterSeq string
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/session/") && strings.HasSuffix(r.URL.Path, "/replay") {
			seenReplayGen = r.Header.Get("X-Kubea-Lease-Generation")
			seenAfterSeq = r.URL.Query().Get("after_seq")
			active := true
			_ = json.NewEncoder(w).Encode(SidecarReplayResponse{
				TurnID:            "turn-takeover-1",
				Truncated:         false,
				OldestSeq:         1,
				LatestSeq:         3,
				Active:            &active,
				PendingConfirmIDs: []string{"tu-confirm-1"},
				Events: []SidecarReplayEvent{
					{Seq: 1, TurnID: "turn-takeover-1", Event: "message_delta", Data: json.RawMessage(`{"text":"step 1 text"}`), Timestamp: time.Now().UnixMilli()},
					{EventSeq: 2, Event: "tool_confirm_request", Data: json.RawMessage(`{"tool_use_id":"tu-confirm-1","name":"k8s_rollout_restart","cluster":"TST-1","namespace":"app"}`), TS: time.Now().UnixMilli()},
					{Seq: 3, TurnID: "turn-takeover-1", Event: "thinking_delta", Data: json.RawMessage(`{"text":"waiting approval"}`), Timestamp: time.Now().UnixMilli()},
				},
			})
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer sidecarSrv.Close()

	broker := newAgentTurnBroker(nil, func(string) error { return nil })
	defer broker.Close()
	prevTurns := Turns
	Turns = broker
	t.Cleanup(func() { Turns = prevTurns })

	router := NewAgentLLMRouter(nil, nil, nil)
	router.SetRedisStore(rs)
	agentSvc := &AgentService{
		cfg:       &config.AgentConfig{SidecarURL: sidecarSrv.URL, SidecarToken: "sc-tok"},
		Broker:    broker,
		LLMRouter: router,
	}
	takeoverSvc := NewAgentTurnTakeoverService(agentSvc, nil, rs)
	agentSvc.TurnTakeover = takeoverSvc
	agentSvc.ActionLedger = NewAgentActionLedgerService(nil)

	ctx := context.Background()
	sid, tid := "s-takeover-1", "turn-takeover-1"
	t.Cleanup(func() { clearLocalTurnLeaseGen(sid, tid) })

	// Simulate old owner pod-old holding generation 1
	meta := redisTurnMeta{
		SessionID:       sid,
		TurnID:          tid,
		Title:           "Diagnose OOM",
		OwnerPod:        "pod-old",
		OwnerSidecarURL: sidecarSrv.URL,
		OwnerUserID:     "u-1",
		ActorUserID:     "u-1",
		StartedAtNs:     time.Now().Add(-10 * time.Second).UnixNano(),
		LeaseGeneration: 1,
		NextSeq:         1,
	}
	metaRaw, _ := json.Marshal(meta)
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnActive(sid), tid, time.Minute).Err()
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnMeta(sid), string(metaRaw), 10*time.Minute).Err()
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnLeaseGen(sid), "1", time.Hour).Err()

	turnTok, _, err := router.RegisterTurn(&LLMRouteEntry{
		SessionID: sid, TurnID: tid, UserID: "u-1", LeaseGeneration: 1,
		MainCreds: &AgentCredentials{ProviderID: "p-1", BaseURL: "https://api.example.com", Model: "m-1"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Execute takeover on pod-new
	res, err := takeoverSvc.TakeoverTurn(ctx, TurnTakeoverRequest{
		SessionID:   sid,
		TurnID:      tid,
		NewOwnerPod: "pod-new",
		ActorUserID: "u-1",
	})
	if err != nil {
		t.Fatalf("TakeoverTurn failed: %v", err)
	}
	if res.Status != TakeoverStatusTakenOver || res.LeaseGeneration != 2 || res.ReplayedCount != 3 || res.PendingConfirms != 1 {
		t.Fatalf("unexpected takeover result: %+v", res)
	}
	if seenReplayGen != "2" || seenAfterSeq != "0" {
		t.Fatalf("expected replay request gen=2 after_seq=0, got gen=%q after_seq=%q", seenReplayGen, seenAfterSeq)
	}

	// Verify Valkey route metadata lease_generation was refreshed to 2
	rawRoute, err := rs.Client().Get(ctx, store.RedisKeyAgentLLMRoute(turnTok)).Result()
	if err != nil || !strings.Contains(rawRoute, `"lease_generation":2`) {
		t.Fatalf("expected refreshed llm_route lease_generation=2, got %q (err=%v)", rawRoute, err)
	}

	// Verify adopted LiveTurn is locally bound with replayed pending confirm tool
	gotTID, gotTool, found, hasActive := broker.LookupPendingTool(sid, "tu-confirm-1")
	if !hasActive || !found || gotTID != tid || gotTool != "k8s_rollout_restart" {
		t.Fatalf("LookupPendingTool after takeover = (tid=%q tool=%q found=%v active=%v)", gotTID, gotTool, found, hasActive)
	}

	// Verify old generation (1) is strictly fenced out everywhere
	// a) Step commit with stale gen 1 -> ErrStaleLeaseGeneration
	if _, err := takeoverSvc.CommitTurnStep(ctx, TurnStepCommitRequest{
		SessionID: sid, TurnID: tid, StepID: "step-stale", LeaseGeneration: 1, Status: "committed",
	}); !errors.Is(err, store.ErrStaleLeaseGeneration) {
		t.Fatalf("expected ErrStaleLeaseGeneration for old-gen step commit, got %v", err)
	}
	// b) Control command with stale gen 1 -> 409 stale_generation
	ctrlErr := broker.dispatchCtrlCommand(redisCtrlCommand{
		Kind: "confirm_tool", SessionID: sid, TurnID: tid, LeaseGeneration: 1,
		ActorUserID: "u-1", ToolUseID: "tu-confirm-1", Decision: "allow",
	})
	if status, code, ok := ConfirmErrorHTTPStatus(ctrlErr); !ok || status != http.StatusConflict || code != "stale_generation" {
		t.Fatalf("expected 409 stale_generation for old-gen ctrl cmd, got (%d, %q, %v, err=%v)", status, code, ok, ctrlErr)
	}
	// c) External action prepare with stale gen 1 -> ErrStaleLeaseGeneration
	if _, _, err := agentSvc.ActionLedger.Prepare(ctx, PrepareExternalActionInput{
		SessionID: sid, TurnID: tid, ActionKind: ActionKindK8sWrite, LeaseGeneration: 1,
	}); !errors.Is(err, store.ErrStaleLeaseGeneration) {
		t.Fatalf("expected ErrStaleLeaseGeneration for old-gen action prepare, got %v", err)
	}
	// d) Old-gen Redis Lua event publish / lease renew returns -1 (superseded) and does NOT abort Sidecar turn!
	pubRes, err := turnPublishEventScript.Run(ctx, rs.Client(), []string{
		store.RedisKeyAgentTurnActive(sid), store.RedisKeyAgentTurnMeta(sid), turnEventsRedisKey(sid, tid), store.RedisKeyAgentTurnLeaseGen(sid),
	}, tid, turnActiveTTL.Milliseconds(), string(metaRaw), turnRetain.Milliseconds(), `{"event":"stale"}`, "1").Int()
	if err != nil || pubRes != -1 {
		t.Fatalf("old-gen turnPublishEventScript must return -1 (superseded), got (%d, %v)", pubRes, err)
	}
	var upstreamAborted int32
	oldBroker := newAgentTurnBroker(nil, func(string) error {
		atomic.AddInt32(&upstreamAborted, 1)
		return nil
	})
	defer oldBroker.Close()
	oldTurn := &LiveTurn{sessionID: sid, turnID: tid, broker: oldBroker, leaseStopCh: make(chan struct{})}
	setLocalTurnLeaseGen(sid, tid, 1)
	renewed, lost, superseded := oldTurn.renewLeaseOnceDetailed(sid, tid)
	if renewed || lost || !superseded {
		t.Fatalf("old-gen renewLeaseOnceDetailed = (renewed=%v lost=%v superseded=%v), want (false, false, true)", renewed, lost, superseded)
	}
	oldTurn.triggerGenerationSuperseded()
	if !oldTurn.LeaseLost() || atomic.LoadInt32(&upstreamAborted) != 0 {
		t.Fatalf("superseded old owner must mark LeaseLost without aborting Sidecar turn (aborted=%d)", atomic.LoadInt32(&upstreamAborted))
	}
	setLocalTurnLeaseGen(sid, tid, 2)

	// Verify new generation (2) step commits: fresh -> idempotent retry -> payload conflict
	c1, err := takeoverSvc.CommitTurnStep(ctx, TurnStepCommitRequest{
		SessionID: sid, TurnID: tid, StepID: "step-1", LeaseGeneration: 2, Status: "committed",
		LastEntrySeq: 3, Payload: json.RawMessage(`{"text":"hello"}`),
	})
	if err != nil || c1.Replayed {
		t.Fatalf("fresh gen-2 step commit failed: %+v %v", c1, err)
	}
	c2, err := takeoverSvc.CommitTurnStep(ctx, TurnStepCommitRequest{
		SessionID: sid, TurnID: tid, StepID: "step-1", LeaseGeneration: 2, Status: "committed",
		LastEntrySeq: 3, Payload: json.RawMessage(`{"text":"hello"}`),
	})
	if err != nil || !c2.Replayed {
		t.Fatalf("idempotent gen-2 step retry failed: %+v %v", c2, err)
	}
	if _, err := takeoverSvc.CommitTurnStep(ctx, TurnStepCommitRequest{
		SessionID: sid, TurnID: tid, StepID: "step-1", LeaseGeneration: 2, Status: "committed",
		LastEntrySeq: 3, Payload: json.RawMessage(`{"text":"mutated"}`),
	}); !errors.Is(err, store.ErrStepPayloadConflict) {
		t.Fatalf("expected ErrStepPayloadConflict on mutated payload, got %v", err)
	}
}

func TestP3_OwnerTakeover_UnverifiableOrReplayGapMarksInterrupted(t *testing.T) {
	cases := []struct {
		name       string
		afterSeq   int
		pending    []string
		replayFn   func(ctx context.Context, sidecarURL, sessionID, turnID string, afterSeq int, leaseGen int64) (*SidecarReplayResponse, error)
		wantReason string
	}{
		{
			name:     "replay buffer truncated gap",
			afterSeq: 5,
			replayFn: func(_ context.Context, _, _, _ string, _ int, _ int64) (*SidecarReplayResponse, error) {
				active := true
				return &SidecarReplayResponse{Truncated: true, OldestSeq: 9, LatestSeq: 12, Active: &active}, nil
			},
			wantReason: "replay_gap_detected",
		},
		{
			name:     "sidecar unreachable",
			afterSeq: 0,
			replayFn: func(_ context.Context, _, _, _ string, _ int, _ int64) (*SidecarReplayResponse, error) {
				return nil, errors.New("connection refused")
			},
			wantReason: "sidecar_replay_unavailable",
		},
		{
			name:     "confirm state unverifiable",
			afterSeq: 1,
			pending:  []string{"tu-lost"},
			replayFn: func(_ context.Context, _, _, _ string, _ int, _ int64) (*SidecarReplayResponse, error) {
				active := true
				return &SidecarReplayResponse{Truncated: false, OldestSeq: 1, LatestSeq: 2, Active: &active, PendingConfirmIDs: []string{}}, nil
			},
			wantReason: "confirm_state_unverifiable",
		},
		{
			name:     "sidecar lost turn without terminal event",
			afterSeq: 1,
			replayFn: func(_ context.Context, _, _, _ string, _ int, _ int64) (*SidecarReplayResponse, error) {
				active := false
				return &SidecarReplayResponse{
					Truncated: false, OldestSeq: 1, LatestSeq: 2, Active: &active,
					Events: []SidecarReplayEvent{{EventSeq: 2, Event: "message_delta", Data: json.RawMessage(`{"text":"partial text only"}`)}},
				}, nil
			},
			wantReason: "sidecar_turn_lost_without_terminal",
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mr, rs := setupP3Miniredis(t)
			prevRT := GetHARuntime()
			SetHARuntime(&HARuntime{Redis: rs, PodName: "pod-takeover"})
			t.Cleanup(func() { SetHARuntime(prevRT) })

			broker := newAgentTurnBroker(nil, func(string) error { return nil })
			defer broker.Close()
			router := NewAgentLLMRouter(nil, nil, nil)
			router.SetRedisStore(rs)
			agentSvc := &AgentService{
				cfg:       &config.AgentConfig{SidecarURL: "http://127.0.0.1:19192"},
				Broker:    broker,
				LLMRouter: router,
			}
			svc := NewAgentTurnTakeoverService(agentSvc, nil, rs)
			svc.replayFetch = tc.replayFn

			ctx := context.Background()
			sid := fmt.Sprintf("s-int-%d", i)
			tid := fmt.Sprintf("t-int-%d", i)
			t.Cleanup(func() { clearLocalTurnLeaseGen(sid, tid) })
			meta := redisTurnMeta{
				SessionID:       sid,
				TurnID:          tid,
				OwnerPod:        "pod-dead",
				OwnerSidecarURL: "http://127.0.0.1:19192",
				OwnerUserID:     "u-1",
				StartedAtNs:     time.Now().UnixNano(),
				LeaseGeneration: 1,
				PendingTools:    tc.pending,
				ReplaySeq:       tc.afterSeq,
			}
			metaRaw, _ := json.Marshal(meta)
			_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnActive(sid), tid, time.Minute).Err()
			_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnMeta(sid), string(metaRaw), 10*time.Minute).Err()
			_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnLeaseGen(sid), "1", time.Hour).Err()

			turnTok, _, _ := router.RegisterTurn(&LLMRouteEntry{
				SessionID: sid, TurnID: tid, UserID: "u-1", LeaseGeneration: 1,
				MainCreds: &AgentCredentials{ProviderID: "p-1", BaseURL: "https://api.example.com", Model: "m-1"},
			})

			res, err := svc.TakeoverTurn(ctx, TurnTakeoverRequest{SessionID: sid, TurnID: tid})
			if err != nil {
				t.Fatalf("TakeoverTurn unexpected error: %v", err)
			}
			if res.Status != TakeoverStatusInterrupted || res.Reason != tc.wantReason {
				t.Fatalf("TakeoverTurn = (%+v), want status=interrupted reason=%q", res, tc.wantReason)
			}
			// Active lock released and LLM route key DELeted
			if mr.Exists(store.RedisKeyAgentTurnActive(sid)) {
				t.Fatal("active lock must be released after transitioning to interrupted")
			}
			if mr.Exists(store.RedisKeyAgentLLMRoute(turnTok)) {
				t.Fatal("LLM route key must be DELeted after transitioning to interrupted")
			}
			// Meta must mark Interrupted=true and events must contain turn_interrupted (NEVER done)
			gotMeta := broker.loadRemoteTurnMeta(sid)
			if gotMeta == nil || !gotMeta.Done || !gotMeta.Interrupted {
				t.Fatalf("expected Done=true Interrupted=true meta, got %+v", gotMeta)
			}
			events, _ := rs.Client().LRange(ctx, turnEventsRedisKey(sid, tid), 0, -1).Result()
			joined := strings.Join(events, "\n")
			if strings.Count(joined, `"event":"error"`) != 1 || !strings.Contains(joined, `"code":"turn_interrupted"`) || strings.Contains(joined, `"event":"done"`) {
				t.Fatalf("interrupted turn must emit turn_interrupted and never done: %s", joined)
			}
		})
	}
}

func TestP3_ExternalActionLedger_WeComDedupUnknownAndReconcile(t *testing.T) {
	ctx := context.Background()
	ledger := NewAgentActionLedgerService(nil)

	// 1. State machine transitions & zero-plaintext receipt sanitization
	rec, created, err := ledger.Prepare(ctx, PrepareExternalActionInput{
		ActionID:      "act-sm-1",
		SessionID:     "s-1",
		TurnID:        "t-1",
		ActionKind:    ActionKindK8sWrite,
		TargetSummary: "Deployment/prod/api?key=supersecret123",
		ParamsSHA256:  ComputeParamsSHA256(map[string]any{"replicas": 3, "secret_val": "never-stored"}),
		ApprovalRef:   "appr-single-1",
	})
	if err != nil || !created {
		t.Fatalf("Prepare failed: %+v %v", rec, err)
	}
	if strings.Contains(rec.TargetSummary, "supersecret123") {
		t.Fatalf("TargetSummary leaked webhook key: %q", rec.TargetSummary)
	}
	if _, err := ledger.Transition(ctx, TransitionExternalActionInput{
		ActionID: "act-sm-1", NextStatus: store.AgentExternalActionStatusExecuting,
	}); err != nil {
		t.Fatalf("prepared->executing failed: %v", err)
	}
	// Invalid transition: executing -> reconciled directly must fail
	if _, err := ledger.Transition(ctx, TransitionExternalActionInput{
		ActionID: "act-sm-1", NextStatus: store.AgentExternalActionStatusReconciled,
	}); !errors.Is(err, store.ErrInvalidActionTransition) {
		t.Fatalf("expected ErrInvalidActionTransition for executing->reconciled, got %v", err)
	}
	// Consumed single-approval cannot be reused by a new action
	if _, _, err := ledger.Prepare(ctx, PrepareExternalActionInput{
		ActionID:    "act-sm-reuse-approval",
		SessionID:   "s-1",
		TurnID:      "t-2",
		ActionKind:  ActionKindK8sWrite,
		ApprovalRef: "appr-single-1",
	}); !errors.Is(err, ErrApprovalRefAlreadyConsumed) {
		t.Fatalf("expected ErrApprovalRefAlreadyConsumed on consumed single-approval reuse, got %v", err)
	}
	// ReconcileOrMarkManualReview: executing -> unknown -> reconciled (live read confirms)
	reconciled, err := ledger.ReconcileOrMarkManualReview(ctx, ReconcileActionInput{
		ActionID: "act-sm-1",
		ReadLiveState: func(_ context.Context) (bool, json.RawMessage, error) {
			return true, json.RawMessage(`{"replicas":3,"api_key":"secret-must-redact"}`), nil
		},
	})
	if err != nil || reconciled.Status != store.AgentExternalActionStatusReconciled {
		t.Fatalf("ReconcileOrMarkManualReview(confirmed) = (%+v, %v)", reconciled, err)
	}
	if strings.Contains(string(reconciled.ReceiptJSON), "secret-must-redact") {
		t.Fatalf("receipt leaked sensitive plaintext: %s", string(reconciled.ReceiptJSON))
	}

	// ReconcileOrMarkManualReview when live state cannot confirm -> manual_review
	_, _, _ = ledger.Prepare(ctx, PrepareExternalActionInput{
		ActionID: "act-sm-2", SessionID: "s-1", TurnID: "t-1", ActionKind: ActionKindRemediation, ApprovalRef: "appr-single-2",
	})
	_, _ = ledger.Transition(ctx, TransitionExternalActionInput{ActionID: "act-sm-2", NextStatus: store.AgentExternalActionStatusExecuting})
	_, _ = ledger.Transition(ctx, TransitionExternalActionInput{ActionID: "act-sm-2", NextStatus: store.AgentExternalActionStatusUnknown, ErrorMsg: "timeout"})
	manual, err := ledger.ReconcileOrMarkManualReview(ctx, ReconcileActionInput{
		ActionID: "act-sm-2",
		ReadLiveState: func(_ context.Context) (bool, json.RawMessage, error) {
			return false, nil, errors.New("k8s api unavailable")
		},
	})
	if err != nil || manual.Status != store.AgentExternalActionStatusManualReview {
		t.Fatalf("ReconcileOrMarkManualReview(unconfirmed) = (%+v, %v)", manual, err)
	}

	// 2. End-to-end send_wecom_notification dedupe & post-send receipt-write failure -> unknown (no resend!)
	var sendCalls int32
	webhookURL := withMockWebhookServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		atomic.AddInt32(&sendCalls, 1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	})

	prevNotifyStore := NotifyStore
	ns := newTestNotifierStore(t)
	if _, err := ns.Add("wechat", webhookURL+"?key=secret-wecom-key", "OpsBot"); err != nil {
		t.Fatal(err)
	}
	NotifyStore = ns
	t.Cleanup(func() { NotifyStore = prevNotifyStore })

	prevConsumer := scheduleNotifyTokenConsumer
	scheduleNotifyTokenConsumer = func(tok string) (string, bool, string) {
		return "run-" + tok, true, ""
	}
	t.Cleanup(func() { scheduleNotifyTokenConsumer = prevConsumer })

	agentSvc := &AgentService{
		ActionLedger: NewAgentActionLedgerService(nil),
	}
	scope := &AgentExecutionScope{
		UserID: "u-sched", Actor: "scheduler", IsSuperAdmin: true,
		SessionID: "s-sched-1", TurnID: "t-sched-1", SystemKind: "schedule",
		AllowedMCPTools: []string{mcpToolPrefix + "send_wecom_notification"},
		AllowedClusters: []string{"*"},
	}
	callCtx := withScheduleNotifyRunToken(withAgentExecutionScope(ctx, scope), "tok-dedupe")

	// First send succeeds (1 HTTP call)
	res1, _, err := agentSvc.toolSendWeComNotification(callCtx, &mcp.CallToolRequest{}, agentSendWeComNotificationInput{
		Mode: "markdown", Title: "Daily Report", Content: "All services healthy",
	})
	if err != nil || res1 == nil || res1.IsError {
		t.Fatalf("first send_wecom_notification failed: %+v %v", res1, err)
	}
	if got := atomic.LoadInt32(&sendCalls); got != 1 {
		t.Fatalf("expected 1 webhook HTTP call, got %d", got)
	}

	// Second call with identical run/content is deduped (STILL 1 HTTP call!)
	res2, _, err := agentSvc.toolSendWeComNotification(callCtx, &mcp.CallToolRequest{}, agentSendWeComNotificationInput{
		Mode: "markdown", Title: "Daily Report", Content: "All services healthy",
	})
	if err != nil || res2 == nil || res2.IsError {
		t.Fatalf("deduped send_wecom_notification failed: %+v %v", res2, err)
	}
	if got := atomic.LoadInt32(&sendCalls); got != 1 {
		t.Fatalf("duplicate send_wecom_notification must NOT resend! got %d calls", got)
	}

	// Fault injection: post-send receipt-write failure -> marks unknown, forbids automatic resend!
	agentSvc.ActionLedger.receiptPersistHook = func(string) error {
		return errors.New("simulated pg connection reset after send")
	}
	unkCtx := withScheduleNotifyRunToken(withAgentExecutionScope(ctx, scope), "tok-unk")
	resUnk, _, _ := agentSvc.toolSendWeComNotification(unkCtx, &mcp.CallToolRequest{}, agentSendWeComNotificationInput{
		Mode: "markdown", Title: "Incident Alert", Content: "Pod CrashLoopBackOff",
	})
	if resUnk == nil || !resUnk.IsError {
		t.Fatalf("expected error on post-send receipt failure marking unknown, got %+v", resUnk)
	}
	if got := atomic.LoadInt32(&sendCalls); got != 2 {
		t.Fatalf("expected 2 total webhook calls (1 deduped + 1 unknown), got %d", got)
	}

	// Clear fault hook and retry: MUST remain forbidden because action is unknown!
	agentSvc.ActionLedger.receiptPersistHook = nil
	resRetryUnk, _, _ := agentSvc.toolSendWeComNotification(unkCtx, &mcp.CallToolRequest{}, agentSendWeComNotificationInput{
		Mode: "markdown", Title: "Incident Alert", Content: "Pod CrashLoopBackOff",
	})
	if resRetryUnk == nil || !resRetryUnk.IsError {
		t.Fatalf("retry of unknown action must be forbidden, got %+v", resRetryUnk)
	}
	if got := atomic.LoadInt32(&sendCalls); got != 2 {
		t.Fatalf("unknown action MUST NEVER auto-resend! got %d calls", got)
	}
}

type stubReliabilityActionRepo struct {
	store.AgentReliabilityRepository
	mu      sync.Mutex
	actions map[string]*store.AgentExternalActionRecord
}

func (r *stubReliabilityActionRepo) PrepareExternalAction(_ context.Context, rec *store.AgentExternalActionRecord) (*store.AgentExternalActionRecord, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.actions[rec.ActionID]; ok {
		cp := *existing
		return &cp, false, nil
	}
	cp := *rec
	r.actions[rec.ActionID] = &cp
	out := cp
	return &out, true, nil
}

func (r *stubReliabilityActionRepo) TransitionExternalAction(_ context.Context, actionID string, allowedFrom []string, nextStatus string, receiptJSON json.RawMessage, errMsg string) (*store.AgentExternalActionRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	existing, ok := r.actions[actionID]
	if !ok {
		return nil, store.ErrNotFound
	}
	allowed := false
	for _, f := range allowedFrom {
		if existing.Status == f {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, store.ErrInvalidActionTransition
	}
	existing.Status = nextStatus
	if len(receiptJSON) > 0 {
		existing.ReceiptJSON = receiptJSON
	}
	if errMsg != "" {
		existing.ErrorMsg = errMsg
	}
	cp := *existing
	return &cp, nil
}

func (r *stubReliabilityActionRepo) GetExternalAction(_ context.Context, actionID string) (*store.AgentExternalActionRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	existing, ok := r.actions[actionID]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *existing
	return &cp, nil
}

func (r *stubReliabilityActionRepo) HasConsumedApprovalRef(_ context.Context, approvalRef string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.actions {
		if a.ApprovalRef == approvalRef && a.Status != store.AgentExternalActionStatusPrepared && a.Status != store.AgentExternalActionStatusFailed {
			return true, nil
		}
	}
	return false, nil
}

func TestP3_ReviewFixes_StepCommitDoesNotPoisonReplayCursorAndRepoClearsUnknownGuard(t *testing.T) {
	ctx := context.Background()

	// 1. Multi-turn session: step commit with high transcript LastEntrySeq (53) must NOT poison per-turn SSE replay cursor
	_, rs := setupP3Miniredis(t)
	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs, PodName: "pod-takeover-mt"})
	t.Cleanup(func() { SetHARuntime(prevRT) })

	var capturedAfterSeq string
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAfterSeq = r.URL.Query().Get("after_seq")
		active := true
		_ = json.NewEncoder(w).Encode(SidecarReplayResponse{
			SessionID: "s-multiturn-1",
			TurnID:    "t-multiturn-11",
			Truncated: false,
			OldestSeq: 1,
			LatestSeq: 10,
			Active:    &active,
			Events: []SidecarReplayEvent{
				{Seq: 1, TurnID: "t-multiturn-11", Event: "message_delta", Data: json.RawMessage(`{"text":"hello"}`), Timestamp: time.Now().UnixMilli()},
				{Seq: 2, Event: "thinking_delta", Data: json.RawMessage(`{"text":"2"}`)},
				{Seq: 3, Event: "thinking_delta", Data: json.RawMessage(`{"text":"3"}`)},
				{Seq: 4, Event: "thinking_delta", Data: json.RawMessage(`{"text":"4"}`)},
				{Seq: 5, Event: "thinking_delta", Data: json.RawMessage(`{"text":"5"}`)},
				{Seq: 6, Event: "thinking_delta", Data: json.RawMessage(`{"text":"6"}`)},
				{Seq: 7, Event: "thinking_delta", Data: json.RawMessage(`{"text":"7"}`)},
				{Seq: 8, Event: "thinking_delta", Data: json.RawMessage(`{"text":"8"}`)},
				{Seq: 9, Event: "thinking_delta", Data: json.RawMessage(`{"text":"9"}`)},
				{Seq: 10, TurnID: "t-multiturn-11", Event: "message_delta", Data: json.RawMessage(`{"text":" world"}`), Timestamp: time.Now().UnixMilli()},
			},
		})
	}))
	defer sidecarSrv.Close()

	broker := newAgentTurnBroker(nil, func(string) error { return nil })
	defer broker.Close()
	agentSvc := &AgentService{
		cfg:    &config.AgentConfig{SidecarURL: sidecarSrv.URL},
		Broker: broker,
	}
	svc := NewAgentTurnTakeoverService(agentSvc, nil, rs)

	sid, tid := "s-multiturn-1", "t-multiturn-11"
	t.Cleanup(func() { clearLocalTurnLeaseGen(sid, tid) })
	metaRaw, _ := json.Marshal(redisTurnMeta{
		SessionID:       sid,
		TurnID:          tid,
		OwnerPod:        "pod-old",
		OwnerSidecarURL: sidecarSrv.URL,
		OwnerUserID:     "u-1",
		StartedAtNs:     time.Now().UnixNano(),
		LeaseGeneration: 1,
	})
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnActive(sid), tid, time.Minute).Err()
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnMeta(sid), string(metaRaw), 10*time.Minute).Err()
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnLeaseGen(sid), "1", time.Hour).Err()

	// Commit a step on turn 11 with session-wide transcript LastEntrySeq=53
	if _, err := svc.CommitTurnStep(ctx, TurnStepCommitRequest{
		SessionID:       sid,
		TurnID:          tid,
		StepID:          "s1",
		LeaseGeneration: 1,
		Status:          store.AgentTurnStepStatusCommitted,
		LastEntrySeq:    53,
		Payload:         json.RawMessage(`{"step":1}`),
	}); err != nil {
		t.Fatalf("CommitTurnStep(LastEntrySeq=53) failed: %v", err)
	}
	// Takeover must NOT fail with replay_gap_detected (after_seq stays 0, Sidecar has OldestSeq=1..LatestSeq=10)
	res, err := svc.TakeoverTurn(ctx, TurnTakeoverRequest{SessionID: sid, TurnID: tid})
	if err != nil {
		t.Fatalf("TakeoverTurn failed: %v", err)
	}
	if res.Status != TakeoverStatusTakenOver || res.LeaseGeneration != 2 || res.LatestSeq != 10 {
		t.Fatalf("expected taken_over with LatestSeq=10, got %+v", res)
	}
	if capturedAfterSeq != "0" {
		t.Fatalf("expected replay after_seq=0 (not polluted by LastEntrySeq=53), got %q", capturedAfterSeq)
	}

	// 2. Non-nil repo mode: Transition(unknown -> reconciled) must clear unknownGuard so subsequent Prepare sees reconciled
	repo := &stubReliabilityActionRepo{actions: make(map[string]*store.AgentExternalActionRecord)}
	ledger := NewAgentActionLedgerService(repo)
	if _, created, err := ledger.Prepare(ctx, PrepareExternalActionInput{
		ActionID: "act-pg-guard-1", SessionID: sid, TurnID: tid, ActionKind: ActionKindK8sWrite,
	}); err != nil || !created {
		t.Fatalf("Prepare(repo) failed: created=%v err=%v", created, err)
	}
	if _, err := ledger.Transition(ctx, TransitionExternalActionInput{
		ActionID: "act-pg-guard-1", NextStatus: store.AgentExternalActionStatusExecuting,
	}); err != nil {
		t.Fatalf("prepared->executing failed: %v", err)
	}
	if _, err := ledger.Transition(ctx, TransitionExternalActionInput{
		ActionID: "act-pg-guard-1", NextStatus: store.AgentExternalActionStatusUnknown, ErrorMsg: "timeout",
	}); err != nil {
		t.Fatalf("executing->unknown failed: %v", err)
	}
	if _, err := ledger.ReconcileOrMarkManualReview(ctx, ReconcileActionInput{
		ActionID: "act-pg-guard-1",
		ReadLiveState: func(_ context.Context) (bool, json.RawMessage, error) {
			return true, json.RawMessage(`{"verified":true}`), nil
		},
	}); err != nil {
		t.Fatalf("ReconcileOrMarkManualReview(repo) failed: %v", err)
	}
	// Subsequent Prepare with same action_id must return status=reconciled (not stale unknown from unknownGuard!)
	after, createdAfter, err := ledger.Prepare(ctx, PrepareExternalActionInput{
		ActionID: "act-pg-guard-1", SessionID: sid, TurnID: tid, ActionKind: ActionKindK8sWrite,
	})
	if err != nil || createdAfter || after == nil || after.Status != store.AgentExternalActionStatusReconciled {
		t.Fatalf("Prepare after repo unknown->reconciled = (%+v, created=%v, err=%v), want status=reconciled", after, createdAfter, err)
	}
}
