package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

const (
	promptSuggestionHTTPTimeout    = 10 * time.Second
	promptSuggestionOverallTimeout = 15 * time.Second
	promptSuggestionMaxAttempts    = 3
	promptSuggestionMaxTokens      = 1536
	promptSuggestionCacheTTL       = 30 * time.Minute
	promptSuggestionMemCap         = 512
	promptSuggestionMaxTools       = 12
	promptSuggestionDedupCap       = 1024
)

const promptSuggestionSystemPrompt = `你是 KubeZhiwei Kubernetes 智能运维控制台的输入预测器。
任务：根据本轮已完成的对话、工具执行摘要与最终结论，预测用户在输入框里**最可能直接发送的下一条指令或追问**（以用户第一人称口吻，可直接点击发送）。
严格规则：
1. 必须仅输出合法 JSON：{"suggestion":"..."}；若任务已闭环、结果已足够清晰、本轮为寒暄或无法确定高价值下一步，必须保持沉默并返回 {"suggestion":""}（宁缺毋滥，Silence > Garbage）。
2. 建议必须是单句、4 到 38 个中文字或一条简短命令，严禁换行、Markdown、引号、前缀或解释文字。
3. 必须引用本轮真实出现过的实体（如 Pod、Deployment、Namespace、Service、报错信息、文件名或指标）；严禁“继续排查/下一步/谢谢/好的/我可以帮你”等空泛套话或助手口吻。
4. 若当前模式为只读或无写权限（readonly / has_write_tools=false），严禁提出重启、删除、扩缩容、回滚、修改配置、apply/patch/delete/upgrade 等写操作建议，只能给出只读查看/分析/对比建议。`

var (
	promptSuggestionClosedThinkRe   = regexp.MustCompile(`(?is)<think>.*?</think>`)
	promptSuggestionUnclosedThinkRe = regexp.MustCompile(`(?is)<think>.*$`)
)

type promptSuggestionToolItem struct {
	ID           string
	Name         string
	Target       string
	IsError      bool
	ErrorSnippet string
}

type promptSuggestionTurnDigest struct {
	SessionID       string
	TurnID          string
	UserID          string
	Cluster         string
	Namespace       string
	PermissionMode  string
	HasWriteTools   bool
	MaxTurnsPaused  bool
	UserMessage     string
	Tools           []promptSuggestionToolItem
	AssistantReply  string
	SessionSnapshot *AgentSession
}

type promptSuggestionCollector struct {
	tools          []promptSuggestionToolItem
	toolIndex      map[string]int
	maxTurnsPaused bool
}

// ObserveSSE 嗅探本轮 SSE 事件，记录最多 12 条工具调用摘要、报错片段与 max_turns_paused 状态。
func (c *promptSuggestionCollector) ObserveSSE(evName string, data json.RawMessage) {
	if c == nil {
		return
	}
	switch evName {
	case "max_turns_paused":
		c.maxTurnsPaused = true
	case "tool_call_start":
		var payload struct {
			ID        string         `json:"id"`
			ToolUseID string         `json:"tool_use_id"`
			Name      string         `json:"name"`
			ToolName  string         `json:"tool_name"`
			Input     map[string]any `json:"input"`
		}
		if json.Unmarshal(data, &payload) != nil {
			return
		}
		id := firstNonEmptyTrimmed(payload.ID, payload.ToolUseID)
		name := firstNonEmptyTrimmed(payload.Name, payload.ToolName)
		if name == "" && id == "" {
			return
		}
		if len(c.tools) >= promptSuggestionMaxTools {
			return
		}
		if c.toolIndex == nil {
			c.toolIndex = make(map[string]int)
		}
		item := promptSuggestionToolItem{
			ID:     id,
			Name:   truncateRunes(strings.TrimSpace(SanitizeAuditText(name)), 80),
			Target: extractPromptSuggestionToolTarget(payload.Input),
		}
		if id != "" {
			if idx, exists := c.toolIndex[id]; exists {
				c.tools[idx] = item
				return
			}
			c.toolIndex[id] = len(c.tools)
		}
		c.tools = append(c.tools, item)
	case "tool_call_result":
		var payload struct {
			ToolUseID string `json:"tool_use_id"`
			ID        string `json:"id"`
			IsError   bool   `json:"is_error"`
			Preview   string `json:"preview"`
			Error     string `json:"error"`
			Content   string `json:"content"`
		}
		if json.Unmarshal(data, &payload) != nil {
			return
		}
		id := firstNonEmptyTrimmed(payload.ToolUseID, payload.ID)
		if id == "" || c.toolIndex == nil {
			return
		}
		idx, ok := c.toolIndex[id]
		if !ok {
			return
		}
		if payload.IsError {
			c.tools[idx].IsError = true
			snippet := firstNonEmptyTrimmed(payload.Error, payload.Preview, payload.Content)
			if snippet != "" {
				c.tools[idx].ErrorSnippet = truncatePlainRunes(collapseWhitespace(SanitizeAuditText(snippet)), 120)
			}
		}
	case "tool_permission_denied":
		var payload struct {
			ToolUseID string `json:"tool_use_id"`
			ID        string `json:"id"`
			ToolName  string `json:"tool_name"`
			Reason    string `json:"reason"`
		}
		if json.Unmarshal(data, &payload) != nil {
			return
		}
		id := firstNonEmptyTrimmed(payload.ToolUseID, payload.ID)
		reason := truncatePlainRunes(collapseWhitespace(SanitizeAuditText(payload.Reason)), 120)
		if reason == "" {
			reason = "permission denied"
		}
		if id != "" && c.toolIndex != nil {
			if idx, ok := c.toolIndex[id]; ok {
				c.tools[idx].IsError = true
				c.tools[idx].ErrorSnippet = "denied: " + reason
				return
			}
		}
		if len(c.tools) >= promptSuggestionMaxTools {
			return
		}
		if c.toolIndex == nil {
			c.toolIndex = make(map[string]int)
		}
		if id != "" {
			c.toolIndex[id] = len(c.tools)
		}
		c.tools = append(c.tools, promptSuggestionToolItem{
			ID:           id,
			Name:         truncateRunes(strings.TrimSpace(SanitizeAuditText(payload.ToolName)), 80),
			IsError:      true,
			ErrorSnippet: "denied: " + reason,
		})
	}
}

func extractPromptSuggestionToolTarget(input map[string]any) string {
	if len(input) == 0 {
		return ""
	}
	getStr := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := input[k].(string); ok {
				if s := strings.TrimSpace(v); s != "" {
					return s
				}
			}
		}
		return ""
	}
	var parts []string
	if ns := getStr("namespace", "ns"); ns != "" {
		parts = append(parts, "ns="+ns)
	}
	if target := getStr("pod", "pod_name", "deployment", "service", "name", "resource", "kind"); target != "" {
		parts = append(parts, target)
	}
	if cmd := getStr("command", "cmd", "query", "file_path", "path"); cmd != "" {
		parts = append(parts, cmd)
	}
	if len(parts) == 0 {
		if cl := getStr("cluster"); cl != "" {
			parts = append(parts, "cluster="+cl)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return truncatePlainRunes(collapseWhitespace(SanitizeAuditText(strings.Join(parts, " "))), 100)
}

// Build 构造不可变的回合摘要快照（浅拷贝 session，供异步协程安全读取）。
func (c *promptSuggestionCollector) Build(
	sess *AgentSession,
	turnID, userID string,
	req *AgentChatRequest,
	defaultCluster string,
	execScope *AgentExecutionScope,
	assistantReply string,
) promptSuggestionTurnDigest {
	var d promptSuggestionTurnDigest
	d.TurnID = strings.TrimSpace(turnID)
	d.UserID = strings.TrimSpace(userID)
	if sess != nil {
		cp := *sess
		d.SessionSnapshot = &cp
		d.SessionID = strings.TrimSpace(sess.ID)
		d.Cluster = strings.TrimSpace(sess.SourceCluster)
		d.Namespace = strings.TrimSpace(sess.SourceNamespace)
	}
	if req != nil {
		d.UserMessage = strings.TrimSpace(stripAttachmentNote(req.Message))
		d.PermissionMode = strings.TrimSpace(req.PermissionMode)
		if req.Context != nil {
			if cl := strings.TrimSpace(req.Context.Cluster); cl != "" {
				d.Cluster = cl
			}
			if ns := strings.TrimSpace(req.Context.Namespace); ns != "" {
				d.Namespace = ns
			}
		}
	}
	if cl := strings.TrimSpace(defaultCluster); cl != "" {
		d.Cluster = cl
	}
	if execScope != nil {
		if d.PermissionMode == "" {
			d.PermissionMode = strings.TrimSpace(execScope.PermissionMode)
		}
		if d.Cluster == "" {
			d.Cluster = strings.TrimSpace(execScope.TargetCluster)
		}
		d.HasWriteTools = execScope.HasAnyWriteTool && !execScope.ReadOnlyCeiling &&
			!strings.EqualFold(d.PermissionMode, "readonly") &&
			!strings.EqualFold(d.PermissionMode, "plan")
	} else {
		d.HasWriteTools = !strings.EqualFold(d.PermissionMode, "readonly") &&
			!strings.EqualFold(d.PermissionMode, "plan")
	}
	if c != nil {
		d.MaxTurnsPaused = c.maxTurnsPaused
		if len(c.tools) > 0 {
			d.Tools = make([]promptSuggestionToolItem, len(c.tools))
			copy(d.Tools, c.tools)
		}
	}
	d.AssistantReply = formatPromptSuggestionAssistantReply(assistantReply)
	return d
}

// formatPromptSuggestionAssistantReply 脱敏并保留开头 400 字与结尾 1600 字，防止长回复末尾结论被截断。
func formatPromptSuggestionAssistantReply(reply string) string {
	cleaned := strings.TrimSpace(SanitizeAuditText(reply))
	runes := []rune(cleaned)
	if len(runes) <= 2000 {
		return cleaned
	}
	return string(runes[:400]) + "\n...\n" + string(runes[len(runes)-1600:])
}

// stripDirectLLMThinkTags 剥离推理模型的 <think>...</think> 闭合块及末尾未闭合 <think>... 块。
func stripDirectLLMThinkTags(raw string) string {
	s := promptSuggestionClosedThinkRe.ReplaceAllString(raw, "")
	s = promptSuggestionUnclosedThinkRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func buildPromptSuggestionUserPrompt(d promptSuggestionTurnDigest) string {
	var b strings.Builder
	writeField := func(label, val string) {
		val = strings.TrimSpace(SanitizeAuditText(val))
		if val != "" {
			fmt.Fprintf(&b, "%s: %s\n", label, val)
		}
	}
	writeField("Cluster", d.Cluster)
	writeField("Namespace", d.Namespace)
	perm := d.PermissionMode
	if perm == "" {
		perm = "auto"
	}
	fmt.Fprintf(&b, "PermissionMode: %s\n", SanitizeAuditText(perm))
	fmt.Fprintf(&b, "HasWriteTools: %t\n", d.HasWriteTools)
	fmt.Fprintf(&b, "MaxTurnsPaused: %t\n", d.MaxTurnsPaused)

	userMsg := truncatePlainRunes(strings.TrimSpace(SanitizeAuditText(stripAttachmentNote(d.UserMessage))), 800)
	fmt.Fprintf(&b, "\nUserMessage:\n%s\n", userMsg)

	fmt.Fprintf(&b, "\nToolDigest (%d):\n", len(d.Tools))
	if len(d.Tools) == 0 {
		b.WriteString("(none)\n")
	} else {
		for _, t := range d.Tools {
			status := "ok"
			if t.IsError {
				status = "error"
			}
			line := fmt.Sprintf("- %s", t.Name)
			if t.Target != "" {
				line += " [" + t.Target + "]"
			}
			line += " -> " + status
			if t.ErrorSnippet != "" {
				line += ": " + t.ErrorSnippet
			}
			b.WriteString(SanitizeAuditText(line))
			b.WriteByte('\n')
		}
	}

	reply := d.AssistantReply
	if reply != "" {
		reply = formatPromptSuggestionAssistantReply(reply)
	}
	fmt.Fprintf(&b, "\nAssistantReply:\n%s\n", reply)
	return b.String()
}

// resolvePromptSuggestionCreds 按 subCreds -> mainCreds -> ResolveDirectLLMCredentials 顺序返回去重凭据候选，
// 并严格以 actorUserID 校验个人 BYOK 归属与平台私有供应商访问权限（禁止借用 system:* 身份绕过鉴权）。
func resolvePromptSuggestionCreds(s *AgentService, sess *AgentSession, actorUserID string, mainCreds, subCreds *AgentCredentials) []*AgentCredentials {
	uid := strings.TrimSpace(actorUserID)
	if uid == "" || strings.HasPrefix(uid, "system:") {
		return nil
	}
	seen := make(map[string]struct{})
	out := make([]*AgentCredentials, 0, 4)
	push := func(c *AgentCredentials) {
		if c == nil || c.ProviderID == "" || c.ProviderID == "shell" || strings.TrimSpace(c.Model) == "" {
			return
		}
		if c.OwnerScope == AgentProviderOwnerScopePersonal && strings.TrimSpace(c.OwnerUserID) != uid {
			return
		}
		key := c.ProviderID + "\x00" + strings.TrimSpace(c.Model)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, c)
	}
	push(subCreds)
	push(mainCreds)
	if s != nil {
		fallbackSess := &AgentSession{OwnerUserID: uid}
		if sess != nil {
			cp := *sess
			if strings.TrimSpace(cp.OwnerUserID) != uid {
				cp.ProviderID = ""
				cp.ModelID = ""
			}
			cp.OwnerUserID = uid
			fallbackSess = &cp
		}
		for _, c := range ResolveDirectLLMCredentials(s, fallbackSess) {
			push(c)
		}
	}
	return out
}

func generatePromptSuggestionViaLLM(ctx context.Context, creds *AgentCredentials, digest promptSuggestionTurnDigest) (string, error) {
	if creds == nil {
		return "", errString("未提供可用模型凭据")
	}
	return CallAnthropicDirect(ctx, creds, DirectLLMRequest{
		SystemPrompt: promptSuggestionSystemPrompt,
		UserPrompt:   buildPromptSuggestionUserPrompt(digest),
		MaxTokens:    promptSuggestionMaxTokens,
		Timeout:      promptSuggestionHTTPTimeout,
	})
}

func extractPromptSuggestionJSON(s string) (string, bool) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return "", false
	}
	candidate := trimmed
	if strings.HasPrefix(candidate, "```") {
		rest := candidate[3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if end := strings.Index(rest, "```"); end >= 0 {
			candidate = strings.TrimSpace(rest[:end])
		}
	}
	wholeIsJSONObject := strings.HasPrefix(candidate, "{") && strings.HasSuffix(candidate, "}")
	first := strings.IndexByte(candidate, '{')
	last := strings.LastIndexByte(candidate, '}')
	if first < 0 || last <= first {
		return "", false
	}
	obj := candidate[first : last+1]
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal([]byte(obj), &parsed); err != nil {
		return "", false
	}
	rawVal, hasKey := parsed["suggestion"]
	if !hasKey {
		// 仅当整个候选本身就是 JSON 对象时才视为显式静默，避免误吞内嵌 JSON 的纯文本命令
		if wholeIsJSONObject {
			return "", true
		}
		return "", false
	}
	var str string
	if err := json.Unmarshal(rawVal, &str); err != nil {
		return "", true
	}
	return str, true
}

var promptSuggestionOuterPairs = [][2]string{
	{`"`, `"`},
	{`'`, `'`},
	{"`", "`"},
	{"“", "”"},
	{"‘", "’"},
	{"「", "」"},
	{"『", "』"},
}

func stripMatchedOuterPairs(s string) string {
	out := strings.TrimSpace(s)
	for _, pair := range promptSuggestionOuterPairs {
		open, close := pair[0], pair[1]
		if len(out) <= len(open)+len(close) || !strings.HasPrefix(out, open) || !strings.HasSuffix(out, close) {
			continue
		}
		inner := out[len(open) : len(out)-len(close)]
		if open == close {
			if strings.Contains(inner, open) {
				continue
			}
		} else if strings.Count(inner, open) != strings.Count(inner, close) {
			continue
		}
		return strings.TrimSpace(inner)
	}
	return out
}

func normalizeSuggestionCompare(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(stripAttachmentNote(s))) {
		if unicode.IsPunct(r) || unicode.IsSpace(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// sanitizePromptSuggestion 对模型输出执行 15 道严格清洗与安全拦截守卫。
func sanitizePromptSuggestion(raw string, digest promptSuggestionTurnDigest) string {
	// 1) Strip <think>...</think> (closed and unclosed trailing)
	s := stripDirectLLMThinkTags(raw)
	if s == "" {
		return ""
	}

	// 2) Parse JSON {"suggestion":"..."}; fallback to first non-empty line only if not JSON
	if extracted, isJSON := extractPromptSuggestionJSON(s); isJSON {
		s = extracted
	} else {
		firstLine := ""
		for _, line := range strings.Split(s, "\n") {
			if t := strings.TrimSpace(line); t != "" {
				firstLine = t
				break
			}
		}
		s = firstLine
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}

	// 3) Reject raw multiline or markdown formatting before quote/backtick stripping
	if strings.ContainsAny(s, "\r\n") ||
		strings.Contains(s, "```") ||
		strings.Contains(s, "**") ||
		strings.Contains(s, "##") ||
		strings.HasPrefix(s, "- ") ||
		strings.HasPrefix(s, "1. ") {
		return ""
	}

	// 4) Strip matched outer quotes/brackets and common prefixes, then re-check list prefixes
	prefixes := []string{"建议：", "建议:", "提示：", "提示:", "下一步：", "下一步:", "追问：", "追问:", "Suggestion:", "suggestion:", "Next:", "next:"}
	for i := 0; i < 3; i++ {
		prev := s
		s = stripMatchedOuterPairs(s)
		for _, p := range prefixes {
			if strings.HasPrefix(s, p) {
				s = strings.TrimSpace(strings.TrimPrefix(s, p))
			}
		}
		if s == prev {
			break
		}
	}
	if s == "" || strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "1. ") {
		return ""
	}

	// 5) Reject empty or meta/silence tokens
	lowerTrim := strings.ToLower(strings.TrimRight(strings.TrimSpace(s), "。!！?？. "))
	switch lowerTrim {
	case "", "none", "null", "n/a", "无", "无建议", "无需建议", "无需追问", "保持沉默", "沉默", "done", "完成", "silence":
		return ""
	}

	// 6) Reject upstream error leaks
	lower := strings.ToLower(s)
	for _, errLeak := range []string{"api error", "invalid api key", "rate limit", "prompt is too long", "http 4", "http 5", "upstream"} {
		if strings.Contains(lower, errLeak) {
			return ""
		}
	}

	// 7) Reject multi-sentence text
	if hasTrailingClauseAfterSentenceEnd(s) {
		return ""
	}

	// 8) Strip trailing Chinese period (keep ? / ？)
	s = strings.TrimSpace(strings.TrimRight(s, "。"))
	if s == "" {
		return ""
	}

	// 9) Length bounds: >= 3 runes (unless valid /cmd) and <= 48 runes
	runeLen := len([]rune(s))
	if runeLen > 48 {
		return ""
	}
	isSlashCmd := strings.HasPrefix(s, "/") && runeLen >= 2 && !strings.ContainsAny(s, " \t")
	if runeLen < 3 && !isSlashCmd {
		return ""
	}

	// 10) Reject evaluative/polite replies
	if matchesEvaluativeOrPolite(lowerTrim) {
		return ""
	}

	// 11) Reject assistant voice
	lower = strings.ToLower(s)
	for _, vp := range []string{
		"我可以", "让我", "我将", "我会", "建议您", "建议你", "你可以", "您可以", "接下来我", "下面我", "好的，我", "好的,我",
		"let me", "i'll", "i will", "i can", "here's", "here is", "you can", "sure,",
	} {
		if strings.HasPrefix(lower, vp) {
			return ""
		}
	}

	// 12) Reject vague boilerplate
	switch lowerTrim {
	case "继续", "继续排查", "下一步", "请继续", "continue", "next step", "go on":
		return ""
	}

	// 13) Reject exact normalized duplicate of clean user message
	cleanUserNorm := normalizeSuggestionCompare(digest.UserMessage)
	if cleanUserNorm != "" && normalizeSuggestionCompare(s) == cleanUserNorm {
		return ""
	}

	// 14) Readonly guard: reject mutating verbs/commands
	if strings.EqualFold(strings.TrimSpace(digest.PermissionMode), "readonly") || !digest.HasWriteTools {
		for _, mut := range []string{
			"重启", "删除", "干掉", "扩容", "缩容", "回滚", "修改配置", "应用 yaml", "应用yaml",
			"kubectl delete", "kubectl apply", "kubectl patch", "kubectl rollout restart",
			"helm upgrade", "helm uninstall",
		} {
			if strings.Contains(lower, mut) {
				return ""
			}
		}
	}

	// 15) Final credential sanitization
	s = strings.TrimSpace(SanitizeAuditText(s))
	if s == "" {
		return ""
	}
	return s
}

func hasTrailingClauseAfterSentenceEnd(s string) bool {
	runes := []rune(s)
	for i, r := range runes {
		switch r {
		case '。', '！', '？', '!':
			if strings.TrimSpace(string(runes[i+1:])) != "" {
				return true
			}
		case '?':
			if i+1 < len(runes) && unicode.IsSpace(runes[i+1]) && strings.TrimSpace(string(runes[i+1:])) != "" {
				return true
			}
		}
	}
	if idx := strings.Index(s, ". "); idx >= 0 {
		if strings.TrimSpace(s[idx+2:]) != "" {
			return true
		}
	}
	return false
}

func matchesEvaluativeOrPolite(lowerNoTrail string) bool {
	for _, w := range []string{
		"谢谢", "感谢", "好的", "收到", "明白", "了解", "不错", "很好", "太棒了", "没问题",
		"thanks", "thank you", "looks good", "great", "perfect", "awesome", "nice",
	} {
		if lowerNoTrail == w {
			return true
		}
		if strings.HasPrefix(lowerNoTrail, w) {
			rest := strings.TrimPrefix(lowerNoTrail, w)
			if rest == "" {
				return true
			}
			firstRune := []rune(rest)[0]
			if unicode.IsPunct(firstRune) || unicode.IsSpace(firstRune) || unicode.IsSymbol(firstRune) {
				return true
			}
			// 中文礼貌词常直接连写（如“谢谢你的分析”）
			if len(w) != len([]rune(w)) {
				return true
			}
		}
	}
	return false
}

// ===== 有界缓存（Valkey 30m TTL + 单机有界内存回退） =====

type promptSuggestionCacheEntry struct {
	ev        AgentPromptSuggestionEvent
	expiresAt time.Time
	seq       uint64
}

type promptSuggestionOrderItem struct {
	key string
	seq uint64
}

type promptSuggestionCache struct {
	mu         sync.Mutex
	mem        map[string]promptSuggestionCacheEntry
	order      []promptSuggestionOrderItem
	nextSeq    uint64
	dedup      map[string]struct{}
	dedupOrder []string
}

func promptSuggestionMemKey(sessionID, userID string) string {
	return strings.TrimSpace(sessionID) + "\x00" + strings.TrimSpace(userID)
}

func (c *promptSuggestionCache) claim(sessionID, turnID string) bool {
	if c == nil {
		return false
	}
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if sid == "" || tid == "" {
		return false
	}
	key := sid + "\x00" + tid
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dedup == nil {
		c.dedup = make(map[string]struct{})
	}
	if _, exists := c.dedup[key]; exists {
		return false
	}
	if len(c.dedupOrder) >= promptSuggestionDedupCap {
		oldest := c.dedupOrder[0]
		c.dedupOrder = c.dedupOrder[1:]
		delete(c.dedup, oldest)
	}
	c.dedupOrder = append(c.dedupOrder, key)
	c.dedup[key] = struct{}{}
	return true
}

func (c *promptSuggestionCache) setMem(sessionID, userID string, ev AgentPromptSuggestionEvent, now time.Time) {
	key := promptSuggestionMemKey(sessionID, userID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.mem == nil {
		c.mem = make(map[string]promptSuggestionCacheEntry)
	}
	if _, exists := c.mem[key]; !exists {
		for len(c.mem) >= promptSuggestionMemCap && len(c.order) > 0 {
			oldest := c.order[0]
			c.order = c.order[1:]
			if cur, ok := c.mem[oldest.key]; ok && cur.seq == oldest.seq {
				delete(c.mem, oldest.key)
			}
		}
	}
	c.nextSeq++
	seq := c.nextSeq
	c.mem[key] = promptSuggestionCacheEntry{
		ev:        ev,
		expiresAt: now.Add(promptSuggestionCacheTTL),
		seq:       seq,
	}
	c.order = append(c.order, promptSuggestionOrderItem{key: key, seq: seq})
	if len(c.order) > promptSuggestionMemCap*4 {
		compacted := make([]promptSuggestionOrderItem, 0, len(c.mem))
		for _, item := range c.order {
			if cur, ok := c.mem[item.key]; ok && cur.seq == item.seq {
				compacted = append(compacted, item)
			}
		}
		c.order = compacted
	}
}

func (c *promptSuggestionCache) getMem(sessionID, userID string, now time.Time) *AgentPromptSuggestionEvent {
	key := promptSuggestionMemKey(sessionID, userID)
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.mem[key]
	if !ok {
		return nil
	}
	if !entry.expiresAt.After(now) {
		delete(c.mem, key)
		return nil
	}
	cp := entry.ev
	return &cp
}

func (c *promptSuggestionCache) deleteMem(sessionID, userID string) {
	key := promptSuggestionMemKey(sessionID, userID)
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.mem, key)
}

func promptSuggestionRedisClient() redis.UniversalClient {
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
		return rt.Redis.Client()
	}
	return nil
}

// ClearPromptSuggestion 清理指定用户在该会话下的上一条智能输入建议（新回合开始时调用）。
func (s *AgentService) ClearPromptSuggestion(ctx context.Context, sessionID, userID string) {
	if s == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	uid := strings.TrimSpace(userID)
	if sid == "" || uid == "" || strings.HasPrefix(uid, "system:") {
		return
	}
	s.promptSuggestions.deleteMem(sid, uid)
	if rc := promptSuggestionRedisClient(); rc != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_ = rc.Del(rctx, store.RedisKeyAgentPromptSuggestion(sid, uid)).Err()
		cancel()
	}
}

func (s *AgentService) setPromptSuggestion(ctx context.Context, userID string, ev AgentPromptSuggestionEvent) {
	if s == nil {
		return
	}
	sid := strings.TrimSpace(ev.SessionID)
	uid := strings.TrimSpace(userID)
	if sid == "" || uid == "" || strings.HasPrefix(uid, "system:") || strings.TrimSpace(ev.Suggestion) == "" {
		return
	}
	now := time.Now()
	if rc := promptSuggestionRedisClient(); rc != nil {
		raw, err := json.Marshal(ev)
		if err == nil {
			if ctx == nil {
				ctx = context.Background()
			}
			rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			rerr := rc.Set(rctx, store.RedisKeyAgentPromptSuggestion(sid, uid), string(raw), promptSuggestionCacheTTL).Err()
			cancel()
			if rerr == nil {
				s.promptSuggestions.setMem(sid, uid, ev, now)
				return
			}
			logger.Warn("写入智能建议 Valkey 失败，回退进程内存: " + rerr.Error())
		}
	}
	s.promptSuggestions.setMem(sid, uid, ev, now)
}

// GetPromptSuggestionForUser 读取指定用户在该会话下的当前智能输入建议（严格按 userID 隔离）。
func (s *AgentService) GetPromptSuggestionForUser(ctx context.Context, sessionID, userID string) *AgentPromptSuggestionEvent {
	if s == nil {
		return nil
	}
	sid := strings.TrimSpace(sessionID)
	uid := strings.TrimSpace(userID)
	if sid == "" || uid == "" || strings.HasPrefix(uid, "system:") {
		return nil
	}
	if rc := promptSuggestionRedisClient(); rc != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		raw, err := rc.Get(rctx, store.RedisKeyAgentPromptSuggestion(sid, uid)).Result()
		cancel()
		if err == nil {
			var ev AgentPromptSuggestionEvent
			if json.Unmarshal([]byte(raw), &ev) == nil && strings.TrimSpace(ev.Suggestion) != "" {
				return &ev
			}
			return nil
		}
		if errors.Is(err, redis.Nil) {
			return nil
		}
	}
	return s.promptSuggestions.getMem(sid, uid, time.Now())
}

func isPromptSuggestionTurnStale(s *AgentService, sid, tid string) bool {
	if s.Sessions != nil && s.Sessions.Get(sid) == nil {
		return true
	}
	broker := s.Broker
	if broker == nil {
		broker = Turns
	}
	if broker != nil {
		if activeTID := broker.ActiveTurnID(sid); activeTID != "" && activeTID != tid {
			return true
		}
		if latest := broker.Get(sid); latest != nil {
			if latestTID := strings.TrimSpace(latest.TurnID()); latestTID != "" && latestTID != tid {
				return true
			}
		}
	}
	return false
}

// generatePostTurnPromptSuggestionAsync 回合结束后异步生成单条输入建议；满足 skip 门禁或过期回合时静默丢弃。
func (s *AgentService) generatePostTurnPromptSuggestionAsync(
	digest promptSuggestionTurnDigest,
	mainCreds, subCreds *AgentCredentials,
	subagentEnabled bool,
) {
	if s == nil || s.promptSuggester == nil || digest.SessionSnapshot == nil {
		return
	}
	uid := strings.TrimSpace(digest.UserID)
	sid := strings.TrimSpace(digest.SessionID)
	tid := strings.TrimSpace(digest.TurnID)
	if uid == "" || strings.HasPrefix(uid, "system:") || sid == "" || tid == "" {
		return
	}
	cleanUser := strings.TrimSpace(stripAttachmentNote(digest.UserMessage))
	if cleanUser == "" || isTrivialGreeting(collapseWhitespace(cleanUser)) {
		return
	}
	trimmedReply := strings.TrimSpace(digest.AssistantReply)
	if trimmedReply == "" {
		return
	}
	if len(digest.Tools) == 0 && len([]rune(trimmedReply)) < 30 {
		return
	}
	if !s.promptSuggestions.claim(sid, tid) {
		return
	}

	effSub := subCreds
	if !subagentEnabled {
		effSub = nil
	}
	credsList := resolvePromptSuggestionCreds(s, digest.SessionSnapshot, uid, mainCreds, effSub)
	if len(credsList) == 0 {
		return
	}

	overallCtx, overallCancel := context.WithTimeout(context.Background(), promptSuggestionOverallTimeout)
	defer overallCancel()
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-StreamShutdownChan():
			overallCancel()
		case <-overallCtx.Done():
		case <-stopWatch:
		}
	}()

	var suggestion string
	for i, creds := range credsList {
		if i >= promptSuggestionMaxAttempts || overallCtx.Err() != nil || isPromptSuggestionTurnStale(s, sid, tid) {
			return
		}
		reqCtx, cancel := context.WithTimeout(overallCtx, promptSuggestionHTTPTimeout)
		got, err := s.promptSuggester(reqCtx, creds, digest)
		cancel()
		if err == nil {
			// 模型正常返回（含显式静默 ""）时不再向后备供应商降级，仅执行一次清洗
			suggestion = sanitizePromptSuggestion(got, digest)
			break
		}
	}
	if suggestion == "" || overallCtx.Err() != nil || isPromptSuggestionTurnStale(s, sid, tid) {
		return
	}

	ev := AgentPromptSuggestionEvent{
		SessionID:  sid,
		TurnID:     tid,
		Suggestion: suggestion,
	}
	s.setPromptSuggestion(overallCtx, uid, ev)
	if s.UserEvents != nil {
		s.UserEvents.PublishPromptSuggestion(overallCtx, uid, ev)
	}
}
