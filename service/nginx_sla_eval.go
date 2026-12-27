package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/prometheus/alertmanager/template"
)

const (
	SLAAlertIface5xxP1      = "接口5xx错误率超标(P1)"
	SLAAlertIface5xxP2      = "接口5xx错误率超标(P2)"
	SLAAlertSvc5xxP1        = "服务5xx错误率超标(P1)"
	SLAAlertSvc5xxP2        = "服务5xx错误率超标(P2)"
	SLAAlertIfaceLatencyP1  = "接口P95延迟劣化(P1)"
	SLAAlertIfaceLatencyP2  = "接口P95延迟劣化(P2)"
	SLAAlertSvcLatencyP1    = "服务P95延迟劣化(P1)"
	SLAAlertSvcLatencyP2    = "服务P95延迟劣化(P2)"
	SLAAlertIfaceSlowCancel = "接口客户端慢取消超标"
	SLAAlertSvcSlowCancel   = "服务客户端慢取消超标"
	SLAAlertIfaceClient4xx  = "接口4xx异常超标"
	SLAAlertSvcClient4xx    = "服务4xx异常超标"
)

const slaServiceLatencyMinP95FloorMs = 3000.0

type slaWindowView struct {
	curTotal   uint64
	curSuccess uint64
	curP95     float64
	baseTotal  uint64
	baseP95    float64
	details    SLAWindowStatusDetails
}

func viewFromIfaceWindow(w *InterfaceSLAWindow) slaWindowView {
	return slaWindowView{
		curTotal: w.CurTotal, curSuccess: w.CurSuccess, curP95: w.CurP95,
		baseTotal: w.BaseTotal, baseP95: w.BaseP95, details: w.StatusDetails,
	}
}

func viewFromSvcWindow(w *ServiceSLAWindow) slaWindowView {
	return slaWindowView{
		curTotal: w.CurTotal, curSuccess: w.CurSuccess, curP95: w.CurP95,
		baseTotal: w.BaseTotal, baseP95: w.BaseP95, details: w.StatusDetails,
	}
}

type slaHitOutcome struct {
	evaluated     bool
	hit           bool
	priority      string
	severity      string
	value         float64
	count         uint64
	denominator   uint64
	curP95        float64
	baseP95       float64
	ydayP95       float64
	vsBase        float64
	vsYday        float64
	floorP1       bool
	statusCounts  map[int]uint64
	curTotal      uint64
	curSuccess    uint64
	cancelled     uint64
	domain        string
	path          string
	addr          string
	svc           string
	sampleDetail  string
	evidenceLines string
}

func priorityRank(p string) int {
	switch p {
	case "P1":
		return 1
	case "P2":
		return 2
	case "P3":
		return 3
	default:
		return 9
	}
}

func formatStatusBreakdown(counts map[int]uint64, minStatus, maxStatus, skipStatus int) string {
	if len(counts) == 0 {
		return ""
	}
	codes := make([]int, 0, len(counts))
	for code, cnt := range counts {
		if cnt == 0 || code < minStatus || code > maxStatus || code == skipStatus {
			continue
		}
		codes = append(codes, code)
	}
	sort.Ints(codes)
	parts := make([]string, 0, len(codes))
	for _, code := range codes {
		parts = append(parts, fmt.Sprintf("%d×%d", code, counts[code]))
	}
	return strings.Join(parts, "、")
}

func eval5xxWindow(v slaWindowView, minReqs uint64, s MonitorSLASettings, evalMins int) slaHitOutcome {
	cancelled := min(v.curTotal-min(v.curTotal, v.curSuccess), v.details.Total499)
	effTotal := v.curTotal - cancelled
	if v.curTotal < minReqs || effTotal < minReqs || effTotal == 0 {
		return slaHitOutcome{}
	}
	count := v.details.Total5xx
	rate := float64(count) / float64(effTotal)
	out := slaHitOutcome{
		evaluated: true, value: rate, count: count, denominator: effTotal,
		curTotal: v.curTotal, curSuccess: v.curSuccess, cancelled: cancelled,
		statusCounts: v.details.StatusCounts,
	}
	if count < s.Error5xxMinCount {
		return out
	}
	var thresh float64
	switch {
	case rate > s.Error5xxRateP1:
		out.hit, out.priority, out.severity, thresh = true, "P1", "critical", s.Error5xxRateP1
	case rate > s.Error5xxRateP2:
		out.hit, out.priority, out.severity, thresh = true, "P2", "warning", s.Error5xxRateP2
	default:
		return out
	}
	out.sampleDetail = fmt.Sprintf("5xx %.2f%%（%d/%d，阈值 >%.2f%%）", rate*100, count, effTotal, thresh*100)
	line1 := fmt.Sprintf("• 近 %dm 5xx 错误率: %.2f%%（%d/%d，阈值 > %.2f%%）", evalMins, rate*100, count, effTotal, thresh*100)
	if bd := formatStatusBreakdown(v.details.StatusCounts, 500, 599, -1); bd != "" {
		line1 += "，HTTP " + bd
	}
	line2 := fmt.Sprintf("• 近 %dm 原始请求 %d 次（总体成功率 %.2f%%", evalMins, v.curTotal, float64(v.curSuccess)/float64(v.curTotal)*100)
	if cancelled > 0 {
		line2 += fmt.Sprintf("，已扣除 499 取消 %d 次", cancelled)
	}
	line2 += "）"
	out.evidenceLines = line1 + "\n" + line2
	return out
}

func evalLatencyWindow(
	v slaWindowView, ydayP95 float64, hasYday bool,
	minReqs uint64, minP95Ms float64, s MonitorSLASettings,
	evalMins, baseMins int,
) slaHitOutcome {
	curMs := v.curP95 * 1000
	if v.curTotal < minReqs || v.baseTotal < minReqs || curMs < minP95Ms || v.baseP95 <= 0 || !hasYday || ydayP95 <= 0 {
		return slaHitOutcome{}
	}
	vsBase := (v.curP95 - v.baseP95) / v.baseP95
	vsYday := (v.curP95 - ydayP95) / ydayP95
	deltaBaseMs := (v.curP95 - v.baseP95) * 1000
	deltaYdayMs := (v.curP95 - ydayP95) * 1000

	out := slaHitOutcome{
		evaluated: true, value: vsBase, curTotal: v.curTotal,
		curP95: v.curP95, baseP95: v.baseP95, ydayP95: ydayP95,
		vsBase: vsBase, vsYday: vsYday,
	}
	hitsP2 := vsBase > s.LatencyIncreaseP2 && vsYday > s.LatencyIncreaseP2 &&
		deltaBaseMs >= s.LatencyMinDeltaMs && deltaYdayMs >= s.LatencyMinDeltaMs
	if !hitsP2 {
		return out
	}
	relP1 := vsBase > s.LatencyIncreaseP1 && vsYday > s.LatencyIncreaseP1
	floorP1 := s.LatencyP1FloorMs > 0 && curMs >= s.LatencyP1FloorMs
	out.hit = true
	out.floorP1 = floorP1 && !relP1
	if relP1 || floorP1 {
		out.priority, out.severity = "P1", "critical"
	} else {
		out.priority, out.severity = "P2", "warning"
	}
	thresh := s.LatencyIncreaseP2
	if relP1 {
		thresh = s.LatencyIncreaseP1
	}
	out.sampleDetail = fmt.Sprintf("当前 %.0fms（较基线 +%.0f%%，较昨日 +%.0f%%）", curMs, vsBase*100, vsYday*100)
	var b strings.Builder
	b.WriteString(fmt.Sprintf("• 近 %dm P95 延迟: %.3fs（请求数 %d 次", evalMins, v.curP95, v.curTotal))
	if out.floorP1 {
		b.WriteString(fmt.Sprintf("，触发 P1 绝对兜底 ≥ %.0fms", s.LatencyP1FloorMs))
	}
	b.WriteString("）\n")
	b.WriteString(fmt.Sprintf("• 较基线 %dm P95(%.3fs): +%.1f%%（阈值 > %.0f%%）\n", baseMins, v.baseP95, vsBase*100, thresh*100))
	b.WriteString(fmt.Sprintf("• 较昨日同时段 P95(%.3fs): +%.1f%%（阈值 > %.0f%%）", ydayP95, vsYday*100, thresh*100))
	out.evidenceLines = b.String()
	return out
}

func evalSlowCancelWindow(v slaWindowView, minReqs uint64, s MonitorSLASettings, evalMins int) slaHitOutcome {
	if v.curTotal < minReqs {
		return slaHitOutcome{}
	}
	count := v.details.Slow499
	rate := float64(count) / float64(v.curTotal)
	out := slaHitOutcome{
		evaluated: true, value: rate, count: count, denominator: v.curTotal,
		curTotal: v.curTotal,
	}
	if count < s.SlowCancelMinCount || rate <= s.SlowCancelRateP3 {
		return out
	}
	out.hit, out.priority, out.severity = true, "P3", "info"
	out.sampleDetail = fmt.Sprintf("慢499 %.2f%%（%d/%d，≥%.1fs）", rate*100, count, v.curTotal, s.SlowCancelMinSeconds)
	out.evidenceLines = fmt.Sprintf("• 近 %dm HTTP 499 慢取消（耗时 ≥ %.1fs）: %d/%d（%.2f%%，阈值 > %.2f%%）",
		evalMins, s.SlowCancelMinSeconds, count, v.curTotal, rate*100, s.SlowCancelRateP3*100)
	return out
}

func evalClient4xxWindow(v slaWindowView, minReqs uint64, s MonitorSLASettings, evalMins int) slaHitOutcome {
	if v.curTotal < minReqs {
		return slaHitOutcome{}
	}
	count := v.details.Total4xx
	skip := 499
	note := "已剔除 499"
	if s.Client4xxIgnore404 {
		count = v.details.Total4xxNo404
		skip = 404
		note = "已忽略 404 与 499"
	}
	rate := float64(count) / float64(v.curTotal)
	out := slaHitOutcome{
		evaluated: true, value: rate, count: count, denominator: v.curTotal,
		curTotal: v.curTotal, statusCounts: v.details.StatusCounts,
	}
	if count < s.Client4xxMinCount || rate <= s.Client4xxRateP3 {
		return out
	}
	out.hit, out.priority, out.severity = true, "P3", "info"
	out.sampleDetail = fmt.Sprintf("4xx %.2f%%（%d/%d）", rate*100, count, v.curTotal)
	line := fmt.Sprintf("• 近 %dm 客户端 4xx 异常（%s）: %d/%d（%.2f%%，阈值 > %.2f%%）",
		evalMins, note, count, v.curTotal, rate*100, s.Client4xxRateP3*100)
	if bd := formatStatusBreakdown(v.details.StatusCounts, 400, 498, skip); bd != "" {
		line += "，HTTP " + bd
	}
	out.evidenceLines = line
	return out
}

func sortHitsForTop3(hits []slaHitOutcome) []slaHitOutcome {
	cp := append([]slaHitOutcome(nil), hits...)
	sort.Slice(cp, func(i, j int) bool {
		ri, rj := priorityRank(cp[i].priority), priorityRank(cp[j].priority)
		if ri != rj {
			return ri < rj
		}
		if cp[i].value != cp[j].value {
			return cp[i].value > cp[j].value
		}
		if cp[i].count != cp[j].count {
			return cp[i].count > cp[j].count
		}
		return cp[i].addr < cp[j].addr
	})
	return cp
}

func formatTop3HitInterfaces(hits []slaHitOutcome) string {
	sorted := sortHitsForTop3(hits)
	limit := min(3, len(sorted))
	var b strings.Builder
	b.WriteString(fmt.Sprintf("\n• 异常接口 Top %d（共 %d 个）:", limit, len(sorted)))
	for i := 0; i < limit; i++ {
		b.WriteString(fmt.Sprintf("\n  %d. %s（%s）", i+1, sorted[i].addr, sorted[i].sampleDetail))
	}
	return b.String()
}

// adaptSeriesToWindows 将 legacy InterfaceSeries/ServiceSeries 适配为 v2 窗口快照（供历史入参兼容）。
func adaptSeriesToWindows(in SLAEvaluationInput, evalMins, longMins int) (map[string]*InterfaceSLAWindow, map[string]*ServiceSLAWindow) {
	shortMins := in.Settings.ShortWindowMinutes
	if shortMins <= 0 {
		shortMins = 1
	}
	_, numSlots, _ := effectiveSLABucketWindow(shortMins, longMins)
	evalSlots := max(1, (evalMins+shortMins-1)/shortMins)
	if evalSlots >= numSlots {
		evalSlots = max(1, numSlots-1)
	}
	curStartIdx := int64(numSlots - evalSlots)

	accBuckets := func(buckets []ShortBucketPoint) (curTot, curSucc uint64, curP95 float64, baseTot uint64, baseP95 float64, det SLAWindowStatusDetails) {
		var curP95Sum, baseP95Sum float64
		var curP95N, baseP95N int
		for _, b := range buckets {
			if b.BucketIdx < 0 || b.BucketIdx >= int64(numSlots) {
				continue
			}
			if b.BucketIdx >= curStartIdx {
				curTot += b.TotalRequests
				curSucc += b.SuccessRequests
				if b.P95 > 0 {
					curP95Sum += b.P95
					curP95N++
				}
				det.Total499 += b.ErrorDetails.CancelledRequests
				det.Slow499 += b.ErrorDetails.SlowCancelledRequests
				if len(b.ErrorDetails.StatusCounts) > 0 {
					if det.StatusCounts == nil {
						det.StatusCounts = make(map[int]uint64)
					}
					for st, cnt := range b.ErrorDetails.StatusCounts {
						det.StatusCounts[st] += cnt
						if st >= 500 && st < 600 {
							det.Total5xx += cnt
						} else if st >= 400 && st < 500 && st != 499 {
							det.Total4xx += cnt
							if st != 404 {
								det.Total4xxNo404 += cnt
							}
						}
					}
				} else if b.TotalRequests > b.SuccessRequests {
					nonSucc := b.TotalRequests - b.SuccessRequests
					if nonSucc > b.ErrorDetails.CancelledRequests {
						det.Total5xx += nonSucc - b.ErrorDetails.CancelledRequests
					}
				}
			} else {
				baseTot += b.TotalRequests
				if b.P95 > 0 {
					baseP95Sum += b.P95
					baseP95N++
				}
			}
		}
		if curP95N > 0 {
			curP95 = curP95Sum / float64(curP95N)
		}
		if baseP95N > 0 {
			baseP95 = baseP95Sum / float64(baseP95N)
		}
		return
	}

	ifaces := make(map[string]*InterfaceSLAWindow, len(in.InterfaceSeries))
	for k, s := range in.InterfaceSeries {
		if s == nil {
			continue
		}
		ct, cs, cp, bt, bp, det := accBuckets(s.Buckets)
		ifaces[k] = &InterfaceSLAWindow{
			Domain: s.Domain, Path: s.Path, CurTotal: ct, CurSuccess: cs, CurP95: cp,
			BaseTotal: bt, BaseP95: bp, StatusDetails: det,
		}
	}
	svcs := make(map[string]*ServiceSLAWindow, len(in.ServiceSeries))
	for k, s := range in.ServiceSeries {
		if s == nil {
			continue
		}
		ct, cs, cp, bt, bp, det := accBuckets(s.Buckets)
		svcs[k] = &ServiceSLAWindow{
			Service: s.Service, Entrances: append([]string(nil), s.Entrances...),
			CurTotal: ct, CurSuccess: cs, CurP95: cp, BaseTotal: bt, BaseP95: bp, StatusDetails: det,
		}
	}
	return ifaces, svcs
}

type slaRuleMeta struct {
	id         string
	ifaceNames map[string]string
	svcNames   map[string]string
	summaryTag string
}

var slaRuleMetas = [4]slaRuleMeta{
	{
		id:         "error_5xx",
		ifaceNames: map[string]string{"P1": SLAAlertIface5xxP1, "P2": SLAAlertIface5xxP2},
		svcNames:   map[string]string{"P1": SLAAlertSvc5xxP1, "P2": SLAAlertSvc5xxP2},
		summaryTag: "5xx错误率超标",
	},
	{
		id:         "latency_p95",
		ifaceNames: map[string]string{"P1": SLAAlertIfaceLatencyP1, "P2": SLAAlertIfaceLatencyP2},
		svcNames:   map[string]string{"P1": SLAAlertSvcLatencyP1, "P2": SLAAlertSvcLatencyP2},
		summaryTag: "P95延迟劣化",
	},
	{
		id:         "slow_cancel",
		ifaceNames: map[string]string{"P3": SLAAlertIfaceSlowCancel},
		svcNames:   map[string]string{"P3": SLAAlertSvcSlowCancel},
		summaryTag: "客户端慢取消超标",
	},
	{
		id:         "client_4xx",
		ifaceNames: map[string]string{"P3": SLAAlertIfaceClient4xx},
		svcNames:   map[string]string{"P3": SLAAlertSvcClient4xx},
		summaryTag: "4xx异常超标",
	},
}

func effectiveSLAv2Window(s MonitorSLASettings) (evalMins, longMins int, minReqs uint64) {
	evalMins = s.EvalWindowMinutes
	if evalMins <= 0 {
		evalMins = s.ShortWindowMinutes
	}
	if evalMins <= 0 {
		evalMins = 10
	}
	longMins = s.LongWindowMinutes
	if longMins < evalMins*2 {
		longMins = max(60, evalMins*2)
	}
	minReqs = s.MinRequests
	if minReqs == 0 {
		minReqs = 50
	}
	return evalMins, longMins, minReqs
}

// EvaluateSLASnapshot 基于合并窗口快照执行 4 类 SLA 规则评估与「接口→服务」自动收敛。
func EvaluateSLASnapshot(ctx context.Context, in SLAEvaluationInput) ([]template.Alert, *SLAAlertEvalSummary) {
	settings := in.Settings
	if settings.RuleSchemaVersion < 2 {
		settings.backfillV2Defaults()
	}
	evalMins, longMins, minReqs := effectiveSLAv2Window(settings)
	baseMins := longMins - evalMins

	ifaceWindows := in.InterfaceWindows
	svcWindows := in.ServiceWindows
	if len(ifaceWindows) == 0 && len(svcWindows) == 0 && (len(in.InterfaceSeries) > 0 || len(in.ServiceSeries) > 0) {
		ifaceWindows, svcWindows = adaptSeriesToWindows(in, evalMins, longMins)
	}

	cancelNote := fmt.Sprintf("近 %dm 慢499（≥%.1fs，次数 ≥%d）", evalMins, settings.SlowCancelMinSeconds, settings.SlowCancelMinCount)
	c4xxNote := fmt.Sprintf("近 %dm 4xx（忽略499，次数 ≥%d）", evalMins, settings.Client4xxMinCount)
	if settings.Client4xxIgnore404 {
		c4xxNote = fmt.Sprintf("近 %dm 4xx（忽略404/499，次数 ≥%d）", evalMins, settings.Client4xxMinCount)
	}

	rules := []SLARulePosture{
		{
			RuleID: "error_5xx", Name: "5xx 服务端错误率", Scope: "service", Category: "error_5xx",
			Priority: "P2", Severity: "warning", Enabled: settings.Error5xxEnabled,
			Threshold: settings.Error5xxRateP2, ThresholdP1: settings.Error5xxRateP1,
			WindowDesc: fmt.Sprintf("近 %dm 5xx 错误率（样本 ≥%d 且 5xx ≥%d）", evalMins, minReqs, settings.Error5xxMinCount),
			Samples:    []SLARuleTriggerSample{},
		},
		{
			RuleID: "latency_p95", Name: "P95 响应延迟劣化", Scope: "service", Category: "latency_p95",
			Priority: "P2", Severity: "warning", Enabled: settings.LatencyEnabled,
			Threshold: settings.LatencyIncreaseP2, ThresholdP1: settings.LatencyIncreaseP1,
			WindowDesc: fmt.Sprintf("近 %dm vs 基线 %dm & 昨日(±%dm)", evalMins, baseMins, settings.YesterdayPadMinutes),
			Samples:    []SLARuleTriggerSample{},
		},
		{
			RuleID: "slow_cancel", Name: "慢 499 客户端取消", Scope: "service", Category: "slow_cancel",
			Priority: "P3", Severity: "info", Enabled: settings.SlowCancelEnabled,
			Threshold: settings.SlowCancelRateP3, WindowDesc: cancelNote, Samples: []SLARuleTriggerSample{},
		},
		{
			RuleID: "client_4xx", Name: "客户端 4xx 异常", Scope: "service", Category: "client_4xx",
			Priority: "P3", Severity: "info", Enabled: settings.Client4xxEnabled,
			Threshold: settings.Client4xxRateP3, WindowDesc: c4xxNote, Samples: []SLARuleTriggerSample{},
		},
	}

	ifaceKeys := make([]string, 0, len(ifaceWindows))
	for k := range ifaceWindows {
		ifaceKeys = append(ifaceKeys, k)
	}
	sort.Strings(ifaceKeys)

	domainActiveServices := make(map[string]struct{})
	unattributedHits := make([][]slaHitOutcome, 4)
	svcHits := make([]map[string][]slaHitOutcome, 4)
	for i := range svcHits {
		svcHits[i] = make(map[string][]slaHitOutcome)
	}

	for _, key := range ifaceKeys {
		w := ifaceWindows[key]
		if w == nil {
			continue
		}
		if in.DomainFilter == EmptyDomainSentinel {
			if w.Domain != "" {
				continue
			}
		} else if in.DomainFilter != "" && w.Domain != in.DomainFilter {
			continue
		}
		if settings.IsPathExcluded(w.Path) {
			continue
		}
		var svcName string
		if attr, ok := in.PathAttributions[w.Path]; ok {
			svcName = attr.Service
			if svcName != "" {
				domainActiveServices[svcName] = struct{}{}
			}
		}
		if IsStaticOrNoisePath(w.Path) {
			continue
		}

		v := viewFromIfaceWindow(w)
		addr := formatInterfaceAddr(w.Domain, w.Path)
		recordOutcome := func(ruleIdx int, res slaHitOutcome) {
			if res.evaluated {
				rules[ruleIdx].EvaluatedCount++
			}
			if !res.hit {
				return
			}
			res.domain, res.path, res.addr, res.svc = w.Domain, w.Path, addr, svcName
			if svcName == "" {
				unattributedHits[ruleIdx] = append(unattributedHits[ruleIdx], res)
			} else {
				svcHits[ruleIdx][svcName] = append(svcHits[ruleIdx][svcName], res)
			}
		}

		if settings.Error5xxEnabled {
			recordOutcome(0, eval5xxWindow(v, minReqs, settings, evalMins))
		}
		if settings.LatencyEnabled && !settings.IsLatencyExemptPath(w.Path) {
			ydayP95, hasYday := in.InterfaceYdayP95[key]
			recordOutcome(1, evalLatencyWindow(v, ydayP95, hasYday, minReqs, settings.LatencyMinP95Ms, settings, evalMins, baseMins))
		}
		if settings.SlowCancelEnabled {
			recordOutcome(2, evalSlowCancelWindow(v, minReqs, settings, evalMins))
		}
		if settings.Client4xxEnabled {
			recordOutcome(3, evalClient4xxWindow(v, minReqs, settings, evalMins))
		}
	}

	svcSet := make(map[string]struct{}, len(svcWindows))
	for svc := range svcWindows {
		svcSet[svc] = struct{}{}
	}
	for _, m := range svcHits {
		for svc := range m {
			svcSet[svc] = struct{}{}
		}
	}
	svcNames := make([]string, 0, len(svcSet))
	for svc := range svcSet {
		if in.DomainFilter != "" {
			if _, active := domainActiveServices[svc]; !active {
				continue
			}
		}
		svcNames = append(svcNames, svc)
	}
	sort.Strings(svcNames)

	releaseMemo := make(map[string]ReleaseCheckResult)
	lookupRelease := func(svc string) ReleaseCheckResult {
		if cached, ok := releaseMemo[svc]; ok {
			return cached
		}
		var res ReleaseCheckResult
		if in.ReleaseChecker != nil {
			res = in.ReleaseChecker.CheckRecentRelease(ctx, svc, settings.OpsReleaseLookbackHours)
		} else {
			res = ReleaseCheckResult{
				Service:       svc,
				LookbackHours: settings.OpsReleaseLookbackHours,
				Source:        "unconfigured",
				Summary:       fmt.Sprintf("近 %dh 发布核查：未配置发布核查器", settings.OpsReleaseLookbackHours),
			}
		}
		releaseMemo[svc] = res
		return res
	}

	var alerts []template.Alert
	emitIfaceAlert := func(ruleIdx int, h slaHitOutcome) {
		meta := slaRuleMetas[ruleIdx]
		name := meta.ifaceNames[h.priority]
		summary := fmt.Sprintf("接口异常告警 [%s·%s] %s", h.priority, meta.summaryTag, h.addr)
		if ruleIdx >= 2 {
			summary = name + " " + h.addr
		}
		desc := formatSLAInterfaceEvidence(h.addr, h.svc, h.evidenceLines)
		alerts = append(alerts, buildInterfaceSLAAlert(name, h.severity, h.priority, h.domain, h.path, h.svc, in.ProjectName, summary, desc, in.Now))
		if h.priority == "P1" {
			rules[ruleIdx].Priority, rules[ruleIdx].Severity = "P1", "critical"
		}
		appendRuleSample(&rules[ruleIdx], SLARuleTriggerSample{
			Target: h.addr, Service: h.svc, CurrentValue: h.value, Detail: h.sampleDetail,
		})
	}

	emitSvcAlert := func(ruleIdx int, svc string, svcW *ServiceSLAWindow, svcRes slaHitOutcome, hits []slaHitOutcome) {
		meta := slaRuleMetas[ruleIdx]
		priority := svcRes.priority
		severity := svcRes.severity
		value := svcRes.value
		detail := svcRes.sampleDetail
		evidence := svcRes.evidenceLines
		if len(hits) > 0 {
			sorted := sortHitsForTop3(hits)
			best := sorted[0]
			if priority == "" || priorityRank(best.priority) < priorityRank(priority) {
				priority, severity = best.priority, best.severity
			}
			if !svcRes.hit {
				value, detail, evidence = best.value, best.sampleDetail, best.evidenceLines
			}
		}
		entranceDesc := "-"
		if svcW != nil && len(svcW.Entrances) > 0 {
			entrances := append([]string(nil), svcW.Entrances...)
			sort.Strings(entrances)
			entranceDesc = strings.Join(entrances, ", ")
		}
		var rel ReleaseCheckResult
		mixDowngrade := false
		if priority == "P1" {
			rel = lookupRelease(svc)
			if reason := in.latencyMix[svc]; ruleIdx == 1 && len(hits) == 0 && reason != "" &&
				rel.Checked && !rel.HasRelease && rel.Error == "" {
				priority, severity = "P2", "warning"
				mixDowngrade = true
				detail += "；" + reason
				evidence += "\n• " + reason
			}
		}
		name := meta.svcNames[priority]
		summary := fmt.Sprintf("服务异常告警 [%s·服务%s] %s", priority, meta.summaryTag, svc)
		if ruleIdx >= 2 {
			summary = name + " " + svc
		}
		desc := fmt.Sprintf("• 服务名称: %s（覆盖入口: %s）\n%s", svc, entranceDesc, evidence)
		if len(hits) > 0 {
			desc += formatTop3HitInterfaces(hits)
		}
		if priority == "P1" && rel.Summary != "" {
			desc += "\n• " + rel.Summary
		}
		alert := buildServiceSLAAlert(name, severity, priority, svc, entranceDesc, rel, in.ProjectName, summary, desc, in.Now)
		if mixDowngrade {
			alert.Annotations[latencyMixAt] = in.Now.Format(time.RFC3339)
		}
		alerts = append(alerts, alert)
		if priority == "P1" {
			rules[ruleIdx].Priority, rules[ruleIdx].Severity = "P1", "critical"
		}
		appendRuleSample(&rules[ruleIdx], SLARuleTriggerSample{
			Target: svc, Service: svc, CurrentValue: value, Detail: detail, ReleaseInfo: rel.Summary,
		})
	}

	ruleEnabled := [4]bool{settings.Error5xxEnabled, settings.LatencyEnabled, settings.SlowCancelEnabled, settings.Client4xxEnabled}
	svcMinP95Ms := max(settings.LatencyMinP95Ms, slaServiceLatencyMinP95FloorMs)

	for ruleIdx := 0; ruleIdx < 4; ruleIdx++ {
		if !ruleEnabled[ruleIdx] {
			continue
		}
		for _, h := range unattributedHits[ruleIdx] {
			emitIfaceAlert(ruleIdx, h)
		}
		for _, svc := range svcNames {
			hits := svcHits[ruleIdx][svc]
			if len(hits) == 1 {
				emitIfaceAlert(ruleIdx, hits[0])
				continue
			}
			svcW := svcWindows[svc]
			var svcRes slaHitOutcome
			if svcW != nil {
				v := viewFromSvcWindow(svcW)
				switch ruleIdx {
				case 0:
					svcRes = eval5xxWindow(v, minReqs, settings, evalMins)
				case 1:
					ydayP95, hasYday := in.ServiceYdayP95[svc]
					svcRes = evalLatencyWindow(v, ydayP95, hasYday, minReqs, svcMinP95Ms, settings, evalMins, baseMins)
				case 2:
					svcRes = evalSlowCancelWindow(v, minReqs, settings, evalMins)
				case 3:
					svcRes = evalClient4xxWindow(v, minReqs, settings, evalMins)
				}
			}
			if len(hits) >= 2 {
				if ruleIdx == 1 && svcW != nil && svcW.CurP95*1000 < svcMinP95Ms {
					for _, h := range hits {
						emitIfaceAlert(ruleIdx, h)
					}
					continue
				}
				emitSvcAlert(ruleIdx, svc, svcW, svcRes, hits)
				continue
			}
			// len(hits) == 0: 仅当服务聚合窗口本身命中时触发服务级告警（覆盖 REST 动态 ID 路径等场景）
			if svcRes.evaluated {
				rules[ruleIdx].EvaluatedCount++
			}
			if svcRes.hit {
				emitSvcAlert(ruleIdx, svc, svcW, svcRes, nil)
			}
		}
	}

	totalTriggered := 0
	for i := range rules {
		totalTriggered += rules[i].TriggeredCount
	}
	evalSummary := &SLAAlertEvalSummary{
		AlertEnabled:       settings.AlertEnabled,
		EvaluatedAt:        in.Now.Format(time.RFC3339),
		EvalWindowMinutes:  evalMins,
		ShortWindowMinutes: evalMins,
		LongWindowMinutes:  longMins,
		YesterdayPadMins:   settings.YesterdayPadMinutes,
		TotalTriggered:     totalTriggered,
		Rules:              rules,
	}
	return alerts, evalSummary
}

func appendRuleSample(r *SLARulePosture, sample SLARuleTriggerSample) {
	r.TriggeredCount++
	if len(r.Samples) < 10 {
		r.Samples = append(r.Samples, sample)
	}
}

func formatSLAInterfaceEvidence(addr, svcName, evidence string) string {
	desc := fmt.Sprintf("• 接口地址: %s\n", addr)
	if svcName != "" {
		desc += fmt.Sprintf("• 所属服务: %s\n", svcName)
	}
	return desc + evidence
}

// buildInterfaceSLAAlert 构造接口级 SLA 告警（动态归属服务置于 Annotations，保持 alertKey 指纹稳定）。
func buildInterfaceSLAAlert(name, severity, priority, domain, reqPath, svcName, projectName, summary, description string, now time.Time) template.Alert {
	addr := formatInterfaceAddr(domain, reqPath)
	labels := template.KV{
		"alertname":  name,
		"severity":   severity,
		"priority":   priority,
		"level":      "interface",
		"instance":   domain,
		"path":       reqPath,
		"alert_type": "nginx_performance",
		"source":     "clickhouse",
	}
	if ent := entranceLabel(domain); ent != "" {
		labels["entrance"] = ent
	}
	if projectName != "" {
		labels["project"] = projectName
	}
	annotations := template.KV{
		"summary":       summary,
		"description":   description,
		"interface_url": addr,
	}
	if svcName != "" {
		annotations["service"] = svcName
	}
	return template.Alert{
		Status:      "firing",
		Labels:      labels,
		Annotations: annotations,
		StartsAt:    now,
	}
}

// buildServiceSLAAlert 构造服务级跨入口 SLA 告警（单服务合并为 1 条告警，防多域名重复轰炸）。
func buildServiceSLAAlert(name, severity, priority, svcName, entrances string, rel ReleaseCheckResult, projectName, summary, description string, now time.Time) template.Alert {
	labels := template.KV{
		"alertname":  name,
		"severity":   severity,
		"priority":   priority,
		"level":      "service",
		"service":    svcName,
		"instance":   svcName,
		"alert_type": "nginx_performance",
		"source":     "clickhouse",
	}
	if projectName != "" {
		labels["project"] = projectName
	}
	annotations := template.KV{
		"summary":         summary,
		"description":     description,
		"service":         svcName,
		"entrances":       entrances,
		"release_summary": rel.Summary,
	}
	if rel.HasRelease {
		annotations["has_recent_release"] = "true"
	} else {
		annotations["has_recent_release"] = "false"
	}
	return template.Alert{
		Status:      "firing",
		Labels:      labels,
		Annotations: annotations,
		StartsAt:    now,
	}
}
