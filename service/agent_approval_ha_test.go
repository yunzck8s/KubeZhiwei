package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestAgentHostExecTier0SessionGrantTurnSnapshot(t *testing.T) {
	mr, _, rs := setupR4Miniredis(t)
	prev := HostExecApprovals
	t.Cleanup(func() { HostExecApprovals = prev })
	writer := NewHostExecApprovalStore(rs)
	HostExecApprovals = NewHostExecApprovalStore(rs)
	if err := writer.GrantTier0Session(t.Context(), "s1", "alice"); err != nil {
		t.Fatal(err)
	}
	svc := &AgentService{cfg: &config.AgentConfig{MCPToken: "test-token"}}
	req := &AgentChatRequest{ExecutionScope: &AgentExecutionScope{
		UserID: "alice", HostExecPolicy: HostExecPolicyReadonly, HostExecTier0Policy: HostExecTier0PolicySessionOnce,
	}}
	check := func(sid string, want bool) {
		t.Helper()
		scope, token, err := svc.prepareTurnExecutionScope(t.Context(), req, &AgentSession{ID: sid}, "next")
		if err != nil {
			t.Fatal(err)
		}
		verified, err := VerifyAgentMCPScopeToken("test-token", token)
		if err != nil {
			t.Fatal(err)
		}
		for _, snapshot := range []*AgentExecutionScope{scope, verified} {
			raw, _ := json.Marshal(snapshot)
			if granted := strings.Contains(string(raw), `"host_exec_tier0_session_granted":true`); granted != want {
				t.Errorf("grant=%t want %t scope=%s", granted, want, raw)
			}
		}
		req.ExecutionScope = scope
	}
	check("s1", true)
	check("s2", false)
	req.ExecutionScope.UserID = "bob"
	check("s1", false)
	req.ExecutionScope.UserID = "alice"
	req.ExecutionScope.HostExecTier0Policy = HostExecTier0PolicyAlwaysAsk
	check("s1", false)
	if _, err := verifyHostExecApproval(t.Context(), &mcpAuthzDecision{UserID: "alice", Scope: req.ExecutionScope}, "host", "df -h", 0); err == nil {
		t.Fatal("always_ask reused a session_once grant")
	}
	req.ExecutionScope.HostExecTier0Policy = HostExecTier0PolicySessionOnce
	req.ExecutionScope.AuthMode = AgentAuthModeWatch
	check("s1", false)
	req.ExecutionScope.AuthMode = AgentAuthModeInteractive
	check("s1", true)
	mr.FastForward(HostExecTier0SessionTTL + time.Second)
	if _, err := verifyHostExecApproval(t.Context(), &mcpAuthzDecision{UserID: "alice", Scope: req.ExecutionScope}, "host", "df -h", 0); err == nil {
		t.Fatal("expired grant was accepted from the turn snapshot")
	}
	check("s1", false)
}

func TestAgentTurnLegacyApprovalOwnerRelay(t *testing.T) {
	mr, _, rs := setupR4Miniredis(t)
	oldHA, oldTurns := GetHARuntime(), Turns
	t.Cleanup(func() { SetHARuntime(oldHA); Turns = oldTurns })
	SetHARuntime(&HARuntime{Redis: rs, HAEnabled: true, PodName: "new"})
	Turns = &agentTurnBroker{turns: map[string]*LiveTurn{}}
	const sid, tid, tool = "s-roll", "old-turn", "cmd"
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_ = mr.Set(store.RedisKeyAgentTurnActive(sid), tid)
	_ = mr.Set(store.RedisKeyAgentTurnMeta(sid), `{"session_id":"s-roll","turn_id":"earlier","owner_pod":"new","done":true}`)
	_ = mr.Set("kubea:agent:turn:{s-roll}:meta:v3", `{"session_id":"s-roll","turn_id":"old-turn","owner_pod":"old","actor_user_id":"alice","pending_tool_meta":{"cmd":{"tool_name":"mcp__kubea__host_exec"}}}`)
	svc := &AgentService{}
	sub := rs.Subscribe(ctx, store.RedisChannelAgentTurnCtrl("old"))
	defer sub.Close()
	if _, err := sub.Receive(ctx); err != nil {
		t.Fatal(err)
	}
	received := make(chan redisCtrlCommand, 1)
	go func() {
		msg, err := sub.ReceiveMessage(ctx)
		if err != nil {
			return
		}
		var cmd redisCtrlCommand
		if json.Unmarshal([]byte(msg.Payload), &cmd) == nil {
			received <- cmd
			_ = rs.Publish(ctx, cmd.ReplyChannel, `{"ok":true}`)
		}
	}()
	if err := svc.ConfirmToolWithAnswersForActor(ctx, "bob", sid, tid, tool, "allow", "", nil); err == nil {
		t.Fatal("relay accepted mismatched actor")
	}
	if err := svc.ConfirmToolWithAnswersForActor(ctx, "alice", sid, tid, tool, "allow_always", "", nil); err == nil {
		t.Fatal("relay accepted a session grant without a command tier")
	}
	if err := svc.ConfirmToolWithAnswersForActor(ctx, "alice", sid, tid, tool, "allow", "ok\nnow", nil); err != nil {
		t.Fatal(err)
	}
	cmd := <-received
	if cmd.ActorUserID != "alice" || cmd.ToolUseID != tool || cmd.TurnID != tid || cmd.Decision != "allow" || cmd.Reason != "ok now" {
		t.Fatalf("wrong legacy relay envelope: %+v", cmd)
	}
	if _, err := Turns.MintToolApprovalForConfirm(ctx, "alice", sid, tid, tool, "allow"); err == nil {
		t.Fatal("new owner cannot mint against a legacy snapshot")
	}
}

func TestAgentTurnPendingMetadataVersions(t *testing.T) {
	mr, _, rs := setupR4Miniredis(t)
	oldHA := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(oldHA) })
	SetHARuntime(&HARuntime{Redis: rs, HAEnabled: true, PodName: "new"})
	const sid, tid = "s-meta", "t-meta"
	const v3 = "kubea:agent:turn:{s-meta}:meta:v3"
	const v4 = "kubea:agent:turn:{s-meta}:meta:v4"
	b := &agentTurnBroker{turns: map[string]*LiveTurn{}}
	host := PendingConfirmMeta{ToolName: "mcp__kubea__host_exec", HostID: "host-a", CommandSHA256: "command-hash", CommandTier: 1}
	ext := PendingConfirmMeta{ToolName: "mcp__ext__cmdb__lookup", ExtServerID: "cmdb", ExtToolName: "lookup", ExtArgsSHA256: "args-hash"}
	live := &LiveTurn{sessionID: sid, turnID: tid, actorUserID: "alice",
		pending:     map[string]string{"cmd": host.ToolName, "ext": ext.ToolName},
		pendingMeta: map[string]PendingConfirmMeta{"cmd": host, "ext": ext},
	}
	defer clearLocalTurnLeaseGen(sid, tid)
	if !live.mirrorRekeySnapshot(sid) {
		t.Fatal("rekey failed")
	}
	check := func() {
		t.Helper()
		raw, _ := mr.Get(v3)
		if !strings.Contains(raw, host.ToolName) || strings.Contains(raw, "command-hash") || strings.Contains(raw, "args-hash") {
			t.Fatalf("v3 must expose only the legacy projection: %s", raw)
		}
		raw, _ = mr.Get(v4)
		if !strings.Contains(raw, "command-hash") || !strings.Contains(raw, "args-hash") {
			t.Fatalf("v4 pending payload missing: %s", raw)
		}
		for id, want := range live.pendingMeta {
			got, _, err := b.LookupActivePendingForTurn(t.Context(), sid, tid, id)
			if err != nil || got != want {
				t.Fatalf("pending %s = %+v, %v", id, got, err)
			}
		}
	}
	check()
	mr.FastForward(time.Second)
	if ok, lost := live.renewLeaseOnce(sid, tid); !ok || lost || mr.TTL(v4) != turnRetain || mr.TTL(v3) != turnRetain {
		t.Fatal("legacy and current turn snapshots must renew together")
	}
	live.mirrorMetaOnlyToRedis(sid, live.buildRedisMetaLocked(1))
	check()
	live.pendingMeta["cmd"] = PendingConfirmMeta{ToolName: host.ToolName, CommandSHA256: "command-hash"}
	if !live.mirrorFencedEventToRedis(redisTurnPubEvent{TurnID: tid, Event: "tool_confirm_request"}, live.buildRedisMetaLocked(1)) {
		t.Fatal("event mirror failed")
	}
	check()
	if _, _, _, err := b.ValidateConfirmForTurn(t.Context(), "alice", sid, tid, "cmd", "allow", "", nil); err == nil {
		t.Fatal("missing host must still fail for v4")
	}
	live.done = true
	if !live.mirrorFinishToRedis() || mr.Exists(store.RedisKeyAgentTurnActive(sid)) {
		t.Fatal("finish failed")
	}
	for _, key := range []string{v3, v4} {
		raw, _ := mr.Get(key)
		if !strings.Contains(raw, `"done":true`) {
			t.Fatalf("missing terminal snapshot in %s", key)
		}
	}
}
