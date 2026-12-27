package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// KeywordMatchMode 单个关键词节点的匹配模式
type KeywordMatchMode string

const (
	MatchContains KeywordMatchMode = "contains" // 默认：子串包含
	MatchPhrase   KeywordMatchMode = "phrase"   // 精确词组/短语
	MatchRegex    KeywordMatchMode = "regex"    // RE2 正则表达式
)

const (
	maxKeywordASTDepth = 16
	maxKeywordASTTerms = 64
	maxKeywordTermLen  = 512
	maxCNFClauses      = 32
)

// KeywordExprNode 前后端同构的日志关键词布尔表达式 AST 节点。
// 兼容前端 { type: "and"|"or", children } (camelCase matchMode/caseSensitive)
// 与后端内部 { type: "group", op: "and"|"or", children } (snake_case match_mode/case_sensitive) 两种表达。
type KeywordExprNode struct {
	Type          string            `json:"type"`                     // "term" | "group" | "and" | "or"
	ID            string            `json:"id,omitempty"`             // 前端胶囊稳定标识
	Op            string            `json:"op,omitempty"`             // "and" | "or"（当 Type="group" 时）
	Value         string            `json:"value,omitempty"`          // 词面值（term 节点）
	MatchMode     KeywordMatchMode  `json:"match_mode,omitempty"`     // "contains" | "phrase" | "regex"
	CaseSensitive bool              `json:"case_sensitive,omitempty"` // 默认 false（忽略大小写）
	Enabled       *bool             `json:"enabled,omitempty"`        // nil 或 true 时生效，false 跳过
	Children      []KeywordExprNode `json:"children,omitempty"`       // 子节点列表（group/and/or 节点）
}

// UnmarshalJSON 同时兼容前端 camelCase / type="and"|"or" 与 Go snake_case / type="group" 契约
func (n *KeywordExprNode) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type               string            `json:"type"`
		ID                 string            `json:"id"`
		Op                 string            `json:"op"`
		Value              string            `json:"value"`
		MatchModeSnake     KeywordMatchMode  `json:"match_mode"`
		MatchModeCamel     KeywordMatchMode  `json:"matchMode"`
		CaseSensitiveSnake *bool             `json:"case_sensitive"`
		CaseSensitiveCamel *bool             `json:"caseSensitive"`
		Enabled            *bool             `json:"enabled"`
		Children           []KeywordExprNode `json:"children"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	mode := raw.MatchModeCamel
	if mode == "" {
		mode = raw.MatchModeSnake
	}
	caseSensitive := false
	if raw.CaseSensitiveCamel != nil {
		caseSensitive = *raw.CaseSensitiveCamel
	} else if raw.CaseSensitiveSnake != nil {
		caseSensitive = *raw.CaseSensitiveSnake
	}
	nodeType := strings.TrimSpace(raw.Type)
	op := strings.TrimSpace(raw.Op)
	lowerType := strings.ToLower(nodeType)
	if (lowerType == "and" || lowerType == "or") && op == "" {
		nodeType = "group"
		op = lowerType
	}
	*n = KeywordExprNode{
		Type:          nodeType,
		ID:            raw.ID,
		Op:            op,
		Value:         raw.Value,
		MatchMode:     mode,
		CaseSensitive: caseSensitive,
		Enabled:       raw.Enabled,
		Children:      raw.Children,
	}
	return nil
}

// KeywordValidationError 关键词表达式校验/编译错误（Controller 层映射为 HTTP 400）
type KeywordValidationError struct {
	Msg string
}

func (e *KeywordValidationError) Error() string {
	return e.Msg
}

func newKeywordValidationErrorf(format string, args ...any) error {
	return &KeywordValidationError{Msg: fmt.Sprintf(format, args...)}
}

// IsKeywordValidationError 判断错误是否为用户输入的关键词语法/复杂度错误
func IsKeywordValidationError(err error) bool {
	var target *KeywordValidationError
	return errors.As(err, &target)
}

// NewKeywordOrTerms 构造忽略大小写子串包含的 OR 组合表达式（供 AI 工具等内部调用）
func NewKeywordOrTerms(terms ...string) *KeywordExprNode {
	children := make([]KeywordExprNode, 0, len(terms))
	for _, t := range terms {
		if t == "" {
			continue
		}
		children = append(children, KeywordExprNode{
			Type:      "term",
			Value:     t,
			MatchMode: MatchContains,
		})
	}
	if len(children) == 0 {
		return nil
	}
	if len(children) == 1 {
		return &children[0]
	}
	return &KeywordExprNode{
		Type:     "group",
		Op:       "or",
		Children: children,
	}
}

// NewKeywordAgentPattern 为 AI MCP query_logs 工具构造双后端一致的关键词表达式：
// 若 pattern 是合法 RE2 正则（如 "ERROR|Exception|OOM"），走忽略大小写正则；否则降级为忽略大小写子串包含。
func NewKeywordAgentPattern(pattern string) *KeywordExprNode {
	trimmed := strings.TrimSpace(pattern)
	if trimmed == "" {
		return nil
	}
	mode := MatchRegex
	if _, err := regexp.Compile(wrapScopedRegex(trimmed, false)); err != nil {
		mode = MatchContains
	}
	return &KeywordExprNode{
		Type:      "term",
		Value:     trimmed,
		MatchMode: mode,
	}
}

// ParseKeywordExprJSON 解析请求参数中的 keyword_expr JSON 字符串并完成合法性校验
func ParseKeywordExprJSON(raw string) (*KeywordExprNode, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var root KeywordExprNode
	if err := json.Unmarshal([]byte(trimmed), &root); err != nil {
		return nil, newKeywordValidationErrorf("keyword_expr JSON 格式无效: %v", err)
	}
	return NormalizeKeywordExpr(&root)
}

// ParseExcludesParam 解析请求中的 excludes 参数（兼容 JSON 字符串数组或重复 query 参数）
func ParseExcludesParam(rawValues []string) ([]string, error) {
	if len(rawValues) == 0 {
		return nil, nil
	}
	var out []string
	for _, raw := range rawValues {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			var arr []string
			if err := json.Unmarshal([]byte(trimmed), &arr); err != nil {
				return nil, newKeywordValidationErrorf("excludes JSON 数组格式无效: %v", err)
			}
			out = append(out, arr...)
		} else {
			out = append(out, raw)
		}
	}
	return normalizeExcludeList(out, ""), nil
}

// NormalizeKeywordExpr 校验 AST 合法性（深度、词条数、枚举值、RE2 正则），并剪除禁用/空词节点、扁平化同级组
func NormalizeKeywordExpr(node *KeywordExprNode) (*KeywordExprNode, error) {
	if node == nil {
		return nil, nil
	}
	termCount := 0
	return normalizeKeywordNode(node, 0, &termCount)
}

func normalizeKeywordNode(node *KeywordExprNode, depth int, termCount *int) (*KeywordExprNode, error) {
	if node == nil {
		return nil, nil
	}
	if depth > maxKeywordASTDepth {
		return nil, newKeywordValidationErrorf("关键词嵌套层级超过上限 (%d)", maxKeywordASTDepth)
	}
	if node.Enabled != nil && !*node.Enabled {
		return nil, nil
	}

	nodeType := strings.ToLower(strings.TrimSpace(node.Type))
	switch nodeType {
	case "term":
		if node.Value == "" {
			return nil, nil
		}
		if utf8.RuneCountInString(node.Value) > maxKeywordTermLen {
			return nil, newKeywordValidationErrorf("单个关键词长度超过上限 (%d 字符)", maxKeywordTermLen)
		}
		*termCount++
		if *termCount > maxKeywordASTTerms {
			return nil, newKeywordValidationErrorf("关键词词条数量超过上限 (%d)", maxKeywordASTTerms)
		}
		mode := node.MatchMode
		if mode == "" {
			mode = MatchContains
		}
		switch mode {
		case MatchContains, MatchPhrase:
		case MatchRegex:
			if _, err := regexp.Compile(node.Value); err != nil {
				return nil, newKeywordValidationErrorf("无效的正则表达式 %q: %v", node.Value, err)
			}
			// 同时校验带作用域包裹后的 RE2 兼容性
			scoped := wrapScopedRegex(node.Value, node.CaseSensitive)
			if _, err := regexp.Compile(scoped); err != nil {
				return nil, newKeywordValidationErrorf("正则表达式 %q 不兼容作用域修饰: %v", node.Value, err)
			}
		default:
			return nil, newKeywordValidationErrorf("不支持的匹配模式: %q", mode)
		}
		return &KeywordExprNode{
			Type:          "term",
			ID:            node.ID,
			Value:         node.Value,
			MatchMode:     mode,
			CaseSensitive: node.CaseSensitive,
		}, nil

	case "group", "and", "or":
		op := strings.ToLower(strings.TrimSpace(node.Op))
		if (nodeType == "and" || nodeType == "or") && op == "" {
			op = nodeType
		}
		if op != "and" && op != "or" {
			return nil, newKeywordValidationErrorf("group 节点 op 必须为 \"and\" 或 \"or\"，当前为 %q", node.Op)
		}
		flatChildren := make([]KeywordExprNode, 0, len(node.Children))
		for i := range node.Children {
			normChild, err := normalizeKeywordNode(&node.Children[i], depth+1, termCount)
			if err != nil {
				return nil, err
			}
			if normChild == nil {
				continue
			}
			// 扁平化相同逻辑运算符的嵌套组
			if normChild.Type == "group" && normChild.Op == op {
				flatChildren = append(flatChildren, normChild.Children...)
			} else {
				flatChildren = append(flatChildren, *normChild)
			}
		}
		if len(flatChildren) == 0 {
			return nil, nil
		}
		if len(flatChildren) == 1 {
			only := flatChildren[0]
			return &only, nil
		}
		return &KeywordExprNode{
			Type:     "group",
			ID:       node.ID,
			Op:       op,
			Children: flatChildren,
		}, nil

	default:
		return nil, newKeywordValidationErrorf("不支持的关键词节点类型: %q", node.Type)
	}
}

func normalizeExcludeList(excludes []string, legacyExclude string) []string {
	seen := make(map[string]struct{}, len(excludes)+1)
	out := make([]string, 0, len(excludes)+1)
	add := func(s string) {
		v := strings.TrimSpace(s)
		if v == "" {
			return
		}
		key := strings.ToLower(v)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, v)
	}
	for _, ex := range excludes {
		add(ex)
	}
	add(legacyExclude)
	return out
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// buildPhraseRegexBody 为 Loki RE2 构建短语匹配正则：仅在首尾为 ASCII 词字符时附加 \b，
// 防止 "[ERROR]" 或中文短语因非词字符边界导致 \b 永不命中。
func buildPhraseRegexBody(v string) string {
	escaped := regexp.QuoteMeta(v)
	if v == "" {
		return escaped
	}
	prefix := ""
	if isASCIIWordByte(v[0]) {
		prefix = `\b`
	}
	suffix := ""
	if isASCIIWordByte(v[len(v)-1]) {
		suffix = `\b`
	}
	return prefix + escaped + suffix
}

func wrapScopedRegex(body string, caseSensitive bool) string {
	if caseSensitive {
		return "(?-i:" + body + ")"
	}
	return "(?i:" + body + ")"
}

func termScopedRegex(t KeywordExprNode) string {
	switch t.MatchMode {
	case MatchPhrase:
		return wrapScopedRegex(buildPhraseRegexBody(t.Value), t.CaseSensitive)
	case MatchRegex:
		return wrapScopedRegex(t.Value, t.CaseSensitive)
	default: // MatchContains
		return wrapScopedRegex(regexp.QuoteMeta(t.Value), t.CaseSensitive)
	}
}

// ===== VictoriaLogs (LogsQL) 编译器 =====

func logsQLNodeCost(n KeywordExprNode) int {
	if n.Type == "term" {
		switch n.MatchMode {
		case MatchPhrase:
			return 0 // 词牌倒排索引，最快
		case MatchContains:
			if n.CaseSensitive {
				return 1 // 原生子串过滤
			}
			return 2
		default:
			return 3 // 通用正则
		}
	}
	return 2
}

func compileLogsQLNode(n KeywordExprNode, isRoot bool) string {
	if n.Type == "term" {
		switch n.MatchMode {
		case MatchPhrase:
			if n.CaseSensitive {
				return strconv.Quote(n.Value)
			}
			return fmt.Sprintf("i(%s)", strconv.Quote(n.Value))
		case MatchRegex:
			return fmt.Sprintf("_msg:~%s", strconv.Quote(wrapScopedRegex(n.Value, n.CaseSensitive)))
		default: // MatchContains
			if n.CaseSensitive {
				return fmt.Sprintf("_msg:*%s*", strconv.Quote(n.Value))
			}
			return fmt.Sprintf("_msg:~%s", strconv.Quote(wrapScopedRegex(regexp.QuoteMeta(n.Value), false)))
		}
	}

	children := make([]KeywordExprNode, len(n.Children))
	copy(children, n.Children)
	if n.Op == "and" {
		// 将短语/原生子串过滤排在正则之前，利用 VictoriaLogs 块级剪枝提前缩小扫描集
		sort.SliceStable(children, func(i, j int) bool {
			return logsQLNodeCost(children[i]) < logsQLNodeCost(children[j])
		})
	}

	parts := make([]string, 0, len(children))
	for _, ch := range children {
		parts = append(parts, compileLogsQLNode(ch, false))
	}
	opStr := " AND "
	if n.Op == "or" {
		opStr = " OR "
	}
	joined := strings.Join(parts, opStr)
	if isRoot && n.Op == "and" {
		return joined
	}
	return "(" + joined + ")"
}

// CompileLogsQLFilter 将布尔关键词 AST 与排除词列表编译为追加在流选择器之后的 LogsQL 过滤表达式
func CompileLogsQLFilter(expr *KeywordExprNode, excludes []string, legacyKeyword, legacyExclude string) (string, error) {
	norm, err := NormalizeKeywordExpr(expr)
	if err != nil {
		return "", err
	}
	// 纯旧版参数兜底：保持与存量行为 100% 兼容
	if expr == nil && len(excludes) == 0 {
		var legacyParts []string
		if kw := strings.TrimSpace(legacyKeyword); kw != "" {
			legacyParts = append(legacyParts, strconv.Quote(kw))
		}
		if ex := strings.TrimSpace(legacyExclude); ex != "" {
			legacyParts = append(legacyParts, "-"+strconv.Quote(ex))
		}
		return strings.Join(legacyParts, " "), nil
	}

	var fragments []string
	if norm != nil {
		fragments = append(fragments, compileLogsQLNode(*norm, true))
	} else if kw := strings.TrimSpace(legacyKeyword); kw != "" {
		fragments = append(fragments, fmt.Sprintf("_msg:~%s", strconv.Quote(wrapScopedRegex(regexp.QuoteMeta(kw), false))))
	}

	normExcludes := normalizeExcludeList(excludes, legacyExclude)
	if len(normExcludes) == 1 {
		pat := wrapScopedRegex(regexp.QuoteMeta(normExcludes[0]), false)
		fragments = append(fragments, fmt.Sprintf("NOT _msg:~%s", strconv.Quote(pat)))
	} else if len(normExcludes) > 1 {
		exParts := make([]string, 0, len(normExcludes))
		for _, ex := range normExcludes {
			pat := wrapScopedRegex(regexp.QuoteMeta(ex), false)
			exParts = append(exParts, fmt.Sprintf("_msg:~%s", strconv.Quote(pat)))
		}
		fragments = append(fragments, "NOT ("+strings.Join(exParts, " OR ")+")")
	}

	return strings.Join(fragments, " "), nil
}

// ===== Grafana Loki (LogQL RE2) 编译器 =====

// exprToCNF 将已归一化的正布尔树转为合取范式（AND of OR-clauses），超限时立即中止防止组合爆炸
func exprToCNF(n KeywordExprNode) ([][]KeywordExprNode, error) {
	if n.Type == "term" {
		return [][]KeywordExprNode{{n}}, nil
	}
	if n.Op == "and" {
		var all [][]KeywordExprNode
		for _, ch := range n.Children {
			sub, err := exprToCNF(ch)
			if err != nil {
				return nil, err
			}
			if len(all)+len(sub) > maxCNFClauses {
				return nil, newKeywordValidationErrorf("布尔表达式展开后超过 %d 个过滤阶段上限，请简化嵌套条件", maxCNFClauses)
			}
			all = append(all, sub...)
		}
		return all, nil
	}

	// Op == "or"：笛卡尔分配律 (A1 ∧ A2) ∨ (B1 ∧ B2) = (A1∨B1) ∧ (A1∨B2) ∧ (A2∨B1) ∧ (A2∨B2)
	acc, err := exprToCNF(n.Children[0])
	if err != nil {
		return nil, err
	}
	for i := 1; i < len(n.Children); i++ {
		right, err := exprToCNF(n.Children[i])
		if err != nil {
			return nil, err
		}
		if len(acc)*len(right) > maxCNFClauses {
			return nil, newKeywordValidationErrorf("布尔表达式展开后超过 %d 个过滤阶段上限，请简化嵌套条件", maxCNFClauses)
		}
		next := make([][]KeywordExprNode, 0, len(acc)*len(right))
		for _, ca := range acc {
			for _, cb := range right {
				merged := make([]KeywordExprNode, 0, len(ca)+len(cb))
				merged = append(merged, ca...)
				merged = append(merged, cb...)
				next = append(next, merged)
			}
		}
		acc = next
	}
	return acc, nil
}

// CompileLogQLPipeline 将布尔关键词 AST 与排除词列表编译为追加在 `{...}` 之后的 LogQL 管道阶段字符串
func CompileLogQLPipeline(expr *KeywordExprNode, excludes []string, legacyKeyword, legacyExclude string) (string, error) {
	norm, err := NormalizeKeywordExpr(expr)
	if err != nil {
		return "", err
	}
	// 纯旧版参数兜底：保持与存量行为 100% 兼容
	if expr == nil && len(excludes) == 0 {
		var sb strings.Builder
		if kw := strings.TrimSpace(legacyKeyword); kw != "" {
			sb.WriteString(fmt.Sprintf(` |~ %s`, strconv.Quote(kw)))
		}
		if ex := strings.TrimSpace(legacyExclude); ex != "" {
			sb.WriteString(fmt.Sprintf(` != %s`, strconv.Quote(ex)))
		}
		return sb.String(), nil
	}

	var stages []string
	if norm != nil {
		clauses, err := exprToCNF(*norm)
		if err != nil {
			return "", err
		}
		for _, clause := range clauses {
			if len(clause) == 1 {
				t := clause[0]
				if t.MatchMode == MatchContains && t.CaseSensitive {
					stages = append(stages, fmt.Sprintf(`|= %s`, strconv.Quote(t.Value)))
				} else {
					stages = append(stages, fmt.Sprintf(`|~ %s`, strconv.Quote(termScopedRegex(t))))
				}
				continue
			}
			seen := make(map[string]struct{}, len(clause))
			branches := make([]string, 0, len(clause))
			for _, t := range clause {
				pat := termScopedRegex(t)
				if _, ok := seen[pat]; ok {
					continue
				}
				seen[pat] = struct{}{}
				branches = append(branches, pat)
			}
			if len(branches) == 1 {
				stages = append(stages, fmt.Sprintf(`|~ %s`, strconv.Quote(branches[0])))
			} else if len(branches) > 1 {
				stages = append(stages, fmt.Sprintf(`|~ %s`, strconv.Quote("(?:"+strings.Join(branches, "|")+")")))
			}
		}
	} else if kw := strings.TrimSpace(legacyKeyword); kw != "" {
		stages = append(stages, fmt.Sprintf(`|~ %s`, strconv.Quote(wrapScopedRegex(regexp.QuoteMeta(kw), false))))
	}

	normExcludes := normalizeExcludeList(excludes, legacyExclude)
	if len(normExcludes) == 1 {
		pat := wrapScopedRegex(regexp.QuoteMeta(normExcludes[0]), false)
		stages = append(stages, fmt.Sprintf(`!~ %s`, strconv.Quote(pat)))
	} else if len(normExcludes) > 1 {
		branches := make([]string, 0, len(normExcludes))
		for _, ex := range normExcludes {
			branches = append(branches, wrapScopedRegex(regexp.QuoteMeta(ex), false))
		}
		stages = append(stages, fmt.Sprintf(`!~ %s`, strconv.Quote("(?:"+strings.Join(branches, "|")+")")))
	}

	if len(stages) == 0 {
		return "", nil
	}
	return " " + strings.Join(stages, " "), nil
}

// BuildK8sAppPodNameRegex 生成精确匹配某个 K8s 工作负载所属 Pod 名称的 RE2 正则：
// 覆盖同名裸 Pod、StatefulSet (<app>-0)、DaemonSet (<app>-abcde) 与 Deployment/CronJob (<app>-7b8d9f-abcde)，
// 同时避免将前缀相似的其他服务（如 order 与 order-payment-7b8d9f-abcde）误纳入。
func BuildK8sAppPodNameRegex(app string) string {
	escaped := regexp.QuoteMeta(strings.TrimSpace(app))
	return fmt.Sprintf(`^%s($|-([0-9]+|[a-z0-9]{5}|[a-z0-9]{6,10}-[a-z0-9]{5}))$`, escaped)
}
