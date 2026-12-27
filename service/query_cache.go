package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"
)

const (
	defaultQueryCacheMaxBytes       = 1 << 20 // 1 MiB
	defaultQueryCacheLockTTL        = 30 * time.Second
	defaultQueryCacheComputeTimeout = 30 * time.Second
	queryCacheDomainVerLocalTTL     = 2 * time.Second
	queryCacheRedisOpTimeout        = 3 * time.Second
	queryCacheBumpRetryInterval     = time.Second
	queryCacheBlockedVersionTTL     = 30 * time.Minute // Covers the longest SLA summary lifetime (20 minutes).
	queryCacheLockPollMax           = 2 * time.Second
	queryCacheLockPollStep          = 100 * time.Millisecond
	queryCacheFallbackConcurrency   = 4
)

// QueryCacheOpts 描述共享查询缓存的域、键参数、TTL 与防击穿选项。
type QueryCacheOpts struct {
	Domain         string
	Name           string
	KeyParts       []string
	TTL            time.Duration
	NoCache        bool
	LocalGen       uint64
	MaxBytes       int
	LockTTL        time.Duration
	ComputeTimeout time.Duration
}

// QueryCacheResult 携带缓存值、原始计算时间戳、是否命中缓存标记及查询域版本号。
type QueryCacheResult[T any] struct {
	Data       T
	ComputedAt time.Time
	FromCache  bool
	Version    string
}

type queryCacheEnvelope[T any] struct {
	ComputedAt time.Time `json:"computed_at"`
	Data       T         `json:"data"`
}

type queryCacheDomainVerEntry struct {
	ver       string
	client    redis.UniversalClient
	expiresAt time.Time
}

type queryCachePendingBumpEntry struct {
	client    redis.UniversalClient
	targetGen uint64
	inFlight  bool
}

type queryCacheFallbackHeldKey struct{}

var (
	queryCacheSF            singleflight.Group
	queryCacheFallbackMu    sync.Mutex
	queryCacheFallbackSlots = make(map[string]*semaphore.Weighted)
	queryCacheVerMu         sync.RWMutex
	queryCacheVerCache      = make(map[string]queryCacheDomainVerEntry)
	queryCacheVerRevision   uint64
	queryCachePendingBump   = make(map[string]queryCachePendingBumpEntry)
	queryCacheBlockVersion  = redis.NewScript(`
local version = redis.call("GET", KEYS[1]) or "0"
return redis.call("SET", KEYS[2], version, "PX", ARGV[1])
`)
)

func queryCacheFallbackSlotForDomain(domain string) *semaphore.Weighted {
	d := strings.TrimSpace(domain)
	queryCacheFallbackMu.Lock()
	defer queryCacheFallbackMu.Unlock()
	if sem, ok := queryCacheFallbackSlots[d]; ok {
		return sem
	}
	sem := semaphore.NewWeighted(queryCacheFallbackConcurrency)
	queryCacheFallbackSlots[d] = sem
	return sem
}

// QueryCacheGetOrCompute 从共享 Valkey 查询缓存读取或防击穿计算结果，仅返回数据与错误。
func QueryCacheGetOrCompute[T any](ctx context.Context, opts QueryCacheOpts, computeFn func(context.Context) (T, error)) (T, error) {
	res, err := QueryCacheGetOrComputeWithMeta(ctx, opts, computeFn)
	return res.Data, err
}

// QueryCacheGetOrComputeWithMeta 从共享 Valkey 查询缓存读取或防击穿计算结果，并返回计算时间与命中元数据。
func QueryCacheGetOrComputeWithMeta[T any](ctx context.Context, opts QueryCacheOpts, computeFn func(context.Context) (T, error)) (QueryCacheResult[T], error) {
	var zero QueryCacheResult[T]
	if computeFn == nil {
		return zero, fmt.Errorf("query cache computeFn 不能为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultQueryCacheMaxBytes
	}
	lockTTL := opts.LockTTL
	if lockTTL <= 0 {
		lockTTL = defaultQueryCacheLockTTL
	}
	computeTimeout := opts.ComputeTimeout
	if computeTimeout <= 0 {
		computeTimeout = defaultQueryCacheComputeTimeout
	}

	ver := QueryCacheDomainVersion(ctx, opts.Domain)
	if ver == "" {
		// A missing version cannot distinguish requests on opposite sides of an invalidation.
		computeCtx, cancel := context.WithTimeout(ctx, computeTimeout)
		defer cancel()
		if ctx.Value(queryCacheFallbackHeldKey{}) == nil {
			slot := queryCacheFallbackSlotForDomain(opts.Domain)
			if err := slot.Acquire(computeCtx, 1); err != nil {
				return zero, err
			}
			defer slot.Release(1)
			computeCtx = context.WithValue(computeCtx, queryCacheFallbackHeldKey{}, true)
		}
		data, err := computeFn(computeCtx)
		if err != nil {
			return zero, err
		}
		return QueryCacheResult[T]{Data: data, ComputedAt: time.Now().UTC()}, nil
	}
	hash := HashQueryParts(opts.KeyParts...)
	cacheKey := store.RedisKeyQueryCache(opts.Domain, opts.Name, ver, hash)
	lockKey := store.RedisKeyQueryCacheLock(opts.Domain, hash)

	if !opts.NoCache && opts.TTL > 0 {
		if cached, ok := QueryCacheReadRaw[T](ctx, cacheKey); ok {
			cached.Version = ver
			return cached, nil
		}
	}

	sfKey := cacheKey
	if opts.LocalGen > 0 {
		sfKey += ":lg" + strconv.FormatUint(opts.LocalGen, 10)
	}
	if opts.NoCache {
		sfKey += ":nocache"
	}

	ch := queryCacheSF.DoChan(sfKey, func() (any, error) {
		computeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), computeTimeout)
		defer cancel()

		computeAndCache := func() (QueryCacheResult[T], error) {
			data, err := computeFn(computeCtx)
			if err != nil {
				return QueryCacheResult[T]{}, err
			}
			now := time.Now().UTC()
			if opts.TTL > 0 {
				queryCacheWriteEnvelope(computeCtx, cacheKey, opts.TTL, maxBytes, queryCacheEnvelope[T]{
					ComputedAt: now,
					Data:       data,
				})
			}
			return QueryCacheResult[T]{
				Data:       data,
				ComputedAt: now,
				FromCache:  false,
				Version:    ver,
			}, nil
		}

		if opts.NoCache || opts.TTL <= 0 {
			return computeAndCache()
		}

		rt := GetHARuntime()
		if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
			return computeAndCache()
		}

		if cached, ok := QueryCacheReadRaw[T](computeCtx, cacheKey); ok {
			cached.Version = ver
			return cached, nil
		}

		lockToken := uuid.NewString()
		acquired, lockErr := rt.Redis.AcquireLock(computeCtx, lockKey, lockToken, lockTTL)
		if lockErr != nil {
			return computeAndCache()
		}
		if acquired {
			defer func() {
				relCtx, relCancel := context.WithTimeout(context.Background(), queryCacheRedisOpTimeout)
				defer relCancel()
				_, _ = rt.Redis.ReleaseLock(relCtx, lockKey, lockToken)
			}()
			if cached, ok := QueryCacheReadRaw[T](computeCtx, cacheKey); ok {
				cached.Version = ver
				return cached, nil
			}
			return computeAndCache()
		}

		if cached, ok := pollQueryCacheUntilReady[T](computeCtx, cacheKey); ok {
			cached.Version = ver
			return cached, nil
		}
		if err := computeCtx.Err(); err != nil {
			return QueryCacheResult[T]{}, err
		}
		return computeAndCache()
	})

	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return zero, res.Err
		}
		typed, ok := res.Val.(QueryCacheResult[T])
		if !ok {
			return zero, fmt.Errorf("query cache unexpected result type %T", res.Val)
		}
		return typed, nil
	}
}

func pollQueryCacheUntilReady[T any](ctx context.Context, cacheKey string) (QueryCacheResult[T], bool) {
	deadline := time.Now().Add(queryCacheLockPollMax)
	ticker := time.NewTicker(queryCacheLockPollStep)
	defer ticker.Stop()

	for {
		if res, ok := QueryCacheReadRaw[T](ctx, cacheKey); ok {
			return res, true
		}
		if time.Now().After(deadline) {
			return QueryCacheResult[T]{}, false
		}
		select {
		case <-ctx.Done():
			return QueryCacheResult[T]{}, false
		case <-ticker.C:
		}
	}
}

// QueryCacheReadRaw 直接读取并解压 Valkey 中的 gzip JSON 缓存信封，异常时 Fail-Open 返回 false。
func QueryCacheReadRaw[T any](ctx context.Context, key string) (QueryCacheResult[T], bool) {
	var zero QueryCacheResult[T]
	if strings.TrimSpace(key) == "" {
		return zero, false
	}
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return zero, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rCtx, cancel := context.WithTimeout(ctx, queryCacheRedisOpTimeout)
	defer cancel()

	raw, err := rt.Redis.Client().Get(rCtx, key).Bytes()
	if err != nil || len(raw) == 0 {
		return zero, false
	}

	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return zero, false
	}
	defer gr.Close()

	plain, err := io.ReadAll(gr)
	if err != nil {
		return zero, false
	}

	var env queryCacheEnvelope[T]
	if err := json.Unmarshal(plain, &env); err != nil {
		return zero, false
	}
	return QueryCacheResult[T]{
		Data:       env.Data,
		ComputedAt: env.ComputedAt,
		FromCache:  true,
	}, true
}

// QueryCacheWriteRaw 将数据封装为 gzip JSON 信封写入 Valkey；超过 maxBytes 时告警跳过，异常 Fail-Open。
func QueryCacheWriteRaw[T any](ctx context.Context, key string, ttl time.Duration, maxBytes int, data T) {
	queryCacheWriteEnvelope(ctx, key, ttl, maxBytes, queryCacheEnvelope[T]{
		ComputedAt: time.Now().UTC(),
		Data:       data,
	})
}

var errQueryCacheTooLarge = errors.New("query cache payload too large")

type limitedBufferWriter struct {
	buf   *bytes.Buffer
	limit int
}

func (w *limitedBufferWriter) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > w.limit {
		return 0, errQueryCacheTooLarge
	}
	return w.buf.Write(p)
}

func queryCacheWriteEnvelope[T any](ctx context.Context, key string, ttl time.Duration, maxBytes int, env queryCacheEnvelope[T]) {
	if strings.TrimSpace(key) == "" || ttl <= 0 {
		return
	}
	if maxBytes <= 0 {
		maxBytes = defaultQueryCacheMaxBytes
	}
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return
	}

	var buf bytes.Buffer
	lw := &limitedBufferWriter{buf: &buf, limit: maxBytes}
	gw, err := gzip.NewWriterLevel(lw, gzip.BestSpeed)
	if err != nil {
		return
	}
	encErr := json.NewEncoder(gw).Encode(env)
	closeErr := gw.Close()
	if errors.Is(encErr, errQueryCacheTooLarge) || errors.Is(closeErr, errQueryCacheTooLarge) {
		logger.Warn("[QueryCache] 压缩后缓存体积超限跳过写入: key=%s max=%d", key, maxBytes)
		return
	}
	if encErr != nil {
		logger.Warn("[QueryCache] 序列化缓存失败 (key=%s): %v", key, encErr)
		return
	}
	if closeErr != nil {
		return
	}

	if ctx == nil {
		ctx = context.Background()
	}
	wCtx, cancel := context.WithTimeout(ctx, queryCacheRedisOpTimeout)
	defer cancel()
	_ = rt.Redis.Client().Set(wCtx, key, buf.Bytes(), ttl).Err()
}

func flushPendingQueryCacheDomainBump(ctx context.Context, client redis.UniversalClient, domain string) error {
	queryCacheVerMu.Lock()
	entry, pending := queryCachePendingBump[domain]
	if !pending || entry.client != client || entry.inFlight {
		queryCacheVerMu.Unlock()
		return nil
	}
	entry.inFlight = true
	queryCachePendingBump[domain] = entry
	queryCacheVerMu.Unlock()

	versionKey := store.RedisKeyQueryCacheVer(domain)
	for {
		opCtx, cancel := context.WithTimeout(ctx, queryCacheRedisOpTimeout)
		err := client.Incr(opCtx, versionKey).Err()
		cancel()
		if err != nil {
			// The mutation already persisted. Keep the peer barrier independent of the caller's deadline.
			barrierCtx, barrierCancel := context.WithTimeout(context.WithoutCancel(ctx), queryCacheRedisOpTimeout)
			keys := []string{versionKey, store.RedisKeyQueryCacheBlockedVersion(domain)}
			if queryCacheBlockVersion.Run(barrierCtx, client, keys, queryCacheBlockedVersionTTL.Milliseconds()).Err() == nil {
				PublishInvalidate(barrierCtx, "qc:"+domain)
			}
			barrierCancel()
		}

		queryCacheVerMu.Lock()
		current, ok := queryCachePendingBump[domain]
		if err == nil {
			queryCacheVerRevision++
			delete(queryCacheVerCache, domain)
			if ok && current.client == client {
				if current.targetGen == entry.targetGen {
					delete(queryCachePendingBump, domain)
					queryCacheVerMu.Unlock()
					pubCtx, pubCancel := context.WithTimeout(context.Background(), queryCacheRedisOpTimeout)
					PublishInvalidate(pubCtx, "qc:"+domain)
					pubCancel()
					return nil
				}
				if ctx.Err() == nil {
					entry = current
					queryCacheVerMu.Unlock()
					continue
				}
				queryCacheVerMu.Unlock()
				// Keep inFlight=true while writing the peer barrier so no local flush deletes the pending entry first.
				barrierCtx, barrierCancel := context.WithTimeout(context.Background(), queryCacheRedisOpTimeout)
				keys := []string{versionKey, store.RedisKeyQueryCacheBlockedVersion(domain)}
				_ = queryCacheBlockVersion.Run(barrierCtx, client, keys, queryCacheBlockedVersionTTL.Milliseconds()).Err()
				PublishInvalidate(barrierCtx, "qc:"+domain)
				barrierCancel()
				queryCacheVerMu.Lock()
				if cur, stillPending := queryCachePendingBump[domain]; stillPending && cur.client == client {
					cur.inFlight = false
					queryCachePendingBump[domain] = cur
				}
				queryCacheVerMu.Unlock()
				return nil
			}
			queryCacheVerMu.Unlock()
			pubCtx, pubCancel := context.WithTimeout(context.Background(), queryCacheRedisOpTimeout)
			PublishInvalidate(pubCtx, "qc:"+domain)
			pubCancel()
			return nil
		}
		if ok && current.client == client {
			current.inFlight = false
			queryCachePendingBump[domain] = current
		}
		queryCacheVerMu.Unlock()
		return err
	}
}

func runQueryCacheBumpRetryLoop(ctx context.Context, client redis.UniversalClient) {
	ticker := time.NewTicker(queryCacheBumpRetryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			queryCacheVerMu.RLock()
			domains := make([]string, 0, len(queryCachePendingBump))
			for domain, pending := range queryCachePendingBump {
				if pending.client == client && !pending.inFlight {
					domains = append(domains, domain)
				}
			}
			queryCacheVerMu.RUnlock()
			for _, domain := range domains {
				_ = flushPendingQueryCacheDomainBump(ctx, client, domain)
			}
		}
	}
}

// QueryCacheDomainVersion returns an empty version when the cached domain cannot be read safely.
// Version "0" denotes the initial domain or the local-only mode.
func QueryCacheDomainVersion(ctx context.Context, domain string) string {
	d := strings.TrimSpace(domain)
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return "0"
	}
	client := rt.Redis.Client()
	queryCacheVerMu.RLock()
	revision := queryCacheVerRevision
	if pending := queryCachePendingBump[d]; pending.client == client {
		queryCacheVerMu.RUnlock()
		return ""
	}
	if entry, ok := queryCacheVerCache[d]; ok && entry.client == client && time.Now().Before(entry.expiresAt) {
		queryCacheVerMu.RUnlock()
		return entry.ver
	}
	queryCacheVerMu.RUnlock()

	if ctx == nil {
		ctx = context.Background()
	}
	opCtx, cancel := context.WithTimeout(ctx, queryCacheRedisOpTimeout)
	defer cancel()
	values, err := client.MGet(opCtx, store.RedisKeyQueryCacheVer(d), store.RedisKeyQueryCacheBlockedVersion(d)).Result()
	if err != nil || len(values) != 2 {
		return ""
	}

	version, _ := values[0].(string)
	if version = strings.TrimSpace(version); version == "" {
		version = "0"
	}
	if blocked, ok := values[1].(string); ok {
		blocked = strings.TrimSpace(blocked)
		if blocked == "" {
			blocked = "0"
		}
		if blocked == version {
			return ""
		}
	}
	queryCacheVerMu.Lock()
	defer queryCacheVerMu.Unlock()
	if revision != queryCacheVerRevision {
		return ""
	}
	queryCacheVerCache[d] = queryCacheDomainVerEntry{ver: version, client: client, expiresAt: time.Now().Add(queryCacheDomainVerLocalTTL)}
	return version
}

// BumpQueryCacheDomainVersion invalidates both the local version and the shared domain.
func BumpQueryCacheDomainVersion(ctx context.Context, domain string) {
	d := strings.TrimSpace(domain)
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		ClearQueryCacheDomainVersionLocal(d)
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client := rt.Redis.Client()
	queryCacheVerMu.Lock()
	queryCacheVerRevision++
	delete(queryCacheVerCache, d)
	entry := queryCachePendingBump[d]
	if entry.client != client {
		entry = queryCachePendingBumpEntry{client: client}
	}
	entry.targetGen = queryCacheVerRevision
	queryCachePendingBump[d] = entry
	queryCacheVerMu.Unlock()
	if err := flushPendingQueryCacheDomainBump(ctx, client, d); err != nil {
		logger.Warn("[QueryCache] 域版本递增待补偿 (domain=%s): %v", d, err)
	}
}

// ClearQueryCacheDomainVersionLocal invalidates soft versions after pub/sub notifications.
func ClearQueryCacheDomainVersionLocal(domain string) {
	d := strings.TrimSpace(domain)
	queryCacheVerMu.Lock()
	defer queryCacheVerMu.Unlock()
	queryCacheVerRevision++
	if d == "*" {
		clear(queryCacheVerCache)
		return
	}
	delete(queryCacheVerCache, d)
}

// AlignTimeWindowEnd 将 UTC 时间向下对齐到指定时间桶，提升共享缓存命中率。
func AlignTimeWindowEnd(now time.Time, bucket time.Duration) time.Time {
	if now.IsZero() {
		now = time.Now()
	}
	utc := now.UTC()
	if bucket <= 0 {
		return utc
	}
	return utc.Truncate(bucket)
}

// ParseNoCache 解析常见布尔强刷参数（"1" / "true" / "yes"，大小写不敏感）。
func ParseNoCache(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// HashQueryParts 对变长查询参数做长度前缀拼接并计算 SHA-1 十六进制摘要，避免空串与哨兵值碰撞。
func HashQueryParts(parts ...string) string {
	h := sha1.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s|", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}
