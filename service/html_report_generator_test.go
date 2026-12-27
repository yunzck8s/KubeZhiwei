package service

import (
	"strings"
	"testing"
)

func TestHTMLReportGenerator_ZeroCDNAndCDS2Tokens(t *testing.T) {
	md := `## 集群概览

一切运行 **正常**，耗时 ` + "`12ms`" + `。

### 详情说明

请检查指标。`
	out := HTMLReportGenerator.GenerateReportWithMeta(HTMLReportMeta{
		Title:        "日常巡检报告",
		Subtitle:     "生产集群健康快照",
		Cluster:      "PROD-1",
		GeneratedAt:  "2026-11-23 12:00:00",
		HealthLevel:  "healthy",
		DurationText: "18.4s",
		ConsoleURL:   "https://kubea.example.com/",
	}, md)

	forbiddenSubstrings := []string{
		"fonts.googleapis.com",
		"fonts.gstatic.com",
		"@import",
		"<link ",
		"<script src=",
		"#0A0E27",
		"#1E1E2E",
		"#6366F1",
	}
	for _, bad := range forbiddenSubstrings {
		if strings.Contains(out, bad) {
			t.Fatalf("HTML 报告不应包含外网 CDN 或旧版赛博紫样式 %q", bad)
		}
	}

	requiredSubstrings := []string{
		"#0b0c0e",
		"#111317",
		"#181a20",
		"#20232b",
		"#f4f5f7",
		"#f8f9fb",
		"#ffffff",
		"#f1f3f6",
		"#2563eb",
		"#3b82f6",
		"#d97757",
		"tabular-nums",
		"@media print",
		`id="theme-toggle"`,
		`id="print-btn"`,
		`href="https://kubea.example.com"`,
		"在 KubeZhiwei 控制台查看与追问",
		"PROD-1",
		"18.4s",
		"●",
	}
	for _, want := range requiredSubstrings {
		if !strings.Contains(out, want) {
			t.Fatalf("HTML 报告缺少预期 CDS 2.0 元素 %q", want)
		}
	}
}

func TestHTMLReportGenerator_ConsoleURLValidationAndDelegates(t *testing.T) {
	badURLs := []string{
		"javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"ftp://example.com",
		"//evil.example.com",
	}
	for _, bad := range badURLs {
		out := HTMLReportGenerator.GenerateReportWithMeta(HTMLReportMeta{
			Title:      "Test",
			ConsoleURL: bad,
		}, "hello")
		if strings.Contains(out, "在 KubeZhiwei 控制台查看与追问") || strings.Contains(out, bad) {
			t.Fatalf("非法 ConsoleURL %q 应被忽略，却出现在输出中", bad)
		}
	}

	legacy := HTMLReportGenerator.GenerateReport("兼容标题", "正文内容")
	if !strings.Contains(legacy, "<title>兼容标题</title>") || !strings.Contains(legacy, "正文内容") {
		t.Fatalf("GenerateReport 委托生成结果异常")
	}
}

func TestHTMLReportGenerator_XSSDefenseAndSafeLinks(t *testing.T) {
	md := `# <script>alert("h1")</script>

## 故障 <img src=x onerror=alert(1)>

正文包含 <script>alert(2)</script> 与 **<svg onload=alert(3)>** 以及 ` + "`<b onmouseover=alert(4)>`" + `。

- 列表 <iframe src="javascript:alert(5)"></iframe>

> 引用 <script>alert(6)</script>

| 字段 | 值 |
| --- | --- |
| <script>col</script> | <img src=x onerror=alert(7)> |

` + "```bash\necho \"<script>alert(8)</script>\"\n```" + `

链接测试：
- [安全HTTPS](https://kubea.example.com/a?x=1&y=2)
- [安全HTTP](http://10.0.0.1:8080/health)
- [站内路径](/workloads/pod/prod/order-svc)
- [危险JS](javascript:alert(9))
- [危险DATA](data:text/html,<script>alert(10)</script>)
- [危险双斜杠](//evil.example.com/steal)

状态关键词测试：Error 和 Healthy 出现在 [Normal Link](https://example.com/error-guide) 中不应损坏 HTML 标签。`

	out := HTMLReportGenerator.GenerateReportWithMeta(HTMLReportMeta{
		Title:        `<script>alert("title")</script>`,
		Subtitle:     `<img src=x onerror=alert(0)>`,
		Cluster:      `<b>prod</b>`,
		HealthLevel:  "critical",
		DurationText: `<script>1s</script>`,
	}, md)

	// 检查未转义危险标签（仅允许模板自身的单个 <script> 末尾内联脚本）
	if count := strings.Count(out, "<script"); count != 1 {
		t.Fatalf("HTML 中仅应包含模板自身的 1 个 <script> 标签，实际发现 %d 个", count)
	}
	for _, rawDanger := range []string{
		`<img src=x`,
		`<svg onload=`,
		`<iframe src=`,
		`<b onmouseover=`,
		`href="javascript:`,
		`href="data:`,
		`href="//evil.example.com`,
	} {
		if strings.Contains(strings.ToLower(out), strings.ToLower(rawDanger)) {
			t.Fatalf("检测到未拦截的 XSS 片段 %q", rawDanger)
		}
	}
	if !strings.Contains(out, `<code>&lt;b onmouseover=alert(4)&gt;</code>`) {
		t.Fatalf("行内代码中的危险标签未正确转义")
	}

	if !strings.Contains(out, `&lt;script&gt;alert(&#34;title&#34;)&lt;/script&gt;`) {
		t.Fatalf("Title 未做严格 HTML 转义")
	}
	if !strings.Contains(out, `href="https://kubea.example.com/a?x=1&amp;y=2"`) {
		t.Fatalf("合法 https 链接应保留并正确转义属性")
	}
	if !strings.Contains(out, `href="http://10.0.0.1:8080/health"`) {
		t.Fatalf("合法 http 链接应保留")
	}
	if !strings.Contains(out, `href="/workloads/pod/prod/order-svc"`) {
		t.Fatalf("合法站内 / 链接应保留")
	}
	if !strings.Contains(out, `危险JS`) {
		t.Fatalf("被剥离协议的链接应保留纯文本标签")
	}
	if !strings.Contains(out, `href="https://example.com/error-guide"`) {
		t.Fatalf("链接 URL 中的 error 关键词不应被正则替换破坏")
	}
}

func TestHTMLReportGenerator_TOCAndPrintExpansion(t *testing.T) {
	md := `## 第一章 概览

` + "```markdown\n## 代码块内的假标题\n```" + `

### 1.1 子节明细

正文`
	out := HTMLReportGenerator.GenerateReportWithMeta(HTMLReportMeta{Title: "TOC测试"}, md)
	if !strings.Contains(out, `<aside class="toc-rail"`) {
		t.Fatalf("存在 h2/h3 时应生成 sticky 目录")
	}
	if !strings.Contains(out, `href="#sec-1"`) || !strings.Contains(out, `<h2 id="sec-1">第一章 概览</h2>`) {
		t.Fatalf("h2 目录锚点未正确生成")
	}
	if !strings.Contains(out, `href="#sec-2"`) || !strings.Contains(out, `<h3 id="sec-2">1.1 子节明细</h3>`) {
		t.Fatalf("h3 目录锚点未正确生成")
	}
	if strings.Contains(out, `href="#sec-3"`) || strings.Contains(out, `<h2 id="sec-3">`) {
		t.Fatalf("代码块内的标题不应进入目录")
	}

	noTOC := HTMLReportGenerator.GenerateReport("无目录", "纯正文段落")
	if strings.Contains(noTOC, `<aside class="toc-rail"`) {
		t.Fatalf("无 h2/h3 标题时不应渲染目录侧栏")
	}
}

func TestHTMLReportLegacyA2UIFenceEscapedFallback(t *testing.T) {
	md := "## 历史报告\n\n```a2ui\n{\"version\":\"1.0\",\"xss\":\"<script>alert(1)</script>\"}\n```\n\n```a2ui-json\n{\"legacy\":true}\n```\n"
	out := HTMLReportGenerator.GenerateReport("历史报告回退", md)
	if !strings.Contains(out, `<pre class="md-pre"><code class="language-json">`) {
		t.Fatalf("历史 a2ui 围栏块应回退为 JSON 代码块")
	}
	if strings.Contains(out, "<script>alert(1)</script>") {
		t.Fatalf("历史 a2ui 围栏块未转义脚本")
	}
	if !strings.Contains(out, `&lt;script&gt;alert(1)&lt;/script&gt;`) || !strings.Contains(out, `&#34;legacy&#34;:true`) {
		t.Fatalf("历史 a2ui / a2ui-json 围栏块内容应安全转义保留")
	}
}

func TestHTMLReportMeta_SessionURLVsConsoleURL(t *testing.T) {
	md := "# 节点巡检\n\n[查看节点](/nodes)\n"
	out := HTMLReportGenerator.GenerateReportWithMeta(HTMLReportMeta{
		Title:       "会话回跳分离测试",
		ConsoleURL:  "https://kubea.example.com",
		SessionURL:  "https://kubea.example.com/ai-assistant?session=s-1",
		HealthLevel: "healthy",
	}, md)

	if !strings.Contains(out, `href="https://kubea.example.com/ai-assistant?session=s-1"`) {
		t.Fatalf("顶部 CTA 按钮应链接至 SessionURL，实际输出缺少该链接")
	}
	if !strings.Contains(out, `href="/nodes"`) {
		t.Fatalf("站内相对 Markdown 链接应安全保留 /nodes")
	}
}
