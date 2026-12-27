package service

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// StackEvalContext 为 stack 条件表达式与参数模板提供受控的只读上下文。
type StackEvalContext struct {
	NodeCount           int
	MasterIP            string
	DefaultStorageClass string
	PullRegistry        string
	ReleaseNamespace    string
	Params              map[string]interface{}
}

// EvalStackTemplateString 解析并替换字符串中的内置上下文与参数占位符（${cluster.*} / ${release.namespace} / ${params.*}）。
// 当整个字符串为单个占位符时保留原始标量类型（如 bool/int/float64），嵌入文本时格式化为字符串；
// 遇到未知命名空间、未知字段或未闭合占位符时返回明确错误。
func EvalStackTemplateString(raw string, ctx StackEvalContext) (interface{}, error) {
	if raw == "" {
		return "", nil
	}
	if !strings.Contains(raw, "${") {
		return raw, nil
	}

	var b strings.Builder
	pos := 0
	singleExpr := false
	var singleVal interface{}
	var singleFound bool

	for pos < len(raw) {
		idx := strings.Index(raw[pos:], "${")
		if idx < 0 {
			b.WriteString(raw[pos:])
			break
		}
		if idx > 0 {
			b.WriteString(raw[pos : pos+idx])
		}
		start := pos + idx
		endRel := strings.IndexByte(raw[start+2:], '}')
		if endRel < 0 {
			return nil, fmt.Errorf("模板表达式存在未闭合的占位符: %q", raw)
		}
		expr := strings.TrimSpace(raw[start+2 : start+2+endRel])
		if strings.Contains(expr, "${") {
			return nil, fmt.Errorf("模板表达式不支持嵌套占位符: %q", raw)
		}
		val, found, err := resolveStackVar(expr, ctx)
		if err != nil {
			return nil, err
		}
		end := start + 2 + endRel + 1
		if start == 0 && end == len(raw) {
			singleExpr = true
			singleVal = val
			singleFound = found
			break
		}
		if found && val != nil {
			b.WriteString(formatStackScalar(val))
		}
		pos = end
	}

	if singleExpr {
		if !singleFound || singleVal == nil {
			return "", nil
		}
		return singleVal, nil
	}
	return b.String(), nil
}

func resolveStackVar(expr string, ctx StackEvalContext) (interface{}, bool, error) {
	if expr == "" {
		return nil, false, fmt.Errorf("模板占位符不能为空 ${}")
	}
	switch expr {
	case "cluster.node_count":
		return ctx.NodeCount, true, nil
	case "cluster.master_ip":
		return ctx.MasterIP, true, nil
	case "cluster.default_storage_class":
		return ctx.DefaultStorageClass, true, nil
	case "cluster.pull_registry":
		return ctx.PullRegistry, true, nil
	case "release.namespace":
		return ctx.ReleaseNamespace, true, nil
	}
	if strings.HasPrefix(expr, "params.") {
		paramName := strings.TrimPrefix(expr, "params.")
		if !isValidStackParamKey(paramName) {
			return nil, false, fmt.Errorf("非法参数占位符 ${%s}", expr)
		}
		if ctx.Params == nil {
			return nil, false, nil
		}
		v, ok := ctx.Params[paramName]
		if !ok || v == nil {
			return nil, false, nil
		}
		return v, true, nil
	}
	return nil, false, fmt.Errorf("未知模板变量 ${%s}", expr)
}

func isValidStackParamKey(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' {
			continue
		}
		return false
	}
	return true
}

func formatStackScalar(v interface{}) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint:
		return strconv.FormatUint(uint64(x), 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

// ApplyStackDottedSet 按点分路径（如 vmcluster.strictAntiAffinity）向目标 map 写入值，
// 沿途自动补齐嵌套 map[string]interface{}，不破坏同级已有键。
func ApplyStackDottedSet(target map[string]interface{}, dottedKey string, val interface{}) {
	if target == nil {
		return
	}
	key := strings.TrimSpace(dottedKey)
	if key == "" {
		return
	}
	parts := strings.Split(key, ".")
	cleanParts := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			cleanParts = append(cleanParts, s)
		}
	}
	if len(cleanParts) == 0 {
		return
	}
	cur := target
	for i := 0; i < len(cleanParts)-1; i++ {
		seg := cleanParts[i]
		next, ok := cur[seg].(map[string]interface{})
		if !ok || next == nil {
			next = map[string]interface{}{}
			cur[seg] = next
		}
		cur = next
	}
	cur[cleanParts[len(cleanParts)-1]] = val
}

// ApplyStackManifestTemplateVars 仅替换清单文本中显式声明的 ${KEY} 变量，保留其余未声明占位符原样不变。
func ApplyStackManifestTemplateVars(manifest string, vars map[string]string) string {
	if manifest == "" || len(vars) == 0 {
		return manifest
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		if strings.TrimSpace(k) != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return manifest
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		pairs = append(pairs, "${"+strings.TrimSpace(k)+"}", vars[k])
	}
	return strings.NewReplacer(pairs...).Replace(manifest)
}

// ---------- 安全布尔表达式求值器（零 Shell / 零 Eval） ----------

type stackTokenKind int

const (
	tokEOF stackTokenKind = iota
	tokLParen
	tokRParen
	tokNot
	tokAnd
	tokOr
	tokCmp
	tokVar
	tokString
	tokNumber
	tokBool
)

type stackToken struct {
	kind stackTokenKind
	text string
	num  float64
	bval bool
}

func tokenizeStackExpr(input string) ([]stackToken, error) {
	var tokens []stackToken
	i := 0
	for i < len(input) {
		ch := input[i]
		if unicode.IsSpace(rune(ch)) {
			i++
			continue
		}
		switch ch {
		case '(':
			tokens = append(tokens, stackToken{kind: tokLParen, text: "("})
			i++
		case ')':
			tokens = append(tokens, stackToken{kind: tokRParen, text: ")"})
			i++
		case '&':
			if i+1 >= len(input) || input[i+1] != '&' {
				return nil, fmt.Errorf("表达式语法错误: 非法字符 '&'")
			}
			tokens = append(tokens, stackToken{kind: tokAnd, text: "&&"})
			i += 2
		case '|':
			if i+1 >= len(input) || input[i+1] != '|' {
				return nil, fmt.Errorf("表达式语法错误: 非法字符 '|'")
			}
			tokens = append(tokens, stackToken{kind: tokOr, text: "||"})
			i += 2
		case '!':
			if i+1 < len(input) && input[i+1] == '=' {
				tokens = append(tokens, stackToken{kind: tokCmp, text: "!="})
				i += 2
			} else {
				tokens = append(tokens, stackToken{kind: tokNot, text: "!"})
				i++
			}
		case '=':
			if i+1 >= len(input) || input[i+1] != '=' {
				return nil, fmt.Errorf("表达式语法错误: 不支持的单等号 '='，请使用 '=='")
			}
			tokens = append(tokens, stackToken{kind: tokCmp, text: "=="})
			i += 2
		case '<', '>':
			if i+1 < len(input) && input[i+1] == '=' {
				tokens = append(tokens, stackToken{kind: tokCmp, text: input[i : i+2]})
				i += 2
			} else {
				tokens = append(tokens, stackToken{kind: tokCmp, text: input[i : i+1]})
				i++
			}
		case '$':
			if i+1 >= len(input) || input[i+1] != '{' {
				return nil, fmt.Errorf("表达式语法错误: 非法 '$'，变量必须采用 ${...} 形式")
			}
			endRel := strings.IndexByte(input[i+2:], '}')
			if endRel < 0 {
				return nil, fmt.Errorf("表达式语法错误: 未闭合的变量占位符")
			}
			varName := strings.TrimSpace(input[i+2 : i+2+endRel])
			tokens = append(tokens, stackToken{kind: tokVar, text: varName})
			i = i + 2 + endRel + 1
		case '\'', '"':
			quote := ch
			i++
			var sb strings.Builder
			closed := false
			for i < len(input) {
				c := input[i]
				if c == '\\' && i+1 < len(input) {
					i++
					sb.WriteByte(input[i])
					i++
					continue
				}
				if c == quote {
					closed = true
					i++
					break
				}
				sb.WriteByte(c)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("表达式语法错误: 字符串字面量未闭合")
			}
			tokens = append(tokens, stackToken{kind: tokString, text: sb.String()})
		default:
			if (ch >= '0' && ch <= '9') || (ch == '-' && i+1 < len(input) && input[i+1] >= '0' && input[i+1] <= '9') {
				start := i
				i++
				seenDot := false
				for i < len(input) {
					c := input[i]
					if c >= '0' && c <= '9' {
						i++
						continue
					}
					if c == '.' && !seenDot {
						seenDot = true
						i++
						continue
					}
					break
				}
				rawNum := input[start:i]
				num, err := strconv.ParseFloat(rawNum, 64)
				if err != nil {
					return nil, fmt.Errorf("表达式语法错误: 非法数字 %q", rawNum)
				}
				tokens = append(tokens, stackToken{kind: tokNumber, text: rawNum, num: num})
				continue
			}
			if unicode.IsLetter(rune(ch)) || ch == '_' {
				start := i
				i++
				for i < len(input) && (unicode.IsLetter(rune(input[i])) || unicode.IsDigit(rune(input[i])) || input[i] == '_') {
					i++
				}
				word := input[start:i]
				switch word {
				case "true":
					tokens = append(tokens, stackToken{kind: tokBool, text: word, bval: true})
				case "false":
					tokens = append(tokens, stackToken{kind: tokBool, text: word, bval: false})
				default:
					return nil, fmt.Errorf("表达式语法错误: 不支持的标识符 %q", word)
				}
				continue
			}
			return nil, fmt.Errorf("表达式语法错误: 非法字符 %q", string(ch))
		}
	}
	tokens = append(tokens, stackToken{kind: tokEOF})
	return tokens, nil
}

type stackExprNode interface {
	eval(ctx StackEvalContext) (bool, error)
}

type stackBinaryLogicNode struct {
	op          string
	left, right stackExprNode
}

func (n *stackBinaryLogicNode) eval(ctx StackEvalContext) (bool, error) {
	lv, err := n.left.eval(ctx)
	if err != nil {
		return false, err
	}
	if n.op == "&&" {
		if !lv {
			return false, nil
		}
		return n.right.eval(ctx)
	}
	if lv {
		return true, nil
	}
	return n.right.eval(ctx)
}

type stackNotNode struct {
	inner stackExprNode
}

func (n *stackNotNode) eval(ctx StackEvalContext) (bool, error) {
	v, err := n.inner.eval(ctx)
	if err != nil {
		return false, err
	}
	return !v, nil
}

type stackValueAtom struct {
	tok stackToken
}

func (a stackValueAtom) resolve(ctx StackEvalContext) (interface{}, error) {
	switch a.tok.kind {
	case tokVar:
		val, found, err := resolveStackVar(a.tok.text, ctx)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, nil
		}
		return val, nil
	case tokString:
		return a.tok.text, nil
	case tokNumber:
		return a.tok.num, nil
	case tokBool:
		return a.tok.bval, nil
	default:
		return nil, fmt.Errorf("表达式语法错误: 非法操作数 %q", a.tok.text)
	}
}

type stackBareValNode struct {
	val stackValueAtom
}

func (n *stackBareValNode) eval(ctx StackEvalContext) (bool, error) {
	v, err := n.val.resolve(ctx)
	if err != nil {
		return false, err
	}
	return stackValueToBool(v), nil
}

type stackCmpNode struct {
	op          string
	left, right stackValueAtom
}

func (n *stackCmpNode) eval(ctx StackEvalContext) (bool, error) {
	lv, err := n.left.resolve(ctx)
	if err != nil {
		return false, err
	}
	rv, err := n.right.resolve(ctx)
	if err != nil {
		return false, err
	}
	return compareStackValues(n.op, lv, rv)
}

type stackExprParser struct {
	tokens []stackToken
	pos    int
}

func (p *stackExprParser) peek() stackToken {
	if p.pos >= len(p.tokens) {
		return stackToken{kind: tokEOF}
	}
	return p.tokens[p.pos]
}

func (p *stackExprParser) next() stackToken {
	t := p.peek()
	if p.pos < len(p.tokens) {
		p.pos++
	}
	return t
}

func (p *stackExprParser) parseOr() (stackExprNode, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokOr {
		p.next()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &stackBinaryLogicNode{op: "||", left: left, right: right}
	}
	return left, nil
}

func (p *stackExprParser) parseAnd() (stackExprNode, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokAnd {
		p.next()
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = &stackBinaryLogicNode{op: "&&", left: left, right: right}
	}
	return left, nil
}

func (p *stackExprParser) parseNot() (stackExprNode, error) {
	if p.peek().kind == tokNot {
		p.next()
		inner, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return &stackNotNode{inner: inner}, nil
	}
	return p.parsePrimary()
}

func (p *stackExprParser) parsePrimary() (stackExprNode, error) {
	t := p.peek()
	if t.kind == tokLParen {
		p.next()
		inner, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != tokRParen {
			return nil, fmt.Errorf("表达式语法错误: 缺少右括号 ')'")
		}
		p.next()
		return inner, nil
	}
	if !isStackValueToken(t.kind) {
		return nil, fmt.Errorf("表达式语法错误: 意外的符号 %q", t.text)
	}
	leftTok := p.next()
	if p.peek().kind == tokCmp {
		op := p.next().text
		rightTok := p.peek()
		if !isStackValueToken(rightTok.kind) {
			return nil, fmt.Errorf("表达式语法错误: 运算符 %s 右侧缺少值", op)
		}
		p.next()
		return &stackCmpNode{
			op:    op,
			left:  stackValueAtom{tok: leftTok},
			right: stackValueAtom{tok: rightTok},
		}, nil
	}
	return &stackBareValNode{val: stackValueAtom{tok: leftTok}}, nil
}

func isStackValueToken(k stackTokenKind) bool {
	return k == tokVar || k == tokString || k == tokNumber || k == tokBool
}

// EvalStackBoolExpr 安全求值布尔条件表达式，支持 !、&&、||、括号、<= < >= > == != 比较及裸变量，
// 空字符串默认返回 true，绝不调用外部 Shell 或 eval。
func EvalStackBoolExpr(expr string, ctx StackEvalContext) (bool, error) {
	if strings.TrimSpace(expr) == "" {
		return true, nil
	}
	tokens, err := tokenizeStackExpr(expr)
	if err != nil {
		return false, err
	}
	parser := &stackExprParser{tokens: tokens}
	ast, err := parser.parseOr()
	if err != nil {
		return false, err
	}
	if parser.peek().kind != tokEOF {
		return false, fmt.Errorf("表达式语法错误: 多余的符号 %q", parser.peek().text)
	}
	return ast.eval(ctx)
}

func stackValueToBool(v interface{}) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		s := strings.TrimSpace(strings.ToLower(x))
		return s != "" && s != "false" && s != "0"
	case int:
		return x != 0
	case int32:
		return x != 0
	case int64:
		return x != 0
	case uint:
		return x != 0
	case uint64:
		return x != 0
	case float32:
		return x != 0
	case float64:
		return x != 0
	default:
		return false
	}
}

func toStackFloat(v interface{}) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	default:
		return 0, false
	}
}

func compareStackValues(op string, lv, rv interface{}) (bool, error) {
	// 处理布尔比较
	lb, lok := lv.(bool)
	rb, rok := rv.(bool)
	if lok || rok {
		if op != "==" && op != "!=" {
			return false, fmt.Errorf("布尔值不支持比较运算符 %s", op)
		}
		lBool := stackValueToBool(lv)
		rBool := stackValueToBool(rv)
		if lok && !rok {
			if s, isStr := rv.(string); isStr {
				if parsed, err := strconv.ParseBool(strings.TrimSpace(s)); err == nil {
					rBool = parsed
				} else {
					return op == "!=", nil
				}
			} else if rv != nil {
				return op == "!=", nil
			}
			lBool = lb
		} else if rok && !lok {
			if s, isStr := lv.(string); isStr {
				if parsed, err := strconv.ParseBool(strings.TrimSpace(s)); err == nil {
					lBool = parsed
				} else {
					return op == "!=", nil
				}
			} else if lv != nil {
				return op == "!=", nil
			}
			rBool = rb
		}
		if op == "==" {
			return lBool == rBool, nil
		}
		return lBool != rBool, nil
	}

	// 处理数值比较（若一侧为数字且另一侧为数字字符串则按数值解析）
	ln, lNum := toStackFloat(lv)
	rn, rNum := toStackFloat(rv)
	if lNum && !rNum {
		if rs, ok := rv.(string); ok {
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(rs), 64); err == nil {
				rn, rNum = parsed, true
			}
		}
	} else if rNum && !lNum {
		if ls, ok := lv.(string); ok {
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(ls), 64); err == nil {
				ln, lNum = parsed, true
			}
		}
	}
	if lNum && rNum {
		switch op {
		case "==":
			return ln == rn, nil
		case "!=":
			return ln != rn, nil
		case "<":
			return ln < rn, nil
		case "<=":
			return ln <= rn, nil
		case ">":
			return ln > rn, nil
		case ">=":
			return ln >= rn, nil
		}
	}
	if lNum || rNum {
		if op == "==" {
			return false, nil
		}
		if op == "!=" {
			return true, nil
		}
		return false, fmt.Errorf("数值与非数值无法执行大小比较 (%s)", op)
	}

	// 字符串 / 空值比较
	ls := formatStackScalar(lv)
	rs := formatStackScalar(rv)
	switch op {
	case "==":
		return ls == rs, nil
	case "!=":
		return ls != rs, nil
	case "<":
		return ls < rs, nil
	case "<=":
		return ls <= rs, nil
	case ">":
		return ls > rs, nil
	case ">=":
		return ls >= rs, nil
	default:
		return false, fmt.Errorf("不支持的比较运算符 %q", op)
	}
}
