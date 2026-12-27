package service

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// HTMLReportGenerator HTML 报告生成器
var HTMLReportGenerator htmlReportGenerator

type htmlReportGenerator struct{}

// HTMLReportMeta 自包含 HTML 诊断/巡检报告元信息
type HTMLReportMeta struct {
	Title              string                      `json:"title"`
	Subtitle           string                      `json:"subtitle,omitempty"`
	Cluster            string                      `json:"cluster,omitempty"`
	GeneratedAt        string                      `json:"generated_at,omitempty"`
	HealthLevel        string                      `json:"health_level,omitempty"` // healthy / warning / critical / unknown
	DurationText       string                      `json:"duration_text,omitempty"`
	ConsoleURL         string                      `json:"console_url,omitempty"`
	SessionURL         string                      `json:"session_url,omitempty"`
	InspectionSnapshot *inspectionSnapshotResponse `json:"-"`
}

type htmlTocItem struct {
	ID    string
	Level int
	Text  string
}

var markdownOrderedListRe = regexp.MustCompile(`^\d+\.\s+`)
var markdownTableSepCellRe = regexp.MustCompile(`^:?-{3,}:?$`)
var markdownBracketH2Re = regexp.MustCompile(`^【([^】]{2,20})】$`)
var markdownHealthPrefixRe = regexp.MustCompile(`^健康等级[：:]\s*(健康|需关注|异常|告警|严重|未知)\s*$`)

// GenerateReport 生成完整的自包含 CDS 2.0 HTML 报告
func (h *htmlReportGenerator) GenerateReport(title, markdownContent string) string {
	return h.GenerateReportWithMeta(HTMLReportMeta{Title: title}, markdownContent)
}

// GenerateReportWithMeta 携带结构化元信息与控制台回跳地址生成自包含 CDS 2.0 HTML 报告
func (h *htmlReportGenerator) GenerateReportWithMeta(meta HTMLReportMeta, markdownContent string) string {
	meta.Title = firstNonEmptyTrimmed(meta.Title, "KubeZhiwei 运维诊断报告")
	if strings.TrimSpace(meta.GeneratedAt) == "" {
		meta.GeneratedAt = time.Now().Format("2006-01-02 15:04:05")
	} else {
		meta.GeneratedAt = strings.TrimSpace(meta.GeneratedAt)
	}
	meta.ConsoleURL = validateReportConsoleURL(meta.ConsoleURL)
	meta.SessionURL = validateReportConsoleURL(meta.SessionURL)

	dashModel := buildInspectionDashboardModel(meta.InspectionSnapshot)
	if dashModel != nil && strings.TrimSpace(meta.HealthLevel) == "" {
		meta.HealthLevel = dashModel.DerivedHealth
	}
	bodyHTML, aiToc := h.compileMarkdown(markdownContent, meta.HealthLevel != "" && dashModel != nil)
	return h.wrapWithTemplate(meta, dashModel, bodyHTML, aiToc)
}

func (h *htmlReportGenerator) compileMarkdown(content string, stripLeadingHealthLine bool) (string, []htmlTocItem) {
	normalized := strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(normalized, "\n")

	var out strings.Builder
	var toc []htmlTocItem
	var para, quoteLines, listItems []string
	listType := ""

	flushPara := func() {
		if len(para) > 0 {
			out.WriteString("<p>" + renderMarkdownInline(strings.Join(para, " ")) + "</p>\n")
			para = nil
		}
	}
	flushQuote := func() {
		if len(quoteLines) == 0 {
			return
		}
		out.WriteString(`<blockquote class="md-quote">`)
		for i, q := range quoteLines {
			if i > 0 {
				out.WriteString("<br>")
			}
			out.WriteString(renderMarkdownInline(q))
		}
		out.WriteString("</blockquote>\n")
		quoteLines = nil
	}
	flushList := func() {
		if len(listItems) == 0 {
			return
		}
		tag := "ul"
		if listType == "ol" {
			tag = "ol"
		}
		out.WriteString("<" + tag + ` class="md-list">` + "\n")
		for _, item := range listItems {
			out.WriteString("<li>" + renderMarkdownInline(item) + "</li>\n")
		}
		out.WriteString("</" + tag + ">\n")
		listItems, listType = nil, ""
	}
	flushBlocks := func() { flushPara(); flushQuote(); flushList() }

	inFence := false
	var fenceChar byte
	fenceLen, fenceLang := 0, ""
	var fenceLines []string
	seenNonBlankLine := false

	flushFence := func() {
		rawBlock := strings.Join(fenceLines, "\n")
		safeLang := sanitizeCodeLanguage(fenceLang)
		if safeLang == "a2ui" || safeLang == "a2ui-json" {
			safeLang = "json"
		}
		out.WriteString(`<pre class="md-pre"><code`)
		if safeLang != "" {
			out.WriteString(` class="language-` + safeLang + `"`)
		}
		out.WriteString(`>` + html.EscapeString(strings.TrimRight(rawBlock, "\n")) + "</code></pre>\n")
		inFence, fenceChar, fenceLen, fenceLang, fenceLines = false, 0, 0, "", nil
	}

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if inFence {
			if isFenceCloseLine(line, fenceChar, fenceLen) {
				flushFence()
			} else {
				fenceLines = append(fenceLines, line)
			}
			continue
		}
		if ch, fLen, lang, ok := parseFenceOpenLine(line); ok {
			flushBlocks()
			seenNonBlankLine = true
			inFence, fenceChar, fenceLen, fenceLang = true, ch, fLen, lang
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			flushBlocks()
			continue
		}
		if stripLeadingHealthLine && !seenNonBlankLine && markdownHealthPrefixRe.MatchString(trimmed) {
			seenNonBlankLine = true
			continue
		}
		seenNonBlankLine = true
		if i+1 < len(lines) && strings.Contains(trimmed, "|") && isMarkdownTableSeparatorLine(lines[i+1]) {
			flushBlocks()
			tableLines := []string{line, lines[i+1]}
			j := i + 2
			for j < len(lines) && strings.Contains(strings.TrimSpace(lines[j]), "|") {
				tableLines = append(tableLines, lines[j])
				j++
			}
			out.WriteString(buildSafeHTMLTable(tableLines) + "\n")
			i = j - 1
			continue
		}
		if m := markdownBracketH2Re.FindStringSubmatch(trimmed); len(m) == 2 {
			flushBlocks()
			secID := fmt.Sprintf("sec-%d", len(toc)+1)
			toc = append(toc, htmlTocItem{ID: secID, Level: 2, Text: m[1]})
			out.WriteString(fmt.Sprintf(`<h2 id="%s" class="md-bracket-h2">%s</h2>`+"\n", secID, html.EscapeString(m[1])))
			continue
		}
		if level, headingText, ok := parseATXHeading(trimmed); ok {
			flushBlocks()
			if level == 2 || level == 3 {
				secID := fmt.Sprintf("sec-%d", len(toc)+1)
				toc = append(toc, htmlTocItem{ID: secID, Level: level, Text: headingText})
				out.WriteString(fmt.Sprintf(`<h%d id="%s">%s</h%d>`+"\n", level, secID, renderMarkdownInline(headingText), level))
			} else {
				out.WriteString(fmt.Sprintf(`<h%d>%s</h%d>`+"\n", level, renderMarkdownInline(headingText), level))
			}
			continue
		}
		if isMarkdownHorizontalRule(trimmed) {
			flushBlocks()
			out.WriteString("<hr class=\"md-hr\">\n")
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			flushPara()
			flushList()
			quoteLines = append(quoteLines, strings.TrimPrefix(strings.TrimPrefix(trimmed, ">"), " "))
			continue
		}
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "+ ") {
			flushPara()
			flushQuote()
			if listType != "" && listType != "ul" {
				flushList()
			}
			listType = "ul"
			listItems = append(listItems, strings.TrimSpace(trimmed[2:]))
			continue
		}
		if loc := markdownOrderedListRe.FindStringIndex(trimmed); loc != nil {
			flushPara()
			flushQuote()
			if listType != "" && listType != "ol" {
				flushList()
			}
			listType = "ol"
			listItems = append(listItems, strings.TrimSpace(trimmed[loc[1]:]))
			continue
		}
		flushQuote()
		flushList()
		para = append(para, trimmed)
	}

	if inFence {
		flushFence()
	}
	flushBlocks()
	return out.String(), toc
}

func parseFenceOpenLine(line string) (byte, int, string, bool) {
	trimmedLeft := strings.TrimLeft(line, " ")
	if len(line)-len(trimmedLeft) > 3 || len(trimmedLeft) < 3 {
		return 0, 0, "", false
	}
	ch := trimmedLeft[0]
	if ch != '`' && ch != '~' {
		return 0, 0, "", false
	}
	count := 0
	for count < len(trimmedLeft) && trimmedLeft[count] == ch {
		count++
	}
	if count < 3 {
		return 0, 0, "", false
	}
	rest := strings.TrimSpace(trimmedLeft[count:])
	if ch == '`' && strings.ContainsRune(rest, '`') {
		return 0, 0, "", false
	}
	lang := ""
	if fields := strings.Fields(rest); len(fields) > 0 {
		lang = fields[0]
	}
	return ch, count, lang, true
}

func isFenceCloseLine(line string, fenceChar byte, minLen int) bool {
	trimmedLeft := strings.TrimLeft(line, " ")
	if len(line)-len(trimmedLeft) > 3 {
		return false
	}
	count := 0
	for count < len(trimmedLeft) && trimmedLeft[count] == fenceChar {
		count++
	}
	return count >= minLen && strings.TrimSpace(trimmedLeft[count:]) == ""
}

func sanitizeCodeLanguage(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

func parseATXHeading(trimmed string) (int, string, bool) {
	level := 0
	for level < len(trimmed) && level < 6 && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level >= len(trimmed) || (trimmed[level] != ' ' && trimmed[level] != '\t') {
		return 0, "", false
	}
	text := strings.TrimRight(strings.TrimSpace(trimmed[level:]), " \t")
	if idx := strings.LastIndexAny(text, " \t"); idx >= 0 {
		if tail := strings.TrimSpace(text[idx:]); tail != "" && strings.Trim(tail, "#") == "" {
			text = strings.TrimSpace(text[:idx])
		}
	}
	return level, text, text != ""
}

func isMarkdownHorizontalRule(trimmed string) bool {
	s := strings.ReplaceAll(strings.ReplaceAll(trimmed, " ", ""), "\t", "")
	if len(s) < 3 || (s[0] != '-' && s[0] != '*' && s[0] != '_') {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] != s[0] {
			return false
		}
	}
	return true
}

func isMarkdownTableSeparatorLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.Contains(trimmed, "-") || !strings.Contains(trimmed, "|") {
		return false
	}
	cells := splitMarkdownTableCells(trimmed)
	for _, cell := range cells {
		if !markdownTableSepCellRe.MatchString(cell) {
			return false
		}
	}
	return len(cells) > 0
}

func splitMarkdownTableCells(line string) []string {
	s := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(line), "|"), "|")
	var cells []string
	var cur strings.Builder
	inCode, escaped := false, false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			if ch != '|' {
				cur.WriteByte('\\')
			}
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch == '`' {
			inCode = !inCode
		} else if ch == '|' && !inCode {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if escaped {
		cur.WriteByte('\\')
	}
	return append(cells, strings.TrimSpace(cur.String()))
}

func buildSafeHTMLTable(lines []string) string {
	if len(lines) < 2 {
		return ""
	}
	headers := splitMarkdownTableCells(lines[0])
	if len(headers) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString(`<div class="md-table-wrap"><table class="md-table"><thead><tr>`)
	for _, cell := range headers {
		out.WriteString("<th>" + renderMarkdownInline(cell) + "</th>")
	}
	out.WriteString("</tr></thead><tbody>\n")
	for i := 2; i < len(lines); i++ {
		cells := splitMarkdownTableCells(lines[i])
		out.WriteString("<tr>")
		for colIdx := range headers {
			val := ""
			if colIdx < len(cells) {
				val = cells[colIdx]
			}
			out.WriteString("<td>" + renderMarkdownInline(val) + "</td>")
		}
		out.WriteString("</tr>\n")
	}
	out.WriteString("</tbody></table></div>")
	return out.String()
}

// ----- 严格防 XSS 的行内 Markdown 解析器 -----

func renderMarkdownInline(raw string) string { return renderMarkdownInlineDepth(raw, true, 0) }

func renderMarkdownInlineDepth(raw string, allowLinks bool, depth int) string {
	if raw == "" {
		return ""
	}
	if depth > 8 {
		return html.EscapeString(raw)
	}
	var out, plain strings.Builder
	flushPlain := func() {
		if plain.Len() > 0 {
			out.WriteString(html.EscapeString(plain.String()))
			plain.Reset()
		}
	}

	for i := 0; i < len(raw); {
		if raw[i] == '\\' && i+1 < len(raw) && strings.IndexByte("\\`*_{}[]()#+-.!~|", raw[i+1]) >= 0 {
			plain.WriteByte(raw[i+1])
			i += 2
			continue
		}
		if raw[i] == '`' {
			tickLen := 0
			for i+tickLen < len(raw) && raw[i+tickLen] == '`' {
				tickLen++
			}
			if closeIdx := findClosingBackticks(raw, i+tickLen, tickLen); closeIdx >= 0 {
				flushPlain()
				code := raw[i+tickLen : closeIdx]
				if len(code) >= 2 && code[0] == ' ' && code[len(code)-1] == ' ' && strings.TrimSpace(code) != "" {
					code = code[1 : len(code)-1]
				}
				out.WriteString("<code>" + html.EscapeString(code) + "</code>")
				i = closeIdx + tickLen
				continue
			}
			plain.WriteString(raw[i : i+tickLen])
			i += tickLen
			continue
		}
		if allowLinks && raw[i] == '!' && i+1 < len(raw) && raw[i+1] == '[' {
			if label, href, endIdx, ok := parseMarkdownLinkAt(raw, i+1); ok {
				flushPlain()
				out.WriteString(renderSafeAnchor(href, "[图片: "+renderMarkdownInlineDepth(label, false, depth+1)+"]"))
				i = endIdx
				continue
			}
		}
		if allowLinks && raw[i] == '[' {
			if label, href, endIdx, ok := parseMarkdownLinkAt(raw, i); ok {
				flushPlain()
				out.WriteString(renderSafeAnchor(href, renderMarkdownInlineDepth(label, false, depth+1)))
				i = endIdx
				continue
			}
		}
		if i+1 < len(raw) && raw[i] == '*' && raw[i+1] == '*' {
			if closeIdx := strings.Index(raw[i+2:], "**"); closeIdx > 0 {
				flushPlain()
				out.WriteString("<strong>" + renderMarkdownInlineDepth(raw[i+2:i+2+closeIdx], allowLinks, depth+1) + "</strong>")
				i += closeIdx + 4
				continue
			}
		}
		if i+1 < len(raw) && raw[i] == '~' && raw[i+1] == '~' {
			if closeIdx := strings.Index(raw[i+2:], "~~"); closeIdx > 0 {
				flushPlain()
				out.WriteString("<del>" + renderMarkdownInlineDepth(raw[i+2:i+2+closeIdx], allowLinks, depth+1) + "</del>")
				i += closeIdx + 4
				continue
			}
		}
		if raw[i] == '*' && (i+1 >= len(raw) || raw[i+1] != '*') {
			if closeIdx := findSingleAsteriskClose(raw, i+1); closeIdx > i+1 {
				flushPlain()
				out.WriteString("<em>" + renderMarkdownInlineDepth(raw[i+1:closeIdx], allowLinks, depth+1) + "</em>")
				i = closeIdx + 1
				continue
			}
		}
		plain.WriteByte(raw[i])
		i++
	}
	flushPlain()
	return out.String()
}

func renderSafeAnchor(rawHref, labelHTML string) string {
	safeHref := sanitizeMarkdownLinkURL(rawHref)
	if safeHref == "" {
		return labelHTML
	}
	targetAttr := ""
	if !strings.HasPrefix(safeHref, "/") {
		targetAttr = ` target="_blank" rel="noopener noreferrer"`
	}
	return `<a class="md-link" href="` + html.EscapeString(safeHref) + `"` + targetAttr + `>` + labelHTML + `</a>`
}

func findClosingBackticks(s string, start, tickLen int) int {
	for i := start; i < len(s); {
		if s[i] == '`' {
			n := 0
			for i+n < len(s) && s[i+n] == '`' {
				n++
			}
			if n == tickLen {
				return i
			}
			i += n
			continue
		}
		i++
	}
	return -1
}

func findSingleAsteriskClose(s string, start int) int {
	if start >= len(s) || s[start] == ' ' {
		return -1
	}
	for i := start; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '`' {
			tickLen := 0
			for i+tickLen < len(s) && s[i+tickLen] == '`' {
				tickLen++
			}
			if closeTick := findClosingBackticks(s, i+tickLen, tickLen); closeTick >= 0 {
				i = closeTick + tickLen - 1
				continue
			}
		}
		if s[i] == '*' {
			if i+1 < len(s) && s[i+1] == '*' {
				i++
				continue
			}
			if i > start && s[i-1] != ' ' {
				return i
			}
		}
	}
	return -1
}

func parseMarkdownLinkAt(s string, start int) (string, string, int, bool) {
	if start >= len(s) || s[start] != '[' {
		return "", "", 0, false
	}
	bracketDepth, i := 1, start+1
	for i < len(s) && bracketDepth > 0 {
		if s[i] == '\\' && i+1 < len(s) {
			i += 2
			continue
		}
		if s[i] == '`' {
			tickLen := 0
			for i+tickLen < len(s) && s[i+tickLen] == '`' {
				tickLen++
			}
			if closeTick := findClosingBackticks(s, i+tickLen, tickLen); closeTick >= 0 {
				i = closeTick + tickLen
				continue
			}
		}
		if s[i] == '[' {
			bracketDepth++
		} else if s[i] == ']' {
			bracketDepth--
		}
		if bracketDepth == 0 {
			break
		}
		i++
	}
	if bracketDepth != 0 || i+1 >= len(s) || s[i+1] != '(' {
		return "", "", 0, false
	}
	label := s[start+1 : i]
	parenStart, parenDepth, j := i+2, 1, i+2
	for j < len(s) && parenDepth > 0 {
		if s[j] == '\\' && j+1 < len(s) {
			j += 2
			continue
		}
		if s[j] == '(' {
			parenDepth++
		} else if s[j] == ')' {
			parenDepth--
		}
		if parenDepth == 0 {
			break
		}
		j++
	}
	if parenDepth != 0 {
		return "", "", 0, false
	}
	rawTarget := strings.TrimSpace(s[parenStart:j])
	if strings.HasPrefix(rawTarget, "<") {
		if closeAngle := strings.IndexByte(rawTarget, '>'); closeAngle > 0 {
			rawTarget = rawTarget[1:closeAngle]
		}
	} else if sp := strings.IndexAny(rawTarget, " \t"); sp > 0 {
		rawTarget = rawTarget[:sp]
	}
	return label, rawTarget, j + 1, true
}

// validateReportConsoleURL 仅允许 http/https 且带非空 Host 的控制台基址，规范化去除尾部斜杠。
func validateReportConsoleURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return ""
		}
	}
	if u, err := url.Parse(trimmed); err == nil && u.Host != "" {
		if scheme := strings.ToLower(u.Scheme); scheme == "http" || scheme == "https" {
			return strings.TrimRight(trimmed, "/")
		}
	}
	return ""
}

// sanitizeReportNavPath 仅允许单斜杠开头的站内相对路径，拦截控制字符、双斜杠及伪协议/回溯片段。
func sanitizeReportNavPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") {
		return ""
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	pathOnly := strings.SplitN(strings.SplitN(trimmed, "?", 2)[0], "#", 2)[0]
	decoded, err := url.PathUnescape(pathOnly)
	if err != nil || strings.Contains(pathOnly, "//") || strings.Contains(decoded, "//") {
		return ""
	}
	for _, s := range []string{strings.ToLower(trimmed), strings.ToLower(decoded)} {
		for _, bad := range []string{"http:", "https:", "javascript:", "data:", "vbscript:", "..", `\`} {
			if strings.Contains(s, bad) {
				return ""
			}
		}
	}
	return trimmed
}

// sanitizeMarkdownLinkURL 仅放行 http://、https:// 与站内 / 相对路径，严格拦截 javascript:/data:/vbscript:/双斜杠外链
func sanitizeMarkdownLinkURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "/") {
		return sanitizeReportNavPath(trimmed)
	}
	if validateReportConsoleURL(trimmed) == "" {
		return ""
	}
	return trimmed
}

// ----- CDS 2.0 Precision Observability 离线自包含模板 -----

var reportHealthBadges = map[string][3]string{
	"healthy":  {"健康", "●", "badge-healthy"},
	"ok":       {"健康", "●", "badge-healthy"},
	"warning":  {"告警", "▲", "badge-warning"},
	"warn":     {"告警", "▲", "badge-warning"},
	"critical": {"严重", "◆", "badge-critical"},
	"error":    {"严重", "◆", "badge-critical"},
	"unknown":  {"未知", "◌", "badge-unknown"},
}

func healthMetaBadge(level string) (string, string, string) {
	b := reportHealthBadges[strings.ToLower(strings.TrimSpace(level))]
	return b[0], b[1], b[2]
}

func (h *htmlReportGenerator) wrapWithTemplate(meta HTMLReportMeta, dashModel *inspectionDashboardModel, body string, aiToc []htmlTocItem) string {
	escTitle, escSub := html.EscapeString(meta.Title), html.EscapeString(meta.Subtitle)
	escCluster, escGenAt, escDur := html.EscapeString(meta.Cluster), html.EscapeString(meta.GeneratedAt), html.EscapeString(meta.DurationText)

	var metaPills strings.Builder
	if hLabel, hGlyph, hCls := healthMetaBadge(meta.HealthLevel); hLabel != "" {
		metaPills.WriteString(`<span class="meta-pill ` + hCls + `"><span class="status-mark" aria-hidden="true">` + hGlyph + `</span><span>状态: ` + hLabel + `</span></span>`)
	}
	if escCluster != "" {
		metaPills.WriteString(`<span class="meta-pill"><span>集群: <strong>` + escCluster + `</strong></span></span>`)
	}
	if dashModel != nil {
		fmt.Fprintf(&metaPills, `<span class="meta-pill tabular-nums"><span>观测窗: <strong>%s</strong></span></span><span class="meta-pill tabular-nums"><span>采集覆盖: <strong>%d / %d 域</strong></span></span>`,
			html.EscapeString(dashModel.Window), dashModel.AvailableCount, len(allInspectionDomains))
	}
	metaPills.WriteString(`<span class="meta-pill tabular-nums"><span>生成时间: ` + escGenAt + `</span></span>`)
	if escDur != "" {
		metaPills.WriteString(`<span class="meta-pill tabular-nums"><span>耗时: ` + escDur + `</span></span>`)
	}

	consoleBtnHTML := ""
	if ctaURL := firstNonEmptyTrimmed(meta.SessionURL, meta.ConsoleURL); ctaURL != "" {
		consoleBtnHTML = `<a class="btn btn-cta" href="` + html.EscapeString(ctaURL) + `" target="_blank" rel="noopener noreferrer">在 KubeZhiwei 控制台查看与追问</a>`
	}

	var toc []htmlTocItem
	if dashModel != nil {
		toc = append(toc, inspectionDashboardTOCItems()...)
		for _, item := range aiToc {
			toc = append(toc, htmlTocItem{ID: item.ID, Level: 3, Text: item.Text})
		}
	} else {
		toc = aiToc
	}

	tocHTML, layoutClass := "", "page-grid page-grid-single"
	if len(toc) > 0 {
		layoutClass = "page-grid"
		var tb strings.Builder
		tb.WriteString(`<aside class="toc-rail" aria-label="报告目录"><div class="toc-card"><div class="toc-title">目录导航</div><nav class="toc-nav">`)
		for _, item := range toc {
			cls := "toc-item toc-l2"
			if item.Level == 3 {
				cls = "toc-item toc-l3"
			}
			tb.WriteString(`<a class="` + cls + `" href="#` + item.ID + `">` + html.EscapeString(item.Text) + `</a>`)
		}
		tb.WriteString(`</nav></div></aside>`)
		tocHTML = tb.String()
	}
	subtitleHTML := ""
	if escSub != "" {
		subtitleHTML = `<p class="report-subtitle">` + escSub + `</p>`
	}
	heroGaugeHTML, heroBreakdownHTML, mainContentHTML := "", "", `<article class="report-body md">`+body+`</article>`
	if dashModel != nil {
		heroGaugeHTML = renderHeroHealthGauge(dashModel, meta.HealthLevel)
		heroBreakdownHTML = renderHeroScoreBreakdownHTML(dashModel)
		mainContentHTML = `<div class="dash-main">` + renderInspectionDashboardHTML(dashModel) +
			`<section id="sec-ai-diagnosis" class="report-body md dash-section"><div class="dash-section-head"><h2 class="dash-section-title"><span class="dash-ai-badge">● AI 深度归因</span>诊断结论与分优先级处置建议</h2></div>` +
			body + `</section></div>`
	}

	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="zh-CN" data-theme="dark">
<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
  <title>%s</title>
  <style>
    :root, :root[data-theme="dark"] {
      color-scheme: dark;
      --cds-surface-0: #0b0c0e; --cds-surface-1: #111317; --cds-surface-2: #181a20; --cds-surface-3: #20232b; --cds-surface-4: #282c36;
      --cds-text-primary: #e3e7ee; --cds-text-secondary: #b0b7c3; --cds-text-tertiary: #8d95a5; --cds-text-muted: #788091;
      --cds-border: #2c303a; --cds-border-subtle: #232730; --cds-interact: #3b82f6; --cds-interact-hover: #60a5fa; --cds-interact-text: #60a5fa;
      --cds-cta-bg: #2563eb; --cds-cta-hover: #3b82f6; --cds-cta-text: #f8fafc; --cds-clay: #d97757;
      --cds-success: #3fb950; --cds-warning: #e39e36; --cds-high: #fb923c; --cds-error: #f87171; --cds-info: #60a5fa;
      --cds-tint-interact: rgba(59,130,246,0.15); --cds-tint-success: rgba(63,185,80,0.14); --cds-tint-warning: rgba(227,158,54,0.14);
      --cds-tint-error: rgba(248,113,113,0.14); --cds-tint-info: rgba(96,165,250,0.14); --cds-tint-clay: rgba(217,119,87,0.14);
      --cds-panel-shadow: inset 0 0 0 1px rgba(255,255,255,0.07), 0 1px 3px rgba(0,0,0,0.34);
      --cds-sandbox-shadow: inset 0 0 0 1px rgba(255,255,255,0.08);
      --cds-wght-semibold: 560;
    }
    :root[data-theme="light"] {
      color-scheme: light;
      --cds-surface-0: #f4f5f7; --cds-surface-1: #f8f9fb; --cds-surface-2: #ffffff; --cds-surface-3: #f1f3f6; --cds-surface-4: #e7eaf0;
      --cds-text-primary: #111827; --cds-text-secondary: #374151; --cds-text-tertiary: #525866; --cds-text-muted: #666d7a;
      --cds-border: #dfe2e8; --cds-border-subtle: #eaecf0; --cds-interact: #2563eb; --cds-interact-hover: #1d4ed8; --cds-interact-text: #2563eb;
      --cds-cta-bg: #2563eb; --cds-cta-hover: #1d4ed8; --cds-cta-text: #f8fafc; --cds-clay: #c6613f;
      --cds-success: #15803d; --cds-warning: #b45309; --cds-high: #c2410c; --cds-error: #dc2626; --cds-info: #2563eb;
      --cds-tint-interact: rgba(37,99,235,0.12); --cds-tint-success: rgba(21,128,61,0.12); --cds-tint-warning: rgba(180,83,9,0.12);
      --cds-tint-error: rgba(220,38,38,0.12); --cds-tint-info: rgba(37,99,235,0.12); --cds-tint-clay: rgba(198,97,63,0.12);
      --cds-panel-shadow: 0 0 0 1px rgba(26,29,36,0.09), 0 2px 8px rgba(0,0,0,0.06);
      --cds-sandbox-shadow: inset 0 0 0 1px rgba(26,29,36,0.09);
      --cds-wght-semibold: 600;
    }
    * { box-sizing: border-box; }
    html { scroll-behavior: smooth; }
    body { margin: 0; font-size: 13px; line-height: 1.65; min-height: 100vh; background: var(--cds-surface-1); color: var(--cds-text-primary);
      font-family: "Inter Variable", "Inter", -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "PingFang SC", "PingFang TC", "Hiragino Sans GB", "Microsoft YaHei UI", "Microsoft YaHei", sans-serif; }
    .tabular-nums { font-variant-numeric: tabular-nums; font-feature-settings: "tnum" 1; }
    code, pre, .dash-mono-cell {
      font-family: "JetBrains Mono Variable", "JetBrains Mono", "SF Mono", ui-monospace, Menlo, Consolas, monospace; }
    .topbar { position: sticky; top: 0; z-index: 40; height: 48px; padding: 0 20px; background: var(--cds-surface-0);
      border-bottom: 1px solid var(--cds-border-subtle); display: flex; align-items: center; justify-content: space-between; gap: 12px; }
    .topbar-left { display: flex; align-items: center; gap: 10px; min-width: 0; }
    .brand-mark { display: inline-flex; align-items: center; gap: 6px; font-size: 13px; font-weight: var(--cds-wght-semibold); flex-shrink: 0; }
    .brand-dot { width: 9px; height: 9px; border-radius: 3px; background: var(--cds-clay); display: inline-block; }
    .topbar-sep { width: 1px; height: 14px; background: var(--cds-border); flex-shrink: 0; }
    .topbar-title { font-size: 13px; color: var(--cds-text-tertiary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
    .topbar-actions { display: flex; align-items: center; gap: 8px; flex-shrink: 0; }
    .btn { display: inline-flex; align-items: center; justify-content: center; gap: 6px; height: 30px; padding: 0 11px; border-radius: 7px;
      border: 1px solid var(--cds-border); background: var(--cds-surface-2); color: var(--cds-text-secondary); font-family: inherit;
      font-size: 12px; font-weight: 500; text-decoration: none; cursor: pointer; white-space: nowrap; }
    .btn:hover { background: var(--cds-surface-3); color: var(--cds-text-primary); }
    .btn-cta { border: none; background: var(--cds-cta-bg); color: var(--cds-cta-text); }
    .btn-cta:hover { background: var(--cds-cta-hover); color: var(--cds-cta-text); }
    .shell { max-width: 1240px; margin: 0 auto; padding: 18px 20px 36px; }
    .report-hero, .toc-card, .report-body { background: var(--cds-surface-2); border-radius: 12px; box-shadow: var(--cds-panel-shadow); }
    .report-hero { padding: 18px 22px; margin-bottom: 16px; }
    .report-title { margin: 0; font-size: 20px; line-height: 28px; font-weight: var(--cds-wght-semibold); }
    .report-subtitle { margin: 6px 0 0; font-size: 13px; color: var(--cds-text-tertiary); }
    .meta-strip { margin-top: 12px; display: flex; flex-wrap: wrap; gap: 8px; }
    .meta-pill { display: inline-flex; align-items: center; gap: 6px; padding: 3px 10px; border-radius: 999px; background: var(--cds-surface-3); color: var(--cds-text-secondary); font-size: 12px; line-height: 18px; }
    .meta-pill strong { font-weight: var(--cds-wght-semibold); color: var(--cds-text-primary); }
    .badge-healthy { background: var(--cds-tint-success); color: var(--cds-success); }
    .badge-warning { background: var(--cds-tint-warning); color: var(--cds-warning); }
    .badge-critical { background: var(--cds-tint-error); color: var(--cds-error); }
    .badge-unknown { background: var(--cds-surface-3); color: var(--cds-text-tertiary); }
    .page-grid { display: grid; grid-template-columns: 232px minmax(0, 1fr); gap: 16px; align-items: start; }
    .page-grid-single { grid-template-columns: minmax(0, 1fr); }
    .toc-rail { position: sticky; top: 64px; }
    .toc-card { padding: 12px; max-height: calc(100vh - 84px); overflow-y: auto; }
    .toc-title { font-size: 11px; font-weight: var(--cds-wght-semibold); color: var(--cds-text-muted); padding: 2px 8px 8px; letter-spacing: 0.03em; }
    .toc-nav { display: flex; flex-direction: column; gap: 2px; }
    .toc-item { display: block; padding: 5px 8px; border-radius: 6px; color: var(--cds-text-tertiary); text-decoration: none; font-size: 12px; line-height: 1.4; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
    .toc-l3 { padding-left: 18px; font-size: 11px; }
    .toc-item:hover, .toc-item.is-active { background: var(--cds-surface-3); color: var(--cds-interact-text); }
    .report-body { padding: 20px 24px; min-width: 0; }
    .md > *:first-child { margin-top: 0; } .md > *:last-child { margin-bottom: 0; }
    .md h1, .md h2, .md h3, .md h4, .md h5, .md h6 { color: var(--cds-text-primary); font-weight: var(--cds-wght-semibold); line-height: 1.4; margin: 20px 0 10px; scroll-margin-top: 64px; }
    .md h1 { font-size: 18px; padding-bottom: 6px; border-bottom: 1px solid var(--cds-border-subtle); }
    .md h2 { font-size: 16px; padding-bottom: 5px; border-bottom: 1px solid var(--cds-border-subtle); }
    .md h3 { font-size: 14px; } .md h4 { font-size: 13px; }
    .md p { margin: 0 0 10px; color: var(--cds-text-secondary); overflow-wrap: anywhere; }
    .md strong { color: var(--cds-text-primary); font-weight: var(--cds-wght-semibold); }
    .md em { color: var(--cds-text-tertiary); font-style: italic; }
    .md code { font-size: 12px; background: var(--cds-surface-3); color: var(--cds-text-primary); padding: 1px 5px; border-radius: 5px; }
    .md-pre { background: var(--cds-surface-0); box-shadow: var(--cds-sandbox-shadow); border-radius: 10px; padding: 12px 14px; margin: 10px 0 14px; overflow-x: auto; }
    .md-pre code { background: transparent; padding: 0; font-size: 12px; line-height: 1.6; color: var(--cds-text-primary); }
    .md-link { color: var(--cds-interact-text); text-decoration: underline; }
    .md-quote { margin: 10px 0 12px; padding: 8px 12px; border-left: 3px solid var(--cds-interact); background: var(--cds-surface-3); border-radius: 0 8px 8px 0; color: var(--cds-text-secondary); }
    .md-list { margin: 6px 0 12px; padding-left: 20px; color: var(--cds-text-secondary); } .md-list li { margin: 4px 0; }
    .md-hr { border: none; border-top: 1px solid var(--cds-border-subtle); margin: 16px 0; }
    .md-table-wrap { width: 100%%; overflow-x: auto; margin: 10px 0 14px; }
    .md-table, .dash-table { width: 100%%; border-collapse: collapse; font-size: 12px; }
    .md-table th, .md-table td, .dash-table th, .dash-table td { padding: 7px 10px; text-align: left; border-bottom: 1px solid var(--cds-border-subtle); color: var(--cds-text-secondary); vertical-align: middle; }
    .md-table th, .dash-table thead th { background: var(--cds-surface-3); color: var(--cds-text-primary); font-weight: var(--cds-wght-semibold); white-space: nowrap; }
    .status-mark { font-size: 10px; line-height: 1; flex-shrink: 0; }
    .status-ok, .tone-ok { color: var(--cds-success); } .status-warning, .tone-warning { color: var(--cds-warning); }
    .status-error, .tone-error { color: var(--cds-error); } .status-info { color: var(--cds-info); }
    .tone-bg-ok { background: var(--cds-success); } .tone-bg-warning { background: var(--cds-warning); } .tone-bg-error { background: var(--cds-error); }
    .tone-bg-info { background: var(--cds-info); } .tone-bg-neutral { background: var(--cds-interact); }
    .dash-table-region { width: 100%%; overflow-x: auto; border-radius: 8px; background: var(--cds-surface-2); }
    .dash-table thead th { color: var(--cds-text-tertiary); }
    .dash-table tbody th[scope="row"] { font-weight: 500; color: var(--cds-text-primary); }
    .dash-table tbody tr:last-child th, .dash-table tbody tr:last-child td { border-bottom: none; }
    .dash-col-right { text-align: right !important; }
    .dash-mono-cell { font-size: 12px; } .dash-empty-cell { color: var(--cds-text-tertiary); }
    .footer { text-align: center; margin-top: 20px; color: var(--cds-text-muted); font-size: 12px; }
    @media (max-width: 960px) { .page-grid { grid-template-columns: minmax(0, 1fr); } .toc-rail { display: none; } .shell { padding: 12px; } .report-body { padding: 16px; } }
    @media print {
      :root, :root[data-theme="dark"], :root[data-theme="light"] {
        color-scheme: light; --cds-surface-0: #f4f5f7; --cds-surface-1: #ffffff; --cds-surface-2: #ffffff; --cds-surface-3: #f1f3f6; --cds-surface-4: #e7eaf0;
        --cds-text-primary: #111827; --cds-text-secondary: #374151; --cds-text-tertiary: #525866; --cds-text-muted: #666d7a;
        --cds-border: #dfe2e8; --cds-border-subtle: #eaecf0; --cds-panel-shadow: 0 0 0 1px #dfe2e8; --cds-sandbox-shadow: 0 0 0 1px #dfe2e8;
      }
      body { background: #ffffff; color: #111827; } .topbar, .toc-rail { display: none !important; }
      .page-grid { grid-template-columns: minmax(0, 1fr) !important; } .shell { padding: 0; max-width: 100%%; }
      .report-hero, .report-body { box-shadow: none; border: 1px solid #dfe2e8; }
      details > *:not(summary) { display: block !important; }
    }
    %s
  </style>
</head>
<body>
  <header class="topbar">
    <div class="topbar-left">
      <span class="brand-mark"><span class="brand-dot" aria-hidden="true"></span>KubeZhiwei</span>
      <span class="topbar-sep" aria-hidden="true"></span>
      <span class="topbar-title">%s</span>
    </div>
    <div class="topbar-actions">
      <button type="button" class="btn" id="theme-toggle" aria-label="切换明暗主题">切换浅色</button>
      <button type="button" class="btn" id="print-btn">打印报告</button>
      %s
    </div>
  </header>
  <main class="shell">
    <section id="sec-overview" class="report-hero">
      <div class="report-hero-grid">
        <div class="report-hero-main">
          <h1 class="report-title">%s</h1>
          %s
          <div class="meta-strip">%s</div>
          %s
        </div>
        %s
      </div>
    </section>
    <div class="%s">
      %s
      %s
    </div>
    <footer class="footer">由 KubeZhiwei Precision Observability 自动生成 · 零外链自包含离线报告</footer>
  </main>
  %s
</body>
</html>`,
		escTitle, htmlReportDashboardCSS(), escTitle, consoleBtnHTML, escTitle, subtitleHTML, metaPills.String(), heroBreakdownHTML, heroGaugeHTML, layoutClass, tocHTML, mainContentHTML, htmlReportScriptBlock(),
	)
}
