package service

import (
	"fmt"
	"html"
	"math"
	"strings"
)

// ===== 离线巡检报告可视化图表卡片与六页签分区明细工作台 =====

func effectiveSLA5xxAvailPct(sla dashSLASection) float64 {
	if sla.Overview.Server5xxAvailabilityPct > 0 || sla.Overview.Err5xxRatePct >= 100 {
		return sla.Overview.Server5xxAvailabilityPct
	}
	return math.Max(0, 100.0-sla.Overview.Err5xxRatePct)
}

func slaIgnore404(sla dashSLASection) bool {
	return !sla.AlertPolicy.Known || sla.AlertPolicy.Client4xxIgnore404
}

func availabilityColorVar(pct float64) string {
	switch {
	case pct < 99.0:
		return "var(--cds-error)"
	case pct < 99.9:
		return "var(--cds-warning)"
	default:
		return "var(--cds-success)"
	}
}

func effectiveSLAClientRates(sla dashSLASection) (biz4xxPct, noisePct float64) {
	ignore404 := slaIgnore404(sla)
	if !sla.StatusBreakdown.Available {
		if ignore404 {
			return 0, sla.Overview.Err4xxRatePct
		}
		return sla.Overview.Err4xxRatePct, 0
	}
	sb := sla.StatusBreakdown
	r404 := sb.Err404RatePct
	r499 := sb.Err499RatePct
	rOther := sb.ErrOther4xxPct
	if r404 == 0 && r499 == 0 && rOther == 0 && sla.Overview.TotalRequests > 0 &&
		(sb.Err404Count > 0 || sb.Err499Count > 0 || sb.ErrOther4xxCount > 0) {
		denom := float64(sla.Overview.TotalRequests)
		r404 = float64(sb.Err404Count) * 100.0 / denom
		r499 = float64(sb.Err499Count) * 100.0 / denom
		rOther = float64(sb.ErrOther4xxCount) * 100.0 / denom
	}
	biz4xxPct = rOther
	noisePct = r404 + r499
	if !ignore404 {
		biz4xxPct += r404
		noisePct = r499
	}
	return biz4xxPct, noisePct
}

// scoreInspectionSLASection 按 SLA v2 口径计算网关 SLA 扣分与健康等级；对未携带 5xx 拆分的历史快照保持兼容。
func scoreInspectionSLASection(sla dashSLASection) (pen int, crit, warn bool, reasons []string) {
	if !sla.Overview.Has5xxMetrics {
		av := sla.Overview.AvailabilityPct
		switch {
		case av < 95.0:
			pen, crit = 14, true
			reasons = append(reasons, fmt.Sprintf("SLA 可用率 %.2f%% (<95%%)", av))
		case av < 99.0:
			pen, crit = 10, true
			reasons = append(reasons, fmt.Sprintf("SLA 可用率 %.2f%% (<99%%)", av))
		case av < 99.5:
			pen, warn = 7, true
			reasons = append(reasons, fmt.Sprintf("SLA 可用率 %.2f%% (<99.5%%)", av))
		case av < 99.9:
			pen, warn = 4, true
			reasons = append(reasons, fmt.Sprintf("SLA 可用率 %.2f%% (<99.9%%)", av))
		}
		if sla.Overview.ErrorBudgetRemainPct <= 0 && pen < 10 {
			pen = minInt(14, pen+2)
			warn = true
			reasons = append(reasons, "错误预算耗尽")
		}
		return minInt(14, pen), crit, warn, reasons
	}

	av5xx := effectiveSLA5xxAvailPct(sla)
	switch {
	case av5xx < 95.0:
		pen, crit = 14, true
		reasons = append(reasons, fmt.Sprintf("SLA 5xx 可用率 %.2f%% (<95%%)", av5xx))
	case av5xx < 99.0:
		pen, crit = 10, true
		reasons = append(reasons, fmt.Sprintf("SLA 5xx 可用率 %.2f%% (<99%%)", av5xx))
	case av5xx < 99.5:
		pen, warn = 7, true
		reasons = append(reasons, fmt.Sprintf("SLA 5xx 可用率 %.2f%% (<99.5%%)", av5xx))
	case av5xx < 99.9:
		pen, warn = 4, true
		reasons = append(reasons, fmt.Sprintf("SLA 5xx 可用率 %.2f%% (<99.9%%)", av5xx))
	}
	if av5xx < 99.9 && sla.Overview.ErrorBudgetRemainPct <= 0 && pen < 10 {
		pen = minInt(14, pen+2)
		warn = true
		reasons = append(reasons, "5xx 消耗错误预算")
	}

	biz4xxPct, noisePct := effectiveSLAClientRates(sla)
	switch {
	case biz4xxPct >= 5.0:
		pen = minInt(14, pen+5)
		warn = true
		reasons = append(reasons, fmt.Sprintf("业务 4xx 异常 %.2f%%", biz4xxPct))
	case biz4xxPct >= 1.0:
		pen = minInt(14, pen+3)
		warn = true
		reasons = append(reasons, fmt.Sprintf("业务 4xx 偏高 %.2f%%", biz4xxPct))
	}

	if pen == 0 {
		noiseLabel := "客户端 404/499 噪声"
		if !slaIgnore404(sla) {
			noiseLabel = "客户端 499 噪声"
		}
		switch {
		case noisePct >= 1.0:
			pen = 2
			warn = true
			reasons = append(reasons, fmt.Sprintf("%s %.2f%%（服务端 5xx 正常）", noiseLabel, noisePct))
		case noisePct >= 0.1:
			pen = 1
			warn = true
			reasons = append(reasons, fmt.Sprintf("%s %.2f%%（服务端 5xx 正常）", noiseLabel, noisePct))
		}
	}

	if sla.V2AlertEval.Available && sla.V2AlertEval.TotalTriggered > 0 {
		warn = true
		if pen < 4 {
			pen = 4
		}
		reasons = append(reasons, fmt.Sprintf("SLA v2 触发 %d 项", sla.V2AlertEval.TotalTriggered))
	}
	return minInt(14, pen), crit, warn, reasons
}

func usageColorVar(pct float64) string {
	switch {
	case pct >= 85:
		return "var(--cds-error)"
	case pct >= 70:
		return "var(--cds-warning)"
	default:
		return "var(--cds-series-1)"
	}
}

func renderInfraBarChartCard(m *inspectionDashboardModel) string {
	var rows []svgBarRow
	for i, nm := range m.Cluster.NodeMetricsTop {
		if i >= 3 {
			break
		}
		rows = append(rows,
			svgBarRow{Label: nm.Name + " CPU", FullTitle: nm.Name + " CPU 使用率", Value: float64(nm.CPUPercent), DisplayValue: fmt.Sprintf("%d%%", nm.CPUPercent), ColorVar: usageColorVar(float64(nm.CPUPercent))},
			svgBarRow{Label: nm.Name + " 内存", FullTitle: nm.Name + " 内存使用率", Value: float64(nm.MemPercent), DisplayValue: fmt.Sprintf("%d%%", nm.MemPercent), ColorVar: usageColorVar(float64(nm.MemPercent))},
		)
	}
	if len(rows) == 0 {
		for i, vm := range m.Cluster.VMNodeUsageTop {
			if i >= 3 {
				break
			}
			rows = append(rows,
				svgBarRow{Label: vm.IP + " CPU", FullTitle: vm.IP + " CPU 使用率", Value: vm.CPUPercent, DisplayValue: fmt.Sprintf("%.1f%%", vm.CPUPercent), ColorVar: usageColorVar(vm.CPUPercent)},
				svgBarRow{Label: vm.IP + " 内存", FullTitle: vm.IP + " 内存使用率", Value: vm.MemPercent, DisplayValue: fmt.Sprintf("%.1f%%", vm.MemPercent), ColorVar: usageColorVar(vm.MemPercent)},
			)
		}
	}
	for i, d := range m.Cluster.DiskUsage.TopHosts {
		if i >= 3 {
			break
		}
		c := "var(--cds-series-2)"
		if d.MaxPct >= 85 {
			c = "var(--cds-error)"
		} else if d.MaxPct >= 80 {
			c = "var(--cds-warning)"
		}
		rows = append(rows, svgBarRow{
			Label: d.IP + " 磁盘", FullTitle: fmt.Sprintf("%s 最高挂载点 %s", d.IP, d.TopMount),
			Value: d.MaxPct, DisplayValue: fmt.Sprintf("%.1f%%", d.MaxPct), ColorVar: c,
		})
	}
	chartHTML := renderSVGHBarChart(rows, 100, 70, 85, "%")
	if !m.Cluster.Available {
		chartHTML = `<div class="dash-empty-box">集群基础设施域未采集</div>`
	}
	return `<div class="dash-card"><div class="dash-card-head"><span class="dash-card-title">节点资源与磁盘水位 Top-N</span><span class="dash-card-meta">虚线：70% 预警 / 85% 严重</span></div>` + chartHTML + `</div>`
}

func renderWorkloadsDonutCard(m *inspectionDashboardModel) string {
	if !m.Workloads.Available {
		return `<div class="dash-card"><div class="dash-card-head"><span class="dash-card-title">工作负载 Pod 生命周期分布</span></div><div class="dash-empty-box">工作负载域未采集</div></div>`
	}
	p := m.Workloads.Pods
	segs := []svgChartSegment{
		{Label: "Running", Value: p.Running, ColorVar: "var(--cds-success)"},
		{Label: "Succeeded", Value: p.Succeeded, ColorVar: "var(--cds-series-1)"},
		{Label: "Pending", Value: p.Pending, ColorVar: "var(--cds-warning)"},
		{Label: "Failed", Value: p.Failed, ColorVar: "var(--cds-error)"},
	}
	donut := renderSVGDonutChart(segs, fmt.Sprintf("%d", p.Total), "总 Pod 数")
	pills := fmt.Sprintf(`<div class="dash-pill-row">
  <span class="dash-stat-pill tabular-nums">Deploy 降级: <strong>%d / %d</strong></span>
  <span class="dash-stat-pill tabular-nums">Warning 事件: <strong>%d</strong></span>
  <span class="dash-stat-pill tabular-nums">OOM Dump: <strong>%d</strong></span>
</div>`, m.Workloads.Deployments.DegradedCount, m.Workloads.Deployments.Total, m.Workloads.WarningEvents.Count, m.Workloads.OOM.TotalDumps)
	meta := fmt.Sprintf("异常 Pod %d", p.UnhealthyCount)
	if p.HighRestartCount > 0 {
		meta = fmt.Sprintf("异常 Pod %d · 高重启 %d", p.UnhealthyCount, p.HighRestartCount)
	}
	return `<div class="dash-card"><div class="dash-card-head"><span class="dash-card-title">工作负载 Pod 生命周期分布</span><span class="dash-card-meta tabular-nums">` + meta + `</span></div>` + donut + pills + `</div>`
}

func renderAlertsChartCard(m *inspectionDashboardModel) string {
	var body strings.Builder
	body.WriteString(`<div class="dash-subblock-title">活跃告警级别分布</div>`)
	if !m.Alerts.Available {
		body.WriteString(`<div class="dash-empty-box">告警管道未接入</div>`)
	} else if m.Alerts.Total == 0 {
		body.WriteString(`<div class="dash-empty-box dash-empty-ok">● 当前零活跃告警（Critical 0 / Warning 0 / Silenced 0）</div>`)
	} else {
		alertRows := []svgStackedRow{
			{
				Label:   "Firing 严重度",
				Total:   maxInt(1, m.Alerts.Critical+m.Alerts.Warning+m.Alerts.Info),
				SubText: fmt.Sprintf("C:%d W:%d I:%d", m.Alerts.Critical, m.Alerts.Warning, m.Alerts.Info),
				Segments: []svgStackedSegment{
					{Label: "Critical", Count: m.Alerts.Critical, ColorVar: "var(--cds-error)"},
					{Label: "Warning", Count: m.Alerts.Warning, ColorVar: "var(--cds-warning)"},
					{Label: "Info", Count: m.Alerts.Info, ColorVar: "var(--cds-series-1)"},
				},
			},
			{
				Label:   "告警状态",
				Total:   maxInt(1, m.Alerts.Total),
				SubText: fmt.Sprintf("F:%d S:%d", m.Alerts.Firing, m.Alerts.Silenced),
				Segments: []svgStackedSegment{
					{Label: "Firing", Count: m.Alerts.Firing, ColorVar: "var(--cds-error)"},
					{Label: "Silenced", Count: m.Alerts.Silenced, ColorVar: "var(--cds-series-3)"},
					{Label: "Inhibited", Count: m.Alerts.Inhibited, ColorVar: "var(--cds-series-4)"},
				},
			},
		}
		body.WriteString(renderSVGStackedBarRows(alertRows))
	}
	return `<div class="dash-card"><div class="dash-card-head"><span class="dash-card-title">活跃告警态势</span><span class="dash-card-meta">红=Critical · 琥珀=Warning · 蓝=Info</span></div>` + body.String() + `</div>`
}

func renderSLAAPMChartCard(m *inspectionDashboardModel) string {
	if !m.SLAAPM.Available {
		return `<div class="dash-card"><div class="dash-card-head"><span class="dash-card-title">网关 SLA 与接口延迟分布</span></div><div class="dash-empty-box">ClickHouse SLA 与 APM 均未接入</div></div>`
	}
	var body strings.Builder
	sla := m.SLAAPM.SLA
	if sla.Available && sla.Overview.TotalRequests > 0 {
		var ring string
		var kpis string
		if sla.Overview.Has5xxMetrics {
			av5xx := effectiveSLA5xxAvailPct(sla)
			ring = renderSVGMiniRing(av5xx, true, availabilityColorVar(av5xx), fmt.Sprintf("%.2f%%", av5xx), "5xx 可用率")
			kpis = fmt.Sprintf(`<div class="dash-sla-kpis">
  <div class="dash-sla-kpi"><div class="dash-sla-kpi-k">总请求 (%s)</div><div class="dash-sla-kpi-v tabular-nums">%d</div></div>
  <div class="dash-sla-kpi"><div class="dash-sla-kpi-k">P95 / P99 延迟</div><div class="dash-sla-kpi-v tabular-nums">%.0f / %.0f ms</div></div>
  <div class="dash-sla-kpi"><div class="dash-sla-kpi-k">5xx / 4xx 错误率</div><div class="dash-sla-kpi-v tabular-nums">%.3f%% / %.2f%%</div></div>
  <div class="dash-sla-kpi"><div class="dash-sla-kpi-k">全口径可用率 / 预算</div><div class="dash-sla-kpi-v tabular-nums">%.2f%% / %.1f%%</div></div>
</div>`, html.EscapeString(m.Window), sla.Overview.TotalRequests, sla.Overview.P95Ms, sla.Overview.P99Ms, sla.Overview.Err5xxRatePct, sla.Overview.Err4xxRatePct, sla.Overview.AvailabilityPct, sla.Overview.ErrorBudgetRemainPct)
		} else {
			ring = renderSVGMiniRing(sla.Overview.AvailabilityPct, true, availabilityColorVar(sla.Overview.AvailabilityPct), fmt.Sprintf("%.2f%%", sla.Overview.AvailabilityPct), "可用率")
			kpis = fmt.Sprintf(`<div class="dash-sla-kpis">
  <div class="dash-sla-kpi"><div class="dash-sla-kpi-k">总请求 (%s)</div><div class="dash-sla-kpi-v tabular-nums">%d</div></div>
  <div class="dash-sla-kpi"><div class="dash-sla-kpi-k">P95 / P99 延迟</div><div class="dash-sla-kpi-v tabular-nums">%.0f / %.0f ms</div></div>
  <div class="dash-sla-kpi"><div class="dash-sla-kpi-k">错误率</div><div class="dash-sla-kpi-v tabular-nums">%.3f%%</div></div>
  <div class="dash-sla-kpi"><div class="dash-sla-kpi-k">错误预算剩余</div><div class="dash-sla-kpi-v tabular-nums">%.1f%%</div></div>
</div>`, html.EscapeString(m.Window), sla.Overview.TotalRequests, sla.Overview.P95Ms, sla.Overview.P99Ms, sla.Overview.ErrorRatePct, sla.Overview.ErrorBudgetRemainPct)
		}
		body.WriteString(`<div class="dash-sla-top">` + ring + kpis + `</div>`)

		if len(sla.TopSlowPaths) > 0 {
			slowRows := make([]svgBarRow, 0, minInt(4, len(sla.TopSlowPaths)))
			for i, sp := range sla.TopSlowPaths {
				if i >= 4 {
					break
				}
				c := "var(--cds-series-1)"
				if sp.P95Ms >= 2000 {
					c = "var(--cds-error)"
				} else if sp.P95Ms >= 800 {
					c = "var(--cds-warning)"
				}
				slowRows = append(slowRows, svgBarRow{
					Label: sp.Path, FullTitle: fmt.Sprintf("%s (%d reqs)", sp.Path, sp.Count),
					Value: sp.P95Ms, DisplayValue: fmt.Sprintf("%.0fms", sp.P95Ms), ColorVar: c,
				})
			}
			body.WriteString(`<div class="dash-subblock-title">Top 慢接口 (P95)</div>` + renderSVGHBarChart(slowRows, 0, 0, 0, "ms"))
		} else if len(sla.TopErrorPaths) > 0 {
			errRows := make([]svgBarRow, 0, minInt(4, len(sla.TopErrorPaths)))
			for i, ep := range sla.TopErrorPaths {
				if i >= 4 {
					break
				}
				errRows = append(errRows, svgBarRow{
					Label: ep.Path, FullTitle: fmt.Sprintf("%s (%d errors)", ep.Path, ep.ErrorCount),
					Value: ep.ErrorRatePct, DisplayValue: fmt.Sprintf("%.2f%%", ep.ErrorRatePct), ColorVar: "var(--cds-error)",
				})
			}
			body.WriteString(`<div class="dash-subblock-title">Top 错误率接口</div>` + renderSVGHBarChart(errRows, 100, 1, 5, "%"))
		}
	} else {
		body.WriteString(`<div class="dash-empty-box">` + html.EscapeString(firstNonEmptyTrimmed(sla.Error, "观测窗内网关 SLA 暂无请求样本")) + `</div>`)
	}
	if m.SLAAPM.APM.Available {
		s := m.SLAAPM.APM.Summary
		fmt.Fprintf(&body, `<div class="dash-pill-row"><span class="dash-stat-pill tabular-nums">APM 应用: <strong>%d</strong></span><span class="dash-stat-pill tabular-nums">正常: <strong>%d</strong></span><span class="dash-stat-pill tabular-nums">Warning/Critical: <strong>%d / %d</strong></span></div>`,
			s.Total, s.OK, s.Warning, s.Critical)
	}
	return `<div class="dash-card"><div class="dash-card-head"><span class="dash-card-title">网关 SLA 与接口延迟分布</span><span class="dash-card-meta">` + html.EscapeString(m.Window) + ` 窗口</span></div>` + body.String() + `</div>`
}

// ----- 三区：六页签分区明细工作台 -----

type dashTableCol struct {
	Label string
	Right bool
}

type dashCell struct {
	Text  string
	Mono  bool
	Right bool
}

func renderDashTable(caption string, cols []dashTableCol, rows [][]dashCell, emptyMsg string) string {
	var b strings.Builder
	if caption != "" {
		b.WriteString(`<div class="dash-table-title">` + html.EscapeString(caption) + `</div>`)
	}
	b.WriteString(`<div class="dash-table-region" role="region" aria-label="` + html.EscapeString(firstNonEmptyTrimmed(caption, "明细表")) + `"><table class="dash-table"><thead><tr>`)
	for _, col := range cols {
		cls := ""
		if col.Right {
			cls = ` class="dash-col-right"`
		}
		b.WriteString(`<th scope="col"` + cls + `>` + html.EscapeString(col.Label) + `</th>`)
	}
	b.WriteString(`</tr></thead><tbody>`)
	if len(rows) == 0 {
		fmt.Fprintf(&b, `<tr><td colspan="%d" class="dash-empty-cell">%s</td></tr>`, len(cols), html.EscapeString(firstNonEmptyTrimmed(emptyMsg, "暂无数据")))
	} else {
		for _, row := range rows {
			b.WriteString(`<tr>`)
			for _, cell := range row {
				cls := "tabular-nums"
				if cell.Right {
					cls = "dash-col-right tabular-nums"
				}
				inner := `<span class="tabular-nums">` + html.EscapeString(firstNonEmptyTrimmed(cell.Text, "—")) + `</span>`
				if cell.Mono {
					inner = `<code class="dash-mono-cell tabular-nums">` + html.EscapeString(firstNonEmptyTrimmed(cell.Text, "—")) + `</code>`
				}
				b.WriteString(`<td class="` + cls + `">` + inner + `</td>`)
			}
			b.WriteString(`</tr>`)
		}
	}
	b.WriteString(`</tbody></table></div>`)
	return b.String()
}

func renderDashKVGrid(items [][2]string) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<div class="dash-kv-grid">`)
	for _, kv := range items {
		fmt.Fprintf(&b, `<div class="dash-kv-item"><div class="dash-kv-label">%s</div><div class="dash-kv-val tabular-nums">%s</div></div>`,
			html.EscapeString(kv[0]), html.EscapeString(kv[1]))
	}
	return b.String() + `</div>`
}

func renderWorkspaceTabsSection(m *inspectionDashboardModel) string {
	type tabSpec struct {
		ID      string
		Label   string
		Status  string
		BadgeN  int
		Content string
	}
	specs := []tabSpec{
		{ID: "all", Label: "异常聚焦", Status: map[bool]string{true: "ok", false: "warning"}[m.TotalAbnormals == 0], BadgeN: m.TotalAbnormals, Content: renderTabAbnormalsFocus(m)},
		{ID: "cluster", Label: "基础设施", Status: m.Cards[0].Status, BadgeN: m.Cards[0].BadCount, Content: renderTabCluster(m)},
		{ID: "workloads", Label: "工作负载", Status: m.Cards[1].Status, BadgeN: m.Cards[1].BadCount, Content: renderTabWorkloads(m)},
		{ID: "alerts", Label: "活跃告警", Status: m.Cards[2].Status, BadgeN: m.Cards[2].BadCount, Content: renderTabAlerts(m)},
		{ID: "sla_apm", Label: "网关 SLA & APM", Status: m.Cards[3].Status, BadgeN: m.Cards[3].BadCount, Content: renderTabSLAAPM(m)},
		{ID: "backup_hosts", Label: "备份与主机", Status: m.Cards[4].Status, BadgeN: m.Cards[4].BadCount, Content: renderTabBackupHosts(m)},
	}
	if specs[0].Status != "ok" && m.DerivedHealth == ScheduleHealthCritical {
		specs[0].Status = "error"
	}

	var btns, panels strings.Builder
	for i, sp := range specs {
		sel, tIdx, hid := "false", "-1", " hidden"
		if i == 0 {
			sel, tIdx, hid = "true", "0", ""
		}
		glyph, _, _ := dashToneMeta(sp.Status)
		toneCls := "status-ok"
		cntCls := "dash-tab-cnt"
		switch sp.Status {
		case "error":
			toneCls, cntCls = "status-error", "dash-tab-cnt dash-tab-cnt-bad"
		case "warning":
			toneCls, cntCls = "status-warning", "dash-tab-cnt dash-tab-cnt-warn"
		case "unknown":
			toneCls = "status-info"
		}
		cntHTML := ""
		if sp.BadgeN > 0 {
			cntHTML = fmt.Sprintf(`<span class="%s tabular-nums">%d</span>`, cntCls, sp.BadgeN)
		}
		fmt.Fprintf(&btns, `<button type="button" role="tab" class="dash-tab" id="dash-tabbtn-%s" aria-selected="%s" aria-controls="dash-panel-%s" tabindex="%s" data-dash-tab="%s"><span class="status-mark %s" aria-hidden="true">%s</span><span>%s</span>%s</button>`,
			sp.ID, sel, sp.ID, tIdx, sp.ID, toneCls, glyph, html.EscapeString(sp.Label), cntHTML)
		fmt.Fprintf(&panels, `<div role="tabpanel" id="dash-panel-%s" aria-labelledby="dash-tabbtn-%s" class="dash-tabpanel" data-tab-label="%s"%s>%s</div>`,
			sp.ID, sp.ID, html.EscapeString(sp.Label), hid, sp.Content)
	}

	return `<section id="sec-workspace" class="dash-section" aria-label="五域分区明细工作台">
  <div class="dash-section-head"><h2 class="dash-section-title">五域分区明细工作台</h2><span class="dash-section-note">打印报告时将自动展开全部六个分区视图</span></div>
  <div class="dash-workspace" data-dash-tabs="main">
    <div class="dash-tablist" role="tablist" aria-label="巡检领域明细">` + btns.String() + `</div>
    ` + panels.String() + `
  </div>
</section>`
}

func renderTabAbnormalsFocus(m *inspectionDashboardModel) string {
	var rows [][]dashCell
	for _, n := range m.Cluster.Nodes.AbnormalNodes {
		rows = append(rows, []dashCell{{Text: "基础设施"}, {Text: n.Name, Mono: true}, {Text: fmt.Sprintf("Ready=%t Unsched=%t %s", n.Ready, n.Unschedulable, strings.Join(n.Pressures, ","))}})
	}
	for _, p := range m.Workloads.Pods.UnhealthySample {
		rows = append(rows, []dashCell{{Text: "工作负载"}, {Text: p.Namespace + "/" + p.Name, Mono: true}, {Text: fmt.Sprintf("%s (%s) · 重启 %d 次 · %s", p.Phase, p.Ready, p.Restarts, firstNonEmptyTrimmed(p.Reason, "异常"))}})
	}
	for _, d := range m.Workloads.Deployments.Degraded {
		rows = append(rows, []dashCell{{Text: "Deployment"}, {Text: d.Namespace + "/" + d.Name, Mono: true}, {Text: fmt.Sprintf("可用副本 %d / 期望 %d (就绪 %d)", d.Available, d.Desired, d.Ready)}})
	}
	for _, a := range m.Alerts.Items {
		rows = append(rows, []dashCell{{Text: "活跃告警"}, {Text: a.Alertname, Mono: true}, {Text: fmt.Sprintf("[%s] %s · %s", a.Severity, firstNonEmptyTrimmed(a.Instance, a.Namespace, "-"), a.Summary)}})
	}
	for _, ap := range m.SLAAPM.APM.AbnormalApps {
		rows = append(rows, []dashCell{{Text: "APM 应用"}, {Text: ap.Namespace + "/" + ap.Name, Mono: true}, {Text: fmt.Sprintf("%s · 延迟 %s · 错误 %s", ap.Status, ap.Latency, ap.Errors)}})
	}
	for _, b := range m.BackupHosts.Backup.FailedRecentItems {
		rows = append(rows, []dashCell{{Text: "Velero 备份"}, {Text: b.Name, Mono: true}, {Text: fmt.Sprintf("%s · 错误数 %d", b.Phase, b.Errors)}})
	}
	for _, h := range m.BackupHosts.Hosts.AbnormalHosts {
		rows = append(rows, []dashCell{{Text: "纳管主机"}, {Text: firstNonEmptyTrimmed(h.Name, h.IP), Mono: true}, {Text: fmt.Sprintf("%s (%s) · %s", h.Status, h.IP, firstNonEmptyTrimmed(h.Error, fmt.Sprintf("CPU %.0f%% Mem %.0f%% Disk %.0f%%", h.CPUPct, h.MemPct, h.DiskPct)))}})
	}
	if len(rows) == 0 {
		if m.AvailableCount == 0 {
			return `<div class="dash-empty-box">五域快照数据源暂不可用，请展开下方「AI 诊断与处置建议」核查受限边界。</div>`
		}
		return `<div class="dash-empty-box dash-empty-ok">● 所有已采集领域当前未发现异常节点、故障 Pod、Firing 告警或失败备份。</div>`
	}
	return renderDashTable("跨领域异常焦点汇总", []dashTableCol{{Label: "所属域"}, {Label: "异常对象"}, {Label: "核心状态与摘要"}}, rows, "")
}

func renderTabCluster(m *inspectionDashboardModel) string {
	if !m.Cluster.Available {
		return `<div class="dash-empty-box">集群基础设施域未采集：` + html.EscapeString(firstNonEmptyTrimmed(m.Cluster.K8sError, m.Cluster.Error, "未知原因")) + `</div>`
	}
	n := m.Cluster.Nodes
	kv := renderDashKVGrid([][2]string{
		{"Kubernetes 版本", firstNonEmptyTrimmed(m.Cluster.K8sVersion, "-")},
		{"节点就绪", fmt.Sprintf("%d / %d", n.Ready, n.Total)},
		{"压力 / 不可调度", fmt.Sprintf("%d / %d", n.PressureNodes, n.Unschedulable)},
		{"高磁盘主机 (>=80%)", fmt.Sprintf("%d / %d", m.Cluster.DiskUsage.HighDiskHosts, m.Cluster.DiskUsage.TotalHosts)},
	})
	var abRows [][]dashCell
	for _, an := range n.AbnormalNodes {
		abRows = append(abRows, []dashCell{
			{Text: an.Name, Mono: true},
			{Text: fmt.Sprintf("%t", an.Ready)},
			{Text: fmt.Sprintf("%t", an.Unschedulable)},
			{Text: firstNonEmptyTrimmed(strings.Join(an.Pressures, ", "), "无")},
		})
	}
	t1 := renderDashTable("异常或受压节点", []dashTableCol{{Label: "节点名"}, {Label: "Ready"}, {Label: "不可调度"}, {Label: "压力条件"}}, abRows, "全部节点均处于 Ready 且无压力状态")

	var nmRows [][]dashCell
	for _, nm := range m.Cluster.NodeMetricsTop {
		nmRows = append(nmRows, []dashCell{
			{Text: nm.Name, Mono: true},
			{Text: fmt.Sprintf("%d%%", nm.CPUPercent), Right: true},
			{Text: fmt.Sprintf("%d%%", nm.MemPercent), Right: true},
		})
	}
	t2Title := "节点实时资源排行 (Top 5)"
	t2Col1 := "节点"
	if len(nmRows) == 0 && len(m.Cluster.VMNodeUsageTop) > 0 {
		t2Title = "主机 CPU / 内存水位排行 (VM Top 5)"
		t2Col1 = "主机 IP"
		for _, vm := range m.Cluster.VMNodeUsageTop {
			nmRows = append(nmRows, []dashCell{
				{Text: vm.IP, Mono: true},
				{Text: fmt.Sprintf("%.1f%%", vm.CPUPercent), Right: true},
				{Text: fmt.Sprintf("%.1f%%", vm.MemPercent), Right: true},
			})
		}
	}
	t2 := renderDashTable(t2Title, []dashTableCol{{Label: t2Col1}, {Label: "CPU 使用率", Right: true}, {Label: "内存使用率", Right: true}}, nmRows, "未采集到节点资源指标")

	tDisk := ""
	if len(m.Cluster.DiskUsage.TopHosts) > 0 {
		var diskRows [][]dashCell
		for _, dh := range m.Cluster.DiskUsage.TopHosts {
			diskRows = append(diskRows, []dashCell{
				{Text: dh.IP, Mono: true},
				{Text: firstNonEmptyTrimmed(dh.TopMount, "/"), Mono: true},
				{Text: fmt.Sprintf("%.1f%%", dh.MaxPct), Right: true},
				{Text: fmt.Sprintf("%d", dh.PartCount), Right: true},
			})
		}
		tDisk = renderDashTable("主机磁盘高水位排行 (Top 5)", []dashTableCol{{Label: "主机 IP"}, {Label: "最高挂载点"}, {Label: "最高使用率", Right: true}, {Label: "分区数", Right: true}}, diskRows, "")
	}
	return kv + t1 + t2 + tDisk
}

func renderTabWorkloads(m *inspectionDashboardModel) string {
	if !m.Workloads.Available {
		return `<div class="dash-empty-box">工作负载域未采集：` + html.EscapeString(firstNonEmptyTrimmed(m.Workloads.Error, "未知原因")) + `</div>`
	}
	p := m.Workloads.Pods
	kv := renderDashKVGrid([][2]string{
		{"Pod 总数", fmt.Sprintf("%d", p.Total)},
		{"Running / Succeeded", fmt.Sprintf("%d / %d", p.Running, p.Succeeded)},
		{"Pending / Failed", fmt.Sprintf("%d / %d", p.Pending, p.Failed)},
		{"异常 / 高重启 Pod", fmt.Sprintf("%d / %d", p.UnhealthyCount, p.HighRestartCount)},
		{"降级 Deployment", fmt.Sprintf("%d / %d", m.Workloads.Deployments.DegradedCount, m.Workloads.Deployments.Total)},
	})
	var podRows [][]dashCell
	for _, it := range p.UnhealthySample {
		podRows = append(podRows, []dashCell{
			{Text: it.Namespace + "/" + it.Name, Mono: true},
			{Text: it.Phase},
			{Text: it.Ready, Mono: true},
			{Text: fmt.Sprintf("%d", it.Restarts), Right: true},
			{Text: firstNonEmptyTrimmed(it.Reason, "-")},
		})
	}
	tPods := renderDashTable("异常或高重启 Pod 样本", []dashTableCol{{Label: "命名空间 / Pod"}, {Label: "阶段"}, {Label: "就绪"}, {Label: "重启", Right: true}, {Label: "原因"}}, podRows, "无异常 Pod")

	tDeploys := ""
	if len(m.Workloads.Deployments.Degraded) > 0 {
		var dRows [][]dashCell
		for _, d := range m.Workloads.Deployments.Degraded {
			dRows = append(dRows, []dashCell{
				{Text: d.Namespace + "/" + d.Name, Mono: true},
				{Text: fmt.Sprintf("%d", d.Desired), Right: true},
				{Text: fmt.Sprintf("%d", d.Available), Right: true},
				{Text: fmt.Sprintf("%d", d.Ready), Right: true},
			})
		}
		tDeploys = renderDashTable("降级 Deployment 明细", []dashTableCol{{Label: "命名空间 / Deployment"}, {Label: "期望", Right: true}, {Label: "可用", Right: true}, {Label: "就绪", Right: true}}, dRows, "")
	}

	tOOM := ""
	if len(m.Workloads.OOM.RecentDumps) > 0 {
		var oRows [][]dashCell
		for _, r := range m.Workloads.OOM.RecentDumps {
			oRows = append(oRows, []dashCell{
				{Text: r.Namespace + "/" + firstNonEmptyTrimmed(r.Pod, r.Service, r.ID), Mono: true},
				{Text: r.DumpType},
				{Text: r.Status},
				{Text: r.OccurredAt, Mono: true},
			})
		}
		tOOM = renderDashTable("近期 OOM 自动抓包记录", []dashTableCol{{Label: "Pod / 服务"}, {Label: "类型"}, {Label: "状态"}, {Label: "发生时间"}}, oRows, "")
	}

	var evRows [][]dashCell
	for _, ev := range m.Workloads.WarningEvents.Items {
		evRows = append(evRows, []dashCell{
			{Text: ev.Namespace + "/" + ev.Object, Mono: true},
			{Text: ev.Reason},
			{Text: fmt.Sprintf("%d", ev.Count), Right: true},
			{Text: ev.Message},
		})
	}
	evBlock := ""
	if len(evRows) > 0 {
		evBlock = `<details class="dash-details"><summary>近期 Warning 事件明细（共 ` + fmt.Sprintf("%d", m.Workloads.WarningEvents.Count) + ` 条，展示前 ` + fmt.Sprintf("%d", len(evRows)) + ` 条）</summary>` +
			renderDashTable("", []dashTableCol{{Label: "对象"}, {Label: "Reason"}, {Label: "次数", Right: true}, {Label: "消息"}}, evRows, "") + `</details>`
	}
	return kv + tPods + tDeploys + tOOM + evBlock
}

func renderTabAlerts(m *inspectionDashboardModel) string {
	if !m.Alerts.Available {
		return `<div class="dash-empty-box">活跃告警域未采集：` + html.EscapeString(firstNonEmptyTrimmed(m.Alerts.Error, "未知原因")) + `</div>`
	}
	kv := renderDashKVGrid([][2]string{
		{"Firing 活跃告警", fmt.Sprintf("%d", m.Alerts.Firing)},
		{"Critical / Warning / Info", fmt.Sprintf("%d / %d / %d", m.Alerts.Critical, m.Alerts.Warning, m.Alerts.Info)},
		{"已静默 / 被抑制", fmt.Sprintf("%d / %d", m.Alerts.Silenced, m.Alerts.Inhibited)},
	})
	var rows [][]dashCell
	for _, a := range m.Alerts.Items {
		rows = append(rows, []dashCell{
			{Text: a.Alertname, Mono: true},
			{Text: a.Severity},
			{Text: firstNonEmptyTrimmed(a.Instance, a.Namespace, "-"), Mono: true},
			{Text: a.Summary},
		})
	}
	return kv + renderDashTable("Firing 活跃告警列表", []dashTableCol{{Label: "告警名称"}, {Label: "级别"}, {Label: "实例 / 命名空间"}, {Label: "摘要"}}, rows, "当前无 Firing 告警")
}

func renderTabSLAAPM(m *inspectionDashboardModel) string {
	if !m.SLAAPM.Available {
		return `<div class="dash-empty-box">网关 SLA 与 APM 域未接入</div>`
	}
	var out strings.Builder
	if m.SLAAPM.SLA.Available {
		ov := m.SLAAPM.SLA.Overview
		if ov.Has5xxMetrics {
			av5xx := effectiveSLA5xxAvailPct(m.SLAAPM.SLA)
			kvItems := [][2]string{
				{"网关总请求 (" + m.Window + ")", fmt.Sprintf("%d", ov.TotalRequests)},
				{"服务端 5xx 可用率 / 5xx 错误率", fmt.Sprintf("%.4f%% / %.4f%%", av5xx, ov.Err5xxRatePct)},
				{"全口径可用率 / 30d 预算", fmt.Sprintf("%.3f%% / %.1f%% (%.2fx)", ov.AvailabilityPct, ov.ErrorBudgetRemainPct, ov.BurnRate)},
				{"P95 / P99 延迟", fmt.Sprintf("%.1f ms / %.1f ms", ov.P95Ms, ov.P99Ms)},
			}
			if m.SLAAPM.SLA.StatusBreakdown.Available {
				sb := m.SLAAPM.SLA.StatusBreakdown
				kvItems = append(kvItems, [2]string{
					"异常状态码分布 (5xx / 404 / 499 / 其他4xx)",
					fmt.Sprintf("%d / %d / %d / %d", sb.Err5xxCount, sb.Err404Count, sb.Err499Count, sb.ErrOther4xxCount),
				})
			}
			if m.SLAAPM.SLA.AlertPolicy.Known {
				ap := m.SLAAPM.SLA.AlertPolicy
				stateText := "关闭"
				if ap.AlertEnabled {
					stateText = "开启"
				}
				kvItems = append(kvItems, [2]string{
					"SLA v2 告警策略",
					fmt.Sprintf("v%d · 告警%s · 4xx忽略404=%t", ap.RuleSchemaVersion, stateText, ap.Client4xxIgnore404),
				})
			}
			out.WriteString(renderDashKVGrid(kvItems))
		} else {
			out.WriteString(renderDashKVGrid([][2]string{
				{"网关总请求 (" + m.Window + ")", fmt.Sprintf("%d", ov.TotalRequests)},
				{"可用率 / 错误率", fmt.Sprintf("%.3f%% / %.3f%%", ov.AvailabilityPct, ov.ErrorRatePct)},
				{"P95 / P99 延迟", fmt.Sprintf("%.1f ms / %.1f ms", ov.P95Ms, ov.P99Ms)},
				{"错误预算剩余 / 消耗率", fmt.Sprintf("%.1f%% / %.2fx", ov.ErrorBudgetRemainPct, ov.BurnRate)},
			}))
		}
		var slowRows [][]dashCell
		for _, sp := range m.SLAAPM.SLA.TopSlowPaths {
			slowRows = append(slowRows, []dashCell{
				{Text: sp.Path, Mono: true},
				{Text: fmt.Sprintf("%d", sp.Count), Right: true},
				{Text: fmt.Sprintf("%.1f ms", sp.P95Ms), Right: true},
				{Text: fmt.Sprintf("%.2f%%", sp.ErrorRatePct), Right: true},
			})
		}
		out.WriteString(renderDashTable("Top 慢接口 (P95)", []dashTableCol{{Label: "接口路径"}, {Label: "请求数", Right: true}, {Label: "P95", Right: true}, {Label: "错误率", Right: true}}, slowRows, "暂无慢接口样本"))

		if ov.Has5xxMetrics {
			var rows5xx [][]dashCell
			for _, p5 := range m.SLAAPM.SLA.Top5xxPaths {
				rows5xx = append(rows5xx, []dashCell{
					{Text: p5.Path, Mono: true},
					{Text: fmt.Sprintf("%d", p5.Err5xxCount), Right: true},
					{Text: fmt.Sprintf("%d", p5.DominantStatus), Right: true},
				})
			}
			out.WriteString(renderDashTable("Top 服务端 5xx 错误接口", []dashTableCol{{Label: "接口路径"}, {Label: "5xx 次数", Right: true}, {Label: "主状态码", Right: true}}, rows5xx, "观测窗内无服务端 5xx 异常接口"))
		}

		var errRows [][]dashCell
		if ov.Has5xxMetrics {
			for _, ep := range m.SLAAPM.SLA.TopErrorPaths {
				statusLabel := "-"
				if ep.DominantStatus > 0 {
					statusLabel = fmt.Sprintf("%d (5xx: %d)", ep.DominantStatus, ep.Err5xxCount)
				}
				errRows = append(errRows, []dashCell{
					{Text: ep.Path, Mono: true},
					{Text: fmt.Sprintf("%d", ep.Count), Right: true},
					{Text: fmt.Sprintf("%d", ep.ErrorCount), Right: true},
					{Text: fmt.Sprintf("%.2f%%", ep.ErrorRatePct), Right: true},
					{Text: statusLabel, Right: true},
				})
			}
			out.WriteString(renderDashTable("Top 错误接口", []dashTableCol{{Label: "接口路径"}, {Label: "请求数", Right: true}, {Label: "错误数", Right: true}, {Label: "错误率", Right: true}, {Label: "主状态码 / 5xx", Right: true}}, errRows, "暂无高错误率接口"))
		} else {
			for _, ep := range m.SLAAPM.SLA.TopErrorPaths {
				errRows = append(errRows, []dashCell{
					{Text: ep.Path, Mono: true},
					{Text: fmt.Sprintf("%d", ep.Count), Right: true},
					{Text: fmt.Sprintf("%d", ep.ErrorCount), Right: true},
					{Text: fmt.Sprintf("%.2f%%", ep.ErrorRatePct), Right: true},
				})
			}
			out.WriteString(renderDashTable("Top 错误接口", []dashTableCol{{Label: "接口路径"}, {Label: "请求数", Right: true}, {Label: "错误数", Right: true}, {Label: "错误率", Right: true}}, errRows, "暂无高错误率接口"))
		}
	} else {
		out.WriteString(`<div class="dash-empty-box">网关 SLA（ClickHouse）未接入：` + html.EscapeString(firstNonEmptyTrimmed(m.SLAAPM.SLA.Error, "数据源不可用")) + `</div>`)
	}

	if m.SLAAPM.APM.Available {
		s := m.SLAAPM.APM.Summary
		out.WriteString(`<div class="dash-table-title">APM 应用全景汇总</div>`)
		out.WriteString(renderDashKVGrid([][2]string{
			{"纳管应用总数", fmt.Sprintf("%d", s.Total)},
			{"正常 / 警告 / 严重", fmt.Sprintf("%d / %d / %d", s.OK, s.Warning, s.Critical)},
			{"含日志错误应用", fmt.Sprintf("%d", s.LogErrors)},
		}))
		if len(m.SLAAPM.APM.AbnormalApps) > 0 {
			var aRows [][]dashCell
			for _, ap := range m.SLAAPM.APM.AbnormalApps {
				aRows = append(aRows, []dashCell{
					{Text: ap.Namespace + "/" + ap.Name, Mono: true},
					{Text: ap.Kind},
					{Text: ap.Status},
					{Text: ap.Latency, Right: true},
					{Text: ap.Errors, Right: true},
				})
			}
			out.WriteString(renderDashTable("APM 异常应用明细", []dashTableCol{{Label: "命名空间 / 应用"}, {Label: "类型"}, {Label: "状态"}, {Label: "延迟", Right: true}, {Label: "错误", Right: true}}, aRows, ""))
		}
	} else {
		out.WriteString(`<div class="dash-empty-box" style="margin-top:10px">APM 应用监控未就绪：` + html.EscapeString(firstNonEmptyTrimmed(m.SLAAPM.APM.Error, "指标未启用")) + `</div>`)
	}
	return out.String()
}

func renderTabBackupHosts(m *inspectionDashboardModel) string {
	if !m.BackupHosts.Available {
		return `<div class="dash-empty-box">Velero 备份与纳管主机域未接入</div>`
	}
	bk, hs := m.BackupHosts.Backup, m.BackupHosts.Hosts
	var out strings.Builder
	if bk.Available {
		out.WriteString(renderDashKVGrid([][2]string{
			{"Velero 备份计划 / 暂停", fmt.Sprintf("%d / %d", bk.TotalSchedules, bk.PausedSchedules)},
			{"24h 失败备份 / 最近成功", fmt.Sprintf("%d / %s", bk.FailedRecent24h, firstNonEmptyTrimmed(bk.LastSuccessAt, "-"))},
		}))
		var bRows [][]dashCell
		for _, fb := range bk.FailedRecentItems {
			bRows = append(bRows, []dashCell{{Text: fb.Name, Mono: true}, {Text: fb.Schedule}, {Text: fb.Phase}, {Text: fmt.Sprintf("%d", fb.Errors), Right: true}, {Text: fb.CreatedAt, Mono: true}})
		}
		out.WriteString(renderDashTable("近 24h 失败备份记录", []dashTableCol{{Label: "备份名"}, {Label: "计划"}, {Label: "状态"}, {Label: "错误数", Right: true}, {Label: "创建时间"}}, bRows, "近 24h 无失败备份记录"))
	} else {
		out.WriteString(`<div class="dash-empty-box">Velero 备份未接入：` + html.EscapeString(firstNonEmptyTrimmed(bk.Error, "未启用或未配置存储")) + `</div>`)
	}

	if hs.Available {
		out.WriteString(`<div class="dash-table-title">纳管主机资产</div>`)
		out.WriteString(renderDashKVGrid([][2]string{
			{"纳管主机在线", fmt.Sprintf("%d / %d", hs.Online, hs.Total)},
			{"离线 / 认证失败主机", fmt.Sprintf("%d / %d", hs.Offline, hs.AuthFailed)},
		}))
		var hRows [][]dashCell
		for _, ah := range hs.AbnormalHosts {
			hRows = append(hRows, []dashCell{
				{Text: firstNonEmptyTrimmed(ah.Name, ah.IP), Mono: true},
				{Text: ah.IP, Mono: true},
				{Text: ah.Status},
				{Text: fmt.Sprintf("%.0f%% / %.0f%% / %.0f%%", ah.CPUPct, ah.MemPct, ah.DiskPct), Right: true},
				{Text: firstNonEmptyTrimmed(ah.Error, "-")},
			})
		}
		out.WriteString(renderDashTable("异常或高负载纳管主机", []dashTableCol{{Label: "主机名"}, {Label: "IP"}, {Label: "状态"}, {Label: "CPU/Mem/Disk", Right: true}, {Label: "说明"}}, hRows, "全部纳管主机在线且水位正常"))
	} else {
		out.WriteString(`<div class="dash-empty-box" style="margin-top:10px">纳管主机域未接入：` + html.EscapeString(firstNonEmptyTrimmed(hs.Error, "未启用")) + `</div>`)
	}
	return out.String()
}
