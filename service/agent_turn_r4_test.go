package service

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func setupR4Miniredis(t *testing.T) (*miniredis.Miniredis, *redis.Client, *store.RedisStore) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	t.Cleanup(func() { _ = rs.Close() })
	return mr, rdb, rs
}

func TestR4_CR01_ActiveMetaAtomicAndNoInactiveResurrection(t *testing.T) {
	savedHA := GetHARuntime()
	savedTurns := Turns
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		Turns = savedTurns
	})

	mr, _, rs := setupR4Miniredis(t)
	SetHARuntime(&HARuntime{Redis: rs, HAEnabled: true, PodName: "pod-a"})
	broker := &agentTurnBroker{turns: map[string]*LiveTurn{}, closeCh: make(chan struct{})}
	Turns = broker

	sid := "s-r4-atomic"
	tid := "turn-r4-1"
	meta := redisTurnMeta{
		SessionID:            sid,
		TurnID:               tid,
		OwnerPod:             "pod-b",
		OwnerSidecarURL:      "http://sidecar-b:19192",
		OwnerUserID:          "system:investigate",
		ActorUserID:          "u-alice",
		IsInitialBindingTurn: true,
		PendingTools:         []string{"tu-1"},
		PendingToolNames:     map[string]string{"tu-1": secretOOBMCPToolName},
		PendingToolMeta: map[string]PendingConfirmMeta{
			"tu-1": {ToolName: secretOOBMCPToolName, Cluster: "TST-1", Namespace: "prod", SecretName: "sec-a"},
		},
		StartedAtNs: time.Now().UnixNano(),
	}
	metaRaw, _ := json.Marshal(meta)

	// 1. activeKey expired + metaKey retained => ALL lookups MUST reject
	_ = mr.Set(store.RedisKeyAgentTurnMeta(sid), string(metaRaw))
	mr.Del(store.RedisKeyAgentTurnActive(sid))

	if _, _, _, found, hasActive := broker.LookupPendingToolMeta(sid, "tu-1"); hasActive || found {
		t.Fatalf("expected LookupPendingToolMeta reject expired activeKey, got hasActive=%v found=%v", hasActive, found)
	}
	if _, _, err := broker.LookupActivePendingForTurn(context.Background(), sid, tid, "tu-1"); !errors.Is(err, ErrK8sOpsConflict) {
		t.Fatalf("expected LookupActivePendingForTurn ErrK8sOpsConflict, got %v", err)
	}
	if got := broker.ActiveTurnID(sid); got != "" {
		t.Fatalf("expected empty ActiveTurnID when activeKey expired, got %q", got)
	}
	if got := broker.OwnerPod(sid); got != "" {
		t.Fatalf("expected empty OwnerPod when activeKey expired, got %q", got)
	}
	if got := broker.OwnerSidecarURL(sid); got != "" {
		t.Fatalf("expected empty OwnerSidecarURL when activeKey expired, got %q", got)
	}
	if broker.IsActiveInitialBindingTurn(sid) {
		t.Fatal("expected IsActiveInitialBindingTurn false when activeKey expired")
	}

	// 2. activeKey restored => remote lookup succeeds with actorUserID
	_ = mr.Set(store.RedisKeyAgentTurnActive(sid), tid)
	gotTID, gotMeta, gotActor, found, hasActive := broker.LookupPendingToolMeta(sid, "tu-1")
	if !hasActive || !found || gotTID != tid || gotActor != "u-alice" || gotMeta.Cluster != "TST-1" {
		t.Fatalf("unexpected lookup with active+meta: tid=%q actor=%q meta=%+v found=%v has=%v", gotTID, gotActor, gotMeta, found, hasActive)
	}

	// 3. Local inactive turn with SAME turnID MUST NOT be resurrected by stale remote meta
	broker.turns[sid] = &LiveTurn{
		sessionID:   sid,
		turnID:      tid,
		ownerUserID: "u-alice",
		stopping:    true,
		pending:     map[string]string{"tu-1": secretOOBMCPToolName},
		pendingMeta: map[string]PendingConfirmMeta{"tu-1": {ToolName: secretOOBMCPToolName, Cluster: "TST-1"}},
		broker:      broker,
	}
	if _, _, _, found, hasActive := broker.LookupPendingToolMeta(sid, "tu-1"); hasActive || found {
		t.Fatalf("stale remote meta must NOT resurrect stopping local turn: has=%v found=%v", hasActive, found)
	}
	if _, _, err := broker.LookupActivePendingForTurn(context.Background(), sid, tid, "tu-1"); !errors.Is(err, ErrK8sOpsConflict) {
		t.Fatalf("expected ErrK8sOpsConflict on stopping local turn, got %v", err)
	}
	if got := broker.ActiveTurnID(sid); got != "" {
		t.Fatalf("expected empty ActiveTurnID on stopping local turn, got %q", got)
	}
	if got := broker.OwnerPod(sid); got != "" {
		t.Fatalf("expected empty OwnerPod on stopping local turn, got %q", got)
	}
	if got := broker.OwnerSidecarURL(sid); got != "" {
		t.Fatalf("expected empty OwnerSidecarURL on stopping local turn, got %q", got)
	}
	if broker.IsActiveInitialBindingTurn(sid) {
		t.Fatal("expected IsActiveInitialBindingTurn false on stopping local turn")
	}

	// 4. Local active turn with missing/mismatched Redis activeKey MUST fail closed
	broker.turns[sid].stopping = false
	_ = mr.Set(store.RedisKeyAgentTurnActive(sid), "turn-other")
	if _, _, _, found, hasActive := broker.LookupPendingToolMeta(sid, "tu-1"); hasActive || found {
		t.Fatalf("expected fail-closed when Redis activeKey mismatches local turn: has=%v found=%v", hasActive, found)
	}
}

func TestR4_CR01_CommitSecretChangeRecheckAfterBlockedGet(t *testing.T) {
	savedHA := GetHARuntime()
	savedOOB := AgentSecretOOB
	savedTurns := Turns
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		AgentSecretOOB = savedOOB
		Turns = savedTurns
	})

	mr, _, rs := setupR4Miniredis(t)
	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, Redis: rs, HAEnabled: true})

	alice := seedIAMUserWithPerms(t, repo, "u-alice", "alice", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}, NamespacePermissions: map[string][]string{"prod": {"secret.write"}}},
	})

	cases := []struct {
		name            string
		createIfMissing bool
		secretName      string
	}{
		{name: "update_path", createIfMissing: false, secretName: "existing-sec"},
		{name: "create_path", createIfMissing: true, secretName: "new-sec"},
		{name: "stop", secretName: "stop-sec"},
		{name: "deleted", createIfMissing: true, secretName: "deleted-sec"},
		{name: "revoked", secretName: "revoked-sec"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var fc *k8sfake.Clientset
			if tc.createIfMissing {
				fc = k8sfake.NewSimpleClientset()
			} else {
				fc = k8sfake.NewSimpleClientset(&corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: tc.secretName, Namespace: "prod"},
					Data:       map[string][]byte{"K": []byte("original")},
				})
			}

			enteredGet := make(chan struct{}, 1)
			releaseGet := make(chan struct{})
			var gateOnce atomic.Bool
			var createCalls, updateCalls atomic.Int32

			fc.PrependReactor("get", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
				if gateOnce.CompareAndSwap(false, true) {
					enteredGet <- struct{}{}
					<-releaseGet
					if tc.createIfMissing {
						return true, nil, apierrors.NewNotFound(corev1.Resource("secrets"), tc.secretName)
					}
				}
				return false, nil, nil
			})
			fc.PrependReactor("create", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
				createCalls.Add(1)
				return false, nil, nil
			})
			fc.PrependReactor("update", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
				updateCalls.Add(1)
				return false, nil, nil
			})

			oob := NewAgentSecretOOBStore()
			oob.clientFn = func(string) (kubernetes.Interface, error) { return fc, nil }
			AgentSecretOOB = oob

			broker := &agentTurnBroker{turns: map[string]*LiveTurn{}, closeCh: make(chan struct{})}
			Turns = broker
			sid := "s-oob-block-" + tc.name
			tid := "turn-block-" + tc.name
			turn := &LiveTurn{
				sessionID:      sid,
				turnID:         tid,
				ownerUserID:    "u-alice",
				actorUserID:    "u-alice",
				defaultCluster: "TST-1",
				pending:        map[string]string{"tu-1": secretOOBMCPToolName},
				pendingMeta: map[string]PendingConfirmMeta{
					"tu-1": {ToolName: secretOOBMCPToolName, Cluster: "TST-1", Namespace: "prod", SecretName: tc.secretName},
				},
				broker: broker,
			}
			installOOBSession(t, sid)
			broker.turns[sid] = turn
			_ = mr.Set(store.RedisKeyAgentTurnActive(sid), tid)
			metaRaw, _ := json.Marshal(turn.buildRedisMetaLocked(0))
			_ = mr.Set(store.RedisKeyAgentTurnMeta(sid), string(metaRaw))

			// Prepare ticket directly (avoid triggering the gate during Prepare)
			ticket := agentSecretOOBTicket{
				TicketID:        "tkt-block-" + tc.name,
				UserID:          "u-alice",
				SessionID:       sid,
				TurnID:          tid,
				ToolUseID:       "tu-1",
				Cluster:         "TST-1",
				Namespace:       "prod",
				Name:            tc.secretName,
				CreateIfMissing: tc.createIfMissing,
				CreatedAt:       time.Now().UTC(),
				ExpiresAt:       time.Now().UTC().Add(5 * time.Minute),
			}
			if err := oob.saveTicket(context.Background(), ticket); err != nil {
				t.Fatal(err)
			}

			errCh := make(chan error, 1)
			go func() {
				_, cerr := oob.CommitSecretChange(context.Background(), alice, ticket.TicketID, CommitSecretChangeRequest{
					TurnID: tid,
					Values: map[string]string{"K": "should-never-land"},
				})
				errCh <- cerr
			}()

			<-enteredGet
			switch tc.name {
			case "stop":
				release, err := fenceStoppingTurn(sid, tid)
				if err != nil {
					close(releaseGet)
					t.Fatal(err)
				}
				defer release()
			case "deleted":
				delete(Agent.Sessions.sessions, sid)
			case "revoked":
				repo.mu.Lock()
				delete(repo.roles, "r-clus-u-alice-TST-1")
				repo.mu.Unlock()
			default:
				mr.Del(store.RedisKeyAgentTurnActive(sid))
			}
			close(releaseGet)

			if cerr := <-errCh; cerr == nil {
				t.Fatalf("expected CommitSecretChange to reject changed authority during Get")
			}
			if createCalls.Load() != 0 || updateCalls.Load() != 0 {
				t.Fatalf("expected 0 K8s writes, got create=%d update=%d", createCalls.Load(), updateCalls.Load())
			}
			if !tc.createIfMissing {
				sec, _ := fc.CoreV1().Secrets("prod").Get(context.Background(), tc.secretName, metav1.GetOptions{})
				if string(sec.Data["K"]) != "original" {
					t.Fatalf("existing secret mutated: %q", string(sec.Data["K"]))
				}
			}
		})
	}
}

func TestR4_CR02_UnifiedAuthoritativeTurnCluster(t *testing.T) {
	pMulti := &store.Principal{
		User: store.UserSummary{ID: "u-multi"},
		ClusterGrants: map[string]*store.ClusterGrant{
			"CL-A": {ClusterPermissions: []string{"agent.chat"}},
			"CL-B": {ClusterPermissions: []string{"agent.chat"}},
		},
	}
	pOnlyA := &store.Principal{
		User: store.UserSummary{ID: "u-only-a"},
		ClusterGrants: map[string]*store.ClusterGrant{
			"CL-A": {ClusterPermissions: []string{"agent.chat"}},
		},
	}

	// Explicit B overrides Session A for authorized multi-cluster principal
	if got, err := ResolveAuthoritativeTurnCluster(nil, pMulti, "CL-B", "CL-A"); err != nil || got != "CL-B" {
		t.Fatalf("expected CL-B, got %q err=%v", got, err)
	}
	// "default" alias strips to session cluster CL-A
	if got, err := ResolveAuthoritativeTurnCluster(nil, pMulti, "default", "CL-A"); err != nil || got != "CL-A" {
		t.Fatalf("expected default alias -> CL-A, got %q err=%v", got, err)
	}
	if got, err := ResolveAuthoritativeTurnCluster(nil, pOnlyA, "default", "CL-A"); err != nil || got != "CL-A" {
		t.Fatalf("expected default alias -> CL-A for single-cluster user, got %q err=%v", got, err)
	}
	// Unauthorized explicit CL-B fails
	if _, err := ResolveAuthoritativeTurnCluster(nil, pOnlyA, "CL-B", "CL-A"); err == nil {
		t.Fatal("expected unauthorized CL-B rejected for pOnlyA")
	}

	// resolveChatDefaultCluster prioritizes execScope.TargetCluster FIRST
	scopeB := BuildAgentExecutionScope(pMulti, "CL-B")
	gotDef := resolveChatDefaultCluster(
		&AgentChatRequest{Context: &AgentChatContext{Cluster: "default"}, SourceCluster: "CL-A"},
		&AgentSession{SourceCluster: "CL-A"},
		scopeB,
	)
	if gotDef != "CL-B" {
		t.Fatalf("expected resolveChatDefaultCluster to prefer execScope.TargetCluster CL-B, got %q", gotDef)
	}

	// applyPendingDelta treats "" and "default" alias as turn defaultCluster for Secret OOB
	pending := map[string]string{}
	pmeta := map[string]PendingConfirmMeta{}
	applyPendingDelta(pending, pmeta, "tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-alias","name":"mcp__kubea__k8s_prepare_secret_update","input":{"cluster":"default","namespace":"prod","name":"s1"}}`), "CL-B")
	if pmeta["tu-alias"].Cluster != "CL-B" {
		t.Fatalf("expected default alias normalized to CL-B in pendingMeta, got %q", pmeta["tu-alias"].Cluster)
	}
}

func TestR4_H01_AllFivePaths(t *testing.T) {
	savedHA := GetHARuntime()
	savedTurns := Turns
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		Turns = savedTurns
	})

	mr, _, rs := setupR4Miniredis(t)
	SetHARuntime(&HARuntime{Redis: rs, HAEnabled: true, PodName: "pod-a"})

	// Path 1: IsSidecarStopConfirmedGone NEVER returns true for dial/DNS/refused/timeout
	stopErrs := []error{
		context.DeadlineExceeded,
		&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
		&net.DNSError{Err: "no such host", Name: "sidecar-x"},
		errors.New("network is unreachable"),
	}
	for _, e := range stopErrs {
		if IsSidecarStopConfirmedGone(e) {
			t.Fatalf("IsSidecarStopConfirmedGone must return false for %v", e)
		}
	}

	// Path 1b: StopTurn fallback on confirmed 404 calls clearOwnerSidecarLease
	broker := &agentTurnBroker{
		turns:   map[string]*LiveTurn{},
		closeCh: make(chan struct{}),
		stopUpstreamTurnAt: func(sid, tid, _ string) error {
			return newConfirmErr(http.StatusNotFound, "turn_not_found", "not found")
		},
	}
	t.Cleanup(broker.Close)
	_ = mr.Set(store.RedisKeyAgentTurnActive("s-404"), "turn-404")
	m404, _ := json.Marshal(redisTurnMeta{SessionID: "s-404", OwnerSidecarURL: "http://127.0.0.1:19192", TurnID: "turn-404", OwnerPod: "pod-b", StartedAtNs: time.Now().UnixNano()})
	_ = mr.Set(store.RedisKeyAgentTurnMeta("s-404"), string(m404))
	_ = broker.StopTurn("s-404", "turn-404")
	if active, _ := mr.Get(store.RedisKeyAgentTurnActive("s-404")); active != "" {
		t.Fatalf("expected 404 StopTurn fallback to clear active lease, got %q", active)
	}

	// Path 2: mirrorMetaOnlyToRedis loss MUST unlock t.redisMu before calling triggerLeaseLost (zero deadlock)
	noDeadlock := make(chan bool, 1)
	broker.stopUpstreamTurnAt = func(sid, tid, _ string) error {
		if sid == "s-dl" {
			tObj := broker.turns[sid]
			if tObj != nil {
				locked := tObj.redisMu.TryLock()
				if locked {
					tObj.redisMu.Unlock()
				}
				noDeadlock <- locked
			}
		}
		return nil
	}
	dlTurn := &LiveTurn{
		sessionID:   "s-dl",
		turnID:      "turn-old",
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{},
		pendingMeta: map[string]PendingConfirmMeta{},
		broker:      broker,
	}
	broker.turns["s-dl"] = dlTurn
	_ = mr.Set(store.RedisKeyAgentTurnActive("s-dl"), "turn-new")
	dlTurn.mirrorMetaOnlyToRedis("s-dl", redisTurnMeta{SessionID: "s-dl", TurnID: "turn-old"})
	select {
	case unlocked := <-noDeadlock:
		if !unlocked {
			t.Fatal("t.redisMu was still held inside triggerLeaseLost callback")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("deadlock or missing triggerLeaseLost in mirrorMetaOnlyToRedis")
	}

	// Path 3: listRemoteRunningTurnsV2 preserves sid|B when local holds stale turn-a
	_ = mr.Set(store.RedisKeyAgentTurnActive("s-v2"), "turn-b")
	mV2, _ := json.Marshal(redisTurnMeta{SessionID: "s-v2", TurnID: "turn-b", OwnerPod: "pod-b", StartedAtNs: time.Now().UnixNano()})
	_ = mr.Set(store.RedisKeyAgentTurnMeta("s-v2"), string(mV2))
	_ = addRunningTurnIndex(context.Background(), rs, "s-v2", "turn-b")
	_ = rs.Client().SAdd(context.Background(), store.RedisKeyAgentRunningTurnsV2(), runningTurnMember("s-v2", "turn-stale")).Err()
	staleLocal := &LiveTurn{
		sessionID:   "s-v2",
		turnID:      "turn-a",
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{},
		pendingMeta: map[string]PendingConfirmMeta{},
		broker:      broker,
	}
	broker.turns["s-v2"] = staleLocal
	first := broker.Running()
	if len(first) != 1 || first[0].TurnID != "turn-b" {
		t.Fatalf("wrong first summary: %+v", first)
	}
	if ok, _ := rs.Client().SIsMember(context.Background(), store.RedisKeyAgentRunningTurnsV2(), runningTurnMember("s-v2", "turn-b")).Result(); !ok {
		t.Fatal("running:v2 MUST preserve sid|turn-b when Redis confirms turn-b even though local holds stale turn-a")
	}
	if ok, _ := rs.Client().SIsMember(context.Background(), store.RedisKeyAgentRunningTurnsV2(), runningTurnMember("s-v2", "turn-stale")).Result(); ok {
		t.Fatal("running:v2 must reap sid|turn-stale")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !staleLocal.LeaseLost() {
		time.Sleep(10 * time.Millisecond)
	}
	if !staleLocal.LeaseLost() {
		t.Fatal("expected stale local turn-a to have triggerLeaseLost called asynchronously")
	}

	// Path 5: VerifyActiveTurnOwnership rejects lease-lost interactive write MCP
	Turns = broker
	lostScope := &AgentExecutionScope{
		UserID:          "u-alice",
		SessionID:       "s-v2",
		TurnID:          "turn-a",
		IsSuperAdmin:    true,
		TargetCluster:   "TST-1",
		AllowedMCPTools: []string{mcpToolPrefix + "k8s_rollout_restart"},
	}
	if _, err := authorizeMCPTool(withAgentExecutionScope(context.Background(), lostScope), "k8s_rollout_restart", "TST-1", "prod"); err == nil {
		t.Fatal("expected lease-lost interactive write MCP rejected")
	}
	missingTurnScope := &AgentExecutionScope{
		UserID:          "u-alice",
		SessionID:       "s-v2",
		TurnID:          "",
		IsSuperAdmin:    true,
		TargetCluster:   "TST-1",
		AllowedMCPTools: []string{mcpToolPrefix + "host_exec"},
	}
	if _, err := authorizeMCPTool(withAgentExecutionScope(context.Background(), missingTurnScope), "host_exec", "TST-1", ""); err == nil {
		t.Fatal("expected missing TurnID on interactive write MCP rejected in HA mode")
	}

	// Path 4: mirrorFinishToRedis & publishForTurn fail closed when Redis errors
	mr.Close()
	errTurn := &LiveTurn{
		sessionID:   "s-err",
		turnID:      "turn-err",
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{},
		pendingMeta: map[string]PendingConfirmMeta{},
		broker:      broker,
	}
	_, subCh, unsub := errTurn.Subscribe()
	defer unsub()
	if ok := errTurn.publishForTurn("turn-err", "tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-err","name":"Bash"}`)); ok {
		t.Fatal("expected publishForTurn to return false on Redis error")
	}
	if len(errTurn.pending) != 0 {
		t.Fatalf("expected pending untouched on Redis error, got %+v", errTurn.pending)
	}
	select {
	case ev := <-subCh:
		t.Fatalf("pending event must not fan out on Redis error, got %+v", ev)
	default:
	}
	if accepted := errTurn.mirrorFinishToRedis(); accepted {
		t.Fatal("expected mirrorFinishToRedis to return false on Redis error")
	}
}

func TestR4_H02_ActorSeparationAndUnattendedRegistrationAndAbort(t *testing.T) {
	prevTurns := Turns
	prevAgent := Agent
	prevHA := GetHARuntime()
	t.Cleanup(func() {
		Turns = prevTurns
		Agent = prevAgent
		SetHARuntime(prevHA)
	})

	mr, _, rs := setupR4Miniredis(t)
	SetHARuntime(&HARuntime{Redis: rs, HAEnabled: true, PodName: "pod-a"})

	var confirmHits atomic.Int32
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/confirm") {
			confirmHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer sidecar.Close()

	svc := setupDualSidecarTestService(t, sidecar.URL, "tok")
	// Re-apply HA runtime since setupDualSidecarTestService clears it
	SetHARuntime(&HARuntime{Redis: rs, HAEnabled: true, PodName: "pod-a"})
	Agent = svc

	// 1. Human follow-up on system:investigate session separates sessionOwner vs actorUserID
	sysSess := svc.Sessions.CreateWithMeta("system:investigate", "alert", AgentSessionKindInvestigate, "TST-1", "prod", "r1", "p1", "P1", "m1", "high")
	broker := &agentTurnBroker{
		turns:   map[string]*LiveTurn{},
		closeCh: make(chan struct{}),
		chat: func(_ context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
			emit("tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-h","name":"Bash"}`))
			time.Sleep(150 * time.Millisecond)
			return nil
		},
		stopUpstreamTurnAt: func(string, string, string) error { return nil },
	}
	Turns = broker

	humanTurn, err := broker.Start(&AgentChatRequest{
		SessionID:   sysSess.ID,
		Message:     "follow up",
		OwnerUserID: "u-alice",
	}, "follow up")
	if err != nil {
		t.Fatal(err)
	}
	owner, _, _ := humanTurn.OwnershipSnapshot()
	if owner != "system:investigate" {
		t.Fatalf("expected sessionOwner preserved as system:investigate, got %q", owner)
	}
	humanTurn.mu.Lock()
	actor := humanTurn.actorUserID
	humanTurn.mu.Unlock()
	if actor != "u-alice" {
		t.Fatalf("expected actorUserID=u-alice, got %q", actor)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		humanTurn.mu.Lock()
		_, hasTU := humanTurn.pending["tu-h"]
		humanTurn.mu.Unlock()
		if hasTU {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Bob rejected with 403
	if _, _, _, verr := broker.ValidateConfirmForTurn(context.Background(), "u-bob", sysSess.ID, humanTurn.TurnID(), "tu-h", "allow", "", nil); verr == nil {
		t.Fatal("expected u-bob rejected on u-alice follow-up turn")
	} else if st, code, _ := ConfirmErrorHTTPStatus(verr); st != http.StatusForbidden || code != "confirm_actor_mismatch" {
		t.Fatalf("expected 403 confirm_actor_mismatch for bob, got %d %q", st, code)
	}
	// Alice allowed
	if _, _, _, verr := broker.ValidateConfirmForTurn(context.Background(), "u-alice", sysSess.ID, humanTurn.TurnID(), "tu-h", "allow", "", nil); verr != nil {
		t.Fatalf("expected u-alice allowed on own follow-up turn, got %v", verr)
	}
	for !humanTurn.Done() {
		time.Sleep(10 * time.Millisecond)
	}

	// 2. Unattended auto-deny WITHOUT manual Turns pre-seeding
	mr.Del(store.RedisKeyAgentTurnActive(sysSess.ID))
	unattReq := &AgentChatRequest{SessionID: sysSess.ID, OwnerUserID: "system:investigate", Message: "auto check"}
	_, _, _, err = runUnattendedChatWithUsage(
		context.Background(),
		func(_ context.Context, r *AgentChatRequest, emit func(string, json.RawMessage)) error {
			emit("resolved", json.RawMessage(`{"session_id":"`+sysSess.ID+`"}`))
			emit("tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-auto","name":"Bash"}`))
			emit("message_delta", json.RawMessage(`{"text":"unattended ok"}`))
			emit("done", json.RawMessage(`{}`))
			return nil
		},
		svc.ConfirmTool,
		unattReq,
	)
	if err != nil {
		t.Fatalf("expected unattended auto-deny without manual pre-seeding to succeed, got %v", err)
	}
	if confirmHits.Load() != 1 {
		t.Fatalf("expected 1 confirm auto-deny call, got %d", confirmHits.Load())
	}
	if active, _ := mr.Get(store.RedisKeyAgentTurnActive(sysSess.ID)); active != "" {
		t.Fatalf("expected unattended finish() to release activeKey, got %q", active)
	}

	// 3. Confirm failure triggers immediate bounded abort
	var ctxCanceled atomic.Bool
	var stopCalled atomic.Bool
	broker.stopUpstreamTurnAt = func(sid, tid, _ string) error {
		stopCalled.Store(true)
		return nil
	}
	_, _, _, err = runUnattendedChatWithUsage(
		context.Background(),
		func(ctx context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
			emit("resolved", json.RawMessage(`{"session_id":"`+sysSess.ID+`"}`))
			emit("tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-fail","name":"Bash"}`))
			select {
			case <-ctx.Done():
				ctxCanceled.Store(true)
				return ctx.Err()
			case <-time.After(2 * time.Second):
				return nil
			}
		},
		func(context.Context, string, string, string, string) error {
			return errors.New("confirm backend down")
		},
		&AgentChatRequest{SessionID: sysSess.ID, OwnerUserID: "system:investigate", Message: "fail check"},
	)
	if err == nil || !ctxCanceled.Load() {
		t.Fatalf("expected bounded abort on confirm failure, err=%v canceled=%v", err, ctxCanceled.Load())
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !stopCalled.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	if !stopCalled.Load() {
		t.Fatal("expected StopTurn invoked on confirm failure")
	}
}

func TestR4_H06_IsActiveInitialBindingTurnLifecycle(t *testing.T) {
	prevTurns := Turns
	prevAgent := Agent
	prevHA := GetHARuntime()
	t.Cleanup(func() {
		Turns = prevTurns
		Agent = prevAgent
		SetHARuntime(prevHA)
	})

	_, _, rs := setupR4Miniredis(t)
	SetHARuntime(&HARuntime{Redis: rs, HAEnabled: true, PodName: "pod-a"})
	svc := setupDualSidecarTestService(t, "http://127.0.0.1:19192", "tok")
	SetHARuntime(&HARuntime{Redis: rs, HAEnabled: true, PodName: "pod-a"})
	Agent = svc

	sess := svc.Sessions.CreateWithOwner("u-alice", "First Binding", "", "", "", "", "")
	hold := make(chan struct{})
	broker := &agentTurnBroker{
		turns:   map[string]*LiveTurn{},
		closeCh: make(chan struct{}),
		chat: func(_ context.Context, _ *AgentChatRequest, _ func(string, json.RawMessage)) error {
			<-hold
			return nil
		},
	}
	Turns = broker

	// 1. Turn started while SdkSessionID=="" => IsActiveInitialBindingTurn=true
	t1, err := broker.Start(&AgentChatRequest{SessionID: sess.ID, OwnerUserID: "u-alice", Message: "first"}, "first")
	if err != nil {
		t.Fatal(err)
	}
	if !broker.IsActiveInitialBindingTurn(sess.ID) {
		t.Fatal("expected IsActiveInitialBindingTurn=true during initial unbound turn")
	}
	// Simulate init persisting SdkSessionID mid-turn => flag MUST stay true for t1
	if err := svc.Sessions.TouchAfterTurn(sess.ID, "pi:bound-r4", "p1", "P1", "m1", "high", 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if !broker.IsActiveInitialBindingTurn(sess.ID) {
		t.Fatal("expected IsActiveInitialBindingTurn to remain true while initial turn t1 is still active")
	}
	close(hold)
	for !t1.Done() || broker.ActiveTurnID(sess.ID) != "" {
		time.Sleep(10 * time.Millisecond)
	}
	if broker.IsActiveInitialBindingTurn(sess.ID) {
		t.Fatal("expected IsActiveInitialBindingTurn=false after t1 finishes even with zero usage")
	}

	// 2. Second turn on already-bound zero-usage session => IsActiveInitialBindingTurn=false
	hold2 := make(chan struct{})
	broker.chat = func(_ context.Context, _ *AgentChatRequest, _ func(string, json.RawMessage)) error {
		<-hold2
		return nil
	}
	t2, err := broker.Start(&AgentChatRequest{SessionID: sess.ID, OwnerUserID: "u-alice", Message: "second"}, "second")
	if err != nil {
		t.Fatal(err)
	}
	if broker.IsActiveInitialBindingTurn(sess.ID) {
		t.Fatal("expected IsActiveInitialBindingTurn=false on already-bound zero-usage session")
	}
	close(hold2)
	for !t2.Done() {
		time.Sleep(10 * time.Millisecond)
	}
}

func TestR4_FixAll_SanitizedErrorsAndTimeout(t *testing.T) {
	savedHA := GetHARuntime()
	savedTurns := Turns
	savedAgent := Agent
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		Turns = savedTurns
		Agent = savedAgent
	})

	// 1. VerifyActiveTurnOwnership 503 hides raw Redis error
	mr, _, rs := setupR4Miniredis(t)
	addr := mr.Addr()
	mr.Close()
	SetHARuntime(&HARuntime{Redis: rs, HAEnabled: true, PodName: "pod-a"})
	broker := &agentTurnBroker{turns: map[string]*LiveTurn{}, closeCh: make(chan struct{})}
	Turns = broker
	t.Cleanup(broker.Close)
	err := broker.VerifyActiveTurnOwnership(context.Background(), "s-san", "t-san")
	status, code, ok := ConfirmErrorHTTPStatus(err)
	if !ok || status != http.StatusServiceUnavailable || code != "turn_lease_check_failed" {
		t.Fatalf("expected 503 turn_lease_check_failed, got status=%d code=%s err=%v", status, code, err)
	}
	if strings.Contains(err.Error(), addr) || strings.Contains(strings.ToLower(err.Error()), "refused") || strings.Contains(strings.ToLower(err.Error()), "dial") {
		t.Fatalf("VerifyActiveTurnOwnership leaked raw Redis error: %v", err)
	}

	// 2. stopSidecarSessionTurnAt hides internal URL and raw dial/timeout error
	svc := setupDualSidecarTestService(t, "http://127.0.0.1:19999", "tok")
	err = svc.stopSidecarSessionTurnAt("s-san", "t-san", "http://10.96.0.42:19192")
	status, code, ok = ConfirmErrorHTTPStatus(err)
	if !ok || (status != http.StatusServiceUnavailable && status != http.StatusGatewayTimeout) {
		t.Fatalf("expected 503/504 from unreachable stop, got status=%d code=%s err=%v", status, code, err)
	}
	if strings.Contains(err.Error(), "http://") || strings.Contains(err.Error(), "10.96.0.42") || strings.Contains(strings.ToLower(err.Error()), "dial") {
		t.Fatalf("stopSidecarSessionTurnAt leaked internal URL/transport error: %v", err)
	}

	// 3. SessionMessagesAuthorized applies bounded deadline and sanitizes errors
	sess := svc.Sessions.CreateWithOwner("u-alice", "Hist", "", "", "", "", "")
	if err := svc.Sessions.TouchAfterTurn(sess.ID, "pi:hist-san", "p1", "P1", "m1", "high", 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	var sawDeadline atomic.Bool
	prevClient := agentSidecarHTTPClient
	agentSidecarHTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			dl, ok := req.Context().Deadline()
			if ok && time.Until(dl) > 0 && time.Until(dl) <= 16*time.Second {
				sawDeadline.Store(true)
			}
			return nil, errors.New("dial tcp 10.96.0.42:19192: connect: connection refused")
		}),
	}
	t.Cleanup(func() { agentSidecarHTTPClient = prevClient })
	_, herr := svc.SessionMessagesAuthorized(context.Background(), sess.ID, SessionMessagesAuth{})
	if !sawDeadline.Load() {
		t.Fatal("expected SessionMessagesAuthorized to enforce bounded context deadline when caller has none")
	}
	if herr == nil {
		t.Fatal("expected sanitized SessionHistoryError")
	}
	if strings.Contains(herr.Error(), "http://") || strings.Contains(herr.Error(), "10.96.0.42") || strings.Contains(strings.ToLower(herr.Error()), "dial") {
		t.Fatalf("SessionMessagesAuthorized leaked raw transport error: %v", herr)
	}
}

func TestR4_FixAll_OOBCrossClusterTurnScopeAndAlias(t *testing.T) {
	savedHA := GetHARuntime()
	savedTurns := Turns
	savedAgent := Agent
	savedOOB := AgentSecretOOB
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		Turns = savedTurns
		Agent = savedAgent
		AgentSecretOOB = savedOOB
	})

	SetHARuntime(nil)
	svc := setupDualSidecarTestService(t, "http://127.0.0.1:19192", "tok")
	Agent = svc

	pMulti := &store.Principal{
		User: store.UserSummary{ID: "u-alice", Username: "alice", Status: "active"},
		ClusterGrants: map[string]*store.ClusterGrant{
			"CL-A": {ClusterPermissions: []string{"agent.chat", "secret.write"}},
			"CL-B": {ClusterPermissions: []string{"agent.chat", "secret.write"}},
		},
	}
	// StripDefaultClusterAlias
	if got := StripDefaultClusterAlias("default"); got != "" {
		t.Fatalf("expected default alias stripped, got %q", got)
	}
	// Error fallback must NOT leak raw unauthorized cluster
	scopeOnlyA := &AgentExecutionScope{UserID: "u-bob", AllowedClusters: []string{"CL-A"}}
	if got := resolveChatDefaultCluster(&AgentChatRequest{Context: &AgentChatContext{Cluster: "CL-B"}}, &AgentSession{SourceCluster: "CL-A"}, scopeOnlyA); got != "" {
		t.Fatalf("expected empty cluster on ResolveAuthoritativeTurnCluster error, got %q", got)
	}
	if got := computeInitDefaultCluster(&AgentChatRequest{Context: &AgentChatContext{Cluster: "CL-B"}, ExecutionScope: scopeOnlyA}); got != "" {
		t.Fatalf("expected empty init cluster on ResolveAuthoritativeTurnCluster error, got %q", got)
	}

	// Cross-cluster Secret CL-A rejected on CL-B-bound turn BEFORE issuing ticket or touching K8s
	sess := svc.Sessions.CreateWithOwner("u-alice", "CrossCluster", "CL-A", "", "", "", "")
	broker := &agentTurnBroker{turns: map[string]*LiveTurn{}, closeCh: make(chan struct{})}
	Turns = broker
	t.Cleanup(broker.Close)
	live := &LiveTurn{
		sessionID:      sess.ID,
		turnID:         "turn-clb",
		ownerUserID:    "u-alice",
		actorUserID:    "u-alice",
		defaultCluster: "CL-B",
		sourceCluster:  "CL-B",
		pending:        map[string]string{},
		pendingMeta:    map[string]PendingConfirmMeta{},
		subs:           map[int]chan TurnEvent{},
		broker:         broker,
	}
	applyPendingDelta(live.pending, live.pendingMeta, "tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-cross","name":"mcp__kubea__k8s_prepare_secret_update","input":{"cluster":"CL-A","namespace":"prod","name":"db-secret"}}`), "CL-B")
	if live.pendingMeta["tu-cross"].Cluster != "CL-A" {
		t.Fatalf("expected explicit cross-cluster CL-A preserved for rejection (not silently rewritten), got %q", live.pendingMeta["tu-cross"].Cluster)
	}
	broker.turns[sess.ID] = live

	var k8sTouched atomic.Bool
	oob := NewAgentSecretOOBStore()
	oob.clientFn = func(string) (kubernetes.Interface, error) {
		k8sTouched.Store(true)
		return k8sfake.NewSimpleClientset(), nil
	}
	AgentSecretOOB = oob
	_, err := oob.PrepareSecretChange(context.Background(), pMulti, PrepareSecretChangeRequest{
		SessionID: sess.ID,
		TurnID:    "turn-clb",
		ToolUseID: "tu-cross",
		Cluster:   "CL-A",
		Namespace: "prod",
		Name:      "db-secret",
	})
	if err == nil || !errors.Is(err, ErrK8sOpsForbidden) {
		t.Fatalf("expected ErrK8sOpsForbidden for cross-cluster Secret prepare on CL-B turn, got %v", err)
	}
	if k8sTouched.Load() {
		t.Fatal("K8s client must NOT be touched before cross-cluster rejection")
	}
	if len(oob.tickets) != 0 {
		t.Fatalf("expected 0 tickets issued on cross-cluster rejection, got %d", len(oob.tickets))
	}
}

func TestR4_FixAll_PublishForTurnFailClosedAllEvents(t *testing.T) {
	savedHA := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(savedHA) })

	mr, _, rs := setupR4Miniredis(t)
	SetHARuntime(&HARuntime{Redis: rs, HAEnabled: true, PodName: "pod-a"})
	broker := &agentTurnBroker{turns: map[string]*LiveTurn{}, closeCh: make(chan struct{})}
	t.Cleanup(broker.Close)

	live := &LiveTurn{
		sessionID:   "s-fc",
		turnID:      "turn-fc",
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{},
		pendingMeta: map[string]PendingConfirmMeta{},
		broker:      broker,
		startedAt:   time.Now(),
	}
	subCh := make(chan TurnEvent, 4)
	live.subs[1] = subCh
	mr.Close()

	// Both ordinary message_delta and terminal done with expectedTurnID=="" MUST fail closed
	if ok := live.publishForTurn("", "message_delta", json.RawMessage(`{"text":"hello"}`)); ok {
		t.Fatal("expected publishForTurn(message_delta) to return false on Redis error")
	}
	if ok := live.publishForTurn("", "done", json.RawMessage(`{"turn_id":"turn-fc"}`)); ok {
		t.Fatal("expected publishForTurn(done) to return false on Redis error")
	}
	if len(live.events) != 0 || live.nextRedisSeq != 0 {
		t.Fatalf("expected no local mutation on Redis error, events=%d nextRedisSeq=%d", len(live.events), live.nextRedisSeq)
	}
	select {
	case ev := <-subCh:
		t.Fatalf("expected no subscriber fanout on Redis error, got %+v", ev)
	default:
	}
}

func TestR4_FixAll_RemoteSidecarSettingsConflict(t *testing.T) {
	savedHA := GetHARuntime()
	savedAgent := Agent
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		Agent = savedAgent
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"settings_version_conflict"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	svc := setupDualSidecarTestService(t, srv.URL, "tok")
	svc.sidecarFS = NewSidecarFSClient(srv.URL, "tok")
	Agent = svc
	SetHARuntime(&HARuntime{
		HAEnabled: true,
		KV:        &r4MemKV{data: map[string]string{PlatformKVKeyAgentSettingsJSONLegacyBackup: `{}`}},
	})
	am := false
	err := svc.ApplyMemorySettingsWithVersion(&am, nil, 2)
	if !errors.Is(err, ErrSettingsVersionConflict) {
		t.Fatalf("expected ErrSettingsVersionConflict from remote sidecar 409, got %v", err)
	}
}
