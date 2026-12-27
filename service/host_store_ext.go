package service

import (
	"fmt"
	"strings"
	"time"

	"github.com/wonderivan/logger"
)

const hostStoreHACacheTTL = 5 * time.Second

func mergeHostSysInfo(dst *HostSystemInfo, src HostSystemInfo) {
	if src.OSName != "" {
		dst.OSName = src.OSName
	}
	if src.Kernel != "" {
		dst.Kernel = src.Kernel
	}
	if src.Arch != "" {
		dst.Arch = src.Arch
	}
	if src.CPUCores > 0 {
		dst.CPUCores = src.CPUCores
	}
	if src.MemTotalBytes > 0 {
		dst.MemTotalBytes = src.MemTotalBytes
	}
}

// EnsureFreshHA 在 HA 模式下确保本地主机缓存不超过 TTL，防止跨副本写后缓存陈旧。
func (s *HostStore) EnsureFreshHA() {
	if s == nil {
		return
	}
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil {
		return
	}
	haHostRegistry.track(s)
	s.mu.RLock()
	fresh := s.haLoaded && !s.haLoadedAt.IsZero() && time.Since(s.haLoadedAt) < hostStoreHACacheTTL
	s.mu.RUnlock()
	if !fresh {
		if err := s.initFromHARepo(rt.Hosts); err != nil {
			logger.Warn("[HA] 刷新 HostStore 失败: %v", err)
		}
	}
}

// ListHostsFresh 在 HA 模式下主动从数据库同步最新主机列表，单机模式直接读取内存存储。
func (s *HostStore) ListHostsFresh() []HostAsset {
	if s == nil {
		return nil
	}
	if rt := GetHARuntime(); rt != nil && rt.Hosts != nil {
		if err := s.ReloadFromHA(); err != nil {
			logger.Warn("[HA] MCP list_hosts 实时刷新失败（回退本地缓存）: %v", err)
		}
	}
	return s.ListHosts()
}

func reloadHAHostsOnReconnect() {
	for _, hs := range haHostRegistry.snapshot(Hosts) {
		if err := hs.ReloadFromHA(); err != nil {
			logger.Warn("[HA] Pub/Sub 重连重载 hosts 失败: %v", err)
		}
	}
}

// LatestChangeSummary 返回当前主机总数与最近一次变更时间戳（用于判断续聊会话是否需刷新主机列表）。
func (s *HostStore) LatestChangeSummary() (int, time.Time) {
	if s == nil {
		return 0, time.Time{}
	}
	s.EnsureFreshHA()
	s.mu.RLock()
	defer s.mu.RUnlock()
	latest := s.lastMutatedAt
	for _, h := range s.data.Hosts {
		for _, raw := range []string{h.UpdatedAt, h.CreatedAt} {
			if t := parseHostTimestamp(raw); t.After(latest) {
				latest = t
			}
		}
	}
	return len(s.data.Hosts), latest
}

func parseHostTimestamp(raw string) time.Time {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return t
	}
	return time.Time{}
}

func hostsSliceChanged(prev, next []HostAsset) bool {
	if len(prev) != len(next) {
		return true
	}
	seen := make(map[string]string, len(prev))
	for _, h := range prev {
		seen[h.ID] = h.UpdatedAt
	}
	for _, h := range next {
		if prevUpdated, ok := seen[h.ID]; !ok || prevUpdated != h.UpdatedAt {
			return true
		}
	}
	return false
}

// CreateHostWithClone 创建主机；当 cloneFromHostID 非空且目标采用 inline 认证并留空密钥时，
// 在服务端内部安全复用源主机的加密凭据（全程零明文出网）。
func (s *HostStore) CreateHostWithClone(in HostAsset, cloneFromHostID string) (*HostAsset, error) {
	srcID := strings.TrimSpace(cloneFromHostID)
	if srcID != "" {
		isInline := in.AuthMode == "inline" || (strings.TrimSpace(in.AuthMode) == "" && strings.TrimSpace(in.CredentialID) == "")
		if isInline {
			resolved, err := s.ResolveHostAuth(srcID)
			if err != nil {
				return nil, fmt.Errorf("复制源主机凭据失败: %w", err)
			}
			in.AuthMode = "inline"
			if strings.TrimSpace(in.Username) == "" {
				in.Username = resolved.Username
			}
			if in.AuthType != "password" && in.AuthType != "private_key" {
				in.AuthType = resolved.AuthType
			}
			if in.AuthType == "password" && in.Password == "" {
				in.Password = resolved.Password
			}
			if in.AuthType == "private_key" && strings.TrimSpace(in.PrivateKey) == "" {
				in.PrivateKey = resolved.PrivateKey
				if in.Passphrase == "" {
					in.Passphrase = resolved.Passphrase
				}
			}
		}
	}
	return s.CreateHost(in)
}

func buildHostInventoryRefreshHint(sess *AgentSession, execScope *AgentExecutionScope) string {
	if sess == nil || strings.TrimSpace(sess.SdkSessionID) == "" || Hosts == nil {
		return ""
	}
	if execScope != nil && !execScope.IsSuperAdmin && !scopeAllowsMCPTool(execScope, "list_hosts") {
		return ""
	}
	count, latestHostAt := Hosts.LatestChangeSummary()
	if latestHostAt.IsZero() {
		return ""
	}
	sessLastAt := sess.UpdatedAtTime
	if sessLastAt.IsZero() {
		sessLastAt = parseHostTimestamp(sess.UpdatedAt)
	}
	if sessLastAt.IsZero() || !latestHostAt.After(sessLastAt) {
		return ""
	}
	return fmt.Sprintf("[平台实时状态提示] 平台主机资产在上一轮对话后有更新（当前共纳管 %d 台主机）。若本轮涉及主机查询或操作，请务必重新调用 list_hosts 获取最新主机清单，切勿沿用历史对话中旧的 list_hosts 结果。", count)
}
