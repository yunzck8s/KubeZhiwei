package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
)

func installOOBSession(t *testing.T, sid string) {
	prev := Agent
	Agent = &AgentService{
		ActionLedger: NewAgentActionLedgerService(nil),
		Sessions:     &AgentSessionStore{sessions: map[string]*AgentSession{sid: {ID: sid, OwnerUserID: "u-alice", SourceCluster: "TST-1"}}},
	}
	t.Cleanup(func() { Agent = prev })
}

func TestTurnWriteGuardsAcrossBrokers(t *testing.T) {
	saved := GetHARuntime()
	defer SetHARuntime(saved)
	var rs *store.RedisStore
	if addrs := os.Getenv("KUBEA_ISOLATED_TEST_VALKEY_CLUSTER"); addrs != "" {
		rs = store.NewRedisStoreFromClient(redis.NewClusterClient(&redis.ClusterOptions{Addrs: strings.Split(addrs, ",")}), 2*time.Second)
		defer rs.Close()
	} else {
		_, _, rs = setupR4Miniredis(t)
	}
	SetHARuntime(&HARuntime{Redis: rs, HAEnabled: true, PodName: "pod-a"})
	ctx := context.Background()
	owner, peer := newTestBroker(nil, nil), newTestBroker(nil, nil)
	defer owner.stopCtrlSubscriber()
	defer peer.stopCtrlSubscriber()
	sid, tid := "s-write-guard", "t-one"
	pm := PendingConfirmMeta{ToolName: secretOOBMCPToolName, Namespace: "prod", Cluster: "TST-1", SecretName: "test"}
	lt := &LiveTurn{sessionID: sid, turnID: tid, actorUserID: "alice", ownerUserID: "alice", defaultCluster: "TST-1", pendingMeta: map[string]PendingConfirmMeta{"write": pm}, pending: map[string]string{"write": pm.ToolName}, broker: owner}
	owner.turns[sid] = lt
	legacy := store.RedisKeyAgentTurnActiveV1(sid)
	if err := rs.Client().Set(ctx, legacy, "old", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	if ok, err := owner.tryClaimRemoteTurnStart(lt); err != nil || ok {
		t.Fatal("R1 admitted over active R0")
	}
	if err := rs.Client().Del(ctx, legacy).Err(); err != nil {
		t.Fatal(err)
	}
	if ok, err := owner.tryClaimRemoteTurnStart(lt); !ok || err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := rs.Client().Set(ctx, legacy, "late-old", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	if err := peer.VerifyActiveTurnOwnership(ctx, sid, tid); err != nil {
		t.Fatalf("R0 event replaced R1 lease: %v", err)
	}
	ticket := agentSecretOOBTicket{TicketID: "ticket-a", SessionID: sid, TurnID: tid, ToolUseID: "write", Cluster: "TST-1"}
	entered, release := make(chan struct{}), make(chan struct{})
	owner.stopUpstreamTurnAt = func(string, string, string) error { close(entered); <-release; return errors.New("unconfirmed") }
	done := make(chan error, 1)
	go func() { done <- owner.stopLocal(sid, tid) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("stop not attempted: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("stop blocked")
	}
	_, _, err := peer.LookupActivePendingForTurn(ctx, sid, tid, "write")
	if err == nil || peer.VerifyActiveTurnOwnership(ctx, sid, tid) == nil || peer.claimSecretWrite(ctx, ticket, pm, "alice") == nil {
		t.Error("remote write allowed while stopping")
	}
	close(release)
	if <-done == nil {
		t.Fatal("failed stop reported success")
	}
	if err := peer.claimSecretWrite(ctx, ticket, pm, "alice"); err != nil {
		t.Fatal(err)
	}
	ticket.TicketID = "ticket-b"
	if err := owner.claimSecretWrite(ctx, ticket, pm, "alice"); err == nil {
		t.Fatal("second ticket for one invocation succeeded")
	}
	if err := rs.Client().Del(ctx, store.RedisKeyAgentTurnMeta(sid)).Err(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := owner.LookupActivePendingForTurn(ctx, sid, tid, "write"); err == nil {
		t.Fatal("local pending trusted without remote meta")
	}
	if ok, _ := owner.CheckTurnClusterAllowed(sid, tid, "TST-1"); ok {
		t.Fatal("allowed without scope")
	}
	m := redisTurnMeta{SessionID: sid, TurnID: "t-two", OwnerPod: "pod-b", Unattended: true, ActorUserID: "alice"}
	buf, _ := json.Marshal(m)
	for key, val := range map[string]string{store.RedisKeyAgentTurnActive(sid): m.TurnID, store.RedisKeyAgentTurnMeta(sid): string(buf)} {
		if err := rs.Client().Set(ctx, key, val, time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
	}
	owner.stopUpstreamTurnAt = nil
	if first := owner.Running(); len(first) != 1 || first[0].TurnID != m.TurnID {
		t.Fatalf("first snapshot=%v", first)
	}
	if got := owner.Get(sid); got == nil || !got.remote || got.TurnID() != m.TurnID {
		t.Fatal("stale subscription")
	}
	if peer.verifySteerActor(sid, m.TurnID, "alice") == nil {
		t.Fatal("remote unattended steer allowed")
	}
	if err := owner.VerifyActiveTurnOwnership(ctx, sid, tid); err == nil {
		t.Fatal("old write lease accepted")
	}
	if err := owner.VerifyActiveTurnOwnership(ctx, sid, m.TurnID); err != nil {
		t.Fatal(err)
	}
}

func TestSteerOnlyInteractiveActor(t *testing.T) {
	prev := GetHARuntime()
	defer SetHARuntime(prev)
	SetHARuntime(nil)
	b := newTestBroker(nil, nil)
	l := &LiveTurn{sessionID: "s", turnID: "t", ownerUserID: "system:investigate", actorUserID: "alice", unattended: true}
	b.turns["s"] = l
	forwarded := 0
	b.steerRemote = func(context.Context, string, string, string) error { forwarded++; return nil }
	for _, mode := range []string{"follow_up", "steer"} {
		cmd := redisCtrlCommand{Kind: "steer_turn", SessionID: "s", TurnID: "t", ActorUserID: "alice", Mode: mode}
		if b.dispatchCtrlCommand(cmd) == nil || forwarded != 0 {
			t.Fatal("forwarded to unattended turn")
		}
	}
	l.unattended = false
	if b.verifySteerActor("s", "t", "bob") == nil {
		t.Fatal("different actor accepted")
	}
	if err := b.verifySteerActor("s", "t", "alice"); err != nil {
		t.Fatal(err)
	}
}
