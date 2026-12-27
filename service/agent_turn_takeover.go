package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

const (
	turnLeaseGenTTL = 24 * time.Hour

	// TakeoverStatusTakenOver 表示新属主成功接管活跃回合（已重放缺失事件并恢复 stop/steer/confirm/attach）。
	TakeoverStatusTakenOver = "taken_over"
	// TakeoverStatusReplayedTerminal 表示重放时回合已在 Sidecar 结束，新属主已完整同步终态。
	TakeoverStatusReplayedTerminal = "replayed_terminal"
	// TakeoverStatusInterrupted 表示重放缺口、Sidecar 不可达或确认状态不可核验，已安全转入 interrupted（绝不伪造完成）。
	TakeoverStatusInterrupted = "interrupted"
)

var (
	// turnTakeoverClaimScript 严格在单一 {<sid>} 槽位内原子 CAS 推进 lease_generation 并切换 owner_pod。
	// KEYS[1]=active:v2, KEYS[2]=meta:v4, KEYS[3]=stopping, KEYS[4]=lease_gen:v1, KEYS[5]=meta:v3
	// ARGV[1..8]=turnID, expectedGen, newMetaJSON, activeTTLMs, retainTTLMs, oldMetaJSON, ownerTTLMs, legacyMetaJSON
	turnTakeoverClaimScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) ~= ARGV[1] then
	return {0, 0, "turn_not_active"}
end
if redis.call("GET", KEYS[3]) == ARGV[1] then
	return {0, 0, "turn_stopping"}
end
local curGen = tonumber(redis.call("GET", KEYS[4]) or "0") or 0
if redis.call("GET", KEYS[2]) ~= ARGV[6] or
   (tonumber(ARGV[7]) > 0 and redis.call("PTTL", KEYS[1]) > tonumber(ARGV[7])) then
	return {0, curGen, "owner_changed"}
end
local expGen = tonumber(ARGV[2]) or 0
if curGen ~= expGen then
	return {0, curGen, "stale_generation"}
end
local newGen = redis.call("INCR", KEYS[4])
redis.call("PEXPIRE", KEYS[4], 86400000)
redis.call("PEXPIRE", KEYS[1], tonumber(ARGV[4]))
redis.call("SET", KEYS[2], ARGV[3], "PX", tonumber(ARGV[5]))
redis.call("SET", KEYS[5], ARGV[8], "PX", tonumber(ARGV[5]))
return {1, newGen, "ok"}
`)

	// turnInterruptFencedScript 在 {<sid>} 槽位内按代次围栏将无法核验/重放缺口的回合安全置为 interrupted 并释放活跃锁。
	// KEYS[1]=active:v2, KEYS[2]=meta:v4, KEYS[3]=events:<turnID>, KEYS[4]=lease_gen:v1, KEYS[5]=meta:v3
	// ARGV[1]=turnID, ARGV[2]=expectedGen, ARGV[3]=metaJSON, ARGV[4]=retainTTLMs, ARGV[5]=interruptEventJSON, ARGV[6]=doneMarkerJSON
	turnInterruptFencedScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) ~= ARGV[1] then
	return 0
end
local curGen = tonumber(redis.call("GET", KEYS[4]) or "0") or 0
local expGen = tonumber(ARGV[2]) or 0
if expGen > 0 and curGen > expGen then
	return 0
end
redis.call("SET", KEYS[2], ARGV[3], "PX", tonumber(ARGV[4]))
redis.call("SET", KEYS[5], ARGV[3], "PX", tonumber(ARGV[4]))
if ARGV[5] ~= "" then
	redis.call("RPUSH", KEYS[3], ARGV[5])
end
if ARGV[6] ~= "" then
	redis.call("RPUSH", KEYS[3], ARGV[6])
end
redis.call("PEXPIRE", KEYS[3], tonumber(ARGV[4]))
redis.call("DEL", KEYS[1])
return 1
`)
)

// localTurnGenTracker 记录本副本本地持有回合的 lease_generation，避免修改受 1,000 行限制的 LiveTurn 结构。
var localTurnGenTracker = struct {
	mu   sync.RWMutex
	gens map[string]int64
}{
	gens: make(map[string]int64),
}

func turnGenMapKey(sessionID, turnID string) string {
	return strings.TrimSpace(sessionID) + "\x00" + strings.TrimSpace(turnID)
}

func setLocalTurnLeaseGen(sessionID, turnID string, gen int64) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnID) == "" || gen <= 0 {
		return
	}
	localTurnGenTracker.mu.Lock()
	localTurnGenTracker.gens[turnGenMapKey(sessionID, turnID)] = gen
	localTurnGenTracker.mu.Unlock()
}

func getLocalTurnLeaseGen(sessionID, turnID string) int64 {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnID) == "" {
		return 0
	}
	localTurnGenTracker.mu.RLock()
	gen := localTurnGenTracker.gens[turnGenMapKey(sessionID, turnID)]
	localTurnGenTracker.mu.RUnlock()
	return gen
}

func clearLocalTurnLeaseGen(sessionID, turnID string) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnID) == "" {
		return
	}
	localTurnGenTracker.mu.Lock()
	delete(localTurnGenTracker.gens, turnGenMapKey(sessionID, turnID))
	localTurnGenTracker.mu.Unlock()
}

// CurrentTurnLeaseGeneration 返回会话活跃回合的权威租约代次（优先 Valkey，回落本地与 PG）。
func CurrentTurnLeaseGeneration(ctx context.Context, sessionID, turnID string) int64 {
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if sid == "" {
		return 0
	}
	var maxGen int64
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		opCtx, cancel := context.WithTimeout(defaultCtx(ctx), turnRedisOpTimeout)
		if g, err := rt.Redis.Client().Get(opCtx, store.RedisKeyAgentTurnLeaseGen(sid)).Int64(); err == nil && g > maxGen {
			maxGen = g
		}
		cancel()
	}
	if local := getLocalTurnLeaseGen(sid, tid); local > maxGen {
		maxGen = local
	}
	if tid != "" && Agent != nil && Agent.ReliabilityRepo != nil {
		if pgGen, err := Agent.ReliabilityRepo.MaxTurnLeaseGeneration(defaultCtx(ctx), sid, tid); err == nil && pgGen > maxGen {
			maxGen = pgGen
		}
	}
	return maxGen
}

// VerifyTurnLeaseGeneration 校验操作携带的 lease_generation 未被更高代次属主围栏淘汰。
func VerifyTurnLeaseGeneration(ctx context.Context, sessionID, turnID string, leaseGen int64) error {
	if leaseGen < 0 {
		return store.ErrStaleLeaseGeneration
	}
	curGen := CurrentTurnLeaseGeneration(ctx, sessionID, turnID)
	if curGen > 0 && leaseGen > 0 && leaseGen < curGen {
		return fmt.Errorf("%w: got generation %d, current generation is %d", store.ErrStaleLeaseGeneration, leaseGen, curGen)
	}
	if curGen > 1 && leaseGen == 0 {
		return fmt.Errorf("%w: missing lease_generation (current=%d)", store.ErrStaleLeaseGeneration, curGen)
	}
	return nil
}

func defaultCtx(ctx context.Context) context.Context {
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

// SidecarReplayEvent 描述 Sidecar GET /session/:id/replay 返回的单条事件帧。
type SidecarReplayEvent struct {
	EventSeq  int             `json:"event_seq,omitempty"`
	Seq       int             `json:"seq,omitempty"`
	TurnID    string          `json:"turn_id,omitempty"`
	Event     string          `json:"event"`
	Data      json.RawMessage `json:"data"`
	TS        int64           `json:"ts,omitempty"`
	Timestamp int64           `json:"timestamp,omitempty"`
}

func (e SidecarReplayEvent) effectiveSeq() int {
	if e.EventSeq > 0 {
		return e.EventSeq
	}
	return e.Seq
}

// SidecarReplayResponse 对齐 agent-sidecar GET /session/:id/replay?turn_id=&after_seq= 响应契约。
type SidecarReplayResponse struct {
	SessionID         string               `json:"session_id,omitempty"`
	TurnID            string               `json:"turn_id,omitempty"`
	Events            []SidecarReplayEvent `json:"events"`
	Truncated         bool                 `json:"truncated"`
	OldestSeq         int                  `json:"oldest_seq"`
	LatestSeq         int                  `json:"latest_seq"`
	Active            *bool                `json:"active,omitempty"`
	PendingConfirmIDs []string             `json:"pending_confirm_ids,omitempty"`
}

// TurnTakeoverRequest 新属主接管回合请求。
type TurnTakeoverRequest struct {
	ownerTTLThreshold time.Duration
	SessionID         string `json:"session_id"`
	TurnID            string `json:"turn_id,omitempty"`
	NewOwnerPod       string `json:"new_owner_pod,omitempty"`
	ActorUserID       string `json:"actor_user_id,omitempty"`
}

// TurnTakeoverResult 属主接管或安全中断结果。
type TurnTakeoverResult struct {
	SessionID       string `json:"session_id"`
	TurnID          string `json:"turn_id"`
	Status          string `json:"status"` // taken_over | replayed_terminal | interrupted
	LeaseGeneration int64  `json:"lease_generation"`
	OwnerPod        string `json:"owner_pod"`
	ReplayedCount   int    `json:"replayed_count"`
	LatestSeq       int    `json:"latest_seq"`
	PendingConfirms int    `json:"pending_confirms"`
	Reason          string `json:"reason,omitempty"`
}

// TurnStepCommitRequest 内部步级提交请求体（POST /api/agent/internal/turns/step-commit）。
type TurnStepCommitRequest struct {
	SessionID       string                    `json:"session_id"`
	TurnID          string                    `json:"turn_id"`
	StepID          string                    `json:"step_id"`
	SdkSessionID    string                    `json:"sdk_session_id,omitempty"`
	OwnerUserID     string                    `json:"owner_user_id,omitempty"`
	LeaseGeneration int64                     `json:"lease_generation"`
	Status          string                    `json:"status,omitempty"`
	FinalEntryID    string                    `json:"final_entry_id,omitempty"`
	LastEntrySeq    int                       `json:"last_entry_seq,omitempty"`
	PayloadSHA256   string                    `json:"payload_sha256,omitempty"`
	Payload         json.RawMessage           `json:"payload,omitempty"`
	Entries         []store.AgentSessionEntry `json:"entries,omitempty"`
}

// TurnStepCommitResult 步级提交响应体。
type TurnStepCommitResult struct {
	Step     *store.AgentTurnStepRecord `json:"step"`
	Replayed bool                       `json:"replayed"`
}

// AgentTurnTakeoverService 负责 P3 步级提交、租约代次围栏、Sidecar 重放与属主接管。
type AgentTurnTakeoverService struct {
	agent       *AgentService
	repo        store.AgentReliabilityRepository
	redis       *store.RedisStore
	httpClient  *http.Client
	replayFetch func(ctx context.Context, sidecarURL, sessionID, turnID string, afterSeq int, leaseGen int64) (*SidecarReplayResponse, error)

	mu              sync.Mutex
	standaloneSteps map[string]*store.AgentTurnStepRecord
	standaloneMaxG  map[string]int64
}

// NewAgentTurnTakeoverService 创建回合接管与步级提交服务。
func NewAgentTurnTakeoverService(agent *AgentService, repo store.AgentReliabilityRepository, rs *store.RedisStore) *AgentTurnTakeoverService {
	svc := &AgentTurnTakeoverService{
		agent:           agent,
		repo:            repo,
		redis:           rs,
		httpClient:      &http.Client{Timeout: 8 * time.Second},
		standaloneSteps: make(map[string]*store.AgentTurnStepRecord),
		standaloneMaxG:  make(map[string]int64),
	}
	svc.replayFetch = svc.fetchSidecarReplayHTTP
	return svc
}

func (s *AgentTurnTakeoverService) activeRedis() *store.RedisStore {
	if s != nil && s.redis != nil {
		return s.redis
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		return rt.Redis
	}
	return nil
}

func (s *AgentTurnTakeoverService) activeBroker() *agentTurnBroker {
	if s != nil && s.agent != nil && s.agent.Broker != nil {
		return s.agent.Broker
	}
	return Turns
}

func (s *AgentTurnTakeoverService) activeLLMRouter() *AgentLLMRouter {
	if s != nil && s.agent != nil && s.agent.LLMRouter != nil {
		return s.agent.LLMRouter
	}
	if Agent != nil {
		return Agent.LLMRouter
	}
	return nil
}

func (s *AgentTurnTakeoverService) sidecarToken() string {
	if s != nil && s.agent != nil {
		return strings.TrimSpace(s.agent.SidecarToken())
	}
	if Agent != nil {
		return strings.TrimSpace(Agent.SidecarToken())
	}
	return ""
}

func (s *AgentTurnTakeoverService) configuredSidecarURL() string {
	if s != nil && s.agent != nil && s.agent.cfg != nil {
		return strings.TrimRight(strings.TrimSpace(s.agent.cfg.SidecarURL), "/")
	}
	if Agent != nil && Agent.cfg != nil {
		return strings.TrimRight(strings.TrimSpace(Agent.cfg.SidecarURL), "/")
	}
	return ""
}

func canonicalStepPayloadSHA256(req TurnStepCommitRequest, status string) (string, error) {
	if explicit := strings.ToLower(strings.TrimSpace(req.PayloadSHA256)); explicit != "" {
		if len(explicit) != 64 {
			return "", fmt.Errorf("%w: payload_sha256 must be 64 hex chars", store.ErrValidation)
		}
		for i := 0; i < len(explicit); i++ {
			c := explicit[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				return "", fmt.Errorf("%w: payload_sha256 must be hex", store.ErrValidation)
			}
		}
		return explicit, nil
	}
	trimmed := bytes.TrimSpace(req.Payload)
	if len(trimmed) > 0 {
		if !json.Valid(trimmed) {
			return "", fmt.Errorf("%w: payload must be valid JSON", store.ErrValidation)
		}
		var normalized any
		if err := json.Unmarshal(trimmed, &normalized); err == nil {
			if canon, merr := json.Marshal(normalized); merr == nil {
				sum := sha256.Sum256(canon)
				return hex.EncodeToString(sum[:]), nil
			}
		}
		sum := sha256.Sum256(trimmed)
		return hex.EncodeToString(sum[:]), nil
	}
	basis := map[string]any{
		"status":         status,
		"final_entry_id": strings.TrimSpace(req.FinalEntryID),
		"last_entry_seq": req.LastEntrySeq,
		"entries":        req.Entries,
	}
	raw, _ := json.Marshal(basis)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// CommitTurnStep 执行步级幂等提交与租约代次围栏校验：
//   - 过期代次返回 store.ErrStaleLeaseGeneration (409 stale_generation)；
//   - 同 (session_id, turn_id, step_id) 同载荷返回 200 (replayed=true)；
//   - 同主键不同载荷返回 store.ErrStepPayloadConflict (409 step_payload_conflict)。
func (s *AgentTurnTakeoverService) CommitTurnStep(ctx context.Context, req TurnStepCommitRequest) (*TurnStepCommitResult, error) {
	return s.commitTurnStep(ctx, req, false)
}

func (s *AgentTurnTakeoverService) commitTurnStep(ctx context.Context, req TurnStepCommitRequest, fencedInterrupt bool) (*TurnStepCommitResult, error) {
	if s == nil {
		return nil, errors.New("turn takeover service 未初始化")
	}
	sid := strings.TrimSpace(req.SessionID)
	tid := strings.TrimSpace(req.TurnID)
	stepID := strings.TrimSpace(req.StepID)
	if sid == "" || tid == "" || stepID == "" {
		return nil, fmt.Errorf("%w: session_id, turn_id and step_id are required", store.ErrValidation)
	}
	status := strings.ToLower(strings.TrimSpace(req.Status))
	if status == "" {
		status = store.AgentTurnStepStatusCommitted
	}
	switch status {
	case store.AgentTurnStepStatusCommitted, store.AgentTurnStepStatusInterrupted, store.AgentTurnStepStatusFinal:
	default:
		return nil, fmt.Errorf("%w: invalid step status %q", store.ErrValidation, req.Status)
	}
	if req.LeaseGeneration < 0 {
		return nil, store.ErrStaleLeaseGeneration
	}
	if !fencedInterrupt {
		if err := s.verifyStepLeaseGeneration(ctx, sid, tid, req.LeaseGeneration); err != nil {
			return nil, err
		}
	}
	effGen := req.LeaseGeneration
	if effGen == 0 {
		if cur := s.currentLeaseGen(ctx, sid, tid); cur > 0 {
			effGen = cur
		} else {
			effGen = 1
		}
	}

	digest, err := canonicalStepPayloadSHA256(req, status)
	if err != nil {
		return nil, err
	}
	rec := &store.AgentTurnStepRecord{
		SessionID:       sid,
		TurnID:          tid,
		StepID:          stepID,
		SdkSessionID:    strings.TrimSpace(req.SdkSessionID),
		OwnerUserID:     strings.TrimSpace(req.OwnerUserID),
		LeaseGeneration: effGen,
		Status:          status,
		FinalEntryID:    strings.TrimSpace(req.FinalEntryID),
		LastEntrySeq:    req.LastEntrySeq,
		PayloadSHA256:   digest,
	}

	var saved *store.AgentTurnStepRecord
	var replayed bool
	atomicRepo, atomicEntries := s.repo.(*store.PostgresAgentReliabilityRepo)
	if len(req.Entries) > 0 && atomicEntries {
		saved, replayed, err = atomicRepo.CommitTurnStepWithEntries(ctx, rec, req.Entries, func(checkCtx context.Context) error {
			return s.verifyStepLeaseGeneration(checkCtx, sid, tid, req.LeaseGeneration)
		})
	} else if s.repo != nil {
		saved, replayed, err = s.repo.CommitTurnStep(ctx, rec)
	} else {
		saved, replayed, err = s.commitStepStandalone(rec)
	}
	if err != nil {
		return nil, err
	}

	if !atomicEntries && len(req.Entries) > 0 && s.agent != nil && s.agent.SessionEntries != nil {
		entrySessID := strings.TrimSpace(req.SdkSessionID)
		if entrySessID == "" {
			entrySessID = sid
		}
		if aerr := s.agent.AppendSessionEntries(ctx, entrySessID, strings.TrimSpace(req.OwnerUserID), req.Entries); aerr != nil {
			return nil, aerr
		}
	}
	if status == store.AgentTurnStepStatusFinal || status == store.AgentTurnStepStatusInterrupted {
		if router := s.activeLLMRouter(); router != nil {
			router.RevokeTurnRoute(ctx, sid, tid)
		}
	}
	return &TurnStepCommitResult{Step: saved, Replayed: replayed}, nil
}

func (s *AgentTurnTakeoverService) currentLeaseGen(ctx context.Context, sid, tid string) int64 {
	var maxGen int64
	if rs := s.activeRedis(); rs != nil {
		opCtx, cancel := context.WithTimeout(defaultCtx(ctx), turnRedisOpTimeout)
		if g, err := rs.Client().Get(opCtx, store.RedisKeyAgentTurnLeaseGen(sid)).Int64(); err == nil && g > maxGen {
			maxGen = g
		}
		cancel()
	}
	if local := getLocalTurnLeaseGen(sid, tid); local > maxGen {
		maxGen = local
	}
	if s.repo != nil {
		if pgGen, err := s.repo.MaxTurnLeaseGeneration(defaultCtx(ctx), sid, tid); err == nil && pgGen > maxGen {
			maxGen = pgGen
		}
	} else {
		s.mu.Lock()
		if sg := s.standaloneMaxG[turnGenMapKey(sid, tid)]; sg > maxGen {
			maxGen = sg
		}
		s.mu.Unlock()
	}
	return maxGen
}

func (s *AgentTurnTakeoverService) verifyStepLeaseGeneration(ctx context.Context, sid, tid string, leaseGen int64) error {
	if rs := s.activeRedis(); rs != nil {
		return verifyActiveStepLease(ctx, rs, sid, tid, leaseGen)
	}
	curGen := s.currentLeaseGen(ctx, sid, tid)
	if curGen > 0 && leaseGen > 0 && leaseGen < curGen {
		return fmt.Errorf("%w: step generation %d < active generation %d", store.ErrStaleLeaseGeneration, leaseGen, curGen)
	}
	if curGen > 1 && leaseGen == 0 {
		return fmt.Errorf("%w: missing lease_generation while active generation is %d", store.ErrStaleLeaseGeneration, curGen)
	}
	return nil
}

func (s *AgentTurnTakeoverService) commitStepStandalone(rec *store.AgentTurnStepRecord) (*store.AgentTurnStepRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tk := turnGenMapKey(rec.SessionID, rec.TurnID)
	if maxG := s.standaloneMaxG[tk]; maxG > rec.LeaseGeneration {
		return nil, false, store.ErrStaleLeaseGeneration
	}
	pk := tk + "\x00" + rec.StepID
	if existing, ok := s.standaloneSteps[pk]; ok {
		if existing.PayloadSHA256 == rec.PayloadSHA256 &&
			existing.Status == rec.Status &&
			existing.FinalEntryID == rec.FinalEntryID &&
			existing.LastEntrySeq == rec.LastEntrySeq {
			cp := *existing
			return &cp, true, nil
		}
		return nil, false, store.ErrStepPayloadConflict
	}
	for _, existing := range s.standaloneSteps {
		if existing.SessionID == rec.SessionID && existing.TurnID == rec.TurnID &&
			(existing.Status == store.AgentTurnStepStatusFinal || existing.Status == store.AgentTurnStepStatusInterrupted) {
			return nil, false, fmt.Errorf("%w: turn already has terminal step %s", store.ErrConflict, existing.StepID)
		}
	}
	now := time.Now().UTC()
	cp := *rec
	cp.CreatedAt = now
	cp.UpdatedAt = now
	s.standaloneSteps[pk] = &cp
	if cp.LeaseGeneration > s.standaloneMaxG[tk] {
		s.standaloneMaxG[tk] = cp.LeaseGeneration
	}
	out := cp
	return &out, false, nil
}

func (s *AgentTurnTakeoverService) advanceReplayCursor(ctx context.Context, sid, tid string, seq int) {
	rs := s.activeRedis()
	if rs == nil || sid == "" || tid == "" || seq <= 0 {
		return
	}
	opCtx, cancel := context.WithTimeout(defaultCtx(ctx), turnRedisOpTimeout)
	defer cancel()
	key := store.RedisKeyAgentTurnReplayCursor(sid, tid)
	cur, err := rs.Client().Get(opCtx, key).Int()
	if err != nil || seq > cur {
		_ = rs.Client().Set(opCtx, key, strconv.Itoa(seq), turnRetain).Err()
	}
}

func (s *AgentTurnTakeoverService) readReplayCursor(ctx context.Context, rs *store.RedisStore, sid, tid string, meta *redisTurnMeta) int {
	cursor := 0
	if meta != nil && meta.ReplaySeq > cursor {
		cursor = meta.ReplaySeq
	}
	if rs != nil && sid != "" && tid != "" {
		opCtx, cancel := context.WithTimeout(defaultCtx(ctx), turnRedisOpTimeout)
		if v, err := rs.Client().Get(opCtx, store.RedisKeyAgentTurnReplayCursor(sid, tid)).Int(); err == nil && v > cursor {
			cursor = v
		}
		cancel()
	}
	return cursor
}

// TakeoverTurn 新属主原子获取更高 lease_generation，调用 Sidecar GET /session/:id/replay?turn_id=&after_seq=
// 追齐事件并重新绑定 stop/steer/confirm/attach；若存在重放缺口、Sidecar 不可达或审批状态无法核验，则安全转为 interrupted。
func (s *AgentTurnTakeoverService) TakeoverTurn(ctx context.Context, req TurnTakeoverRequest) (*TurnTakeoverResult, error) {
	if s == nil {
		return nil, errors.New("turn takeover service 未初始化")
	}
	sid := strings.TrimSpace(req.SessionID)
	if sid == "" {
		return nil, fmt.Errorf("%w: session_id is required", store.ErrValidation)
	}
	rs := s.activeRedis()
	if rs == nil {
		return nil, newConfirmErr(http.StatusServiceUnavailable, "ha_redis_unavailable", "Valkey 不可用，无法执行属主接管")
	}
	broker := s.activeBroker()
	if broker == nil {
		return nil, newConfirmErr(http.StatusServiceUnavailable, "turn_broker_unavailable", "回合代理未初始化")
	}
	newOwnerPod := firstNonEmptyTrimmed(req.NewOwnerPod, currentPodName())
	reqCtx := defaultCtx(ctx)

	// 1. 读取当前 {<sid>} 活跃回合元信息与代次
	meta, activeTurnID, ok, err := broker.loadActiveRemoteTurnMetaChecked(reqCtx, sid, strings.TrimSpace(req.TurnID))
	if err != nil {
		return nil, newConfirmErr(http.StatusConflict, "turn_stopping", err.Error())
	}
	if !ok || meta == nil || strings.TrimSpace(activeTurnID) == "" {
		return nil, newConfirmErr(http.StatusNotFound, "turn_not_active", "当前会话没有可接管的活跃回合")
	}
	if meta.legacyV3 {
		return nil, newConfirmErr(http.StatusConflict, "legacy_turn_owner", "旧版回合须由原版本处理")
	}
	if strings.TrimSpace(req.ActorUserID) != "" && meta.OwnerUserID != "" && strings.TrimSpace(req.ActorUserID) != meta.OwnerUserID {
		return nil, newConfirmErr(http.StatusForbidden, "takeover_actor_mismatch", "无权接管他人会话回合")
	}

	opCtx, cancel := context.WithTimeout(reqCtx, turnRedisOpTimeout)
	curGen, gerr := rs.Client().Get(opCtx, store.RedisKeyAgentTurnLeaseGen(sid)).Int64()
	cancel()
	if gerr != nil && !errors.Is(gerr, redis.Nil) {
		return nil, newConfirmErr(http.StatusServiceUnavailable, "lease_gen_read_failed", "读取回合租约代次失败")
	}
	if curGen < 0 {
		curGen = 0
	}
	nextGen := curGen + 1
	afterSeq := s.readReplayCursor(reqCtx, rs, sid, activeTurnID, meta)

	// 2. 在单一 {<sid>} 槽位内原子 CAS 推进 lease_generation 并切换 owner_pod
	updatedMeta := *meta
	updatedMeta.OwnerPod = newOwnerPod
	updatedMeta.LeaseGeneration = nextGen
	metaRaw, legacy, err := marshalTurnMeta(updatedMeta)
	if err != nil {
		return nil, err
	}

	claimCtx, claimCancel := context.WithTimeout(reqCtx, turnRedisOpTimeout)
	claimRes, claimErr := turnTakeoverClaimScript.Run(
		claimCtx,
		rs.Client(),
		[]string{
			store.RedisKeyAgentTurnActive(sid),
			store.RedisKeyAgentTurnMeta(sid),
			store.RedisKeyAgentTurnStopping(sid),
			store.RedisKeyAgentTurnLeaseGen(sid),
			store.RedisKeyAgentTurnMetaV3(sid),
		},
		activeTurnID,
		strconv.FormatInt(curGen, 10),
		metaRaw,
		strconv.FormatInt(turnActiveTTL.Milliseconds(), 10),
		strconv.FormatInt(turnRetain.Milliseconds(), 10),
		meta.wire, req.ownerTTLThreshold.Milliseconds(), legacy,
	).Result()
	claimCancel()
	if claimErr != nil {
		return nil, newConfirmErr(http.StatusServiceUnavailable, "takeover_claim_failed", "原子接管租约失败: "+claimErr.Error())
	}
	arr, _ := claimRes.([]any)
	if len(arr) < 3 {
		return nil, store.ErrConflict
	}
	if toInt64(arr[0]) != 1 {
		code, _ := arr[2].(string)
		if code == "stale_generation" {
			return nil, fmt.Errorf("%w: concurrent takeover advanced lease generation", store.ErrStaleLeaseGeneration)
		}
		return nil, newConfirmErr(http.StatusConflict, firstNonEmptyTrimmed(code, "takeover_rejected"), "回合状态已变化，无法接管")
	}
	newGen := toInt64(arr[1])
	// 成功接管后，重连请求的取消不能遗留已切换属主但无人跟进的回合。
	reqCtx, stopClaim := context.WithTimeout(context.WithoutCancel(reqCtx), 20*time.Second)
	defer stopClaim()
	updatedMeta.LeaseGeneration = newGen
	setLocalTurnLeaseGen(sid, activeTurnID, newGen)
	if router := s.activeLLMRouter(); router != nil {
		router.RefreshTurnRouteLeaseGeneration(reqCtx, sid, activeTurnID, newGen)
	}

	// 3. 校验 Sidecar URL 合法性；若无法核验则安全转入 interrupted
	validatedSidecarURL, verr := ValidateSidecarTargetURL(updatedMeta.OwnerSidecarURL, s.configuredSidecarURL())
	if verr != nil || strings.TrimSpace(updatedMeta.OwnerSidecarURL) == "" {
		return s.transitionTurnToInterrupted(reqCtx, rs, broker, &updatedMeta, newGen, "sidecar_url_unverifiable")
	}

	// 4. 向 Sidecar 请求 GET /session/:id/replay?turn_id=&after_seq= 追齐缺失事件
	fetchFn := s.replayFetch
	if fetchFn == nil {
		fetchFn = s.fetchSidecarReplayHTTP
	}
	replayResp, rerr := fetchFn(reqCtx, validatedSidecarURL, sid, activeTurnID, afterSeq, newGen)
	if rerr != nil || replayResp == nil {
		return s.transitionTurnToInterrupted(reqCtx, rs, broker, &updatedMeta, newGen, "sidecar_replay_unavailable")
	}
	if replayResp.SessionID != "" && replayResp.SessionID != sid || replayResp.TurnID != "" && replayResp.TurnID != activeTurnID {
		return s.transitionTurnToInterrupted(reqCtx, rs, broker, &updatedMeta, newGen, "sidecar_turn_mismatch")
	}
	if replayResp.Truncated ||
		replayResp.OldestSeq > afterSeq+1 ||
		(afterSeq > 0 && replayResp.LatestSeq < afterSeq) {
		return s.transitionTurnToInterrupted(reqCtx, rs, broker, &updatedMeta, newGen, "replay_gap_detected")
	}

	// 5. 核验挂起确认状态与回放一致性
	replayedEvents := append([]SidecarReplayEvent(nil), replayResp.Events...)
	sort.SliceStable(replayedEvents, func(i, j int) bool {
		return replayedEvents[i].effectiveSeq() < replayedEvents[j].effectiveSeq()
	})
	pending := restorePendingToolNames(updatedMeta)
	pendingMeta := restorePendingToolMeta(updatedMeta)
	hasTerminalEvent := updatedMeta.ReplayTerminal
	latestSeq := afterSeq
	for _, ev := range replayedEvents {
		seq := ev.effectiveSeq()
		if ev.TurnID != "" && ev.TurnID != activeTurnID {
			return s.transitionTurnToInterrupted(reqCtx, rs, broker, &updatedMeta, newGen, "sidecar_turn_mismatch")
		}
		if seq <= latestSeq {
			continue
		}
		if seq != latestSeq+1 {
			return s.transitionTurnToInterrupted(reqCtx, rs, broker, &updatedMeta, newGen, "replay_gap_detected")
		}
		if ev.Event == "done" && !s.hasCommittedFinal(reqCtx, sid, activeTurnID) {
			return s.transitionTurnToInterrupted(reqCtx, rs, broker, &updatedMeta, newGen, "terminal_step_unverified")
		}
		latestSeq = seq
		applyPendingDelta(pending, pendingMeta, ev.Event, ev.Data, firstNonEmptyTrimmed(updatedMeta.DefaultCluster, updatedMeta.SourceCluster))
		hasTerminalEvent = hasTerminalEvent || terminalReplayEvent(ev.Event)
	}
	if !hasTerminalEvent && replayResp.Active != nil && !*replayResp.Active {
		// Sidecar 已不再运行该回合但没有任何终态事件：严禁把半截文本当作完成，直接转入 interrupted
		return s.transitionTurnToInterrupted(reqCtx, rs, broker, &updatedMeta, newGen, "sidecar_turn_lost_without_terminal")
	}
	if !hasTerminalEvent && replayResp.PendingConfirmIDs != nil {
		if len(replayResp.PendingConfirmIDs) != len(pending) {
			return s.transitionTurnToInterrupted(reqCtx, rs, broker, &updatedMeta, newGen, "confirm_state_unverifiable")
		}
		sidecarPending := make(map[string]struct{}, len(replayResp.PendingConfirmIDs))
		for _, id := range replayResp.PendingConfirmIDs {
			sidecarPending[strings.TrimSpace(id)] = struct{}{}
		}
		for id := range pending {
			if _, exists := sidecarPending[id]; !exists {
				return s.transitionTurnToInterrupted(reqCtx, rs, broker, &updatedMeta, newGen, "confirm_state_unverifiable")
			}
		}
	}

	// 6. 在本副本重建并接管本地 LiveTurn（恢复 stop / steer / confirm / attach 与租约续租）
	adopted := s.adoptLocalTurn(reqCtx, rs, broker, &updatedMeta, validatedSidecarURL, restorePendingToolNames(updatedMeta), restorePendingToolMeta(updatedMeta), replayedEvents, afterSeq, latestSeq, newGen)
	if adopted == nil {
		return s.transitionTurnToInterrupted(reqCtx, rs, broker, &updatedMeta, newGen, "replay_publish_failed")
	}
	s.advanceReplayCursor(reqCtx, sid, activeTurnID, latestSeq)
	broker.ensureCtrlSubscriber()

	if hasTerminalEvent {
		adopted.finish()
		return &TurnTakeoverResult{
			SessionID:       sid,
			TurnID:          activeTurnID,
			Status:          TakeoverStatusReplayedTerminal,
			LeaseGeneration: newGen,
			OwnerPod:        newOwnerPod,
			ReplayedCount:   len(replayedEvents),
			LatestSeq:       latestSeq,
			PendingConfirms: 0,
		}, nil
	}

	s.startReplayFollower(adopted, &updatedMeta, validatedSidecarURL)
	return &TurnTakeoverResult{
		SessionID:       sid,
		TurnID:          activeTurnID,
		Status:          TakeoverStatusTakenOver,
		LeaseGeneration: newGen,
		OwnerPod:        newOwnerPod,
		ReplayedCount:   len(replayedEvents),
		LatestSeq:       latestSeq,
		PendingConfirms: len(pending),
	}, nil
}

func (s *AgentTurnTakeoverService) adoptLocalTurn(
	ctx context.Context,
	rs *store.RedisStore,
	broker *agentTurnBroker,
	meta *redisTurnMeta,
	validatedSidecarURL string,
	pending map[string]string,
	pendingMeta map[string]PendingConfirmMeta,
	replayedEvents []SidecarReplayEvent,
	afterSeq int,
	latestSeq int,
	leaseGen int64,
) *LiveTurn {
	sid := meta.SessionID
	tid := meta.TurnID

	// 读取已有 Valkey 回放缓冲作为本地 LiveTurn 初始 backlog
	rCtx, cancel := context.WithTimeout(ctx, turnRedisOpTimeout)
	rawBacklog, err := rs.Client().LRange(rCtx, turnEventsRedisKey(sid, tid), 0, -1).Result()
	cancel()
	if err != nil {
		return nil
	}

	backlog := make([]TurnEvent, 0, len(rawBacklog)+len(replayedEvents))
	totalBytes := 0
	for _, raw := range rawBacklog {
		pub, err := decodeRedisTurnEvent([]byte(raw))
		if err != nil || pub.DoneMarker {
			continue
		}
		if pub.TurnID != "" && pub.TurnID != tid {
			continue
		}
		backlog = append(backlog, TurnEvent{Seq: len(backlog), Event: pub.Event, Data: pub.Data, TS: pub.TS})
		totalBytes += len(pub.Data)
	}

	adopted := &LiveTurn{
		sessionID:            sid,
		turnID:               tid,
		title:                meta.Title,
		ownerUserID:          meta.OwnerUserID,
		actorUserID:          meta.ActorUserID,
		kind:                 meta.Kind,
		sourceCluster:        meta.SourceCluster,
		defaultCluster:       meta.DefaultCluster,
		allowedClusters:      append([]string(nil), meta.AllowedClusters...),
		isSuperAdmin:         meta.IsSuperAdmin,
		isInitialBindingTurn: meta.IsInitialBindingTurn,
		unattended:           meta.Unattended,
		startedAt:            time.Unix(0, meta.StartedAtNs),
		events:               backlog,
		bytes:                totalBytes,
		overflow:             meta.Overflow,
		subs:                 map[int]chan TurnEvent{},
		pending:              clonePendingToolNames(pending),
		pendingMeta:          clonePendingToolMeta(pendingMeta),
		broker:               broker,
		ownerPod:             meta.OwnerPod,
		ownerSidecarURL:      validatedSidecarURL,
		pinnedSidecarURL:     validatedSidecarURL,
		ownerSidecarPod:      meta.OwnerSidecarPod,
		nextRedisSeq:         meta.NextSeq,
		replaySeq:            afterSeq,
		redisOverflow:        meta.Overflow,
		redisBytes:           totalBytes,
		leaseStopCh:          make(chan struct{}),
	}
	if adopted.pending == nil {
		adopted.pending = map[string]string{}
	}
	if adopted.pendingMeta == nil {
		adopted.pendingMeta = map[string]PendingConfirmMeta{}
	}

	broker.mu.Lock()
	broker.turns[sid] = adopted
	broker.mu.Unlock()
	setLocalTurnLeaseGen(sid, tid, leaseGen)

	for _, ev := range replayedEvents {
		if ev.effectiveSeq() <= afterSeq {
			continue
		}
		data := ev.Data
		if len(bytes.TrimSpace(data)) == 0 {
			data = json.RawMessage(`{}`)
		}
		if !adopted.publishWithCursor(tid, ev.Event, data, ev.effectiveSeq()) {
			return nil
		}
		afterSeq = ev.effectiveSeq()
	}
	if latestSeq > meta.ReplaySeq {
		meta.ReplaySeq = latestSeq
	}
	return adopted
}

func (s *AgentTurnTakeoverService) transitionTurnToInterrupted(
	ctx context.Context,
	rs *store.RedisStore,
	broker *agentTurnBroker,
	meta *redisTurnMeta,
	leaseGen int64,
	reason string,
) (*TurnTakeoverResult, error) {
	sid := meta.SessionID
	tid := meta.TurnID
	now := time.Now()
	meta.Done = true
	meta.Stopped = true
	meta.Interrupted = true
	meta.EndedAtNs = now.UnixNano()
	meta.PendingTools = nil
	meta.PendingToolNames = nil
	meta.PendingToolMeta = nil
	meta.LeaseGeneration = leaseGen

	interruptData, _ := json.Marshal(map[string]any{
		"code":             "turn_interrupted",
		"message":          "回合接管未能恢复完整事件，请核对历史和已执行操作。",
		"turn_id":          tid,
		"status":           store.AgentTurnStepStatusInterrupted,
		"reason":           reason,
		"lease_generation": leaseGen,
	})
	interruptPub := redisTurnPubEvent{
		TurnID: tid,
		Seq:    meta.NextSeq,
		Event:  "error",
		Data:   interruptData,
		TS:     now.UnixMilli(),
	}
	donePub := redisTurnPubEvent{
		TurnID:     tid,
		Seq:        meta.NextSeq + 1,
		Event:      "__turn_done__",
		TS:         now.UnixMilli(),
		DoneMarker: true,
	}
	meta.NextSeq += 2

	metaRaw, _ := json.Marshal(meta)
	intRaw, _ := json.Marshal(interruptPub)
	doneRaw, _ := json.Marshal(donePub)

	opCtx, cancel := context.WithTimeout(ctx, turnRedisOpTimeout)
	accepted, rerr := turnInterruptFencedScript.Run(
		opCtx,
		rs.Client(),
		[]string{
			store.RedisKeyAgentTurnActive(sid),
			store.RedisKeyAgentTurnMeta(sid),
			turnEventsRedisKey(sid, tid),
			store.RedisKeyAgentTurnLeaseGen(sid),
			store.RedisKeyAgentTurnMetaV3(sid),
		},
		tid,
		strconv.FormatInt(leaseGen, 10),
		string(metaRaw),
		strconv.FormatInt(turnRetain.Milliseconds(), 10),
		string(intRaw),
		string(doneRaw),
	).Int64()
	if rerr == nil && accepted == 1 {
		_ = removeRunningTurnIndex(opCtx, rs, sid, tid)
		_ = rs.Publish(opCtx, store.RedisChannelAgentTurn(sid), string(intRaw))
		_ = rs.Publish(opCtx, store.RedisChannelAgentTurn(sid), string(doneRaw))
	}
	cancel()

	if rerr != nil {
		return nil, rerr
	}
	if accepted != 1 {
		return nil, store.ErrStaleLeaseGeneration
	}
	// 登记 interrupted 步骤终态，保证历史恢复明确知道回合被中断而非完成
	if _, err := s.commitTurnStep(ctx, TurnStepCommitRequest{
		SessionID:       sid,
		TurnID:          tid,
		StepID:          "turn_interrupted",
		OwnerUserID:     meta.OwnerUserID,
		LeaseGeneration: leaseGen,
		Status:          store.AgentTurnStepStatusInterrupted,
		LastEntrySeq:    meta.ReplaySeq,
		Payload:         interruptData,
	}, true); err != nil {
		logger.Warn("登记回合中断状态失败 session=" + sid + " turn=" + tid)
	}
	if router := s.activeLLMRouter(); router != nil {
		router.RevokeTurnRoute(ctx, sid, tid)
	}
	clearLocalTurnLeaseGen(sid, tid)

	// 若本副本恰有本地缓存回合，标记为已停止结束并关闭订阅
	if broker != nil {
		broker.mu.Lock()
		local := broker.turns[sid]
		broker.mu.Unlock()
		if local != nil && local.TurnID() == tid {
			local.stopLeaseRenewer()
			local.finishInterrupted(interruptData, now)
		}
	}

	logger.Warn(fmt.Sprintf("agent takeover: 回合无法核验或存在重放缺口，已转入 interrupted session=%s turn=%s gen=%d reason=%s", sid, tid, leaseGen, reason))
	return &TurnTakeoverResult{
		SessionID:       sid,
		TurnID:          tid,
		Status:          TakeoverStatusInterrupted,
		LeaseGeneration: leaseGen,
		OwnerPod:        meta.OwnerPod,
		LatestSeq:       meta.ReplaySeq,
		Reason:          reason,
	}, nil
}
