package service

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	// AgentConcurrencyPoolInteractive 交互式对话并发池（受单人上限 + 交互全局上限约束）。
	AgentConcurrencyPoolInteractive = "interactive"
	// AgentConcurrencyPoolBackground 后台自动化并发池（告警分诊/定时任务，与交互池隔离，避免互相饿死）。
	AgentConcurrencyPoolBackground = "background"

	defaultConcurrencyLeaseTTL = 10 * time.Minute
)

var (
	// ErrAgentConcurrencyUserLimit 单用户并发交互回合数达到上限且排队超时。
	ErrAgentConcurrencyUserLimit = errors.New("当前用户并发会话数已达上限，请等待已有会话完成后重试")
	// ErrAgentConcurrencyPoolLimit 平台并发槽位已满且排队超时。
	ErrAgentConcurrencyPoolLimit = errors.New("当前 AI 并发槽位已满，请稍后重试")
)

var concurrencyAcquireLua = redis.NewScript(`
local poolKey = KEYS[1]
local userKey = KEYS[2] or ''
local nowMs = tonumber(ARGV[1])
local expMs = tonumber(ARGV[2])
local poolLimit = tonumber(ARGV[3])
local userLimit = tonumber(ARGV[4])
local member = ARGV[5]
local ttlMs = tonumber(ARGV[6])

redis.call('ZREMRANGEBYSCORE', poolKey, '-inf', nowMs)
if userKey ~= '' then
  redis.call('ZREMRANGEBYSCORE', userKey, '-inf', nowMs)
end

if redis.call('ZCARD', poolKey) >= poolLimit then
  return -1
end
if userKey ~= '' and userLimit > 0 and redis.call('ZCARD', userKey) >= userLimit then
  return -2
end

redis.call('ZADD', poolKey, expMs, member)
redis.call('PEXPIRE', poolKey, ttlMs)
if userKey ~= '' and userLimit > 0 then
  redis.call('ZADD', userKey, expMs, member)
  redis.call('PEXPIRE', userKey, ttlMs)
end
return 1
`)

var concurrencyRenewLua = redis.NewScript(`
local poolKey = KEYS[1]
local userKey = KEYS[2] or ''
local expMs = tonumber(ARGV[1])
local member = ARGV[2]
local ttlMs = tonumber(ARGV[3])

if redis.call('ZSCORE', poolKey, member) then
  redis.call('ZADD', poolKey, expMs, member)
  redis.call('PEXPIRE', poolKey, ttlMs)
end
if userKey ~= '' and redis.call('ZSCORE', userKey, member) then
  redis.call('ZADD', userKey, expMs, member)
  redis.call('PEXPIRE', userKey, ttlMs)
end
return 1
`)

// AgentConcurrencyLimits 并发准入限制参数。
type AgentConcurrencyLimits struct {
	GlobalInteractiveMax int
	GlobalBackgroundMax  int
	PerUserMax           int
	QueueTimeout         time.Duration
}

// AgentConcurrencyManager 管理交互池与后台自动化池的并发准入（支持 HA Valkey 与单机互斥）。
type AgentConcurrencyManager struct {
	redisStore *store.RedisStore
	cfg        *config.AgentConfig
	sidecar    *AgentSidecarSettingsStore
	leaseTTL   time.Duration

	mu       sync.Mutex
	pools    map[string]map[string]time.Time
	users    map[string]map[string]time.Time
	nowFn    func() time.Time
	limitOpt *AgentConcurrencyLimits
}

// ConcurrencyAcquireRequest 申请并发槽位请求。
type ConcurrencyAcquireRequest struct {
	Pool   string
	UserID string
	TurnID string
}

// ConcurrencyLease 并发槽位租约，调用方须在回合结束后调用 Release。
type ConcurrencyLease struct {
	mgr    *AgentConcurrencyManager
	pool   string
	userID string
	member string

	stopOnce sync.Once
	stopCh   chan struct{}
}

// NewAgentConcurrencyManager 创建并发隔离管理器。
func NewAgentConcurrencyManager(cfg *config.AgentConfig, sidecar *AgentSidecarSettingsStore, redisStore *store.RedisStore) *AgentConcurrencyManager {
	return &AgentConcurrencyManager{
		redisStore: redisStore,
		cfg:        cfg,
		sidecar:    sidecar,
		leaseTTL:   defaultConcurrencyLeaseTTL,
		pools:      make(map[string]map[string]time.Time),
		users:      make(map[string]map[string]time.Time),
		nowFn:      time.Now,
	}
}

// SetLimitsOverride 测试或运行期显式覆盖并发上限。
func (m *AgentConcurrencyManager) SetLimitsOverride(lim *AgentConcurrencyLimits) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.limitOpt = lim
}

func (m *AgentConcurrencyManager) limits() AgentConcurrencyLimits {
	m.mu.Lock()
	override := m.limitOpt
	m.mu.Unlock()
	if override != nil {
		out := *override
		if out.GlobalInteractiveMax <= 0 {
			out.GlobalInteractiveMax = config.AgentDefaultMaxConcurrentSessions
		}
		if out.GlobalBackgroundMax <= 0 {
			out.GlobalBackgroundMax = max(2, out.GlobalInteractiveMax/3)
		}
		if out.PerUserMax <= 0 {
			out.PerUserMax = config.AgentDefaultPerUserMaxConcurrent
		}
		if out.QueueTimeout <= 0 {
			out.QueueTimeout = time.Duration(config.AgentDefaultQueueTimeoutSec) * time.Second
		}
		return out
	}

	var ss SidecarSettings
	if m.sidecar != nil {
		ss = m.sidecar.Get()
	}
	globalMax := ss.EffectiveMaxConcurrentSessions(m.cfg)
	perUserMax := ss.EffectivePerUserMaxConcurrent(m.cfg)
	queueSec := ss.EffectiveQueueTimeoutSec(m.cfg)
	bgMax := max(2, globalMax/3)
	return AgentConcurrencyLimits{
		GlobalInteractiveMax: globalMax,
		GlobalBackgroundMax:  bgMax,
		PerUserMax:           perUserMax,
		QueueTimeout:         time.Duration(queueSec) * time.Second,
	}
}

func (m *AgentConcurrencyManager) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func normalizePool(pool string) string {
	if strings.TrimSpace(pool) == AgentConcurrencyPoolBackground {
		return AgentConcurrencyPoolBackground
	}
	return AgentConcurrencyPoolInteractive
}

// Acquire 按池与用户维度申请并发槽位；若槽位已满则在 QueueTimeout 内抖动退避排队，超时返回错误。
func (m *AgentConcurrencyManager) Acquire(ctx context.Context, req ConcurrencyAcquireRequest) (*ConcurrencyLease, error) {
	if m == nil {
		return nil, nil
	}
	pool := normalizePool(req.Pool)
	userID := strings.TrimSpace(req.UserID)
	if pool == AgentConcurrencyPoolBackground {
		userID = "" // 后台告警/定时池按平台自动化并发预算隔离，不占用交互用户个人配额
	}
	member := strings.TrimSpace(req.TurnID)
	if member == "" {
		member = "slot-" + uuid.NewString()
	}

	lim := m.limits()
	poolLimit := lim.GlobalInteractiveMax
	if pool == AgentConcurrencyPoolBackground {
		poolLimit = lim.GlobalBackgroundMax
	}
	deadline := time.NewTimer(lim.QueueTimeout)
	defer deadline.Stop()

	for {
		code, err := m.tryAcquireOnce(ctx, pool, userID, member, poolLimit, lim.PerUserMax)
		if err != nil {
			return nil, err
		}
		if code == 1 {
			lease := &ConcurrencyLease{
				mgr:    m,
				pool:   pool,
				userID: userID,
				member: member,
				stopCh: make(chan struct{}),
			}
			go lease.heartbeatLoop()
			return lease, nil
		}

		backoff := time.Duration(120+rand.Intn(130)) * time.Millisecond
		wait := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			wait.Stop()
			return nil, ctx.Err()
		case <-deadline.C:
			wait.Stop()
			if code == -2 {
				return nil, fmt.Errorf("%w（单用户上限 %d）", ErrAgentConcurrencyUserLimit, lim.PerUserMax)
			}
			return nil, fmt.Errorf("%w（%s 池上限 %d）", ErrAgentConcurrencyPoolLimit, pool, poolLimit)
		case <-wait.C:
		}
	}
}

func (m *AgentConcurrencyManager) activeRedis() redis.Cmdable {
	if m.redisStore != nil && m.redisStore.Client() != nil {
		return m.redisStore.Client()
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
		return rt.Redis.Client()
	}
	return nil
}

func (m *AgentConcurrencyManager) tryAcquireOnce(ctx context.Context, pool, userID, member string, poolLimit, perUserLimit int) (int, error) {
	now := m.now()
	ttl := m.leaseTTL
	if ttl <= 0 {
		ttl = defaultConcurrencyLeaseTTL
	}
	exp := now.Add(ttl)

	if rc := m.activeRedis(); rc != nil {
		keys := []string{store.RedisKeyAgentPoolConcurrency(pool)}
		if userID != "" {
			keys = append(keys, store.RedisKeyAgentUserConcurrency(userID))
		}
		runCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		res, err := concurrencyAcquireLua.Run(runCtx, rc,
			keys,
			now.UnixMilli(), exp.UnixMilli(), poolLimit, perUserLimit, member, ttl.Milliseconds(),
		).Int()
		cancel()
		if err == nil {
			return res, nil
		}
		return 0, fmt.Errorf("申请并发槽位失败: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	pruneExpiredMap := func(bucket map[string]time.Time) {
		for k, v := range bucket {
			if !v.After(now) {
				delete(bucket, k)
			}
		}
	}
	pb := m.pools[pool]
	if pb == nil {
		pb = make(map[string]time.Time)
		m.pools[pool] = pb
	}
	pruneExpiredMap(pb)
	if len(pb) >= poolLimit {
		return -1, nil
	}
	if userID != "" && perUserLimit > 0 {
		ub := m.users[userID]
		if ub == nil {
			ub = make(map[string]time.Time)
			m.users[userID] = ub
		}
		pruneExpiredMap(ub)
		if len(ub) >= perUserLimit {
			return -2, nil
		}
		ub[member] = exp
	}
	pb[member] = exp
	return 1, nil
}

func (l *ConcurrencyLease) heartbeatLoop() {
	interval := l.mgr.leaseTTL / 3
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-l.stopCh:
			return
		case <-ticker.C:
			l.mgr.renew(l.pool, l.userID, l.member)
		}
	}
}

func (m *AgentConcurrencyManager) renew(pool, userID, member string) {
	now := m.now()
	ttl := m.leaseTTL
	if ttl <= 0 {
		ttl = defaultConcurrencyLeaseTTL
	}
	exp := now.Add(ttl)

	if rc := m.activeRedis(); rc != nil {
		keys := []string{store.RedisKeyAgentPoolConcurrency(pool)}
		if userID != "" {
			keys = append(keys, store.RedisKeyAgentUserConcurrency(userID))
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = concurrencyRenewLua.Run(ctx, rc, keys, exp.UnixMilli(), member, ttl.Milliseconds()).Err()
		cancel()
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if pb := m.pools[pool]; pb != nil {
		if _, ok := pb[member]; ok {
			pb[member] = exp
		}
	}
	if userID != "" {
		if ub := m.users[userID]; ub != nil {
			if _, ok := ub[member]; ok {
				ub[member] = exp
			}
		}
	}
}

// Release 释放并发槽位（幂等）。
func (l *ConcurrencyLease) Release() {
	if l == nil || l.mgr == nil {
		return
	}
	l.stopOnce.Do(func() {
		close(l.stopCh)
		l.mgr.release(l.pool, l.userID, l.member)
	})
}

func (m *AgentConcurrencyManager) release(pool, userID, member string) {
	if rc := m.activeRedis(); rc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rc.ZRem(ctx, store.RedisKeyAgentPoolConcurrency(pool), member).Err()
		if userID != "" {
			_ = rc.ZRem(ctx, store.RedisKeyAgentUserConcurrency(userID), member).Err()
		}
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if pb := m.pools[pool]; pb != nil {
		delete(pb, member)
	}
	if userID != "" {
		if ub := m.users[userID]; ub != nil {
			delete(ub, member)
		}
	}
}
