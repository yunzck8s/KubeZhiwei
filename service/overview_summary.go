package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"golang.org/x/sync/singleflight"
)

// 总览大盘「态势带」聚合。
//
// 态势带的五格数字来自五个互不相干的模块，其中 SLA 一格最贵：ClickHouse
// GetOverview 会对 raw nginx_access 表发 4 个查询，含 30 天错误预算窗口的全量扫描。
// 由前端各自轮询意味着 ClickHouse 压力与看页人数成正比，因此在服务端做分项 TTL 缓存。
//
// 硬性要求：分项独立降级。任何一个数据源挂掉都不得让整个接口失败，
// 否则一个 ClickHouse 抖动就会让整块大盘白屏。失败的分项带 error/stale 返回，
// 由前端把该格渲染成「—」。
const (
	overviewTTLFast = 30 * time.Second // 内存读：告警 / OOM
	overviewTTLMid  = 60 * time.Second // 分项未登记 TTL 时的回退值
	overviewTTLSlow = 5 * time.Minute  // 重查询：SLA（ClickHouse）/ 备份（CR List）/ 集群元信息
	// 单次请求的总预算。超时的分项回退到上一次成功值并标记 stale，
	// 而不是让整个请求跟着慢查询一起挂住。
	overviewBudget             = 6 * time.Second
	overviewSectionWorkTimeout = 30 * time.Second
)

var overviewValkeySections = map[string]bool{
	"sla":  true,
	"meta": true,
}

type overviewValkeyPayload struct {
	Data  json.RawMessage `json:"data"`
	At    time.Time       `json:"at"`
	Stale bool            `json:"stale,omitempty"`
	Error string          `json:"error,omitempty"`
}

// SectionEnvelope 单个分项的取数结果。data 为 nil 表示从未成功取到过。
type SectionEnvelope struct {
	Data  any       `json:"data"`
	At    time.Time `json:"at"`
	Stale bool      `json:"stale,omitempty"`
	Error string    `json:"error,omitempty"`
}

// OverviewMeta 集群元信息（状态条）
type OverviewMeta struct {
	Cluster    string `json:"cluster"`
	K8sVersion string `json:"k8s_version"`
}

// OverviewAlerts 告警态势
type OverviewAlerts struct {
	Firing   int `json:"firing"`
	Critical int `json:"critical"`
	Silenced int `json:"silenced"`
}

// OverviewSLA 业务 SLA 态势（24h 窗口）
type OverviewSLA struct {
	Availability         float64 `json:"availability"`
	ErrorBudgetRemaining float64 `json:"error_budget_remaining"`
	BurnRate             float64 `json:"burn_rate"`
	LatencyP95           float64 `json:"latency_p95"`
	TotalRequests        uint64  `json:"total_requests"`
}

// OverviewBackup 备份态势
type OverviewBackup struct {
	LastSuccessAt   string `json:"last_success_at,omitempty"`
	FailedRecent    int    `json:"failed_recent"` // 最近 24h 内失败/部分失败的备份数
	PausedSchedules int    `json:"paused_schedules"`
	TotalSchedules  int    `json:"total_schedules"`
}

// OverviewOOM 自动 Dump 态势（累计计数器，非窗口值）
type OverviewOOM struct {
	Running   bool   `json:"running"`
	OOMFound  int64  `json:"oom_found"`
	Triggered int64  `json:"triggered"`
	LastOOMAt string `json:"last_oom_at,omitempty"`
}

type overviewCache struct {
	mu    sync.Mutex
	ttl   time.Duration
	data  any
	at    time.Time
	stale bool
	inErr string
}

// OverviewSummaryService 态势带聚合，分项 TTL 缓存
type OverviewSummaryService struct {
	sections map[string]*overviewCache
	order    []string
	ttls     map[string]time.Duration
	// 各分项取数函数；抽成字段是为了让「单项失败不影响其余分项」这条硬性要求可被测试
	computers        map[string]func() (any, error)
	clusterMu        sync.Mutex
	clusterSections  map[string]map[string]*overviewCache
	clusterComputers map[string]func(cluster string) (any, error)
	sfGroup          singleflight.Group
	workCtxObserver  func(ctx context.Context, cluster, section string)
}

// OverviewSummary 全局单例，由 main.go 在服务初始化完成后创建
var OverviewSummary = newOverviewSummaryService()

func newOverviewSummaryService() *OverviewSummaryService {
	s := &OverviewSummaryService{
		sections:        map[string]*overviewCache{},
		ttls:            map[string]time.Duration{},
		clusterSections: map[string]map[string]*overviewCache{},
		computers: map[string]func() (any, error){
			"meta":   computeOverviewMeta,
			"alerts": computeOverviewAlerts,
			"oom":    computeOverviewOOM,
			"sla":    computeOverviewSLA,
			"backup": computeOverviewBackup,
		},
		clusterComputers: map[string]func(cluster string) (any, error){
			"meta":   computeOverviewMetaForCluster,
			"alerts": func(string) (any, error) { return computeOverviewAlerts() },
			"oom":    func(string) (any, error) { return computeOverviewOOM() },
			"sla":    func(string) (any, error) { return computeOverviewSLA() },
			"backup": computeOverviewBackupForCluster,
		},
	}
	add := func(name string, ttl time.Duration) {
		s.sections[name] = &overviewCache{ttl: ttl}
		s.ttls[name] = ttl
		s.order = append(s.order, name)
	}
	add("meta", overviewTTLSlow)
	add("alerts", overviewTTLFast)
	add("oom", overviewTTLFast)
	add("sla", overviewTTLSlow)
	add("backup", overviewTTLSlow)
	return s
}

func (s *OverviewSummaryService) ensureClusterSections(cluster string) map[string]*overviewCache {
	s.clusterMu.Lock()
	defer s.clusterMu.Unlock()
	if m, ok := s.clusterSections[cluster]; ok {
		return m
	}
	m := make(map[string]*overviewCache, len(s.order))
	for _, name := range s.order {
		ttl := s.ttls[name]
		if ttl <= 0 {
			ttl = overviewTTLMid
		}
		m[name] = &overviewCache{ttl: ttl}
	}
	s.clusterSections[cluster] = m
	return m
}

// Summary 返回默认集群态势带全部分项。各分项独立取数、独立失败，整体不会因单点故障而失败。
func (s *OverviewSummaryService) Summary() map[string]SectionEnvelope {
	return s.SummaryContext(context.Background())
}

// SummaryContext 在调用方上下文内返回默认集群态势带；singleflight 后台构建使用 WithoutCancel 隔离取消。
func (s *OverviewSummaryService) SummaryContext(ctx context.Context) map[string]SectionEnvelope {
	clusterKey := K8s.Normalize("")
	return s.summaryWithSections(ctx, clusterKey, s.sections, func(name string) func() (any, error) {
		return s.computers[name]
	})
}

// SummaryForCluster 按目标集群返回态势带全部分项（空值或默认集群沿用默认缓存）。
func (s *OverviewSummaryService) SummaryForCluster(cluster string) map[string]SectionEnvelope {
	return s.SummaryForClusterContext(context.Background(), cluster)
}

// SummaryForClusterContext 按目标集群在调用方上下文内返回态势带全部分项。
func (s *OverviewSummaryService) SummaryForClusterContext(ctx context.Context, cluster string) map[string]SectionEnvelope {
	trimmed := strings.TrimSpace(cluster)
	if trimmed == "" || K8s.Normalize(trimmed) == K8s.Normalize("") {
		return s.SummaryContext(ctx)
	}
	norm := K8s.Normalize(trimmed)
	sections := s.ensureClusterSections(norm)
	return s.summaryWithSections(ctx, norm, sections, func(name string) func() (any, error) {
		if fn, ok := s.clusterComputers[name]; ok {
			return func() (any, error) { return fn(norm) }
		}
		return s.computers[name]
	})
}

func (s *OverviewSummaryService) summaryWithSections(
	ctx context.Context,
	clusterKey string,
	sections map[string]*overviewCache,
	resolveFn func(name string) func() (any, error),
) map[string]SectionEnvelope {
	if ctx == nil {
		ctx = context.Background()
	}
	var wg sync.WaitGroup
	for _, name := range s.order {
		secName := name
		c := sections[secName]
		if c.fresh() {
			continue
		}
		fn := resolveFn(secName)
		sfKey := clusterKey + "|" + secName
		wg.Add(1)
		go func(secName, sfKey string, c *overviewCache, fn func() (any, error)) {
			defer wg.Done()
			ch := s.sfGroup.DoChan(sfKey, func() (any, error) {
				workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), overviewSectionWorkTimeout)
				defer cancel()
				if s.workCtxObserver != nil {
					s.workCtxObserver(workCtx, clusterKey, secName)
				}
				s.refreshSection(workCtx, clusterKey, secName, c, fn)
				return nil, nil
			})
			select {
			case <-ctx.Done():
			case <-ch:
			}
		}(secName, sfKey, c, fn)
	}

	// 超预算的分项不再等待：拿它上一次的成功值（标记 stale）先把页面点亮。
	// 底层计算通过 context.WithoutCancel 独立完成并回填本地缓存与 Valkey。
	waitWithBudgetOrCtx(ctx, &wg, overviewBudget)

	out := make(map[string]SectionEnvelope, len(s.order))
	for _, name := range s.order {
		out[name] = sections[name].snapshot()
	}
	return out
}

func (s *OverviewSummaryService) refreshSection(
	workCtx context.Context,
	clusterKey string,
	secName string,
	c *overviewCache,
	fn func() (any, error),
) {
	if c.fresh() {
		return
	}
	if overviewValkeySections[secName] {
		if val, at, stale, errMsg, ok := readOverviewSectionFromValkey(workCtx, clusterKey, secName); ok {
			c.applyCached(val, at, stale, errMsg)
			return
		}
	}

	var (
		val     any
		callErr error
	)
	func() {
		defer func() {
			// 单个检测器 panic 不得掀翻整个大盘
			if r := recover(); r != nil {
				callErr = fmt.Errorf("取数异常: %v", r)
			}
		}()
		val, callErr = fn()
	}()
	if callErr != nil {
		c.fail(callErr.Error())
		return
	}
	now := time.Now().UTC()
	c.succeedAt(val, now)
	if overviewValkeySections[secName] {
		writeOverviewSectionToValkey(workCtx, clusterKey, secName, c.ttl, val, now)
	}
}

func readOverviewSectionFromValkey(ctx context.Context, clusterKey, secName string) (any, time.Time, bool, string, bool) {
	key := store.RedisKeyK8sOverviewSection(clusterKey, secName)
	res, ok := QueryCacheReadRaw[overviewValkeyPayload](ctx, key)
	if !ok {
		return nil, time.Time{}, false, "", false
	}
	val, decoded := decodeOverviewSectionData(secName, res.Data.Data)
	if !decoded {
		return nil, time.Time{}, false, "", false
	}
	at := res.Data.At
	if at.IsZero() {
		at = res.ComputedAt
	}
	return val, at, res.Data.Stale, res.Data.Error, true
}

func writeOverviewSectionToValkey(ctx context.Context, clusterKey, secName string, ttl time.Duration, val any, at time.Time) {
	if ttl <= 0 || val == nil {
		return
	}
	raw, err := json.Marshal(val)
	if err != nil {
		return
	}
	key := store.RedisKeyK8sOverviewSection(clusterKey, secName)
	QueryCacheWriteRaw(ctx, key, ttl, defaultQueryCacheMaxBytes, overviewValkeyPayload{
		Data:  raw,
		At:    at,
		Stale: false,
	})
}

func decodeOverviewSectionData(secName string, raw json.RawMessage) (any, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false
	}
	switch secName {
	case "meta":
		var v OverviewMeta
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, false
		}
		return v, true
	case "sla":
		var v OverviewSLA
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, false
		}
		return v, true
	default:
		return nil, false
	}
}

func waitWithBudget(wg *sync.WaitGroup, budget time.Duration) {
	waitWithBudgetOrCtx(context.Background(), wg, budget)
}

func waitWithBudgetOrCtx(ctx context.Context, wg *sync.WaitGroup, budget time.Duration) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-ctx.Done():
	}
}

func (c *overviewCache) fresh() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data != nil && !c.stale && time.Since(c.at) < c.ttl
}

func (c *overviewCache) succeed(v any) {
	c.succeedAt(v, time.Now())
}

func (c *overviewCache) succeedAt(v any, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data, c.at, c.stale, c.inErr = v, at, false, ""
}

func (c *overviewCache) applyCached(v any, at time.Time, stale bool, errMsg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data, c.at, c.stale, c.inErr = v, at, stale, errMsg
}

func (c *overviewCache) fail(msg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inErr = msg
}

func (c *overviewCache) snapshot() SectionEnvelope {
	c.mu.Lock()
	defer c.mu.Unlock()
	return SectionEnvelope{
		Data:  c.data,
		At:    c.at,
		Stale: c.stale || (c.inErr != "" && c.data != nil),
		Error: c.inErr,
	}
}

// ---- 各分项取数 ----

func computeOverviewMeta() (any, error) {
	return computeOverviewMetaForCluster("")
}

func computeOverviewMetaForCluster(cluster string) (any, error) {
	norm := K8s.Normalize(strings.TrimSpace(cluster))
	_, gitVersion, err := FetchClusterVersion(norm)
	if err != nil {
		return nil, err
	}
	return OverviewMeta{Cluster: norm, K8sVersion: gitVersion}, nil
}

func computeOverviewAlerts() (any, error) {
	if AlertPipe == nil {
		return nil, fmt.Errorf("告警管道未启用")
	}
	out := OverviewAlerts{}
	for _, a := range AlertPipe.ActiveAlerts() {
		switch a.Status {
		case "firing":
			out.Firing++
			if a.Labels["severity"] == "critical" {
				out.Critical++
			}
		case "silenced":
			out.Silenced++
		}
	}
	return out, nil
}

func computeOverviewOOM() (any, error) {
	if LogOOMAutoDump == nil {
		return nil, fmt.Errorf("自动 Dump 未启用")
	}
	stats := LogOOMAutoDump.GetStats()
	status := LogOOMAutoDump.GetStatus()
	out := OverviewOOM{Running: status["status"] == "running"}
	out.OOMFound = toInt64(stats["total_oom_found"])
	out.Triggered = toInt64(stats["total_triggered"])
	if v, ok := stats["last_oom_time"].(string); ok {
		out.LastOOMAt = v
	}
	return out, nil
}

func computeOverviewSLA() (any, error) {
	ch := GetClickHouse()
	if ch == nil {
		return nil, fmt.Errorf("ClickHouse 连接未建立")
	}
	m, err := ch.GetOverview("", "", "24h")
	if err != nil {
		return nil, err
	}
	return OverviewSLA{
		Availability:         m.Availability * 100,
		ErrorBudgetRemaining: m.ErrorBudgetRemaining * 100,
		BurnRate:             m.BurnRate,
		LatencyP95:           m.LatencyP95 * 1000,
		TotalRequests:        m.TotalRequests,
	}, nil
}

func computeOverviewBackup() (any, error) {
	return computeOverviewBackupForCluster("")
}

func computeOverviewBackupForCluster(cluster string) (any, error) {
	dyn, err := Velero.GetDyn(K8s.Normalize(strings.TrimSpace(cluster)))
	if err != nil {
		return nil, err
	}
	schedules, err := Velero.ListSchedules(dyn)
	if err != nil {
		return nil, err
	}
	backups, err := Velero.ListBackups(dyn, "")
	if err != nil {
		return nil, err
	}

	out := OverviewBackup{TotalSchedules: len(schedules)}
	for _, s := range schedules {
		if s.Paused {
			out.PausedSchedules++
		}
	}
	// 最近一次成功备份 + 24h 内的失败数
	cutoff := time.Now().Add(-24 * time.Hour)
	var successes []string
	for _, b := range backups {
		switch b.Phase {
		case "Completed":
			if b.CompletedAt != "" {
				successes = append(successes, b.CompletedAt)
			}
		case "Failed", "PartiallyFailed":
			if t, err := time.Parse(time.RFC3339, b.CreatedAt); err == nil && t.After(cutoff) {
				out.FailedRecent++
			}
		}
	}
	if len(successes) > 0 {
		sort.Strings(successes) // RFC3339 字典序即时间序
		out.LastSuccessAt = successes[len(successes)-1]
	}
	return out, nil
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return 0
}
