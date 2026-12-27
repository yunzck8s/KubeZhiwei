package service

import (
	"fmt"
	"html"
	"math"
	"strings"
)

// ===== 离线巡检报告纯内联 SVG 图表引擎与 CDS 2.0 仪表盘样式（零外链 / 打印友好） =====

type svgChartSegment struct {
	Label        string
	Value        int
	ColorVar     string
	DisplayValue string
}

type svgBarRow struct {
	Label        string
	FullTitle    string
	Value        float64
	DisplayValue string
	ColorVar     string
}

type svgStackedSegment struct {
	Label    string
	Count    int
	ColorVar string
}

type svgStackedRow struct {
	Label    string
	Total    int
	SubText  string
	Segments []svgStackedSegment
}

func sanitizeSVGColor(c string) string {
	c = strings.TrimSpace(c)
	if strings.HasPrefix(c, "var(--cds-") && strings.HasSuffix(c, ")") {
		token := c[len("var(--cds-") : len(c)-1]
		if token != "" {
			valid := true
			for i := 0; i < len(token); i++ {
				ch := token[i]
				if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-') {
					valid = false
					break
				}
			}
			if valid {
				return c
			}
		}
	}
	return "var(--cds-interact)"
}

// renderSVGHealthGauge 渲染 Hero 右侧 104x104 纯内联 SVG 健康评分环形仪表盘。
// 当 hasScore=false（0 域可用）时显示 "—"，绝不虚标高分。
func renderSVGHealthGauge(score int, hasScore bool, level string) string {
	return renderSVGHealthGaugeWithTitle(score, hasScore, level, "")
}

func renderHeroHealthGauge(m *inspectionDashboardModel, level string) string {
	if m == nil {
		return ""
	}
	title := ""
	if m.HasScore {
		if len(m.Deductions) == 0 {
			title = fmt.Sprintf("健康评分 %d/100（五域无扣分）", m.Score)
		} else {
			parts := make([]string, 0, len(m.Deductions))
			for _, d := range m.Deductions {
				parts = append(parts, fmt.Sprintf("%s -%d/%d", d.Domain, d.Points, d.Weight))
			}
			title = fmt.Sprintf("健康评分 %d/100（扣分：%s）", m.Score, strings.Join(parts, "，"))
		}
	}
	return renderSVGHealthGaugeWithTitle(m.Score, m.HasScore, level, title)
}

func renderSVGHealthGaugeWithTitle(score int, hasScore bool, level, customTitle string) string {
	const r = 42.0
	const circ = 2 * math.Pi * r
	strokeColor := "var(--cds-text-muted)"
	valText := "—"
	subText := "暂无有效域"
	dash := 0.0

	if hasScore {
		if score < 0 {
			score = 0
		} else if score > 100 {
			score = 100
		}
		dash = circ * float64(score) / 100.0
		valText = fmt.Sprintf("%d", score)
		subText = "健康评分 / 100"
		switch {
		case level == ScheduleHealthCritical || score < 60:
			strokeColor = "var(--cds-error)"
		case level == ScheduleHealthWarning || score < 85:
			strokeColor = "var(--cds-warning)"
		default:
			strokeColor = "var(--cds-success)"
		}
	}

	arc := ""
	if hasScore && dash > 0 {
		arc = fmt.Sprintf(`<circle cx="52" cy="52" r="%.0f" fill="none" stroke="%s" stroke-width="8" stroke-linecap="round" stroke-dasharray="%.2f %.2f" transform="rotate(-90 52 52)"/>`,
			r, strokeColor, dash, circ)
	}
	titleText := firstNonEmptyTrimmed(customTitle, subText+": "+valText)
	escTitle := html.EscapeString(titleText)

	return fmt.Sprintf(`<div class="hero-gauge-box" title="%s" aria-label="%s">
  <svg class="hero-gauge-svg" viewBox="0 0 104 104" width="104" height="104" role="img" aria-label="%s">
    <title>%s</title>
    <circle cx="52" cy="52" r="%.0f" fill="none" stroke="var(--cds-surface-4)" stroke-width="8"/>
    %s
    <text x="52" y="51" text-anchor="middle" dominant-baseline="central" class="svg-gauge-num tabular-nums" fill="%s">%s</text>
    <text x="52" y="72" text-anchor="middle" class="svg-gauge-cap" fill="var(--cds-text-tertiary)">%s</text>
  </svg>
</div>`,
		escTitle, escTitle, escTitle, escTitle,
		r, arc, strokeColor, html.EscapeString(valText), html.EscapeString(subText))
}

// renderSVGMiniRing 渲染 72x72 纯内联 SVG 百分比迷你圆环（用于 SLA 可用率等场景）。
func renderSVGMiniRing(pct float64, hasData bool, colorVar, centerText, subText string) string {
	const r = 28.0
	const circ = 2 * math.Pi * r
	c := sanitizeSVGColor(colorVar)
	dash := 0.0
	if hasData {
		clamped := math.Max(0, math.Min(100, pct))
		dash = circ * clamped / 100.0
	} else {
		c = "var(--cds-text-muted)"
	}
	arc := ""
	if hasData && dash > 0 {
		arc = fmt.Sprintf(`<circle cx="36" cy="36" r="%.0f" fill="none" stroke="%s" stroke-width="6" stroke-linecap="round" stroke-dasharray="%.2f %.2f" transform="rotate(-90 36 36)"/>`,
			r, c, dash, circ)
	}
	return fmt.Sprintf(`<svg viewBox="0 0 72 72" width="72" height="72" class="dash-mini-ring" role="img" aria-label="%s %s">
  <title>%s: %s</title>
  <circle cx="36" cy="36" r="%.0f" fill="none" stroke="var(--cds-surface-4)" stroke-width="6"/>
  %s
  <text x="36" y="36" text-anchor="middle" dominant-baseline="central" class="svg-mini-val tabular-nums" fill="var(--cds-text-primary)">%s</text>
</svg>`,
		html.EscapeString(subText), html.EscapeString(centerText),
		html.EscapeString(subText), html.EscapeString(centerText),
		r, arc, html.EscapeString(centerText))
}

// renderSVGDonutChart 渲染纯内联 SVG 环形甜甜圈图 + 右侧对齐数值图例。
func renderSVGDonutChart(segments []svgChartSegment, centerValue, centerLabel string) string {
	const r = 50.0
	const circ = 2 * math.Pi * r
	total := 0
	for _, seg := range segments {
		if seg.Value > 0 {
			total += seg.Value
		}
	}

	var rings strings.Builder
	var legend strings.Builder
	offset := 0.0
	for _, seg := range segments {
		c := sanitizeSVGColor(seg.ColorVar)
		pct := 0.0
		if total > 0 && seg.Value > 0 {
			pct = float64(seg.Value) * 100.0 / float64(total)
			segLen := circ * float64(seg.Value) / float64(total)
			gap := 0.0
			if segLen > 3 && total > seg.Value {
				gap = 1.6
			}
			drawLen := math.Max(0, segLen-gap)
			fmt.Fprintf(&rings, `<circle cx="70" cy="70" r="%.0f" fill="none" stroke="%s" stroke-width="16" stroke-dasharray="%.2f %.2f" stroke-dashoffset="-%.2f" transform="rotate(-90 70 70)"><title>%s: %d (%.1f%%)</title></circle>`,
				r, c, drawLen, circ, offset, html.EscapeString(seg.Label), seg.Value, pct)
			offset += segLen
		}
		disp := seg.DisplayValue
		if disp == "" {
			disp = fmt.Sprintf("%d", seg.Value)
		}
		pctTxt := "0%"
		if total > 0 {
			pctTxt = fmt.Sprintf("%.1f%%", pct)
		}
		fmt.Fprintf(&legend, `<div class="dash-legend-row"><span class="dash-legend-left"><span class="dash-swatch" style="background:%s"></span><span class="dash-legend-name">%s</span></span><span class="dash-legend-val tabular-nums">%s <span class="dash-legend-pct">(%s)</span></span></div>`,
			c, html.EscapeString(seg.Label), html.EscapeString(disp), pctTxt)
	}

	return fmt.Sprintf(`<div class="dash-donut-wrap">
  <svg viewBox="0 0 140 140" width="140" height="140" class="dash-donut-svg" role="img" aria-label="%s %s">
    <title>%s: %s</title>
    <circle cx="70" cy="70" r="%.0f" fill="none" stroke="var(--cds-surface-4)" stroke-width="16"/>
    %s
    <text x="70" y="66" text-anchor="middle" dominant-baseline="central" class="svg-donut-num tabular-nums" fill="var(--cds-text-primary)">%s</text>
    <text x="70" y="85" text-anchor="middle" class="svg-donut-cap" fill="var(--cds-text-tertiary)">%s</text>
  </svg>
  <div class="dash-donut-legend">%s</div>
</div>`,
		html.EscapeString(centerLabel), html.EscapeString(centerValue),
		html.EscapeString(centerLabel), html.EscapeString(centerValue),
		r, rings.String(), html.EscapeString(centerValue), html.EscapeString(centerLabel), legend.String())
}

func truncateSVGLabel(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 8 || s == "" {
		return truncateInspectionRunes(s, maxRunes)
	}
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	if strings.HasPrefix(s, "/") {
		head := 6
		tail := maxRunes - head - 1
		if tail > 3 {
			return string(rs[:head]) + "…" + string(rs[len(rs)-tail:])
		}
	}
	return string(rs[:maxRunes]) + "…"
}

// renderSVGHBarChart 渲染带可选告警/严重阈值参考线的纯内联 SVG 水平条形图。
func renderSVGHBarChart(rows []svgBarRow, maxScale, warnAt, critAt float64, unitLabel string) string {
	if len(rows) == 0 {
		return `<div class="dash-empty-box">暂无指标样本</div>`
	}
	maxVal := maxScale
	if maxVal <= 0 {
		for _, r := range rows {
			if r.Value > maxVal {
				maxVal = r.Value
			}
		}
		if maxVal <= 0 {
			maxVal = 100
		}
	}

	const (
		vbW      = 520.0
		labelEnd = 178.0
		trackX   = 186.0
		trackW   = 252.0
		valX     = 514.0
		rowH     = 28.0
		topPad   = 18.0
		botPad   = 10.0
	)
	totalH := topPad + float64(len(rows))*rowH + botPad

	var b strings.Builder
	fmt.Fprintf(&b, `<svg viewBox="0 0 %.0f %.0f" class="dash-hbar-svg" role="img" aria-label="水平柱状图">`, vbW, totalH)

	// 顶部刻度线与垂直参考虚线
	gridTicks := []float64{0, 0.25, 0.5, 0.75, 1.0}
	for _, frac := range gridTicks {
		gx := trackX + trackW*frac
		tickVal := maxVal * frac
		tickTxt := fmt.Sprintf("%.0f%s", tickVal, unitLabel)
		fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="var(--cds-border-subtle)" stroke-width="1"/>`,
			gx, topPad-2, gx, totalH-botPad+2)
		fmt.Fprintf(&b, `<text x="%.1f" y="11" text-anchor="middle" class="svg-axis-tick tabular-nums" fill="var(--cds-text-muted)">%s</text>`,
			gx, html.EscapeString(tickTxt))
	}

	drawThreshold := func(th float64, color string) {
		if th <= 0 || th > maxVal {
			return
		}
		tx := trackX + trackW*(th/maxVal)
		fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="1" stroke-dasharray="3 3" opacity="0.8"/>`,
			tx, topPad-2, tx, totalH-botPad+2, color)
	}
	drawThreshold(warnAt, "var(--cds-warning)")
	drawThreshold(critAt, "var(--cds-error)")

	for idx, row := range rows {
		yCenter := topPad + float64(idx)*rowH + rowH/2
		barY := yCenter - 5.5
		ratio := 0.0
		if maxVal > 0 && row.Value > 0 {
			ratio = math.Min(1.0, row.Value/maxVal)
		}
		fillW := trackW * ratio
		if row.Value > 0 && fillW < 3 {
			fillW = 3
		}
		shortLabel := truncateSVGLabel(row.Label, 24)
		fullTitle := firstNonEmptyTrimmed(row.FullTitle, row.Label)
		c := sanitizeSVGColor(row.ColorVar)

		fmt.Fprintf(&b, `<g><title>%s: %s</title>`, html.EscapeString(fullTitle), html.EscapeString(row.DisplayValue))
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="end" dominant-baseline="central" class="svg-bar-label" fill="var(--cds-text-secondary)">%s</text>`,
			labelEnd, yCenter, html.EscapeString(shortLabel))
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="11" rx="5.5" fill="var(--cds-surface-4)"/>`,
			trackX, barY, trackW)
		if fillW > 0 {
			fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="11" rx="5.5" fill="%s"/>`,
				trackX, barY, fillW, c)
		}
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="end" dominant-baseline="central" class="svg-bar-val tabular-nums" fill="var(--cds-text-primary)">%s</text></g>`,
			valX, yCenter, html.EscapeString(row.DisplayValue))
	}
	b.WriteString(`</svg>`)
	return b.String()
}

// renderSVGStackedBarRows 渲染分组堆叠水平条形图（用于告警级别占比等）。
func renderSVGStackedBarRows(rows []svgStackedRow) string {
	if len(rows) == 0 {
		return `<div class="dash-empty-box">暂无分类数据</div>`
	}
	const (
		vbW      = 520.0
		labelEnd = 116.0
		trackX   = 124.0
		trackW   = 246.0
		valX     = 514.0
		rowH     = 26.0
		topPad   = 6.0
		botPad   = 6.0
	)
	totalH := topPad + float64(len(rows))*rowH + botPad
	var b strings.Builder
	fmt.Fprintf(&b, `<svg viewBox="0 0 %.0f %.0f" class="dash-hbar-svg" role="img" aria-label="堆叠分布图">`, vbW, totalH)

	for idx, row := range rows {
		yCenter := topPad + float64(idx)*rowH + rowH/2
		barY := yCenter - 5.5
		fmt.Fprintf(&b, `<g><title>%s: %s</title>`, html.EscapeString(row.Label), html.EscapeString(row.SubText))
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="end" dominant-baseline="central" class="svg-bar-label" fill="var(--cds-text-secondary)">%s</text>`,
			labelEnd, yCenter, html.EscapeString(truncateInspectionRunes(row.Label, 14)))
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="11" rx="5.5" fill="var(--cds-surface-4)"/>`,
			trackX, barY, trackW)

		if row.Total > 0 {
			curX := trackX
			for _, seg := range row.Segments {
				if seg.Count <= 0 {
					continue
				}
				w := trackW * float64(seg.Count) / float64(row.Total)
				if w < 2 {
					w = 2
				}
				if curX+w > trackX+trackW {
					w = trackX + trackW - curX
				}
				if w > 0 {
					fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="11" rx="2" fill="%s"><title>%s: %d</title></rect>`,
						curX, barY, w, sanitizeSVGColor(seg.ColorVar), html.EscapeString(seg.Label), seg.Count)
					curX += w
				}
			}
		}
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="end" dominant-baseline="central" class="svg-bar-val tabular-nums" fill="var(--cds-text-secondary)">%s</text></g>`,
			valX, yCenter, html.EscapeString(row.SubText))
	}
	b.WriteString(`</svg>`)
	return b.String()
}

// htmlReportDashboardCSS 返回符合 KubeZhiwei CDS 2.0（DESIGN.md）的可视化巡检仪表盘扩展样式（暗/浅双模 + 打印展开）。
func htmlReportDashboardCSS() string {
	return `
    :root, :root[data-theme="dark"] {
      --cds-series-1: #60a5fa; --cds-series-2: #2dd4bf; --cds-series-3: #a78bfa;
      --cds-series-4: #38bdf8; --cds-series-5: #f472b6; --cds-series-6: #818cf8;
    }
    :root[data-theme="light"] {
      --cds-series-1: #2563eb; --cds-series-2: #0d9488; --cds-series-3: #7c3aed;
      --cds-series-4: #0284c7; --cds-series-5: #db2777; --cds-series-6: #4f46e5;
    }
    .shell { max-width: 1360px; }
    .page-grid { grid-template-columns: 200px minmax(0, 1fr); }
    .report-hero-grid { display: flex; align-items: center; justify-content: space-between; gap: 20px; flex-wrap: wrap; }
    .report-hero-main { flex: 1 1 360px; min-width: 0; }
    .hero-score-breakdown { margin-top: 10px; display: flex; flex-wrap: wrap; align-items: center; gap: 6px; }
    .hero-score-breakdown-label { font-size: 11px; color: var(--cds-text-tertiary); font-weight: var(--cds-wght-semibold); margin-right: 2px; }
    .hero-score-chip { display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 6px; background: var(--cds-surface-3); color: var(--cds-text-secondary); font-size: 11px; line-height: 17px; }
    .hero-score-note { font-size: 11px; color: var(--cds-text-muted); margin-left: 2px; }
    .hero-gauge-box { background: var(--cds-surface-3); border-radius: 12px; padding: 8px 12px; display: flex; align-items: center; justify-content: center; flex-shrink: 0; }
    .hero-gauge-svg { display: block; }
    .svg-gauge-num { font-size: 24px; font-weight: var(--cds-wght-semibold); }
    .svg-gauge-cap { font-size: 11px; }
    .svg-mini-val { font-size: 13px; font-weight: var(--cds-wght-semibold); }
    .svg-donut-num { font-size: 20px; font-weight: var(--cds-wght-semibold); }
    .svg-donut-cap { font-size: 11px; }
    .svg-axis-tick { font-size: 11px; }
    .svg-bar-label, .svg-bar-val { font-size: 12px; }
    .dash-section { margin-bottom: 18px; scroll-margin-top: 64px; }
    .dash-section-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; margin-bottom: 10px; }
    .dash-section-title { margin: 0; font-size: 15px; line-height: 22px; font-weight: var(--cds-wght-semibold); color: var(--cds-text-primary); display: inline-flex; align-items: center; gap: 8px; }
    .dash-section-note { font-size: 12px; color: var(--cds-text-tertiary); }
    .dash-domain-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; }
    .dash-domain-card { text-align: left; font-family: inherit; border: none; background: var(--cds-surface-2); border-radius: 10px; box-shadow: var(--cds-panel-shadow); padding: 12px 14px; cursor: pointer; display: flex; flex-direction: column; gap: 6px; min-width: 0; color: inherit; transition: transform 140ms ease-out, background-color 140ms ease-out; }
    .dash-domain-card:hover { background: var(--cds-surface-3); transform: translateY(-1px); }
    .dash-domain-card:focus-visible { outline: 2px solid var(--cds-interact); outline-offset: 2px; }
    .dash-domain-top { display: flex; align-items: center; justify-content: space-between; gap: 8px; width: 100%; }
    .dash-domain-name { font-size: 12px; font-weight: var(--cds-wght-semibold); color: var(--cds-text-secondary); }
    .dash-domain-badge { display: inline-flex; align-items: center; gap: 4px; padding: 1px 7px; border-radius: 999px; font-size: 11px; font-weight: var(--cds-wght-semibold); white-space: nowrap; }
    .dash-domain-kpi { font-size: 18px; line-height: 24px; font-weight: var(--cds-wght-semibold); color: var(--cds-text-primary); }
    .dash-domain-sub { font-size: 12px; color: var(--cds-text-tertiary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
    .dash-mini-track { width: 100%; height: 4px; border-radius: 999px; background: var(--cds-surface-4); overflow: hidden; margin-top: 2px; }
    .dash-mini-fill { height: 100%; border-radius: 999px; }
    .dash-charts-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }
    .dash-card { background: var(--cds-surface-2); border-radius: 12px; box-shadow: var(--cds-panel-shadow); padding: 15px 16px; min-width: 0; display: flex; flex-direction: column; gap: 10px; }
    .dash-card-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
    .dash-card-title { font-size: 14px; font-weight: var(--cds-wght-semibold); color: var(--cds-text-primary); }
    .dash-card-meta { font-size: 11px; color: var(--cds-text-tertiary); }
    .dash-hbar-svg { width: 100%; height: auto; display: block; overflow: visible; }
    .dash-donut-wrap { display: flex; align-items: center; gap: 16px; flex-wrap: wrap; }
    .dash-donut-svg { flex-shrink: 0; }
    .dash-donut-legend { flex: 1 1 170px; display: flex; flex-direction: column; gap: 6px; min-width: 0; }
    .dash-legend-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; font-size: 12px; }
    .dash-legend-left { display: inline-flex; align-items: center; gap: 7px; min-width: 0; }
    .dash-swatch { width: 9px; height: 9px; border-radius: 3px; flex-shrink: 0; display: inline-block; }
    .dash-legend-name { color: var(--cds-text-secondary); }
    .dash-legend-val { color: var(--cds-text-primary); font-weight: 500; white-space: nowrap; }
    .dash-legend-pct { color: var(--cds-text-tertiary); font-weight: 400; }
    .dash-pill-row { display: flex; flex-wrap: wrap; gap: 6px; }
    .dash-stat-pill { display: inline-flex; align-items: center; gap: 5px; padding: 3px 9px; border-radius: 6px; background: var(--cds-surface-3); font-size: 12px; color: var(--cds-text-secondary); }
    .dash-stat-pill strong { font-weight: var(--cds-wght-semibold); color: var(--cds-text-primary); }
    .dash-sla-top { display: flex; align-items: center; gap: 14px; flex-wrap: wrap; }
    .dash-sla-kpis { flex: 1 1 200px; display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; min-width: 0; }
    .dash-sla-kpi { background: var(--cds-surface-3); border-radius: 8px; padding: 7px 10px; }
    .dash-sla-kpi-k { font-size: 11px; color: var(--cds-text-tertiary); }
    .dash-sla-kpi-v { font-size: 15px; font-weight: var(--cds-wght-semibold); color: var(--cds-text-primary); margin-top: 1px; }
    .dash-subblock-title { font-size: 12px; font-weight: var(--cds-wght-semibold); color: var(--cds-text-secondary); margin: 2px 0 -4px; }
    .dash-empty-box { padding: 14px 12px; border-radius: 8px; background: var(--cds-surface-3); color: var(--cds-text-tertiary); font-size: 12px; text-align: center; }
    .dash-empty-ok { background: var(--cds-tint-success); color: var(--cds-success); }
    .dash-workspace { background: var(--cds-surface-2); border-radius: 12px; box-shadow: var(--cds-panel-shadow); padding: 14px 18px 18px; }
    .dash-tablist { display: flex; gap: 4px; overflow-x: auto; border-bottom: 1px solid var(--cds-border-subtle); padding-bottom: 2px; margin-bottom: 12px; }
    .dash-tab { position: relative; display: inline-flex; align-items: center; gap: 6px; height: 34px; padding: 0 11px; border: none; border-radius: 7px 7px 0 0; background: transparent; color: var(--cds-text-tertiary); font-family: inherit; font-size: 12px; font-weight: 500; cursor: pointer; white-space: nowrap; }
    .dash-tab:hover { color: var(--cds-text-primary); background: var(--cds-surface-3); }
    .dash-tab[aria-selected="true"] { color: var(--cds-text-primary); font-weight: var(--cds-wght-semibold); }
    .dash-tab[aria-selected="true"]::after { content: ""; position: absolute; inset-inline: 8px; inset-block-end: -2px; border-bottom: 2px solid var(--cds-interact); }
    .dash-tab-cnt { padding: 0 6px; border-radius: 999px; font-size: 11px; line-height: 16px; background: var(--cds-surface-3); color: var(--cds-text-secondary); }
    .dash-tab-cnt-bad { background: var(--cds-tint-error); color: var(--cds-error); }
    .dash-tab-cnt-warn { background: var(--cds-tint-warning); color: var(--cds-warning); }
    .dash-kv-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 8px; margin-bottom: 12px; }
    .dash-kv-item { background: var(--cds-surface-3); border-radius: 8px; padding: 8px 10px; }
    .dash-kv-label { font-size: 11px; color: var(--cds-text-tertiary); }
    .dash-kv-val { font-size: 14px; font-weight: var(--cds-wght-semibold); color: var(--cds-text-primary); margin-top: 2px; }
    .dash-table-title { font-size: 12px; font-weight: var(--cds-wght-semibold); color: var(--cds-text-secondary); margin: 12px 0 6px; }
    .dash-ai-badge { display: inline-flex; align-items: center; gap: 5px; padding: 2px 8px; border-radius: 999px; background: var(--cds-tint-clay); color: var(--cds-clay); font-size: 11px; font-weight: var(--cds-wght-semibold); }
    .md h2.md-bracket-h2 { margin-top: 18px; }
    .dash-details { margin-top: 10px; border-radius: 8px; background: var(--cds-surface-3); padding: 8px 12px; }
    .dash-details > summary { cursor: pointer; font-size: 12px; font-weight: var(--cds-wght-semibold); color: var(--cds-interact-text); }
    @media (max-width: 1100px) { .page-grid { grid-template-columns: minmax(0, 1fr); } .toc-rail { display: none; } }
    @media (max-width: 960px) { .dash-domain-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
    @media (max-width: 820px) { .dash-charts-grid { grid-template-columns: minmax(0, 1fr); } }
    @media (max-width: 600px) { .dash-domain-grid { grid-template-columns: minmax(0, 1fr); } .dash-sla-kpis { grid-template-columns: minmax(0, 1fr); } }
    @media print {
      .dash-domain-card, .dash-card { box-shadow: none; border: 1px solid #dfe2e8; break-inside: avoid; }
      .dash-workspace { box-shadow: none; border: 1px solid #dfe2e8; }
      .dash-tablist { display: none !important; }
      .dash-tabpanel[hidden] { display: block !important; margin-top: 14px; padding-top: 10px; border-top: 1px solid #dfe2e8; }
      .dash-tabpanel::before { content: attr(data-tab-label); display: block; font-size: 13px; font-weight: 600; color: #111827; margin-bottom: 8px; }
      .dash-charts-grid { grid-template-columns: minmax(0, 1fr) !important; }
    }`
}

func htmlReportScriptBlock() string {
	return `<script>
    (function () {
      var root = document.documentElement;
      var toggleBtn = document.getElementById('theme-toggle');
      var printBtn = document.getElementById('print-btn');
      function applyTheme(next) {
        root.setAttribute('data-theme', next);
        if (toggleBtn) toggleBtn.textContent = next === 'dark' ? '切换浅色' : '切换暗色';
        try { window.localStorage.setItem('kubea_report_theme', next); } catch (e) {}
      }
      try {
        var saved = window.localStorage.getItem('kubea_report_theme');
        if (saved === 'light' || saved === 'dark') applyTheme(saved);
      } catch (e) {}
      if (toggleBtn) toggleBtn.addEventListener('click', function () { applyTheme(root.getAttribute('data-theme') === 'light' ? 'dark' : 'light'); });
      if (printBtn) printBtn.addEventListener('click', function () { window.print(); });
      function switchDashTab(tabId) {
        var ws = document.querySelector('[data-dash-tabs="main"]');
        if (!ws) return;
        var btns = ws.querySelectorAll('.dash-tablist > [role="tab"]');
        var panels = ws.querySelectorAll(':scope > .dash-tabpanel');
        for (var i = 0; i < btns.length; i++) {
          var active = btns[i].getAttribute('data-dash-tab') === tabId;
          btns[i].setAttribute('aria-selected', active ? 'true' : 'false');
          btns[i].setAttribute('tabindex', active ? '0' : '-1');
        }
        for (var j = 0; j < panels.length; j++) {
          if (panels[j].id === 'dash-panel-' + tabId) panels[j].removeAttribute('hidden');
          else panels[j].setAttribute('hidden', '');
        }
      }
      document.addEventListener('click', function (ev) {
        var jumpBtn = ev.target && ev.target.closest ? ev.target.closest('[data-dash-jump]') : null;
        if (jumpBtn) {
          switchDashTab(jumpBtn.getAttribute('data-dash-jump'));
          var wsEl = document.getElementById('sec-workspace');
          if (wsEl && wsEl.scrollIntoView) wsEl.scrollIntoView({ behavior: 'smooth', block: 'start' });
          return;
        }
        var dashBtn = ev.target && ev.target.closest ? ev.target.closest('[role="tab"][data-dash-tab]') : null;
        if (dashBtn) {
          switchDashTab(dashBtn.getAttribute('data-dash-tab'));
        }
      });
      var prevClosedDetails = [];
      window.addEventListener('beforeprint', function () {
        prevClosedDetails = [];
        var list = document.querySelectorAll('details');
        for (var i = 0; i < list.length; i++) {
          if (!list[i].open) { prevClosedDetails.push(list[i]); list[i].open = true; }
        }
      });
      window.addEventListener('afterprint', function () {
        for (var i = 0; i < prevClosedDetails.length; i++) prevClosedDetails[i].open = false;
        prevClosedDetails = [];
      });
    })();
  </script>`
}
