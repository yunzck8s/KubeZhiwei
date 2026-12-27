package service

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// UnifiedParsedQuery 统一日志查询 DSL 解析结果（覆盖 K8s/中间件双源、@属性与布尔关键词 AST）。
type UnifiedParsedQuery struct {
	Raw             string
	Facets          map[string][]string
	ExcludedFacets  map[string][]string
	Attrs           map[string][]string
	ExcludedAttrs   map[string][]string
	KeywordExpr     *KeywordExprNode
	Excludes        []string
	ExcludedRegexes []string
}

var canonicalFacetAliases = map[string]string{
	"source": "source", "status": "status", "level": "status",
	"service": "service", "app": "service", "mw_app": "service",
	"host": "host", "node": "host", "ns": "ns", "namespace": "ns",
	"pod": "pod", "container": "container", "stream": "stream",
	"log_type": "log_type", "instance": "instance", "file": "file",
	"trace_id": "trace_id", "traceid": "trace_id",
}

func normalizeFacetValue(canonKey, val string) string {
	if canonKey == "source" {
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "k8s", "kubernetes":
			return LogSourceKubernetes
		case "mw", "middleware":
			return LogSourceMiddleware
		}
		return strings.ToLower(strings.TrimSpace(val))
	}
	if canonKey == "status" {
		if mapped := mapLevelString(val); mapped != "" {
			return mapped
		}
		return strings.ToLower(strings.TrimSpace(val))
	}
	return val
}

// ParseUnifiedLogDSL 解析 Datadog 风格统一查询串并合并可选的额外 KeywordExpr 与 Excludes。
func ParseUnifiedLogDSL(q string, extraExpr *KeywordExprNode, extraExcludes []string) (*UnifiedParsedQuery, error) {
	parsed := &UnifiedParsedQuery{
		Raw: q, Facets: map[string][]string{}, ExcludedFacets: map[string][]string{},
		Attrs: map[string][]string{}, ExcludedAttrs: map[string][]string{}, Excludes: []string{},
	}
	var mainExpr *KeywordExprNode
	if strings.TrimSpace(q) != "" {
		tokens, err := tokenizeUnifiedDSL(q)
		if err != nil {
			return nil, err
		}
		root, err := (&dslParser{tokens: tokens}).parse()
		if err != nil {
			return nil, err
		}
		if root != nil {
			if mainExpr, err = lowerDSLRoot(root, false, parsed); err != nil {
				return nil, err
			}
		}
	}
	normExtra, err := NormalizeKeywordExpr(extraExpr)
	if err != nil {
		return nil, err
	}
	if mainExpr != nil && normExtra != nil {
		mainExpr = &KeywordExprNode{Type: "group", Op: "and", Children: []KeywordExprNode{*mainExpr, *normExtra}}
	} else if mainExpr == nil {
		mainExpr = normExtra
	}
	if mainExpr != nil {
		if parsed.KeywordExpr, err = NormalizeKeywordExpr(mainExpr); err != nil {
			return nil, err
		}
	}
	if len(extraExcludes) > 0 || len(parsed.Excludes) > 0 {
		parsed.Excludes = normalizeExcludeList(append(append([]string(nil), parsed.Excludes...), extraExcludes...), "")
	}
	return parsed, nil
}

// IncludesKubernetes 判断当前查询是否允许命中 Kubernetes 容器日志流。
func (q *UnifiedParsedQuery) IncludesKubernetes() bool {
	if q == nil {
		return true
	}
	if srcs := q.Facets["source"]; len(srcs) > 0 && !slices.Contains(srcs, LogSourceKubernetes) {
		return false
	}
	return !slices.Contains(q.ExcludedFacets["source"], LogSourceKubernetes) &&
		len(q.Facets["log_type"]) == 0 && len(q.Facets["file"]) == 0
}

// IncludesMiddleware 判断当前查询是否允许命中宿主机二进制中间件日志流。
func (q *UnifiedParsedQuery) IncludesMiddleware() bool {
	// 本版本只提供 Kubernetes 日志来源。
	return false
}

const (
	dslTokLParen = iota
	dslTokRParen
	dslTokAnd
	dslTokOr
	dslTokNot
	dslTokFacet
	dslTokTerm
)

type dslToken struct {
	kind   int
	key    string
	isAttr bool
	values []string
	term   KeywordExprNode
}

type dslLexer struct {
	s string
	i int
}

func isDSLWS(b byte) bool    { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }
func isDSLDelim(b byte) bool { return isDSLWS(b) || b == '(' || b == ')' || b == '&' || b == '|' }
func (l *dslLexer) skipWS() {
	for l.i < len(l.s) && isDSLWS(l.s[l.i]) {
		l.i++
	}
}

func tokenizeUnifiedDSL(input string) ([]dslToken, error) {
	l := &dslLexer{s: input}
	var tokens []dslToken
	for l.i < len(input) {
		l.skipWS()
		if l.i >= len(input) {
			break
		}
		var tok dslToken
		var err error
		switch ch := input[l.i]; {
		case ch == '(':
			tok, l.i = dslToken{kind: dslTokLParen}, l.i+1
		case ch == ')':
			tok, l.i = dslToken{kind: dslTokRParen}, l.i+1
		case ch == '&' || ch == '|':
			k := map[byte]int{'&': dslTokAnd, '|': dslTokOr}[ch]
			l.i++
			if l.i < len(input) && input[l.i] == ch {
				l.i++
			}
			tok = dslToken{kind: k}
		case ch == '-' && l.i+1 < len(input) && !isDSLWS(input[l.i+1]) && input[l.i+1] != ')':
			tok, l.i = dslToken{kind: dslTokNot}, l.i+1
		case ch == '/':
			tok, err = l.readRegexToken()
		case ch == '"' || ch == '\'':
			tok, err = l.readQuotedTerm(ch, MatchPhrase, false)
		case ch == '~' && l.i+1 < len(input) && (input[l.i+1] == '"' || input[l.i+1] == '\''):
			l.i++
			tok, err = l.readQuotedTerm(input[l.i], MatchContains, false)
		default:
			tok, err = l.readWordOrFacet()
		}
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, tok)
	}
	return tokens, nil
}

func (l *dslLexer) readQuoted(quote byte) (string, error) {
	l.i++
	var sb strings.Builder
	for l.i < len(l.s) {
		ch := l.s[l.i]
		if ch == '\\' && l.i+1 < len(l.s) && (l.s[l.i+1] == quote || l.s[l.i+1] == '\\') {
			sb.WriteByte(l.s[l.i+1])
			l.i += 2
		} else if ch == quote {
			l.i++
			return sb.String(), nil
		} else {
			sb.WriteByte(ch)
			l.i++
		}
	}
	return "", newKeywordValidationErrorf("引号 %c 未闭合", quote)
}

func (l *dslLexer) readQuotedTerm(quote byte, mode KeywordMatchMode, forceCS bool) (dslToken, error) {
	val, err := l.readQuoted(quote)
	if err != nil {
		return dslToken{}, err
	}
	cs := forceCS
	if !cs && l.i < len(l.s) && l.s[l.i] == 'c' && (l.i+1 >= len(l.s) || isDSLDelim(l.s[l.i+1])) {
		cs, l.i = true, l.i+1
	}
	if l.i < len(l.s) && !isDSLDelim(l.s[l.i]) {
		return dslToken{}, newKeywordValidationErrorf("引号词项后存在多余字符 %q", l.s[l.i])
	}
	if val == "" {
		return dslToken{}, newKeywordValidationErrorf("空引号词项无效")
	}
	return dslToken{kind: dslTokTerm, term: KeywordExprNode{Type: "term", Value: val, MatchMode: mode, CaseSensitive: cs}}, nil
}

func (l *dslLexer) readRegexToken() (dslToken, error) {
	l.i++
	var pat, flags strings.Builder
	closed, inClass := false, false
	for l.i < len(l.s) && !closed {
		ch := l.s[l.i]
		if ch == '\\' && l.i+1 < len(l.s) {
			if l.s[l.i+1] == '/' {
				pat.WriteByte('/')
			} else {
				pat.WriteString(l.s[l.i : l.i+2])
			}
			l.i += 2
			continue
		}
		if ch == '[' {
			inClass = true
		} else if ch == ']' && inClass {
			inClass = false
		} else if ch == '/' && !inClass {
			closed, l.i = true, l.i+1
			break
		}
		pat.WriteByte(ch)
		l.i++
	}
	if !closed || pat.Len() == 0 {
		return dslToken{}, newKeywordValidationErrorf("正则字面量格式无效或缺少闭合斜杠 /")
	}
	cs := true
	for l.i < len(l.s) && !isDSLDelim(l.s[l.i]) {
		switch f := l.s[l.i]; f {
		case 'i':
			cs = false
		case 'm', 's':
			flags.WriteByte(f)
		case 'g':
		default:
			return dslToken{}, newKeywordValidationErrorf("不支持的正则修饰符 %q", f)
		}
		l.i++
	}
	pattern := pat.String()
	if flags.Len() > 0 {
		pattern = "(?" + flags.String() + ":" + pattern + ")"
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return dslToken{}, newKeywordValidationErrorf("无效的正则表达式 %q: %v", pattern, err)
	}
	return dslToken{kind: dslTokTerm, term: KeywordExprNode{Type: "term", Value: pattern, MatchMode: MatchRegex, CaseSensitive: cs}}, nil
}

func (l *dslLexer) readBareAtom(stopComma bool) string {
	start := l.i
	for l.i < len(l.s) && !isDSLDelim(l.s[l.i]) && (!stopComma || l.s[l.i] != ',') {
		l.i++
	}
	return l.s[start:l.i]
}

func (l *dslLexer) readWordOrFacet() (dslToken, error) {
	if strings.HasPrefix(l.s[l.i:], "cs:") {
		l.i += 3
		if l.i >= len(l.s) || isDSLDelim(l.s[l.i]) {
			return dslToken{}, newKeywordValidationErrorf("cs: 后缺少关键词")
		}
		if l.s[l.i] == '~' && l.i+1 < len(l.s) && (l.s[l.i+1] == '"' || l.s[l.i+1] == '\'') {
			l.i++
			return l.readQuotedTerm(l.s[l.i], MatchContains, true)
		}
		if l.s[l.i] == '"' || l.s[l.i] == '\'' {
			return l.readQuotedTerm(l.s[l.i], MatchPhrase, true)
		}
		return dslToken{kind: dslTokTerm, term: KeywordExprNode{Type: "term", Value: l.readBareAtom(false), MatchMode: MatchContains, CaseSensitive: true}}, nil
	}
	start, colon := l.i, -1
	for l.i < len(l.s) && !isDSLDelim(l.s[l.i]) {
		if l.s[l.i] == ':' && colon == -1 {
			colon = l.i
		}
		l.i++
	}
	if colon != -1 {
		rawKey := l.s[start:colon]
		if strings.HasPrefix(rawKey, "@") {
			attr := strings.TrimSpace(rawKey[1:])
			if attr == "" {
				return dslToken{}, newKeywordValidationErrorf("自定义属性筛选键名不能为空")
			}
			l.i = colon + 1
			vals, err := l.readFacetValues("@" + attr)
			return dslToken{kind: dslTokFacet, key: attr, isAttr: true, values: vals}, err
		}
		if canon, ok := canonicalFacetAliases[strings.ToLower(rawKey)]; ok && colon+1 < len(l.s) && !isDSLWS(l.s[colon+1]) && l.s[colon+1] != ')' {
			l.i = colon + 1
			vals, err := l.readFacetValues(rawKey)
			for i, v := range vals {
				vals[i] = normalizeFacetValue(canon, v)
			}
			return dslToken{kind: dslTokFacet, key: canon, values: vals}, err
		}
	}
	switch word := l.s[start:l.i]; word {
	case "AND":
		return dslToken{kind: dslTokAnd}, nil
	case "OR":
		return dslToken{kind: dslTokOr}, nil
	case "NOT":
		return dslToken{kind: dslTokNot}, nil
	default:
		return dslToken{kind: dslTokTerm, term: KeywordExprNode{Type: "term", Value: word, MatchMode: MatchContains}}, nil
	}
}

func (l *dslLexer) readFacetValues(label string) ([]string, error) {
	if l.i >= len(l.s) || isDSLWS(l.s[l.i]) {
		return nil, newKeywordValidationErrorf("筛选条件 %s: 缺少取值", label)
	}
	readAtom := func() (string, error) {
		if l.i < len(l.s) && (l.s[l.i] == '"' || l.s[l.i] == '\'') {
			v, err := l.readQuoted(l.s[l.i])
			if err == nil && v == "" {
				err = newKeywordValidationErrorf("筛选条件 %s 取值不能为空", label)
			}
			return v, err
		}
		if v := l.readBareAtom(true); v != "" {
			return v, nil
		}
		return "", newKeywordValidationErrorf("筛选条件 %s: 缺少取值", label)
	}
	if l.s[l.i] != '(' {
		v, err := readAtom()
		return []string{v}, err
	}
	l.i++
	var vals []string
	expectVal := true
	for l.i < len(l.s) {
		l.skipWS()
		if l.i >= len(l.s) {
			break
		}
		if l.s[l.i] == ')' {
			l.i++
			if len(vals) == 0 || expectVal {
				return nil, newKeywordValidationErrorf("筛选条件 %s:(...) 语法无效", label)
			}
			return vals, nil
		}
		if !expectVal {
			rest := l.s[l.i:]
			switch {
			case (strings.HasPrefix(rest, "OR") && (len(rest) == 2 || isDSLDelim(rest[2]))) || strings.HasPrefix(rest, "||"):
				l.i, expectVal = l.i+2, true
				continue
			case strings.HasPrefix(rest, "AND") && (len(rest) == 3 || isDSLDelim(rest[3])):
				return nil, newKeywordValidationErrorf("筛选条件 %s:(...) 内部仅支持 OR 组合", label)
			case l.s[l.i] == ',':
				l.i, expectVal = l.i+1, true
				continue
			}
		}
		v, err := readAtom()
		if err != nil {
			return nil, err
		}
		vals, expectVal = append(vals, v), false
	}
	return nil, newKeywordValidationErrorf("筛选条件 %s:(...) 括号未闭合", label)
}

type dslASTNode struct {
	kind     int // 0=facet, 1=term, 2=not, 3=group
	key      string
	isAttr   bool
	values   []string
	term     KeywordExprNode
	op       string
	children []*dslASTNode
}

type dslParser struct {
	tokens []dslToken
	pos    int
}

func (p *dslParser) peek() (dslToken, bool) {
	if p.pos >= len(p.tokens) {
		return dslToken{}, false
	}
	return p.tokens[p.pos], true
}

func (p *dslParser) parse() (*dslASTNode, error) {
	if len(p.tokens) == 0 {
		return nil, nil
	}
	node, err := p.parseBinary("or")
	if err != nil {
		return nil, err
	}
	if tok, ok := p.peek(); ok {
		if tok.kind == dslTokRParen {
			return nil, newKeywordValidationErrorf("存在多余的右括号 )")
		}
		return nil, newKeywordValidationErrorf("表达式末尾存在无法解析的符号")
	}
	return node, nil
}

func (p *dslParser) parseBinary(op string) (*dslASTNode, error) {
	next := p.parseUnary
	if op == "or" {
		next = func() (*dslASTNode, error) { return p.parseBinary("and") }
	}
	left, err := next()
	if err != nil {
		return nil, err
	}
	ch := []*dslASTNode{left}
	for tok, ok := p.peek(); ok; tok, ok = p.peek() {
		if (op == "or" && tok.kind != dslTokOr) || (op == "and" && (tok.kind == dslTokRParen || tok.kind == dslTokOr)) {
			break
		}
		if (op == "or" && tok.kind == dslTokOr) || (op == "and" && tok.kind == dslTokAnd) {
			p.pos++
		}
		r, err := next()
		if err != nil {
			return nil, err
		}
		ch = append(ch, r)
	}
	if len(ch) == 1 {
		return ch[0], nil
	}
	return &dslASTNode{kind: 3, op: op, children: ch}, nil
}

func (p *dslParser) parseUnary() (*dslASTNode, error) {
	tok, ok := p.peek()
	if !ok {
		return nil, newKeywordValidationErrorf("表达式不完整，缺少操作数")
	}
	p.pos++
	switch tok.kind {
	case dslTokNot:
		ch, err := p.parseUnary()
		return &dslASTNode{kind: 2, children: []*dslASTNode{ch}}, err
	case dslTokLParen:
		inner, err := p.parseBinary("or")
		if err != nil {
			return nil, err
		}
		if cl, ok := p.peek(); !ok || cl.kind != dslTokRParen {
			return nil, newKeywordValidationErrorf("括号 ( 未闭合")
		}
		p.pos++
		return inner, nil
	case dslTokFacet:
		return &dslASTNode{kind: 0, key: tok.key, isAttr: tok.isAttr, values: tok.values}, nil
	case dslTokTerm:
		return &dslASTNode{kind: 1, term: tok.term}, nil
	default:
		return nil, newKeywordValidationErrorf("括号或逻辑运算符附近语法无效")
	}
}

func appendUniqueValues(dst map[string][]string, key string, vals []string) {
	for _, v := range vals {
		if v != "" && !slices.Contains(dst[key], v) {
			dst[key] = append(dst[key], v)
		}
	}
}

func lowerDSLRoot(n *dslASTNode, neg bool, out *UnifiedParsedQuery) (*KeywordExprNode, error) {
	switch n.kind {
	case 2:
		return lowerDSLRoot(n.children[0], !neg, out)
	case 0:
		target := map[[2]bool]map[string][]string{
			{false, false}: out.Facets, {false, true}: out.ExcludedFacets,
			{true, false}: out.Attrs, {true, true}: out.ExcludedAttrs,
		}[[2]bool{n.isAttr, neg}]
		appendUniqueValues(target, n.key, n.values)
		return nil, nil
	case 1:
		if utf8.RuneCountInString(n.term.Value) > maxKeywordTermLen {
			return nil, newKeywordValidationErrorf("单个关键词长度超过上限 (%d 字符)", maxKeywordTermLen)
		}
		if neg {
			if n.term.MatchMode == MatchRegex {
				out.ExcludedRegexes = append(out.ExcludedRegexes, wrapScopedRegex(n.term.Value, n.term.CaseSensitive))
			} else {
				out.Excludes = append(out.Excludes, n.term.Value)
			}
			return nil, nil
		}
		cp := n.term
		return &cp, nil
	default:
		op := n.op
		if neg {
			if op == "and" {
				op = "or"
			} else {
				op = "and"
			}
		}
		if op == "or" && !neg {
			if ok, isAttr, key, vals := trySameFacetOr(n.children); ok {
				if isAttr {
					appendUniqueValues(out.Attrs, key, vals)
				} else {
					appendUniqueValues(out.Facets, key, vals)
				}
				return nil, nil
			}
		}
		kw := make([]KeywordExprNode, 0, len(n.children))
		for _, ch := range n.children {
			dst := out
			if op == "or" {
				dst = &UnifiedParsedQuery{Facets: map[string][]string{}, ExcludedFacets: map[string][]string{}, Attrs: map[string][]string{}, ExcludedAttrs: map[string][]string{}}
			}
			sub, err := lowerDSLRoot(ch, neg, dst)
			if err != nil {
				return nil, err
			}
			if op == "or" && len(dst.Facets)+len(dst.ExcludedFacets)+len(dst.Attrs)+len(dst.ExcludedAttrs)+len(dst.Excludes)+len(dst.ExcludedRegexes) > 0 {
				return nil, newKeywordValidationErrorf("OR 组内仅支持关键词组合或同一字段多值（如 key:(v1 OR v2)）")
			}
			if sub != nil {
				kw = append(kw, *sub)
			}
		}
		if len(kw) == 0 {
			return nil, nil
		}
		if len(kw) == 1 {
			return &kw[0], nil
		}
		return &KeywordExprNode{Type: "group", Op: op, Children: kw}, nil
	}
}

func trySameFacetOr(children []*dslASTNode) (ok bool, isAttr bool, key string, vals []string) {
	for i, ch := range children {
		var sa bool
		var sk string
		var sv []string
		if ch.kind == 3 && ch.op == "or" {
			var subOK bool
			if subOK, sa, sk, sv = trySameFacetOr(ch.children); !subOK {
				return false, false, "", nil
			}
		} else if ch.kind == 0 {
			sa, sk, sv = ch.isAttr, ch.key, ch.values
		} else {
			return false, false, "", nil
		}
		if i == 0 {
			isAttr, key = sa, sk
		} else if sa != isAttr || sk != key {
			return false, false, "", nil
		}
		vals = append(vals, sv...)
	}
	return len(vals) > 0, isAttr, key, vals
}


// IncludesExplicitMiddlewareFilter 判断解析结果是否显式包含中间件日志源或中间件专属筛选条件。
func (q *UnifiedParsedQuery) IncludesExplicitMiddlewareFilter() bool {
	if q == nil {
		return false
	}
	for _, s := range q.Facets["source"] {
		low := strings.ToLower(strings.TrimSpace(s))
		if low == "mw" || low == "middleware" {
			return true
		}
	}
	for _, key := range []string{"log_type", "file"} {
		if len(q.Facets[key]) > 0 {
			return true
		}
	}
	return q.IncludesMiddleware() && !q.IncludesKubernetes()
}

func quoteLogDSLFacetValue(v string) string {
	escaped := strings.ReplaceAll(v, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

// BuildScopedLogDSL 将原始查询用括号保护后叠加允许命名空间与排除中间件数据源约束。
func BuildScopedLogDSL(rawQuery string, allowedNS []string, injectNS, excludeMiddleware bool) string {
	clauses := make([]string, 0, 2)
	if injectNS && len(allowedNS) > 0 {
		if len(allowedNS) == 1 {
			clauses = append(clauses, "ns:"+quoteLogDSLFacetValue(allowedNS[0]))
		} else {
			parts := make([]string, 0, len(allowedNS))
			for _, ns := range allowedNS {
				parts = append(parts, quoteLogDSLFacetValue(ns))
			}
			clauses = append(clauses, "ns:("+strings.Join(parts, " OR ")+")")
		}
	}
	if excludeMiddleware {
		clauses = append(clauses, "-source:mw")
	}
	if len(clauses) == 0 {
		return rawQuery
	}
	trimmed := strings.TrimSpace(rawQuery)
	if trimmed == "" {
		return strings.Join(clauses, " ")
	}
	return "(" + trimmed + ") " + strings.Join(clauses, " ")
}
