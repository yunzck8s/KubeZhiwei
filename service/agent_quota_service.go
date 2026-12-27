package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

const defaultQuotaReserveTTL = 30 * time.Minute

var (
	// ErrQuotaExceeded 供应商总配额池或用户共享配额已耗尽
	ErrQuotaExceeded = errors.New("quota exceeded")
	// ErrQuotaAccessDenied 当前用户无权使用该共享供应商
	ErrQuotaAccessDenied = errors.New("quota access denied")
)

var (
	luaQuotaReserveScript = redis.NewScript(`
if redis.call("EXISTS", KEYS[3]) == 1 then
	return {1, ""}
end

local poolUsed = tonumber(ARGV[1]) or 0
local poolLimit = tonumber(ARGV[2]) or 0
local poolDelta = tonumber(ARGV[3]) or 0
local userUsed = tonumber(ARGV[4]) or 0
local userLimit = tonumber(ARGV[5]) or 0
local userDelta = tonumber(ARGV[6]) or 0
local ttlMs = tonumber(ARGV[7]) or 1800000
local turnPayload = ARGV[8]

local poolRes = tonumber(redis.call("GET", KEYS[1]) or "0") or 0
local userRes = tonumber(redis.call("GET", KEYS[2]) or "0") or 0

if poolLimit > 0 and (poolUsed + poolRes + poolDelta) > (poolLimit + 1e-9) then
	return {0, "pool_quota_exceeded"}
end
if userLimit > 0 and (userUsed + userRes + userDelta) > (userLimit + 1e-9) then
	return {0, "user_quota_exceeded"}
end

if poolDelta > 0 then
	redis.call("INCRBYFLOAT", KEYS[1], poolDelta)
	redis.call("PEXPIRE", KEYS[1], ttlMs)
end
if userDelta > 0 then
	redis.call("INCRBYFLOAT", KEYS[2], userDelta)
	redis.call("PEXPIRE", KEYS[2], ttlMs)
end
redis.call("SET", KEYS[3], turnPayload, "PX", ttlMs)
return {1, ""}
`)

	luaQuotaReconcileOrReleaseScript = redis.NewScript(`
local mode = ARGV[1] -- "reconcile" | "release"
local stepPool = tonumber(ARGV[2]) or 0
local stepUser = tonumber(ARGV[3]) or 0
local ttlMs = tonumber(ARGV[4]) or 1800000

local rawTurn = redis.call("GET", KEYS[3])
if not rawTurn then
	return {0, 0}
end

local pStr, uStr = string.match(rawTurn, "^([^|]+)|([^|]+)$")
local curPool = tonumber(pStr) or 0
local curUser = tonumber(uStr) or 0

local deductPool = 0
local deductUser = 0
if mode == "release" then
	deductPool = curPool
	deductUser = curUser
	redis.call("DEL", KEYS[3])
else
	deductPool = math.min(curPool, stepPool)
	deductUser = math.min(curUser, stepUser)
	local remPool = curPool - deductPool
	local remUser = curUser - deductUser
	if remPool <= 1e-9 and remUser <= 1e-9 then
		redis.call("DEL", KEYS[3])
	else
		if remPool < 0 then remPool = 0 end
		if remUser < 0 then remUser = 0 end
		redis.call("SET", KEYS[3], tostring(remPool) .. "|" .. tostring(remUser), "PX", ttlMs)
	end
end

if deductPool > 0 then
	local curTotalPool = tonumber(redis.call("GET", KEYS[1]) or "0") or 0
	local nextPool = curTotalPool - deductPool
	if nextPool <= 1e-9 then
		redis.call("DEL", KEYS[1])
	else
		redis.call("SET", KEYS[1], tostring(nextPool), "PX", ttlMs)
	end
end
if deductUser > 0 then
	local curTotalUser = tonumber(redis.call("GET", KEYS[2]) or "0") or 0
	local nextUser = curTotalUser - deductUser
	if nextUser <= 1e-9 then
		redis.call("DEL", KEYS[2])
	else
		redis.call("SET", KEYS[2], tostring(nextUser), "PX", ttlMs)
	end
end
return {tostring(deductPool), tostring(deductUser)}
`)
)

// UserQuotaStatus 用户在特定供应商下的配额使用与剩余状态
type UserQuotaStatus struct {
	Allowed       bool    `json:"allowed"`
	PoolAllowed   bool    `json:"pool_allowed"`
	UserAllowed   bool    `json:"user_allowed"`
	Reason        string  `json:"reason,omitempty"`
	QuotaMode     string  `json:"quota_mode"`
	Currency      string  `json:"currency,omitempty"`
	Period        string  `json:"period"`
	OutputWeight  float64 `json:"output_weight,omitempty"`
	Limit         float64 `json:"limit"`
	Used          float64 `json:"used"`
	Reserved      float64 `json:"reserved"`
	Remaining     float64 `json:"remaining"`
	PercentUsed   float64 `json:"percent_used"`
	ResetAt       string  `json:"reset_at,omitempty"`
	Unlimited     bool    `json:"unlimited"`
	PoolExhausted bool    `json:"pool_exhausted,omitempty"`
	PoolQuotaMode string  `json:"pool_quota_mode,omitempty"`
	PoolLimit     float64 `json:"pool_limit"`
	PoolUsed      float64 `json:"pool_used"`
}

// ReserveQuotaRequest 回合启动前原子预检与占位请求
type ReserveQuotaRequest struct {
	ProviderID       string  `json:"provider_id"`
	UserID           string  `json:"user_id"`
	TurnID           string  `json:"turn_id"`
	EstimatedReserve float64 `json:"estimated_reserve,omitempty"`
}

// ReserveQuotaResult 原子占位结果
type ReserveQuotaResult struct {
	Allowed      bool             `json:"allowed"`
	Reason       string           `json:"reason,omitempty"`
	TurnID       string           `json:"turn_id"`
	PoolReserved float64          `json:"pool_reserved"`
	UserReserved float64          `json:"user_reserved"`
	UserStatus   *UserQuotaStatus `json:"user_status,omitempty"`
}

// StepUsageInput 步级 LLM 用量记录输入（支持幂等去重）
type StepUsageInput struct {
	StepID           string    `json:"step_id"`
	ProviderID       string    `json:"provider_id"`
	ProviderOwnerID  string    `json:"provider_owner_id,omitempty"`
	CallerUserID     string    `json:"caller_user_id"`
	SessionID        string    `json:"session_id"`
	TurnID           string    `json:"turn_id"`
	TaskID           string    `json:"task_id,omitempty"`
	ReservationID    string    `json:"-"`
	RoleKind         string    `json:"role_kind"` // main | subagent | investigate | schedule
	ModelID          string    `json:"model_id"`
	PricingModelID   string    `json:"-"`
	InputTokens      int64     `json:"input_tokens"`
	CacheReadTokens  int64     `json:"cache_read_tokens"`
	CacheWriteTokens int64     `json:"cache_write_tokens"`
	OutputTokens     int64     `json:"output_tokens"`
	StepCount        int                               `json:"step_count"`
	At               time.Time                         `json:"at,omitempty"`
	ReconcileTargets []store.AgentUsageReconcileTarget `json:"-"`
}

// StepUsageResult 步级记账与额度对账结果
type StepUsageResult struct {
	Ledger         store.AgentUsageLedgerRecord `json:"ledger"`
	Inserted       bool                         `json:"inserted"`
	QuotaExceeded  bool                         `json:"quota_exceeded"`
	ExceededReason string                       `json:"exceeded_reason,omitempty"`
	UserStatus     *UserQuotaStatus             `json:"user_status,omitempty"`
}

type quotaReservation struct {
	ProviderID string
	UserID     string
	PoolMode   string
	PoolRem    float64
	UserMode   string
	UserRem    float64
	CreatedAt  time.Time
}

type standaloneQuotaSnapshot struct {
	PendingCosts map[string]map[string]pendingTurnCost                `json:"pending_costs,omitempty"`
	Durations    map[string]map[string]int64                          `json:"turn_durations,omitempty"`
	Pools        map[string]store.AgentProviderQuotaPoolRecord        `json:"pools"`
	Shares       map[string]map[string]store.AgentProviderShareRecord `json:"shares"`
	Ledger       []store.AgentUsageLedgerRecord                       `json:"ledger"`
}

// AgentQuotaService 混合三模配额与步级计费引擎（支持 HA PG+Valkey 原子 Lua 与单机内存/JSON 回退）
type AgentQuotaService struct {
	providers *AgentProviderStore
	repo      store.AgentQuotaRepository
	redis     *store.RedisStore
	filePath  string
	nowFn     func() time.Time

	mu           sync.Mutex
	pools        map[string]store.AgentProviderQuotaPoolRecord
	shares       map[string]map[string]store.AgentProviderShareRecord
	ledger       []store.AgentUsageLedgerRecord
	ledgerByID   map[string]struct{}
	pendingCosts map[string]map[string]pendingTurnCost
	durations    map[string]map[string]int64
	poolReserves map[string]float64
	userReserves map[string]float64
	turnReserves map[string]*quotaReservation
}

// NewAgentQuotaService 创建混合配额计量服务（repo/redis 为 nil 时自动回退单机模式）
func NewAgentQuotaService(providers *AgentProviderStore, repo store.AgentQuotaRepository, redisStore *store.RedisStore, standaloneFile string) *AgentQuotaService {
	s := &AgentQuotaService{
		providers:    providers,
		repo:         repo,
		redis:        redisStore,
		filePath:     strings.TrimSpace(standaloneFile),
		nowFn:        func() time.Time { return time.Now().UTC() },
		pools:        make(map[string]store.AgentProviderQuotaPoolRecord),
		shares:       make(map[string]map[string]store.AgentProviderShareRecord),
		ledger:       make([]store.AgentUsageLedgerRecord, 0),
		ledgerByID:   make(map[string]struct{}),
		poolReserves: make(map[string]float64),
		userReserves: make(map[string]float64),
		turnReserves: make(map[string]*quotaReservation),
	}
	if s.filePath != "" && s.activeRepo() == nil {
		s.loadStandaloneFile()
	}
	return s
}

func (s *AgentQuotaService) activeRepo() store.AgentQuotaRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil {
		return store.NewPostgresAgentQuotaRepo(rt.Postgres)
	}
	return nil
}

func (s *AgentQuotaService) activeRedis() *store.RedisStore {
	if s == nil {
		return nil
	}
	if s.redis != nil {
		return s.redis
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		return rt.Redis
	}
	return nil
}

func (s *AgentQuotaService) loadStandaloneFile() {
	raw, err := os.ReadFile(s.filePath)
	if err != nil || len(raw) == 0 {
		return
	}
	var snap standaloneQuotaSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		logger.Warn("加载 standalone quota 数据失败，已忽略: " + err.Error())
		return
	}
	if snap.Pools != nil {
		s.pools = snap.Pools
	}
	if snap.Shares != nil {
		s.shares = snap.Shares
	}
	s.pendingCosts = snap.PendingCosts
	s.durations = snap.Durations
	if snap.Ledger != nil {
		s.ledger = snap.Ledger
		for _, r := range snap.Ledger {
			if r.ID != "" {
				s.ledgerByID[r.ID] = struct{}{}
			}
		}
	}
}

func (s *AgentQuotaService) saveStandaloneLocked() error {
	if s.filePath == "" {
		return nil
	}
	if dir := filepath.Dir(s.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	snap := standaloneQuotaSnapshot{
		PendingCosts: s.pendingCosts,
		Durations:    s.durations,
		Pools:        s.pools,
		Shares:       s.shares,
		Ledger:       s.ledger,
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.filePath)
}

func (s *AgentQuotaService) sumUsage(ctx context.Context, providerID, callerUserID string, since *time.Time) (*store.AgentUsageAggregate, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.SumUsage(ctx, providerID, callerUserID, since)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sumUsageStandaloneLocked(providerID, callerUserID, since), nil
}

func (s *AgentQuotaService) sumUsageStandaloneLocked(providerID, callerUserID string, since *time.Time) *store.AgentUsageAggregate {
	agg := &store.AgentUsageAggregate{CallerUserID: callerUserID}
	turns := make(map[string]struct{})
	for _, r := range s.ledger {
		if r.ProviderID != providerID {
			continue
		}
		if callerUserID != "" && r.CallerUserID != callerUserID {
			continue
		}
		if since != nil && !since.IsZero() && r.CreatedAt.Before(*since) {
			continue
		}
		agg.InputTokens += r.InputTokens
		agg.CacheReadTokens += r.CacheReadTokens
		agg.CacheWriteTokens += r.CacheWriteTokens
		agg.OutputTokens += r.OutputTokens
		agg.WeightedTokens += r.WeightedTokens
		agg.CostAmount += r.CostAmount
		if strings.EqualFold(r.CostCurrency, store.AgentQuotaCurrencyUSD) {
			agg.CostUSD += r.CostAmount
		} else {
			agg.CostCNY += r.CostAmount
		}
		agg.StepCount += int64(r.StepCount)
		tKey := r.TurnID
		if tKey == "" {
			tKey = r.ID
		}
		turns[tKey] = struct{}{}
	}
	agg.TurnCount = int64(len(turns))
	return agg
}

func metricValueFromAgg(agg *store.AgentUsageAggregate, mode, targetCurrency string) float64 {
	if agg == nil {
		return 0
	}
	switch mode {
	case store.AgentQuotaModeCost:
		if agg.CostCNY > 0 || agg.CostUSD > 0 {
			target := strings.ToUpper(strings.TrimSpace(targetCurrency))
			if target == "" {
				target = store.AgentQuotaCurrencyCNY
			}
			return ConvertCurrency(agg.CostCNY, store.AgentQuotaCurrencyCNY, target) +
				ConvertCurrency(agg.CostUSD, store.AgentQuotaCurrencyUSD, target)
		}
		if agg.CostCurrency != "" && targetCurrency != "" {
			return ConvertCurrency(agg.CostAmount, agg.CostCurrency, targetCurrency)
		}
		return agg.CostAmount
	case store.AgentQuotaModeWeightedTokens:
		return agg.WeightedTokens
	case store.AgentQuotaModeTurns:
		return float64(agg.TurnCount)
	default:
		return 0
	}
}

func (s *AgentQuotaService) getTurnReservationAmounts(ctx context.Context, providerID, turnID string) (poolRes, userRes float64) {
	pid := strings.TrimSpace(providerID)
	tid := strings.TrimSpace(turnID)
	if pid == "" || tid == "" {
		return 0, 0
	}
	if rs := s.activeRedis(); rs != nil {
		rCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		raw, err := rs.Client().Get(rCtx, store.RedisKeyAgentQuotaTurnReserve(pid, tid)).Result()
		if err == nil && raw != "" {
			parts := strings.SplitN(raw, "|", 2)
			if len(parts) == 2 {
				poolRes, _ = strconv.ParseFloat(parts[0], 64)
				userRes, _ = strconv.ParseFloat(parts[1], 64)
			}
		}
		return poolRes, userRes
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if res := s.turnReserves[tid]; res != nil && res.ProviderID == pid {
		return res.PoolRem, res.UserRem
	}
	return 0, 0
}

func (s *AgentQuotaService) currentReserveAmounts(ctx context.Context, providerID, userID string) (poolRes, userRes float64) {
	if rs := s.activeRedis(); rs != nil {
		rCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		vals, err := rs.Client().MGet(rCtx,
			store.RedisKeyAgentQuotaPoolReserve(providerID),
			store.RedisKeyAgentQuotaReserve(providerID, userID),
		).Result()
		if err == nil && len(vals) == 2 {
			if raw, ok := vals[0].(string); ok {
				poolRes, _ = strconv.ParseFloat(raw, 64)
			}
			if raw, ok := vals[1].(string); ok {
				userRes, _ = strconv.ParseFloat(raw, 64)
			}
			return poolRes, userRes
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.poolReserves[providerID], s.userReserves[providerID+":"+userID]
}

// PreCheckAndReserve 原子校验供应商总池与当前用户共享额度，并写入预占防并发超额
func (s *AgentQuotaService) PreCheckAndReserve(ctx context.Context, req ReserveQuotaRequest) (*ReserveQuotaResult, error) {
	pid := strings.TrimSpace(req.ProviderID)
	uid := strings.TrimSpace(req.UserID)
	if pid == "" || uid == "" {
		return nil, fmt.Errorf("%w: provider_id and user_id are required", store.ErrValidation)
	}
	turnID := strings.TrimSpace(req.TurnID)
	if turnID == "" {
		turnID = "turn-" + uuid.NewString()[:8]
	}
	var prov *AgentProvider
	if s.providers != nil {
		var err error
		prov, err = s.providers.Get(pid)
		if err != nil {
			return nil, err
		}
		if !prov.Enabled {
			return &ReserveQuotaResult{Allowed: false, Reason: "provider_disabled", TurnID: turnID}, ErrQuotaAccessDenied
		}
	}

	actor := NewProviderAccessActor(uid)
	dec := ProviderAccessDecision{Allowed: true}
	if prov != nil {
		var aerr error
		dec, aerr = EvaluateProviderAccess(ctx, s, prov, actor, "")
		if aerr != nil {
			return nil, aerr
		}
		if !dec.Allowed {
			return &ReserveQuotaResult{Allowed: false, Reason: dec.Reason, TurnID: turnID}, ErrQuotaAccessDenied
		}
	}
	pool, err := s.GetQuotaPool(ctx, pid)
	if err != nil {
		return nil, err
	}
	share := dec.Share
	if share == nil && !dec.ExemptShare {
		_, shareMode := normalizeProviderScopeAndMode(prov)
		share, err = s.GetEffectiveShareForMode(ctx, pid, shareMode, uid)
		if err != nil {
			return nil, err
		}
	}

	now := s.nowFn()
	curPoolRes, curUserRes := s.currentReserveAmounts(ctx, pid, uid)
	var poolUsed, poolLimit, poolDelta float64
	var poolMode string
	if !dec.ExemptPool && pool != nil && pool.Enabled && pool.QuotaMode != store.AgentQuotaModeUnlimited && pool.QuotaLimit > 0 {
		poolMode = pool.QuotaMode
		poolLimit = pool.QuotaLimit
		since := QuotaPeriodStart(pool.Period, now)
		agg, uerr := s.sumPoolUsage(ctx, pid, prov, since)
		if uerr != nil {
			return nil, uerr
		}
		poolUsed = metricValueFromAgg(agg, pool.QuotaMode, pool.Currency)
		poolRem := math.Max(0, poolLimit-poolUsed-curPoolRes)
		poolDelta = reserveDeltaForMode(pool.QuotaMode, req.EstimatedReserve, poolRem)
	}

	var userUsed, userLimit, userDelta float64
	var userMode string
	if !dec.ExemptShare && share != nil && share.Enabled && share.QuotaMode != store.AgentQuotaModeUnlimited && share.QuotaLimit > 0 {
		userMode = share.QuotaMode
		userLimit = share.QuotaLimit
		since := QuotaPeriodStart(share.Period, now)
		agg, uerr := s.sumUsage(ctx, pid, uid, since)
		if uerr != nil {
			return nil, uerr
		}
		userUsed = metricValueFromAgg(agg, share.QuotaMode, share.Currency)
		estUser := req.EstimatedReserve
		if poolMode != "" && poolMode != share.QuotaMode {
			estUser = 0
		}
		userRem := math.Max(0, userLimit-userUsed-curUserRes)
		userDelta = reserveDeltaForMode(share.QuotaMode, estUser, userRem)
	}

	if rs := s.activeRedis(); rs != nil {
		rCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		turnPayload := fmt.Sprintf("%g|%g", poolDelta, userDelta)
		res, lerr := luaQuotaReserveScript.Run(rCtx, rs.Client(), []string{
			store.RedisKeyAgentQuotaPoolReserve(pid),
			store.RedisKeyAgentQuotaReserve(pid, uid),
			store.RedisKeyAgentQuotaTurnReserve(pid, turnID),
		},
			poolUsed, poolLimit, poolDelta,
			userUsed, userLimit, userDelta,
			defaultQuotaReserveTTL.Milliseconds(), turnPayload,
		).Slice()
		if lerr != nil {
			return nil, lerr
		}
		okFlag, _ := res[0].(int64)
		reason, _ := res[1].(string)
		if okFlag == 0 {
			status, _ := s.GetUserQuotaStatus(ctx, pid, uid)
			return &ReserveQuotaResult{
				Allowed:    false,
				Reason:     reason,
				TurnID:     turnID,
				UserStatus: status,
			}, fmt.Errorf("%w: %s", ErrQuotaExceeded, reason)
		}
	} else {
		s.mu.Lock()
		if existing, dup := s.turnReserves[turnID]; dup && existing != nil {
			pRem, uRem := existing.PoolRem, existing.UserRem
			s.mu.Unlock()
			status, _ := s.GetUserQuotaStatus(ctx, pid, uid)
			return &ReserveQuotaResult{
				Allowed:      true,
				TurnID:       turnID,
				PoolReserved: pRem,
				UserReserved: uRem,
				UserStatus:   status,
			}, nil
		}
		// Recompute standalone usage under lock to prevent TOCTOU races
		if poolLimit > 0 && s.activeRepo() == nil {
			excludeOwner := ""
			if prov != nil && prov.OwnerScope == AgentProviderOwnerScopePersonal {
				excludeOwner = strings.TrimSpace(prov.OwnerUserID)
			}
			agg := s.sumUsageExcludingStandaloneLocked(pid, excludeOwner, "system:", QuotaPeriodStart(pool.Period, now))
			poolUsed = metricValueFromAgg(agg, pool.QuotaMode, pool.Currency)
		}
		if userLimit > 0 && s.activeRepo() == nil {
			agg := s.sumUsageStandaloneLocked(pid, uid, QuotaPeriodStart(share.Period, now))
			userUsed = metricValueFromAgg(agg, share.QuotaMode, share.Currency)
		}
		if poolLimit > 0 && (poolUsed+s.poolReserves[pid]+poolDelta) > poolLimit+1e-9 {
			s.mu.Unlock()
			status, _ := s.GetUserQuotaStatus(ctx, pid, uid)
			return &ReserveQuotaResult{Allowed: false, Reason: "pool_quota_exceeded", TurnID: turnID, UserStatus: status}, fmt.Errorf("%w: pool_quota_exceeded", ErrQuotaExceeded)
		}
		if userLimit > 0 && (userUsed+s.userReserves[pid+":"+uid]+userDelta) > userLimit+1e-9 {
			s.mu.Unlock()
			status, _ := s.GetUserQuotaStatus(ctx, pid, uid)
			return &ReserveQuotaResult{Allowed: false, Reason: "user_quota_exceeded", TurnID: turnID, UserStatus: status}, fmt.Errorf("%w: user_quota_exceeded", ErrQuotaExceeded)
		}
		s.poolReserves[pid] += poolDelta
		s.userReserves[pid+":"+uid] += userDelta
		s.turnReserves[turnID] = &quotaReservation{
			ProviderID: pid,
			UserID:     uid,
			PoolMode:   poolMode,
			PoolRem:    poolDelta,
			UserMode:   userMode,
			UserRem:    userDelta,
			CreatedAt:  now,
		}
		s.mu.Unlock()
	}

	status, _ := s.GetUserQuotaStatus(ctx, pid, uid)
	return &ReserveQuotaResult{
		Allowed:      true,
		TurnID:       turnID,
		PoolReserved: poolDelta,
		UserReserved: userDelta,
		UserStatus:   status,
	}, nil
}

func reserveDeltaForMode(mode string, requested, remaining float64) float64 {
	if mode == store.AgentQuotaModeTurns {
		return 1.0
	}
	if requested > 0 {
		return requested
	}
	var base float64
	switch mode {
	case store.AgentQuotaModeWeightedTokens:
		base = 1000.0
	case store.AgentQuotaModeCost:
		base = 0.01
	default:
		return 0
	}
	if remaining > 1e-9 && remaining < base {
		return remaining
	}
	return base
}

// RecordStepUsage 步级幂等记账并核销预占额度
func (s *AgentQuotaService) RecordStepUsage(ctx context.Context, in StepUsageInput) (*StepUsageResult, error) {
	pid := strings.TrimSpace(in.ProviderID)
	if pid == "" {
		return nil, fmt.Errorf("%w: provider_id is required", store.ErrValidation)
	}
	at := in.At
	if at.IsZero() {
		at = s.nowFn()
	} else {
		at = at.UTC()
	}

	var tpl, ownerID, shareMode string
	var customPricing map[string]AgentModelPrice
	if s.providers != nil {
		if prov, err := s.providers.Get(pid); err == nil && prov != nil {
			tpl = prov.Template
			ownerID = prov.OwnerUserID
			customPricing = prov.ModelPricing
			_, shareMode = normalizeProviderScopeAndMode(prov)
		}
	}
	if ownerID == "" {
		ownerID = strings.TrimSpace(in.ProviderOwnerID)
	}

	outputWeight := store.DefaultQuotaOutputWeight
	pool, _ := s.GetQuotaPool(ctx, pid)
	var share *store.AgentProviderShareRecord
	if shareMode != "" {
		share, _ = s.GetEffectiveShareForMode(ctx, pid, shareMode, strings.TrimSpace(in.CallerUserID))
	} else {
		share, _ = s.GetEffectiveShareForUser(ctx, pid, strings.TrimSpace(in.CallerUserID))
	}
	if share != nil && share.QuotaMode == store.AgentQuotaModeWeightedTokens && share.OutputWeight > 0 {
		outputWeight = share.OutputWeight
	} else if pool != nil && pool.OutputWeight > 0 {
		outputWeight = pool.OutputWeight
	}

	wt := CalculateWeightedTokens(in.InputTokens, in.CacheWriteTokens, in.CacheReadTokens, in.OutputTokens, outputWeight)
	pricingModel := selectPricingModelID(tpl, customPricing, in.PricingModelID, in.ModelID)
	_, priced := ResolveModelPrice(tpl, pricingModel, customPricing)
	costAmt, costCur := CalculateTokenCost(tpl, pricingModel, customPricing, in.InputTokens, in.CacheWriteTokens, in.CacheReadTokens, in.OutputTokens, at)
	stepCount := in.StepCount
	if stepCount <= 0 {
		stepCount = 1
	}
	stepID := strings.TrimSpace(in.StepID)
	if stepID == "" {
		stepID = "step-" + uuid.NewString()
	}

	rec := store.AgentUsageLedgerRecord{
		Priced:           &priced,
		ID:               stepID,
		ProviderID:       pid,
		ProviderOwnerID:  ownerID,
		CallerUserID:     strings.TrimSpace(in.CallerUserID),
		SessionID:        strings.TrimSpace(in.SessionID),
		TurnID:           strings.TrimSpace(in.TurnID),
		TaskID:           strings.TrimSpace(in.TaskID),
		RoleKind:         strings.TrimSpace(in.RoleKind),
		ModelID:          strings.TrimSpace(in.ModelID),
		InputTokens:      in.InputTokens,
		CacheReadTokens:  in.CacheReadTokens,
		CacheWriteTokens: in.CacheWriteTokens,
		OutputTokens:     in.OutputTokens,
		WeightedTokens:   wt,
		CostAmount:       costAmt,
		CostCurrency:     costCur,
		StepCount:        stepCount,
		CreatedAt:        at,
	}
	if rec.RoleKind == "" {
		rec.RoleKind = "main"
	}

	var inserted bool
	if repo := s.activeRepo(); repo != nil {
		var err error
		if len(in.ReconcileTargets) > 0 {
			if outboxRepo, ok := repo.(store.AgentUsageLedgerOutboxRepository); ok {
				deltaIn := rec.InputTokens + rec.CacheReadTokens + rec.CacheWriteTokens
				costUSD := ConvertCurrency(rec.CostAmount, rec.CostCurrency, store.AgentQuotaCurrencyUSD)
				inserted, err = outboxRepo.InsertUsageLedgerWithOutboxTx(ctx, &rec, in.ReconcileTargets, deltaIn, rec.OutputTokens, costUSD)
			} else {
				inserted, err = repo.InsertUsageLedgerIdempotent(ctx, &rec)
			}
		} else {
			inserted, err = repo.InsertUsageLedgerIdempotent(ctx, &rec)
		}
		if err != nil {
			return nil, err
		}
	} else {
		s.mu.Lock()
		if _, dup := s.ledgerByID[rec.ID]; !dup {
			s.ledgerByID[rec.ID] = struct{}{}
			s.ledger = append(s.ledger, rec)
			inserted = true
			if err := s.saveStandaloneLocked(); err != nil {
				delete(s.ledgerByID, rec.ID)
				s.ledger = s.ledger[:len(s.ledger)-1]
				s.mu.Unlock()
				return nil, err
			}
		}
		s.mu.Unlock()
	}

	reservationID := strings.TrimSpace(in.ReservationID)
	if reservationID == "" {
		reservationID = rec.TurnID
	}
	if inserted && reservationID != "" {
		s.reconcileTurnReservation(ctx, pid, rec.CallerUserID, reservationID, pool, share, rec)
	}

	var status *UserQuotaStatus
	var exceeded bool
	var reason string
	if rec.CallerUserID != "" {
		status, _ = s.GetUserQuotaStatusExcludingTurn(ctx, pid, rec.CallerUserID, reservationID)
		if status != nil && !status.Allowed {
			exceeded = true
			reason = status.Reason
		}
	}

	return &StepUsageResult{
		Ledger:         rec,
		Inserted:       inserted,
		QuotaExceeded:  exceeded,
		ExceededReason: reason,
		UserStatus:     status,
	}, nil
}

func stepDeltaForMode(mode, currency string, rec store.AgentUsageLedgerRecord) float64 {
	switch mode {
	case store.AgentQuotaModeTurns:
		return 1.0
	case store.AgentQuotaModeWeightedTokens:
		return rec.WeightedTokens
	case store.AgentQuotaModeCost:
		return ConvertCurrency(rec.CostAmount, rec.CostCurrency, currency)
	default:
		return 0
	}
}

func (s *AgentQuotaService) reconcileTurnReservation(ctx context.Context, providerID, userID, turnID string, pool *store.AgentProviderQuotaPoolRecord, share *store.AgentProviderShareRecord, rec store.AgentUsageLedgerRecord) {
	var stepPool, stepUser float64
	if pool != nil && pool.Enabled {
		stepPool = stepDeltaForMode(pool.QuotaMode, pool.Currency, rec)
	}
	if share != nil && share.Enabled {
		stepUser = stepDeltaForMode(share.QuotaMode, share.Currency, rec)
	}
	if stepPool <= 0 && stepUser <= 0 {
		return
	}
	if rs := s.activeRedis(); rs != nil {
		rCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_, _ = luaQuotaReconcileOrReleaseScript.Run(rCtx, rs.Client(), []string{
			store.RedisKeyAgentQuotaPoolReserve(providerID),
			store.RedisKeyAgentQuotaReserve(providerID, userID),
			store.RedisKeyAgentQuotaTurnReserve(providerID, turnID),
		}, "reconcile", stepPool, stepUser, defaultQuotaReserveTTL.Milliseconds()).Result()
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res := s.turnReserves[turnID]
	if res == nil || res.ProviderID != providerID || res.UserID != userID {
		return
	}
	deductPool := math.Min(res.PoolRem, stepPool)
	deductUser := math.Min(res.UserRem, stepUser)
	res.PoolRem -= deductPool
	res.UserRem -= deductUser
	if deductPool > 0 {
		s.poolReserves[providerID] = math.Max(0, s.poolReserves[providerID]-deductPool)
	}
	if deductUser > 0 {
		k := providerID + ":" + userID
		s.userReserves[k] = math.Max(0, s.userReserves[k]-deductUser)
	}
	if res.PoolRem <= 1e-9 && res.UserRem <= 1e-9 {
		delete(s.turnReserves, turnID)
	}
}

// ReleaseReservation 释放回合未核销的额度预占（幂等，在回合结束/失败/取消时调用）
func (s *AgentQuotaService) ReleaseReservation(ctx context.Context, providerID, userID, turnID string) error {
	pid := strings.TrimSpace(providerID)
	uid := strings.TrimSpace(userID)
	tid := strings.TrimSpace(turnID)
	if pid == "" || tid == "" {
		return nil
	}
	if rs := s.activeRedis(); rs != nil {
		rCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_, err := luaQuotaReconcileOrReleaseScript.Run(rCtx, rs.Client(), []string{
			store.RedisKeyAgentQuotaPoolReserve(pid),
			store.RedisKeyAgentQuotaReserve(pid, uid),
			store.RedisKeyAgentQuotaTurnReserve(pid, tid),
		}, "release", 0, 0, defaultQuotaReserveTTL.Milliseconds()).Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res := s.turnReserves[tid]
	if res == nil || res.ProviderID != pid || res.UserID != uid {
		return nil
	}
	if res.PoolRem > 0 {
		s.poolReserves[pid] = math.Max(0, s.poolReserves[pid]-res.PoolRem)
	}
	if res.UserRem > 0 {
		k := pid + ":" + res.UserID
		s.userReserves[k] = math.Max(0, s.userReserves[k]-res.UserRem)
	}
	delete(s.turnReserves, tid)
	return nil
}

func selectPricingModelID(tpl string, customPricing map[string]AgentModelPrice, pricingModelID, modelID string) string {
	pm := strings.TrimSpace(pricingModelID)
	m := strings.TrimSpace(modelID)
	if pm == "" {
		return m
	}
	if _, ok := customPricing[pm]; ok {
		return pm
	}
	if models, ok := builtinPricingCatalog[strings.TrimSpace(tpl)]; ok {
		if _, ok := models[pm]; ok {
			return pm
		}
	}
	if m != "" {
		if _, ok := customPricing[m]; ok {
			return m
		}
		if models, ok := builtinPricingCatalog[strings.TrimSpace(tpl)]; ok {
			if _, ok := models[m]; ok {
				return m
			}
		}
	}
	return pm
}
