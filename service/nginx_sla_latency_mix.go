package service

import (
	"context"
	"fmt"
	"log"
	"math"
	"time"
)

// 分组顺序和补查 SQL 一致，三窗均使用相同的 (domain, path) 和服务路径集合。
type latencyMixGroup struct {
	total, n, slow  uint64
	p95, mean, peak float64
	aboveP1         uint64
	slowMean        float64
}

type latencyMixWindow struct {
	rest, target latencyMixGroup
}

func (w latencyMixWindow) share() float64 {
	return float64(w.target.n) / float64(w.target.n+w.rest.n)
}

func (g latencyMixGroup) slowRate() float64 {
	return float64(g.slow) / float64(g.n)
}

func (g latencyMixGroup) valid(minRequests uint64) bool {
	return g.total >= g.n && g.n >= minRequests && g.slow <= g.n &&
		g.p95 > 0 && g.mean > 0 && g.peak >= g.p95 && g.peak >= g.mean && !math.IsInf(g.peak, 0)
}

// 同时限制相对和绝对增长，防止稳定的 P95 掩盖慢请求增多或局部超长等待。
func (g latencyMixGroup) stableAgainst(ref latencyMixGroup) bool {
	return g.p95 <= ref.p95*1.10 && g.p95-ref.p95 <= 0.25 &&
		g.mean <= ref.mean*1.25 && g.mean-ref.mean <= 0.5 &&
		g.peak <= ref.peak*1.10 && g.peak-ref.peak <= 0.5
}

type latencyMixSample struct {
	iface    *InterfaceSLAWindow
	p1LineMs uint64
	windows  [3]latencyMixWindow
}

func (s *latencyMixSample) explain(w *ServiceSLAWindow, ydayTotal, minRequests uint64, threshold, floor float64) string {
	cur, base, yday := s.windows[0], s.windows[1], s.windows[2]
	for i, total := range []uint64{w.CurTotal, w.BaseTotal, ydayTotal} {
		sample := s.windows[i]
		if !sample.target.valid(minRequests) || !sample.rest.valid(minRequests) ||
			sample.target.total+sample.rest.total != total || sample.target.n != sample.target.total ||
			sample.target.p95 < threshold || sample.target.aboveP1 > sample.target.slow ||
			!(sample.target.slowMean >= threshold && sample.target.slowMean <= sample.target.peak) {
			return ""
		}
	}
	if cur.target.n != s.iface.CurTotal || base.target.n != s.iface.BaseTotal ||
		cur.rest.slow != 0 || cur.rest.peak >= threshold || cur.target.slowRate()*cur.share() <= .05 ||
		(floor > 0 && cur.target.peak*1000 >= floor) {
		return ""
	}
	for _, ref := range []latencyMixWindow{base, yday} {
		// 仅换占比即可越过 5% 慢请求线，换回历史占比则当前慢率也不足以越线。
		// 不能只看固定慢请求线。按当前占比，历史分布自身也须足以触发服务相对 P1。
		if cur.share() <= ref.share() || cur.share()*float64(ref.target.aboveP1)/float64(ref.target.n) <= .05 ||
			ref.share()*cur.target.slowRate() >= .05 || cur.target.slowRate()-ref.target.slowRate() > .03 ||
			cur.target.slowMean > ref.target.slowMean*1.25 ||
			!cur.target.stableAgainst(ref.target) || !cur.rest.stableAgainst(ref.rest) {
			return ""
		}
	}
	return fmt.Sprintf("流量占比变化，P1 降至 P2。%s 占延迟样本 %.1f%%（前窗 %.1f%%，昨日 %.1f%%），全部 %d 次 ≥%.1fs 请求来自该接口。接口 P95 %.3fs（前窗 %.3fs，昨日 %.3fs），其余请求 P95 %.3fs",
		formatInterfaceAddr(s.iface.Domain, s.iface.Path), 100*cur.share(), 100*base.share(), 100*yday.share(), cur.target.slow, threshold, cur.target.p95, base.target.p95, yday.target.p95, cur.rest.p95)
}

// 先用已有聚合快照筛选，普通轮次不查原始表。缺失基线、错误、绝对兜底均保留原等级。
func latencyMixCandidates(in SLAEvaluationInput) map[string]*latencyMixSample {
	cfg := in.Settings
	eval, long, minReq := effectiveSLAv2Window(cfg)
	minMs := max(cfg.LatencyMinP95Ms, slaServiceLatencyMinP95FloorMs)
	candidates := make(map[string]*latencyMixSample)
	for svc, w := range in.ServiceWindows {
		if w == nil || w.CurP95*1000 < minMs || w.StatusDetails.Total5xx > 0 || w.StatusDetails.Slow499 > 0 ||
			(cfg.LatencyP1FloorMs > 0 && w.CurP95*1000 >= cfg.LatencyP1FloorMs) {
			continue
		}
		y, ok := in.ServiceYdayP95[svc]
		if evalLatencyWindow(viewFromSvcWindow(w), y, ok, minReq, minMs, cfg, eval, long-eval).priority == "P1" {
			baselineMs := max(w.BaseP95, y) * 1000
			p1Line := max(minMs, baselineMs+cfg.LatencyMinDeltaMs, baselineMs*(1+max(cfg.LatencyIncreaseP1, cfg.LatencyIncreaseP2)))
			candidates[svc] = &latencyMixSample{p1LineMs: uint64(math.Ceil(p1Line))}
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	for key, w := range in.InterfaceWindows {
		if w == nil {
			continue
		}
		svc := in.PathAttributions[w.Path].Service
		c := candidates[svc]
		if c == nil || cfg.IsPathExcluded(w.Path) || cfg.IsLatencyExemptPath(w.Path) {
			continue
		}
		yday := in.InterfaceYdayP95[key]
		if w.CurP95*1000 < minMs {
			// 其余接口的整体 P95 可能掩盖单一接口退化，即使它尚未达到服务慢请求线。
			if w.CurTotal >= minReq && w.CurP95-min(w.BaseP95, yday) >= 0.5 {
				delete(candidates, svc)
			}
			continue
		}
		if c.iface != nil || IsStaticOrNoisePath(w.Path) || w.CurTotal < minReq || w.BaseTotal < minReq ||
			!(w.BaseP95*1000 >= minMs && yday*1000 >= minMs) {
			delete(candidates, svc)
			continue
		}
		c.iface = w
	}
	return candidates
}

func (c *ClickHouseService) serviceLatencyMix(ctx context.Context, in SLAEvaluationInput, ydayTotals map[string]uint64, longStart, curStart, ydayStart, ydayEnd time.Time) map[string]string {
	// 不让可选核验耗尽整轮预算。窗口重叠时不能用互斥分组。
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 5*time.Second {
		return nil
	}
	if ydayEnd.After(longStart) {
		return nil
	}
	samples := latencyMixCandidates(in)
	if len(samples) == 0 {
		return nil
	}
	paths := make(map[string]string)
	for path, attr := range in.PathAttributions {
		if s := samples[attr.Service]; s != nil && s.iface != nil {
			paths[path] = attr.Service
		}
	}
	_, _, minReq := effectiveSLAv2Window(in.Settings)
	threshold := max(in.Settings.LatencyMinP95Ms, slaServiceLatencyMinP95FloorMs) / 1000
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for _, batch := range partitionServicePathBatches(paths, maxPathsPerServiceBatch) {
		if err := c.readLatencyMix(qctx, batch, samples, in, threshold, longStart, curStart, ydayStart, ydayEnd); err != nil {
			log.Printf("服务 P95 流量占比核验失败，保留原等级（%T）", err)
			return nil
		}
	}
	if qctx.Err() != nil {
		return nil
	}
	result := make(map[string]string)
	for svc, s := range samples {
		if s.iface == nil {
			continue
		}
		if reason := s.explain(in.ServiceWindows[svc], ydayTotals[svc], max(minReq, 50), threshold, in.Settings.LatencyP1FloorMs); reason != "" {
			result[svc] = reason
		}
	}
	return result
}

// 同批服务共享一次原表扫描。total 保留豁免路径用于对账，延迟统计与分钟聚合沿用相同排除条件。
func (c *ClickHouseService) readLatencyMix(ctx context.Context, batch servicePathBatch, samples map[string]*latencyMixSample, in SLAEvaluationInput, threshold float64, longStart, curStart, ydayStart, ydayEnd time.Time) error {
	var services, domains, targets []string
	var lines []uint64
	for i, svc := range batch.Svcs {
		if i > 0 && svc == batch.Svcs[i-1] {
			continue
		}
		w := samples[svc].iface
		services = append(services, svc)
		domains = append(domains, w.Domain)
		targets = append(targets, w.Path)
		lines = append(lines, samples[svc].p1LineMs)
	}
	allow, allowArgs := c.buildDomainAllowlistSQL()
	ws, wsArgs := BuildWSExcludeSQL("path", true, true, DefaultWebSocketPaths)
	exclude, excludeArgs := in.Settings.BuildExcludeSQL("path", false)
	included, incArgs := in.Settings.BuildLatencyExemptCondSQL("path")
	query := `WITH transform(path, ?, ?, '') AS svc,
  ` + included + ` AS included
 SELECT svc, multiIf(timestamp >= ?, toUInt8(0), timestamp >= ?, toUInt8(1), toUInt8(2)) AS period,
  toUInt8(path = transform(svc, ?, ?, '') AND domain = transform(svc, ?, ?, '')) AS target,
  count(), countIf(included), countIf(included AND responsetime >= ?),
  quantileIf(0.95)(responsetime, included), avgIf(responsetime, included), toFloat64(maxIf(responsetime, included)),
  countIf(included AND toFloat64(responsetime) * 1000 > transform(svc, ?, ?, 0)),
  avgIf(responsetime, included AND responsetime >= ?)
 FROM nginxlogs.nginx_access
 WHERE ((timestamp >= ? AND timestamp < ?) OR (timestamp >= ? AND timestamp < ?))
  AND path IN ?` + allow + ws + exclude + `
 GROUP BY svc, period, target`
	args := []any{batch.Paths, batch.Svcs}
	args = append(args, incArgs...)
	args = append(args, curStart, longStart, services, targets, services, domains, threshold, services, lines, threshold, longStart, in.Now, ydayStart, ydayEnd, batch.Paths)
	args = append(args, allowArgs...)
	args = append(args, wsArgs...)
	args = append(args, excludeArgs...)
	rows, err := c.conn.Query(withLargeQueryCtx(ctx), query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var svc string
		var period, target uint8
		var g latencyMixGroup
		if err := rows.Scan(&svc, &period, &target, &g.total, &g.n, &g.slow, &g.p95, &g.mean, &g.peak, &g.aboveP1, &g.slowMean); err != nil {
			return err
		}
		s := samples[svc]
		if s == nil || period > 2 || target > 1 {
			return fmt.Errorf("服务 P95 核验分组异常")
		}
		group := &s.windows[period].rest
		if target == 1 {
			group = &s.windows[period].target
		}
		if group.total != 0 {
			return fmt.Errorf("服务 P95 核验分组重复")
		}
		*group = g
	}
	return rows.Err()
}
