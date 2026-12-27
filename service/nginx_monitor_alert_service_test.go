package service

import (
	"context"
	"github.com/yunzck8s/KubeZhiwei/config"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/prometheus/alertmanager/template"
)

func TestEntranceLabel(t *testing.T) {
	cases := []struct {
		domain string
		want   string
	}{
		{"", ""},
		{"   ", ""},
		{"192.168.1.10", "internal"},
		{"192.168.1.10:8080", "internal"},
		{"10.0.0.1", "internal"},
		{"example.com", "external"},
		{"api.example.com:443", "external"},
		{"bubua12.com", "external"},
	}
	for _, c := range cases {
		if got := entranceLabel(c.domain); got != c.want {
			t.Errorf("entranceLabel(%q) = %q, 期望 %q", c.domain, got, c.want)
		}
	}
}

func TestScaleMinRequests(t *testing.T) {
	base := 5 * time.Minute
	cases := []struct {
		window time.Duration
		want   uint64
	}{
		{5 * time.Minute, 30},   // 短窗不缩小
		{time.Minute, 30},       // 小于基础窗保持不变
		{time.Hour, 360},        // 1h = 12 × 5m
		{6 * time.Hour, 2160},   // 6h
		{72 * time.Hour, 25920}, // 3d
	}
	for _, c := range cases {
		if got := scaleMinRequests(30, c.window, base); got != c.want {
			t.Errorf("scaleMinRequests(30, %s) = %d, 期望 %d", c.window, got, c.want)
		}
	}
}

func TestMedianOf(t *testing.T) {
	cases := []struct {
		values []float64
		want   float64
	}{
		{nil, 0},
		{[]float64{1}, 1},
		{[]float64{3, 1, 2}, 2},
		{[]float64{4, 1, 3, 2}, 2.5},
		// 单日异常值被中位数排除
		{[]float64{0.1, 0.1, 0.1, 9.9, 0.1, 0.1, 0.1}, 0.1},
	}
	for _, c := range cases {
		if got := medianOf(c.values); got != c.want {
			t.Errorf("medianOf(%v) = %v, 期望 %v", c.values, got, c.want)
		}
	}
}

func TestBurnRate(t *testing.T) {
	// SLO 99%：允许错误率 1%
	m := &AggInterfaceMetrics{TotalRequests: 1000, SuccessRequests: 856}
	// 错误率 14.4% ÷ 1% = 14.4
	if got := burnRate(m, 0.99); got < 14.39 || got > 14.41 {
		t.Errorf("burnRate = %v, 期望 ≈14.4", got)
	}
	// 零错误 → 燃烧率 0
	healthy := &AggInterfaceMetrics{TotalRequests: 1000, SuccessRequests: 1000}
	if got := burnRate(healthy, 0.99); got != 0 {
		t.Errorf("无错误时燃烧率应为 0，得到 %v", got)
	}
	// SLO=1 防除零
	if got := burnRate(m, 1.0); got != 0 {
		t.Errorf("SLO=1 时应返回 0（跳过），得到 %v", got)
	}
	// 无请求
	if got := burnRate(&AggInterfaceMetrics{}, 0.99); got != 0 {
		t.Errorf("无请求时燃烧率应为 0，得到 %v", got)
	}
}

func TestQuantileOf(t *testing.T) {
	m := &AggInterfaceMetrics{P50: 0.1, P75: 0.2, P95: 0.5, P99: 1.2}
	for _, c := range []struct {
		q    float64
		want float64
		ok   bool
	}{
		{0.50, 0.1, true},
		{0.75, 0.2, true},
		{0.95, 0.5, true},
		{0.99, 1.2, true},
		{0.90, 0, false}, // 不支持的分位数
	} {
		got, ok := quantileOf(m, c.q)
		if got != c.want || ok != c.ok {
			t.Errorf("quantileOf(%v) = (%v,%v), 期望 (%v,%v)", c.q, got, ok, c.want, c.ok)
		}
	}
}

// 恢复迟滞防抖：单轮因请求量跌破 min_requests 门槛而短暂缺席时不立即判定恢复，连续 2 轮未触发才恢复
func TestStabilizeFiringPreventsSingleCycleFlap(t *testing.T) {
	svc := NewNginxMonitorAlertService(nil, nil, nil, nil)
	svc.resolveCycles = 2
	a := mkAlert(map[string]string{
		"alertname":  "P99 响应延迟超标",
		"severity":   "critical",
		"instance":   "api.example.com",
		"path":       "/api/order",
		"alert_type": "nginx_performance",
	})

	// 第 1 轮：触发异常
	if got := svc.stabilizeFiring([]template.Alert{a}); len(got) != 1 {
		t.Fatalf("第 1 轮应返回 1 条 firing，得到 %d", len(got))
	}

	// 第 2 轮：短暂缺席 1 轮（如请求数 29 < min_requests 30）→ 仍保持 firing，不误判恢复
	if got := svc.stabilizeFiring(nil); len(got) != 1 {
		t.Fatalf("单轮短暂缺席应保持 firing 防抖，得到 %d", len(got))
	}

	// 第 3 轮：异常仍在 → 恢复计数归零，继续保持
	if got := svc.stabilizeFiring([]template.Alert{a}); len(got) != 1 {
		t.Fatalf("第 3 轮异常重现应继续保持，得到 %d", len(got))
	}

	// 第 4、5 轮：连续 2 轮正常 → 真正解除 firing，触发 resolved
	if got := svc.stabilizeFiring(nil); len(got) != 1 {
		t.Fatalf("第 4 轮（首轮正常）应等待确认，得到 %d", len(got))
	}
	if got := svc.stabilizeFiring(nil); len(got) != 0 {
		t.Fatalf("连续 2 轮正常后应解除 firing，得到 %d", len(got))
	}
}

func TestEvaluateBurnRateWindowGatesOnMinRequests(t *testing.T) {
	rule := nginxBurnRateRules[0] // 1h/5m, factor 14.4
	baseWindow := 5 * time.Minute
	baseMinReq := uint64(30) // 1h minLong = 360, 5m minShort = 30

	// 1. 燃烧率高但样本不足（如 1h 仅 10 次请求、2 次失败）→ 不应误触发 Triggered
	lowSampleLong := &AggInterfaceMetrics{TotalRequests: 10, SuccessRequests: 8}
	lowSampleShort := &AggInterfaceMetrics{TotalRequests: 5, SuccessRequests: 4}
	w1 := evaluateBurnRateWindow(rule, lowSampleLong, lowSampleShort, 0.999, baseMinReq, baseWindow)
	if w1.Triggered {
		t.Fatalf("低流量样本 (< min_requests=%d) 不应将燃烧率窗口标为 Triggered: %+v", w1.MinRequests, w1)
	}
	if w1.MinRequests != 360 {
		t.Fatalf("1h 长窗最小样本应按比例放大为 360，得到 %d", w1.MinRequests)
	}

	// 2. 样本充足且长短窗燃烧率均 >= 14.4 → Triggered = true
	highSampleLong := &AggInterfaceMetrics{TotalRequests: 1000, SuccessRequests: 980} // 2% err / 0.1% budget = 20x
	highSampleShort := &AggInterfaceMetrics{TotalRequests: 100, SuccessRequests: 98}  // 2% err / 0.1% budget = 20x
	w2 := evaluateBurnRateWindow(rule, highSampleLong, highSampleShort, 0.999, baseMinReq, baseWindow)
	if !w2.Triggered {
		t.Fatalf("样本达标且长短窗燃烧率均 >= 14.4 时应 Triggered=true: %+v", w2)
	}
}

func TestSanitizeFloat(t *testing.T) {
	if got := sanitizeFloat(math.NaN()); got != 0 {
		t.Fatalf("NaN 应清洗为 0，得到 %v", got)
	}
	if got := sanitizeFloat(math.Inf(1)); got != 0 {
		t.Fatalf("+Inf 应清洗为 0，得到 %v", got)
	}
	if got := sanitizeFloat(math.Inf(-1)); got != 0 {
		t.Fatalf("-Inf 应清洗为 0，得到 %v", got)
	}
	if got := sanitizeFloat(0.9995); got != 0.9995 {
		t.Fatalf("正常数值不应被修改，得到 %v", got)
	}
}

func TestSortInterfaceSLOItemsPrioritizesBreachedInterfaces(t *testing.T) {
	items := []InterfaceSLOItem{
		{Domain: "a.com", Path: "/healthy-high-qps", TotalRequests: 50000, BurnRate: 0, ErrorBudgetRemaining: 0.95, Breach: false},
		{Domain: "a.com", Path: "/budget-exhausted-now-quiet", TotalRequests: 200, BurnRate: 0, ErrorBudgetRemaining: -0.2, Breach: true},
		{Domain: "a.com", Path: "/active-burning", TotalRequests: 1000, BurnRate: 5.5, ErrorBudgetRemaining: 0.4, Breach: true},
	}
	sortInterfaceSLOItems(items)
	if items[0].Path != "/active-burning" {
		t.Fatalf("违约且高燃烧率接口应排第一，得到 %s", items[0].Path)
	}
	if items[1].Path != "/budget-exhausted-now-quiet" {
		t.Fatalf("30d 预算耗尽但当前窗口燃烧率为 0 的违约接口应排在未违约接口之前，得到 %s", items[1].Path)
	}
	if items[2].Path != "/healthy-high-qps" {
		t.Fatalf("健康接口应排在违约接口之后，得到 %s", items[2].Path)
	}
}

func TestComputeBucketErrorQuantilesNearestRankAndIdleProtection(t *testing.T) {
	// 60 个 1 分钟桶：
	// - 1 个空闲凌晨桶仅 2 次请求、1 次 404（< shortMinReq=5，应忽略不污染分位）
	// - 1 个峰值桶 100 次请求、2 次失败（2% 错误率）
	// - 其余 58 个桶全成功
	buckets := make([]ShortBucketPoint, 0, 60)
	buckets = append(buckets, ShortBucketPoint{BucketIdx: 0, TotalRequests: 2, SuccessRequests: 1})
	buckets = append(buckets, ShortBucketPoint{BucketIdx: 1, TotalRequests: 100, SuccessRequests: 98})
	for i := 2; i < 60; i++ {
		buckets = append(buckets, ShortBucketPoint{BucketIdx: int64(i), TotalRequests: 50, SuccessRequests: 50})
	}

	stats := computeBucketErrorQuantiles(buckets, 60, 5, 5, 30)
	if !stats.Valid {
		t.Fatal("长窗总请求充足，stats.Valid 应为 true")
	}
	// 仅 1 个有效桶错误率为 2%：P99（sorted[59]）= 2%，P95（sorted[56]）= 0%
	if math.Abs(stats.P99ErrRate-0.02) > 1e-6 {
		t.Errorf("单分钟 2%% 错误尖峰下 P99 错误率应为 0.02，实际 %v", stats.P99ErrRate)
	}
	if stats.P95ErrRate != 0 {
		t.Errorf("仅 1 分钟异常（不足 4 个桶）时 P95 错误率应为 0，实际 %v", stats.P95ErrRate)
	}

	// 若有 4 个分钟桶出现 1.5% 错误（> 5% 的桶）：P95（sorted[56]）应命中 1.5%
	for i := 2; i <= 4; i++ {
		buckets[i] = ShortBucketPoint{BucketIdx: int64(i), TotalRequests: 200, SuccessRequests: 197}
	}
	stats2 := computeBucketErrorQuantiles(buckets, 60, 5, 5, 30)
	if math.Abs(stats2.P95ErrRate-0.015) > 1e-6 {
		t.Errorf("4 个分钟桶异常时 P95 错误率应为 0.015，实际 %v", stats2.P95ErrRate)
	}

	// 严格边界：恰好 1.00% 不应大于 1% 阈值
	exactBoundary := []ShortBucketPoint{
		{BucketIdx: 59, TotalRequests: 100, SuccessRequests: 99},
	}
	statsExact := computeBucketErrorQuantiles(exactBoundary, 60, 5, 5, 30)
	if statsExact.P99ErrRate > 0.01 {
		t.Errorf("恰好 1.00%% 不应大于 0.01 阈值: %v", statsExact.P99ErrRate)
	}
}

func TestEvaluateSLASnapshotAllFourRulesAndConvergence(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	settings := DefaultMonitorSLASettings(nil)
	settings.AlertEnabled = true

	checker := NewReleaseChecker(nil, nil)
	checker.nowFunc = func() time.Time { return now }

	ifaceWins := map[string]*InterfaceSLAWindow{
		// 1. 单接口 5xx P2 (5/250=2% > 1%, 5xx count=5)
		"api.example.com|/api/err-p2": {
			Domain: "api.example.com", Path: "/api/err-p2",
			CurTotal: 250, CurSuccess: 245, CurP95: 0.2, BaseTotal: 1000, BaseP95: 0.2,
			StatusDetails: SLAWindowStatusDetails{Total5xx: 5, StatusCounts: map[int]uint64{502: 5}},
		},
		// 2. 同服务 order-service 2 个接口命中 5xx (P1 + P2) -> 收敛为 1 条服务 P1 告警并抑制接口告警
		"api.example.com|/api/order/create": {
			Domain: "api.example.com", Path: "/api/order/create",
			CurTotal: 100, CurSuccess: 92, CurP95: 0.3, BaseTotal: 500, BaseP95: 0.2,
			StatusDetails: SLAWindowStatusDetails{Total5xx: 8, StatusCounts: map[int]uint64{500: 8}},
		},
		"api.example.com|/api/order/pay": {
			Domain: "api.example.com", Path: "/api/order/pay",
			CurTotal: 200, CurSuccess: 195, CurP95: 0.3, BaseTotal: 1000, BaseP95: 0.2,
			StatusDetails: SLAWindowStatusDetails{Total5xx: 5, StatusCounts: map[int]uint64{503: 5}},
		},
		// 3. 单接口延迟劣化 P1（绝对兜底 10.4s >= 10000ms，尽管仅 +160% < +200%）
		"api.example.com|/api/lat-floor": {
			Domain: "api.example.com", Path: "/api/lat-floor",
			CurTotal: 50, CurSuccess: 50, CurP95: 10.400, BaseTotal: 300, BaseP95: 4.000,
		},
		// 4. 严格边界：恰好 +100% (4.0s vs 2.0s) -> 严格 > 100% 不应触发
		"api.example.com|/api/lat-boundary": {
			Domain: "api.example.com", Path: "/api/lat-boundary",
			CurTotal: 50, CurSuccess: 50, CurP95: 4.000, BaseTotal: 300, BaseP95: 2.000,
		},
		// 5. 慢 499 P3 (6/100 = 6% > 3%, >= 5)
		"api.example.com|/api/slow-cancel": {
			Domain: "api.example.com", Path: "/api/slow-cancel",
			CurTotal: 100, CurSuccess: 94, CurP95: 0.5, BaseTotal: 500, BaseP95: 0.5,
			StatusDetails: SLAWindowStatusDetails{Total499: 6, Slow499: 6, StatusCounts: map[int]uint64{499: 6}},
		},
		// 6. 客户端 4xx P3 (12/100 = 12% > 10%, >= 10, 404 已忽略)
		"api.example.com|/api/bad-client": {
			Domain: "api.example.com", Path: "/api/bad-client",
			CurTotal: 100, CurSuccess: 80, CurP95: 0.2, BaseTotal: 500, BaseP95: 0.2,
			StatusDetails: SLAWindowStatusDetails{Total4xx: 20, Total4xxNo404: 12, StatusCounts: map[int]uint64{400: 12, 404: 8}},
		},
		// 7. WebSocket 路径即使全错也必须忽略
		"api.example.com|/ws/push": {
			Domain: "api.example.com", Path: "/ws/push",
			CurTotal: 100, CurSuccess: 0, CurP95: 5.0, BaseTotal: 500, BaseP95: 0.5,
			StatusDetails: SLAWindowStatusDetails{Total5xx: 100, StatusCounts: map[int]uint64{500: 100}},
		},
	}

	alerts, summary := EvaluateSLASnapshot(ctx, SLAEvaluationInput{
		Now:              now,
		Settings:         settings,
		ProjectName:      "prod-cluster",
		InterfaceWindows: ifaceWins,
		InterfaceYdayP95: map[string]float64{
			"api.example.com|/api/lat-floor":    4.000,
			"api.example.com|/api/lat-boundary": 2.000,
		},
		PathAttributions: map[string]ServiceAttribution{
			"/api/order/create": {Service: "order-service", Source: "gateway"},
			"/api/order/pay":    {Service: "order-service", Source: "gateway"},
			"/api/err-p2":       {Service: "billing-service", Source: "gateway"},
		},
		ServiceWindows: map[string]*ServiceSLAWindow{
			"order-service": {
				Service: "order-service", Entrances: []string{"api.example.com", "10.0.0.8"},
				CurTotal: 300, CurSuccess: 287, CurP95: 0.3, BaseTotal: 1500, BaseP95: 0.2,
				StatusDetails: SLAWindowStatusDetails{Total5xx: 13, StatusCounts: map[int]uint64{500: 8, 503: 5}},
			},
			"billing-service": {
				Service: "billing-service", Entrances: []string{"api.example.com"},
				CurTotal: 250, CurSuccess: 245, CurP95: 0.2, BaseTotal: 1000, BaseP95: 0.2,
				StatusDetails: SLAWindowStatusDetails{Total5xx: 5, StatusCounts: map[int]uint64{502: 5}},
			},
		},
		ReleaseChecker: checker,
	})

	if len(summary.Rules) != 4 {
		t.Fatalf("v2 态势应返回 4 条规则，实际 %d", len(summary.Rules))
	}
	// 期待 5 条告警：billing /api/err-p2 (Iface 5xx P2)、order-service (Svc 5xx P1 收敛)、/api/lat-floor (Iface Lat P1)、/api/slow-cancel (P3)、/api/bad-client (P3)
	if summary.TotalTriggered != 5 || len(alerts) != 5 {
		t.Fatalf("预期触发 5 条告警（1 收敛服务 + 4 接口，忽略 WS 与边界），实际 len=%d, alerts=%+v", len(alerts), alerts)
	}

	gotByName := make(map[string]template.Alert)
	for _, a := range alerts {
		if a.Labels["path"] == "/ws/push" || a.Labels["path"] == "/api/lat-boundary" {
			t.Fatalf("不应触发 WS 或严格边界接口告警: %+v", a)
		}
		if a.Labels["path"] == "/api/order/create" || a.Labels["path"] == "/api/order/pay" {
			t.Fatalf("order-service 2 个接口命中时应收敛为服务告警并抑制单接口告警: %+v", a)
		}
		gotByName[a.Labels["alertname"]] = a
	}

	svcErr, ok := gotByName[SLAAlertSvc5xxP1]
	if !ok || svcErr.Labels["severity"] != "critical" || svcErr.Labels["service"] != "order-service" {
		t.Fatalf("收敛后服务 5xx P1 告警不符: %+v", svcErr)
	}
	if !strings.Contains(svcErr.Annotations["description"], "异常接口 Top 2（共 2 个）") || svcErr.Annotations["release_summary"] == "" {
		t.Fatalf("收敛后服务 P1 告警必须包含 Top 接口清单和 24h 发布核查: %+v", svcErr.Annotations)
	}
	if _, ok := gotByName[SLAAlertIface5xxP2]; !ok {
		t.Fatalf("单接口命中 billing-service 应仅发接口 P2 告警")
	}
	if _, ok := gotByName[SLAAlertIfaceLatencyP1]; !ok {
		t.Fatalf("10400ms 应触发 P1 绝对兜底升级")
	}
	if _, ok := gotByName[SLAAlertIfaceSlowCancel]; !ok {
		t.Fatalf("缺少慢取消 P3 告警")
	}
	if _, ok := gotByName[SLAAlertIfaceClient4xx]; !ok {
		t.Fatalf("缺少 4xx P3 告警")
	}
}

func TestAlertPipelineInhibitsWarningAndInvestigatorSkipsP3Only(t *testing.T) {
	// 1. 验证 AI 自动分诊仅对 P1/P2 生效，严格跳过 P3 (severity=info)
	inv, reports, _ := newTestInvestigator(t, true)

	p3Slow := buildInterfaceSLAAlert(SLAAlertIfaceSlowCancel, "info", "P3", "api.example.com", "/api/v1/list", "catalog-svc", "", "sum", "desc", time.Now())
	p34xx := buildInterfaceSLAAlert(SLAAlertIfaceClient4xx, "info", "P3", "api.example.com", "/api/v1/list", "catalog-svc", "", "sum", "desc", time.Now())
	inv.OnNewFiring(p3Slow)
	inv.OnNewFiring(p34xx)
	if n := len(reports.List("", 0)); n != 0 {
		t.Fatalf("P3 (severity=info) 告警不应触发 AI 自动诊断，实际产生了 %d 条报告", n)
	}

	p2Alert := buildInterfaceSLAAlert(SLAAlertIface5xxP2, "warning", "P2", "api.example.com", "/api/v1/pay", "pay-svc", "", "sum", "desc", time.Now())
	inv.OnNewFiring(p2Alert)
	if n := len(reports.List("", 0)); n != 1 {
		t.Fatalf("P2 (severity=warning) 告警应正常触发 AI 自动诊断，实际 %d 条", n)
	}

	// 2. 验证统一告警管道：critical(P1) 抑制同目标 warning(P2)，但绝不抑制独立的 slow_cancel / client_4xx P3 告警
	rules, err := compileInhibitRules(nil)
	if err != nil {
		t.Fatalf("编译默认抑制规则失败: %v", err)
	}
	pipe := newTestPipeline(t, time.Hour, rules)
	now := time.Now()
	p1Lat := buildInterfaceSLAAlert(SLAAlertIfaceLatencyP1, "critical", "P1", "api.example.com", "/api/v1/list", "catalog-svc", "", "sum", "desc", now)
	p2Err := buildInterfaceSLAAlert(SLAAlertIface5xxP2, "warning", "P2", "api.example.com", "/api/v1/list", "catalog-svc", "", "sum", "desc", now)

	out := pipe.ProcessCycle("nginx", []template.Alert{p1Lat, p2Err, p3Slow, p34xx})
	if len(out) != 3 {
		t.Fatalf("critical(P1) 应抑制 warning(P2) 且放行 slow_cancel 与 client_4xx P3，实际输出 %d 条: %+v", len(out), out)
	}
	for _, a := range out {
		if a.Labels["severity"] == "warning" {
			t.Fatalf("同接口存在 critical(P1) 时 warning(P2) 应被抑制，实际: %+v", out)
		}
	}
}

func TestEscalationP2ToP1NeverEmitsFalseResolved(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	settings := DefaultMonitorSLASettings(nil)
	settings.AlertEnabled = true
	settings.SustainCycles = 1
	settings.ResolveCycles = 2

	rules, err := compileInhibitRules(nil)
	if err != nil {
		t.Fatalf("compileInhibitRules error: %v", err)
	}
	pipe := newTestPipeline(t, time.Hour, rules)
	svc := NewNginxMonitorAlertService(nil, nil, nil, nil)
	svc.resolveCycles = settings.ResolveCycles

	runCycle := func(err5xx uint64) (firing, resolved []template.Alert) {
		ifaceWins := map[string]*InterfaceSLAWindow{
			"api.example.com|/api/pay": {
				Domain: "api.example.com", Path: "/api/pay",
				CurTotal: 200, CurSuccess: 200 - err5xx, CurP95: 0.100,
				StatusDetails: SLAWindowStatusDetails{
					Total5xx: err5xx, StatusCounts: map[int]uint64{500: err5xx},
				},
			},
		}
		candidates, _ := EvaluateSLASnapshot(ctx, SLAEvaluationInput{
			Now:              now,
			Settings:         settings,
			InterfaceWindows: ifaceWins,
		})
		now = now.Add(time.Minute)
		stabilized := svc.reconcileCycleAlerts(candidates, settings.SustainCycles, settings.ResolveCycles, now)
		out := pipe.ProcessCycle("nginx", stabilized)
		return SplitAlertsByStatus(out)
	}

	// 1. T1: 5xx 2.5% (5/200) -> 触发 P2 (warning)
	f, r := runCycle(5)
	if len(f) != 1 || f[0].Labels["priority"] != "P2" || len(r) != 0 {
		t.Fatalf("T1 期望触发 P2 且无恢复，实际 firing=%+v resolved=%+v", f, r)
	}

	// 2. T2~T4: 恶化到 5xx 7.5% (15/200) -> 升级为 P1 (critical)，跨越 resolveCycles 期间严禁误发 P2 已恢复！
	sawP1 := false
	for step := 0; step < 3; step++ {
		f, r = runCycle(15)
		if len(r) != 0 {
			t.Fatalf("故障由 P2 升级至 P1 期间 (step=%d) 严禁误发恢复通知，实际收到 resolved=%+v", step, r)
		}
		for _, a := range f {
			if a.Labels["priority"] == "P1" {
				sawP1 = true
			}
		}
	}
	if !sawP1 {
		t.Fatal("故障恶化至 >5% 后应发出 P1 告警")
	}

	// 3. T5~T6: 流量真正恢复（连续 2 轮满足 resolveCycles）-> 此时才统一发出恢复通知
	_, r = runCycle(0)
	if len(r) != 0 {
		t.Fatalf("恢复首轮（防抖确认中）不应提前恢复，实际 resolved=%+v", r)
	}
	_, r = runCycle(0)
	if len(r) == 0 {
		t.Fatal("接口完全恢复健康且达到 resolveCycles 后应发出恢复通知")
	}
}

func TestCompileInhibitRulesPreservesNginxDefaultsWithCustomRules(t *testing.T) {
	custom := []config.InhibitRuleConfig{
		{
			SourceMatchers: []string{"alertname=NodeNotReady"},
			TargetMatchers: []string{"alertname=PodNotReady"},
			Equal:          []string{"node"},
		},
	}
	rules, err := compileInhibitRules(custom)
	if err != nil {
		t.Fatalf("compileInhibitRules error: %v", err)
	}
	pipe := newTestPipeline(t, time.Hour, rules)
	now := time.Now()
	p1 := buildInterfaceSLAAlert(SLAAlertIface5xxP1, "critical", "P1", "api.example.com", "/api/v1/order", "order-svc", "", "sum", "desc", now)
	p2 := buildInterfaceSLAAlert(SLAAlertIface5xxP2, "warning", "P2", "api.example.com", "/api/v1/order", "order-svc", "", "sum", "desc", now)

	out := pipe.ProcessCycle("nginx", []template.Alert{p1, p2})
	if len(out) != 1 || out[0].Labels["severity"] != "critical" {
		t.Fatalf("配置自定义抑制规则后仍须保留内置 nginx_performance 分级抑制，实际输出: %+v", out)
	}
}

func TestNonDivisibleWindowAlignmentNeverDropsRecentMinutes(t *testing.T) {
	effShort, numSlots, effLong := effectiveSLABucketWindow(7, 60)
	if effShort != 7 || numSlots != 8 || effLong != 56 {
		t.Fatalf("effectiveSLABucketWindow(7, 60) = (%d, %d, %d), 期望 (7, 8, 56)", effShort, numSlots, effLong)
	}
}

func TestPartitionServicePathBatchesKeepsServicesIntact(t *testing.T) {
	pathToSvc := make(map[string]string)
	for s := 0; s < 6; s++ {
		svc := "svc-" + string(rune('a'+s))
		for i := 0; i < 200; i++ {
			p := "/" + svc + "/item/" + time.Unix(int64(i), 0).UTC().Format("150405") + "-" + string(rune('a'+(i%26)))
			pathToSvc[p] = svc
		}
	}
	batches := partitionServicePathBatches(pathToSvc, 500)
	if len(batches) != 3 {
		t.Fatalf("6 个服务×200 路径按上限 500 打包应分为 3 批（每批 2 个完整服务=400 路径），实际 %d 批", len(batches))
	}
	seenSvcBatch := make(map[string]int)
	totalPaths := 0
	for bIdx, b := range batches {
		if len(b.Paths) != len(b.Svcs) || len(b.Paths) > 500 {
			t.Fatalf("批次 %d 长度异常: paths=%d svcs=%d", bIdx, len(b.Paths), len(b.Svcs))
		}
		totalPaths += len(b.Paths)
		svcInBatch := make(map[string]struct{})
		for _, svc := range b.Svcs {
			svcInBatch[svc] = struct{}{}
		}
		for svc := range svcInBatch {
			if prev, exists := seenSvcBatch[svc]; exists && prev != bIdx {
				t.Fatalf("微服务 %s 被拆散到了批次 %d 和 %d，破坏 quantilesMerge 精确性", svc, prev, bIdx)
			}
			seenSvcBatch[svc] = bIdx
		}
	}
	if totalPaths != len(pathToSvc) {
		t.Fatalf("分批后总路径数 %d != 原始 %d", totalPaths, len(pathToSvc))
	}
}

func TestEmptyDomainInterfaceAlertAndTrafficSummary(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	// 1. 空 domain 接口告警不应注入误导性的 entrance="external"，且保留 annotations.service / interface_url 供前端精准展示与日志跳转
	p1 := buildInterfaceSLAAlert(SLAAlertIface5xxP1, "critical", "P1", "", "/api/v1/orders", "order-service", "", "sum-p1", "desc-p1", now)
	p2 := buildInterfaceSLAAlert(SLAAlertIface5xxP2, "warning", "P2", "", "/api/v1/orders", "order-service", "", "sum-p2", "desc-p2", now)
	if _, hasEntrance := p1.Labels["entrance"]; hasEntrance {
		t.Fatalf("空 domain 接口告警不应注入 entrance 标签，实际 labels=%v", p1.Labels)
	}
	if p1.Annotations["service"] != "order-service" || p1.Annotations["interface_url"] != "/api/v1/orders" {
		t.Fatalf("空 domain 接口告警 annotations 异常: %v", p1.Annotations)
	}

	rules, err := compileInhibitRules(nil)
	if err != nil {
		t.Fatalf("compileInhibitRules error: %v", err)
	}
	pipe := newTestPipeline(t, time.Hour, rules)
	out := pipe.ProcessCycle("nginx", []template.Alert{p1, p2})
	if len(out) != 1 || out[0].Labels["severity"] != "critical" {
		t.Fatalf("空 domain 接口告警分级抑制异常，期望仅保留 critical，实际: %+v", out)
	}

	// 2. EvaluateSLASnapshot 传入 EmptyDomainSentinel 时应仅评估 domain=="" 序列，过滤掉有域名序列
	settings := DefaultMonitorSLASettings(nil)
	alerts, summary := EvaluateSLASnapshot(t.Context(), SLAEvaluationInput{
		Now:          now,
		Settings:     settings,
		DomainFilter: EmptyDomainSentinel,
		PathAttributions: map[string]ServiceAttribution{
			"/api/v1/orders": {Service: "order-service", Source: "nacos"},
			"/api/v1/users":  {Service: "user-service", Source: "nacos"},
		},
		InterfaceWindows: map[string]*InterfaceSLAWindow{
			"|/api/v1/orders": {
				Domain: "", Path: "/api/v1/orders", CurTotal: 100, CurSuccess: 94,
				StatusDetails: SLAWindowStatusDetails{Total5xx: 6, StatusCounts: map[int]uint64{500: 6}},
			},
			"api.example.com|/api/v1/users": {
				Domain: "api.example.com", Path: "/api/v1/users", CurTotal: 100, CurSuccess: 94,
				StatusDetails: SLAWindowStatusDetails{Total5xx: 6, StatusCounts: map[int]uint64{500: 6}},
			},
		},
	})
	if len(alerts) != 1 || alerts[0].Labels["path"] != "/api/v1/orders" || summary.TotalTriggered != 1 {
		t.Fatalf("DomainFilter=EmptyDomainSentinel 应仅触发空 domain 接口告警，实际 alerts=%+v summary=%+v", alerts, summary)
	}

	// 3. 大流量异常告警在空 domain 下摘要不应出现多余空格前缀 "域名  路径 ..."
	taSvc := &TrafficAlertService{config: &config.AppConfig{}}
	ta := taSvc.createTrafficAlert(TrafficStats{Domain: "", TopPath: "/files/export"}, nil)
	if got := ta.Annotations["summary"]; got != "路径 /files/export 发现大流量异常" {
		t.Fatalf("空 domain 大流量告警摘要异常: %q", got)
	}
}

func TestLatencyRuleMinP95ExemptPathsAndService3sFloor(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	settings := DefaultMonitorSLASettings(nil)

	alerts, summary := EvaluateSLASnapshot(t.Context(), SLAEvaluationInput{
		Now:      now,
		Settings: settings,
		InterfaceWindows: map[string]*InterfaceSLAWindow{
			// 快接口 200ms -> 2500ms（+1150%），但 CurP95 < 3000ms：不进入延迟评估
			"api.example.com|/api/fast": {
				Domain: "api.example.com", Path: "/api/fast",
				CurTotal: 100, CurSuccess: 100, CurP95: 2.500, BaseTotal: 500, BaseP95: 0.200,
			},
			// 慢接口 2.0s -> 5.0s（+150% > +100%，delta 3000ms >= 2000ms，>= 3000ms）：P2 延迟劣化
			"api.example.com|/api/slow": {
				Domain: "api.example.com", Path: "/api/slow",
				CurTotal: 100, CurSuccess: 100, CurP95: 5.000, BaseTotal: 500, BaseP95: 2.000,
			},
			// upload 路径延迟豁免（1.0s -> 6.0s），但 5xx 照常告警
			"api.example.com|/app-system-resource/tempOss/uploadFile": {
				Domain: "api.example.com", Path: "/app-system-resource/tempOss/uploadFile",
				CurTotal: 100, CurSuccess: 90, CurP95: 6.000, BaseTotal: 500, BaseP95: 1.000,
				StatusDetails: SLAWindowStatusDetails{Total5xx: 10, StatusCounts: map[int]uint64{500: 10}},
			},
		},
		InterfaceYdayP95: map[string]float64{
			"api.example.com|/api/fast":                               0.200,
			"api.example.com|/api/slow":                               2.000,
			"api.example.com|/app-system-resource/tempOss/uploadFile": 1.000,
		},
		ServiceWindows: map[string]*ServiceSLAWindow{
			// 服务聚合在 0 命中接口下受 max(3000, 3000) = 3000ms 门槛保护：2.5s 不应触发服务延迟告警
			"borderline-service": {
				Service: "borderline-service", CurTotal: 100, CurSuccess: 100, CurP95: 2.500, BaseTotal: 500, BaseP95: 1.000,
			},
			// 服务聚合 4.5s >= 3000ms 且 +350% > +200%, delta 3500ms >= 2000ms -> 触发服务 P1 延迟劣化
			"slow-service": {
				Service: "slow-service", Entrances: []string{"api.example.com"},
				CurTotal: 100, CurSuccess: 100, CurP95: 4.500, BaseTotal: 500, BaseP95: 1.000,
			},
		},
		ServiceYdayP95: map[string]float64{
			"borderline-service": 1.000,
			"slow-service":       1.000,
		},
	})

	var latTargets, errPaths []string
	for _, a := range alerts {
		switch a.Labels["alertname"] {
		case SLAAlertIfaceLatencyP1, SLAAlertIfaceLatencyP2, SLAAlertSvcLatencyP1, SLAAlertSvcLatencyP2:
			latTargets = append(latTargets, a.Labels["path"]+a.Labels["service"])
		default:
			errPaths = append(errPaths, a.Labels["path"])
		}
	}
	if len(latTargets) != 2 || latTargets[0] != "/api/slow" || latTargets[1] != "slow-service" {
		t.Fatalf("预期仅 /api/slow (5.0s) 与 slow-service (4.5s) 触发延迟劣化，实际: %v", latTargets)
	}
	if len(errPaths) != 1 || errPaths[0] != "/app-system-resource/tempOss/uploadFile" {
		t.Fatalf("延迟豁免路径的 5xx 错误率告警必须保留，实际: %v", errPaths)
	}
	if summary.Rules[1].EvaluatedCount != 2 {
		t.Fatalf("latency_p95 EvaluatedCount 应为 2 (/api/slow 与 slow-service)，实际 %d", summary.Rules[1].EvaluatedCount)
	}

	// 验证 LatencyP1FloorMs = 0 时禁用绝对兜底升级（10.4s 仅 +160% < +200% 保持 P2）
	noFloor := settings
	noFloor.LatencyP1FloorMs = 0
	floorAlerts, _ := EvaluateSLASnapshot(t.Context(), SLAEvaluationInput{
		Now:      now,
		Settings: noFloor,
		InterfaceWindows: map[string]*InterfaceSLAWindow{
			"api.example.com|/api/floor-off": {
				Domain: "api.example.com", Path: "/api/floor-off",
				CurTotal: 100, CurSuccess: 100, CurP95: 10.400, BaseTotal: 500, BaseP95: 4.000,
			},
		},
		InterfaceYdayP95: map[string]float64{"api.example.com|/api/floor-off": 4.000},
	})
	if len(floorAlerts) != 1 || floorAlerts[0].Labels["priority"] != "P2" {
		t.Fatalf("LatencyP1FloorMs=0 时 10.4s(+160%%) 应保持 P2，实际 %+v", floorAlerts)
	}
}

func TestConvergenceTop3SortingAndSingleVsMultiInterface(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	settings := DefaultMonitorSLASettings(nil)

	ifaceWins := map[string]*InterfaceSLAWindow{
		"api.example.com|/svc/a": {
			Domain: "api.example.com", Path: "/svc/a", CurTotal: 100, CurSuccess: 98,
			StatusDetails: SLAWindowStatusDetails{Total5xx: 5, StatusCounts: map[int]uint64{500: 5}},
		},
		"api.example.com|/svc/b": {
			Domain: "api.example.com", Path: "/svc/b", CurTotal: 100, CurSuccess: 80,
			StatusDetails: SLAWindowStatusDetails{Total5xx: 20, StatusCounts: map[int]uint64{502: 20}},
		},
		"api.example.com|/svc/c": {
			Domain: "api.example.com", Path: "/svc/c", CurTotal: 100, CurSuccess: 90,
			StatusDetails: SLAWindowStatusDetails{Total5xx: 10, StatusCounts: map[int]uint64{503: 10}},
		},
		"api.example.com|/svc/d": {
			Domain: "api.example.com", Path: "/svc/d", CurTotal: 100, CurSuccess: 93,
			StatusDetails: SLAWindowStatusDetails{Total5xx: 7, StatusCounts: map[int]uint64{504: 7}},
		},
	}
	alerts, _ := EvaluateSLASnapshot(t.Context(), SLAEvaluationInput{
		Now:              now,
		Settings:         settings,
		InterfaceWindows: ifaceWins,
		PathAttributions: map[string]ServiceAttribution{
			"/svc/a": {Service: "core-svc"},
			"/svc/b": {Service: "core-svc"},
			"/svc/c": {Service: "core-svc"},
			"/svc/d": {Service: "core-svc"},
		},
		ServiceWindows: map[string]*ServiceSLAWindow{
			"core-svc": {
				Service: "core-svc", Entrances: []string{"api.example.com"},
				CurTotal: 400, CurSuccess: 358,
				StatusDetails: SLAWindowStatusDetails{Total5xx: 42},
			},
		},
	})
	if len(alerts) != 1 || alerts[0].Labels["alertname"] != SLAAlertSvc5xxP1 {
		t.Fatalf("4 个接口命中同一服务应收敛为 1 条 P1 服务告警，实际 %+v", alerts)
	}
	desc := alerts[0].Annotations["description"]
	if !strings.Contains(desc, "异常接口 Top 3（共 4 个）") || !strings.Contains(desc, "1. api.example.com/svc/b") || strings.Contains(desc, "/svc/a") {
		t.Fatalf("Top 3 排序或截断不符合预期:\n%s", desc)
	}
}

type blockingSLARow struct {
	driver.Row
	strVal string
	numVal uint64
	isStr  bool
}

func (r blockingSLARow) Scan(dest ...any) error {
	if r.isStr {
		*dest[0].(*string) = r.strVal
	} else {
		*dest[0].(*uint64) = r.numVal
	}
	return nil
}

type blockingSLAConn struct {
	driver.Conn
	started     chan struct{}
	cancelled   chan struct{}
	startOnce   sync.Once
	cancelOnce  sync.Once
	blockOnExec bool
}

func (c *blockingSLAConn) Exec(ctx context.Context, _ string, _ ...any) error {
	if c.blockOnExec {
		c.startOnce.Do(func() { close(c.started) })
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (c *blockingSLAConn) QueryRow(_ context.Context, query string, _ ...any) driver.Row {
	if strings.Contains(query, "create_table_query") {
		return blockingSLARow{isStr: true, strVal: "304 101"}
	}
	if strings.Contains(query, "FROM nginxlogs.nginx_access WHERE") {
		return blockingSLARow{numVal: 0}
	}
	return blockingSLARow{numVal: 1}
}

func (c *blockingSLAConn) Query(ctx context.Context, query string, _ ...any) (driver.Rows, error) {
	if strings.Contains(query, "AS chunk_idx") {
		return &fakeCHRows{}, nil
	}
	c.startOnce.Do(func() { close(c.started) })
	<-ctx.Done()
	if c.cancelled != nil {
		c.cancelOnce.Do(func() { close(c.cancelled) })
	}
	return nil, ctx.Err()
}

func TestNginxMonitorAlertService_StopCancelsInFlightQuery(t *testing.T) {
	conn := &blockingSLAConn{started: make(chan struct{}), cancelled: make(chan struct{})}
	ch := &ClickHouseService{conn: conn}
	svc := NewNginxMonitorAlertService(ch, nil, nil, nil)
	svc.settingsGetter = func() MonitorSLASettings {
		s := DefaultMonitorSLASettings(nil)
		s.AlertEnabled = true
		s.CheckIntervalSeconds = 10
		return s
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.StartWithContext(ctx)

	select {
	case <-conn.started:
	case <-time.After(12 * time.Second):
		t.Fatal("SLA worker did not start an evaluation query")
	}
	stopped := make(chan struct{})
	go func() {
		svc.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("Stop did not cancel the in-flight query promptly")
	}
	select {
	case <-conn.cancelled:
	default:
		t.Fatal("Stop returned before the evaluation query observed cancellation")
	}
}

func TestNginxMonitorAlertService_CancelledRunSkipsNewQueries(t *testing.T) {
	conn := &blockingSLAConn{started: make(chan struct{})}
	ch := &ClickHouseService{conn: conn}
	svc := NewNginxMonitorAlertService(ch, nil, nil, nil)
	svc.settingsGetter = func() MonitorSLASettings {
		settings := DefaultMonitorSLASettings(nil)
		settings.AlertEnabled = true
		return settings
	}
	traffic := NewTrafficAlertService(ch, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.checkAndAlert(ctx)
	traffic.checkAndAlert(ctx)
	select {
	case <-conn.started:
		t.Fatal("cancelled workers issued a new ClickHouse query")
	default:
	}
}

func TestNginxMonitorAlertService_StartWithContextHonorsCancellationDuringSchemaCheck(t *testing.T) {
	conn := &blockingSLAConn{started: make(chan struct{}), blockOnExec: true}
	ch := &ClickHouseService{conn: conn}
	svc := NewNginxMonitorAlertService(ch, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.StartWithContext(ctx)
	}()

	select {
	case <-conn.started:
	case <-time.After(time.Second):
		t.Fatal("schema check did not start")
	}
	start := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatalf("expected StartWithContext() to abort blocked EnsureNginxAggSchema on parent cancellation")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("expected StartWithContext() cancellation to return promptly, took %v", elapsed)
	}
}

func TestNginxMonitorAlertService_StopCancelsStartSchemaCheckWithoutDeadlock(t *testing.T) {
	conn := &blockingSLAConn{started: make(chan struct{}), blockOnExec: true}
	ch := &ClickHouseService{conn: conn}
	svc := NewNginxMonitorAlertService(ch, nil, nil, nil)
	startDone := make(chan struct{})
	go func() {
		defer close(startDone)
		svc.Start()
	}()

	select {
	case <-conn.started:
	case <-time.After(time.Second):
		t.Fatal("schema check did not start")
	}

	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		svc.Stop()
	}()

	select {
	case <-stopDone:
	case <-time.After(time.Second):
		t.Fatal("Stop blocked on stateMu during EnsureNginxAggSchema")
	}
	select {
	case <-startDone:
	case <-time.After(time.Second):
		t.Fatal("Start did not return after Stop cancelled schema check")
	}
}

func TestNginxMonitorAlertService_StopCancelsFanOutWebhookAndUnsubscribes(t *testing.T) {
	mgr := GlobalSLASettings()
	mgr.mu.RLock()
	beforeSubs := len(mgr.subscribers)
	mgr.mu.RUnlock()

	oldPipe, oldStore, oldClient := AlertPipe, NotifyStore, alertHTTPClient
	AlertPipe, NotifyStore = nil, nil
	defer func() { AlertPipe, NotifyStore, alertHTTPClient = oldPipe, oldStore, oldClient }()

	reqStarted := make(chan struct{})
	reqCancelled := make(chan struct{})
	var startOnce, cancelOnce sync.Once
	alertHTTPClient = &http.Client{Transport: trafficAlertRoundTripper(func(req *http.Request) (*http.Response, error) {
		startOnce.Do(func() { close(reqStarted) })
		<-req.Context().Done()
		cancelOnce.Do(func() { close(reqCancelled) })
		return nil, req.Context().Err()
	})}

	conn := &blockingSLAConn{started: make(chan struct{})}
	ch := &ClickHouseService{conn: conn}
	svc := NewNginxMonitorAlertService(ch, nil, map[string][]string{"dingtalk": {"https://alerts.example.test/sla"}}, nil)
	svc.Start()

	mgr.mu.RLock()
	duringSubs := len(mgr.subscribers)
	mgr.mu.RUnlock()
	if duringSubs != beforeSubs+1 {
		t.Fatalf("expected 1 new SLASettings subscriber, got before=%d during=%d", beforeSubs, duringSubs)
	}

	ctx, cancel := context.WithCancel(context.Background())
	fanOutDone := make(chan bool, 1)
	go func() {
		fanOutDone <- svc.fanOut(ctx, template.Data{
			Status: "firing",
			Alerts: []template.Alert{{
				Status:   "firing",
				StartsAt: time.Now(),
				Labels:   template.KV{"alertname": "SLA告警", "severity": "critical"},
			}},
		})
	}()

	select {
	case <-reqStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("webhook request did not start")
	}

	cancel()
	select {
	case ok := <-fanOutDone:
		if ok {
			t.Fatal("expected cancelled fanOut to report false")
		}
	case <-time.After(time.Second):
		t.Fatal("fanOut did not abort promptly on context cancellation")
	}
	select {
	case <-reqCancelled:
	case <-time.After(time.Second):
		t.Fatal("webhook HTTP request did not observe context cancellation")
	}

	svc.Stop()
	mgr.mu.RLock()
	afterSubs := len(mgr.subscribers)
	mgr.mu.RUnlock()
	if afterSubs != beforeSubs {
		t.Fatalf("expected subscriber cleanup on Stop, got before=%d after=%d", beforeSubs, afterSubs)
	}
}
