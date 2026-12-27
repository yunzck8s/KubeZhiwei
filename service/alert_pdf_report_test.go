package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSanitizeReportFilenameWithExt(t *testing.T) {
	cases := []struct {
		raw, ext, want string
	}{
		{"", ".pdf", "kubea-report.pdf"},
		{"   ", "pdf", "kubea-report.pdf"},
		{".pdf", ".PDF", "kubea-report.pdf"},
		{"report.html", ".pdf", "report.pdf"},
		{"report.HTM", "pdf", "report.pdf"},
		{"report.pdf", ".html", "report.html"},
		{"../../etc/passwd.pdf", ".pdf", "passwd.pdf"},
		{`C:\dir\sub\report<1>?.HTML`, ".pdf", "report_1.pdf"},
		{"bad\r\nheader;file.pdf", ".pdf", "bad_header_file.pdf"},
		{"custom.txt", "txt", "custom.txt"},
	}
	for _, tc := range cases {
		if got := SanitizeReportFilenameWithExt(tc.raw, tc.ext); got != tc.want {
			t.Fatalf("SanitizeReportFilenameWithExt(%q, %q) = %q, want %q", tc.raw, tc.ext, got, tc.want)
		}
	}

	// 超过 120 runes 截断 + 保留扩展名
	long := strings.Repeat("警", 140) + ".pdf"
	got := SanitizeReportFilenameWithExt(long, ".pdf")
	if !strings.HasSuffix(got, ".pdf") {
		t.Fatalf("应保留 .pdf 后缀: %q", got)
	}
	stem := strings.TrimSuffix(got, ".pdf")
	if len([]rune(stem)) != 120 {
		t.Fatalf("主文件名应截断至 120 runes，实际 %d: %q", len([]rune(stem)), got)
	}
	if SanitizeReportFilename("foo.pdf") != "foo.html" {
		t.Fatalf("SanitizeReportFilename 应委托给 .html: %q", SanitizeReportFilename("foo.pdf"))
	}
}

func TestBuildAlertReportPDFFilename(t *testing.T) {
	cases := []struct {
		name   string
		report *AlertReport
		want   string
	}{
		{
			name:   "critical with namespace and pod",
			report: &AlertReport{AlertName: "PodOOMKilled", Severity: "critical", StartsAt: "2026-08-19T01:30:00Z", Labels: map[string]string{"namespace": "prod", "pod": "order-svc-1"}},
			want:   "AI分诊_严重_PodOOMKilled_prod-order-svc-1_20260819_0930.pdf",
		},
		{
			name:   "warning with unsafe chars",
			report: &AlertReport{AlertName: "High/CPU:Spike", Severity: "warning", StartsAt: "2026-08-19T00:05:00Z", Labels: map[string]string{"instance": "10.0.0.1:9100"}},
			want:   "AI分诊_告警_High_CPU_Spike_10.0.0.1_9100_20260819_0805.pdf",
		},
		{
			name:   "info severity",
			report: &AlertReport{AlertName: "CertExpiring", Severity: "info", StartsAt: "2026-08-19T12:00:00Z"},
			want:   "AI分诊_提示_CertExpiring_20260819_2000.pdf",
		},
		{
			name:   "default severity",
			report: &AlertReport{AlertName: "UnknownSev", Severity: "p2", StartsAt: "2026-08-19T12:00:00Z"},
			want:   "AI分诊_告警_UnknownSev_20260819_2000.pdf",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := BuildAlertReportPDFFilename(tc.report); got != tc.want {
				t.Fatalf("BuildAlertReportPDFFilename = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRenderAlertReportPrintHTML(t *testing.T) {
	r := &AlertReport{
		ID:           "rep-pdf-1",
		AlertName:    `PodOOM"</style><script>alert(1)</script>`,
		Severity:     "critical",
		Labels:       map[string]string{"cluster": "PROD-1", "namespace": "pay", "instance": "pay-api"},
		Status:       AlertReportDone,
		StartsAt:     "2026-08-19T01:00:00Z",
		FinishedAt:   "2026-08-19T01:02:00Z",
		ProviderName: "deepseek",
		Model:        "deepseek-v4-flash",
		Effort:       "high",
		Occurrences:  3,
		ResolvedAt:   "2026-08-19T01:10:00Z",
		ReportMD: strings.Join([]string{
			"## 结论",
			"内存溢出 `<script>xss()</script>`，详见 [文档](javascript:alert(1))。",
			"",
			"| Pod | 状态 |",
			"|---|---|",
			"| pay-api-0 | OOMKilled |",
			"",
			"```a2ui",
			`{"version":"1.0","createSurface":{"surfaceId":"s1","components":[{"id":"root","component":"Tabs","tabs":[{"id":"t1","label":"指标","child":"m1"},{"id":"t2","label":"日志","child":"l1"}]},{"id":"m1","component":"OpsMetricGrid","metrics":[{"label":"RSS","value":"1.9Gi","tone":"error"}]},{"id":"l1","component":"OpsCallout","kind":"warning","title":"提示","text":"发生多次重启"}]}}`,
			"```",
		}, "\n"),
		RemediationActions: []RemediationAction{
			{
				ID:            "act-1",
				Status:        RemediationStatusExecuted,
				TriggerSource: RemediationTriggerAuto,
				OwnerWorkload: "Deployment/pay-api",
				Summary:       "重建 Pod pay-api-0",
				Verification:  &RemediationVerification{Passed: true, Detail: "2/2 Ready"},
			},
		},
		FollowUps: []FollowUp{
			{Ts: "2026-08-19T01:05:00Z", Text: "### 补充核查\n确认 JVM -Xmx 设置为 1536m。"},
		},
	}

	// 1. 无外链 + XSS 转义 + 历史 A2UI 代码块转义回退 + 追问附录
	htmlWithFU := RenderAlertReportPrintHTML(r, "javascript:alert(1)", true)
	for _, forbidden := range []string{"<script>alert(1)</script>", "<script>xss()</script>", `href="javascript:`, "http://", "https://"} {
		if strings.Contains(htmlWithFU, forbidden) {
			t.Fatalf("输出不应包含不安全或外链片段 %q", forbidden)
		}
	}
	for _, want := range []string{
		"@page",
		"WenQuanYi Micro Hei",
		"DejaVu Sans Mono",
		"table-layout: fixed",
		"display: table-header-group",
		`\3c /style\3e `,
		"重建 Pod pay-api-0",
		"45s 复核通过（2/2 Ready）",
		"附录：深入追问与补充核查记录",
		"确认 JVM -Xmx 设置为 1536m。",
		`<pre class="md-pre"><code class="language-json">`,
		"OpsMetricGrid",
	} {
		if !strings.Contains(htmlWithFU, want) {
			t.Fatalf("打印 HTML 缺少预期内容 %q", want)
		}
	}

	// 2. includeFollowUps=false 不渲染追问附录；合法 consoleURL 生成控制台链接
	htmlNoFU := RenderAlertReportPrintHTML(r, "https://kubea.example.com/", false)
	if strings.Contains(htmlNoFU, "附录：深入追问与补充核查记录") {
		t.Fatal("includeFollowUps=false 时不应包含追问附录")
	}
	if !strings.Contains(htmlNoFU, `href="https://kubea.example.com/alerts?tab=reports&amp;report=rep-pdf-1"`) {
		t.Fatalf("应包含校验后的控制台报告链接: %s", htmlNoFU)
	}
}

func TestRenderHTMLToPDFViaSidecar(t *testing.T) {
	if _, err := RenderHTMLToPDFViaSidecar(context.Background(), "", "tok", "<html></html>"); err == nil {
		t.Fatal("未配置 sidecarURL 应报错")
	}
	if _, err := RenderHTMLToPDFViaSidecar(context.Background(), "http://127.0.0.1:19192", "tok", "   "); err == nil {
		t.Fatal("空 HTML 应报错")
	}

	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/render/pdf" || r.Method != http.MethodPost {
			t.Fatalf("请求路径或方法不符: %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sidecar-tok" {
			t.Fatalf("Authorization 头不符: %q", got)
		}
		if got := r.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
			t.Fatalf("Content-Type 头不符: %q", got)
		}
		switch mode {
		case "401":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"weasyprint crash"}`))
		case "badmagic":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>not a pdf</html>"))
		default:
			w.Header().Set("Content-Type", "application/pdf")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n%%EOF"))
		}
	}))
	defer srv.Close()

	mode = "ok"
	pdf, err := RenderHTMLToPDFViaSidecar(context.Background(), srv.URL+"/", "sidecar-tok", "<html><body>ok</body></html>")
	if err != nil || !strings.HasPrefix(string(pdf), "%PDF-") {
		t.Fatalf("200 有效 PDF 应成功: err=%v len=%d", err, len(pdf))
	}

	mode = "401"
	if _, err := RenderHTMLToPDFViaSidecar(context.Background(), srv.URL, "sidecar-tok", "<html></html>"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("401 应报错: %v", err)
	}

	mode = "500"
	if _, err := RenderHTMLToPDFViaSidecar(context.Background(), srv.URL, "sidecar-tok", "<html></html>"); err == nil || !strings.Contains(err.Error(), "weasyprint crash") {
		t.Fatalf("500 应透传错误详情: %v", err)
	}

	mode = "badmagic"
	if _, err := RenderHTMLToPDFViaSidecar(context.Background(), srv.URL, "sidecar-tok", "<html></html>"); err == nil || !strings.Contains(err.Error(), "%PDF-") {
		t.Fatalf("非法 PDF 文件头应报错: %v", err)
	}
}

func TestWeComFileSender_SendPDFReportWithContext(t *testing.T) {
	validPDF := []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n%%EOF")

	if err := WeChatFileSender.SendPDFReportWithContext(context.Background(), "https://wecom.example/send", "a.pdf", validPDF, ""); err == nil {
		t.Fatal("缺少 webhook key 应报错")
	}
	if err := WeChatFileSender.SendPDFReportWithContext(context.Background(), "https://wecom.example/send?key=k1", "a.pdf", []byte("%PDF"), ""); err == nil {
		t.Fatal("小于 MinWeChatFileBytes 应报错")
	}
	if err := WeChatFileSender.SendPDFReportWithContext(context.Background(), "https://wecom.example/send?key=k1", "a.pdf", []byte("<html>not pdf</html>"), ""); err == nil {
		t.Fatal("非 %%PDF- 文件头应报错")
	}

	var mu sync.Mutex
	var events []string
	var sentCard string
	var uploadedFilename string

	withMockWebhookServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(b, &payload)
		msgType, _ := payload["msgtype"].(string)
		mu.Lock()
		events = append(events, "send:"+msgType)
		if msgType == "markdown" {
			if mdMap, ok := payload["markdown"].(map[string]any); ok {
				sentCard, _ = mdMap["content"].(string)
			}
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	})

	withMockWeChatUploadClient(t, func(r *http.Request) (*http.Response, error) {
		mr, err := r.MultipartReader()
		if err != nil {
			t.Fatalf("解析 multipart 失败: %v", err)
		}
		part, err := mr.NextPart()
		if err != nil {
			t.Fatalf("读取 multipart part 失败: %v", err)
		}
		mu.Lock()
		events = append(events, "upload:"+part.FormName())
		uploadedFilename = part.FileName()
		mu.Unlock()
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.WriteString(`{"errcode":0,"errmsg":"ok","type":"file","media_id":"media-pdf-1"}`)
		return rec.Result(), nil
	})

	// 1. 无可选卡片时，仅发送 PDF 文件消息
	err := WeChatFileSender.SendPDFReportWithContext(
		context.Background(),
		"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=k1",
		"../bad/AI分诊_严重_OOM.html",
		validPDF,
		"   ",
	)
	if err != nil {
		t.Fatalf("SendPDFReportWithContext 无卡片失败: %v", err)
	}
	if len(events) != 2 || events[0] != "upload:media" || events[1] != "send:file" {
		t.Fatalf("无卡片时应仅发送 upload + file，实际: %v", events)
	}
	if uploadedFilename != "AI分诊_严重_OOM.pdf" {
		t.Fatalf("文件名未清理或修正后缀: %q", uploadedFilename)
	}

	// 2. 有可选卡片时，先发 PDF 再发 1 条 markdown（受 MaxWeChatMessageBytes-64 截断）
	events = nil
	longCard := strings.Repeat("待批提醒行 ", 900)
	err = WeChatFileSender.SendPDFReportWithContext(
		context.Background(),
		"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=k1",
		"AI分诊_严重_OOM.pdf",
		validPDF,
		longCard,
	)
	if err != nil {
		t.Fatalf("SendPDFReportWithContext 带卡片失败: %v", err)
	}
	if len(events) != 3 || events[0] != "upload:media" || events[1] != "send:file" || events[2] != "send:markdown" {
		t.Fatalf("带卡片时顺序不符: %v", events)
	}
	if len(sentCard) > MaxWeChatMessageBytes-64 {
		t.Fatalf("卡片内容超过字节上限: %d", len(sentCard))
	}
}

func TestExportReportPDFAndPendingNotice(t *testing.T) {
	inv, _, providers := newTestInvestigator(t, true)
	s := providers.Settings()
	s.Remediation.ExternalConsoleURL = "https://console.kubea.local/"
	if err := providers.UpdateSettings(s); err != nil {
		t.Fatal(err)
	}

	var capturedHTML string
	inv.pdfRenderFn = func(ctx context.Context, htmlContent string) ([]byte, error) {
		capturedHTML = htmlContent
		return []byte("%PDF-1.4\n%%EOF"), nil
	}

	r := &AlertReport{
		ID:        "rep-exp-1",
		AlertName: "HighLatency",
		Severity:  "warning",
		StartsAt:  "2026-08-19T02:00:00Z",
		Labels:    map[string]string{"namespace": "gw", "path": "/api/v1/orders"},
		ReportMD:  "## 结论\n后端 RT 升高。",
		FollowUps: []FollowUp{{Ts: "2026-08-19T02:05:00Z", Text: "追问内容"}},
	}

	pdf, filename, err := inv.ExportReportPDF(context.Background(), r, true)
	if err != nil {
		t.Fatalf("ExportReportPDF 失败: %v", err)
	}
	if string(pdf) != "%PDF-1.4\n%%EOF" || filename != "AI分诊_告警_HighLatency_gw-api_v1_orders_20260819_1000.pdf" {
		t.Fatalf("返回结果不符: filename=%q pdf=%q", filename, string(pdf))
	}
	if !strings.Contains(capturedHTML, "追问内容") || !strings.Contains(capturedHTML, "https://console.kubea.local/alerts?tab=reports&amp;report=rep-exp-1") {
		t.Fatalf("渲染 HTML 应包含追问与控制台链接")
	}

	// 保护守卫
	if _, _, err := (*AgentInvestigator)(nil).ExportReportPDF(context.Background(), r, false); err == nil {
		t.Fatal("nil investigator 应报错")
	}
	if _, _, err := inv.ExportReportPDF(context.Background(), nil, false); err == nil {
		t.Fatal("nil report 应报错")
	}

	// formatPendingRemediationWeComNotice：仅未过期的 pending_approval 返回 3 行卡
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	r.RemediationActions = []RemediationAction{{Status: RemediationStatusPending, RiskTier: "L2", Summary: "扩容至 4 副本", ExpiresAt: future}}
	card := formatPendingRemediationWeComNotice(r, "https://console.kubea.local")
	if card == "" || strings.Count(card, "\n") != 2 || !strings.Contains(card, "扩容至 4 副本") || !strings.Contains(card, "https://console.kubea.local/alerts?tab=reports&report=rep-exp-1") {
		t.Fatalf("待批卡片格式不符: %q", card)
	}
	r.RemediationActions[0].ExpiresAt = past
	if got := formatPendingRemediationWeComNotice(r, "https://console.kubea.local"); got != "" {
		t.Fatalf("已过期动作不应生成待批卡片: %q", got)
	}
	r.RemediationActions[0].Status = RemediationStatusExecuted
	r.RemediationActions[0].ExpiresAt = future
	if got := formatPendingRemediationWeComNotice(r, "https://console.kubea.local"); got != "" {
		t.Fatalf("已执行动作不应生成待批卡片: %q", got)
	}
}
