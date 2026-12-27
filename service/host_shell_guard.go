package service

import (
	"fmt"
	"strings"
	"time"

	"mvdan.cc/sh/v3/syntax"
)

// ShellGuardOptions 控制 Go 侧 mvdan/sh AST Shell 四级审查引擎的目标与权限边界。
type ShellGuardOptions struct {
	Target             string
	IsSuperAdmin       bool
	AllowAllNamespaces bool
	MaxBytes           int
	MaxDepth           int
	MaxWrapperDepth    int
	MaxParseMs         int
}

// ShellInspectionReport 表示一次 Shell 命令 AST 静态审查的结构化结论（与 Pi Sidecar bash-ast-guard 语义同源）。
type ShellInspectionReport struct {
	Tier                int      `json:"tier"`
	Decision            string   `json:"decision"`
	Reason              string   `json:"reason"`
	Binaries            []string `json:"binaries"`
	TouchedPaths        []string `json:"touched_paths"`
	Redirections        []string `json:"redirections"`
	Flags               []string `json:"flags"`
	HostK8sBypass       bool     `json:"host_k8s_bypass"`
	HostK8sBypassReason string   `json:"host_k8s_bypass_reason,omitempty"`
	HardBlocked         bool     `json:"hard_blocked"`
	AstSummary          string   `json:"ast_summary"`
	IsGrayzone          bool     `json:"is_grayzone"`
	RequireHoldConfirm  bool     `json:"require_hold_confirm"`
}

type shellScanCtx struct {
	target              string
	isSuperAdmin        bool
	allowAllNamespaces  bool
	deadline            time.Time
	maxDepth            int
	maxWrapperDepth     int
	tier                int
	reason              string
	isGrayzone          bool
	hasExplicitMutation bool
	hasAdminConf        bool
	hasK8sBypass        bool
	currentCwd          string
	prevPipeTokens      []string
	xargsStdinTokens    []string
	xargsReplaceStr     string
	binaries            []string
	touchedPaths        []string
	redirections        []string
	flags               []string
	aborted             string
}

func shellPushUnique(arr *[]string, val string, capLimit int) {
	if val == "" || len(*arr) >= capLimit {
		return
	}
	for _, existing := range *arr {
		if existing == val {
			return
		}
	}
	*arr = append(*arr, val)
}

func (c *shellScanCtx) raiseTier(tier int, reason string, grayzone, explicitMutation bool) {
	if tier > c.tier {
		c.tier = tier
		c.reason = reason
		c.isGrayzone = grayzone
		c.hasExplicitMutation = explicitMutation
	} else if tier == c.tier {
		if c.reason == "" && reason != "" {
			c.reason = reason
		}
		if explicitMutation {
			c.hasExplicitMutation = true
		}
		if grayzone {
			c.isGrayzone = true
		}
	}
}

func (c *shellScanCtx) checkLimits(depth int) bool {
	if c.aborted != "" {
		return false
	}
	if depth > c.maxDepth {
		c.aborted = "命令嵌套深度超过安全解析上限，需人工单次确认"
		c.raiseTier(2, c.aborted, true, false)
		return false
	}
	if time.Now().After(c.deadline) {
		c.aborted = "命令 AST 解析耗时超过预算上限，需人工单次确认"
		c.raiseTier(2, c.aborted, true, false)
		return false
	}
	return true
}

func shellCmdBase(raw string) string {
	if idx := strings.LastIndexByte(raw, '/'); idx >= 0 {
		raw = raw[idx+1:]
	}
	return strings.ToLower(raw)
}

func (c *shellScanCtx) checkText(text string) {
	if text == "" {
		return
	}
	hit := shellInspectSensitivePathText(text, c.currentCwd, c.allowAllNamespaces)
	if !hit.blocked {
		return
	}
	if hit.adminConf {
		c.hasAdminConf = true
	}
	msg := shellGuardSecretMsg
	switch {
	case hit.reverseShellNet:
		msg = shellGuardRevShellMsg
	case hit.crossNsLog:
		msg = shellGuardCrossNSLogMsg
	case hit.adminConf:
		msg = shellGuardAdminConfMsg
	}
	c.raiseTier(3, msg, false, true)
}

func (c *shellScanCtx) resolvePart(part syntax.WordPart, depth int, inDbl bool, wd int) shellResolvedWord {
	if part == nil || !c.checkLimits(depth) {
		return shellResolvedWord{dynamic: true}
	}
	switch p := part.(type) {
	case *syntax.Lit:
		return shellResolvedWord{text: shellUnescapeLit(p.Value, inDbl)}
	case *syntax.SglQuoted:
		if p.Dollar {
			return shellResolvedWord{text: shellDecodeAnsiC(p.Value)}
		}
		return shellResolvedWord{text: p.Value}
	case *syntax.DblQuoted:
		var text strings.Builder
		dynamic, secretEnv := false, false
		for _, sub := range p.Parts {
			r := c.resolvePart(sub, depth+1, true, wd)
			text.WriteString(r.text)
			dynamic = dynamic || r.dynamic
			secretEnv = secretEnv || r.secretEnv
		}
		return shellResolvedWord{text: text.String(), dynamic: dynamic, secretEnv: secretEnv}
	case *syntax.ParamExp:
		pName := ""
		if p.Param != nil {
			pName = p.Param.Value
		}
		secretEnv := inWordSet(shellSecretExfilEnvNames, pName)
		if secretEnv {
			c.raiseTier(3, shellGuardSecretMsg, false, true)
		}
		if p.NestedParam != nil {
			c.resolvePart(p.NestedParam, depth+1, inDbl, wd)
		}
		if p.Index != nil {
			c.visitArithm(p.Index, depth+1, wd)
		}
		if p.Slice != nil {
			if p.Slice.Offset != nil {
				c.visitArithm(p.Slice.Offset, depth+1, wd)
			}
			if p.Slice.Length != nil {
				c.visitArithm(p.Slice.Length, depth+1, wd)
			}
		}
		if p.Exp != nil && p.Exp.Word != nil {
			c.resolveWord(p.Exp.Word, depth+1, wd)
		}
		if p.Repl != nil {
			if p.Repl.Orig != nil {
				c.resolveWord(p.Repl.Orig, depth+1, wd)
			}
			if p.Repl.With != nil {
				c.resolveWord(p.Repl.With, depth+1, wd)
			}
		}
		txt := "$"
		if pName != "" {
			txt = "$" + pName
		}
		return shellResolvedWord{text: txt, dynamic: true, secretEnv: secretEnv}
	case *syntax.CmdSubst:
		c.visitStmts(p.Stmts, depth+1, wd)
		return shellResolvedWord{dynamic: true}
	case *syntax.ProcSubst:
		c.visitStmts(p.Stmts, depth+1, wd)
		return shellResolvedWord{dynamic: true}
	case *syntax.ArithmExp:
		if p.X != nil {
			c.visitArithm(p.X, depth+1, wd)
		}
		return shellResolvedWord{dynamic: true}
	default:
		return shellResolvedWord{dynamic: true}
	}
}

func (c *shellScanCtx) resolveWord(word *syntax.Word, depth, wd int) shellResolvedWord {
	if word == nil {
		return shellResolvedWord{}
	}
	var text strings.Builder
	dynamic, secretEnv := false, false
	for _, part := range word.Parts {
		r := c.resolvePart(part, depth+1, false, wd)
		text.WriteString(r.text)
		dynamic = dynamic || r.dynamic
		secretEnv = secretEnv || r.secretEnv
	}
	res := shellResolvedWord{text: text.String(), dynamic: dynamic, secretEnv: secretEnv}
	c.checkText(res.text)
	return res
}

func (c *shellScanCtx) classifyScript(script string, dynamic bool, depth, wd int, label string) {
	if wd >= c.maxWrapperDepth {
		c.raiseTier(2, label+" 嵌套层级超过上限，需人工单次确认", true, false)
		return
	}
	if dynamic || strings.TrimSpace(script) == "" {
		if dynamic {
			c.raiseTier(2, label+" 执行内容为动态变量，无法静态确定", true, false)
		}
		return
	}
	if shellForkBombRe.MatchString(script) {
		c.raiseTier(3, shellGuardCatastrophicMsg, false, true)
		return
	}
	c.checkText(script)
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(script), "")
	if err != nil || file == nil {
		c.raiseTier(2, label+" 内嵌脚本解析失败，需人工单次确认", true, false)
		return
	}
	c.visitStmts(file.Stmts, depth+1, wd+1)
}

func shellPeekCommandName(cmd syntax.Command) string {
	ce, ok := cmd.(*syntax.CallExpr)
	if !ok || len(ce.Args) == 0 {
		return ""
	}
	var b strings.Builder
	for _, part := range ce.Args[0].Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(shellUnescapeLit(p.Value, false))
		case *syntax.SglQuoted:
			if p.Dollar {
				b.WriteString(shellDecodeAnsiC(p.Value))
			} else {
				b.WriteString(p.Value)
			}
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return shellCmdBase(b.String())
}

func shellIsWrapperStmt(cmd syntax.Command) bool {
	name := shellPeekCommandName(cmd)
	return name != "" && inWordSet(shellWrappers, name)
}

func (c *shellScanCtx) classifyCallArgs(args []shellResolvedWord, depth, wd int, redirs []*syntax.Redirect, pipedIn bool) {
	if len(args) == 0 || !c.checkLimits(depth) {
		return
	}
	if args[0].dynamic || args[0].text == "" {
		c.raiseTier(2, "动态命令名（变量或命令替换）无法静态判定，需人工单次确认", true, false)
		return
	}
	cmd := shellCmdBase(args[0].text)
	shellPushUnique(&c.binaries, cmd, 50)
	rest := args[1:]
	texts := make([]string, len(rest))
	for i, a := range rest {
		texts[i] = a.text
		if strings.HasPrefix(a.text, "-") && a.text != "-" {
			shellPushUnique(&c.flags, a.text, 50)
		} else if shellLooksLikePath(a.text) || (c.currentCwd != "" && !a.dynamic && a.text != "" && cmd != "echo" && cmd != "printf") {
			resolved := shellResolveAgainstCwd(a.text, c.currentCwd)
			if shellLooksLikePath(resolved) {
				shellPushUnique(&c.touchedPaths, resolved, 50)
			}
		}
	}

	// cd / pushd / popd 工作目录追踪
	if cmd == "cd" || cmd == "pushd" {
		_, pos := shellExtractArgs(args, nil)
		if len(pos) == 0 {
			c.currentCwd = "~"
			return
		}
		if pos[0].dynamic {
			c.currentCwd = ""
			c.raiseTier(2, cmd+" 目标路径包含动态变量，需人工单次确认", true, false)
			return
		}
		nextCwd := shellResolveAgainstCwd(pos[0].text, c.currentCwd)
		c.currentCwd = nextCwd
		shellPushUnique(&c.touchedPaths, nextCwd, 50)
		c.checkText(nextCwd)
		return
	}
	if cmd == "popd" {
		c.currentCwd = ""
		return
	}

	// eval / source / .
	if cmd == "eval" {
		if c.target == ShellTargetHostExec {
			c.raiseTier(3, shellGuardRevShellMsg, false, true)
		}
		dyn := false
		for _, a := range rest {
			if a.dynamic {
				dyn = true
				break
			}
		}
		c.classifyScript(strings.Join(texts, " "), dyn, depth, wd, "eval")
		return
	}
	if cmd == "source" || cmd == "." {
		dyn := false
		for _, a := range rest {
			if a.dynamic {
				dyn = true
				break
			}
		}
		if c.target == ShellTargetHostExec {
			c.raiseTier(3, shellGuardRevShellMsg, false, true)
		} else if dyn {
			c.raiseTier(2, cmd+" 目标脚本为动态变量，需人工单次确认", true, false)
		} else {
			c.raiseTier(2, "检测到 "+cmd+" 执行外部脚本，需人工确认", false, true)
		}
		return
	}

	// Shell wrappers (sh, bash, zsh, dash, ksh, ash)
	if inWordSet(shellWrappers, cmd) {
		hasC, firstNonOpt := false, -1
		for i := 1; i < len(args); i++ {
			t := args[i].text
			if t == "--" || t == "-" {
				firstNonOpt = i + 1
				break
			}
			if len(t) > 1 && (t[0] == '-' || t[0] == '+') {
				if !strings.HasPrefix(t, "--") {
					if t[0] == '-' && strings.ContainsRune(t[1:], 'c') {
						hasC = true
					}
					oCount := 0
					for k := 1; k < len(t); k++ {
						if t[k] == 'o' || t[k] == 'O' {
							oCount++
						}
					}
					if oCount > 0 {
						i += oCount
					}
					continue
				}
				if inWordSet(shellValFlags, t) && i+1 < len(args) {
					i++
				}
				continue
			}
			firstNonOpt = i
			break
		}
		if hasC {
			if firstNonOpt >= 0 && firstNonOpt < len(args) {
				c.classifyScript(args[firstNonOpt].text, args[firstNonOpt].dynamic, depth, wd, cmd+" -c")
			} else {
				c.raiseTier(2, cmd+" -c 缺少可执行脚本参数，需人工单次确认", true, false)
			}
			return
		}
		sawStaticInput := false
		for _, r := range redirs {
			if isShellHdocOp(r.Op) && r.Hdoc != nil {
				body := c.resolveWord(r.Hdoc, depth+1, wd)
				c.classifyScript(body.text, body.dynamic, depth, wd, cmd+" heredoc")
				sawStaticInput = !body.dynamic
			} else if r.Op == syntax.WordHdoc && r.Word != nil {
				body := c.resolveWord(r.Word, depth+1, wd)
				c.classifyScript(body.text, body.dynamic, depth, wd, cmd+" <<<")
				sawStaticInput = !body.dynamic
			}
		}
		if !sawStaticInput {
			_, pos := shellExtractArgs(args, shellValFlags)
			if pipedIn && c.target == ShellTargetHostExec {
				c.raiseTier(3, shellGuardRevShellMsg, false, true)
			} else if len(pos) > 0 {
				c.raiseTier(2, "检测到 "+cmd+" 执行脚本文件，需人工确认", false, true)
			} else {
				c.raiseTier(2, "检测到 "+cmd+" 从标准输入执行命令，无法静态确定，需人工单次确认", true, false)
			}
		}
		return
	}

	// Tier 3 always hard-blocked commands
	if cmd == "su" {
		c.raiseTier(3, shellGuardPrivescMsg, false, true)
		for i := 1; i < len(args); i++ {
			if args[i].text == "-c" && i+1 < len(args) {
				c.classifyScript(args[i+1].text, args[i+1].dynamic, depth, wd, "su -c")
			}
		}
		return
	}
	if inWordSet(shellTier3HardBlockedCmds, cmd) || shellMkfsRe.MatchString(cmd) {
		msg := shellGuardPrivescMsg
		if shellCatastrophicRe.MatchString(cmd) {
			msg = shellGuardCatastrophicMsg
		}
		c.raiseTier(3, msg, false, true)
		return
	}
	if (cmd == "init" || cmd == "telinit") && len(texts) > 0 && (texts[0] == "0" || texts[0] == "6") {
		c.raiseTier(3, shellGuardCatastrophicMsg, false, true)
		return
	}

	// Generic wrappers (sudo, env, command, nohup, timeout, taskset, chrt, exec, time, xargs, ...)
	if inWordSet(shellGenericWrappers, cmd) || cmd == "xargs" {
		c.classifyGenericWrapper(cmd, args, depth, wd, redirs, pipedIn)
		return
	}

	shellClassifyLeafCommand(cmd, args, redirs, pipedIn, shellLeafCallbacks{
		target:           c.target,
		isSuperAdmin:     c.isSuperAdmin,
		currentCwd:       c.currentCwd,
		xargsStdinTokens: c.xargsStdinTokens,
		xargsReplaceStr:  c.xargsReplaceStr,
		markK8sBypass: func() {
			c.hasK8sBypass = true
		},
		checkText: func(text string) {
			c.checkText(text)
		},
		raiseTier: func(tier int, reason string, grayzone, explicitMutation bool) {
			c.raiseTier(tier, reason, grayzone, explicitMutation)
		},
		classifyNestedCall: func(inner []shellResolvedWord) {
			c.classifyCallArgs(inner, depth+1, wd+1, nil, false)
		},
	})
}

func (c *shellScanCtx) visitRedirs(redirs []*syntax.Redirect, depth, wd int) {
	for _, r := range redirs {
		if r == nil {
			continue
		}
		if r.Hdoc != nil {
			c.resolveWord(r.Hdoc, depth+1, wd)
		}
		if r.Word == nil {
			continue
		}
		t := c.resolveWord(r.Word, depth+1, wd)
		fd := ""
		if r.N != nil {
			fd = r.N.Value
		}
		if r.Op == syntax.RdrIn || isShellHdocOp(r.Op) || r.Op == syntax.WordHdoc {
			shellPushUnique(&c.redirections, fd+"<"+t.text, 50)
			if shellLooksLikePath(t.text) {
				shellPushUnique(&c.touchedPaths, shellResolveAgainstCwd(t.text, c.currentCwd), 50)
			}
			c.checkText(t.text)
			continue
		}
		if r.Op == syntax.DplOut && !t.dynamic && shellDigitsRe.MatchString(t.text) {
			shellPushUnique(&c.redirections, fd+">&"+t.text, 50)
			continue
		}
		shellPushUnique(&c.redirections, fd+">"+t.text, 50)
		if shellLooksLikePath(t.text) {
			shellPushUnique(&c.touchedPaths, shellResolveAgainstCwd(t.text, c.currentCwd), 50)
		}
		if isShellRedirOutOp(r.Op) || r.Op == syntax.DplOut {
			if !t.dynamic && shellIsPersistenceWritePath(t.text, c.currentCwd) {
				c.raiseTier(3, shellGuardPrivescMsg, false, true)
			} else if t.dynamic || t.text != "/dev/null" {
				if t.dynamic {
					c.raiseTier(2, "输出重定向目标为动态变量，需人工单次确认", true, false)
				} else {
					c.raiseTier(2, "检测到文件输出重定向写操作，需人工确认", false, true)
				}
			}
		}
	}
}

func (c *shellScanCtx) visitArithm(expr syntax.ArithmExpr, depth, wd int) {
	if expr == nil || !c.checkLimits(depth) {
		return
	}
	switch e := expr.(type) {
	case *syntax.Word:
		c.resolveWord(e, depth+1, wd)
	case *syntax.BinaryArithm:
		c.visitArithm(e.X, depth+1, wd)
		c.visitArithm(e.Y, depth+1, wd)
	case *syntax.UnaryArithm:
		c.visitArithm(e.X, depth+1, wd)
	case *syntax.ParenArithm:
		c.visitArithm(e.X, depth+1, wd)
	case *syntax.FlagsArithm:
		c.visitArithm(e.X, depth+1, wd)
	}
}

func (c *shellScanCtx) visitTest(expr syntax.TestExpr, depth, wd int) {
	if expr == nil || !c.checkLimits(depth) {
		return
	}
	switch e := expr.(type) {
	case *syntax.Word:
		c.resolveWord(e, depth+1, wd)
	case *syntax.BinaryTest:
		c.visitTest(e.X, depth+1, wd)
		c.visitTest(e.Y, depth+1, wd)
	case *syntax.UnaryTest:
		c.visitTest(e.X, depth+1, wd)
	case *syntax.ParenTest:
		c.visitTest(e.X, depth+1, wd)
	}
}

func shellCollectPipeline(stmt *syntax.Stmt) []*syntax.Stmt {
	if stmt == nil {
		return nil
	}
	if bin, ok := stmt.Cmd.(*syntax.BinaryCmd); ok && (bin.Op == syntax.Pipe || bin.Op == syntax.PipeAll) {
		out := shellCollectPipeline(bin.X)
		return append(out, shellCollectPipeline(bin.Y)...)
	}
	return []*syntax.Stmt{stmt}
}

func (c *shellScanCtx) visitPipeline(stages []*syntax.Stmt, depth, wd int) {
	sawDangerousPipeSource := false
	savedPipeTokens := c.prevPipeTokens
	defer func() { c.prevPipeTokens = savedPipeTokens }()
	c.prevPipeTokens = nil
	for i, st := range stages {
		name := shellPeekCommandName(st.Cmd)
		if i > 0 && name != "" {
			if inWordSet(shellWrappers, name) && sawDangerousPipeSource {
				c.raiseTier(3, shellGuardRevShellMsg, false, true)
			}
			if isShellInterpreterBin(name) && !c.isSuperAdmin {
				c.raiseTier(3, shellGuardRevShellMsg, false, true)
			}
		}
		savedCwd := c.currentCwd
		c.visitSingleStmt(st, depth+1, wd, i > 0)
		c.currentCwd = savedCwd
		c.prevPipeTokens = c.extractStagePipeTokens(st, depth+1, wd)
		if name != "" && inWordSet(shellPipeToShellSources, name) {
			sawDangerousPipeSource = true
		}
	}
}

func (c *shellScanCtx) visitCmd(cmd syntax.Command, depth, wd int, redirs []*syntax.Redirect, pipedIn bool) {
	if cmd == nil || !c.checkLimits(depth) {
		return
	}
	switch node := cmd.(type) {
	case *syntax.CallExpr:
		for _, a := range node.Assigns {
			if a.Value != nil {
				c.resolveWord(a.Value, depth+1, wd)
			}
			if a.Array != nil {
				for _, el := range a.Array.Elems {
					if el.Value != nil {
						c.resolveWord(el.Value, depth+1, wd)
					}
				}
			}
		}
		resolved := make([]shellResolvedWord, len(node.Args))
		for i, w := range node.Args {
			resolved[i] = c.resolveWord(w, depth+1, wd)
		}
		c.classifyCallArgs(resolved, depth+1, wd, redirs, pipedIn)
	case *syntax.BinaryCmd:
		if node.Op == syntax.Pipe || node.Op == syntax.PipeAll {
			stages := append(shellCollectPipeline(node.X), shellCollectPipeline(node.Y)...)
			c.visitPipeline(stages, depth+1, wd)
		} else {
			stmts := make([]*syntax.Stmt, 0, 2)
			if node.X != nil {
				stmts = append(stmts, node.X)
			}
			if node.Y != nil {
				stmts = append(stmts, node.Y)
			}
			c.visitStmts(stmts, depth+1, wd)
		}
	case *syntax.Subshell:
		saved := c.currentCwd
		c.visitStmts(node.Stmts, depth+1, wd)
		c.currentCwd = saved
	case *syntax.Block:
		c.visitStmts(node.Stmts, depth+1, wd)
	case *syntax.IfClause:
		c.visitStmts(node.Cond, depth+1, wd)
		c.visitStmts(node.Then, depth+1, wd)
		if node.Else != nil {
			c.visitCmd(node.Else, depth+1, wd, nil, false)
		}
	case *syntax.WhileClause:
		c.visitStmts(node.Cond, depth+1, wd)
		c.visitStmts(node.Do, depth+1, wd)
	case *syntax.ForClause:
		switch loop := node.Loop.(type) {
		case *syntax.WordIter:
			for _, it := range loop.Items {
				c.resolveWord(it, depth+1, wd)
			}
		case *syntax.CStyleLoop:
			c.visitArithm(loop.Init, depth+1, wd)
			c.visitArithm(loop.Cond, depth+1, wd)
			c.visitArithm(loop.Post, depth+1, wd)
		}
		c.visitStmts(node.Do, depth+1, wd)
	case *syntax.CaseClause:
		if node.Word != nil {
			c.resolveWord(node.Word, depth+1, wd)
		}
		for _, item := range node.Items {
			for _, pat := range item.Patterns {
				c.resolveWord(pat, depth+1, wd)
			}
			c.visitStmts(item.Stmts, depth+1, wd)
		}
	case *syntax.FuncDecl:
		if node.Body != nil {
			c.visitStmts([]*syntax.Stmt{node.Body}, depth+1, wd)
		}
	case *syntax.TimeClause:
		if node.Stmt != nil {
			c.visitStmts([]*syntax.Stmt{node.Stmt}, depth+1, wd)
		}
	case *syntax.CoprocClause:
		if node.Stmt != nil {
			c.visitStmts([]*syntax.Stmt{node.Stmt}, depth+1, wd)
		}
	case *syntax.DeclClause:
		for _, a := range node.Args {
			if a.Value != nil {
				c.resolveWord(a.Value, depth+1, wd)
			}
			if a.Array != nil {
				for _, el := range a.Array.Elems {
					if el.Value != nil {
						c.resolveWord(el.Value, depth+1, wd)
					}
				}
			}
		}
	case *syntax.TestClause:
		c.visitTest(node.X, depth+1, wd)
	case *syntax.ArithmCmd:
		c.visitArithm(node.X, depth+1, wd)
	case *syntax.LetClause:
		for _, ex := range node.Exprs {
			c.visitArithm(ex, depth+1, wd)
		}
	}
}

func (c *shellScanCtx) visitSingleStmt(st *syntax.Stmt, depth, wd int, pipedIn bool) {
	if st == nil || !c.checkLimits(depth) {
		return
	}
	wrapper := shellIsWrapperStmt(st.Cmd)
	if len(st.Redirs) > 0 && !wrapper {
		c.visitRedirs(st.Redirs, depth+1, wd)
	}
	c.visitCmd(st.Cmd, depth+1, wd, st.Redirs, pipedIn)
	if len(st.Redirs) > 0 && wrapper {
		c.visitRedirs(st.Redirs, depth+1, wd)
	}
}

func (c *shellScanCtx) visitStmts(stmts []*syntax.Stmt, depth, wd int) {
	for _, st := range stmts {
		if !c.checkLimits(depth) {
			return
		}
		c.visitSingleStmt(st, depth, wd, false)
	}
}

func buildShellAstSummary(target string, tier int, decision string, binaries, touchedPaths, redirections []string, reason string) string {
	parts := []string{
		fmt.Sprintf("tier=%d", tier),
		"decision=" + decision,
		"target=" + target,
	}
	capSlice := func(s []string, n int) []string {
		if len(s) <= n {
			return s
		}
		return s[:n]
	}
	if len(binaries) > 0 {
		parts = append(parts, "binaries=["+strings.Join(capSlice(binaries, 10), ",")+"]")
	}
	if len(touchedPaths) > 0 {
		parts = append(parts, "paths=["+strings.Join(capSlice(touchedPaths, 10), ",")+"]")
	}
	if len(redirections) > 0 {
		parts = append(parts, "redirs=["+strings.Join(capSlice(redirections, 6), ",")+"]")
	}
	if reason != "" {
		parts = append(parts, "reason="+reason)
	}
	return strings.Join(parts, " ")
}

// ClassifyShellCommand 使用纯 Go mvdan.cc/sh/v3/syntax 解析器对 Shell 命令执行 0-3 四级风险分类（Fail-Closed）。
func ClassifyShellCommand(rawCmd string, opts ShellGuardOptions) ShellInspectionReport {
	target := strings.TrimSpace(opts.Target)
	if target == "" {
		target = ShellTargetLocalBash
	}
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return ShellInspectionReport{
			Tier:         0,
			Decision:     ShellGuardDecisionAllow,
			Binaries:     []string{},
			TouchedPaths: []string{},
			Redirections: []string{},
			Flags:        []string{},
			AstSummary:   fmt.Sprintf("tier=0 decision=allow target=%s (empty)", target),
		}
	}

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = MaxShellGuardInputBytes
	}
	if len(cmd) > maxBytes {
		reason := fmt.Sprintf("命令长度超过 %d 字节解析上限，需人工单次确认", maxBytes)
		return ShellInspectionReport{
			Tier:               2,
			Decision:           ShellGuardDecisionAsk,
			Reason:             reason,
			Binaries:           []string{},
			TouchedPaths:       []string{},
			Redirections:       []string{},
			Flags:              []string{},
			AstSummary:         buildShellAstSummary(target, 2, ShellGuardDecisionAsk, nil, nil, nil, reason),
			IsGrayzone:         true,
			RequireHoldConfirm: true,
		}
	}

	if shellForkBombRe.MatchString(cmd) {
		return ShellInspectionReport{
			Tier:         3,
			Decision:     ShellGuardDecisionDeny,
			Reason:       shellGuardCatastrophicMsg,
			Binaries:     []string{},
			TouchedPaths: []string{},
			Redirections: []string{},
			Flags:        []string{},
			HardBlocked:  true,
			AstSummary:   buildShellAstSummary(target, 3, ShellGuardDecisionDeny, nil, nil, nil, shellGuardCatastrophicMsg),
		}
	}

	maxParseMs := opts.MaxParseMs
	if maxParseMs <= 0 {
		maxParseMs = MaxShellGuardParseMs
	}
	deadline := time.Now().Add(time.Duration(maxParseMs) * time.Millisecond)

	astFile, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil || astFile == nil {
		reason := "命令语法无法被静态解析器识别，按 fail-closed 策略需人工单次确认"
		return ShellInspectionReport{
			Tier:               2,
			Decision:           ShellGuardDecisionAsk,
			Reason:             reason,
			Binaries:           []string{},
			TouchedPaths:       []string{},
			Redirections:       []string{},
			Flags:              []string{},
			AstSummary:         buildShellAstSummary(target, 2, ShellGuardDecisionAsk, nil, nil, nil, reason),
			IsGrayzone:         true,
			RequireHoldConfirm: true,
		}
	}

	maxDepth := opts.MaxDepth
	if maxDepth <= 0 {
		maxDepth = MaxShellGuardASTDepth
	}
	maxWrapperDepth := opts.MaxWrapperDepth
	if maxWrapperDepth <= 0 {
		maxWrapperDepth = MaxShellGuardWrapperDepth
	}
	ctx := &shellScanCtx{
		target:             target,
		isSuperAdmin:       opts.IsSuperAdmin,
		allowAllNamespaces: opts.AllowAllNamespaces,
		deadline:           deadline,
		maxDepth:           maxDepth,
		maxWrapperDepth:    maxWrapperDepth,
		binaries:           []string{},
		touchedPaths:       []string{},
		redirections:       []string{},
		flags:              []string{},
	}
	ctx.visitStmts(astFile.Stmts, 0, 0)

	decision := ShellGuardDecisionAsk
	switch ctx.tier {
	case 0:
		decision = ShellGuardDecisionAllow
	case 3:
		decision = ShellGuardDecisionDeny
	}
	hostK8sBypassReason := ""
	switch {
	case ctx.hasAdminConf && ctx.hasK8sBypass:
		hostK8sBypassReason = shellGuardBothBypassMsg
	case ctx.hasAdminConf:
		hostK8sBypassReason = shellGuardAdminConfMsg
	case ctx.hasK8sBypass:
		hostK8sBypassReason = shellGuardK8sMutMsg
	}
	reason := ctx.reason
	if reason == "" && ctx.tier != 0 {
		reason = "检测到需人工确认的命令"
	}

	return ShellInspectionReport{
		Tier:                ctx.tier,
		Decision:            decision,
		Reason:              reason,
		Binaries:            ctx.binaries,
		TouchedPaths:        ctx.touchedPaths,
		Redirections:        ctx.redirections,
		Flags:               ctx.flags,
		HostK8sBypass:       hostK8sBypassReason != "",
		HostK8sBypassReason: hostK8sBypassReason,
		HardBlocked:         ctx.tier == 3,
		AstSummary:          buildShellAstSummary(target, ctx.tier, decision, ctx.binaries, ctx.touchedPaths, ctx.redirections, reason),
		IsGrayzone:          ctx.tier == 2 && (ctx.isGrayzone || !ctx.hasExplicitMutation),
		RequireHoldConfirm:  ctx.tier == 2,
	}
}
