package service

import (
	"context"
	"log"
	"time"
)

// resolverStaleLimit 完整快照在持续降级时最多沿用的时长，超过后接受降级结果。
const resolverStaleLimit = 30 * time.Minute

// getOrRefreshSnapshot 返回缓存快照，过期时重建。调用方取消造成的结果不写缓存，
// 残缺结果不覆盖上一份完整快照。
func (r *SLAServiceResolver) getOrRefreshSnapshot(ctx context.Context, settings MonitorSLASettings) *resolverSnapshot {
	r.mu.RLock()
	if r.snap != nil && time.Since(r.snap.fetchedAt) < r.cacheTTL {
		s := r.snap
		r.mu.RUnlock()
		return s
	}
	generation := r.generation
	r.mu.RUnlock()

	snap := r.buildSnapshot(ctx, settings)
	r.mu.Lock()
	defer r.mu.Unlock()
	if generation != r.generation {
		return snap // 设置已变更，本次结果只给当前调用方
	}
	if ctx.Err() != nil {
		if r.snap != nil {
			return r.snap
		}
		return snap
	}
	if snap.degraded && r.snap != nil && !r.snap.degraded && time.Since(r.snap.builtAt) < resolverStaleLimit {
		kept := *r.snap
		kept.fetchedAt = snap.fetchedAt // 一个 TTL 后再重试，避免故障期间逐次重建
		r.snap = &kept
		return r.snap
	}
	r.snap = snap
	return snap
}

// ListResolvedServices 返回只读拷贝后的 Nacos 已注册服务列表及服务到 Deployment 映射。
// ctx 只限制本次等待：快照构建脱离调用方的取消与截止时间（buildSnapshot 自带上限），
// 等不到时返回上一份快照。
func (r *SLAServiceResolver) ListResolvedServices(ctx context.Context) ([]string, map[string]ResolvedDeployment) {
	if r == nil {
		return nil, nil
	}
	settings := r.settingsGetter()
	done := make(chan *resolverSnapshot, 1)
	go func() {
		var built *resolverSnapshot
		defer func() {
			// 脱离请求 goroutine 后 gin.Recovery 覆盖不到这里
			if p := recover(); p != nil {
				log.Printf("[SLAServiceResolver] 构建服务快照 panic: %v", p)
			}
			done <- built
		}()
		built = r.getOrRefreshSnapshot(context.WithoutCancel(ctx), settings)
	}()

	var snap *resolverSnapshot
	select {
	case snap = <-done:
	case <-ctx.Done():
		r.mu.RLock()
		snap = r.snap
		r.mu.RUnlock()
	}
	if snap == nil {
		return nil, nil
	}
	svcs := make([]string, len(snap.nacosServices))
	copy(svcs, snap.nacosServices)
	deps := make(map[string]ResolvedDeployment, len(snap.deployments))
	for k, v := range snap.deployments {
		cp := v
		if len(v.PodIPs) > 0 {
			cp.PodIPs = append([]string(nil), v.PodIPs...)
		}
		deps[k] = cp
	}
	return svcs, deps
}
