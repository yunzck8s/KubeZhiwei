package service

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

const (
	pprofDeltaLuaChunkSize = 256
	pprofDeltaRedisTimeout = 2 * time.Second
)

// pprofDeltaScript 在单个 Redis Hash 键上原子比较并更新累积型 pprof 基线：
// 返回值 < 0 表示首次观测或计数器重置/未增长（调用方应跳过）；>= 0 表示本次增量值。
var pprofDeltaScript = redis.NewScript(`
local key = KEYS[1]
local ttlMs = tonumber(ARGV[1])
local count = math.floor((#ARGV - 1) / 2)
local res = {}
for i = 1, count do
	local field = ARGV[1 + i]
	local val = tonumber(ARGV[1 + count + i])
	local prevStr = redis.call("HGET", key, field)
	redis.call("HSET", key, field, tostring(val))
	if not prevStr then
		res[i] = -1
	else
		local prev = tonumber(prevStr)
		if prev == nil or val <= prev then
			res[i] = -1
		else
			res[i] = val - prev
		end
	end
end
redis.call("PEXPIRE", key, ttlMs)
return res
`)

// computeProfileDeltas 计算一组累积型样本的增量值；HA 启用 Redis 时跨副本共享基线（TTL 15m），
// 未启用 Redis 或 Redis 异常时回退本地内存表保证采集不断流。
func (ing *ApmProfileIngester) computeProfileDeltas(
	ctx context.Context,
	cls, svc, instKey, normType string,
	hashes []uint64,
	vals []int64,
	now time.Time,
) []int64 {
	if len(hashes) == 0 || len(hashes) != len(vals) {
		return nil
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		out, err := resolvePprofDeltasRedis(ctx, rt.Redis, cls, svc, instKey, normType, hashes, vals, deltaCacheTTL)
		if err == nil {
			return out
		}
		logger.Warn("APM pprof Redis delta 基线读取失败，回退本地基线: " + err.Error())
	}
	return ing.computeLocalProfileDeltas(cls, svc, instKey, normType, hashes, vals, now)
}

func resolvePprofDeltasRedis(
	ctx context.Context,
	rdb *store.RedisStore,
	cls, svc, instKey, normType string,
	hashes []uint64,
	vals []int64,
	ttl time.Duration,
) ([]int64, error) {
	if rdb == nil || len(hashes) == 0 {
		return nil, fmt.Errorf("redis unavailable")
	}
	if ttl <= 0 {
		ttl = deltaCacheTTL
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key := store.RedisKeyApmPprofDelta(cls, svc, normType)
	ttlMs := ttl.Milliseconds()
	if ttlMs <= 0 {
		ttlMs = (15 * time.Minute).Milliseconds()
	}
	out := make([]int64, len(hashes))
	for start := 0; start < len(hashes); start += pprofDeltaLuaChunkSize {
		end := start + pprofDeltaLuaChunkSize
		if end > len(hashes) {
			end = len(hashes)
		}
		n := end - start
		args := make([]any, 1+2*n)
		args[0] = ttlMs
		for i := 0; i < n; i++ {
			args[1+i] = fmt.Sprintf("%s:%016x", instKey, hashes[start+i])
			args[1+n+i] = strconv.FormatInt(vals[start+i], 10)
		}
		cctx, cancel := context.WithTimeout(ctx, pprofDeltaRedisTimeout)
		raw, err := pprofDeltaScript.Run(cctx, rdb.Client(), []string{key}, args...).Result()
		cancel()
		if err != nil {
			return nil, err
		}
		arr, ok := raw.([]interface{})
		if !ok || len(arr) != n {
			return nil, fmt.Errorf("unexpected redis delta script result len=%d", len(arr))
		}
		for i, elem := range arr {
			out[start+i] = redisToInt64(elem)
		}
	}
	return out, nil
}

func (ing *ApmProfileIngester) computeLocalProfileDeltas(
	cls, svc, instKey, normType string,
	hashes []uint64,
	vals []int64,
	now time.Time,
) []int64 {
	out := make([]int64, len(hashes))
	ing.mu.Lock()
	defer ing.mu.Unlock()
	ing.evictExpiredDeltasLocked(now)
	for i, hash := range hashes {
		val := vals[i]
		dk := deltaStateKey{
			cluster:     cls,
			serviceName: svc,
			instanceKey: instKey,
			profileType: normType,
			stackHash:   hash,
		}
		prev, hasPrev := ing.deltas[dk]
		ing.deltas[dk] = deltaStateVal{prevValue: val, updatedAt: now}
		if !hasPrev || val <= prev.prevValue {
			out[i] = -1
			continue
		}
		out[i] = val - prev.prevValue
	}
	return out
}

func redisToInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		if err == nil {
			return n
		}
		return -1
	default:
		return -1
	}
}

func (ing *ApmProfileIngester) evictExpiredDeltasLocked(now time.Time) {
	if len(ing.deltas) <= deltaCacheMaxEntries {
		return
	}
	for k, v := range ing.deltas {
		if now.Sub(v.updatedAt) > deltaCacheTTL {
			delete(ing.deltas, k)
		}
	}
	if len(ing.deltas) > deltaCacheMaxEntries {
		// 硬上限兜底清理最旧一半防止 OOM
		removed := 0
		target := len(ing.deltas) - deltaCacheMaxEntries/2
		for k := range ing.deltas {
			delete(ing.deltas, k)
			removed++
			if removed >= target {
				break
			}
		}
	}
}
