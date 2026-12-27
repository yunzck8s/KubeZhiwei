package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

func init() {
	RegisterHACacheSyncStarter(StartHACacheSync)
	config.RegisterDumpConfigHooks(loadDumpConfigFromHA, saveDumpConfigToHA)
}

type haRegistry[T comparable] struct {
	mu    sync.RWMutex
	items map[T]struct{}
}

func newHARegistry[T comparable]() *haRegistry[T] {
	return &haRegistry[T]{items: make(map[T]struct{})}
}

func (r *haRegistry[T]) track(item T) {
	var zero T
	if item == zero {
		return
	}
	r.mu.Lock()
	r.items[item] = struct{}{}
	r.mu.Unlock()
}

func (r *haRegistry[T]) untrack(item T) {
	r.mu.Lock()
	delete(r.items, item)
	r.mu.Unlock()
}

func (r *haRegistry[T]) snapshot(extra ...T) []T {
	r.mu.RLock()
	out := make([]T, 0, len(r.items)+len(extra))
	seen := make(map[T]struct{}, len(r.items)+len(extra))
	for item := range r.items {
		out = append(out, item)
		seen[item] = struct{}{}
	}
	r.mu.RUnlock()
	var zero T
	for _, item := range extra {
		if item == zero {
			continue
		}
		if _, ok := seen[item]; !ok {
			out = append(out, item)
			seen[item] = struct{}{}
		}
	}
	return out
}

var (
	haHostRegistry          = newHARegistry[*HostStore]()
	haNotifierRegistry      = newHARegistry[*NotifierStore]()
	haLogViewsRegistry      = newHARegistry[*LogSavedViewsManager]()
	haAgentProviderRegistry = newHARegistry[*AgentProviderStore]()
	haAgentSidecarRegistry  = newHARegistry[*AgentSidecarSettingsStore]()
	haAgentSkillRegistry    = newHARegistry[*AgentSkillStore]()
)

func trackHANotifierStore(s *NotifierStore)      { haNotifierRegistry.track(s) }
func trackHALogViewsMgr(m *LogSavedViewsManager) { haLogViewsRegistry.track(m) }
func trackHAAgentProviderStore(s *AgentProviderStore)       { haAgentProviderRegistry.track(s) }
func trackHAAgentSidecarStore(s *AgentSidecarSettingsStore) { haAgentSidecarRegistry.track(s) }
func trackHAAgentSkillStore(s *AgentSkillStore)             { haAgentSkillRegistry.track(s) }

// UnregisterHA 注销 HostStore 实例（供测试清理使用）
func (s *HostStore) UnregisterHA() { haHostRegistry.untrack(s) }

// UnregisterHA 注销 NotifierStore 实例（供测试清理使用）
func (s *NotifierStore) UnregisterHA() { haNotifierRegistry.untrack(s) }

// UnregisterHA 注销 LogSavedViewsManager 实例（供测试清理使用）
func (m *LogSavedViewsManager) UnregisterHA() { haLogViewsRegistry.untrack(m) }

// UnregisterHA 注销 AgentProviderStore 实例（供测试清理使用）
func (s *AgentProviderStore) UnregisterHA() { haAgentProviderRegistry.untrack(s) }

// UnregisterHA 注销 AgentSidecarSettingsStore 实例（供测试清理使用）
func (s *AgentSidecarSettingsStore) UnregisterHA() { haAgentSidecarRegistry.untrack(s) }

// UnregisterHA 注销 AgentSkillStore 实例（供测试清理使用）
func (s *AgentSkillStore) UnregisterHA() { haAgentSkillRegistry.untrack(s) }

func invalidateAllAIConfigLocalCaches() {
	var provFallback *AgentProviderStore
	var sidecarFallback *AgentSidecarSettingsStore
	var skillFallback *AgentSkillStore
	if Agent != nil {
		provFallback = Agent.Providers
		sidecarFallback = Agent.SidecarSettings
		skillFallback = Agent.Skills
	}
	for _, ps := range haAgentProviderRegistry.snapshot(provFallback) {
		ps.InvalidateHACache()
	}
	for _, ss := range haAgentSidecarRegistry.snapshot(sidecarFallback) {
		ss.InvalidateHACache()
	}
	for _, sk := range haAgentSkillRegistry.snapshot(skillFallback) {
		sk.InvalidateHACache()
	}
}

func publishHAInvalidate(topic string) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || strings.TrimSpace(topic) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	PublishInvalidate(ctx, topic)
}

type haInvalidateEnvelope struct {
	Topic  string `json:"topic"`
	Sender string `json:"sender"`
}

type haOOMCancelEnvelope struct {
	DumpID string `json:"dump_id"`
	Sender string `json:"sender"`
}

// StartHACacheSync 启动 Redis Pub/Sub 跨副本缓存失效与 OOM 取消订阅协程（非阻塞）
func StartHACacheSync(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return
	}

	applyDumpConfigIfPresentInHA()
	selfPod := strings.TrimSpace(rt.PodName)

	pubsub := rt.Redis.Subscribe(ctx, store.RedisChannelInvalidate, store.RedisChannelOOMCancel)
	if pubsub != nil {
		subCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		for i := 0; i < 2; i++ {
			if _, err := pubsub.Receive(subCtx); err != nil {
				break
			}
		}
		cancel()
	}

	go runHACacheSyncLoop(ctx, rt, selfPod, pubsub)
	if client := rt.Redis.Client(); client != nil {
		go runQueryCacheBumpRetryLoop(ctx, client)
	}
}

func runHACacheSyncLoop(ctx context.Context, rt *HARuntime, selfPod string, pubsub *redis.PubSub) {
	defer func() {
		if pubsub != nil {
			_ = pubsub.Close()
		}
	}()

	for {
		if ctx.Err() != nil {
			return
		}
		if pubsub == nil {
			pubsub = rt.Redis.Subscribe(ctx, store.RedisChannelInvalidate, store.RedisChannelOOMCancel)
			if pubsub == nil {
				if !waitBackoffOrCancel(ctx, time.Second) {
					return
				}
				continue
			}
			subCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			for i := 0; i < 2; i++ {
				if _, err := pubsub.Receive(subCtx); err != nil {
					break
				}
			}
			cancel()
			invalidateAllAIConfigLocalCaches()
			ClearQueryCacheDomainVersionLocal("*")
			reloadHAHostsOnReconnect()
		}

		ch := pubsub.Channel()
	readLoop:
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					_ = pubsub.Close()
					pubsub = nil
					break readLoop
				}
				handleHAPubSubMessage(selfPod, msg)
			}
		}

		if !waitBackoffOrCancel(ctx, time.Second) {
			return
		}
	}
}

func waitBackoffOrCancel(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func handleHAPubSubMessage(selfPod string, msg *redis.Message) {
	if msg == nil {
		return
	}
	switch msg.Channel {
	case store.RedisChannelInvalidate:
		var env haInvalidateEnvelope
		if err := json.Unmarshal([]byte(msg.Payload), &env); err != nil {
			topic := strings.TrimSpace(msg.Payload)
			if topic != "" {
				dispatchHAInvalidate(topic)
			}
			return
		}
		if selfPod != "" && env.Sender == selfPod {
			return
		}
		if strings.TrimSpace(env.Topic) != "" {
			dispatchHAInvalidate(env.Topic)
		}
	case store.RedisChannelOOMCancel:
		dumpID := strings.TrimSpace(msg.Payload)
		var env haOOMCancelEnvelope
		if json.Unmarshal([]byte(msg.Payload), &env) == nil && env.DumpID != "" {
			if selfPod != "" && env.Sender == selfPod {
				return
			}
			dumpID = strings.TrimSpace(env.DumpID)
		}
		if dumpID != "" {
			cancelLocalOOMDumpFromHA(dumpID)
		}
	}
}

func dispatchHAInvalidate(topic string) {
	t := strings.TrimSpace(topic)
	switch {
	case t == "hosts":
		for _, hs := range haHostRegistry.snapshot(Hosts) {
			if err := hs.ReloadFromHA(); err != nil {
				logger.Warn("[HA] 热重载 hosts 失败: %v", err)
			}
		}
	case t == "notifiers":
		for _, ns := range haNotifierRegistry.snapshot(NotifyStore) {
			ns.ReloadFromHA()
		}
	case t == "silences":
		if err := ReloadAllSilenceStoresFromHA(); err != nil {
			logger.Warn("[HA] 热重载 silences 失败: %v", err)
		}
	case t == "log_views":
		for _, mgr := range haLogViewsRegistry.snapshot(logSavedViewsMgr) {
			if err := mgr.ReloadFromHA(); err != nil {
				logger.Warn("[HA] 热重载 log_views 失败: %v", err)
			}
		}
	case t == "apm_datasources":
		if err := ReloadAllApmDatasourceStoresFromHA(); err != nil {
			logger.Warn("[HA] 热重载 apm_datasources 失败: %v", err)
		}
	case t == "sla_settings":
		if err := ReloadAllSLASettingsFromHA(); err != nil {
			logger.Warn("[HA] 热重载 sla_settings 失败: %v", err)
		}
	case t == "monitor_slo":
		if err := reloadSLOConfigFromHA(); err != nil {
			logger.Warn("[HA] 热重载 monitor_slo 失败: %v", err)
		}
	case t == "dump_config":
		reloadDumpConfigFromHA()
	case strings.HasPrefix(t, "alert_resolve:"):
		handleHAAlertResolve(strings.TrimPrefix(t, "alert_resolve:"))
	case strings.HasPrefix(t, "qc:"):
		ClearQueryCacheDomainVersionLocal(strings.TrimPrefix(t, "qc:"))
	case t == "agent:providers", t == "agent_providers":
		var fallback *AgentProviderStore
		if Agent != nil {
			fallback = Agent.Providers
		}
		for _, ps := range haAgentProviderRegistry.snapshot(fallback) {
			ps.InvalidateHACache()
		}
	case t == "agent:sidecar", t == "agent_sidecar_settings":
		var fallback *AgentSidecarSettingsStore
		if Agent != nil {
			fallback = Agent.SidecarSettings
		}
		for _, ss := range haAgentSidecarRegistry.snapshot(fallback) {
			ss.InvalidateHACache()
		}
	case t == "agent:skills", t == "agent_skills":
		var fallback *AgentSkillStore
		if Agent != nil {
			fallback = Agent.Skills
		}
		for _, sk := range haAgentSkillRegistry.snapshot(fallback) {
			sk.InvalidateHACache()
		}
	}
}

// ===== DumpConfig HA KV 读写与跨副本重载 =====

func loadDumpConfigFromHA() (*config.DumpConfig, bool) {
	rt := GetHARuntime()
	if rt == nil || rt.KV == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entry, err := rt.KV.Get(ctx, store.PlatformKVKeyDumpConfig)
	if err != nil || entry == nil || strings.TrimSpace(entry.Value) == "" {
		return nil, false
	}
	var cfg config.DumpConfig
	if err := json.Unmarshal([]byte(entry.Value), &cfg); err != nil {
		logger.Warn("[HA] 解析 dump_config 失败: %v", err)
		return nil, false
	}
	if cfg.MinIO.SecretAccessKey != "" && rt.Cipher != nil {
		if plain, _, derr := rt.Cipher.DecryptCompat(cfg.MinIO.SecretAccessKey); derr == nil {
			cfg.MinIO.SecretAccessKey = plain
		}
	}
	return &cfg, true
}

func saveDumpConfigToHA(cfg *config.DumpConfig) {
	rt := GetHARuntime()
	if rt == nil || rt.KV == nil || cfg == nil {
		return
	}
	toSave := *cfg
	if toSave.MinIO.SecretAccessKey != "" && rt.Cipher != nil {
		if enc, err := rt.Cipher.EncryptIfPlain(toSave.MinIO.SecretAccessKey); err == nil {
			toSave.MinIO.SecretAccessKey = enc
		}
	}
	raw, err := json.MarshalIndent(toSave, "", "  ")
	if err != nil {
		logger.Warn("[HA] 序列化 dump_config 失败: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := rt.KV.Set(ctx, store.PlatformKVKeyDumpConfig, string(raw), "system"); err != nil {
		logger.Warn("[HA] 持久化 dump_config 到 KV 失败: %v", err)
		return
	}
	publishHAInvalidate("dump_config")
}

func applyDumpConfigIfPresentInHA() {
	if persisted, ok := loadDumpConfigFromHA(); ok && persisted != nil {
		config.ApplyDumpConfigFromStore(persisted)
	}
}

func reloadDumpConfigFromHA() {
	if persisted, ok := loadDumpConfigFromHA(); ok && persisted != nil {
		config.ApplyDumpConfigFromStore(persisted)
	} else if base := config.GetBaseDumpYamlConfig(); base != nil {
		config.InitDumpConfigFromYaml(base)
	}
	if err := InitMinIOService(); err != nil {
		logger.Warn("[HA] 重载 dump_config 后重建 MinIO 客户端失败: %v", err)
	}
}

// ===== SLO Config HA KV 读写与重载 =====

func readSLOConfigRaw() ([]byte, bool) {
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		entry, err := rt.KV.Get(ctx, store.PlatformKVKeyMonitorSLO)
		if err != nil || entry == nil || strings.TrimSpace(entry.Value) == "" {
			return nil, true
		}
		return []byte(entry.Value), true
	}
	if cmData, ok := readRuntimeStateFromConfigMap(nil, RuntimeStateKeyMonitorSLO); ok {
		return cmData, true
	}
	if fdata, err := os.ReadFile(monitorSLOFilePath); err == nil && len(fdata) > 0 {
		return fdata, false
	}
	return nil, false
}

func persistSLOConfigRaw(data []byte) error {
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := rt.KV.Set(ctx, store.PlatformKVKeyMonitorSLO, string(data), "system"); err != nil {
			return fmt.Errorf("持久化 SLO 配置失败: %w", err)
		}
		publishHAInvalidate("monitor_slo")
		return nil
	}
	_ = writeRuntimeStateToConfigMap(nil, RuntimeStateKeyMonitorSLO, data)
	tmp := monitorSLOFilePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err == nil {
		_ = os.Rename(tmp, monitorSLOFilePath)
	}
	return nil
}

func reloadSLOConfigFromHA() error {
	rt := GetHARuntime()
	if rt == nil || rt.KV == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entry, err := rt.KV.Get(ctx, store.PlatformKVKeyMonitorSLO)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			sloConfigMu.Lock()
			sloConfigLoaded = false
			sloConfigMu.Unlock()
			return nil
		}
		return err
	}
	if entry == nil || strings.TrimSpace(entry.Value) == "" {
		sloConfigMu.Lock()
		sloConfigLoaded = false
		sloConfigMu.Unlock()
		return nil
	}
	var persisted MonitorSLOConfig
	if err := json.Unmarshal([]byte(entry.Value), &persisted); err != nil {
		return err
	}
	sloConfigMu.Lock()
	ch := GetClickHouse()
	if ch != nil && ch.config != nil {
		if persisted.DefaultSLO >= 0.5 && persisted.DefaultSLO < 1.0 {
			ch.config.Monitor.DefaultSLO = persisted.DefaultSLO
		}
		nextDomains := make(map[string]float64, len(persisted.DomainSLOs))
		for k, v := range persisted.DomainSLOs {
			if k != "" && v >= 0.5 && v < 1.0 {
				nextDomains[k] = v
			}
		}
		ch.config.Monitor.DomainSLOs = nextDomains
		sloConfigLoaded = true
	} else {
		sloConfigLoaded = false
	}
	sloConfigMu.Unlock()
	return nil
}

// ===== PlatformAuditLog HA 读写 =====

func appendPlatformAuditToHA(entry PlatformAuditEntry) bool {
	if enqueuePlatformAudit(entry) {
		return true
	}
	return writePlatformAuditToDBSync(entry)
}

func auditPlatformToEntry(r store.AuditPlatformLog) PlatformAuditEntry {
	return PlatformAuditEntry{
		Ts:         r.Ts.UTC().Format(time.RFC3339),
		UserID:     r.UserID,
		Actor:      r.Actor,
		ClientIP:   r.ClientIP,
		Method:     r.Method,
		Path:       r.Path,
		Action:     r.Action,
		Cluster:    r.Cluster,
		Kind:       r.Kind,
		Namespace:  r.Namespace,
		Name:       r.Name,
		Status:     r.Status,
		DurationMs: r.DurationMs,
	}
}

func normalizeServiceAuditPage(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 50
	}
	return page, pageSize
}

func listPlatformAuditFromHA(userID string, filter store.AuditPlatformFilter) (int, []PlatformAuditEntry, bool) {
	rt := GetHARuntime()
	if rt == nil || rt.Audit == nil {
		return 0, nil, false
	}
	page, pageSize := normalizeServiceAuditPage(filter.Page, filter.PageSize)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	qFilter := filter
	qFilter.UserID = strings.TrimSpace(userID)
	qFilter.Page, qFilter.PageSize = page, pageSize
	rows, total, err := rt.Audit.ListPlatformLogs(ctx, qFilter)
	if err != nil {
		logger.Warn("[HA] 查询平台审计日志失败: %v", err)
		return 0, []PlatformAuditEntry{}, true
	}
	out := make([]PlatformAuditEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, auditPlatformToEntry(r))
	}
	return total, out, true
}
