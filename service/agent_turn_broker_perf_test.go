package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestTurnBrokerRunningSet_SAddSRemStaleAndMetaRBAC(t *testing.T) {
	rt, _, _, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	ctx := context.Background()

	rel1 := make(chan struct{})
	rel2 := make(chan struct{})
	started1 := make(chan struct{})
	started2 := make(chan struct{})

	brokerA := newAgentTurnBroker(
		func(_ context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
			switch req.Message {
			case "human-msg":
				close(started1)
				<-rel1
			case "inv-msg":
				emit("resolved", raw(map[string]any{"session_id": "s-inv-new"}))
				close(started2)
				<-rel2
			}
			return nil
		},
		func(string) error { return nil },
	)
	defer brokerA.Close()

	// 1. Known SessionID turn -> SADD on start
	t1, err := brokerA.Start(&AgentChatRequest{
		SessionID:   "s-human-1",
		Message:     "human-msg",
		OwnerUserID: "u-alice",
		Context:     &AgentChatContext{Cluster: "TST-1"},
	}, "Human Check")
	if err != nil {
		t.Fatalf("Start t1 failed: %v", err)
	}
	<-started1

	// 2. Empty SessionID turn -> SADD after rekey/resolved
	t2, err := brokerA.Start(&AgentChatRequest{
		Message:       "inv-msg",
		OwnerUserID:   "system:investigate",
		Kind:          AgentSessionKindInvestigate,
		SourceCluster: "PROD",
	}, "Investigate Alert")
	if err != nil {
		t.Fatalf("Start t2 failed: %v", err)
	}
	<-started2
	waitFor(t, "rekeyed session in Redis running SET", func() bool {
		ok, _ := rt.Redis.Client().SIsMember(ctx, store.RedisKeyAgentRunningTurns(), "s-inv-new").Result()
		return ok
	})

	members, err := rt.Redis.Client().SMembers(ctx, store.RedisKeyAgentRunningTurns()).Result()
	if err != nil {
		t.Fatalf("SMembers failed: %v", err)
	}
	if len(members) != 2 {
		t.Fatalf("expected 2 members in running SET, got %v", members)
	}

	// Inject two stale entries: one with expired/missing meta, one with Done=true
	_ = rt.Redis.Client().SAdd(ctx, store.RedisKeyAgentRunningTurns(), "s-stale-missing", "s-stale-done").Err()
	doneMetaRaw, _ := json.Marshal(redisTurnMeta{
		SessionID:   "s-stale-done",
		TurnID:      "turn-done",
		Title:       "Finished",
		OwnerPod:    "pod-dead",
		StartedAtNs: time.Now().Add(-time.Minute).UnixNano(),
		Done:        true,
	})
	_ = rt.Redis.Client().Set(ctx, store.RedisKeyAgentTurnMeta("s-stale-done"), string(doneMetaRaw), time.Minute).Err()

	// Switch to pod-b and query Running() -> must read from SET + MGetClusterSafe, carry RBAC metadata, and lazily SREM stale IDs
	rtB := *rt
	rtB.PodName = "pod-b"
	SetHARuntime(&rtB)
	brokerB := newAgentTurnBroker(nil, nil)
	defer brokerB.Close()

	running := brokerB.Running()
	if len(running) != 2 {
		t.Fatalf("expected 2 active running turns on pod-b, got %+v", running)
	}
	byID := make(map[string]RunningTurn, len(running))
	for _, r := range running {
		byID[r.SessionID] = r
		// Verify internal RBAC fields are NOT leaked in JSON serialization
		b, _ := json.Marshal(r)
		if strings.Contains(string(b), "owner_user_id") || strings.Contains(string(b), "u-alice") || strings.Contains(string(b), "system:investigate") {
			t.Fatalf("RunningTurn JSON leaked internal RBAC fields: %s", string(b))
		}
	}
	if got := byID["s-human-1"]; got.OwnerUserID != "u-alice" || got.Kind != "" || got.SourceCluster != "TST-1" {
		t.Fatalf("unexpected RBAC metadata for s-human-1: %+v", got)
	}
	if got := byID["s-inv-new"]; got.OwnerUserID != "system:investigate" || got.Kind != AgentSessionKindInvestigate || got.SourceCluster != "PROD" {
		t.Fatalf("unexpected RBAC metadata for s-inv-new: %+v", got)
	}

	// Stale IDs must have been lazily SREM'd
	membersAfterCleanup, err := rt.Redis.Client().SMembers(ctx, store.RedisKeyAgentRunningTurns()).Result()
	if err != nil {
		t.Fatalf("SMembers after cleanup failed: %v", err)
	}
	if len(membersAfterCleanup) != 2 {
		t.Fatalf("expected stale IDs lazily SREM'd leaving 2 members, got %v", membersAfterCleanup)
	}

	// Finish both turns -> SREM on finish leaves SET empty
	close(rel1)
	close(rel2)
	waitFor(t, "t1 done", t1.Done)
	waitFor(t, "t2 done", t2.Done)
	waitFor(t, "running SET empty after finish", func() bool {
		n, err := rt.Redis.Client().SCard(ctx, store.RedisKeyAgentRunningTurns()).Result()
		return err == nil && n == 0
	})
}
