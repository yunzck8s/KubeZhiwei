package service

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/alertmanager/template"
)

func TestReconcileCycleAlertsSustainAndResolveHysteresis(t *testing.T) {
	svc := NewNginxMonitorAlertService(nil, nil, nil, nil)
	pipe := newTestPipeline(t, time.Hour, nil)
	base := time.Date(2026, 12, 1, 8, 40, 0, 0, time.FixedZone("CST", 8*3600))
	a := buildInterfaceSLAAlert(SLAAlertIfaceCancelRate, "info", "P3", "10.0.8.167", "/api/v2/batchRtdbTagReal", "databaseserver", "", "sum", "desc", base)

	step := func(offsetMins int, present bool) (firing, resolved []template.Alert) {
		var cands []template.Alert
		if present {
			cands = []template.Alert{a}
		}
		reconciled := svc.reconcileCycleAlerts(cands, 2, 2, base.Add(time.Duration(offsetMins)*time.Minute))
		return SplitAlertsByStatus(pipe.ProcessCycle("nginx", reconciled))
	}

	// 第 1 轮命中：未满 sustain=2，不发
	if f, r := step(0, true); len(f) != 0 || len(r) != 0 {
		t.Fatalf("第 1 轮未达 sustain=2 不应触发: firing=%d resolved=%d", len(f), len(r))
	}
	// 第 2 轮命中：达到 sustain=2，发出 firing
	if f, r := step(1, true); len(f) != 1 || len(r) != 0 {
		t.Fatalf("第 2 轮应发出 1 条 firing: firing=%d resolved=%d", len(f), len(r))
	}
	// 第 3 轮短暂缺席 1 轮：处于 resolve=2 防抖中，保持 firing
	if f, r := step(2, false); len(f) != 0 || len(r) != 0 {
		t.Fatalf("缺席 1 轮应保持 firing 且不误恢复: firing=%d resolved=%d", len(f), len(r))
	}
	// 第 4 轮立即回归：必须直接清零缺失计数继续保持，绝不能因重过 sustain=2 而误发 resolved
	if f, r := step(3, true); len(f) != 0 || len(r) != 0 {
		t.Fatalf("已 firing 回归后不应误发 resolved 或重复 firing: firing=%d resolved=%d", len(f), len(r))
	}
	// 第 5~6 轮再次缺席 1 轮后回归：依然保持 0 误恢复
	if f, r := step(4, false); len(f) != 0 || len(r) != 0 {
		t.Fatalf("第 5 轮缺席 1 轮不应提前恢复: firing=%d resolved=%d", len(f), len(r))
	}
	if f, r := step(5, true); len(f) != 0 || len(r) != 0 {
		t.Fatalf("第 6 轮回归不应误恢复: firing=%d resolved=%d", len(f), len(r))
	}
	// 第 7~8 轮连续 2 轮缺席：第 7 轮保持，第 8 轮正常发出 1 条 resolved
	if f, r := step(6, false); len(f) != 0 || len(r) != 0 {
		t.Fatalf("第 7 轮缺席首轮不应提前恢复: firing=%d resolved=%d", len(f), len(r))
	}
	if f, r := step(7, false); len(f) != 0 || len(r) != 1 {
		t.Fatalf("第 8 轮连续 2 轮缺席后应发出 1 条 resolved: firing=%d resolved=%d", len(f), len(r))
	}
}

func TestReconcileCycleAlertsAdaptiveFlapDamping(t *testing.T) {
	svc := NewNginxMonitorAlertService(nil, nil, nil, nil)
	base := time.Date(2026, 12, 1, 8, 0, 0, 0, time.FixedZone("CST", 8*3600))
	a := buildServiceSLAAlert("服务P95延迟波动超标", "critical", "P1", "app-business-ism", "10.0.8.167", ReleaseCheckResult{}, "", "sum", "desc", base)

	run := func(min int, present bool) int {
		var cands []template.Alert
		if present {
			cands = []template.Alert{a}
		}
		return len(svc.reconcileCycleAlerts(cands, 2, 2, base.Add(time.Duration(min)*time.Minute)))
	}

	// 首次触发 (sustain=2) 与恢复 (resolve=2)
	if got := run(0, true); got != 0 {
		t.Fatalf("t=0 期望 0，实际 %d", got)
	}
	if got := run(1, true); got != 1 {
		t.Fatalf("t=1 期望 1，实际 %d", got)
	}
	if got := run(2, false); got != 1 {
		t.Fatalf("t=2 期望保持 1，实际 %d", got)
	}
	if got := run(3, false); got != 0 {
		t.Fatalf("t=3 期望恢复 0，实际 %d", got)
	}

	// 5 分钟后再次复发（15m 冷却窗内）：需要 sustain+1 = 3 轮才能重开，且恢复门槛升至 resolve*2 = 4 轮
	if got := run(8, true); got != 0 {
		t.Fatalf("t=8 第 1 轮应被退避拦截，实际 %d", got)
	}
	if got := run(9, true); got != 0 {
		t.Fatalf("t=9 第 2 轮应继续被退避拦截（需 3 轮），实际 %d", got)
	}
	if got := run(10, true); got != 1 {
		t.Fatalf("t=10 第 3 轮应允许重开，实际 %d", got)
	}
	for m := 11; m <= 13; m++ {
		if got := run(m, false); got != 1 {
			t.Fatalf("t=%d 退避恢复期（共需 4 轮）应保持 firing，实际 %d", m, got)
		}
	}
	if got := run(14, false); got != 0 {
		t.Fatalf("t=14 连续 4 轮缺席后应恢复，实际 %d", got)
	}

	// 平静超过 15m 后再出现，恢复标准 sustain=2 门槛
	if got := run(35, true); got != 0 {
		t.Fatalf("t=35 期望 0，实际 %d", got)
	}
	if got := run(36, true); got != 1 {
		t.Fatalf("t=36 平静过冷却窗后应 2 轮触发，实际 %d", got)
	}
}

// TestReplayProdJZ20261201BatchRtdbTagReal66sLoop 回放 2026-12-01 prod-east batchRtdbTagReal 每 ~66s 超时 499 循环：
// 使用 v2 5m 合并窗口与慢取消门槛，即使单分钟被 66s 周期跨过，近 5m 仍稳定命中慢 499 且仅发 1 次告警+1 次恢复。
func TestReplayProdJZ20261201BatchRtdbTagReal66sLoop(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	settings := DefaultMonitorSLASettings(nil)
	settings.AlertEnabled = true
	settings.SustainCycles = 2
	settings.ResolveCycles = 2
	settings.MinRequests = 15
	settings.SlowCancelMinCount = 4
	settings.SlowCancelRateP3 = 0.03

	svc := NewNginxMonitorAlertService(nil, nil, nil, nil)
	pipe := newTestPipeline(t, time.Hour, nil)

	path := "/mainApi/app-business-databaseserver/api/v2/database/common/batchRtdbTagReal"
	key := interfaceKey("10.0.8.167", path)

	// 08:30..08:59 CST 每分钟 (total, slow499) 实测分布（08:53 起故障恢复）
	timeline := map[int]struct{ total, slow uint64 }{
		30: {5, 1}, 31: {5, 1}, 32: {1, 1}, 33: {15, 0}, 34: {3, 1},
		35: {2, 1}, 36: {25, 0}, 37: {3, 0}, 38: {3, 1}, 39: {3, 1},
		40: {2, 1}, 41: {3, 1}, 42: {3, 1}, 43: {2, 1}, 44: {3, 1},
		45: {2, 1}, 46: {3, 1}, 47: {2, 1}, 48: {1, 1},
		49: {2, 0}, // 66s 周期自然跨过的 1 分钟空桶
		50: {3, 1}, 51: {15, 1}, 52: {18, 1},
	}

	var totalFiring, totalResolved int
	var firingAt, resolvedAt []string

	// 从 08:40 评估到 09:05（每次评估 5m 窗口 [now-5m, now)）
	for cur := 39; cur <= 64; cur++ {
		now := time.Date(2026, 12, 1, 8, 0, 0, 0, loc).Add(time.Duration(cur) * time.Minute)
		var curTot, curSlow uint64
		for m := cur - 5; m < cur; m++ {
			tot, sl := uint64(10), uint64(0)
			if pt, ok := timeline[m]; ok {
				tot, sl = pt.total, pt.slow
			}
			curTot += tot
			curSlow += sl
		}
		cands, _ := EvaluateSLASnapshot(t.Context(), SLAEvaluationInput{
			Now:      now,
			Settings: settings,
			InterfaceWindows: map[string]*InterfaceSLAWindow{
				key: {
					Domain:     "10.0.8.167",
					Path:       path,
					CurTotal:   curTot,
					CurSuccess: curTot - curSlow,
					StatusDetails: SLAWindowStatusDetails{
						Total499:     curSlow,
						Slow499:      curSlow,
						StatusCounts: map[int]uint64{499: curSlow},
					},
				},
			},
		})
		reconciled := svc.reconcileCycleAlerts(cands, settings.SustainCycles, settings.ResolveCycles, now)
		f, r := SplitAlertsByStatus(pipe.ProcessCycle("nginx", reconciled))
		totalFiring += len(f)
		totalResolved += len(r)
		if len(f) > 0 {
			firingAt = append(firingAt, now.Format("15:04"))
		}
		if len(r) > 0 {
			resolvedAt = append(resolvedAt, now.Format("15:04"))
		}
	}

	if totalFiring != 1 || totalResolved != 1 {
		t.Fatalf("持续 66s 超时故障跨过 08:49 空桶及后续恢复全周期应仅发 1 次告警+1 次恢复，实际 firing=%d (%v) resolved=%d (%v)",
			totalFiring, firingAt, totalResolved, resolvedAt)
	}
}

func TestEvaluateBucketP95FluctuationBimodalPriorP75Protection(t *testing.T) {
	buckets := make([]ShortBucketPoint, 60)
	for i := 0; i < 59; i++ {
		p95 := 0.150
		if i%3 == 0 {
			p95 = 5.500
		}
		buckets[i] = ShortBucketPoint{BucketIdx: int64(i), TotalRequests: 20, SuccessRequests: 20, P95: p95}
	}

	// 1. 双峰慢请求常规峰（5.7s vs 历史 P75=5.5s 仅 +3.6%，尽管均值 ~1.93s）：不应误报
	buckets[59] = ShortBucketPoint{BucketIdx: 59, TotalRequests: 20, SuccessRequests: 20, P95: 5.700}
	s1 := evaluateBucketP95Fluctuation(buckets, 60, 1.500, true, 0.30, 5, 30, 50)
	if !s1.Evaluated || s1.Triggered {
		t.Fatalf("双峰慢查询常规波峰不应触发 P95 波动告警，实际 %+v", s1)
	}
	if math.Abs(s1.HourBaseP95-5.500) > 1e-6 || s1.HourMeanP95 >= 2.5 {
		t.Fatalf("长窗基准应取 max(均值, P75)=5.5s，实际 base=%.3f mean=%.3f", s1.HourBaseP95, s1.HourMeanP95)
	}

	// 2. 真实严重劣化（12.0s vs 基线 5.5s = +118% > 30% 且 vs 昨日 1.5s = +700%）：仍正常触发
	buckets[59].P95 = 12.000
	s2 := evaluateBucketP95Fluctuation(buckets, 60, 1.500, true, 0.30, 5, 30, 50)
	if !s2.Triggered {
		t.Fatalf("超过基线 5.5s +30%% 的真实延迟飙升应触发告警，实际 %+v", s2)
	}
}

func TestSLACancellationSlowWorstPrefersActualSlowBucket(t *testing.T) {
	now := time.Date(2026, 12, 1, 8, 40, 0, 0, time.FixedZone("CST", 8*3600))
	buckets := make([]ShortBucketPoint, 60)
	for i := range buckets {
		buckets[i] = ShortBucketPoint{BucketIdx: int64(i), TotalRequests: 2, SuccessRequests: 2}
	}
	// 桶 55：1 次快速/中速取消（0 次慢取消），按比例 100%，但与慢取消无关
	buckets[55] = ShortBucketPoint{
		BucketIdx: 55, TotalRequests: 1, SuccessRequests: 0,
		ErrorDetails: SLABucketErrorDetails{CancelledRequests: 1, StatusCounts: map[int]uint64{499: 1}},
	}
	// 桶 58：2 次慢取消（2/3 = 66.7%）
	buckets[58] = ShortBucketPoint{
		BucketIdx: 58, TotalRequests: 3, SuccessRequests: 1,
		ErrorDetails: SLABucketErrorDetails{CancelledRequests: 2, SlowCancelledRequests: 2, StatusCounts: map[int]uint64{499: 2}},
	}
	// 桶 59：1 次慢取消（1/3 = 33.3%）
	buckets[59] = ShortBucketPoint{
		BucketIdx: 59, TotalRequests: 3, SuccessRequests: 2,
		ErrorDetails: SLABucketErrorDetails{CancelledRequests: 1, SlowCancelledRequests: 1, StatusCounts: map[int]uint64{499: 1}},
	}

	stats := evaluateSLACancellations(buckets, 60, 5, 1, 5, 30)
	if !stats.triggered() || !stats.slowActive {
		t.Fatalf("近 5m 3 次慢取消且最新 2m 有慢取消应触发，实际 %+v", stats)
	}
	desc := formatSLACancellationEvidence(stats, now, 60, 1)
	if !strings.Contains(desc, "2/3（66.67%）") {
		t.Fatalf("无桶达 shortMinReq 时最差短窗应优先选择实际慢取消桶 2/3，实际: %s", desc)
	}
}

func TestFormatSLACycleAlertsBrief(t *testing.T) {
	if got := formatSLACycleAlertsBrief(nil, 8); got != "" {
		t.Fatalf("空列表应返回空串，实际 %q", got)
	}
	now := time.Now()
	a1 := buildInterfaceSLAAlert(SLAAlertIfaceCancelRate, "info", "P3", "10.0.8.167", "/api/a", "svc-a", "", "sum", "desc", now)
	a2 := buildServiceSLAAlert("服务P95延迟波动超标", "critical", "P1", "svc-b", "10.0.8.167", ReleaseCheckResult{}, "", "sum", "desc", now)
	a3 := buildServiceSLAAlert("服务P99错误率超标", "critical", "P1", "svc-c", "10.0.8.167", ReleaseCheckResult{}, "", "sum", "desc", now)

	got2 := formatSLACycleAlertsBrief([]template.Alert{a1, a2}, 8)
	want2 := " [P3 接口客户端取消率超标 10.0.8.167/api/a; P1 服务P95延迟波动超标 svc-b]"
	if got2 != want2 {
		t.Fatalf("got %q, want %q", got2, want2)
	}

	gotTrunc := formatSLACycleAlertsBrief([]template.Alert{a1, a2, a3}, 2)
	if !strings.Contains(gotTrunc, "...共 3 条]") {
		t.Fatalf("超限应截断并附总条数，实际 %q", gotTrunc)
	}
}

func TestNginxSLARestartPreservesActiveAlertsAndDuration(t *testing.T) {
	t0 := time.Now().Add(-30 * time.Minute).Truncate(time.Second)
	pipe := newTestPipeline(t, time.Hour, nil)
	if _, err := pipe.Silences().Add(&Silence{
		Matchers: []*LabelMatcher{{Name: "path", Value: "/api/silenced", IsEqual: true}},
		StartsAt: t0.Add(-time.Minute),
		EndsAt:   t0.Add(2 * time.Hour),
		Comment:  "keep silenced across restart",
	}); err != nil {
		t.Fatalf("Add silence failed: %v", err)
	}

	firingAlert := buildInterfaceSLAAlert(SLAAlertIfaceCancelRate, "info", "P3", "10.0.8.167", "/api/firing", "svc-a", "", "sum", "desc", t0)
	silencedAlert := buildInterfaceSLAAlert(SLAAlertIfaceCancelRate, "info", "P3", "10.0.8.167", "/api/silenced", "svc-b", "", "sum", "desc", t0)

	// 模拟重启前已进入活跃状态的告警（一条已通知、一条被静默）
	svcBefore := NewNginxMonitorAlertService(nil, nil, nil, nil)
	for i := 0; i < 3; i++ {
		cands := []template.Alert{firingAlert, silencedAlert}
		reconciled := svcBefore.reconcileCycleAlerts(cands, 3, 5, t0.Add(time.Duration(i)*time.Minute))
		pipe.ProcessCycle("nginx", reconciled)
	}
	if got := pipe.ActiveAlerts(); len(got) != 2 {
		t.Fatalf("重启前应有 2 条活跃告警，实际 %d", len(got))
	}

	// 模拟重启/主备切换：构造全新 NginxMonitorAlertService（eval 状态为空）但共享持久化后的 AlertPipeline
	restartNow := t0.Add(15 * time.Minute)
	svcAfter := NewNginxMonitorAlertService(nil, nil, nil, nil)
	svcAfter.evalMu.Lock()
	seeded := svcAfter.seedFromPipelineLocked(pipe, 5)
	candsAfter := []template.Alert{
		buildInterfaceSLAAlert(SLAAlertIfaceCancelRate, "info", "P3", "10.0.8.167", "/api/firing", "svc-a", "", "sum", "desc", restartNow),
		buildInterfaceSLAAlert(SLAAlertIfaceCancelRate, "info", "P3", "10.0.8.167", "/api/silenced", "svc-b", "", "sum", "desc", restartNow),
	}
	reconciled1 := svcAfter.reconcileCycleAlerts(candsAfter, 3, 5, restartNow)
	svcAfter.evalMu.Unlock()
	if seeded != 2 {
		t.Fatalf("期望从管道预热 2 条活跃告警，实际 %d", seeded)
	}
	out1 := pipe.ProcessCycle("nginx", reconciled1)
	if len(out1) != 0 {
		t.Fatalf("重启后首个周期不应误发 resolved 或重复 firing，实际 %+v", out1)
	}
	activeAfter := pipe.ActiveAlerts()
	if len(activeAfter) != 2 {
		t.Fatalf("重启后首个周期应保留 2 条活跃告警，实际 %d", len(activeAfter))
	}
	for _, act := range activeAfter {
		if !act.StartsAt.Equal(t0) {
			t.Fatalf("重启后告警 %s StartsAt 应保持 %s，实际 %s", act.Labels["path"], t0, act.StartsAt)
		}
	}
	for _, r := range reconciled1 {
		if !r.StartsAt.Equal(t0) {
			t.Fatalf("reconcileCycleAlerts 输出告警 %s StartsAt 应保持 %s，实际 %s", r.Labels["path"], t0, r.StartsAt)
		}
	}

	// 模拟重启后两条告警连续 5 轮真正消失，第 5 轮应正常恢复并保留原始 StartsAt=t0
	for step := 1; step <= 5; step++ {
		ts := restartNow.Add(time.Duration(step) * time.Minute)
		svcAfter.evalMu.Lock()
		rec := svcAfter.reconcileCycleAlerts(nil, 3, 5, ts)
		svcAfter.evalMu.Unlock()
		out := pipe.ProcessCycle("nginx", rec)
		if step < 5 && len(out) != 0 {
			t.Fatalf("第 %d 轮未满 resolve_cycles=5 不应提前恢复，实际 %+v", step, out)
		}
		if step == 5 {
			if len(out) != 1 || out[0].Status != "resolved" || out[0].Labels["path"] != "/api/firing" {
				t.Fatalf("第 5 轮应仅对已通知告警产出 1 条 resolved，实际 %+v", out)
			}
			if !out[0].StartsAt.Equal(t0) {
				t.Fatalf("恢复通知 StartsAt 应保留原始 %s，实际 %s", t0, out[0].StartsAt)
			}
		}
	}
	if rem := pipe.ActiveAlerts(); len(rem) != 0 {
		t.Fatalf("全部恢复后不应有残留活跃告警，实际 %d", len(rem))
	}
}
