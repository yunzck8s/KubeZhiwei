package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

type stubMarkFailAgentRepo struct {
	*testMemAgentRepo
	markErr error
}

func (s *stubMarkFailAgentRepo) MarkSessionActiveTurn(context.Context, string, string, time.Time) error {
	return s.markErr
}
func (s *stubMarkFailAgentRepo) TouchSessionAfterTurnIfOwned(context.Context, string, string, string, string, string, string, int64, int64, float64, string) (bool, error) {
	return true, nil
}
func (s *stubMarkFailAgentRepo) CommitSessionBindingIfOwned(context.Context, string, string, string, string, string, string, int64, int64, float64, *store.AgentSessionSubagentBinding, string) (bool, error) {
	return true, nil
}

func TestR3_Fix_MarkSessionActiveTurnFailClosed(t *testing.T) {
	prevHA := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(prevHA) })

	var sidecarHits atomic.Int32
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sidecarHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sidecar.Close()

	svc := setupDualSidecarTestService(t, sidecar.URL, "tok")
	SetHARuntime(&HARuntime{
		Agent: &stubMarkFailAgentRepo{
			testMemAgentRepo: newTestMemAgentRepo(),
			markErr:          errors.New("db conflict on active_turn_id"),
		},
	})
	prov, err := svc.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-fence"})
	if err != nil {
		t.Fatal(err)
	}

	var gotErrEvent bool
	err = svc.Chat(context.Background(), &AgentChatRequest{
		Message:     "diagnose",
		OwnerUserID: "u-alice",
		TurnID:      "turn-fence-1",
		ProviderID:  prov.ID,
		ModelID:     "deepseek-v4-pro",
	}, func(ev string, _ json.RawMessage) {
		if ev == "error" {
			gotErrEvent = true
		}
	})
	if err == nil {
		t.Fatal("expected Chat to fail closed when MarkSessionActiveTurn returns error")
	}
	if !gotErrEvent {
		t.Fatal("expected SSE error event when MarkSessionActiveTurn fails")
	}
	if sidecarHits.Load() != 0 {
		t.Fatalf("Sidecar must NOT be invoked when MarkSessionActiveTurn fails, got %d hits", sidecarHits.Load())
	}
}

func TestR3_Fix_LocalMemoryUnversionedWriteRejectedAfterVersioned(t *testing.T) {
	dir := t.TempDir()
	s := &AgentService{cfg: &config.AgentConfig{SessionsFile: filepath.Join(dir, "sessions.json")}}
	amTrue, amFalse := true, false
	if err := s.ApplyMemorySettingsWithVersion(&amTrue, nil, 3); err != nil {
		t.Fatalf("versioned write failed: %v", err)
	}
	if err := s.ApplyMemorySettings(&amFalse, nil); !errors.Is(err, ErrSettingsVersionConflict) {
		t.Fatalf("expected ErrSettingsVersionConflict on unversioned write after v3, got %v", err)
	}
}

func TestR3_Fix_UnattendedAutoDenyWithRealConfirmTool(t *testing.T) {
	prevTurns := Turns
	prevAgent := Agent
	t.Cleanup(func() {
		Turns = prevTurns
		Agent = prevAgent
	})

	var confirmBody map[string]any
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/confirm") {
			_ = json.NewDecoder(r.Body).Decode(&confirmBody)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer sidecar.Close()

	svc := setupDualSidecarTestService(t, sidecar.URL, "tok")
	Agent = svc
	sess := svc.Sessions.CreateWithMeta("system:investigate", "alert", AgentSessionKindInvestigate, "TST-1", "prod", "r1", "p1", "P1", "m1", "high")
	if err := svc.Sessions.TouchAfterTurn(sess.ID, "pi:unatt-deny", "p1", "P1", "m1", "high", 0, 0, 0); err != nil {
		t.Fatal(err)
	}

	broker := &agentTurnBroker{turns: map[string]*LiveTurn{}, closeCh: make(chan struct{})}
	Turns = broker

	var usedTurnID string
	_, gotSid, _, err := runUnattendedChatWithUsage(
		context.Background(),
		func(_ context.Context, r *AgentChatRequest, emit func(string, json.RawMessage)) error {
			usedTurnID = r.TurnID
			emit("resolved", json.RawMessage(`{"session_id":"`+sess.ID+`"}`))
			emit("tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-w1","name":"Bash"}`))
			emit("message_delta", json.RawMessage(`{"text":"done deny check"}`))
			emit("done", json.RawMessage(`{}`))
			return nil
		},
		svc.ConfirmTool,
		&AgentChatRequest{SessionID: sess.ID, OwnerUserID: "system:investigate", Message: "check"},
	)
	if err != nil {
		t.Fatalf("runUnattendedChatWithUsage failed: %v", err)
	}
	if gotSid != sess.ID {
		t.Fatalf("gotSid = %q, want %q", gotSid, sess.ID)
	}
	if usedTurnID == "" || confirmBody["decision"] != "deny" || confirmBody["turn_id"] != usedTurnID || confirmBody["tool_use_id"] != "tu-w1" {
		t.Fatalf("expected auto-deny with turn_id=%q, got %+v", usedTurnID, confirmBody)
	}
}

func TestR3_Fix_SecretOOBEmptyMetaClusterAndNewSessionDefaultCluster(t *testing.T) {
	savedHA := GetHARuntime()
	savedOOB := AgentSecretOOB
	savedTurns := Turns
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		AgentSecretOOB = savedOOB
		Turns = savedTurns
	})

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()
	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, Redis: rs, HAEnabled: true})

	alice := seedIAMUserWithPerms(t, repo, "u-alice", "alice", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}, NamespacePermissions: map[string][]string{"prod": {"secret.write"}}},
	})
	fc := k8sfake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "app-sec", Namespace: "prod"},
		Data:       map[string][]byte{"K": []byte("old")},
	})
	oob := NewAgentSecretOOBStore()
	oob.clientFn = func(string) (kubernetes.Interface, error) { return fc, nil }
	AgentSecretOOB = oob

	broker := &agentTurnBroker{turns: map[string]*LiveTurn{}}
	Turns = broker
	turn := &LiveTurn{
		sessionID:   "s-empty-cl",
		turnID:      "turn-empty",
		ownerUserID: "u-alice",
		pending:     map[string]string{"tu-1": secretOOBMCPToolName},
		pendingMeta: map[string]PendingConfirmMeta{
			"tu-1": {ToolName: secretOOBMCPToolName, Cluster: "", Namespace: "prod", SecretName: "app-sec"},
		},
		broker: broker,
	}
	broker.turns["s-empty-cl"] = turn
	_ = mr.Set(store.RedisKeyAgentTurnActive("s-empty-cl"), "turn-empty")

	// PrepareSecretChange MUST reject empty meta.Cluster even when req.Cluster is specified
	if _, err := oob.PrepareSecretChange(context.Background(), alice, PrepareSecretChangeRequest{
		SessionID: "s-empty-cl", TurnID: "turn-empty", ToolUseID: "tu-1", Cluster: "TST-1", Namespace: "prod", Name: "app-sec", Keys: []string{"K"},
	}); !errors.Is(err, ErrK8sOpsConflict) {
		t.Fatalf("expected ErrK8sOpsConflict on empty meta.Cluster in Prepare, got %v", err)
	}

	// CommitSecretChange MUST also reject empty meta.Cluster BEFORE consuming ticket or writing K8s
	ticket := agentSecretOOBTicket{
		TicketID: "tkt-empty-cl", SessionID: "s-empty-cl", TurnID: "turn-empty", ToolUseID: "tu-1",
		UserID: "u-alice", Cluster: "TST-1", Namespace: "prod", Name: "app-sec",
	}
	raw, _ := json.Marshal(ticket)
	_ = mr.Set(store.RedisKeyAgentSecretTicket(ticket.TicketID), string(raw))
	if _, err := oob.CommitSecretChange(context.Background(), alice, ticket.TicketID, CommitSecretChangeRequest{
		TurnID: "turn-empty", Values: map[string]string{"K": "should-not-write"},
	}); !errors.Is(err, ErrK8sOpsConflict) {
		t.Fatalf("expected ErrK8sOpsConflict on empty meta.Cluster in Commit, got %v", err)
	}
	if !mr.Exists(store.RedisKeyAgentSecretTicket(ticket.TicketID)) {
		t.Fatal("ticket must not be consumed when meta.Cluster is empty")
	}
	sec, _ := fc.CoreV1().Secrets("prod").Get(context.Background(), "app-sec", metav1.GetOptions{})
	if string(sec.Data["K"]) != "old" {
		t.Fatalf("K8s Secret must remain untouched, got %q", string(sec.Data["K"]))
	}

	// New-session defaultCluster survives rekey via Start() + SetTurnDefaultCluster after resolved
	var gotCluster string
	hold := make(chan struct{})
	broker2 := newAgentTurnBroker(
		func(_ context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
			emit("resolved", json.RawMessage(`{"session_id":"s-new-rekey"}`))
			emit("tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-new","name":"mcp__kubea__k8s_prepare_secret_update","input":{"namespace":"prod","name":"app-sec"}}`))
			<-hold
			return nil
		},
		func(string) error { return nil },
	)
	newTurn, err := broker2.Start(&AgentChatRequest{
		Message:     "update secret",
		OwnerUserID: "u-alice",
		Context:     &AgentChatContext{Cluster: "TST-1"},
	}, "update secret")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		newTurn.mu.Lock()
		gotCluster = newTurn.pendingMeta["tu-new"].Cluster
		newTurn.mu.Unlock()
		if gotCluster != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(hold)
	select {
	case <-newTurn.doneChForTest():
	case <-time.After(2 * time.Second):
		t.Fatal("new turn did not finish")
	}
	if gotCluster != "TST-1" {
		t.Fatalf("expected new-session defaultCluster solidified to TST-1 across rekey, got %q", gotCluster)
	}
}

func (t *LiveTurn) doneChForTest() <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		for !t.Done() {
			time.Sleep(5 * time.Millisecond)
		}
		// finish sets done before the Redis lease is released. Wait for the
		// same publish critical section before another turn claims the key.
		t.publishMu.Lock()
		t.publishMu.Unlock()
		close(ch)
	}()
	return ch
}

func TestR3_Fix_LeaseLostDrainingTurnDoesNotMaskTurnBAndUserEvents(t *testing.T) {
	savedHA := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(savedHA) })

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()
	SetHARuntime(&HARuntime{Redis: rs, HAEnabled: true, PodName: "pod-a"})

	var canceled atomic.Bool
	var stoppedTurnB atomic.Value
	broker := &agentTurnBroker{
		turns:   map[string]*LiveTurn{},
		closeCh: make(chan struct{}),
		chat: func(_ context.Context, _ *AgentChatRequest, _ func(string, json.RawMessage)) error {
			return nil
		},
		stopUpstreamTurnAt: func(sid, tid, _ string) error {
			stoppedTurnB.Store(sid + ":" + tid)
			return nil
		},
	}
	turnA := &LiveTurn{
		sessionID:    "s-mask",
		turnID:       "turn-a",
		done:         false,
		pending:      map[string]string{},
		pendingMeta:  map[string]PendingConfirmMeta{},
		broker:       broker,
		cancelTurnFn: func() { canceled.Store(true) },
		leaseStopCh:  make(chan struct{}),
	}
	broker.turns["s-mask"] = turnA

	// Simulate Redis ownership stolen by turn-b -> mirrorMetaOnlyToRedis triggers triggerLeaseLost immediately
	_ = mr.Set(store.RedisKeyAgentTurnActive("s-mask"), "turn-b")
	metaB, _ := json.Marshal(redisTurnMeta{SessionID: "s-mask", TurnID: "turn-b", OwnerPod: "pod-b", OwnerSidecarURL: "http://sidecar-b"})
	_ = mr.Set(store.RedisKeyAgentTurnMeta("s-mask"), string(metaB))
	turnA.mirrorMetaOnlyToRedis("s-mask", redisTurnMeta{SessionID: "s-mask", TurnID: "turn-a"})
	if !turnA.LeaseLost() || !canceled.Load() {
		t.Fatalf("expected mirrorMetaOnlyToRedis res==0 to trigger triggerLeaseLost immediately (leaseLost=%v canceled=%v)", turnA.LeaseLost(), canceled.Load())
	}

	// StopTurn for turn-b MUST NOT be masked by lease-lost draining turnA
	if err := broker.StopTurn("s-mask", "turn-b"); err != nil {
		t.Fatalf("expected StopTurn(turn-b) to reach remote turn-b, got %v", err)
	}
	if got, _ := stoppedTurnB.Load().(string); got != "s-mask:turn-b" {
		t.Fatalf("expected stopUpstreamTurnAt(s-mask:turn-b), got %q", got)
	}

	// Start for new turn MUST NOT be blocked by lease-lost draining turnA when Redis active key is empty
	_ = mr.Del(store.RedisKeyAgentTurnActive("s-mask"))
	newT, err := broker.Start(&AgentChatRequest{SessionID: "s-mask", Message: "next", OwnerUserID: "u-alice"}, "next")
	if err != nil || newT == nil {
		t.Fatalf("expected Start not blocked by lease-lost draining turnA, got err=%v", err)
	}
	select {
	case <-newT.doneChForTest():
	case <-time.After(2 * time.Second):
		t.Fatal("new turn did not finish")
	}
	if mr.Exists(store.RedisKeyAgentTurnActive("s-mask")) {
		t.Fatal("finished turn retained its Redis lease")
	}

	// SnapshotForPrincipal prefers Broker.Running() over stale h.activeRuns
	hub := &AgentUserEventsHub{
		agent: &AgentService{Broker: broker},
		activeRuns: map[string]AgentRunSummary{
			"s-mask": {
				SessionID: "s-mask",
				TurnID:    "turn-a-stale",
				Status:    "running",
				StartedAt: time.Now().Format(time.RFC3339),
			},
		},
	}
	broker.turns["s-mask"] = &LiveTurn{
		sessionID:   "s-mask",
		turnID:      "turn-b-live",
		ownerUserID: "u-alice",
		pending:     map[string]string{},
		pendingMeta: map[string]PendingConfirmMeta{},
		broker:      broker,
	}
	if ok, err := broker.tryClaimRemoteTurnStart(broker.turns["s-mask"]); err != nil || !ok {
		t.Fatalf("claim new turn: %v", err)
	}
	prevTurns := Turns
	Turns = broker
	t.Cleanup(func() { Turns = prevTurns })
	snaps := hub.SnapshotForPrincipal(&store.Principal{User: store.UserSummary{ID: "u-alice"}, IsSuperAdmin: true})
	var foundTurnID string
	for _, s := range snaps {
		if s.SessionID == "s-mask" {
			foundTurnID = s.TurnID
		}
	}
	if foundTurnID != "turn-b-live" {
		t.Fatalf("expected Broker.Running() turn-b-live to override stale activeRuns, got %q", foundTurnID)
	}
}

func TestR3_Fix_ReconcilerErrRetryAndAllLatePreservingUsage(t *testing.T) {
	// 1. Transient error in WithExtraUsageReconcilerErr leaves step unreconciled and retries cleanly
	acc := NewTurnUsageAccumulator()
	acc.RecordStepResult(TurnStepRecord{
		TurnID: "t-err", LedgerID: "led-1", StepKey: "s1",
		InputTokens: 100, OutputTokens: 20, CostAmount: 0.25, CostCurrency: "USD",
		Inserted: true, Priced: true,
	})
	var attempts atomic.Int32
	ctx := WithExtraUsageReconcilerErr(context.Background(), func(_, _ string, _ TurnUsageDelta, _ TurnStepRecord) error {
		if attempts.Add(1) == 1 {
			return errors.New("transient pg error")
		}
		return nil
	})
	if failed := acc.ReconcileRecordedSteps(ctx); failed != 1 {
		t.Fatalf("expected 1 failed reconciliation on first attempt, got %d", failed)
	}
	if failed := acc.ReconcileRecordedSteps(ctx); failed != 0 {
		t.Fatalf("expected retry to succeed with 0 failures, got %d", failed)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts.Load())
	}

	// 2. Investigate & Schedule preserve existing usage when LLMRouter != nil even with zero step_usage events
	prevHA := GetHARuntime()
	SetHARuntime(nil)
	t.Cleanup(func() { SetHARuntime(prevHA) })

	repDir := t.TempDir()
	reports, err := NewAgentAlertReportStore(filepath.Join(repDir, "reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	al := mkAlert(map[string]string{"alertname": "HighCPU"})
	rep, _, err := reports.Start("fp-late", time.Now().Format(time.RFC3339), "HighCPU", "warning", al.Labels, al.Annotations)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reports.AddLateUsage(rep.ID, "t-late", "led-late-1", 500, 100, 1.25); err != nil {
		t.Fatal(err)
	}
	svc := setupDualSidecarTestService(t, "http://127.0.0.1:1", "tok")
	svc.LLMRouter = NewAgentLLMRouter(svc.Providers, nil, nil)
	prov, err := svc.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-late"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Providers.UpdateSettings(AgentSceneSettings{
		Investigate:        AgentModelRef{ProviderID: prov.ID, ModelID: "deepseek-v4-flash", Effort: AgentEffortHigh},
		InvestigateEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	inv := NewAgentInvestigator(svc, reports, 0, 0)
	inv.channels = func() map[string][]string { return nil }
	inv.chatFn = func(_ context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
		emit("message_delta", json.RawMessage(`{"text":"final report ok"}`))
		// Emit done with provisional tokens and 0 cost (simulating all steps late!)
		emit("done", json.RawMessage(`{"usage":{"input_tokens":10,"output_tokens":5},"total_cost_usd":0}`))
		return nil
	}
	inv.run(investigateJob{reportID: rep.ID, alert: al})
	gotRep := reports.Get(rep.ID)
	if gotRep == nil || gotRep.InputTokens != 500 || gotRep.OutputTokens != 100 || gotRep.CostUSD != 1.25 {
		t.Fatalf("expected report usage preserved at (500,100,1.25), got %+v", gotRep)
	}
}

func TestR3_Fix_RecoveredTrailingLineAndNonHAScopeAuthz(t *testing.T) {
	// 1. recovered_trailing_line with status=ok must NOT produce fatal history_error
	raw := json.RawMessage(`{"status":"ok","corrupt_lines":1,"recovered_trailing_line":true,"messages":[{"role":"user","content":"ok"}]}`)
	msgArr, herr, _, status, corrupt := ExtractSessionMessagesDetails(raw, true, false)
	if herr != "" || status != "ok" || corrupt != 1 || !strings.Contains(string(msgArr), "ok") {
		t.Fatalf("expected non-fatal recovered trailing line, got herr=%q status=%q corrupt=%d msgs=%s", herr, status, corrupt, string(msgArr))
	}

	// 2. Non-HA signed scope (buildNonHAExecutionScope) allows readonly diagnostic tools and rejects write/host/notify/remediate/secret tools
	prevHA := GetHARuntime()
	SetHARuntime(nil)
	t.Cleanup(func() { SetHARuntime(prevHA) })

	scope := buildNonHAExecutionScope(&AgentChatRequest{SourceCluster: "TST-1"}, nil)
	if !scope.AllNamespaces {
		t.Fatal("expected buildNonHAExecutionScope to set AllNamespaces=true")
	}
	ctx := withAgentExecutionScope(context.Background(), scope)
	for _, tool := range []string{"get_pod_detail", "get_events", "query_logs", "get_k8s_resource"} {
		if dec, err := authorizeMCPTool(ctx, tool, "TST-1", "prod"); err != nil || dec == nil {
			t.Fatalf("expected non-HA scope to allow readonly tool %s on TST-1/prod, got dec=%+v err=%v", tool, dec, err)
		}
	}
	for _, tool := range []string{"k8s_rollout_restart", "host_exec", "send_wecom_notification", "remediate_delete_pod", "k8s_prepare_secret_update", "personal_memory_write"} {
		if _, err := authorizeMCPTool(ctx, tool, "TST-1", "prod"); err == nil {
			t.Fatalf("expected non-HA scope to reject tool %s", tool)
		}
	}
}
