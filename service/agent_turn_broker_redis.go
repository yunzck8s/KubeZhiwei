package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

const (
	turnRedisOpTimeout     = 2 * time.Second
	turnCtrlRelayTimeout   = 6 * time.Second
	turnRemoteMetaPollWait = 5 * time.Second
	turnActiveTTL          = 2 * time.Minute
)

var (
	turnStartClaimScript = redis.NewScript(`
if redis.call("EXISTS", KEYS[1]) == 1 or (KEYS[3] and redis.call("EXISTS",KEYS[3]) == 1) then
	return 0
end
local gen = 1
if KEYS[4] and KEYS[4] ~= "" then
	gen = redis.call("INCR", KEYS[4])
	redis.call("PEXPIRE", KEYS[4], 86400000)
end
redis.call("SET", KEYS[1], ARGV[1], "PX", tonumber(ARGV[2]))
redis.call("SET", KEYS[2], ARGV[3], "PX", tonumber(ARGV[4]))
redis.call("SET", KEYS[5], ARGV[5], "PX", tonumber(ARGV[4]))
return gen
`)

	turnActiveReleaseScript = redis.NewScript(`
local cur = redis.call("GET", KEYS[1])
if not cur then
	return 2
end
if cur == ARGV[1] then
	redis.call("DEL", KEYS[1])
	return 1
end
return 0
`)

	turnActiveMetaLookupScript = redis.NewScript(`
local active = redis.call("GET", KEYS[1])
if not active or active == "" then
	return {"", ""}
end
if ARGV[1] ~= "" and active ~= ARGV[1] then
	return {"", ""}
end
if KEYS[3] and redis.call("GET", KEYS[3]) == active then
	return {active, "stopping"}
end
local meta = redis.call("GET", KEYS[2])
local old = redis.call("GET", KEYS[4])
return {active, meta or "", (old ~= meta and old) or ""}
`)

	turnPublishEventScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) ~= ARGV[1] then
	return 0
end
if KEYS[4] and KEYS[4] ~= "" and ARGV[6] and tonumber(ARGV[6]) and tonumber(ARGV[6]) > 0 then
	local curGen = tonumber(redis.call("GET", KEYS[4]) or "0") or 0
	if curGen > tonumber(ARGV[6]) then
		return -1
	end
end
redis.call("PEXPIRE", KEYS[1], ARGV[2])
redis.call("SET", KEYS[2], ARGV[3], "PX", ARGV[4])
redis.call("SET", KEYS[5], ARGV[7], "PX", ARGV[4])
if ARGV[5] ~= "" then
	redis.call("RPUSH", KEYS[3], ARGV[5])
end
redis.call("PEXPIRE", KEYS[3], ARGV[4])
return 1
`)
)

type redisTurnMeta struct {
	wire                 string
	legacyV3             bool
	Unattended           bool                          `json:"unattended,omitempty"`
	SessionID            string                        `json:"session_id"`
	TurnID               string                        `json:"turn_id,omitempty"`
	Title                string                        `json:"title"`
	OwnerPod             string                        `json:"owner_pod"`
	OwnerSidecarURL      string                        `json:"owner_sidecar_url,omitempty"`
	OwnerSidecarPod      string                        `json:"owner_sidecar_pod,omitempty"`
	OwnerUserID          string                        `json:"owner_user_id,omitempty"`
	ActorUserID          string                        `json:"actor_user_id,omitempty"`
	Kind                 string                        `json:"kind,omitempty"`
	SourceCluster        string                        `json:"source_cluster,omitempty"`
	DefaultCluster       string                        `json:"default_cluster,omitempty"`
	AllowedClusters      []string                      `json:"allowed_clusters,omitempty"`
	IsSuperAdmin         bool                          `json:"is_super_admin,omitempty"`
	IsInitialBindingTurn bool                          `json:"is_initial_binding_turn,omitempty"`
	StartedAtNs          int64                         `json:"started_at_ns"`
	EndedAtNs            int64                         `json:"ended_at_ns,omitempty"`
	Done                 bool                          `json:"done"`
	Stopped              bool                          `json:"stopped,omitempty"`
	Interrupted          bool                          `json:"interrupted,omitempty"`
	LeaseGeneration      int64                         `json:"lease_generation,omitempty"`
	ReplaySeq            int                           `json:"replay_seq,omitempty"`
	ReplayTerminal       bool                          `json:"replay_terminal,omitempty"`
	PendingTools         []string                      `json:"pending_tools,omitempty"`
	PendingToolNames     map[string]string             `json:"pending_tool_names,omitempty"`
	PendingToolMeta      map[string]PendingConfirmMeta `json:"pending_tool_meta,omitempty"`
	NextSeq              int                           `json:"next_seq,omitempty"`
	Overflow             bool                          `json:"overflow,omitempty"`
}

type redisTurnPubEvent struct {
	TurnID     string          `json:"turn_id,omitempty"`
	Seq        int             `json:"seq"`
	Event      string          `json:"event"`
	Data       json.RawMessage `json:"data"`
	MemoryV1   json.RawMessage `json:"memory_v1,omitempty"`
	TS         int64           `json:"ts"`
	DoneMarker bool            `json:"done_marker,omitempty"`
}

const publishTurnEventCommand = "publish_event_v2"

type redisCtrlCommand struct {
	Kind            string            `json:"kind"` // stop_turn | confirm_tool | steer_turn | schedule_cancel | publish_event_v2
	SessionID       string            `json:"session_id,omitempty"`
	TurnID          string            `json:"turn_id,omitempty"`
	LeaseGeneration int64             `json:"lease_generation,omitempty"`
	TargetTaskID    string            `json:"target_task_id,omitempty"`
	ActorUserID     string            `json:"actor_user_id,omitempty"`
	ToolUseID       string            `json:"tool_use_id,omitempty"`
	Decision        string            `json:"decision,omitempty"`
	Reason          string            `json:"reason,omitempty"`
	Answers         map[string]string `json:"answers"`
	Message         string            `json:"message,omitempty"`
	Mode            string            `json:"mode,omitempty"`
	RunID           string            `json:"run_id,omitempty"`
	Event           string            `json:"event,omitempty"`
	EventData       json.RawMessage   `json:"event_data,omitempty"`
	ReplyChannel    string            `json:"reply_channel,omitempty"`
}

type redisCtrlReply struct {
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
	StatusCode int    `json:"status_code,omitempty"`
	ErrorCode  string `json:"error_code,omitempty"`
}

var (
	schedCancelMu      sync.RWMutex
	schedCancelHandler func(runID string) error
)

func registerScheduleCancelHandler(fn func(runID string) error) {
	schedCancelMu.Lock()
	schedCancelHandler = fn
	schedCancelMu.Unlock()
}

func (b *agentTurnBroker) ensureCtrlSubscriber() {
	rt := GetHARuntime()
	if b == nil || rt == nil || rt.Redis == nil {
		return
	}
	pod := currentPodName()
	b.ctrlMu.Lock()
	if b.ctrlRunning && b.ctrlRedis == rt.Redis && b.ctrlPod == pod {
		b.ctrlMu.Unlock()
		return
	}
	if b.ctrlCancel != nil {
		b.ctrlCancel()
		b.ctrlCancel = nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.ctrlCancel = cancel
	b.ctrlRedis = rt.Redis
	b.ctrlPod = pod
	b.ctrlRunning = true
	b.ctrlMu.Unlock()

	sub := rt.Redis.Subscribe(ctx, store.RedisChannelAgentTurnCtrl(pod))
	b.wg.Add(1)
	go func(rdb *store.RedisStore, ps *redis.PubSub, subCtx context.Context) {
		defer b.wg.Done()
		defer ps.Close()
		ch := ps.Channel()
		for {
			select {
			case <-b.closeCh:
				return
			case <-subCtx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				var cmd redisCtrlCommand
				if json.Unmarshal([]byte(msg.Payload), &cmd) != nil {
					continue
				}
				go b.handleCtrlCommand(rdb, cmd)
			}
		}
	}(rt.Redis, sub, ctx)
}

func (b *agentTurnBroker) stopCtrlSubscriber() {
	b.ctrlMu.Lock()
	cancel := b.ctrlCancel
	b.ctrlCancel = nil
	b.ctrlRunning = false
	b.ctrlRedis = nil
	b.ctrlMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (b *agentTurnBroker) handleCtrlCommand(rdb *store.RedisStore, cmd redisCtrlCommand) {
	err := b.dispatchCtrlCommand(cmd)
	if cmd.ReplyChannel != "" && rdb != nil {
		rep := redisCtrlReply{OK: err == nil}
		if err != nil {
			if status, code, ok := ConfirmErrorHTTPStatus(err); ok {
				rep.StatusCode = status
				rep.ErrorCode = code
				rep.Error = err.Error()
			} else {
				logger.Warn(fmt.Sprintf("handleCtrlCommand 执行失败 kind=%s session=%s turn=%s: %v", cmd.Kind, cmd.SessionID, cmd.TurnID, err))
				rep.Error = "跨副本控制指令执行失败，请稍后重试"
			}
		}
		if raw, merr := json.Marshal(rep); merr == nil {
			ctx, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
			_ = rdb.Publish(ctx, cmd.ReplyChannel, string(raw))
			cancel()
		}
	}
}

func (b *agentTurnBroker) relayCtrlCommand(ctx context.Context, targetPod string, cmd redisCtrlCommand) error {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return errString("Redis 不可用，无法跨副本中继指令")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rCtx, cancel := context.WithTimeout(ctx, turnCtrlRelayTimeout)
	defer cancel()

	replyChName := "kubea:pubsub:turn_reply:" + uuid.NewString()
	cmd.ReplyChannel = replyChName
	ps := rt.Redis.Subscribe(rCtx, replyChName)
	defer ps.Close()
	if _, err := ps.Receive(rCtx); err != nil {
		logger.Warn(fmt.Sprintf("relayCtrlCommand 订阅回执失败 target=%s kind=%s: %v", targetPod, cmd.Kind, err))
		return errString("跨副本控制通道暂不可用，请稍后重试")
	}
	raw, err := json.Marshal(cmd)
	if err != nil {
		return err
	}
	if err := rt.Redis.Publish(rCtx, store.RedisChannelAgentTurnCtrl(targetPod), string(raw)); err != nil {
		logger.Warn(fmt.Sprintf("relayCtrlCommand 发布指令失败 target=%s kind=%s: %v", targetPod, cmd.Kind, err))
		return errString("跨副本控制指令发送失败，请稍后重试")
	}
	msgCh := ps.Channel()
	select {
	case <-rCtx.Done():
		logger.Warn(fmt.Sprintf("relayCtrlCommand 等待回执超时 target=%s kind=%s", targetPod, cmd.Kind))
		return errString("跨副本控制指令等待回执超时，请稍后重试")
	case msg, ok := <-msgCh:
		if !ok {
			return errString("跨副本控制通道意外关闭，请稍后重试")
		}
		var rep redisCtrlReply
		if err := json.Unmarshal([]byte(msg.Payload), &rep); err != nil {
			logger.Warn(fmt.Sprintf("relayCtrlCommand 解析回执失败 target=%s kind=%s: %v", targetPod, cmd.Kind, err))
			return errString("跨副本控制回执解析失败，请稍后重试")
		}
		if !rep.OK {
			msgText := firstNonEmptyTrimmed(rep.Error, "跨副本控制指令执行失败，请稍后重试")
			if rep.StatusCode > 0 {
				return &SidecarHTTPError{
					StatusCode: rep.StatusCode,
					Body:       msgText,
					Code:       rep.ErrorCode,
				}
			}
			return errString(msgText)
		}
		return nil
	}
}

// RelayScheduleCancel 把定时任务取消指令转发到持有运行实例的副本
func (b *agentTurnBroker) RelayScheduleCancel(ctx context.Context, ownerPod, runID string) error {
	return b.relayCtrlCommand(ctx, ownerPod, redisCtrlCommand{
		Kind:  "schedule_cancel",
		RunID: runID,
	})
}

// relayPublishEvent 在回合所属副本发布事件，沿用该回合的 Redis 流序号。
func (b *agentTurnBroker) relayPublishEvent(ctx context.Context, ownerPod, sessionID, turnID, event string, data json.RawMessage) error {
	return b.relayCtrlCommand(ctx, ownerPod, redisCtrlCommand{
		Kind:      turnEventCommand(event),
		SessionID: sessionID,
		TurnID:    turnID,
		Event:     event,
		EventData: data,
	})
}

// OwnerPod 返回会话当前活跃回合的所在副本名（未在运行或不存在返回空）
func (b *agentTurnBroker) OwnerPod(sessionID string) string {
	if b == nil || sessionID == "" {
		return ""
	}
	b.mu.Lock()
	local := b.turns[sessionID]
	b.mu.Unlock()
	var inactiveLocalTID string
	if local != nil {
		local.mu.Lock()
		running := !local.isInactiveLocked()
		inactiveLocalTID = strings.TrimSpace(local.turnID)
		local.mu.Unlock()
		if running {
			if b.verifyLocalActiveInRedis(context.Background(), sessionID, inactiveLocalTID) {
				return currentPodName()
			}
			inactiveLocalTID = ""
		}
	}
	if meta, ok := b.loadActiveRemoteTurnMeta(sessionID, ""); ok {
		if inactiveLocalTID != "" && meta.TurnID == inactiveLocalTID {
			return ""
		}
		return meta.OwnerPod
	}
	return ""
}

func (b *agentTurnBroker) loadRemoteTurnMeta(sessionID string) *redisTurnMeta {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
	meta, err := readRetainedTurnMeta(ctx, rt.Redis, sessionID)
	cancel()
	if err != nil {
		logger.Warn("读取 Redis turn meta 失败: " + err.Error())
	}
	return meta
}

func appendRunningTurnFromMeta(meta redisTurnMeta, seenLocal map[string]bool, out *[]RunningTurn) bool {
	if meta.Done || meta.SessionID == "" || seenLocal[meta.SessionID] {
		return false
	}
	seenLocal[meta.SessionID] = true
	*out = append(*out, RunningTurn{
		SessionID:       meta.SessionID,
		TurnID:          meta.TurnID,
		Title:           meta.Title,
		StartedAt:       time.Unix(0, meta.StartedAtNs).Format(time.RFC3339),
		PendingConfirms: pendingCountFromMeta(meta),
		OwnerUserID:     meta.OwnerUserID,
		Kind:            meta.Kind,
		SourceCluster:   meta.SourceCluster,
	})
	return true
}

func (b *agentTurnBroker) listRemoteRunningTurns(seenLocal map[string]bool) []RunningTurn {
	return listRemoteRunningTurnsV2(b, seenLocal)
}

func (b *agentTurnBroker) tryClaimRemoteTurnStart(t *LiveTurn) (bool, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || t == nil || strings.TrimSpace(t.sessionID) == "" {
		return true, nil
	}
	meta := t.buildRedisMetaLocked(0)
	metaRaw, legacy, err := marshalTurnMeta(meta)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
	defer cancel()
	activeKey := store.RedisKeyAgentTurnActive(t.sessionID)
	metaKey := store.RedisKeyAgentTurnMeta(t.sessionID)
	res, err := turnStartClaimScript.Run(
		ctx,
		rt.Redis.Client(),
		[]string{activeKey, metaKey, store.RedisKeyAgentTurnActiveV1(t.sessionID), store.RedisKeyAgentTurnLeaseGen(t.sessionID), store.RedisKeyAgentTurnMetaV3(t.sessionID)},
		t.turnID,
		strconv.FormatInt(int64(turnActiveTTL/time.Millisecond), 10),
		metaRaw,
		strconv.FormatInt(int64(turnRetain/time.Millisecond), 10),
		legacy,
	).Int64()
	if err != nil {
		logger.Warn(fmt.Sprintf("tryClaimRemoteTurnStart 检查/占位远端回合锁失败 session=%s turn=%s: %v", t.sessionID, t.turnID, err))
		return false, errString("无法校验会话运行状态，请稍后重试")
	}
	if res >= 1 {
		setLocalTurnLeaseGen(t.sessionID, t.turnID, res)
		_ = addRunningTurnIndex(ctx, rt.Redis, t.sessionID, t.turnID)
		return true, nil
	}
	return false, nil
}

func (b *agentTurnBroker) releaseRemoteTurnActive(sessionID, turnID string) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnID) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
	defer cancel()
	res, err := turnActiveReleaseScript.Run(ctx, rt.Redis.Client(), []string{store.RedisKeyAgentTurnActive(sessionID)}, turnID).Int64()
	if err == nil && (res == 1 || res == 2) {
		_ = removeRunningTurnIndex(ctx, rt.Redis, sessionID, turnID)
		clearLocalTurnLeaseGen(sessionID, turnID)
		revokeLLMRouteForTurn(ctx, sessionID, turnID)
	}
}

func (t *LiveTurn) buildRedisMetaLocked(nextSeq int) redisTurnMeta {
	pending := make([]string, 0, len(t.pending))
	for id := range t.pending {
		pending = append(pending, id)
	}
	var endedNs int64
	if !t.endedAt.IsZero() {
		endedNs = t.endedAt.UnixNano()
	}
	return redisTurnMeta{
		SessionID:            t.sessionID,
		TurnID:               t.turnID,
		Title:                t.title,
		OwnerPod:             currentPodName(),
		OwnerSidecarURL:      t.ownerSidecarURL,
		OwnerSidecarPod:      t.ownerSidecarPod,
		OwnerUserID:          t.ownerUserID,
		ActorUserID:          t.actorUserID,
		Unattended:           t.unattended,
		Kind:                 t.kind,
		SourceCluster:        t.sourceCluster,
		DefaultCluster:       t.defaultCluster,
		AllowedClusters:      append([]string(nil), t.allowedClusters...),
		IsSuperAdmin:         t.isSuperAdmin,
		IsInitialBindingTurn: t.isInitialBindingTurn,
		StartedAtNs:          t.startedAt.UnixNano(),
		EndedAtNs:            endedNs,
		Done:                 t.done,
		Stopped:              t.stopped,
		LeaseGeneration:      getLocalTurnLeaseGen(t.sessionID, t.turnID),
		ReplaySeq:            t.replaySeq,
		ReplayTerminal:       t.replayTerminal,
		PendingTools:         pending,
		PendingToolNames:     clonePendingToolNames(t.pending),
		PendingToolMeta:      clonePendingToolMeta(t.pendingMeta),
		NextSeq:              nextSeq,
		Overflow:             t.redisOverflow,
	}
}

func turnEventsRedisKey(sessionID, turnID string) string {
	if strings.TrimSpace(turnID) != "" {
		return store.RedisKeyAgentTurnEventsForTurn(sessionID, turnID)
	}
	return store.RedisKeyAgentTurnEvents(sessionID)
}

func (t *LiveTurn) mirrorFencedEventToRedis(pub redisTurnPubEvent, meta redisTurnMeta) bool {
	accepted, _, _ := t.mirrorFencedEventToRedisDetailed(pub, meta)
	return accepted
}

func (t *LiveTurn) mirrorFencedEventToRedisDetailed(pub redisTurnPubEvent, meta redisTurnMeta) (accepted, lost bool, err error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return true, false, nil
	}
	t.redisMu.Lock()
	defer t.redisMu.Unlock()

	evRaw, err := pub.marshalForRedis()
	if err != nil {
		return false, false, err
	}
	metaRaw, legacy, err := marshalTurnMeta(meta)
	if err != nil {
		return false, false, err
	}
	var replay []byte
	overflow := t.redisOverflow || t.redisBytes+len(evRaw) > turnBufferMaxBytes
	if !overflow {
		replay = evRaw
	} else if !t.redisOverflow {
		replay, _ = json.Marshal(redisTurnPubEvent{
			TurnID: pub.TurnID, Seq: pub.Seq, Event: "buffer_overflow",
			Data: json.RawMessage(`{"reason":"buffer_limit"}`), TS: pub.TS,
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
	defer cancel()
	sid := meta.SessionID
	res, err := turnPublishEventScript.Run(ctx, rt.Redis.Client(), []string{
		store.RedisKeyAgentTurnActive(sid), store.RedisKeyAgentTurnMeta(sid), turnEventsRedisKey(sid, pub.TurnID), store.RedisKeyAgentTurnLeaseGen(sid), store.RedisKeyAgentTurnMetaV3(sid),
	}, pub.TurnID, turnActiveTTL.Milliseconds(), metaRaw, turnRetain.Milliseconds(), string(replay), strconv.FormatInt(getLocalTurnLeaseGen(sid, pub.TurnID), 10), legacy).Int()
	if err != nil {
		return false, false, err
	}
	if res == -1 {
		t.triggerGenerationSuperseded()
		return false, false, nil
	}
	if res != 1 {
		return false, true, nil
	}
	t.redisOverflow = overflow
	t.redisBytes += len(replay)
	_ = rt.Redis.Publish(ctx, store.RedisChannelAgentTurn(sid), string(evRaw))
	return true, false, nil
}

func (t *LiveTurn) mirrorEventToRedis(sid string, pub redisTurnPubEvent, meta redisTurnMeta, appendList bool) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || strings.TrimSpace(sid) == "" {
		return
	}
	if pub.TurnID == "" {
		pub.TurnID = meta.TurnID
	}
	_, lost, err := t.mirrorFencedEventToRedisDetailed(pub, meta)
	if err != nil {
		logger.Warn("镜像回合事件到 Redis 失败 session=" + sid + " turn=" + pub.TurnID + ": " + err.Error())
		return
	}
	if appendList && lost {
		t.triggerLeaseLost()
	}
}

func (t *LiveTurn) mirrorRekeySnapshot(sessionID string) bool {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || strings.TrimSpace(sessionID) == "" {
		return true
	}
	t.mu.Lock()
	events := append([]TurnEvent(nil), t.events...)
	t.nextRedisSeq = len(events)
	meta := t.buildRedisMetaLocked(t.nextRedisSeq)
	tid := t.turnID
	done := t.done
	t.mu.Unlock()

	t.redisMu.Lock()
	metaRaw, legacy, err := marshalTurnMeta(meta)
	if err != nil {
		t.redisMu.Unlock()
		logger.Warn("序列化 rekey 回合元数据失败 session=" + sessionID + " turn=" + tid + ": " + err.Error())
		return false
	}
	overflow := t.redisOverflow
	bytes := t.redisBytes
	args := make([]any, 0, 7+len(events))
	args = append(args, tid, turnActiveTTL.Milliseconds(), metaRaw, turnRetain.Milliseconds(), turnRetain.Milliseconds(), "1", legacy)
	for i, ev := range events {
		raw, merr := (redisTurnPubEvent{TurnID: tid, Seq: i, Event: ev.Event, Data: ev.Data, TS: ev.TS}).marshalForRedis()
		if merr != nil {
			continue
		}
		if !overflow {
			if bytes+len(raw) > turnBufferMaxBytes {
				overflow = true
				overflowEv, _ := json.Marshal(redisTurnPubEvent{TurnID: tid, Seq: i, Event: "buffer_overflow", Data: json.RawMessage(`{"reason":"buffer_limit"}`), TS: ev.TS})
				args = append(args, string(overflowEv))
			} else {
				bytes += len(raw)
				args = append(args, string(raw))
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
	keys := []string{store.RedisKeyAgentTurnActive(sessionID), store.RedisKeyAgentTurnMeta(sessionID), turnEventsRedisKey(sessionID, tid),
		store.RedisKeyAgentTurnActiveV1(sessionID), store.RedisKeyAgentTurnLeaseGen(sessionID), store.RedisKeyAgentTurnMetaV3(sessionID)}
	res, rerr := turnRekeyIfOwnedScript.Run(ctx, rt.Redis.Client(), keys, args...).Int64()
	if rerr == nil && res != 0 {
		setLocalTurnLeaseGen(sessionID, tid, res)
		t.redisOverflow = overflow
		t.redisBytes = bytes
	}
	t.redisMu.Unlock()
	defer cancel()
	if rerr != nil {
		logger.Warn("rekey 回合快照到 Redis 失败 session=" + sessionID + " turn=" + tid + ": " + rerr.Error())
		return false
	}
	if res == 0 {
		t.triggerLeaseLost()
		return false
	}
	if !done && strings.TrimSpace(tid) != "" {
		if serr := addRunningTurnIndex(ctx, rt.Redis, sessionID, tid); serr != nil {
			logger.Warn("rekey 登记运行中会话集合失败 session=" + sessionID + ": " + serr.Error())
		}
	} else if serr := removeRunningTurnIndex(ctx, rt.Redis, sessionID, tid); serr != nil {
		logger.Warn("rekey 清理运行中会话集合失败 session=" + sessionID + ": " + serr.Error())
	}
	return true
}

// finishMirrorAndClose releases the previous active key before a caller can
// observe Done or EOF and submit a new turn. Called while holding publishMu.
func (t *LiveTurn) finishMirrorAndClose() bool {
	t.stopLeaseRenewer()
	accepted := !t.LeaseLost() && t.mirrorFinishToRedis()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.finishingMirror = false
	for id, ch := range t.subs {
		close(ch)
		delete(t.subs, id)
	}
	return accepted
}

func (t *LiveTurn) mirrorFinishToRedis() bool {
	t.mu.Lock()
	sid := t.sessionID
	tid := t.turnID
	seq := t.nextRedisSeq
	t.nextRedisSeq++
	meta := t.buildRedisMetaLocked(t.nextRedisSeq)
	t.mu.Unlock()
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || strings.TrimSpace(sid) == "" || strings.TrimSpace(tid) == "" {
		return true
	}
	t.mirrorMu.Lock()
	defer t.mirrorMu.Unlock()
	t.redisMu.Lock()
	pub := redisTurnPubEvent{TurnID: tid, Seq: seq, Event: "__turn_done__", TS: time.Now().UnixMilli(), DoneMarker: true}
	evRaw, err := json.Marshal(pub)
	if err != nil {
		t.redisMu.Unlock()
		logger.Warn("序列化回合结束事件失败 session=" + sid + " turn=" + tid + ": " + err.Error())
		return false
	}
	metaRaw, legacy, err := marshalTurnMeta(meta)
	if err != nil {
		t.redisMu.Unlock()
		logger.Warn("序列化回合结束元数据失败 session=" + sid + " turn=" + tid + ": " + err.Error())
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
	accepted, rerr := turnFinishIfOwnedScript.Run(ctx, rt.Redis.Client(), []string{
		store.RedisKeyAgentTurnActive(sid), store.RedisKeyAgentTurnMeta(sid), turnEventsRedisKey(sid, tid), store.RedisKeyAgentTurnLeaseGen(sid), store.RedisKeyAgentTurnMetaV3(sid),
	}, tid, metaRaw, turnRetain.Milliseconds(), string(evRaw), strconv.FormatInt(getLocalTurnLeaseGen(sid, tid), 10), legacy).Int64()
	t.redisMu.Unlock()
	defer cancel()
	if rerr != nil {
		logger.Warn("结束回合镜像到 Redis 失败 session=" + sid + " turn=" + tid + ": " + rerr.Error())
		return false
	}
	if accepted == 0 {
		t.leaseLost.Store(true)
		return false
	}
	clearLocalTurnLeaseGen(sid, tid)
	revokeLLMRouteForTurn(ctx, sid, tid)
	if serr := removeRunningTurnIndex(ctx, rt.Redis, sid, tid); serr != nil {
		logger.Warn("结束回合移出运行中会话集合失败 session=" + sid + ": " + serr.Error())
	}
	_ = rt.Redis.Publish(ctx, store.RedisChannelAgentTurn(sid), string(evRaw))
	return true
}

func (b *agentTurnBroker) subscribeRemote(sessionID, expectedTurnID string) (backlog []TurnEvent, ch <-chan TurnEvent, unsub func()) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return []TurnEvent{}, nil, func() {}
	}
	subCtx, cancelSub := context.WithCancel(context.Background())
	ps := rt.Redis.Subscribe(subCtx, store.RedisChannelAgentTurn(sessionID))
	// 先等待 SUBSCRIBE ACK 再拉历史列表，确保订阅与回放之间不漏帧
	ackCtx, ackCancel := context.WithTimeout(subCtx, turnRedisOpTimeout)
	_, _ = ps.Receive(ackCtx)
	ackCancel()

	readCtx, readCancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
	meta, metaErr := readRetainedTurnMeta(readCtx, rt.Redis, sessionID)
	done := metaErr != nil || meta == nil
	targetTurnID := strings.TrimSpace(expectedTurnID)
	if !done {
		done = meta.Done
		if strings.TrimSpace(meta.TurnID) != "" {
			if targetTurnID != "" && meta.TurnID != targetTurnID {
				// 已开启更新轮次，当前按 meta.TurnID 对齐最新远端回合
				targetTurnID = meta.TurnID
			} else if targetTurnID == "" {
				targetTurnID = meta.TurnID
			}
		}
	}
	rawEvents, _ := rt.Redis.Client().LRange(readCtx, turnEventsRedisKey(sessionID, targetTurnID), 0, -1).Result()
	readCancel()

	backlog = make([]TurnEvent, 0, len(rawEvents))
	maxSeq := -1
	for i, item := range rawEvents {
		pub, err := decodeRedisTurnEvent([]byte(item))
		if err != nil {
			continue
		}
		if targetTurnID != "" && pub.TurnID != "" && pub.TurnID != targetTurnID {
			continue
		}
		if pub.DoneMarker {
			continue
		}
		if pub.Seq > maxSeq {
			maxSeq = pub.Seq
		}
		backlog = append(backlog, TurnEvent{
			Seq:   i,
			Event: pub.Event,
			Data:  pub.Data,
			TS:    pub.TS,
		})
	}
	if done {
		cancelSub()
		_ = ps.Close()
		return backlog, nil, func() {}
	}

	out := make(chan TurnEvent, turnSubBuffer)
	var unsubOnce sync.Once
	cleanup := func() {
		unsubOnce.Do(func() {
			cancelSub()
			_ = ps.Close()
		})
	}

	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer close(out)
		defer cleanup()
		msgCh := ps.Channel()
		pollTicker := time.NewTicker(turnRemoteMetaPollWait)
		defer pollTicker.Stop()
		for {
			select {
			case <-b.closeCh:
				return
			case <-subCtx.Done():
				return
			case <-pollTicker.C:
				if cur := b.loadRemoteTurnMeta(sessionID); cur == nil || cur.Done || (targetTurnID != "" && cur.TurnID != "" && cur.TurnID != targetTurnID) {
					return
				} else if Agent != nil && Agent.TurnTakeover != nil {
					Agent.TurnTakeover.recoverExpiredOwner(subCtx, b, cur)
				}
			case msg, ok := <-msgCh:
				if !ok {
					return
				}
				pub, err := decodeRedisTurnEvent([]byte(msg.Payload))
				if err != nil {
					continue
				}
				if targetTurnID != "" && pub.TurnID != targetTurnID {
					continue
				}
				if pub.DoneMarker {
					return
				}
				if pub.Seq <= maxSeq {
					continue
				}
				maxSeq = pub.Seq
				ev := TurnEvent{Seq: -1, Event: pub.Event, Data: pub.Data, TS: pub.TS}
				select {
				case out <- ev:
				case <-subCtx.Done():
					return
				case <-b.closeCh:
					return
				default:
					// 跟不上的慢客户端断开退订（同本地 Subscribe 策略）
					return
				}
			}
		}
	}()
	return backlog, out, cleanup
}

var scheduleNotifyTokenConsumeScript = redis.NewScript(`
local v = redis.call("GET", KEYS[1])
if not v then
	return {"", -1}
end
local sep = string.find(v, ":")
if not sep then
	return {"", -1}
end
local used = tonumber(string.sub(v, 1, sep - 1))
local runID = string.sub(v, sep + 1)
local limit = tonumber(ARGV[1])
if used == nil or used >= limit then
	return {runID, 0}
end
local pttl = redis.call("PTTL", KEYS[1])
local nextVal = tostring(used + 1) .. ":" .. runID
if pttl and pttl > 0 then
	redis.call("SET", KEYS[1], nextVal, "PX", pttl)
else
	redis.call("SET", KEYS[1], nextVal)
end
return {runID, 1}
`)

// IssueNotifyToken 为本次定时运行签发一次性企微工具发送令牌（限额 5 次；HA 启用 Redis 时写入分布式票据）
func (s *AgentScheduler) IssueNotifyToken(runID string) string {
	var buf [16]byte
	var token string
	if _, err := rand.Read(buf[:]); err != nil {
		token = fmt.Sprintf("snt-%s-%d", runID, time.Now().UnixNano())
	} else {
		token = "snt-" + hex.EncodeToString(buf[:])
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := rt.Redis.IssueTicket(ctx, store.RedisKeyAgentNotifyToken(token), "0:"+runID, 2*time.Hour)
		cancel()
		if err == nil {
			return token
		}
		logger.Warn("Redis 签发定时巡检企微令牌失败，回退本地存储: " + err.Error())
	}
	s.notifyMu.Lock()
	s.notifyTokens[token] = &scheduleNotifyTokenEntry{runID: runID, limit: maxScheduleNotifyPerRun}
	s.notifyMu.Unlock()
	return token
}

// RevokeNotifyToken 吊销定时运行企微发送令牌
func (s *AgentScheduler) RevokeNotifyToken(token string) {
	if token = strings.TrimSpace(token); token == "" {
		return
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = rt.Redis.ConsumeTicket(ctx, store.RedisKeyAgentNotifyToken(token))
		cancel()
	}
	s.notifyMu.Lock()
	delete(s.notifyTokens, token)
	s.notifyMu.Unlock()
}

// ConsumeNotifyToken 核销并扣减定时运行企微发送配额（单次运行上限 5 次）
func (s *AgentScheduler) ConsumeNotifyToken(token string) (runID string, ok bool, reason string) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", false, "缺少定时任务企微发送令牌"
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		res, err := scheduleNotifyTokenConsumeScript.Run(ctx, rt.Redis.Client(), []string{store.RedisKeyAgentNotifyToken(token)}, strconv.Itoa(maxScheduleNotifyPerRun)).Result()
		cancel()
		if err == nil {
			if arr, isArr := res.([]interface{}); isArr && len(arr) == 2 {
				rid, _ := arr[0].(string)
				code := toInt64(arr[1])
				switch code {
				case 1:
					return rid, true, ""
				case 0:
					return rid, false, fmt.Sprintf("单次定时巡检企微发送次数已达上限（%d 次）", maxScheduleNotifyPerRun)
				case -1:
				}
			}
		} else {
			logger.Warn("Redis 核销定时巡检企微令牌失败，尝试本地回退: " + err.Error())
		}
	}
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	entry, exists := s.notifyTokens[token]
	if !exists {
		return "", false, "定时任务企微发送令牌无效或已过期"
	}
	if entry.used >= entry.limit {
		return entry.runID, false, fmt.Sprintf("单次定时巡检企微发送次数已达上限（%d 次）", entry.limit)
	}
	entry.used++
	return entry.runID, true, ""
}

func (s *AgentScheduler) cancelLocalRun(runID string) error {
	s.mu.Lock()
	act := s.activeByRun[runID]
	s.mu.Unlock()
	if act == nil {
		return errString("未找到对应的本地运行中任务实例: " + runID)
	}
	act.cancel()
	select {
	case <-act.finishedCh:
	case <-time.After(2 * time.Second):
		if act.finalized.CompareAndSwap(false, true) {
			if err := s.store.cancelRunning(runID, s.nowFn().UTC()); err != nil {
				act.finalized.Store(false)
				return err
			}
		}
	}
	return nil
}

// CancelRun 取消正在运行的定时任务实例（支持跨 HA 副本 via Redis Pub/Sub）
func (s *AgentScheduler) CancelRun(runID string) (*AgentScheduleRun, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	run := s.store.GetRun(runID)
	if run == nil {
		return nil, errString("运行记录不存在: " + runID)
	}
	s.mu.Lock()
	act := s.activeByRun[runID]
	s.mu.Unlock()
	if act != nil {
		if err := s.cancelLocalRun(runID); err != nil {
			return nil, err
		}
		if updated := s.store.GetRun(runID); updated != nil {
			return updated, nil
		}
		return run, nil
	}
	if latest := s.store.GetRun(runID); latest != nil && latest.Status != ScheduleRunStatusRunning {
		return nil, errString("该运行已结束，当前状态: " + latest.Status)
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil && run.OwnerPod != "" && run.OwnerPod != currentPodName() && Turns != nil {
		if err := Turns.RelayScheduleCancel(context.Background(), run.OwnerPod, runID); err == nil {
			if updated := s.store.GetRun(runID); updated != nil {
				return updated, nil
			}
			return run, nil
		}
		if err := s.store.cancelRunning(runID, s.nowFn().UTC()); err != nil {
			return nil, err
		}
		if latest := s.store.GetRun(runID); latest != nil {
			return latest, nil
		}
	}
	return nil, errString("未找到对应的运行中任务实例: " + runID)
}
