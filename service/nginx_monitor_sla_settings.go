package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// DefaultWebSocketPaths 默认忽略的 WebSocket 路径通配符规则（与 status != 101 共同生效）
var DefaultWebSocketPaths = []string{
	"/ws",
	"*/ws/*",
	"*/websocket*",
	"/socket.io/*",
}

// DefaultLatencyExemptPaths 默认豁免延迟告警的路径通配符规则（大文件/流式传输接口；错误率规则照常评估）
var DefaultLatencyExemptPaths = []string{
	"*oss*",
	"*upload*",
	"*download*",
	"*export*",
}

// MonitorSLASettings 在线可热更新的 SLA 过滤、服务映射与告警阈值配置（v2 规则模型，兼容 v1 JSON 字段）。
// 持久化至 kubea-runtime-state ConfigMap（monitor_sla_settings.json）与本地 JSON 文件（HA 模式存 PG KV）。
type MonitorSLASettings struct {
	// 规则模型版本（v2 = 4 类合并窗口收敛规则）与总开关
	RuleSchemaVersion    int  `json:"rule_schema_version"`
	AlertEnabled         bool `json:"alert_enabled"`
	CheckIntervalSeconds int  `json:"check_interval_seconds"`

	// v2 评估窗口与最小样本门控
	EvalWindowMinutes   int    `json:"eval_window_minutes"`
	LongWindowMinutes   int    `json:"long_window_minutes"`
	YesterdayPadMinutes int    `json:"yesterday_pad_minutes"`
	MinRequests         uint64 `json:"min_requests"`
	SustainCycles       int    `json:"sustain_cycles"`
	ResolveCycles       int    `json:"resolve_cycles"`

	// 规则 1：5xx 服务端错误率（扣除 499 取消）
	Error5xxEnabled  bool    `json:"error_5xx_enabled"`
	Error5xxRateP2   float64 `json:"error_5xx_rate_p2"`
	Error5xxRateP1   float64 `json:"error_5xx_rate_p1"`
	Error5xxMinCount uint64  `json:"error_5xx_min_count"`

	// 规则 2：P95 响应延迟劣化（当前评估窗对比长窗基线与昨日同窗）
	LatencyEnabled     bool     `json:"latency_enabled"`
	LatencyIncreaseP2  float64  `json:"latency_increase_p2"`
	LatencyIncreaseP1  float64  `json:"latency_increase_p1"`
	LatencyMinP95Ms    float64  `json:"latency_min_p95_ms"`
	LatencyMinDeltaMs  float64  `json:"latency_min_delta_ms"`
	LatencyP1FloorMs   float64  `json:"latency_p1_floor_ms"`
	LatencyExemptPaths []string `json:"latency_exempt_paths"`

	// 规则 3：慢 499 客户端取消（P3）
	SlowCancelEnabled    bool    `json:"slow_cancel_enabled"`
	SlowCancelRateP3     float64 `json:"slow_cancel_rate_p3"`
	SlowCancelMinSeconds float64 `json:"slow_cancel_min_seconds"`
	SlowCancelMinCount   uint64  `json:"slow_cancel_min_count"`

	// 规则 4：客户端 4xx 异常（P3，默认忽略 404 与 499）
	Client4xxEnabled   bool    `json:"client_4xx_enabled"`
	Client4xxRateP3    float64 `json:"client_4xx_rate_p3"`
	Client4xxMinCount  uint64  `json:"client_4xx_min_count"`
	Client4xxIgnore404 bool    `json:"client_4xx_ignore_404"`

	// v1 兼容镜像字段（ValidateAndNormalize 自动同步，确保旧客户端/日志读取不中断）
	ShortWindowMinutes        int     `json:"short_window_minutes"`
	ShortWindowMinRequests    uint64  `json:"short_window_min_requests"`
	LongWindowMinRequests     uint64  `json:"long_window_min_requests"`
	FluctuationMinDeltaMs     float64 `json:"fluctuation_min_delta_ms"`
	InterfaceP99ErrorRateP3   float64 `json:"interface_p99_error_rate_p3"`
	InterfaceP95ErrorRateP2   float64 `json:"interface_p95_error_rate_p2"`
	InterfaceP95ErrorRateP1   float64 `json:"interface_p95_error_rate_p1"`
	InterfaceP95FluctuationP1 float64 `json:"interface_p95_fluctuation_p1"`
	ServiceP99ErrorRateP1     float64 `json:"service_p99_error_rate_p1"`
	ServiceP95FluctuationP1   float64 `json:"service_p95_fluctuation_p1"`
	OpsReleaseLookbackHours   int     `json:"ops_release_lookback_hours"`

	// WebSocket 与自定义路径忽略配置（全链路：看板、Top 排行、告警、单请求明细、定时巡检统一过滤）
	IgnoreWebSocket bool     `json:"ignore_websocket"`
	WebSocketPaths  []string `json:"websocket_paths"`
	IgnoredPaths    []string `json:"ignored_paths"`

	// 自定义 URL 前缀 -> 微服务映射（最高优先级，兜底网关自动发现）
	ServiceMappings []config.ServiceRouteMappingConfig `json:"service_mappings"`

	UpdatedAt          string `json:"updated_at,omitempty"`
	PersistenceWarning string `json:"persistence_warning,omitempty"`
}

var ErrSLASettingsPersistence = errors.New("SLA 配置持久化失败")

// DefaultMonitorSLASettings 基于静态配置（若提供）构造默认的 SLA v2 运行时配置
func DefaultMonitorSLASettings(cfg *config.AppConfig) MonitorSLASettings {
	out := MonitorSLASettings{
		RuleSchemaVersion:         2,
		AlertEnabled:              false,
		CheckIntervalSeconds:      60,
		EvalWindowMinutes:         10,
		LongWindowMinutes:         60,
		YesterdayPadMinutes:       15,
		MinRequests:               50,
		SustainCycles:             5,
		ResolveCycles:             5,
		Error5xxEnabled:           true,
		Error5xxRateP2:            0.01,
		Error5xxRateP1:            0.05,
		Error5xxMinCount:          5,
		LatencyEnabled:            true,
		LatencyIncreaseP2:         1.00,
		LatencyIncreaseP1:         2.00,
		LatencyMinP95Ms:           3000,
		LatencyMinDeltaMs:         2000,
		LatencyP1FloorMs:          10000,
		LatencyExemptPaths:        append([]string(nil), DefaultLatencyExemptPaths...),
		SlowCancelEnabled:         true,
		SlowCancelRateP3:          0.03,
		SlowCancelMinSeconds:      3.0,
		SlowCancelMinCount:        5,
		Client4xxEnabled:          true,
		Client4xxRateP3:           0.10,
		Client4xxMinCount:         10,
		Client4xxIgnore404:        true,
		ShortWindowMinutes:        10,
		ShortWindowMinRequests:    50,
		LongWindowMinRequests:     100,
		FluctuationMinDeltaMs:     2000,
		InterfaceP99ErrorRateP3:   0.01,
		InterfaceP95ErrorRateP2:   0.01,
		InterfaceP95ErrorRateP1:   0.05,
		InterfaceP95FluctuationP1: 2.00,
		ServiceP99ErrorRateP1:     0.05,
		ServiceP95FluctuationP1:   2.00,
		OpsReleaseLookbackHours:   24,
		IgnoreWebSocket:           true,
		WebSocketPaths:            append([]string(nil), DefaultWebSocketPaths...),
		IgnoredPaths:              []string{},
		ServiceMappings:           []config.ServiceRouteMappingConfig{},
	}
	if cfg == nil {
		return out
	}

	na := cfg.NginxAlert
	out.AlertEnabled = na.Enabled
	if na.CheckInterval > 0 {
		out.CheckIntervalSeconds = na.CheckInterval
	}
	if na.EvalWindowMinutes > 0 {
		out.EvalWindowMinutes = na.EvalWindowMinutes
		out.ShortWindowMinutes = na.EvalWindowMinutes
	}
	if minLong := max(15, out.EvalWindowMinutes*2); na.LongWindowMinutes >= minLong {
		out.LongWindowMinutes = na.LongWindowMinutes
	}
	if na.RuleSchemaVersion >= 2 {
		if na.YesterdayPadMinutes > 0 && na.YesterdayPadMinutes <= 30 {
			out.YesterdayPadMinutes = na.YesterdayPadMinutes
		}
		if na.MinRequests > 0 {
			out.MinRequests = na.MinRequests
			out.ShortWindowMinRequests = na.MinRequests
		}
		if na.LongWindowMinRequests > 0 {
			out.LongWindowMinRequests = na.LongWindowMinRequests
		}
		if na.SustainCycles > 0 {
			out.SustainCycles = na.SustainCycles
		}
		if na.ResolveCycles > 0 {
			out.ResolveCycles = na.ResolveCycles
		}
	}
	applyBoolPtr(&out.Error5xxEnabled, na.Error5xxEnabled)
	applyBoolPtr(&out.LatencyEnabled, na.LatencyEnabled)
	applyBoolPtr(&out.SlowCancelEnabled, na.SlowCancelEnabled)
	applyBoolPtr(&out.Client4xxEnabled, na.Client4xxEnabled)
	applyBoolPtr(&out.Client4xxIgnore404, na.Client4xxIgnore404)
	applyPosFloat(&out.Error5xxRateP2, na.Error5xxRateP2)
	applyPosFloat(&out.Error5xxRateP1, na.Error5xxRateP1)
	applyPosUint(&out.Error5xxMinCount, na.Error5xxMinCount)
	applyPosFloat(&out.LatencyIncreaseP2, na.LatencyIncreaseP2)
	applyPosFloat(&out.LatencyIncreaseP1, na.LatencyIncreaseP1)
	applyPosFloat(&out.LatencyMinP95Ms, na.LatencyMinP95Ms)
	applyPosFloat(&out.LatencyMinDeltaMs, na.LatencyMinDeltaMs)
	if na.LatencyP1FloorMs != nil {
		out.LatencyP1FloorMs = *na.LatencyP1FloorMs
	}
	applyPosFloat(&out.SlowCancelRateP3, na.SlowCancelRateP3)
	applyPosFloat(&out.SlowCancelMinSeconds, na.SlowCancelMinSeconds)
	applyPosUint(&out.SlowCancelMinCount, na.SlowCancelMinCount)
	applyPosFloat(&out.Client4xxRateP3, na.Client4xxRateP3)
	applyPosUint(&out.Client4xxMinCount, na.Client4xxMinCount)
	out.syncLegacyMirrors()

	applyBoolPtr(&out.IgnoreWebSocket, cfg.Monitor.IgnoreWebSocket)
	if len(cfg.Monitor.WebSocketPaths) > 0 {
		out.WebSocketPaths = normalizePatternList(cfg.Monitor.WebSocketPaths)
	}
	if len(cfg.Monitor.IgnoredPaths) > 0 {
		out.IgnoredPaths = normalizePatternList(cfg.Monitor.IgnoredPaths)
	}
	if len(cfg.Monitor.LatencyExemptPaths) > 0 {
		out.LatencyExemptPaths = normalizePatternList(cfg.Monitor.LatencyExemptPaths)
	}
	if len(cfg.Monitor.ServiceMappings) > 0 {
		out.ServiceMappings = normalizeServiceMappings(cfg.Monitor.ServiceMappings)
	}
	return out
}

func applyBoolPtr(dst *bool, src *bool) {
	if src != nil {
		*dst = *src
	}
}

func applyPosFloat(dst *float64, src float64) {
	if src > 0 {
		*dst = src
	}
}

func applyPosUint(dst *uint64, src uint64) {
	if src > 0 {
		*dst = src
	}
}

type slaSettingsSubscriber struct {
	id uint64
	fn func(MonitorSLASettings)
}

// SLASettingsManager 管理 SLA 配置的内存热缓存、本地 JSON 与 ConfigMap 双重持久化
type SLASettingsManager struct {
	mu            sync.RWMutex
	updateMu      sync.Mutex
	runtimeClient kubernetes.Interface
	loaded        bool
	filePath      string
	baseCfg       *config.AppConfig
	current       MonitorSLASettings
	nextSubID     uint64
	subscribers   []slaSettingsSubscriber
}

var (
	slaSettingsOnce sync.Once
	slaSettingsMgr  *SLASettingsManager
)

var (
	slaManagersMu sync.RWMutex
	slaManagers   = make(map[*SLASettingsManager]struct{})
)

func registerSLAManager(m *SLASettingsManager) {
	if m == nil {
		return
	}
	slaManagersMu.Lock()
	slaManagers[m] = struct{}{}
	slaManagersMu.Unlock()
}

// UnregisterHA 注销 SLA 配置管理器（供测试清理使用）
func (m *SLASettingsManager) UnregisterHA() {
	if m == nil {
		return
	}
	slaManagersMu.Lock()
	delete(slaManagers, m)
	slaManagersMu.Unlock()
}

// ReloadAllSLASettingsFromHA 从 MySQL KV 重载全部已注册 SLA 管理器并触发回调
func ReloadAllSLASettingsFromHA() error {
	_ = GlobalSLASettings()
	slaManagersMu.RLock()
	targets := make([]*SLASettingsManager, 0, len(slaManagers))
	for m := range slaManagers {
		targets = append(targets, m)
	}
	slaManagersMu.RUnlock()
	var firstErr error
	for _, m := range targets {
		if err := m.ReloadFromHA(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// NewSLASettingsManager 创建独立的配置管理器（便于测试隔离）
func NewSLASettingsManager(cfg *config.AppConfig, filePath string) *SLASettingsManager {
	if strings.TrimSpace(filePath) == "" {
		if cfg != nil && strings.TrimSpace(cfg.Monitor.SLASettingsFile) != "" {
			filePath = cfg.Monitor.SLASettingsFile
		} else {
			filePath = "./data/monitor_sla_settings.json"
		}
	}
	m := &SLASettingsManager{
		filePath: filePath,
		baseCfg:  cfg,
		current:  DefaultMonitorSLASettings(cfg),
	}
	registerSLAManager(m)
	return m
}

// SetRuntimeClient 注入 Kubernetes 客户端（供单测隔离 ConfigMap 读写）
func (m *SLASettingsManager) SetRuntimeClient(client kubernetes.Interface) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runtimeClient = client
}

// GlobalSLASettings 返回全局 SLA 配置管理器单例
func GlobalSLASettings() *SLASettingsManager {
	slaSettingsOnce.Do(func() {
		var base *config.AppConfig
		if ch := GetClickHouse(); ch != nil && ch.config != nil {
			base = ch.config
		}
		slaSettingsMgr = NewSLASettingsManager(base, "")
	})
	return slaSettingsMgr
}

// BindBaseConfig 在进程初始化阶段绑定静态 AppConfig 并触发首次加载
func (m *SLASettingsManager) BindBaseConfig(cfg *config.AppConfig) {
	if m == nil || cfg == nil {
		return
	}
	m.updateMu.Lock()
	m.mu.Lock()
	m.baseCfg = cfg
	if strings.TrimSpace(cfg.Monitor.SLASettingsFile) != "" {
		m.filePath = cfg.Monitor.SLASettingsFile
	}
	m.loaded = false
	m.current = DefaultMonitorSLASettings(cfg)
	m.mu.Unlock()
	m.updateMu.Unlock()
	_ = m.Get()
}

// BaseConfig 返回已绑定的静态全局配置（供 ClickHouse 未就绪时的 ReleaseChecker 等组件降级读取）
func (m *SLASettingsManager) BaseConfig() *config.AppConfig {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.baseCfg
}

// OnChange 注册配置热更新回调（用于通知告警循环与路由解析器刷新缓存），返回幂等退订函数。
func (m *SLASettingsManager) OnChange(fn func(MonitorSLASettings)) func() {
	if m == nil || fn == nil {
		return func() {}
	}
	m.mu.Lock()
	m.nextSubID++
	subID := m.nextSubID
	m.subscribers = append(m.subscribers, slaSettingsSubscriber{id: subID, fn: fn})
	m.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			for i, sub := range m.subscribers {
				if sub.id == subID {
					m.subscribers = slices.Delete(m.subscribers, i, i+1)
					break
				}
			}
		})
	}
}

func (m *SLASettingsManager) snapshotSubscribersLocked() []func(MonitorSLASettings) {
	if len(m.subscribers) == 0 {
		return nil
	}
	subs := make([]func(MonitorSLASettings), len(m.subscribers))
	for i, sub := range m.subscribers {
		subs[i] = sub.fn
	}
	return subs
}

func loadSLARawFromHA(rt *HARuntime) ([]byte, error) {
	if rt == nil || rt.KV == nil {
		return nil, errors.New("HA KV repo unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	entry, err := rt.KV.Get(ctx, store.PlatformKVKeyMonitorSLASettings)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if entry == nil {
		return nil, nil
	}
	return []byte(entry.Value), nil
}

// ReloadFromHA 从 MySQL KV 重新加载 SLA 配置并触发 OnChange 回调
func (m *SLASettingsManager) ReloadFromHA() error {
	if m == nil {
		return nil
	}
	rt := GetHARuntime()
	if rt == nil || rt.KV == nil {
		return nil
	}
	raw, err := loadSLARawFromHA(rt)
	if err != nil {
		return err
	}
	m.updateMu.Lock()
	m.mu.Lock()
	next := DefaultMonitorSLASettings(m.baseCfg)
	if len(raw) > 0 {
		decoded, err := decodeSLASettingsJSON(raw, m.baseCfg)
		if err != nil {
			m.mu.Unlock()
			m.updateMu.Unlock()
			return err
		}
		next = decoded
	}
	next.PersistenceWarning = ""
	m.loaded = true
	m.current = next.clone()
	subs := m.snapshotSubscribersLocked()
	snapshot := m.current.clone()
	m.mu.Unlock()
	m.updateMu.Unlock()

	for _, fn := range subs {
		fn(snapshot.clone())
	}
	return nil
}

func (m *SLASettingsManager) ensureLoaded(useConfigMap bool) {
	m.mu.RLock()
	if m.loaded {
		m.mu.RUnlock()
		return
	}
	m.mu.RUnlock()

	m.updateMu.Lock()
	defer m.updateMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loaded {
		return
	}
	m.loaded = true

	seed := DefaultMonitorSLASettings(m.baseCfg)
	if useConfigMap {
		if rt := GetHARuntime(); rt != nil && rt.KV != nil {
			raw, err := loadSLARawFromHA(rt)
			if err != nil {
				m.loaded = false
				seed.PersistenceWarning = "无法读取数据库中的 SLA 配置，当前使用默认配置"
				m.current = seed
				return
			}
			if len(raw) == 0 {
				m.current = seed
				return
			}
			merged, err := decodeSLASettingsJSON(raw, m.baseCfg)
			if err != nil {
				seed.PersistenceWarning = "已保存的 SLA 配置格式或参数错误，当前使用默认配置"
				m.current = seed
				return
			}
			merged.PersistenceWarning = ""
			m.current = merged
			return
		}
	}
	var raw []byte
	var fromCM bool
	var loadErr error
	defer func() {
		if loadErr != nil {
			m.loaded = false
		}
	}()
	if useConfigMap {
		if cmData, ok, err := m.readConfigMap(); err != nil {
			loadErr = err
		} else if ok {
			raw = cmData
			fromCM = true
		}
	}
	if len(raw) == 0 && strings.TrimSpace(m.filePath) != "" {
		if fdata, err := os.ReadFile(m.filePath); err == nil && len(fdata) > 0 {
			raw = fdata
		}
	}
	if len(raw) == 0 {
		if loadErr != nil {
			seed.PersistenceWarning = "无法读取集群中的 SLA 配置，当前使用默认配置；请确认集群连接和配置读取权限"
		}
		m.current = seed
		return
	}

	merged, err := decodeSLASettingsJSON(raw, m.baseCfg)
	if err != nil {
		seed.PersistenceWarning = "已保存的 SLA 配置格式或参数错误，当前使用默认配置"
		m.current = seed
		return
	}
	merged.PersistenceWarning = ""
	if useConfigMap {
		if loadErr != nil {
			merged.PersistenceWarning = "无法读取集群中的 SLA 配置，已从本地缓存恢复；集群持久化状态尚未确认"
		} else if !fromCM {
			if err := m.writeConfigMap(raw); err != nil {
				merged.PersistenceWarning = "已从本地缓存恢复 SLA 配置，但同步到集群失败；请检查配置保存权限"
			}
		} else if err := writeSLASettingsCache(m.filePath, raw); err != nil {
			merged.PersistenceWarning = slaCacheWarning
			log.Printf("从集群恢复 SLA 配置后更新本地缓存失败: %v", err)
		}
	}
	m.current = merged
}

// Get 获取当前生效的 SLA 配置副本
func (m *SLASettingsManager) Get() MonitorSLASettings {
	if m == nil {
		return DefaultMonitorSLASettings(nil)
	}
	m.ensureLoaded(true)
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.current.clone()
}

// GetLocal 仅使用本地文件（不触发集群 ConfigMap 查询，供纯单元测试使用）
func (m *SLASettingsManager) GetLocal() MonitorSLASettings {
	if m == nil {
		return DefaultMonitorSLASettings(nil)
	}
	m.ensureLoaded(false)
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.current.clone()
}

// Update 校验、保存并热生效新的 SLA 配置
func (m *SLASettingsManager) Update(next MonitorSLASettings) (MonitorSLASettings, error) {
	return m.updateInternal(next, true)
}

// UpdateLocal 仅写入本地文件并更新内存缓存（供纯单元测试使用）
func (m *SLASettingsManager) UpdateLocal(next MonitorSLASettings) (MonitorSLASettings, error) {
	return m.updateInternal(next, false)
}

func (m *SLASettingsManager) updateInternal(next MonitorSLASettings, syncConfigMap bool) (MonitorSLASettings, error) {
	if err := next.ValidateAndNormalize(); err != nil {
		return MonitorSLASettings{}, err
	}
	m.updateMu.Lock()
	next.UpdatedAt = time.Now().Format(time.RFC3339)
	next.PersistenceWarning = ""

	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		m.updateMu.Unlock()
		return MonitorSLASettings{}, err
	}
	if syncConfigMap {
		if rt := GetHARuntime(); rt != nil && rt.KV != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_, setErr := rt.KV.Set(ctx, store.PlatformKVKeyMonitorSLASettings, string(raw), "system")
			cancel()
			if setErr != nil {
				m.updateMu.Unlock()
				return MonitorSLASettings{}, fmt.Errorf("%w: %w", ErrSLASettingsPersistence, setErr)
			}
			m.mu.Lock()
			m.loaded = true
			m.current = next.clone()
			subs := m.snapshotSubscribersLocked()
			snapshot := m.current.clone()
			m.mu.Unlock()
			m.updateMu.Unlock()

			publishHAInvalidate("sla_settings")
			for _, fn := range subs {
				fn(snapshot.clone())
			}
			return snapshot, nil
		}
	}
	tempPath, cacheErr := prepareSLASettingsCache(m.filePath, raw)
	if tempPath != "" {
		defer os.Remove(tempPath)
	}
	if syncConfigMap {
		if err := m.writeConfigMap(raw); err != nil {
			m.updateMu.Unlock()
			return MonitorSLASettings{}, fmt.Errorf("%w: %w", ErrSLASettingsPersistence, err)
		}
	} else if cacheErr != nil {
		m.updateMu.Unlock()
		return MonitorSLASettings{}, fmt.Errorf("%w: 保存本地配置失败: %w", ErrSLASettingsPersistence, cacheErr)
	}
	if cacheErr == nil && tempPath != "" {
		cacheErr = os.Rename(tempPath, m.filePath)
	}
	if cacheErr != nil {
		if !syncConfigMap {
			m.updateMu.Unlock()
			return MonitorSLASettings{}, fmt.Errorf("%w: 更新本地配置失败: %w", ErrSLASettingsPersistence, cacheErr)
		}
		next.PersistenceWarning = slaCacheWarning
		log.Printf("SLA 配置已保存至集群，但更新本地缓存失败: %v", cacheErr)
	}

	m.mu.Lock()
	m.loaded = true
	m.current = next.clone()
	subs := m.snapshotSubscribersLocked()
	snapshot := m.current.clone()
	m.mu.Unlock()
	m.updateMu.Unlock()

	for _, fn := range subs {
		fn(snapshot.clone())
	}
	return snapshot, nil
}

const slaCacheWarning = "SLA 配置已保存至集群并生效，但本地缓存更新失败；重启后将从集群恢复"

func prepareSLASettingsCache(filePath string, raw []byte) (string, error) {
	if strings.TrimSpace(filePath) == "" {
		return "", nil
	}
	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".sla-settings-*.json")
	if err != nil {
		return "", err
	}
	tempPath := f.Name()
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tempPath)
		return "", err
	}
	return tempPath, nil
}

func writeSLASettingsCache(filePath string, raw []byte) error {
	tempPath, err := prepareSLASettingsCache(filePath, raw)
	if err != nil || tempPath == "" {
		return err
	}
	defer os.Remove(tempPath)
	return os.Rename(tempPath, filePath)
}

func (m *SLASettingsManager) resolveClient() (kubernetes.Interface, error) {
	if m.runtimeClient != nil {
		return m.runtimeClient, nil
	}
	cs, err := K8s.GetClient("")
	if err != nil {
		return nil, fmt.Errorf("集群客户端不可用: %w", err)
	}
	if cs == nil {
		return nil, errors.New("集群客户端不可用")
	}
	return cs, nil
}

func (m *SLASettingsManager) readConfigMap() ([]byte, bool, error) {
	client, err := m.resolveClient()
	if err != nil {
		return nil, false, fmt.Errorf("SLA ConfigMap %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ns := resolveRuntimeStateNamespace()
	cm, err := client.CoreV1().ConfigMaps(ns).Get(ctx, runtimeStateConfigMapName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	raw := strings.TrimSpace(cm.Data[RuntimeStateKeyMonitorSLASettings])
	return []byte(raw), raw != "", nil
}

func (m *SLASettingsManager) writeConfigMap(raw []byte) error {
	client, err := m.resolveClient()
	if err != nil {
		return fmt.Errorf("保存 SLA ConfigMap 失败: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ns := resolveRuntimeStateNamespace()
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		cms := client.CoreV1().ConfigMaps(ns)
		cm, err := cms.Get(ctx, runtimeStateConfigMapName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = cms.Create(ctx, &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: runtimeStateConfigMapName, Namespace: ns, Labels: map[string]string{"app.kubernetes.io/managed-by": "kubea"}},
				Data:       map[string]string{RuntimeStateKeyMonitorSLASettings: string(raw)},
			}, metav1.CreateOptions{})
		} else if err == nil {
			if cm.Data == nil {
				cm.Data = make(map[string]string)
			}
			cm.Data[RuntimeStateKeyMonitorSLASettings] = string(raw)
			_, err = cms.Update(ctx, cm, metav1.UpdateOptions{})
		}
		if err == nil {
			return nil
		}
		lastErr = err
		if !apierrors.IsConflict(err) && !apierrors.IsAlreadyExists(err) {
			break
		}
	}
	return fmt.Errorf("保存 SLA ConfigMap 失败: %w", lastErr)
}
