package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
)

func (b *agentTurnBroker) hasRemoteAuthority() bool {
	rt := GetHARuntime()
	return rt != nil && rt.Redis != nil
}

// A separate stop marker cannot be overwritten by an in-flight event snapshot.
// The owner publishes it before contacting the Sidecar. It only fences this turn.
var startStopping = redis.NewScript(`
if redis.call("GET",KEYS[1]) ~= ARGV[1] then return 0 end
if redis.call("GET",KEYS[2]) == ARGV[1] then return 0 end
redis.call("SET", KEYS[2], ARGV[1], "PX", ARGV[2])
return 1`)

func fenceStoppingTurn(sid, tid string) (func(), error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return func() {}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
	defer cancel()
	key := store.RedisKeyAgentTurnStopping(sid)
	ok, err := startStopping.Run(ctx, rt.Redis.Client(), []string{store.RedisKeyAgentTurnActive(sid), key}, tid, turnRetain.Milliseconds()).Int()
	if err != nil || ok != 1 {
		return nil, newConfirmErr(http.StatusConflict, "turn_mismatch", "无法确认目标回合可停止")
	}
	return func() {
		cleanup, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
		defer cancel()
		turnActiveReleaseScript.Run(cleanup, rt.Redis.Client(), []string{key}, tid)
	}, nil
}

// Compare the complete authorized snapshot and claim the invocation in the same slot.
// Keep the claim even on ambiguous API errors. A new independent tool call is required.
var claimSecretInvocation = redis.NewScript(`
if redis.call("GET",KEYS[1]) ~= ARGV[1] or redis.call("GET",KEYS[2]) ~= ARGV[2] or redis.call("GET",KEYS[3]) == ARGV[1] then return 0 end
if redis.call("HSETNX",KEYS[4],ARGV[3],"1") == 0 then return 0 end
redis.call("PEXPIRE",KEYS[4],ARGV[4])
return 1`)

func (b *agentTurnBroker) claimSecretWrite(ctx context.Context, ticket agentSecretOOBTicket, pm PendingConfirmMeta, actor string) error {
	sid, tid, id := ticket.SessionID, ticket.TurnID, ticket.ToolUseID
	conflict := fmt.Errorf("%w: 调用已提交或回合状态变化，请重新核实", ErrK8sOpsConflict)
	if sid == "" || tid == "" || id == "" || ctx.Err() != nil {
		return conflict
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		m, _, ok, err := b.loadActiveRemoteTurnMetaChecked(ctx, sid, tid)
		if err != nil || !ok || restorePendingToolMeta(*m)[id] != pm || firstNonEmptyTrimmed(m.ActorUserID, m.OwnerUserID) != actor {
			return conflict
		}
		if allowed, _ := turnAllowsCluster(ticket.Cluster, m.IsSuperAdmin, m.AllowedClusters, m.DefaultCluster, m.SourceCluster); !allowed {
			return conflict
		}
		c, cancel := context.WithTimeout(ctx, turnRedisOpTimeout)
		defer cancel()
		claimed, err := claimSecretInvocation.Run(c, rt.Redis.Client(), []string{store.RedisKeyAgentTurnActive(sid), m.redisKey(), store.RedisKeyAgentTurnStopping(sid), store.RedisKeyAgentTurnSecretWrites(sid, tid)}, tid, m.wire, id, turnRetain.Milliseconds()).Int()
		if err != nil || claimed != 1 {
			return conflict
		}
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.turns[sid]
	if t == nil {
		return conflict
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.isInactiveLocked() || t.turnID != tid || t.pendingMeta[id] != pm || firstNonEmptyTrimmed(t.actorUserID, t.ownerUserID) != actor || t.secretWrites[id] {
		return conflict
	}
	if allowed, _ := turnAllowsCluster(ticket.Cluster, t.isSuperAdmin, t.allowedClusters, t.defaultCluster, t.sourceCluster); !allowed {
		return conflict
	}
	if t.secretWrites == nil {
		t.secretWrites = map[string]bool{}
	}
	t.secretWrites[id] = true
	return nil
}

func (b *agentTurnBroker) verifySteerActor(sid, tid, uid string) error {
	t := b.Get(sid)
	if t == nil {
		return newConfirmErr(http.StatusConflict, "turn_mismatch", "没有可插话的活跃回合")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.turnID != tid || t.isInactiveLocked() {
		return newConfirmErr(http.StatusConflict, "turn_mismatch", "插话请求对应的回合已过期")
	}
	actor := firstNonEmptyTrimmed(t.actorUserID, t.ownerUserID)
	if t.unattended || strings.HasPrefix(actor, "system:") || actor != "" && uid != actor {
		return newConfirmErr(http.StatusForbidden, "turn_actor_mismatch", "仅可向本人发起的交互回合插话")
	}
	return nil
}

func (b *agentTurnBroker) remoteSnapshot(meta *redisTurnMeta) *LiveTurn {
	return &LiveTurn{
		sessionID:            meta.SessionID,
		turnID:               meta.TurnID,
		title:                meta.Title,
		ownerUserID:          meta.OwnerUserID,
		actorUserID:          meta.ActorUserID,
		unattended:           meta.Unattended,
		kind:                 meta.Kind,
		sourceCluster:        meta.SourceCluster,
		defaultCluster:       meta.DefaultCluster,
		isInitialBindingTurn: meta.IsInitialBindingTurn,
		startedAt:            time.Unix(0, meta.StartedAtNs),
		endedAt:              time.Unix(0, meta.EndedAtNs),
		done:                 meta.Done,
		stopped:              meta.Stopped,
		pending:              restorePendingToolNames(*meta),
		pendingMeta:          restorePendingToolMeta(*meta),
		broker:               b,
		remote:               true,
		ownerPod:             meta.OwnerPod,
		ownerSidecarURL:      meta.OwnerSidecarURL,
		ownerSidecarPod:      meta.OwnerSidecarPod,
	}
}
