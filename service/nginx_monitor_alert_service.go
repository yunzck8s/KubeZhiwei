package service

import (
	"context"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service/pulsehub"
	"github.com/yunzck8s/KubeZhiwei/utils"
	"log"
	"math"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/alertmanager/template"
)

// NginxAlert 全局 SLA 与接口性能告警服务单例（供热重载唤醒与实时规则态势查询使用）
var NginxAlert *NginxMonitorAlertService

// burnRateRule Google SRE 多窗口多燃烧率规则（保留供历史 SLO 错误预算看板辅助计算复用）
type burnRateRule struct {
	name        string
	longWindow  time.Duration
	shortWindow time.Duration
	factor      float64
	severity    string
	speedDesc   string
}

// nginxBurnRateRules 标准 4 条规则（基于 30 天错误预算，供 SLO 看板辅助参考）
var nginxBurnRateRules = []burnRateRule{
	{"可用率快速燃烧", time.Hour, 5 * time.Minute, 14.4, "critical", "按此速度约 2 天烧光 30 天错误预算"},
	{"可用率持续燃烧", 6 * time.Hour, 30 * time.Minute, 6, "critical", "按此速度约 5 天烧光 30 天错误预算"},
	{"可用率缓慢燃烧", 24 * time.Hour, 2 * time.Hour, 3, "warning", "按此速度约 10 天烧光 30 天错误预算"},
	{"可用率预算损耗", 72 * time.Hour, 6 * time.Hour, 1, "warning", "持续贴线损耗 30 天错误预算"},
}

// SLARuleTriggerSample 单条 SLA 告警规则当前命中的异常对象样本（供前端看板态势展示）
type SLARuleTriggerSample struct {
	Target       string  `json:"target"`
	Service      string  `json:"service,omitempty"`
	CurrentValue float64 `json:"current_value"`
	Detail       string  `json:"detail"`
	ReleaseInfo  string  `json:"release_info,omitempty"`
}

// SLARulePosture 单条 SLA 告警规则的实时评估态势
type SLARulePosture struct {
	RuleID         string                 `json:"rule_id"`
	Name           string                 `json:"name"`
	Scope          string                 `json:"scope"`    // interface / service
	Category       string                 `json:"category"` // error_5xx / latency_p95 / slow_cancel / client_4xx
	Priority       string                 `json:"priority"` // P1 / P2 / P3
	Severity       string                 `json:"severity"` // critical / warning / info
	Enabled        bool                   `json:"enabled"`
	Threshold      float64                `json:"threshold"`
	ThresholdP1    float64                `json:"threshold_p1,omitempty"`
	WindowDesc     string                 `json:"window_desc"`
	EvaluatedCount int                    `json:"evaluated_count"`
	TriggeredCount int                    `json:"triggered_count"`
	Samples        []SLARuleTriggerSample `json:"samples"`
}

// SLAAlertEvalSummary SLA 告警规则实时评估总览。
type SLAAlertEvalSummary struct {
	AlertEnabled       bool             `json:"alert_enabled"`
	EvaluatedAt        string           `json:"evaluated_at"`
	EvalWindowMinutes  int              `json:"eval_window_minutes,omitempty"`
	ShortWindowMinutes int              `json:"short_window_minutes"`
	LongWindowMinutes  int              `json:"long_window_minutes"`
	YesterdayPadMins   int              `json:"yesterday_pad_minutes"`
	TotalTriggered     int              `json:"total_triggered"`
	Rules              []SLARulePosture `json:"rules"`
}

// SLAEvaluationInput 纯内存 SLA 告警规则评估输入快照（解耦 ClickHouse IO，便于完整单元测试覆盖）
type SLAEvaluationInput struct {
	Now              time.Time
	Settings         MonitorSLASettings
	ProjectName      string
	DomainFilter     string
	InterfaceWindows map[string]*InterfaceSLAWindow
	ServiceWindows   map[string]*ServiceSLAWindow
	InterfaceSeries  map[string]*InterfaceBucketSeries
	InterfaceYdayP95 map[string]float64
	PathAttributions map[string]ServiceAttribution
	ServiceSeries    map[string]*ServiceBucketSeries
	ServiceYdayP95   map[string]float64
	ReleaseChecker   *ReleaseChecker
	latencyMix       map[string]string // 仅保存通过双基线核验的服务及降级说明
}

// NginxMonitorAlertService Nginx 接口级与服务级 SLA 异常告警服务
type NginxMonitorAlertService struct {
	clickhouseService *ClickHouseService
	config            *config.AppConfig
	notifiers         map[string][]string
	enabledClients    []string
	settingsGetter    func() MonitorSLASettings
	resolver          *SLAServiceResolver
	releaseChecker    *ReleaseChecker

	stateMu   sync.Mutex
	wakeCh    chan struct{}
	runCancel context.CancelFunc
	runDone   chan struct{}

	evalMu               sync.Mutex
	seededFromPipe       bool
	sustainCounters      map[string]int // 连续满足周期计数（key: alertKey）
	resolveCycles        int            // 兼容 stabilizeFiring 入口；常规巡检由 settings.ResolveCycles 传入
	activeFiring         map[string]template.Alert
	missingCycles        map[string]int
	activeResolveTargets map[string]int
	recentResolved       map[string]slaFlapRecord
	mixStreak            map[string]int // 降为 P2 的连续原始 P1 轮数，按 P1 指纹接续
}

// NewNginxMonitorAlertService 创建服务实例
func NewNginxMonitorAlertService(clickhouseService *ClickHouseService, cfg *config.AppConfig, notifiers map[string][]string, enabledClients []string) *NginxMonitorAlertService {
	return &NginxMonitorAlertService{
		clickhouseService: clickhouseService,
		config:            cfg,
		notifiers:         notifiers,
		enabledClients:    enabledClients,
		settingsGetter: func() MonitorSLASettings {
			if clickhouseService != nil {
				return GlobalSLASettings().Get()
			}
			return DefaultMonitorSLASettings(cfg)
		},
		resolver:             GlobalSLAServiceResolver(),
		releaseChecker:       GlobalReleaseChecker(),
		wakeCh:               make(chan struct{}, 1),
		sustainCounters:      make(map[string]int),
		resolveCycles:        defaultNginxResolveCycles,
		activeFiring:         make(map[string]template.Alert),
		missingCycles:        make(map[string]int),
		activeResolveTargets: make(map[string]int),
		recentResolved:       make(map[string]slaFlapRecord),
	}
}

func (n *NginxMonitorAlertService) currentSettings() MonitorSLASettings {
	if n != nil && n.settingsGetter != nil {
		return n.settingsGetter()
	}
	if n != nil {
		return DefaultMonitorSLASettings(n.config)
	}
	return DefaultMonitorSLASettings(nil)
}

// Wake 在前端热更新 SLA 配置后唤醒后台巡检协程以即时同步检测周期与开关状态
func (n *NginxMonitorAlertService) Wake() {
	if n == nil {
		return
	}
	select {
	case n.wakeCh <- struct{}{}:
	default:
	}
}

// Start 启动服务（ClickHouse 就绪时常驻监听，支持前端热开关 alert_enabled）
func (n *NginxMonitorAlertService) Start() { n.StartWithContext(context.Background()) }

func (n *NginxMonitorAlertService) monitorLoop(ctx context.Context, done chan struct{}, unsub func()) {
	defer func() {
		if unsub != nil {
			unsub()
		}
		n.stateMu.Lock()
		n.runCancel = nil
		n.runDone = nil
		close(done)
		n.stateMu.Unlock()
	}()

	curInterval := n.effectiveCheckInterval(n.currentSettings())
	ticker := time.NewTicker(curInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			nextInterval := n.effectiveCheckInterval(n.currentSettings())
			if nextInterval != curInterval {
				curInterval = nextInterval
				ticker.Reset(curInterval)
			}
			n.checkAndAlert(ctx)
		case <-n.wakeCh:
			settings := n.currentSettings()
			nextInterval := n.effectiveCheckInterval(settings)
			if nextInterval != curInterval {
				curInterval = nextInterval
				ticker.Reset(curInterval)
			}
			if !settings.AlertEnabled {
				n.resetEvalState()
			}
		case <-ctx.Done():
			return
		}
	}
}

func (n *NginxMonitorAlertService) effectiveCheckInterval(settings MonitorSLASettings) time.Duration {
	sec := settings.CheckIntervalSeconds
	if sec < 10 {
		sec = 60
	}
	return time.Duration(sec) * time.Second
}

func (n *NginxMonitorAlertService) resetEvalState() {
	n.evalMu.Lock()
	defer n.evalMu.Unlock()
	n.seededFromPipe = true
	n.sustainCounters = make(map[string]int)
	n.activeFiring = make(map[string]template.Alert)
	n.missingCycles = make(map[string]int)
	n.activeResolveTargets = make(map[string]int)
	n.recentResolved = make(map[string]slaFlapRecord)
	n.mixStreak = nil
}

// entranceLabel 按入口类型区分内外网：内网直连 IP 访问（domain 列为 IP），外网走域名；空 domain 返回空串（未采集 $host 入口）
func entranceLabel(domain string) string {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return ""
	}
	host := domain
	if h, _, err := net.SplitHostPort(domain); err == nil {
		host = h
	}
	if net.ParseIP(host) != nil {
		return "internal"
	}
	return "external"
}

// scaleMinRequests 将基础窗口的最小请求数按窗长比例放大（保持同一 QPS 门槛）
func scaleMinRequests(base uint64, window, baseWindow time.Duration) uint64 {
	if window <= baseWindow {
		return base
	}
	return base * uint64(window/baseWindow)
}

// medianOf 计算样本中位数（样本数为偶数时取中间两值均值）
func medianOf(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 0 {
		return (sorted[mid-1] + sorted[mid]) / 2
	}
	return sorted[mid]
}

// burnRate 计算窗口燃烧率：窗口错误率 ÷ 允许错误率(1-SLO)
func burnRate(m *AggInterfaceMetrics, slo float64) float64 {
	maxErrRate := 1.0 - slo
	if m == nil || m.TotalRequests == 0 || maxErrRate <= 0 {
		return 0
	}
	errRate := float64(m.TotalRequests-m.SuccessRequests) / float64(m.TotalRequests)
	return errRate / maxErrRate
}

// quantileOf 从聚合指标中按分位数取值（单位：秒）
func quantileOf(m *AggInterfaceMetrics, quantile float64) (float64, bool) {
	switch quantile {
	case 0.50:
		return m.P50, true
	case 0.75:
		return m.P75, true
	case 0.95:
		return m.P95, true
	case 0.99:
		return m.P99, true
	}
	return 0, false
}

// stabilizeFiring 保留给既有恢复迟滞单测使用，统一委托至 reconcileCycleAlerts 状态机。
func (n *NginxMonitorAlertService) stabilizeFiring(current []template.Alert) []template.Alert {
	return n.reconcileCycleAlerts(current, 1, n.resolveCycles, time.Now())
}

func nearestRankQuantile(sorted []float64, q float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	idx := int(math.Ceil(q*float64(n))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}

type bucketFluctuationStats struct {
	CurrentP95   float64
	CurrentReqs  uint64
	HourMeanP95  float64
	HourBaseP95  float64
	YesterdayP95 float64
	VsHour       float64
	VsYesterday  float64
	Triggered    bool
	Evaluated    bool
}

// effectiveSLABucketWindow 统一对齐短窗、分桶槽位数与有效长窗跨度。
// 当 LongWindowMinutes 不能被 ShortWindowMinutes 整除时（如 60m / 7m = 8 桶），
// 将有效长窗对齐为 numSlots * effShort（56m），确保从 (now - effLong) 起算的第 numSlots-1 号桶
// 严格对应最新完结短窗 [now - effShort, now)，绝不丢弃末尾余数分钟的实时流量。
func effectiveSLABucketWindow(shortMins, longMins int) (effShort, numSlots, effLong int) {
	effShort = shortMins
	if effShort <= 0 {
		effShort = 1
	}
	effLong = longMins
	if effLong < effShort*2 {
		if effShort*2 > 60 {
			effLong = effShort * 2
		} else {
			effLong = 60
		}
	}
	numSlots = effLong / effShort
	if numSlots < 2 {
		numSlots = 2
	}
	effLong = numSlots * effShort
	return effShort, numSlots, effLong
}

// fluctMinCurrentP95Sec P95 波动规则的评估门槛：最新短窗 P95 低于 1s 的快接口/服务不参与波动评估（错误率规则不受限），避免 100ms 级接口在并发抖动下轻易超过百分比阈值。
const fluctMinCurrentP95Sec = 1.0

// evaluateBucketP95Fluctuation 评估最新完结短窗的 P95 响应延迟是否较「近长窗历史基准（均值与 P75 的较大值）」与「前一天同时段 P95」双双上涨超过阈值。
// 最新短窗 P95 < fluctMinCurrentP95Sec 时视为未评估；计算长窗基准时显式剔除最新短窗自身（idx < lastIdx），优先采用达到 shortMinReq 的有效样本桶，并以 max(均值, P75) 防止双峰业务误报。
func evaluateBucketP95Fluctuation(
	buckets []ShortBucketPoint,
	numSlots int,
	yesterdayP95 float64,
	hasYesterday bool,
	threshold float64,
	shortMinReq, longMinReq uint64,
	minDeltaMs float64,
) bucketFluctuationStats {
	if numSlots < 2 {
		return bucketFluctuationStats{}
	}
	lastIdx := int64(numSlots - 1)
	var (
		hasCur        bool
		cur           ShortBucketPoint
		longTotal     uint64
		qualPriorSum  float64
		qualPriorVals []float64
		anyPriorSum   float64
		anyPriorVals  []float64
	)
	for _, b := range buckets {
		if b.BucketIdx < 0 || b.BucketIdx > lastIdx {
			continue
		}
		longTotal += b.TotalRequests
		if b.BucketIdx == lastIdx {
			cur = b
			hasCur = true
		} else if b.TotalRequests > 0 && b.P95 > 0 {
			anyPriorSum += b.P95
			anyPriorVals = append(anyPriorVals, b.P95)
			if b.TotalRequests >= shortMinReq {
				qualPriorSum += b.P95
				qualPriorVals = append(qualPriorVals, b.P95)
			}
		}
	}
	priorSum, priorVals := qualPriorSum, qualPriorVals
	if len(priorVals) == 0 {
		priorSum, priorVals = anyPriorSum, anyPriorVals
	}
	if !hasCur || cur.TotalRequests < shortMinReq || cur.P95 < fluctMinCurrentP95Sec || longTotal < longMinReq || len(priorVals) == 0 || !hasYesterday || yesterdayP95 <= 0 {
		return bucketFluctuationStats{}
	}
	hourMean := priorSum / float64(len(priorVals))
	sortedPrior := append([]float64(nil), priorVals...)
	sort.Float64s(sortedPrior)
	hourBase := max(hourMean, nearestRankQuantile(sortedPrior, 0.75))
	if hourBase <= 0 {
		return bucketFluctuationStats{}
	}
	vsHour := (cur.P95 - hourBase) / hourBase
	vsYday := (cur.P95 - yesterdayP95) / yesterdayP95
	deltaHourMs := (cur.P95 - hourBase) * 1000
	deltaYdayMs := (cur.P95 - yesterdayP95) * 1000

	triggered := vsHour > threshold &&
		vsYday > threshold &&
		deltaHourMs >= minDeltaMs &&
		deltaYdayMs >= minDeltaMs

	return bucketFluctuationStats{
		CurrentP95:   cur.P95,
		CurrentReqs:  cur.TotalRequests,
		HourMeanP95:  hourMean,
		HourBaseP95:  hourBase,
		YesterdayP95: yesterdayP95,
		VsHour:       vsHour,
		VsYesterday:  vsYday,
		Triggered:    triggered,
		Evaluated:    true,
	}
}

func formatInterfaceAddr(domain, reqPath string) string {
	domain = strings.TrimSpace(domain)
	reqPath = strings.TrimSpace(reqPath)
	if domain == "" {
		return reqPath
	}
	if reqPath == "" {
		return domain
	}
	if strings.HasPrefix(reqPath, "/") {
		return domain + reqPath
	}
	return domain + "/" + reqPath
}

// fetchSLAEvaluationInput 从 ClickHouse 采集一次完整 v2 评估所需的接口与服务合并窗口快照
func (n *NginxMonitorAlertService) fetchSLAEvaluationInput(ctx context.Context, now time.Time, settings MonitorSLASettings, domainFilter string) (SLAEvaluationInput, error) {
	evalMins, longMins, minReqs := effectiveSLAv2Window(settings)

	evalDur := time.Duration(evalMins) * time.Minute
	longDur := time.Duration(longMins) * time.Minute
	curStart := now.Add(-evalDur)
	longStart := now.Add(-longDur)

	padDur := time.Duration(settings.YesterdayPadMinutes) * time.Minute
	ydayEnd := now.Add(-24 * time.Hour).Add(padDur)
	ydayStart := now.Add(-24*time.Hour - evalDur).Add(-padDur)

	var (
		wg             sync.WaitGroup
		mu             sync.Mutex
		firstErr       error
		ifaceWindows   map[string]*InterfaceSLAWindow
		ifaceYesterday map[string]float64
		statusDetails  map[string]SLAWindowStatusDetails
		ydayPaths      []string
	)

	wg.Add(4)
	go func() {
		defer wg.Done()
		s, err := n.clickhouseService.GetInterfaceSLAWindows(ctx, longStart, curStart, now, settings)
		mu.Lock()
		defer mu.Unlock()
		if err != nil && firstErr == nil {
			firstErr = err
			return
		}
		ifaceWindows = s
	}()
	go func() {
		defer wg.Done()
		details, err := n.clickhouseService.GetSLAWindowStatusDetails(ctx, curStart, now, settings)
		mu.Lock()
		defer mu.Unlock()
		if err != nil && firstErr == nil {
			firstErr = err
			return
		}
		statusDetails = details
	}()
	go func() {
		defer wg.Done()
		y, err := n.clickhouseService.GetInterfaceYesterdayP95(ctx, ydayStart, ydayEnd, minReqs, settings)
		mu.Lock()
		defer mu.Unlock()
		if err != nil && firstErr == nil {
			firstErr = err
			return
		}
		ifaceYesterday = y
	}()
	go func() {
		defer wg.Done()
		// 同步采集昨日同时段全部有流量的路径（不卡单接口 minRequests），确保含资源 ID 的 REST 路径也能正确归属进昨日服务级 P95 基准
		p, err := n.clickhouseService.listActivePaths(ctx, ydayStart, ydayEnd, domainFilter, 5000)
		mu.Lock()
		defer mu.Unlock()
		if err != nil && firstErr == nil {
			firstErr = err
			return
		}
		ydayPaths = p
	}()
	wg.Wait()
	if firstErr != nil {
		return SLAEvaluationInput{}, firstErr
	}

	uniquePaths := make([]string, 0, len(ifaceWindows)+len(ydayPaths))
	seenPaths := make(map[string]struct{}, len(ifaceWindows)+len(ydayPaths))
	addUniquePath := func(p string) {
		if p == "" {
			return
		}
		if _, exists := seenPaths[p]; !exists {
			seenPaths[p] = struct{}{}
			uniquePaths = append(uniquePaths, p)
		}
	}
	for _, s := range ifaceWindows {
		if s != nil {
			addUniquePath(s.Path)
		}
	}
	for k := range ifaceYesterday {
		if idx := strings.IndexByte(k, '|'); idx >= 0 && idx+1 < len(k) {
			addUniquePath(k[idx+1:])
		}
	}
	for _, p := range ydayPaths {
		addUniquePath(p)
	}

	resolver := n.resolver
	if resolver == nil {
		resolver = GlobalSLAServiceResolver()
	}
	pathAttrs := resolver.ResolvePaths(ctx, uniquePaths)
	pathToService := make(map[string]string, len(pathAttrs))
	for p, attr := range pathAttrs {
		if attr.Service != "" {
			pathToService[p] = attr.Service
		}
	}

	var (
		svcWindows   = map[string]*ServiceSLAWindow{}
		svcYesterday = map[string]float64{}
		ydayTotals   = map[string]uint64{}
	)
	if len(pathToService) > 0 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			s, err := n.clickhouseService.GetServiceSLAWindows(ctx, longStart, curStart, now, pathToService, settings)
			mu.Lock()
			defer mu.Unlock()
			if err != nil && firstErr == nil {
				firstErr = err
				return
			}
			svcWindows = s
		}()
		go func() {
			defer wg.Done()
			y, err := n.clickhouseService.serviceYesterdayP95(ctx, ydayStart, ydayEnd, minReqs, pathToService, settings, ydayTotals)
			mu.Lock()
			defer mu.Unlock()
			if err != nil && firstErr == nil {
				firstErr = err
				return
			}
			svcYesterday = y
		}()
		wg.Wait()
		if firstErr != nil {
			return SLAEvaluationInput{}, firstErr
		}
	}

	attachSLAWindowStatusDetails(ifaceWindows, svcWindows, pathToService, statusDetails)

	projectName := ProjectName()

	checker := n.releaseChecker
	if checker == nil {
		checker = GlobalReleaseChecker()
	}

	in := SLAEvaluationInput{
		Now:              now,
		Settings:         settings,
		ProjectName:      projectName,
		DomainFilter:     domainFilter,
		InterfaceWindows: ifaceWindows,
		ServiceWindows:   svcWindows,
		InterfaceYdayP95: ifaceYesterday,
		PathAttributions: pathAttrs,
		ServiceYdayP95:   svcYesterday,
		ReleaseChecker:   checker,
	}
	// 备用副本的手动刷新使用临时评估器，配置来自已初始化的 ClickHouse 服务。
	cfg := n.config
	if cfg == nil {
		cfg = n.clickhouseService.config
	}
	if domainFilter == "" && settings.LatencyEnabled && cfg.ShouldSendSLAAlert(SLAAlertSvcLatencyP2, "warning") &&
		cfg.ShouldSendSLAAlert(SLAAlertSvcLatencyP1, "critical") {
		in.latencyMix = n.clickhouseService.serviceLatencyMix(ctx, in, ydayTotals, longStart, curStart, ydayStart, ydayEnd)
		if len(in.latencyMix) > 0 && isHAAlertsFollower() {
			if cfg == nil || !filterFollowerLatencyMix(ctx, in) {
				in.latencyMix = nil
			}
		} else {
			n.keepPendingLatencyP1(in)
		}
	}
	return in, nil
}

// EvaluateCurrentRules 供 SLA 页面实时查看规则评估态势。
func (n *NginxMonitorAlertService) EvaluateCurrentRules(ctx context.Context, domain string) (*SLAAlertEvalSummary, error) {
	return n.evaluateCurrentRulesCached(ctx, domain)
}

func (n *NginxMonitorAlertService) checkAndAlert(runCtx context.Context) {
	if runCtx.Err() != nil {
		return
	}
	settings := n.currentSettings()
	if !settings.AlertEnabled {
		n.resetEvalState()
		return
	}

	ctx, cancel := context.WithTimeout(runCtx, 45*time.Second)
	defer cancel()

	// 窗口右边界左移 1 分钟完结桶，避开采集器尚未写齐的最新分钟桶导致的抖动
	now := time.Now().Truncate(time.Minute).Add(-time.Minute)
	in, err := n.fetchSLAEvaluationInput(ctx, now, settings, "")
	if err != nil {
		if runCtx.Err() == nil {
			log.Printf("评估 SLA 告警时遭遇 ClickHouse 查询错误: %v", err)
		}
		return
	}
	if ctx.Err() != nil {
		return
	}

	candidates, evalSummary := EvaluateSLASnapshot(ctx, in)
	publishSLAAlertEvalSummaryWithMeta(ctx, evalSummary, n.effectiveCheckInterval(settings), settings, n.clickhouseService.domainAllowlistSignature())
	if runCtx.Err() != nil {
		return
	}

	if n.config != nil {
		filtered := make([]template.Alert, 0, len(candidates))
		for _, a := range candidates {
			if n.config.ShouldSendSLAAlert(a.Labels["alertname"], a.Labels["severity"]) {
				filtered = append(filtered, a)
			}
		}
		candidates = filtered
	}

	n.evalMu.Lock()
	n.resolveCycles = settings.ResolveCycles
	if seeded := n.seedFromPipelineLocked(AlertPipe, settings.ResolveCycles); seeded > 0 {
		log.Printf("Nginx SLA 状态机已从告警管道预热 %d 条活跃告警", seeded)
	}
	n.carryLatencyMixCycles(in, candidates)
	alerts := n.reconcileCycleAlerts(candidates, settings.SustainCycles, settings.ResolveCycles, now)
	n.evalMu.Unlock()
	if runCtx.Err() != nil {
		return
	}
	direct := pulsehub.ForwardCycle(pulsehub.OriginNginx, alerts)
	if runCtx.Err() != nil {
		return
	}

	// 统一告警管道：静默 → 抑制（P1 抑制同接口 P2/P3，P2 抑制 P3）→ 去重/重复间隔/恢复通知（仅 P1/P2 触发 AI 诊断）
	if AlertPipe != nil {
		alerts = AlertPipe.ProcessCycle("nginx", alerts)
	}
	if len(alerts) == 0 {
		log.Println("Nginx SLA 告警检查完成，无需发送。")
		return
	}
	if !direct {
		log.Printf("Nginx SLA 检查：%d 条告警已转发 PulseHub，由 PulseHub 负责推送", len(alerts))
		return
	}

	firing, resolved := SplitAlertsByStatus(alerts)
	log.Printf("Nginx SLA 检查：发送 firing %d 条%s，resolved %d 条%s",
		len(firing), formatSLACycleAlertsBrief(firing, 8),
		len(resolved), formatSLACycleAlertsBrief(resolved, 8))

	if len(firing) > 0 {
		if ok := n.fanOut(runCtx, template.Data{Status: "firing", Alerts: firing}); !ok && AlertPipe != nil {
			AlertPipe.Rollback("nginx", firing)
		}
	}
	if len(resolved) > 0 {
		if ok := n.fanOut(runCtx, template.Data{Status: "resolved", Alerts: resolved}); !ok && AlertPipe != nil {
			AlertPipe.Rollback("nginx", resolved)
		}
	}
}

// fanOut 将一批告警扇出到所有启用的客户端；返回是否至少有一个渠道发送成功（或无需发送）
func (n *NginxMonitorAlertService) fanOut(ctx context.Context, data template.Data) bool {
	if ctx.Err() != nil {
		return false
	}
	var alertWg sync.WaitGroup
	var attempted int32
	var succeeded int32

	merged := n.notifiers
	if NotifyStore != nil {
		merged = NotifyStore.Merged()
	}
	for client, urls := range merged {
		if len(urls) == 0 {
			continue
		}

		for _, url := range urls {
			atomic.AddInt32(&attempted, 1)
			alertWg.Add(1)
			go func(client, url string) {
				defer alertWg.Done()
				if n.sendAlert(ctx, client, url, data) {
					atomic.AddInt32(&succeeded, 1)
				}
			}(client, url)
		}
	}
	alertWg.Wait()
	return atomic.LoadInt32(&attempted) == 0 || atomic.LoadInt32(&succeeded) > 0
}

func (n *NginxMonitorAlertService) sendAlert(ctx context.Context, client, webhookURL string, data template.Data) bool {
	if ctx.Err() != nil {
		return false
	}
	log.Printf("向 %s 发送 Nginx SLA 告警消息", client)

	// 复用企业微信的分包分发机制（安全绕过 4096 字节限制）
	if client == "wechat" {
		alertBatches := utils.SplitWeChatAlerts(data)
		batchSuccess := 0
		for i, batchData := range alertBatches {
			if ctx.Err() != nil {
				break
			}
			message := WeChatMessage{
				MsgType: "markdown",
				Markdown: MarkdownMessage{
					Content: utils.AlertFormatWechat(batchData),
				},
			}
			if err := SendAlertWithContext(ctx, client, webhookURL, message); err != nil {
				log.Printf("[%s] 发送 Nginx SLA 告警第 %d/%d 批失败: %v", client, i+1, len(alertBatches), err)
			} else {
				batchSuccess++
			}
		}
		return batchSuccess > 0
	}

	var message interface{}
	switch client {
	case "dingtalk":
		message = DingTalkMessage{
			MsgType: "markdown",
			Markdown: DingTalkMarkdown{
				Title: "Nginx SLA 告警",
				Text:  utils.AlertFormatDingtalk(data),
			},
		}
	case "feishu":
		message = FeishuMessage{
			MsgType: "text",
			Content: FeishuContent{
				Text: utils.AlertFormatFeishu(data),
			},
		}
	default:
		log.Printf("未知客户端类型: %s", client)
		return false
	}

	if err := SendAlertWithContext(ctx, client, webhookURL, message); err != nil {
		log.Printf("[%s] 发送 Nginx SLA 告警失败: %v", client, err)
		return false
	}
	return true
}
