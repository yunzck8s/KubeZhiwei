package service

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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

func assertTurnIDRequired(t *testing.T, err error, label string) {
	t.Helper()
	if !errors.Is(err, ErrTurnIDRequired) {
		t.Fatalf("%s: expected ErrTurnIDRequired, got %v", label, err)
	}
	st, code, ok := ConfirmErrorHTTPStatus(err)
	if !ok || st != http.StatusBadRequest || code != "turn_id_required" {
		t.Fatalf("%s: expected 400 turn_id_required, got ok=%v st=%d code=%q err=%v", label, ok, st, code, err)
	}
}

func TestR3_CR01_RejectEmptyTurnIDAcrossAllControlPaths(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()
	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs})
	t.Cleanup(func() { SetHARuntime(prevRT) })

	svc := setupDualSidecarTestService(t, "http://127.0.0.1:19192", "sec-tok")
	sess := svc.Sessions.CreateWithOwner("u-alice", "R3 CR01", "", "", "", "", "")
	activeTID := "turn-b-active"
	Turns.mu.Lock()
	Turns.turns[sess.ID] = &LiveTurn{
		sessionID:   sess.ID,
		turnID:      activeTID,
		ownerUserID: "u-alice",
		startedAt:   time.Now(),
		subs:        map[int]chan TurnEvent{},
		pending:     map[string]string{"tu-reused": "Bash"},
		broker:      Turns,
	}
	Turns.mu.Unlock()

	assertTurnIDRequired(t, Turns.Stop(sess.ID), "Stop(sid)")
	assertTurnIDRequired(t, Turns.StopTurn(sess.ID, ""), "StopTurn(sid, empty)")
	assertTurnIDRequired(t, Turns.stopLocal(sess.ID, ""), "stopLocal(sid, empty)")
	assertTurnIDRequired(t, svc.stopSidecarSession(sess.ID), "stopSidecarSession")
	assertTurnIDRequired(t, svc.stopSidecarSessionTurn(sess.ID, ""), "stopSidecarSessionTurn")
	assertTurnIDRequired(t, svc.stopSidecarSessionTurnAt(sess.ID, "", ""), "stopSidecarSessionTurnAt")

	_, _, _, err := Turns.ValidateConfirmForTurn(context.Background(), "u-alice", sess.ID, "", "tu-reused", "allow", "", nil)
	assertTurnIDRequired(t, err, "ValidateConfirmForTurn empty turn_id")

	actor := &store.Principal{User: store.UserSummary{ID: "u-alice"}}
	assertTurnIDRequired(t, svc.SteerChat(context.Background(), actor, sess.ID, "hi", AgentSteerModeSteer), "SteerChat steer empty")
	assertTurnIDRequired(t, svc.SteerChat(context.Background(), actor, sess.ID, "hi", AgentSteerModeFollowUp), "SteerChat follow_up empty")

	assertTurnIDRequired(t, Turns.RelayConfirm(context.Background(), "pod-a", sess.ID, "tu-reused", "allow", "", nil), "RelayConfirm empty")
	assertTurnIDRequired(t, Turns.RelayConfirmForTurn(context.Background(), "pod-a", sess.ID, "", "tu-reused", "allow", "", nil), "RelayConfirmForTurn empty")
	assertTurnIDRequired(t, Turns.RelaySteer(context.Background(), "pod-a", sess.ID, "hi", AgentSteerModeSteer), "RelaySteer empty")
	assertTurnIDRequired(t, Turns.RelaySteerForTurn(context.Background(), "pod-a", sess.ID, "", "hi", AgentSteerModeSteer), "RelaySteerForTurn empty")

	Turns.confirmRemote = func(context.Context, string, string, string, string, map[string]string) error { return nil }
	Turns.steerRemote = func(context.Context, string, string, string) error { return nil }
	assertTurnIDRequired(t, Turns.dispatchCtrlCommand(redisCtrlCommand{Kind: "confirm_tool", SessionID: sess.ID, ToolUseID: "tu-reused", Decision: "allow"}), "dispatch confirm_tool empty")
	assertTurnIDRequired(t, Turns.dispatchCtrlCommand(redisCtrlCommand{Kind: "steer_turn", SessionID: sess.ID, Message: "hi", Mode: AgentSteerModeSteer}), "dispatch steer_turn empty")
	assertTurnIDRequired(t, Turns.dispatchCtrlCommand(redisCtrlCommand{Kind: "stop_turn", SessionID: sess.ID}), "dispatch stop_turn empty")
}

func TestR3_CR02_SecretOOBTurnBindingAndOmittedCluster(t *testing.T) {
	savedHA := GetHARuntime()
	savedPlatformAudit := PlatformAudit
	savedOOB := AgentSecretOOB
	savedTurns := Turns
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		PlatformAudit = savedPlatformAudit
		AgentSecretOOB = savedOOB
		Turns = savedTurns
	})

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()
	repo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: repo, Redis: rs, HAEnabled: true})
	PlatformAudit = NewPlatformAuditLog(filepath.Join(t.TempDir(), "platform_audit.jsonl"))

	alice := seedIAMUserWithPerms(t, repo, "u-alice", "alice", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}, NamespacePermissions: map[string][]string{"prod": {"secret.write"}}},
	})
	bob := seedIAMUserWithPerms(t, repo, "u-bob", "bob", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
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
		sessionID:   "s-oob-r3",
		turnID:      "turn-a",
		ownerUserID: "u-alice",
		pending:     map[string]string{},
		pendingMeta: map[string]PendingConfirmMeta{},
		broker:      broker,
	}
	installOOBSession(t, "s-oob-r3")
	broker.turns["s-oob-r3"] = turn
	_ = mr.Set(store.RedisKeyAgentTurnActive("s-oob-r3"), "turn-a")
	broker.SetTurnDefaultCluster("s-oob-r3", "turn-a", "TST-1")
	// Omitted cluster in tool_confirm_request must solidify from turn.defaultCluster
	turn.publish("tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-1","name":"mcp__kubea__k8s_prepare_secret_update","input":{"namespace":"prod","name":"app-sec"}}`))
	if got := turn.pendingMeta["tu-1"].Cluster; got != "TST-1" {
		t.Fatalf("expected omitted cluster solidified to TST-1, got %q", got)
	}

	ctx := context.Background()
	_, err := oob.PrepareSecretChange(ctx, alice, PrepareSecretChangeRequest{
		SessionID: "s-oob-r3", ToolUseID: "tu-1", Namespace: "prod", Name: "app-sec",
	})
	assertTurnIDRequired(t, err, "PrepareSecretChange empty turn_id")

	// Cluster mismatch rejected
	if _, err := oob.PrepareSecretChange(ctx, alice, PrepareSecretChangeRequest{
		SessionID: "s-oob-r3", TurnID: "turn-a", ToolUseID: "tu-1", Cluster: "PROD-OTHER", Namespace: "prod", Name: "app-sec",
	}); !errors.Is(err, ErrK8sOpsBadRequest) {
		t.Fatalf("expected ErrK8sOpsBadRequest on cluster mismatch, got %v", err)
	}

	// Valid prepare with omitted cluster resolves solidified TST-1
	prep, err := oob.PrepareSecretChange(ctx, alice, PrepareSecretChangeRequest{
		SessionID: "s-oob-r3", TurnID: "turn-a", ToolUseID: "tu-1", Namespace: "prod", Name: "app-sec", Keys: []string{"K"},
	})
	if err != nil || prep.Cluster != "TST-1" {
		t.Fatalf("expected prepare with omitted cluster to succeed on TST-1, got prep=%+v err=%v", prep, err)
	}

	// Commit with empty/wrong turn_id MUST fail BEFORE consuming ticket and with 0 K8s writes
	_, err = oob.CommitSecretChange(ctx, alice, prep.TicketID, CommitSecretChangeRequest{Values: map[string]string{"K": "S3CR3T-SENTINEL"}})
	assertTurnIDRequired(t, err, "CommitSecretChange empty turn_id")
	if _, err := oob.CommitSecretChange(ctx, alice, prep.TicketID, CommitSecretChangeRequest{TurnID: "turn-b", Values: map[string]string{"K": "S3CR3T-SENTINEL"}}); !errors.Is(err, ErrK8sOpsConflict) {
		t.Fatalf("expected ErrK8sOpsConflict on mismatched turn_id, got %v", err)
	}
	if _, err := oob.CommitSecretChange(ctx, bob, prep.TicketID, CommitSecretChangeRequest{TurnID: "turn-a", Values: map[string]string{"K": "S3CR3T-SENTINEL"}}); !errors.Is(err, ErrK8sOpsForbidden) {
		t.Fatalf("expected ErrK8sOpsForbidden for bob, got %v", err)
	}
	// Simulate leaseLost before commit -> must fail closed and NOT consume ticket or write Secret
	turn.leaseLost.Store(true)
	if _, err := oob.CommitSecretChange(ctx, alice, prep.TicketID, CommitSecretChangeRequest{TurnID: "turn-a", Values: map[string]string{"K": "S3CR3T-SENTINEL"}}); !errors.Is(err, ErrK8sOpsConflict) {
		t.Fatalf("expected ErrK8sOpsConflict on leaseLost turn, got %v", err)
	}
	secBefore, _ := fc.CoreV1().Secrets("prod").Get(ctx, "app-sec", metav1.GetOptions{})
	if string(secBefore.Data["K"]) != "old" {
		t.Fatalf("illegal commits mutated K8s Secret: %q", string(secBefore.Data["K"]))
	}

	// Restore active turn -> Commit -> Verify -> Consume succeed with zero plaintext leak
	turn.leaseLost.Store(false)
	const sentinel = "ZeroPlaintextSentinel#R3"
	if _, err := oob.CommitSecretChange(ctx, alice, prep.TicketID, CommitSecretChangeRequest{TurnID: "turn-a", Values: map[string]string{"K": sentinel}}); err != nil {
		t.Fatalf("valid commit failed: %v", err)
	}
	reason, ans, activeTID, err := broker.ValidateConfirmForTurn(ctx, "u-alice", "s-oob-r3", "turn-a", "tu-1", "allow", sentinel, map[string]string{"ticket_id": prep.TicketID})
	if err != nil || activeTID != "turn-a" || reason != secretOOBSafeReasonAllow || strings.Contains(reason, sentinel) || ans["ticket_id"] != prep.TicketID {
		t.Fatalf("ValidateConfirmForTurn unexpected: reason=%q ans=%+v tid=%q err=%v", reason, ans, activeTID, err)
	}
	if _, err := oob.ConsumeReceiptBound(ctx, prep.TicketID, "u-alice", "s-oob-r3", "turn-b", "tu-1", "TST-1", "prod", "app-sec"); err == nil {
		t.Fatal("expected ConsumeReceiptBound to reject wrong turn_id")
	}
	if _, err := oob.ConsumeReceiptBound(ctx, prep.TicketID, "u-alice", "s-oob-r3", "turn-a", "tu-1", "TST-1", "prod", "app-sec"); err != nil {
		t.Fatalf("expected ConsumeReceiptBound exact match to succeed: %v", err)
	}
}

func TestR3_H01_FencingRunningV2TimeoutAndUserEvents(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()
	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs})
	t.Cleanup(func() { SetHARuntime(prevRT) })

	ctx := context.Background()
	sid := "s-h01-r3"

	// Path 5: Turn A finishing must NOT remove Turn B from running:v2 or legacy running
	_ = mr.Set(store.RedisKeyAgentTurnActive(sid), "turn-b")
	_ = addRunningTurnIndex(ctx, rs, sid, "turn-a")
	_ = addRunningTurnIndex(ctx, rs, sid, "turn-b")
	_ = removeRunningTurnIndex(ctx, rs, sid, "turn-a")
	if ok, _ := rdb.SIsMember(ctx, store.RedisKeyAgentRunningTurnsV2(), runningTurnMember(sid, "turn-a")).Result(); ok {
		t.Fatal("turn-a must be removed from running:v2")
	}
	if ok, _ := rdb.SIsMember(ctx, store.RedisKeyAgentRunningTurnsV2(), runningTurnMember(sid, "turn-b")).Result(); !ok {
		t.Fatal("turn-b must remain in running:v2")
	}
	if ok, _ := rdb.SIsMember(ctx, store.RedisKeyAgentRunningTurns(), sid).Result(); !ok {
		t.Fatal("legacy running sid must remain while activeKey points to turn-b")
	}
	// Mismatched v2 member is lazily reaped by Running()
	bMeta, _ := json.Marshal(redisTurnMeta{SessionID: sid, TurnID: "turn-b", OwnerPod: "pod-b", StartedAtNs: time.Now().UnixNano()})
	_ = mr.Set(store.RedisKeyAgentTurnMeta(sid), string(bMeta))
	_ = rdb.SAdd(ctx, store.RedisKeyAgentRunningTurnsV2(), runningTurnMember(sid, "turn-stale")).Err()
	broker := &agentTurnBroker{turns: map[string]*LiveTurn{}}
	running := broker.Running()
	if len(running) != 1 || running[0].TurnID != "turn-b" {
		t.Fatalf("expected only turn-b running, got %+v", running)
	}
	if ok, _ := rdb.SIsMember(ctx, store.RedisKeyAgentRunningTurnsV2(), runningTurnMember(sid, "turn-stale")).Result(); ok {
		t.Fatal("stale v2 entry must be reaped")
	}

	// Path 1 & 2 & 3: Lease-lost Turn A does NOT commit pending, does NOT mask Turn B, and stops pinned URL
	var killedURL atomic.Value
	broker.stopUpstreamTurnAt = func(_, tid, u string) error {
		if tid == "turn-a" {
			killedURL.Store(u)
		}
		return nil
	}
	turnA := &LiveTurn{
		sessionID:        sid,
		turnID:           "turn-a",
		ownerUserID:      "u-alice",
		startedAt:        time.Now(),
		subs:             map[int]chan TurnEvent{},
		pending:          map[string]string{},
		pendingMeta:      map[string]PendingConfirmMeta{},
		ownerSidecarURL:  "http://127.0.0.1:19991",
		pinnedSidecarURL: "http://127.0.0.1:19991",
		broker:           broker,
	}
	broker.turns[sid] = turnA
	_, subCh, unsub := turnA.Subscribe()
	defer unsub()
	if ok := turnA.publishForTurn("turn-a", "tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-stale","name":"Bash"}`)); ok {
		t.Fatal("expected publish to fail when Redis activeKey belongs to turn-b")
	}
	if !turnA.LeaseLost() {
		t.Fatal("expected LeaseLost=true after publish rejected by fencing")
	}
	if len(turnA.pending) != 0 {
		t.Fatalf("expected pending untouched on lease loss, got %+v", turnA.pending)
	}
	select {
	case ev := <-subCh:
		t.Fatalf("lost-lease event must not fan out to subscribers, got %+v", ev)
	default:
	}
	if got := killedURL.Load(); got != "http://127.0.0.1:19991" {
		t.Fatalf("expected pinned sidecar URL stopped on lease loss, got %v", got)
	}
	if got := broker.Get(sid); got == nil || got.TurnID() != "turn-b" {
		t.Fatalf("expected Get to bypass lease-lost Turn A and return Turn B, got %+v", got)
	}
	if got := broker.OwnerPod(sid); got != "pod-b" {
		t.Fatalf("expected OwnerPod to return pod-b, got %q", got)
	}

	// Path 4: network/dial/timeout errors must NEVER be treated as confirmed execution terminated
	if IsSidecarStopConfirmedGone(context.DeadlineExceeded) {
		t.Fatal("context.DeadlineExceeded must NOT be treated as confirmed gone")
	}
	var dialErr error = &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	if IsSidecarStopConfirmedGone(dialErr) {
		t.Fatal("dial connection refused must NOT be treated as confirmed gone")
	}
	// clearOwnerSidecarLease for turn-b MUST run remote cleanup even when local holds turn-a
	broker.clearOwnerSidecarLease(sid, "turn-b", true)
	if active, _ := mr.Get(store.RedisKeyAgentTurnActive(sid)); active != "" {
		t.Fatalf("expected turn-b remote active key cleared despite local turn-a, got %q", active)
	}

	// Path 6: finish suppresses run_done when LeaseLost, and updateActiveRuns checks TurnID
	hub := NewAgentUserEventsHub(nil, nil)
	broker.userEvents = hub
	hub.updateActiveRuns(agentUserEventWire{Event: "run_started", Run: &AgentRunSummary{SessionID: sid, TurnID: "turn-b", Status: "running"}})
	hub.updateActiveRuns(agentUserEventWire{Event: "run_done", Run: &AgentRunSummary{SessionID: sid, TurnID: "turn-a", Status: "done"}})
	hub.updateActiveRuns(agentUserEventWire{Event: "run_done", Run: &AgentRunSummary{SessionID: sid, TurnID: "", Status: "done"}})
	hub.updateActiveRuns(agentUserEventWire{Event: "run_updated", Run: &AgentRunSummary{SessionID: sid, TurnID: "turn-a", Status: "waiting_confirm", PendingConfirms: 1}})
	hub.updateActiveRuns(agentUserEventWire{Event: "run_started", Run: &AgentRunSummary{SessionID: sid, TurnID: "", Status: "running"}})
	hub.mu.RLock()
	cur := hub.activeRuns[sid]
	hub.mu.RUnlock()
	if cur.TurnID != "turn-b" || cur.Status != "running" || cur.PendingConfirms != 0 {
		t.Fatalf("stale/empty turn events corrupted Turn B activeRun: %+v", cur)
	}

	// Stop timeout keeps Redis active key and owner_sidecar_url
	timeoutSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
	}))
	defer timeoutSrv.Close()
	svc := setupDualSidecarTestService(t, timeoutSrv.URL, "sec-tok")
	svc.Runner.(*ClaudeSidecarRunner).shortClient = &http.Client{Timeout: 30 * time.Millisecond}
	_ = mr.Set(store.RedisKeyAgentTurnActive("s-timeout"), "turn-t")
	tMeta, _ := json.Marshal(redisTurnMeta{SessionID: "s-timeout", TurnID: "turn-t", OwnerSidecarURL: timeoutSrv.URL})
	_ = mr.Set(store.RedisKeyAgentTurnMeta("s-timeout"), string(tMeta))
	if err := svc.stopSidecarSessionTurnAt("s-timeout", "turn-t", timeoutSrv.URL); err == nil {
		t.Fatal("expected timeout error")
	}
	if active, _ := mr.Get(store.RedisKeyAgentTurnActive("s-timeout")); active != "turn-t" {
		t.Fatalf("stop timeout MUST keep Redis active lease, got %q", active)
	}
}

func TestR3_H07_NonHAMCPFailClosed(t *testing.T) {
	prevRT := GetHARuntime()
	SetHARuntime(nil)
	t.Cleanup(func() { SetHARuntime(prevRT) })

	if !IsNonHAReadonlyDiagnosticMCPTool("get_pod_detail") || !IsNonHAReadonlyDiagnosticMCPTool(mcpToolPrefix+"query_logs") {
		t.Fatal("expected read-only diagnostic tools allowed")
	}
	denied := []string{
		"k8s_rollout_restart",
		"k8s_scale_workload",
		"k8s_prepare_secret_update",
		"host_exec",
		"host_file_read",
		"send_wecom_notification",
		"list_wecom_targets",
		"remediate_delete_pod",
		"personal_memory_write",
	}
	for _, tool := range denied {
		if IsNonHAReadonlyDiagnosticMCPTool(tool) {
			t.Fatalf("tool %s must NOT be in non-HA readonly allowlist", tool)
		}
		if _, err := authorizeMCPTool(context.Background(), tool, "TST-1", "prod"); err == nil {
			t.Fatalf("expected authorizeMCPTool(scope==nil) in non-HA mode to reject %s", tool)
		}
	}
	if dec, err := authorizeMCPTool(context.Background(), "get_pod_detail", "TST-1", "prod"); err != nil || dec == nil {
		t.Fatalf("expected readonly diagnostic tool allowed without scope in non-HA mode, got dec=%+v err=%v", dec, err)
	}
}
