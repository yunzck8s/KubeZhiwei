package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

const (
	oomLockTTL         = 90 * time.Second
	oomLockWaitTimeout = 5 * time.Second
	oomRedisOpTimeout  = 2 * time.Second
	oomPendingTTL      = time.Hour

	oomQuarantineActiveWindow = 10 * time.Minute
	hookUIDDedupWindow        = 5 * time.Minute
	oomPendingDrainLuaScript  = `local v = redis.call("HGETALL", KEYS[1]); redis.call("DEL", KEYS[1]); return v`
)

var oomPendingDrainScript = redis.NewScript(oomPendingDrainLuaScript)

func isHAEnabled() bool {
	rt := GetHARuntime()
	return rt != nil && rt.HAEnabled
}

func oomDefaultCluster(cfg *config.LogOOMAutoDumpConfig) string {
	if cfg != nil && strings.TrimSpace(cfg.AutoTrigger.DefaultCluster) != "" {
		return strings.TrimSpace(cfg.AutoTrigger.DefaultCluster)
	}
	return "default"
}

func oomDeployKeyForEntry(pod *corev1.Pod, entry *OOMLogEntry) (ns, deploy string) {
	if pod != nil {
		ns = pod.Namespace
		if dn := extractPodDeploymentName(pod); dn != "" {
			deploy = dn
		} else {
			deploy = podAppName(pod)
		}
		if deploy == "" {
			deploy = pod.Name
		}
	}
	if entry != nil {
		if ns == "" {
			ns = entry.Namespace
		}
		if deploy == "" {
			deploy = strings.TrimSpace(entry.AppName)
		}
		if deploy == "" {
			deploy = entry.PodName
		}
	}
	if ns == "" {
		ns = "default"
	}
	if deploy == "" {
		deploy = "unknown"
	}
	return ns, deploy
}

func extractPodDeploymentName(pod *corev1.Pod) string {
	if pod == nil {
		return ""
	}
	for _, ref := range pod.OwnerReferences {
		if ref.Kind == "ReplicaSet" && ref.Name != "" {
			// 标准 ReplicaSet 命名 <deploy>-<pod-template-hash>
			if idx := strings.LastIndex(ref.Name, "-"); idx > 0 {
				return ref.Name[:idx]
			}
			return ref.Name
		}
		if ref.Name != "" {
			return ref.Name
		}
	}
	return ""
}

func (s *LogOOMAutoDumpService) acquireOOMDeployLock(ctx context.Context, pod *corev1.Pod, entry *OOMLogEntry) (func(), error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return func() {}, nil
	}
	ns, deploy := oomDeployKeyForEntry(pod, entry)
	key := store.RedisKeyOOMLock(oomDefaultCluster(s.config), ns, deploy)
	tok := uuid.NewString()
	deadline := time.Now().Add(oomLockWaitTimeout)
	for {
		cctx, cancel := context.WithTimeout(ctx, oomRedisOpTimeout)
		ok, err := rt.Redis.AcquireLock(cctx, key, tok, oomLockTTL)
		cancel()
		if err != nil {
			logger.Warn("Redis OOM 分布式锁操作失败（降级放行）: " + err.Error())
			return func() {}, nil
		}
		if ok {
			var once sync.Once
			return func() {
				once.Do(func() {
					rctx, rcancel := context.WithTimeout(context.Background(), oomRedisOpTimeout)
					_, _ = rt.Redis.ReleaseLock(rctx, key, tok)
					rcancel()
				})
			}, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil, fmt.Errorf("OOM 分布式锁竞争超时: %s/%s", ns, deploy)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// reconcileQuarantined 安全清理孤儿隔离 Pod：若 oom_dump_records 存在对应活跃记录（heartbeat_at > now-10m），
// 绝不删掉其他副本正在 dump 的隔离 Pod，防止误杀打断热抓包。
const oomStaleRecordTimeout = 90 * time.Second

func (s *LogOOMAutoDumpService) reconcileQuarantined() {
	s.ReconcileQuarantinedOnce(context.Background())
}

// ReconcileQuarantinedOnce 互斥并发保护下执行单轮隔离 Pod 对账清理（供服务启动及 Leader 周期维护循环调用）
func (s *LogOOMAutoDumpService) ReconcileQuarantinedOnce(ctx context.Context) {
	if s == nil {
		return
	}
	if !s.reconciling.CompareAndSwap(false, true) {
		return
	}
	defer s.reconciling.Store(false)

	client, err := K8s.GetClient(oomDefaultCluster(s.config))
	if err != nil {
		logger.Warn("清理遗留隔离Pod失败: 获取集群客户端失败: %v", err)
		return
	}
	var namespaces []string
	if s.config != nil {
		namespaces = s.config.Query.TargetNamespaces
	}
	s.sweepQuarantine(ctx, client, namespaces, K8s.Normalize(oomDefaultCluster(s.config)), time.Now())
}

func (s *LogOOMAutoDumpService) drainPendingRestarts() map[string]*OOMLogEntry {
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out := make(map[string]*OOMLogEntry)
		keys, err := rt.Redis.ScanKeys(ctx, "kubea:oom:pending:*", 100)
		if err != nil {
			logger.Warn("扫描 Redis OOM pendingRestarts 失败: " + err.Error())
		} else {
			for _, k := range keys {
				res, dErr := oomPendingDrainScript.Run(ctx, rt.Redis.Client(), []string{k}).Result()
				if dErr != nil {
					continue
				}
				arr, ok := res.([]interface{})
				if !ok {
					continue
				}
				for i := 0; i+1 < len(arr); i += 2 {
					field, _ := arr[i].(string)
					valStr, _ := arr[i+1].(string)
					var entry OOMLogEntry
					if field != "" && json.Unmarshal([]byte(valStr), &entry) == nil {
						out[field] = &entry
					}
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if len(s.pendingRestarts) == 0 {
		return nil
	}
	retry := s.pendingRestarts
	s.pendingRestarts = make(map[string]*OOMLogEntry)
	return retry
}

func (s *LogOOMAutoDumpService) putPendingRestart(key string, entry *OOMLogEntry) {
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil && entry != nil {
		ns, deploy := oomDeployKeyForEntry(nil, entry)
		rKey := store.RedisKeyOOMPending(oomDefaultCluster(s.config), ns, deploy)
		if raw, err := json.Marshal(entry); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), oomRedisOpTimeout)
			_ = rt.Redis.Client().HSet(ctx, rKey, key, string(raw)).Err()
			_ = rt.Redis.Client().Expire(ctx, rKey, oomPendingTTL).Err()
			cancel()
			return
		}
	}
	s.pendingMu.Lock()
	if s.pendingRestarts == nil {
		s.pendingRestarts = make(map[string]*OOMLogEntry)
	}
	s.pendingRestarts[key] = entry
	s.pendingMu.Unlock()
}

func (s *LogOOMAutoDumpService) deletePendingRestart(key string) {
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		ctx, cancel := context.WithTimeout(context.Background(), oomRedisOpTimeout)
		keys, err := rt.Redis.ScanKeys(ctx, "kubea:oom:pending:*", 100)
		if err == nil {
			for _, rk := range keys {
				_ = rt.Redis.Client().HDel(ctx, rk, key).Err()
			}
		}
		cancel()
	}
	s.pendingMu.Lock()
	delete(s.pendingRestarts, key)
	s.pendingMu.Unlock()
}

func (s *LogOOMAutoDumpService) claimHookPodUID(uid types.UID, now time.Time) bool {
	if uid == "" {
		return true
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		ctx, cancel := context.WithTimeout(context.Background(), oomRedisOpTimeout)
		ok, err := rt.Redis.AcquireLock(ctx, store.RedisKeyOOMHookSeen(string(uid)), hookClaimToken(now), hookUIDDedupWindow)
		cancel()
		if err == nil {
			return ok
		}
		logger.Warn("Redis OOM hookSeen 去重锁失败（回退本地）: " + err.Error())
	}
	s.hookSeenMu.Lock()
	defer s.hookSeenMu.Unlock()
	if s.hookSeen == nil {
		s.hookSeen = make(map[string]time.Time)
	}
	cutoff := now.Add(-hookUIDDedupWindow)
	for k, ts := range s.hookSeen {
		if ts.Before(cutoff) {
			delete(s.hookSeen, k)
		}
	}
	key := string(uid)
	if _, exists := s.hookSeen[key]; exists {
		return false
	}
	s.hookSeen[key] = now
	return true
}

func hookClaimToken(at time.Time) string {
	return currentPodName() + "/" + at.UTC().Format(time.RFC3339Nano)
}

func (s *LogOOMAutoDumpService) releaseHookClaim(uid types.UID, at time.Time) {
	if uid == "" {
		return
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		ctx, cancel := context.WithTimeout(context.Background(), oomRedisOpTimeout)
		defer cancel()
		if _, err := rt.Redis.ReleaseLock(ctx, store.RedisKeyOOMHookSeen(string(uid)), hookClaimToken(at)); err != nil {
			logger.Warn("释放 OOM 回调占用失败: %v", err)
		}
	}
	s.hookSeenMu.Lock()
	defer s.hookSeenMu.Unlock()
	if s.hookSeen[string(uid)].Equal(at) {
		delete(s.hookSeen, string(uid))
	}
}
