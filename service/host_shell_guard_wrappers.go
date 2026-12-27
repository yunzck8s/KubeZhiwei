package service

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

func shellMatchLongOpt(args []shellResolvedWord, i int, names ...string) (string, bool, int, bool) {
	t := args[i].text
	for _, name := range names {
		if t == name {
			if i+1 < len(args) {
				return args[i+1].text, args[i+1].dynamic, 2, true
			}
			return "", false, 1, true
		}
		if strings.HasPrefix(t, name+"=") {
			return t[len(name)+1:], args[i].dynamic, 1, true
		}
	}
	return "", false, 0, false
}

func shellConsumeShortCluster(args []shellResolvedWord, i int, valShorts string, onFlag func(ch byte, val string, dyn bool) bool) int {
	t := args[i].text
	for k := 1; k < len(t); k++ {
		ch := t[k]
		if strings.IndexByte(valShorts, ch) >= 0 {
			if k+1 < len(t) {
				onFlag(ch, t[k+1:], args[i].dynamic)
				return 1
			}
			if i+1 < len(args) {
				onFlag(ch, args[i+1].text, args[i+1].dynamic)
				return 2
			}
			onFlag(ch, "", false)
			return 1
		}
		if onFlag(ch, t[k+1:], args[i].dynamic) {
			return 1
		}
	}
	return 1
}

type shellSedScriptInfo struct {
	hasExec, hasWrite         bool
	writeTargets, readTargets []string
}

func shellInspectSedScript(script string) shellSedScriptInfo {
	var res shellSedScriptInfo
	i, n := 0, len(script)
	skipHSpace := func() {
		for i < n && (script[i] == ' ' || script[i] == '\t') {
			i++
		}
	}
	skipDelim := func(delim byte, brackets bool) bool {
		inBr := false
		for i < n {
			ch := script[i]
			if ch == '\\' && i+1 < n {
				i += 2
				continue
			}
			if brackets && !inBr && ch == '[' {
				inBr = true
			} else if brackets && inBr && ch == ']' {
				inBr = false
			} else if !inBr && ch == delim {
				i++
				return true
			}
			i++
		}
		return false
	}
	readTarget := func(dst *[]string) {
		skipHSpace()
		start := i
		for i < n && script[i] != '\n' && script[i] != '\r' {
			i++
		}
		raw := strings.TrimSpace(script[start:i])
		if raw == "" {
			return
		}
		*dst = append(*dst, raw)
		if strings.HasSuffix(raw, "}") {
			if trimmed := strings.TrimSpace(raw[:len(raw)-1]); trimmed != "" {
				*dst = append(*dst, trimmed)
			}
		}
	}
	for i < n {
		for i < n && strings.IndexByte(" \t\r\n;{}", script[i]) >= 0 {
			i++
		}
		if i >= n {
			break
		}
		if script[i] == '#' {
			for i < n && script[i] != '\n' {
				i++
			}
			continue
		}
		for addrIdx := 0; addrIdx < 2; addrIdx++ {
			skipHSpace()
			if i >= n {
				break
			}
			ch := script[i]
			switch {
			case ch >= '0' && ch <= '9':
				for i < n && (script[i] >= '0' && script[i] <= '9' || script[i] == '~') {
					i++
				}
			case ch == '$':
				i++
			case addrIdx == 1 && (ch == '+' || ch == '~'):
				for i++; i < n && script[i] >= '0' && script[i] <= '9'; i++ {
				}
			case ch == '/':
				i++
				skipDelim('/', true)
				for i < n && (script[i] == 'I' || script[i] == 'M') {
					i++
				}
			case ch == '\\' && i+1 < n && script[i+1] != '\n' && script[i+1] != '\r':
				delim := script[i+1]
				i += 2
				skipDelim(delim, true)
				for i < n && (script[i] == 'I' || script[i] == 'M') {
					i++
				}
			default:
				addrIdx = 2
				continue
			}
			skipHSpace()
			if addrIdx == 0 && i < n && script[i] == ',' {
				i++
				continue
			}
			break
		}
		for i < n && (script[i] == ' ' || script[i] == '\t' || script[i] == '!') {
			i++
		}
		if i >= n {
			break
		}
		switch script[i] {
		case ';', '\n', '\r', '{', '}':
			i++
		case '#':
			for i < n && script[i] != '\n' {
				i++
			}
		case 'e', 'E':
			res.hasExec = true
			for i++; i < n && script[i] != ';' && script[i] != '\n' && script[i] != '\r'; i++ {
			}
		case 'w', 'W':
			res.hasWrite = true
			i++
			readTarget(&res.writeTargets)
		case 'r', 'R':
			i++
			readTarget(&res.readTargets)
		case 's':
			i++
			if i >= n || script[i] == '\n' || script[i] == '\r' {
				res.hasWrite = true
				continue
			}
			delim := script[i]
			i++
			if !skipDelim(delim, delim != '[') || !skipDelim(delim, false) {
				res.hasWrite = true
				return res
			}
			for i < n && strings.IndexByte(";\n\r}#", script[i]) < 0 {
				if script[i] == 'e' || script[i] == 'E' {
					res.hasExec = true
					i++
				} else if script[i] == 'w' || script[i] == 'W' {
					res.hasWrite = true
					i++
					readTarget(&res.writeTargets)
					break
				} else {
					i++
				}
			}
		case 'y':
			if i++; i < n && script[i] != '\n' && script[i] != '\r' {
				delim := script[i]
				i++
				if skipDelim(delim, false) {
					skipDelim(delim, false)
				}
			}
		case 'a', 'i', 'c':
			for i++; i < n; i++ {
				if script[i] == '\\' && i+1 < n {
					i++
				} else if script[i] == '\n' {
					i++
					break
				}
			}
		case 'b', 't', 'T', ':', 'q', 'Q', 'l', 'v':
			for i++; i < n && strings.IndexByte(";\n\r}", script[i]) < 0; i++ {
			}
		default:
			i++
		}
	}
	return res
}

type shellAwkProgInfo struct {
	hasExecOrPipe, hasOutputRedir bool
	stringLiterals                []string
}

func shellInspectAwkProgram(prog string) shellAwkProgInfo {
	var res shellAwkProgInfo
	isIdent := func(b byte, first bool) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || (!first && b >= '0' && b <= '9')
	}
	i, n, parenDepth, printParenDepth := 0, len(prog), 0, 0
	inPrint, prevPipe, prevWord := false, false, ""
	for i < n {
		ch := prog[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			i++
			continue
		}
		if ch == '#' {
			for i < n && prog[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '"' {
			var sb strings.Builder
			for i++; i < n && prog[i] != '"'; i++ {
				if prog[i] == '\\' && i+1 < n {
					i++
				}
				sb.WriteByte(prog[i])
			}
			if i < n {
				i++
			}
			res.stringLiterals = append(res.stringLiterals, sb.String())
			if prevPipe {
				res.hasExecOrPipe = true
			}
			prevWord, prevPipe = "", false
			continue
		}
		if ch == '@' {
			for i++; i < n && (prog[i] == ' ' || prog[i] == '\t'); i++ {
			}
			start := i
			for i < n && isIdent(prog[i], false) {
				i++
			}
			if dir := prog[start:i]; dir == "load" || dir == "include" {
				res.hasExecOrPipe = true
			}
			prevWord, prevPipe = "", false
			continue
		}
		if i+1 < n {
			if two := prog[i : i+2]; two == "|&" || two == ">>" || two == "||" || two == ">=" || two == "<=" || two == "==" || two == "!=" || two == "&&" {
				if two == "|&" {
					res.hasExecOrPipe = true
				} else if two == ">>" {
					res.hasOutputRedir = true
				}
				i += 2
				prevWord, prevPipe = "", false
				continue
			}
		}
		switch ch {
		case '(':
			if prevWord == "system" {
				res.hasExecOrPipe = true
			}
			parenDepth++
			prevWord, prevPipe = "", false
			i++
		case ')':
			if parenDepth > 0 {
				parenDepth--
			}
			prevWord, prevPipe = "", false
			i++
		case ';', '{', '}':
			inPrint, prevWord, prevPipe = false, "", false
			i++
		case '|':
			if inPrint && parenDepth == printParenDepth {
				res.hasExecOrPipe = true
			}
			prevWord, prevPipe = "", true
			i++
		case '>':
			if inPrint && parenDepth == printParenDepth {
				res.hasOutputRedir = true
			} else {
				j := i + 1
				for j < n && strings.IndexByte(" \t\r\n", prog[j]) >= 0 {
					j++
				}
				if j < n && (prog[j] == '"' || prog[j] == '\'' || prog[j] == '/') {
					res.hasOutputRedir = true
				}
			}
			prevWord, prevPipe = "", false
			i++
		case '<':
			if prevWord == "getline" {
				res.hasExecOrPipe = true
			}
			prevWord, prevPipe = "", false
			i++
		default:
			if isIdent(ch, true) {
				start := i
				for i < n && isIdent(prog[i], false) {
					i++
				}
				ident := prog[start:i]
				if ident == "getline" && prevPipe {
					res.hasExecOrPipe = true
				}
				if ident == "print" || ident == "printf" {
					inPrint, printParenDepth = true, parenDepth
				} else if inWordSet(shellAwkStmtKeywords, ident) {
					inPrint = false
				}
				prevWord, prevPipe = ident, false
			} else {
				prevWord, prevPipe = "", false
				i++
			}
		}
	}
	return res
}

func shellClassifySedCommand(args, rest []shellResolvedWord, cb shellLeafCallbacks) {
	inPlace, hasScriptFile, afterDD := false, false, false
	var scripts, scriptFiles []string
	var pos []shellResolvedWord
	for i := 1; i < len(args); {
		t := args[i].text
		if !afterDD && t == "--" {
			afterDD, i = true, i+1
			continue
		}
		if !afterDD && strings.HasPrefix(t, "--") {
			if t == "--in-place" || strings.HasPrefix(t, "--in-place=") {
				inPlace = true
			} else if v, _, adv, ok := shellMatchLongOpt(args, i, "--file"); ok {
				hasScriptFile, scriptFiles, i = true, append(scriptFiles, v), i+adv
				continue
			} else if v, _, adv, ok := shellMatchLongOpt(args, i, "--expression"); ok {
				scripts, i = append(scripts, v), i+adv
				continue
			} else if _, _, adv, ok := shellMatchLongOpt(args, i, "--line-length"); ok {
				i += adv
				continue
			}
			i++
			continue
		}
		if !afterDD && strings.HasPrefix(t, "-") && len(t) > 1 {
			i += shellConsumeShortCluster(args, i, "efl", func(ch byte, val string, _ bool) bool {
				switch ch {
				case 'i':
					inPlace = true
					return true
				case 'e':
					scripts = append(scripts, val)
				case 'f':
					hasScriptFile, scriptFiles = true, append(scriptFiles, val)
				}
				return false
			})
			continue
		}
		pos, i = append(pos, args[i]), i+1
	}
	fileTargets := pos
	if len(scripts) == 0 && !hasScriptFile && len(pos) > 0 {
		scripts, fileTargets = append(scripts, pos[0].text), pos[1:]
	}
	for _, sf := range scriptFiles {
		cb.checkText(sf)
	}
	if inPlace {
		targets := make([]string, len(fileTargets))
		for i, p := range fileTargets {
			targets[i] = p.text
		}
		shellCheckWriteTargetsForPersistence(targets, cb)
		cb.raiseTier(2, "检测到 sed 原地修改文件操作，需人工确认", false, true)
	}
	if hasScriptFile {
		cb.raiseTier(2, "检测到 sed 从脚本文件加载指令 (-f)，无法静态确认只读，需人工确认", false, true)
	}
	for _, sc := range scripts {
		info := shellInspectSedScript(sc)
		shellCheckWriteTargetsForPersistence(info.writeTargets, cb)
		for _, wt := range info.writeTargets {
			cb.checkText(wt)
		}
		for _, rt := range info.readTargets {
			cb.checkText(rt)
		}
		if info.hasExec || info.hasWrite {
			cb.raiseTier(2, "检测到 sed 含文件写入或命令执行指令，需人工确认", false, true)
		}
	}
	shellCheckDynamicArgs(rest, cb, "sed")
}

func shellClassifyAwkCommand(cmd string, args, rest []shellResolvedWord, cb shellLeafCallbacks) {
	hasExternalFile, hasInplace, hasMutFlag, afterDD := false, false, false, false
	var programs, varVals, writeFlagTargets, scriptFiles []string
	var pos []shellResolvedWord
	addAssign := func(s string) {
		if eq := strings.IndexByte(s, '='); eq >= 0 {
			varVals = append(varVals, s[eq+1:])
		}
	}
	for i := 1; i < len(args); {
		t := args[i].text
		if !afterDD && t == "--" {
			afterDD, i = true, i+1
			continue
		}
		if !afterDD && strings.HasPrefix(t, "--") {
			if v, _, adv, ok := shellMatchLongOpt(args, i, "--file", "--exec"); ok {
				hasExternalFile, scriptFiles, i = true, append(scriptFiles, v), i+adv
				continue
			} else if v, _, adv, ok := shellMatchLongOpt(args, i, "--include", "--load"); ok {
				hasMutFlag, hasInplace = true, hasInplace || v == "inplace"
				scriptFiles, i = append(scriptFiles, v), i+adv
				continue
			} else if v, _, adv, ok := shellMatchLongOpt(args, i, "--source"); ok {
				programs, i = append(programs, v), i+adv
				continue
			} else if v, _, adv, ok := shellMatchLongOpt(args, i, "--assign"); ok {
				addAssign(v)
				i += adv
				continue
			} else if _, _, adv, ok := shellMatchLongOpt(args, i, "--field-separator"); ok {
				i += adv
				continue
			} else if t == "--pretty-print" || t == "--profile" || strings.HasPrefix(t, "--pretty-print=") || strings.HasPrefix(t, "--profile=") {
				hasMutFlag = true
				if eq := strings.IndexByte(t, '='); eq >= 0 {
					writeFlagTargets = append(writeFlagTargets, t[eq+1:])
				}
			}
			i++
			continue
		}
		if !afterDD && strings.HasPrefix(t, "-") && len(t) > 1 {
			i += shellConsumeShortCluster(args, i, "FvfEeil", func(ch byte, val string, _ bool) bool {
				switch ch {
				case 'v':
					addAssign(val)
				case 'f', 'E':
					hasExternalFile, scriptFiles = true, append(scriptFiles, val)
				case 'e':
					programs = append(programs, val)
				case 'i', 'l':
					hasMutFlag, hasInplace = true, hasInplace || val == "inplace"
					scriptFiles = append(scriptFiles, val)
				case 'o', 'p':
					hasMutFlag = true
					if val != "" {
						writeFlagTargets = append(writeFlagTargets, val)
					}
					return true
				}
				return false
			})
			continue
		}
		pos, i = append(pos, args[i]), i+1
	}
	fileTargets := pos
	if len(programs) == 0 && !hasExternalFile && len(pos) > 0 {
		programs, fileTargets = append(programs, pos[0].text), pos[1:]
	}
	for _, sf := range scriptFiles {
		cb.checkText(sf)
	}
	shellCheckWriteTargetsForPersistence(writeFlagTargets, cb)
	if hasInplace {
		targets := make([]string, len(fileTargets))
		for i, p := range fileTargets {
			targets[i] = p.text
		}
		shellCheckWriteTargetsForPersistence(targets, cb)
	}
	if hasExternalFile || hasMutFlag {
		cb.raiseTier(2, "检测到 awk 加载外部脚本/扩展或写文件选项，需人工确认", false, true)
	}
	for _, prog := range programs {
		info := shellInspectAwkProgram(prog)
		for _, lit := range info.stringLiterals {
			cb.checkText(lit)
		}
		if info.hasOutputRedir {
			shellCheckWriteTargetsForPersistence(info.stringLiterals, cb)
			shellCheckWriteTargetsForPersistence(varVals, cb)
		}
		if info.hasExecOrPipe || info.hasOutputRedir {
			cb.raiseTier(2, "检测到 awk 执行外部命令或写文件重定向，需人工确认", false, true)
		}
	}
	shellCheckDynamicArgs(rest, cb, cmd)
}

func (c *shellScanCtx) classifyGenericWrapper(cmd string, args []shellResolvedWord, depth, wd int, redirs []*syntax.Redirect, pipedIn bool) {
	if cmd == "sudo" && c.target == ShellTargetHostExec {
		c.raiseTier(3, shellGuardPrivescMsg, false, true)
	}
	if cmd == "env" && c.target == ShellTargetHostExec {
		c.raiseTier(2, "远端主机 env 命令不在 Tier 0 白名单中，需人工确认", false, true)
	}
	if cmd == "strace" {
		c.raiseTier(2, "检测到 strace 进程跟踪命令，需人工确认", false, true)
	}
	if cmd == "xargs" && (c.target == ShellTargetHostExec || pipedIn) {
		c.raiseTier(2, "检测到 xargs 动态参数展开执行，需人工确认", false, true)
	}

	savedCwd, cwdChanged := c.currentCwd, false
	applyChdir := func(val string, dyn bool) {
		cwdChanged = true
		if dyn {
			c.currentCwd = ""
			c.raiseTier(2, cmd+" 切换工作目录目标包含动态变量，需人工单次确认", true, false)
			return
		}
		nextCwd := shellResolveAgainstCwd(val, c.currentCwd)
		c.currentCwd = nextCwd
		shellPushUnique(&c.touchedPaths, nextCwd, 50)
		c.checkText(nextCwd)
	}
	recordOutFile := func(val string, dyn bool, label string) {
		if val != "" {
			shellPushUnique(&c.redirections, ">"+val, 50)
			if shellLooksLikePath(val) {
				shellPushUnique(&c.touchedPaths, shellResolveAgainstCwd(val, c.currentCwd), 50)
			}
			c.checkText(val)
		}
		if !dyn && shellIsPersistenceWritePath(val, c.currentCwd) {
			c.raiseTier(3, shellGuardPrivescMsg, false, true)
		} else if dyn {
			c.raiseTier(2, label+" 输出目标为动态变量，需人工单次确认", true, false)
		} else if shellIsOutFile(val) {
			c.raiseTier(2, "检测到 "+label+" 写入输出文件，需人工确认", false, true)
		}
	}

	vf := shellWrapperValFlags[cmd]
	var splitScript *shellResolvedWord
	nonWrapperPidMode, commandQueryMode, xargsReplaceStr := false, false, ""

	i := 1
	for i < len(args) {
		t := args[i].text
		if t == "--" {
			i++
			break
		}
		if cmd == "env" && (t == "-" || shellEnvAssignRe.MatchString(t)) {
			i++
			continue
		}
		if cmd == "nice" && shellNicePlusAdjRe.MatchString(t) {
			i++
			continue
		}
		if !strings.HasPrefix(t, "-") || t == "-" {
			break
		}
		if strings.HasPrefix(t, "--") {
			if cmd == "env" {
				if v, d, adv, ok := shellMatchLongOpt(args, i, "--split-string"); ok {
					w := shellResolvedWord{text: v, dynamic: d}
					splitScript, i = &w, i+adv
					break
				}
				if v, d, adv, ok := shellMatchLongOpt(args, i, "--chdir"); ok {
					applyChdir(v, d)
					i += adv
					continue
				}
			} else if cmd == "time" || cmd == "strace" {
				if v, d, adv, ok := shellMatchLongOpt(args, i, "--output"); ok {
					recordOutFile(v, d, cmd+" --output")
					i += adv
					continue
				}
			} else if cmd == "sudo" {
				if v, d, adv, ok := shellMatchLongOpt(args, i, "--chdir"); ok {
					applyChdir(v, d)
					i += adv
					continue
				}
			} else if (cmd == "taskset" || cmd == "chrt") && t == "--pid" {
				nonWrapperPidMode, i = true, i+1
				continue
			} else if cmd == "ionice" && (t == "--pid" || t == "--pgid" || t == "--uid" || strings.HasPrefix(t, "--pid=") || strings.HasPrefix(t, "--pgid=") || strings.HasPrefix(t, "--uid=")) {
				nonWrapperPidMode = true
			} else if cmd == "xargs" {
				if t == "--replace" {
					xargsReplaceStr = "{}"
				} else if strings.HasPrefix(t, "--replace=") {
					xargsReplaceStr = t[10:]
					if xargsReplaceStr == "" {
						xargsReplaceStr = "{}"
					}
				}
			}
			if !strings.Contains(t, "=") && inWordSet(vf, t) {
				i += 2
			} else {
				i++
			}
			continue
		}
		switch cmd {
		case "env":
			stopped := false
			i += shellConsumeShortCluster(args, i, "SCua", func(ch byte, val string, dyn bool) bool {
				switch ch {
				case 'S':
					w := shellResolvedWord{text: val, dynamic: dyn}
					splitScript, stopped = &w, true
				case 'C':
					applyChdir(val, dyn)
				}
				return false
			})
			if stopped {
				goto doneOpts
			}
		case "exec":
			i += shellConsumeShortCluster(args, i, "a", func(byte, string, bool) bool { return false })
		case "time":
			i += shellConsumeShortCluster(args, i, "fo", func(ch byte, val string, dyn bool) bool {
				if ch == 'o' {
					recordOutFile(val, dyn, "time -o")
				}
				return false
			})
		case "taskset", "chrt":
			vs := ""
			if cmd == "chrt" {
				vs = "TPD"
			}
			i += shellConsumeShortCluster(args, i, vs, func(ch byte, _ string, _ bool) bool {
				if ch == 'p' {
					nonWrapperPidMode = true
				}
				return false
			})
		case "timeout":
			i += shellConsumeShortCluster(args, i, "sk", func(byte, string, bool) bool { return false })
		case "nice":
			i += shellConsumeShortCluster(args, i, "n", func(byte, string, bool) bool { return false })
		case "stdbuf":
			i += shellConsumeShortCluster(args, i, "ioe", func(byte, string, bool) bool { return false })
		case "command":
			i += shellConsumeShortCluster(args, i, "", func(ch byte, _ string, _ bool) bool {
				if ch == 'v' || ch == 'V' {
					commandQueryMode = true
				}
				return false
			})
		case "xargs":
			i += shellConsumeShortCluster(args, i, "nPIdLsaE", func(ch byte, val string, _ bool) bool {
				if ch == 'I' {
					xargsReplaceStr = val
				} else if ch == 'i' {
					xargsReplaceStr = val
					if xargsReplaceStr == "" {
						xargsReplaceStr = "{}"
					}
					return true
				}
				return false
			})
		case "sudo":
			i += shellConsumeShortCluster(args, i, "ughpCDRT", func(ch byte, val string, dyn bool) bool {
				if ch == 'D' {
					applyChdir(val, dyn)
				}
				return false
			})
		case "strace":
			i += shellConsumeShortCluster(args, i, "oeps", func(ch byte, val string, dyn bool) bool {
				if ch == 'o' {
					recordOutFile(val, dyn, "strace -o")
				}
				return false
			})
		case "ionice":
			i += shellConsumeShortCluster(args, i, "cnpPu", func(ch byte, _ string, _ bool) bool {
				if ch == 'p' || ch == 'P' || ch == 'u' {
					nonWrapperPidMode = true
				}
				return false
			})
		default:
			if !strings.Contains(t, "=") && inWordSet(vf, t) {
				i += 2
			} else {
				i++
			}
		}
	}

doneOpts:
	if cwdChanged {
		defer func() { c.currentCwd = savedCwd }()
	}
	if cmd == "command" && commandQueryMode {
		return
	}
	if nonWrapperPidMode {
		c.raiseTier(2, "检测到 "+cmd+" 进程属性操作，需人工确认", false, true)
		return
	}
	if cmd == "env" {
		for i < len(args) && shellEnvAssignRe.MatchString(args[i].text) {
			i++
		}
		if splitScript != nil {
			c.classifyScript(splitScript.text, splitScript.dynamic, depth, wd, "env -S")
			return
		}
	}
	if (cmd == "timeout" || cmd == "taskset" || cmd == "chrt") && i < len(args) {
		i++
	}
	if cwdChanged {
		for k := i; k < len(args); k++ {
			c.checkText(args[k].text)
		}
	}
	if cmd == "xargs" {
		tokens := append([]string(nil), c.prevPipeTokens...)
		for _, r := range redirs {
			var rw *syntax.Word
			if isShellHdocOp(r.Op) && r.Hdoc != nil {
				rw = r.Hdoc
			} else if r.Op == syntax.WordHdoc && r.Word != nil {
				rw = r.Word
			}
			if rw != nil {
				if body := c.resolveWord(rw, depth+1, wd); !body.dynamic {
					tokens = append(tokens, strings.Fields(body.text)...)
				}
			}
		}
		if xargsReplaceStr != "" && len(tokens) > 0 {
			for k := i; k < len(args); k++ {
				if strings.Contains(args[k].text, xargsReplaceStr) {
					for _, tok := range tokens {
						c.checkText(strings.ReplaceAll(args[k].text, xargsReplaceStr, tok))
					}
				}
			}
		}
		prevTokens, prevRepl := c.xargsStdinTokens, c.xargsReplaceStr
		c.xargsStdinTokens, c.xargsReplaceStr = tokens, xargsReplaceStr
		defer func() { c.xargsStdinTokens, c.xargsReplaceStr = prevTokens, prevRepl }()
	}
	if i < len(args) {
		if cmd == "sudo" {
			if innerBase := shellCmdBase(args[i].text); innerBase == "su" || innerBase == "pkexec" {
				c.raiseTier(3, shellGuardPrivescMsg, false, true)
			}
		}
		c.classifyCallArgs(args[i:], depth+1, wd+1, redirs, false)
	} else if cmd != "time" && cmd != "exec" && cmd != "command" && cmd != "builtin" && cmd != "nohup" && cmd != "setsid" {
		c.raiseTier(2, "检测到 "+cmd+" 命令，需人工确认", false, true)
	}
}

func (c *shellScanCtx) extractStagePipeTokens(st *syntax.Stmt, depth, wd int) []string {
	if st == nil {
		return nil
	}
	ce, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || len(ce.Args) == 0 {
		return nil
	}
	name := shellPeekCommandName(st.Cmd)
	var tokens []string
	if name == "echo" || name == "printf" {
		decodeEsc := name == "printf"
		afterOpts := false
		for i := 1; i < len(ce.Args); i++ {
			w := c.resolveWord(ce.Args[i], depth+1, wd)
			if w.dynamic {
				continue
			}
			if !afterOpts && name == "echo" && strings.HasPrefix(w.text, "-") && len(w.text) > 1 {
				if strings.ContainsRune(w.text[1:], 'e') {
					decodeEsc = true
				}
				continue
			}
			if !afterOpts && w.text == "--" {
				afterOpts = true
				continue
			}
			afterOpts = true
			txt := w.text
			if decodeEsc {
				txt = shellDecodeAnsiC(txt)
			}
			tokens = append(tokens, strings.Fields(txt)...)
		}
	} else if name == "cat" {
		for _, r := range st.Redirs {
			var rw *syntax.Word
			if isShellHdocOp(r.Op) && r.Hdoc != nil {
				rw = r.Hdoc
			} else if r.Op == syntax.WordHdoc && r.Word != nil {
				rw = r.Word
			}
			if rw != nil {
				if body := c.resolveWord(rw, depth+1, wd); !body.dynamic {
					tokens = append(tokens, strings.Fields(body.text)...)
				}
			}
		}
	}
	return tokens
}
