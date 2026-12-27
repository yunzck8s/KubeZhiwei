package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// alertPDFHTTPClient Sidecar PDF 渲染专用 HTTP 客户端（30s 超时）
var alertPDFHTTPClient = &http.Client{Timeout: 30 * time.Second}

func loadReportShanghaiLocation() *time.Location {
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return loc
	}
	return time.FixedZone("CST", 8*3600)
}

func parseReportTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func formatReportTimeCST(raw string) string {
	t, ok := parseReportTime(raw)
	if !ok {
		return strings.TrimSpace(raw)
	}
	return t.In(loadReportShanghaiLocation()).Format("2006-01-02 15:04:05")
}

func clipRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	rs := []rune(strings.TrimSpace(s))
	if len(rs) <= maxRunes {
		return string(rs)
	}
	return string(rs[:maxRunes])
}

// BuildAlertReportPDFFilename 生成语义化且路径安全的告警分诊 PDF 文件名
func BuildAlertReportPDFFilename(r *AlertReport) string {
	if r == nil {
		return SanitizeReportFilenameWithExt("AI分诊_告警报告", ".pdf")
	}
	sevLabel := "告警"
	switch strings.ToLower(strings.TrimSpace(r.Severity)) {
	case "critical":
		sevLabel = "严重"
	case "warning":
		sevLabel = "告警"
	case "info":
		sevLabel = "提示"
	}

	alertName := strings.NewReplacer("/", "_", "\\", "_").Replace(firstNonEmptyTrimmed(r.AlertName, "unknown"))
	alertName = clipRunes(strings.Trim(alertName, "_"), 48)
	ns := strings.TrimSpace(r.Labels["namespace"])
	inst := firstNonEmptyTrimmed(r.Labels["pod"], r.Labels["service"], r.Labels["instance"], r.Labels["path"])
	inst = strings.Trim(strings.NewReplacer("/", "_", "\\", "_").Replace(inst), "_")
	ns = strings.Trim(strings.NewReplacer("/", "_", "\\", "_").Replace(ns), "_")
	cluster := strings.Trim(strings.NewReplacer("/", "_", "\\", "_").Replace(r.Labels["cluster"]), "_")
	shortTarget := firstNonEmptyTrimmed(ns, inst, cluster)
	if ns != "" && inst != "" {
		shortTarget = ns + "-" + inst
	}
	shortTarget = clipRunes(shortTarget, 36)

	ts, ok := parseReportTime(r.StartsAt)
	if !ok {
		ts, ok = parseReportTime(r.CreatedAt)
	}
	if !ok {
		ts = time.Now()
	}
	stamp := ts.In(loadReportShanghaiLocation()).Format("20060102_1504")

	parts := []string{"AI分诊", sevLabel, alertName}
	if shortTarget != "" {
		parts = append(parts, shortTarget)
	}
	parts = append(parts, stamp)
	return SanitizeReportFilenameWithExt(strings.Join(parts, "_"), ".pdf")
}

func escapeCSSString(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsControl(r) {
			b.WriteByte(' ')
			continue
		}
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '<':
			b.WriteString(`\3c `)
		case '>':
			b.WriteString(`\3e `)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func pdfSeverityBadge(sev string) (label, cls string) {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical":
		return "CRITICAL", "sev-critical"
	case "info":
		return "INFO", "sev-info"
	case "warning":
		return "WARNING", "sev-warning"
	case "":
		return "WARNING", "sev-warning"
	default:
		return strings.ToUpper(strings.TrimSpace(sev)), "sev-warning"
	}
}

func renderPDFRemediationCallout(r *AlertReport, consoleReportURL string) string {
	if r == nil || len(r.RemediationActions) == 0 {
		return ""
	}
	act := r.RemediationActions[len(r.RemediationActions)-1]
	cls := "rem-callout rem-info"
	badge := "自愈状态"
	var detailParts []string

	switch act.Status {
	case RemediationStatusExecuted:
		cls = "rem-callout rem-ok"
		badge = "已自动执行"
		if act.TriggerSource == RemediationTriggerHumanApproved {
			badge = "人工批准已执行"
		}
		detailParts = append(detailParts, html.EscapeString(act.Summary))
		if act.Verification != nil {
			verPrefix := "45s 复核待观察"
			if act.Verification.Passed {
				verPrefix = "45s 复核通过"
			}
			detailParts = append(detailParts, html.EscapeString(verPrefix+"（"+act.Verification.Detail+"）"))
		}
	case RemediationStatusPending:
		cls = "rem-callout rem-warn"
		badge = "待审批"
		detailParts = append(detailParts, html.EscapeString(act.Summary))
		if exp := formatReportTimeCST(act.ExpiresAt); exp != "" {
			detailParts = append(detailParts, "过期时间："+html.EscapeString(exp))
		}
		if act.DegradedReason != "" {
			detailParts = append(detailParts, html.EscapeString(act.DegradedReason))
		}
		if consoleReportURL != "" {
			detailParts = append(detailParts, `<a class="inline-link" href="`+html.EscapeString(consoleReportURL)+`">前往控制台审批</a>`)
		}
	case RemediationStatusFailed:
		cls = "rem-callout rem-err"
		badge = "自愈失败"
		detailParts = append(detailParts, html.EscapeString(act.Summary))
		if act.Error != "" {
			detailParts = append(detailParts, "失败原因："+html.EscapeString(act.Error))
		}
	case RemediationStatusRejected:
		cls = "rem-callout rem-neutral"
		badge = "已拒绝"
		detailParts = append(detailParts, html.EscapeString(act.Summary))
		if act.RejectReason != "" {
			detailParts = append(detailParts, "拒绝原因："+html.EscapeString(act.RejectReason))
		}
	case RemediationStatusExpired:
		cls = "rem-callout rem-neutral"
		badge = "已过期"
		detailParts = append(detailParts, html.EscapeString(act.Summary))
	default:
		detailParts = append(detailParts, html.EscapeString(firstNonEmptyTrimmed(act.Summary, act.Status)))
	}

	return fmt.Sprintf(`<section class="%s"><div class="rem-head"><span class="rem-badge">%s</span><span class="rem-target">%s</span></div><div class="rem-body">%s</div></section>`,
		cls, badge, html.EscapeString(firstNonEmptyTrimmed(act.OwnerWorkload, act.Namespace+"/"+act.TargetName)), strings.Join(detailParts, " ｜ "))
}

// RenderAlertReportPrintHTML 编译面向 WeasyPrint + 文泉驿字体的 A4 浅色离线打印 HTML
func RenderAlertReportPrintHTML(r *AlertReport, consoleURL string, includeFollowUps bool) string {
	if r == nil {
		r = &AlertReport{}
	}
	safeConsoleURL := validateReportConsoleURL(consoleURL)
	reportLink := buildConsoleReportURL(safeConsoleURL, r.ID)
	alertTitle := firstNonEmptyTrimmed(r.AlertName, "未命名告警")
	sevLabel, sevClass := pdfSeverityBadge(r.Severity)
	loc := loadReportShanghaiLocation()
	generatedAt := time.Now().In(loc).Format("2006-01-02 15:04")

	cluster := resolveRemediationTargetCluster(r.Labels)
	if cluster == "" {
		cluster = "默认 / 未指定"
	}
	modelText := firstNonEmptyTrimmed(strings.Trim(strings.Join([]string{r.ProviderName, r.Model}, " / "), " /"), "—")
	if strings.TrimSpace(r.Effort) != "" && modelText != "—" {
		modelText += " (" + strings.TrimSpace(r.Effort) + ")"
	}
	occCount := r.Occurrences
	if occCount <= 0 {
		occCount = 1
	}
	statusText := "进行中"
	switch r.Status {
	case AlertReportDone:
		statusText = "已完成"
	case AlertReportFailed:
		statusText = "分析失败"
	}
	if strings.TrimSpace(r.ResolvedAt) != "" {
		statusText = "已恢复（" + formatReportTimeCST(r.ResolvedAt) + "）"
	} else if r.Status == AlertReportDone {
		statusText = "已完成 · 尚未恢复"
	}

	consoleLinkHTML := ""
	if reportLink != "" {
		consoleLinkHTML = `<a class="console-btn" href="` + html.EscapeString(reportLink) + `">在 KubeZhiwei 控制台查看与追问</a>`
	}

	metaItems := [][2]string{
		{"集群", cluster},
		{"对象 / 路径", reportTarget(r.Labels)},
		{"严重度", firstNonEmptyTrimmed(r.Severity, sevLabel)},
		{"开始时间", firstNonEmptyTrimmed(formatReportTimeCST(r.StartsAt), "—")},
		{"完成时间", firstNonEmptyTrimmed(formatReportTimeCST(r.FinishedAt), "—")},
		{"分析模型", modelText},
		{"发生次数", fmt.Sprintf("%d 次", occCount)},
		{"状态 / 恢复时间", statusText},
	}
	var metaGrid strings.Builder
	for _, item := range metaItems {
		metaGrid.WriteString(`<div class="meta-cell"><span class="meta-k">` + html.EscapeString(item[0]) +
			`</span><span class="meta-v">` + html.EscapeString(item[1]) + `</span></div>`)
	}

	remCalloutHTML := renderPDFRemediationCallout(r, reportLink)

	bodyHTML := `<p class="empty-note">暂无分诊正文内容。</p>`
	if strings.TrimSpace(r.ReportMD) != "" {
		compiled, _ := HTMLReportGenerator.compileMarkdown(r.ReportMD, false)
		if strings.TrimSpace(compiled) != "" {
			bodyHTML = compiled
		}
	}

	followUpHTML := ""
	if includeFollowUps && len(r.FollowUps) > 0 {
		var fb strings.Builder
		fb.WriteString(`<section class="followup-section"><h2>附录：深入追问与补充核查记录</h2>`)
		for i, fu := range r.FollowUps {
			ts := firstNonEmptyTrimmed(formatReportTimeCST(fu.Ts), "—")
			fuBody, _ := HTMLReportGenerator.compileMarkdown(fu.Text, false)
			fmt.Fprintf(&fb, `<div class="followup-item"><div class="followup-meta">追问记录 #%d · %s</div><div class="followup-body md">%s</div></div>`,
				i+1, html.EscapeString(ts), fuBody)
		}
		fb.WriteString(`</section>`)
		followUpHTML = fb.String()
	}

	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="zh-CN">
<head>
  <meta charset="UTF-8">
  <title>%s</title>
  <style>
    @page {
      size: A4; margin: 16mm 14mm 18mm 14mm;
      @top-left { content: "KubeZhiwei 告警根因分析报告"; font-family: "WenQuanYi Micro Hei", "WenQuanYi Zen Hei", "DejaVu Sans", sans-serif; font-size: 8pt; color: #64748b; }
      @top-right { content: "%s"; font-family: "WenQuanYi Micro Hei", "WenQuanYi Zen Hei", "DejaVu Sans", sans-serif; font-size: 8pt; color: #64748b; }
      @bottom-left { content: "生成时间 %s"; font-family: "WenQuanYi Micro Hei", "WenQuanYi Zen Hei", "DejaVu Sans", sans-serif; font-size: 8pt; color: #64748b; }
      @bottom-right { content: "第 " counter(page) " 页 / 共 " counter(pages) " 页"; font-family: "WenQuanYi Micro Hei", "WenQuanYi Zen Hei", "DejaVu Sans", sans-serif; font-size: 8pt; color: #64748b; }
    }
    :root {
      --cds-surface-0: #f4f5f7; --cds-surface-1: #ffffff; --cds-surface-2: #ffffff; --cds-surface-3: #f3f5f8; --cds-surface-4: #e5e7eb;
      --cds-text-primary: #111827; --cds-text-secondary: #374151; --cds-text-tertiary: #4b5563; --cds-text-muted: #6b7280;
      --cds-border: #d8dee6; --cds-border-subtle: #e5e7eb; --cds-interact: #2563eb; --cds-interact-text: #1d4ed8;
      --cds-cta-bg: #2563eb; --cds-cta-text: #ffffff; --cds-clay: #c6613f;
      --cds-success: #15803d; --cds-warning: #b45309; --cds-error: #dc2626; --cds-info: #2563eb;
      --cds-tint-success: #ecfdf3; --cds-tint-warning: #fffbeb; --cds-tint-error: #fef2f2; --cds-tint-info: #eff6ff;
    }
    * { box-sizing: border-box; }
    body { margin: 0; background: #ffffff; color: var(--cds-text-primary); font-family: "WenQuanYi Micro Hei", "WenQuanYi Zen Hei", "DejaVu Sans", sans-serif; font-size: 9.5pt; line-height: 1.55; }
    code, pre, .mono, .dash-mono-cell { font-family: "DejaVu Sans Mono", "WenQuanYi Micro Hei", monospace; }
    .header-band { border: 1px solid var(--cds-border); border-radius: 6px; background: #f8fafc; padding: 12px 14px; margin-bottom: 12px; break-inside: avoid; }
    .header-top { display: flex; align-items: center; justify-content: space-between; gap: 10px; margin-bottom: 8px; }
    .header-title-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; min-width: 0; }
    .sev-pill { display: inline-block; padding: 2px 8px; border-radius: 4px; font-size: 8pt; font-weight: 600; letter-spacing: 0.03em; }
    .sev-critical { background: var(--cds-tint-error); color: var(--cds-error); border: 1px solid #fecaca; }
    .sev-warning { background: var(--cds-tint-warning); color: var(--cds-warning); border: 1px solid #fde68a; }
    .sev-info { background: var(--cds-tint-info); color: var(--cds-info); border: 1px solid #bfdbfe; }
    .alert-title { margin: 0; font-size: 14pt; line-height: 1.3; font-weight: 600; color: var(--cds-text-primary); overflow-wrap: anywhere; }
    .console-btn { font-size: 8.5pt; color: var(--cds-interact-text); text-decoration: underline; white-space: nowrap; }
    .meta-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 6px 14px; border-top: 1px solid var(--cds-border-subtle); padding-top: 8px; }
    .meta-cell { display: flex; gap: 6px; font-size: 8.5pt; line-height: 1.4; min-width: 0; }
    .meta-k { color: var(--cds-text-muted); white-space: nowrap; flex-shrink: 0; }
    .meta-v { color: var(--cds-text-primary); overflow-wrap: anywhere; word-break: break-word; }
    .rem-callout { border-left: 3px solid var(--cds-info); border-radius: 4px; padding: 8px 11px; margin-bottom: 12px; background: var(--cds-tint-info); break-inside: avoid; }
    .rem-ok { background: var(--cds-tint-success); border-left-color: var(--cds-success); }
    .rem-warn { background: var(--cds-tint-warning); border-left-color: var(--cds-warning); }
    .rem-err { background: var(--cds-tint-error); border-left-color: var(--cds-error); }
    .rem-neutral { background: var(--cds-surface-3); border-left-color: var(--cds-text-muted); }
    .rem-head { display: flex; align-items: center; gap: 8px; margin-bottom: 3px; font-size: 8.5pt; }
    .rem-badge { font-weight: 600; color: var(--cds-text-primary); }
    .rem-target { color: var(--cds-text-tertiary); font-family: "DejaVu Sans Mono", "WenQuanYi Micro Hei", monospace; }
    .rem-body { font-size: 8.8pt; color: var(--cds-text-secondary); overflow-wrap: anywhere; }
    .inline-link, .md-link { color: var(--cds-interact-text); text-decoration: underline; }
    .md h1, .md h2, .md h3, .md h4 { color: var(--cds-text-primary); font-weight: 600; line-height: 1.35; margin: 13px 0 6px; break-after: avoid; page-break-after: avoid; }
    .md h1 { font-size: 13pt; border-bottom: 1px solid var(--cds-border-subtle); padding-bottom: 4px; }
    .md h2 { font-size: 11.5pt; border-bottom: 1px solid var(--cds-border-subtle); padding-bottom: 3px; }
    .md h3 { font-size: 10.2pt; }
    .md p { margin: 0 0 7px; color: var(--cds-text-secondary); overflow-wrap: anywhere; }
    .md strong { color: var(--cds-text-primary); font-weight: 600; }
    .md code { font-size: 8.5pt; background: var(--cds-surface-3); color: var(--cds-text-primary); padding: 1px 4px; border-radius: 3px; }
    .md-pre, pre { background: #f8fafc; border: 1px solid var(--cds-border-subtle); border-radius: 4px; padding: 8px 10px; margin: 7px 0 10px; white-space: pre-wrap; word-break: break-all; break-inside: avoid; page-break-inside: avoid; }
    .md-pre code { background: transparent; padding: 0; font-size: 8.2pt; line-height: 1.45; }
    .md-quote { margin: 7px 0 9px; padding: 6px 10px; border-left: 3px solid var(--cds-interact); background: #f8fafc; color: var(--cds-text-secondary); }
    .md-list { margin: 4px 0 9px; padding-left: 18px; color: var(--cds-text-secondary); }
    .md-list li { margin: 2px 0; overflow-wrap: anywhere; }
    .md-hr { border: none; border-top: 1px solid var(--cds-border-subtle); margin: 10px 0; }
    .md-table-wrap, .dash-table-region { width: 100%%; margin: 8px 0 10px; }
    .md-table, .dash-table { table-layout: fixed; width: 100%%; border-collapse: collapse; font-size: 8.4pt; overflow-wrap: anywhere; word-break: break-word; }
    thead { display: table-header-group; }
    tr { break-inside: avoid; page-break-inside: avoid; }
    .md-table th, .md-table td, .dash-table th, .dash-table td { padding: 5px 7px; text-align: left; border: 1px solid var(--cds-border-subtle); color: var(--cds-text-secondary); vertical-align: top; overflow-wrap: anywhere; word-break: break-word; }
    .md-table th, .dash-table thead th { background: var(--cds-surface-3); color: var(--cds-text-primary); font-weight: 600; }
    .status-ok, .tone-ok { color: var(--cds-success); } .status-warning, .tone-warning { color: var(--cds-warning); }
    .status-error, .tone-error { color: var(--cds-error); } .status-info { color: var(--cds-info); }
    details > *:not(summary) { display: block !important; }
    .followup-section { margin-top: 16px; border-top: 2px solid var(--cds-border); padding-top: 10px; }
    .followup-item { border: 1px solid var(--cds-border-subtle); border-radius: 5px; padding: 8px 10px; margin-bottom: 8px; break-inside: avoid; }
    .followup-meta { font-size: 8.2pt; font-weight: 600; color: var(--cds-text-muted); margin-bottom: 4px; }
    .empty-note { color: var(--cds-text-muted); font-style: italic; }
  </style>
</head>
<body>
  <header class="header-band">
    <div class="header-top">
      <div class="header-title-row">
        <span class="sev-pill %s">%s</span>
        <h1 class="alert-title">%s</h1>
      </div>
      %s
    </div>
    <div class="meta-grid">%s</div>
  </header>
  %s
  <main class="report-body md">%s</main>
  %s
</body>
</html>`,
		html.EscapeString(alertTitle+" - 告警根因分析报告"),
		escapeCSSString(alertTitle),
		escapeCSSString(generatedAt),
		sevClass, html.EscapeString(sevLabel), html.EscapeString(alertTitle), consoleLinkHTML, metaGrid.String(),
		remCalloutHTML, bodyHTML, followUpHTML,
	)
}

// RenderHTMLToPDFViaSidecar 调用 agent-sidecar /internal/render/pdf 将自包含 HTML 渲染为 PDF 字节
func RenderHTMLToPDFViaSidecar(ctx context.Context, sidecarURL, sidecarToken, htmlContent string) ([]byte, error) {
	trimmedURL := strings.TrimSpace(sidecarURL)
	if trimmedURL == "" {
		return nil, errString("sidecar_url 未配置，无法渲染 PDF")
	}
	if strings.TrimSpace(htmlContent) == "" {
		return nil, errString("HTML 内容为空，无法渲染 PDF")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	endpoint := strings.TrimRight(trimmedURL, "/") + "/internal/render/pdf"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(htmlContent))
	if err != nil {
		return nil, fmt.Errorf("创建 PDF 渲染请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "text/html; charset=utf-8")
	if tok := strings.TrimSpace(sidecarToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := alertPDFHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("调用 Sidecar PDF 渲染服务失败: %w", err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxWeChatFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取 PDF 渲染响应失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		detail := strings.TrimSpace(string(data))
		var errPayload struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &errPayload) == nil && strings.TrimSpace(errPayload.Error) != "" {
			detail = strings.TrimSpace(errPayload.Error)
		}
		if len([]rune(detail)) > 200 {
			detail = truncateRunes(detail, 200)
		}
		if detail == "" {
			detail = http.StatusText(resp.StatusCode)
		}
		return nil, fmt.Errorf("Sidecar PDF 渲染失败 (HTTP %d): %s", resp.StatusCode, detail)
	}
	if len(data) == 0 {
		return nil, errString("Sidecar 返回空 PDF 内容")
	}
	if len(data) > MaxWeChatFileBytes {
		return nil, fmt.Errorf("生成的 PDF 体积超出 %d 字节上限", MaxWeChatFileBytes)
	}
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return nil, errString("Sidecar 响应内容无效：缺少 %PDF- 文件头")
	}
	return data, nil
}

// ExportReportPDF 将告警分诊报告渲染为 A4 PDF 字节与安全文件名
func (inv *AgentInvestigator) ExportReportPDF(ctx context.Context, r *AlertReport, includeFollowUps bool) ([]byte, string, error) {
	if inv == nil || inv.pdfRenderFn == nil {
		return nil, "", errString("PDF 渲染服务未初始化")
	}
	if r == nil {
		return nil, "", errString("分诊报告不能为空")
	}
	consoleURL := ""
	if inv.agent != nil && inv.agent.Providers != nil {
		consoleURL = inv.agent.Providers.Settings().Remediation.ExternalConsoleURL
	}
	htmlContent := RenderAlertReportPrintHTML(r, consoleURL, includeFollowUps)
	pdfBytes, err := inv.pdfRenderFn(ctx, htmlContent)
	if err != nil {
		return nil, "", err
	}
	return pdfBytes, BuildAlertReportPDFFilename(r), nil
}

// formatPendingRemediationWeComNotice 仅在存在未过期的待批自愈动作时生成紧凑 3 行企微 Markdown 提醒卡
func formatPendingRemediationWeComNotice(r *AlertReport, consoleURL string) string {
	if r == nil || len(r.RemediationActions) == 0 {
		return ""
	}
	act := r.RemediationActions[len(r.RemediationActions)-1]
	if act.Status != RemediationStatusPending {
		return ""
	}
	if exp := strings.TrimSpace(act.ExpiresAt); exp != "" {
		if t, ok := parseReportTime(exp); ok && !t.After(time.Now()) {
			return ""
		}
	}
	expLabel := "2h 内有效"
	if t, ok := parseReportTime(act.ExpiresAt); ok {
		expLabel = t.In(loadReportShanghaiLocation()).Format("2006-01-02 15:04")
	}
	extra := ""
	if strings.TrimSpace(act.DegradedReason) != "" {
		extra = "（" + strings.TrimSpace(act.DegradedReason) + "）"
	}
	safeConsoleURL := validateReportConsoleURL(consoleURL)
	actionLine := "请前往控制台「告警中心 → AI 分诊」审批"
	if link := buildConsoleReportURL(safeConsoleURL, r.ID); link != "" {
		actionLine = fmt.Sprintf("[前往控制台审批自愈](%s)", link)
	}
	return fmt.Sprintf("⏳ **自愈预案待审批**：%s%s\n> 风险等级：%s ｜ 有效期至：%s（告警恢复自动失效）\n%s",
		act.Summary, extra, firstNonEmptyTrimmed(act.RiskTier, "L2"), expLabel, actionLine)
}

func isSubstantiveReportSegment(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	if strings.Contains(trimmed, "【结论】") || strings.Contains(trimmed, "【证据】") {
		return true
	}
	if utf8.RuneCountInString(trimmed) >= 180 {
		return true
	}
	for _, ln := range strings.Split(trimmed, "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "# ") || strings.HasPrefix(t, "## ") || strings.HasPrefix(t, "### ") {
			return true
		}
	}
	return false
}

// extractFinalUnattendedReport 从多轮工具调用片段中收敛最终分诊报告正文，剥离中间旁白
func extractFinalUnattendedReport(segments []string, endedByMaxTurns bool) string {
	nonEmpty := make([]string, 0, len(segments))
	for _, seg := range segments {
		if trimmed := strings.TrimSpace(seg); trimmed != "" {
			nonEmpty = append(nonEmpty, trimmed)
		}
	}
	if len(nonEmpty) == 0 {
		return ""
	}
	if len(nonEmpty) == 1 {
		return nonEmpty[0]
	}

	last := nonEmpty[len(nonEmpty)-1]
	if !endedByMaxTurns && isSubstantiveReportSegment(last) {
		return last
	}

	substantive := make([]string, 0, len(nonEmpty))
	for _, seg := range nonEmpty {
		if isSubstantiveReportSegment(seg) {
			substantive = append(substantive, seg)
		}
	}
	if len(substantive) > 0 {
		return strings.Join(substantive, "\n\n")
	}
	return strings.Join(nonEmpty, "\n\n")
}
