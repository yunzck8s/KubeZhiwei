package store

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/redis/go-redis/v9"
)

var (
	// ErrRedisTicketNotFound 表示一次性票据不存在或已过期/被消费
	ErrRedisTicketNotFound = errors.New("ticket not found or expired")
)

var (
	luaReleaseLockScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("DEL", KEYS[1])
end
return 0
`)

	luaRenewLockScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("PEXPIRE", KEYS[1], ARGV[2])
end
return 0
`)

	luaFixedWindowLimitScript = redis.NewScript(`
local current = redis.call("INCR", KEYS[1])
if current == 1 then
	redis.call("PEXPIRE", KEYS[1], ARGV[2])
end
local pttl = redis.call("PTTL", KEYS[1])
if pttl < 0 then
	redis.call("PEXPIRE", KEYS[1], ARGV[2])
	pttl = tonumber(ARGV[2])
end
local limit = tonumber(ARGV[1])
if current > limit then
	return {0, 0, pttl}
end
return {1, limit - current, pttl}
`)

	luaSlidingWindowLimitScript = redis.NewScript(`
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local limit = tonumber(ARGV[3])
local member = ARGV[4]
local minScore = now - window
redis.call("ZREMRANGEBYSCORE", KEYS[1], "-inf", minScore)
local count = redis.call("ZCARD", KEYS[1])
if count >= limit then
	local oldest = redis.call("ZRANGE", KEYS[1], 0, 0, "WITHSCORES")
	local retryMs = window
	if #oldest >= 2 then
		retryMs = tonumber(oldest[2]) + window - now
		if retryMs < 1 then
			retryMs = 1
		end
	end
	redis.call("PEXPIRE", KEYS[1], window)
	return {0, 0, retryMs}
end
redis.call("ZADD", KEYS[1], now, member)
redis.call("PEXPIRE", KEYS[1], window)
return {1, limit - count - 1, 0}
`)
)

// RedisStore 封装 Standalone / Sentinel / Cluster 统一客户端与协调原语
type RedisStore struct {
	client    redis.UniversalClient
	opTimeout time.Duration
	mode      string
}

// resolveSentinelAuth 解析 Sentinel 节点认证凭据（支持显式 Sentinel 账号密码，或在未关闭 sentinel_auth 时回退主认证凭据）
func resolveSentinelAuth(cfg config.RedisConfig) (username, password string) {
	if !cfg.ShouldUseSentinelAuth() {
		return "", ""
	}
	username = cfg.SentinelUsername
	if username == "" {
		username = cfg.Username
	}
	password = cfg.SentinelPassword
	if password == "" {
		password = cfg.Password
	}
	return username, password
}

// NewRedisStore 根据 RedisConfig 创建 Valkey/Redis 客户端（支持 standalone / sentinel / cluster 与自动探测）并探活
func NewRedisStore(ctx context.Context, cfg config.RedisConfig) (*RedisStore, error) {
	if len(cfg.Addrs) == 0 {
		return nil, fmt.Errorf("Valkey/Redis 地址列表不能为空（请配置 valkey.addrs / redis.addrs 或 KUBEA_VALKEY_ADDRS / KUBEA_REDIS_ADDRS）")
	}
	var tlsCfg *tls.Config
	if cfg.TLSEnabled {
		tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}

	dialTimeout := cfg.DialTimeout()
	readTimeout := cfg.ReadTimeout()
	writeTimeout := cfg.WriteTimeout()
	poolSize := cfg.PoolSize
	if poolSize <= 0 {
		poolSize = config.DefaultRedisPoolSize
	}
	sentinelUser, sentinelPass := resolveSentinelAuth(cfg)

	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	var client redis.UniversalClient
	switch mode {
	case "cluster":
		client = redis.NewClusterClient(&redis.ClusterOptions{
			Addrs:                 cfg.Addrs,
			Username:              cfg.Username,
			Password:              cfg.Password,
			TLSConfig:             tlsCfg,
			DialTimeout:           dialTimeout,
			ReadTimeout:           readTimeout,
			WriteTimeout:          writeTimeout,
			PoolSize:              poolSize,
			ContextTimeoutEnabled: true,
		})
	case "sentinel":
		client = redis.NewFailoverClient(&redis.FailoverOptions{
			MasterName:            cfg.MasterName,
			SentinelAddrs:         cfg.Addrs,
			SentinelUsername:      sentinelUser,
			SentinelPassword:      sentinelPass,
			Username:              cfg.Username,
			Password:              cfg.Password,
			DB:                    cfg.DB,
			TLSConfig:             tlsCfg,
			DialTimeout:           dialTimeout,
			ReadTimeout:           readTimeout,
			WriteTimeout:          writeTimeout,
			PoolSize:              poolSize,
			ContextTimeoutEnabled: true,
		})
	case "standalone":
		client = redis.NewClient(&redis.Options{
			Addr:                  cfg.Addrs[0],
			Username:              cfg.Username,
			Password:              cfg.Password,
			DB:                    cfg.DB,
			TLSConfig:             tlsCfg,
			DialTimeout:           dialTimeout,
			ReadTimeout:           readTimeout,
			WriteTimeout:          writeTimeout,
			PoolSize:              poolSize,
			ContextTimeoutEnabled: true,
		})
	default:
		if cfg.MasterName != "" {
			mode = "sentinel"
		} else if len(cfg.Addrs) > 1 {
			mode = "cluster"
		} else {
			mode = "standalone"
		}
		client = redis.NewUniversalClient(&redis.UniversalOptions{
			Addrs:                 cfg.Addrs,
			MasterName:            cfg.MasterName,
			SentinelUsername:      sentinelUser,
			SentinelPassword:      sentinelPass,
			Username:              cfg.Username,
			Password:              cfg.Password,
			DB:                    cfg.DB,
			TLSConfig:             tlsCfg,
			DialTimeout:           dialTimeout,
			ReadTimeout:           readTimeout,
			WriteTimeout:          writeTimeout,
			PoolSize:              poolSize,
			ContextTimeoutEnabled: true,
		})
	}

	opTimeout := readTimeout
	if writeTimeout > opTimeout {
		opTimeout = writeTimeout
	}
	if opTimeout <= 0 {
		opTimeout = 3 * time.Second
	}

	s := &RedisStore{
		client:    client,
		opTimeout: opTimeout,
		mode:      mode,
	}
	if err := s.HealthCheck(ctx); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("Valkey/Redis (%s) 连通性探测失败: %w", mode, err)
	}
	return s, nil
}

// NewRedisStoreWithRetry 在冷启动（如内置 Valkey StatefulSet 初始化期间）按有界退避重试建连
func NewRedisStoreWithRetry(ctx context.Context, cfg config.RedisConfig, maxWait time.Duration) (*RedisStore, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxWait <= 0 {
		return NewRedisStore(ctx, cfg)
	}
	deadline := time.Now().Add(maxWait)
	var lastErr error
	backoff := 1 * time.Second
	for {
		st, err := NewRedisStore(ctx, cfg)
		if err == nil {
			return st, nil
		}
		lastErr = err
		if ctx.Err() != nil || time.Now().After(deadline) {
			return nil, lastErr
		}
		wait := backoff
		if rem := time.Until(deadline); rem < wait {
			wait = rem
		}
		if wait <= 0 {
			return nil, lastErr
		}
		select {
		case <-ctx.Done():
			return nil, lastErr
		case <-time.After(wait):
		}
		if backoff < 3*time.Second {
			backoff += time.Second
		}
	}
}

// NewRedisStoreFromClient 使用已有 redis.UniversalClient 构造 RedisStore（供 miniredis 单测使用）
func NewRedisStoreFromClient(client redis.UniversalClient, opTimeout time.Duration) *RedisStore {
	if opTimeout <= 0 {
		opTimeout = 3 * time.Second
	}
	return &RedisStore{
		client:    client,
		opTimeout: opTimeout,
		mode:      "injected",
	}
}

// Client 返回底层 go-redis UniversalClient
func (s *RedisStore) Client() redis.UniversalClient {
	if s == nil {
		return nil
	}
	return s.client
}

// Mode 返回客户端运行模式（standalone / sentinel / cluster / injected）
func (s *RedisStore) Mode() string {
	if s == nil {
		return ""
	}
	return s.mode
}

func (s *RedisStore) withTimeout(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	timeout := 3 * time.Second
	if s != nil && s.opTimeout > 0 {
		timeout = s.opTimeout
	}
	return context.WithTimeout(parent, timeout)
}

// HealthCheck 执行有界超时的 PING 探活
func (s *RedisStore) HealthCheck(ctx context.Context) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("Redis 未初始化")
	}
	hCtx, cancel := s.withTimeout(ctx)
	defer cancel()
	return s.client.Ping(hCtx).Err()
}

// Close 关闭 Redis 连接池
func (s *RedisStore) Close() error {
	if s == nil || s.client == nil {
		return nil
	}
	return s.client.Close()
}

// AcquireLock 通过 SET NX PX 原子获取分布式锁，token 须为唯一持有者标识
func (s *RedisStore) AcquireLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	if s == nil || s.client == nil {
		return false, fmt.Errorf("Redis 未初始化")
	}
	if ttl <= 0 {
		return false, fmt.Errorf("锁 TTL 必须大于 0")
	}
	lCtx, cancel := s.withTimeout(ctx)
	defer cancel()
	res, err := s.client.SetArgs(lCtx, key, token, redis.SetArgs{
		Mode: "NX",
		TTL:  ttl,
	}).Result()
	if err == redis.Nil {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return res == "OK", nil
}

// ReleaseLock 通过 Lua 脚本原子校验持有者 token 后删除锁，防止误删他人锁
func (s *RedisStore) ReleaseLock(ctx context.Context, key, token string) (bool, error) {
	if s == nil || s.client == nil {
		return false, fmt.Errorf("Redis 未初始化")
	}
	lCtx, cancel := s.withTimeout(ctx)
	defer cancel()
	n, err := luaReleaseLockScript.Run(lCtx, s.client, []string{key}, token).Int64()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// RenewLock 通过 Lua 脚本原子校验持有者 token 后续约锁 TTL
func (s *RedisStore) RenewLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	if s == nil || s.client == nil {
		return false, fmt.Errorf("Redis 未初始化")
	}
	if ttl <= 0 {
		return false, fmt.Errorf("锁 TTL 必须大于 0")
	}
	lCtx, cancel := s.withTimeout(ctx)
	defer cancel()
	n, err := luaRenewLockScript.Run(lCtx, s.client, []string{key}, token, ttl.Milliseconds()).Int64()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// Publish 向指定频道发布消息（非字符串/字节切片时自动序列化为 JSON）
func (s *RedisStore) Publish(ctx context.Context, channel string, payload any) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("Redis 未初始化")
	}
	var msg any
	switch v := payload.(type) {
	case string:
		msg = v
	case []byte:
		msg = string(v)
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("序列化 Pub/Sub 消息失败: %w", err)
		}
		msg = string(raw)
	}
	pCtx, cancel := s.withTimeout(ctx)
	defer cancel()
	return s.client.Publish(pCtx, channel, msg).Err()
}

// Subscribe 订阅指定频道（由调用方负责在使用完毕后 Close）
func (s *RedisStore) Subscribe(ctx context.Context, channels ...string) *redis.PubSub {
	if s == nil || s.client == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.client.Subscribe(ctx, channels...)
}

// AllowFixedWindow 固定时间窗口限流（单键 Lua 原子执行，兼容 Redis Cluster）
func (s *RedisStore) AllowFixedWindow(ctx context.Context, key string, limit int64, window time.Duration) (allowed bool, remaining int64, resetAfter time.Duration, err error) {
	if s == nil || s.client == nil {
		return false, 0, 0, fmt.Errorf("Redis 未初始化")
	}
	if limit <= 0 || window <= 0 {
		return false, 0, 0, fmt.Errorf("限流阈值与窗口必须大于 0")
	}
	rCtx, cancel := s.withTimeout(ctx)
	defer cancel()
	res, err := luaFixedWindowLimitScript.Run(rCtx, s.client, []string{key}, limit, window.Milliseconds()).Slice()
	if err != nil {
		return false, 0, 0, err
	}
	return parseRateLimitResult(res)
}

// AllowSlidingWindow 滑动时间窗口限流（基于 ZSET 单键 Lua 原子执行，零 CROSSSLOT）
func (s *RedisStore) AllowSlidingWindow(ctx context.Context, key string, limit int64, window time.Duration, member string) (allowed bool, remaining int64, retryAfter time.Duration, err error) {
	if s == nil || s.client == nil {
		return false, 0, 0, fmt.Errorf("Redis 未初始化")
	}
	if limit <= 0 || window <= 0 {
		return false, 0, 0, fmt.Errorf("限流阈值与窗口必须大于 0")
	}
	if strings.TrimSpace(member) == "" {
		member = strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	rCtx, cancel := s.withTimeout(ctx)
	defer cancel()
	nowMs := time.Now().UnixMilli()
	res, err := luaSlidingWindowLimitScript.Run(rCtx, s.client, []string{key}, nowMs, window.Milliseconds(), limit, member).Slice()
	if err != nil {
		return false, 0, 0, err
	}
	return parseRateLimitResult(res)
}

func parseRateLimitResult(res []any) (bool, int64, time.Duration, error) {
	if len(res) < 3 {
		return false, 0, 0, fmt.Errorf("限流脚本返回字段不足: %v", res)
	}
	allowInt, err := toInt64(res[0])
	if err != nil {
		return false, 0, 0, err
	}
	rem, err := toInt64(res[1])
	if err != nil {
		return false, 0, 0, err
	}
	ms, err := toInt64(res[2])
	if err != nil {
		return false, 0, 0, err
	}
	if ms < 0 {
		ms = 0
	}
	return allowInt == 1, rem, time.Duration(ms) * time.Millisecond, nil
}

func toInt64(v any) (int64, error) {
	switch n := v.(type) {
	case int64:
		return n, nil
	case int:
		return int64(n), nil
	case string:
		return strconv.ParseInt(n, 10, 64)
	default:
		return 0, fmt.Errorf("无法转换为整数: %T", v)
	}
}

// IssueTicket 签发带 TTL 的一次性票据（用于 WS/SSE 短时鉴权或一次性 MCP 授权令牌）
func (s *RedisStore) IssueTicket(ctx context.Context, key, value string, ttl time.Duration) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("Redis 未初始化")
	}
	if ttl <= 0 {
		return fmt.Errorf("票据 TTL 必须大于 0")
	}
	tCtx, cancel := s.withTimeout(ctx)
	defer cancel()
	return s.client.Set(tCtx, key, value, ttl).Err()
}

// ConsumeTicket 通过 GETDEL 原子读取并销毁一次性票据，保证并发仅一次消费成功
func (s *RedisStore) ConsumeTicket(ctx context.Context, key string) (string, error) {
	if s == nil || s.client == nil {
		return "", fmt.Errorf("Redis 未初始化")
	}
	tCtx, cancel := s.withTimeout(ctx)
	defer cancel()
	val, err := s.client.GetDel(tCtx, key).Result()
	if err == redis.Nil {
		return "", ErrRedisTicketNotFound
	}
	if err != nil {
		return "", err
	}
	return val, nil
}

// ScanKeys 遍历匹配的键空间；Cluster 模式下通过 ForEachMaster 扇出扫描全部主分片并去重。
func (s *RedisStore) ScanKeys(ctx context.Context, pattern string, count int64) ([]string, error) {
	if s == nil || s.client == nil {
		return nil, fmt.Errorf("Redis 未初始化")
	}
	if count <= 0 {
		count = 100
	}
	sCtx, cancel := s.withTimeout(ctx)
	defer cancel()

	scanSingle := func(nodeCtx context.Context, scanner interface {
		Scan(context.Context, uint64, string, int64) *redis.ScanCmd
	}) ([]string, error) {
		var (
			cursor uint64
			keys   []string
		)
		for {
			batch, next, err := scanner.Scan(nodeCtx, cursor, pattern, count).Result()
			if err != nil {
				return nil, err
			}
			keys = append(keys, batch...)
			cursor = next
			if cursor == 0 {
				return keys, nil
			}
		}
	}

	if cc, ok := s.client.(*redis.ClusterClient); ok {
		var (
			mu   sync.Mutex
			seen = make(map[string]struct{})
			out  []string
		)
		err := cc.ForEachMaster(sCtx, func(mCtx context.Context, node *redis.Client) error {
			batch, err := scanSingle(mCtx, node)
			if err != nil {
				return err
			}
			mu.Lock()
			for _, k := range batch {
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					out = append(out, k)
				}
			}
			mu.Unlock()
			return nil
		})
		return out, err
	}
	return scanSingle(sCtx, s.client)
}

// RedisScanState 保存跨批次 SCAN 游标状态，支持单节点与 Redis Cluster 分片有界续扫。
type RedisScanState struct {
	Started          bool
	NodeCursors      map[string]uint64
	PendingNodes     map[string]bool
	InitializedNodes map[string]bool
}

// ScanKeysStep 执行最多 maxSteps 批有界 SCAN 并持久化游标；超时或错误时保留已扫描键与当前游标供下次续扫。
func (s *RedisStore) ScanKeysStep(ctx context.Context, pattern string, count int64, maxSteps int, state *RedisScanState) ([]string, bool, error) {
	if s == nil || s.client == nil {
		return nil, false, fmt.Errorf("Redis 未初始化")
	}
	if state == nil {
		return nil, false, fmt.Errorf("RedisScanState 不能为空")
	}
	if count <= 0 {
		count = 200
	}
	if maxSteps <= 0 {
		maxSteps = 10
	}
	sCtx, cancel := s.withTimeout(ctx)
	defer cancel()

	if !state.Started {
		state.Started = true
		state.NodeCursors = make(map[string]uint64)
		state.PendingNodes = make(map[string]bool)
		state.InitializedNodes = make(map[string]bool)
	}

	seen := make(map[string]struct{})
	var out []string
	steps := 0

	scanNode := func(nodeCtx context.Context, nodeKey string, scanner interface {
		Scan(context.Context, uint64, string, int64) *redis.ScanCmd
	}) error {
		if !state.InitializedNodes[nodeKey] {
			state.InitializedNodes[nodeKey] = true
			state.PendingNodes[nodeKey] = true
		}
		for steps < maxSteps && state.PendingNodes[nodeKey] {
			batch, next, err := scanner.Scan(nodeCtx, state.NodeCursors[nodeKey], pattern, count).Result()
			if err != nil {
				return err
			}
			steps++
			for _, k := range batch {
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					out = append(out, k)
				}
			}
			state.NodeCursors[nodeKey] = next
			if next == 0 {
				delete(state.PendingNodes, nodeKey)
				break
			}
		}
		return nil
	}

	if cc, ok := s.client.(*redis.ClusterClient); ok {
		var (
			mu             sync.Mutex
			firstErr       error
			currentMasters = make(map[string]bool)
		)
		forEachErr := cc.ForEachMaster(sCtx, func(mCtx context.Context, node *redis.Client) error {
			nodeKey := ""
			if opt := node.Options(); opt != nil {
				nodeKey = opt.Addr
			}
			mu.Lock()
			defer mu.Unlock()
			currentMasters[nodeKey] = true
			if firstErr != nil {
				return nil
			}
			if err := scanNode(mCtx, nodeKey, node); err != nil {
				firstErr = err
			}
			return nil
		})
		if firstErr == nil && forEachErr != nil {
			firstErr = forEachErr
		}
		if firstErr != nil {
			return out, false, firstErr
		}
		if len(state.InitializedNodes) == 0 {
			return out, false, fmt.Errorf("未发现可扫描的 Redis 主分片")
		}
		// 剔除故障切换后已下线的主分片旧地址，避免 PendingNodes 永久滞留
		for k := range state.PendingNodes {
			if !currentMasters[k] {
				delete(state.PendingNodes, k)
			}
		}
		if len(state.PendingNodes) == 0 {
			*state = RedisScanState{}
			return out, true, nil
		}
		return out, false, nil
	}

	if err := scanNode(sCtx, "", s.client); err != nil {
		return out, false, err
	}
	if len(state.PendingNodes) == 0 {
		*state = RedisScanState{}
		return out, true, nil
	}
	return out, false, nil
}

// MGetClusterSafe 按键批量读取字符串值（逐键 Pipeline Get，跨 Redis Cluster 不同槽位零 CROSSSLOT）。
func (s *RedisStore) MGetClusterSafe(ctx context.Context, keys []string) (map[string]string, error) {
	if s == nil || s.client == nil {
		return nil, fmt.Errorf("Redis 未初始化")
	}
	out := make(map[string]string, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	gCtx, cancel := s.withTimeout(ctx)
	defer cancel()

	pipe := s.client.Pipeline()
	cmds := make(map[string]*redis.StringCmd, len(keys))
	for _, k := range keys {
		if k == "" {
			continue
		}
		if _, dup := cmds[k]; dup {
			continue
		}
		cmds[k] = pipe.Get(gCtx, k)
	}
	if len(cmds) == 0 {
		return out, nil
	}
	if _, err := pipe.Exec(gCtx); err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}
	for k, cmd := range cmds {
		val, err := cmd.Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return nil, err
		}
		if val != "" {
			out[k] = val
		}
	}
	return out, nil
}
