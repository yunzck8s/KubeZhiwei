package service

import (
	"context"
	"sync"
	"time"

	"github.com/wonderivan/logger"
)

const (
	hostProbeInterval    = 2 * time.Minute
	hostProbeMaxAge      = 5 * time.Minute
	hostProbeParallelism = 4
)

// 每个 Leader 任期立即检查一次。只读库失败时不使用缓存的地址和凭据发起连接。
func runHostRefresh(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := Hosts.ReloadFromHA(); err != nil {
			logger.Warn("主机资产重载失败，跳过本轮定时探测")
		} else if ctx.Err() == nil {
			refreshDueHosts(ctx, Hosts.ListHosts(), time.Now(), probeScheduledHost)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func resetHostProbe(h *HostAsset) {
	h.Status, h.LastCheckedAt, h.ErrorMsg = "unknown", "", ""
	h.SystemInfo, h.LatencyMs = HostSystemInfo{}, 0
}

func probeScheduledHost(ctx context.Context, queued HostAsset) (*HostAsset, error) {
	resolved, err := Hosts.ResolveHostAuth(queued.ID)
	if err != nil {
		return nil, err
	}
	h := resolved.Host
	if h.ID != queued.ID || h.Version != queued.Version || h.IP != queued.IP || h.Port != queued.Port || h.LastCheckedAt != queued.LastCheckedAt || h.Status == "auth_failed" || !h.HasSecret {
		return nil, nil
	}
	return HostSSH.probeResolved(ctx, resolved)
}

func refreshDueHosts(ctx context.Context, hosts []HostAsset, now time.Time, probe func(context.Context, HostAsset) (*HostAsset, error)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, hostProbeParallelism)
	defer wg.Wait()
	for _, h := range hosts {
		// 认证失败后暂停，避免反复尝试导致锁号。凭据修复后手动探测恢复。
		// 尊重导入时未勾选自动探测的选择，首次探测仍由用户触发。
		if h.ID == "" || !h.HasSecret || h.LastCheckedAt == "" || h.Status == "auth_failed" {
			continue
		}
		checked, err := time.Parse(time.RFC3339, h.LastCheckedAt)
		if err == nil && !checked.After(now) && now.Sub(checked) < hostProbeInterval {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		wg.Add(1)
		go func(asset HostAsset) {
			defer wg.Done()
			defer func() { <-slots }()
			if ctx.Err() != nil {
				return
			}
			if updated, err := probe(ctx, asset); err != nil && updated == nil && ctx.Err() == nil {
				logger.Warn("主机定时探测未能写回结果，host_id=%s", asset.ID)
			}
		}(h)
	}
}

func hostProbeFresh(checked, now time.Time) bool {
	return !checked.IsZero() && !checked.After(now) && now.Sub(checked) <= hostProbeMaxAge
}

// CurrentHostAssets 只处理脱敏列表副本。过期状态和失败前的水位不能作为当前观测返回。
func (s *HostStore) CurrentHostAssets() []HostAsset {
	return currentHostAssets(s.ListHosts(), time.Now())
}

func currentHostAssets(items []HostAsset, now time.Time) []HostAsset {
	for i := range items {
		h := &items[i]
		checked, _ := time.Parse(time.RFC3339, h.LastCheckedAt)
		if !hostProbeFresh(checked, now) {
			paused := h.Status == "auth_failed"
			h.Status, h.ErrorMsg = "unknown", ""
			if paused {
				h.ErrorMsg = "上次认证失败，已暂停自动采集，请修复凭据后手动探测"
			} else if h.LastCheckedAt != "" {
				h.ErrorMsg = "探测数据已过期或时间异常，请重新探测"
			}
		}
		if h.Status != "online" {
			h.LatencyMs = 0
			h.SystemInfo = HostSystemInfo{OSName: h.SystemInfo.OSName, Kernel: h.SystemInfo.Kernel, Arch: h.SystemInfo.Arch, Hostname: h.SystemInfo.Hostname}
		}
	}
	return items
}
