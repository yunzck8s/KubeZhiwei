package service

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

func shellIsOutFile(dest string) bool {
	d := strings.TrimSpace(dest)
	return d != "/dev/null" && d != "-"
}

func shellIsDangerousRm(args []shellResolvedWord, currentCwd string, xargsTokens []string, xargsReplaceStr string) bool {
	flags, pos := shellExtractArgs(args, nil)
	rec := false
	for _, f := range flags {
		if f == "--recursive" || (strings.HasPrefix(f, "-") && !strings.HasPrefix(f, "--") && shellShortRecFlagRe.MatchString(f[1:])) {
			rec = true
			break
		}
	}
	if !rec {
		return false
	}
	isCritical := func(raw string) bool {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return false
		}
		resolved := shellResolveAgainstCwd(raw, currentCwd)
		return inWordSet(shellCriticalRmTargets, shellNormPath(raw)) || inWordSet(shellCriticalRmTargets, resolved) || raw == "/*"
	}
	for _, p := range pos {
		if p.dynamic {
			continue
		}
		if isCritical(p.text) {
			return true
		}
		if xargsReplaceStr != "" && strings.Contains(p.text, xargsReplaceStr) {
			for _, tok := range xargsTokens {
				if isCritical(strings.ReplaceAll(p.text, xargsReplaceStr, tok)) {
					return true
				}
			}
		}
	}
	if xargsReplaceStr == "" {
		for _, tok := range xargsTokens {
			if isCritical(tok) {
				return true
			}
		}
	}
	return false
}

type shellLeafCallbacks struct {
	target             string
	isSuperAdmin       bool
	currentCwd         string
	xargsStdinTokens   []string
	xargsReplaceStr    string
	markK8sBypass      func()
	checkText          func(text string)
	raiseTier          func(tier int, reason string, grayzone, explicitMutation bool)
	classifyNestedCall func(args []shellResolvedWord)
}

func shellCheckWriteTargetsForPersistence(targets []string, cb shellLeafCallbacks) {
	for _, t := range targets {
		if shellIsPersistenceWritePath(t, cb.currentCwd) {
			cb.raiseTier(3, shellGuardPrivescMsg, false, true)
		}
	}
}

func shellCheckDynamicArgs(rest []shellResolvedWord, cb shellLeafCallbacks, cmd string) {
	for _, a := range rest {
		if a.dynamic {
			cb.raiseTier(2, cmd+" 参数包含动态变量或命令替换，无法静态验证路径安全，需人工单次确认", true, false)
			return
		}
	}
}

func shellClassifyLeafCommand(cmd string, args []shellResolvedWord, redirs []*syntax.Redirect, pipedIn bool, cb shellLeafCallbacks) {
	rest := args[1:]
	texts := make([]string, len(rest))
	for i, a := range rest {
		texts[i] = a.text
	}

	if inWordSet(shellK8sBypassAlways, cmd) {
		cb.markK8sBypass()
		tier := 3
		if cb.isSuperAdmin {
			tier = 2
		}
		cb.raiseTier(tier, shellGuardK8sMutMsg, false, true)
		return
	}
	if cmd == "kubectl" || cmd == "helm" {
		isK := cmd == "kubectl"
		vf := shellHelmValFlags
		if isK {
			vf = shellKubectlValFlags
		}
		_, pos := shellExtractArgs(args, vf)
		if cb.target == ShellTargetHostExec {
			cb.markK8sBypass()
			tier := 3
			if cb.isSuperAdmin {
				tier = 2
			}
			cb.raiseTier(tier, shellGuardK8sMutMsg, false, true)
			return
		}
		if len(pos) > 0 && pos[0].dynamic {
			cb.raiseTier(2, cmd+" 子命令为动态变量，需人工单次确认", true, false)
			return
		}
		v := ""
		if len(pos) > 0 {
			v = strings.ToLower(pos[0].text)
		}
		if isK && v == "rollout" {
			if len(pos) > 1 && pos[1].dynamic {
				cb.raiseTier(2, "kubectl rollout 子命令为动态变量，需人工单次确认", true, false)
				return
			}
			sv := ""
			if len(pos) > 1 {
				sv = strings.ToLower(pos[1].text)
			}
			if sv != "" && sv != "status" && sv != "history" {
				cb.markK8sBypass()
				cb.raiseTier(2, shellGuardK8sMutMsg, false, true)
			}
			return
		}
		mutSet, roSet := shellHelmMutating, shellHelmReadonly
		if isK {
			mutSet, roSet = shellKubectlMutating, shellKubectlReadonly
		}
		if inWordSet(mutSet, v) {
			cb.markK8sBypass()
			cb.raiseTier(2, shellGuardK8sMutMsg, false, true)
			return
		}
		if !inWordSet(roSet, v) {
			lbl := v
			if lbl == "" {
				lbl = "empty"
			}
			cb.raiseTier(2, "未确认只读的 "+cmd+" 子命令 ("+lbl+")，需人工确认", true, false)
		}
		return
	}

	if inWordSet(shellContainerCmds, cmd) {
		flags, pos := shellExtractArgs(args, shellContainerValFlags)
		if len(pos) > 0 && pos[0].dynamic {
			cb.raiseTier(2, cmd+" 子命令为动态变量，需人工单次确认", true, false)
			return
		}
		sub := ""
		if len(pos) > 0 {
			sub = strings.ToLower(pos[0].text)
		}
		if cmd == "crictl" && sub == "exec" {
			cb.markK8sBypass()
			tier := 3
			if cb.isSuperAdmin {
				tier = 2
			}
			cb.raiseTier(tier, shellGuardK8sMutMsg, false, true)
			return
		}
		if sub == "stats" {
			hasNoStream := false
			for _, f := range flags {
				if f == "--no-stream" {
					hasNoStream = true
					break
				}
			}
			if !hasNoStream {
				cb.raiseTier(2, cmd+" stats 缺少 --no-stream 会持续阻塞，需人工确认", false, true)
			}
			return
		}
		if inWordSet(shellContainerTier0Subs, sub) {
			return
		}
		if inWordSet(shellContainerTier1Subs, sub) {
			cb.raiseTier(1, "常规容器运维操作 "+cmd+" "+sub, false, true)
			return
		}
		if inWordSet(shellContainerMutating, sub) || (sub == "system" && len(pos) > 1 && pos[1].text == "prune") {
			cb.raiseTier(2, "检测到容器运行时变更命令 "+cmd+" "+sub+"，需人工确认", false, true)
			return
		}
		lbl := sub
		if lbl == "" {
			lbl = "(empty)"
		}
		cb.raiseTier(2, "未识别的容器运行时子命令 "+cmd+" "+lbl+"，需人工确认", true, false)
		return
	}

	if cmd == "systemctl" {
		_, pos := shellExtractArgs(args, shellSystemctlValFlags)
		if len(pos) > 0 && pos[0].dynamic {
			cb.raiseTier(2, "systemctl 子命令为动态变量，需人工单次确认", true, false)
			return
		}
		sub := ""
		if len(pos) > 0 {
			sub = strings.ToLower(pos[0].text)
		}
		if inWordSet(shellSystemctlTier3Subs, sub) {
			msg := shellGuardCatastrophicMsg
			if sub == "edit" {
				msg = shellGuardPrivescMsg
			}
			cb.raiseTier(3, msg, false, true)
			return
		}
		if inWordSet(shellSystemctlReadonly, sub) {
			return
		}
		if inWordSet(shellSystemctlTier1Subs, sub) {
			touchesCore := len(pos) <= 1
			for _, u := range pos[1:] {
				norm := strings.TrimSuffix(strings.ToLower(u.text), ".service")
				if inWordSet(shellCoreSystemUnits, norm) || strings.HasPrefix(norm, "systemd-") {
					touchesCore = true
					break
				}
			}
			if touchesCore {
				cb.raiseTier(2, "检测到核心系统服务变更操作，需高危人工确认", false, true)
			} else {
				cb.raiseTier(1, "检测到 systemctl 常规服务变更操作，需人工确认", false, true)
			}
			return
		}
		if inWordSet(shellSystemctlMutating, sub) {
			cb.raiseTier(2, "检测到 systemctl 服务配置变更操作，需人工确认", false, true)
			return
		}
		cb.raiseTier(2, "未识别的 systemctl 子命令 ("+sub+")，需人工确认", true, false)
		return
	}

	if cmd == "service" {
		flags, pos := shellExtractArgs(args, nil)
		for _, f := range flags {
			if f == "--status-all" {
				return
			}
		}
		if len(pos) >= 2 && strings.ToLower(pos[1].text) == "status" {
			return
		}
		if len(pos) >= 2 && inWordSet(shellServiceMutating, strings.ToLower(pos[1].text)) {
			unit := strings.TrimSuffix(strings.ToLower(pos[0].text), ".service")
			tier := 1
			if inWordSet(shellCoreSystemUnits, unit) {
				tier = 2
			}
			cb.raiseTier(tier, "检测到 service 服务变更操作，需人工确认", false, true)
			return
		}
		cb.raiseTier(2, "检测到 service 操作，需人工确认", true, false)
		return
	}

	if cmd == "nginx" {
		flags, _ := shellExtractArgs(args, shellNginxValFlags)
		for idx, t := range texts {
			if (t == "-s" && idx+1 < len(texts) && shellNginxReloadValRe.MatchString(texts[idx+1])) || shellNginxReloadArgRe.MatchString(t) {
				cb.raiseTier(1, "常规运维操作 nginx reload", false, true)
				return
			}
		}
		if len(flags) > 0 {
			allRO := true
			for _, f := range flags {
				if !shellNginxROFlagRe.MatchString(f) {
					allRO = false
					break
				}
			}
			if allRO {
				return
			}
		}
		cb.raiseTier(2, "检测到 nginx 进程控制操作，需人工确认", false, true)
		return
	}

	if shellClassifySystemAndTextTools(cmd, args, rest, texts, cb) {
		return
	}
	if shellClassifyNetAndFileTools(cmd, args, rest, texts, redirs, pipedIn, cb) {
		return
	}

	if inWordSet(shellTier2MutatingCmds, cmd) {
		cb.raiseTier(2, "检测到高风险或文件/系统写命令 "+cmd+"，需人工确认", false, true)
		return
	}
	if inWordSet(shellTier0PureReadonlyCmds, cmd) {
		shellCheckDynamicArgs(rest, cb, cmd)
		return
	}
	cb.raiseTier(2, "未在只读白名单中的命令 "+cmd+"，按 fail-closed 策略需人工单次确认", true, false)
}

func shellClassifySystemAndTextTools(cmd string, args, rest []shellResolvedWord, texts []string, cb shellLeafCallbacks) bool {
	switch cmd {
	case "journalctl":
		for _, t := range texts {
			if shellJournalMutRe.MatchString(t) {
				cb.raiseTier(2, "检测到 journalctl 日志管理写操作，需人工确认", false, true)
				return true
			}
		}
		for _, t := range texts {
			if shellJournalVacRe.MatchString(t) {
				cb.raiseTier(1, "常规运维操作 journalctl 日志清理", false, true)
				return true
			}
		}
		shellCheckDynamicArgs(rest, cb, cmd)
		return true
	case "dmesg":
		flags, _ := shellExtractArgs(args, shellDmesgValFlags)
		for _, f := range flags {
			if shellDmesgMutLongRe.MatchString(f) || shellDmesgMutShortRe.MatchString(f) {
				cb.raiseTier(2, "检测到 dmesg 清空或修改内核日志缓冲区操作，需人工确认", false, true)
				return true
			}
		}
		shellCheckDynamicArgs(rest, cb, cmd)
		return true
	case "iptables", "ip6tables":
		flags, _ := shellExtractArgs(args, nil)
		for _, f := range flags {
			if shellIptFlushShortRe.MatchString(f) || shellIptFlushLongRe.MatchString(f) {
				cb.raiseTier(3, shellGuardCatastrophicMsg, false, true)
				return true
			}
		}
		for _, f := range flags {
			if shellIptMutShortRe.MatchString(f) || shellIptMutLongRe.MatchString(f) {
				cb.raiseTier(2, "检测到防火墙规则变更操作，需人工确认", false, true)
				return true
			}
		}
		for _, f := range flags {
			if shellIptListShortRe.MatchString(f) || f == "--list" || f == "--list-rules" {
				return true
			}
		}
		cb.raiseTier(2, "未识别为只读查询的 iptables 操作，需人工确认", true, false)
		return true
	case "nft":
		_, pos := shellExtractArgs(args, nil)
		sub := ""
		if len(pos) > 0 {
			sub = strings.ToLower(pos[0].text)
		}
		if sub == "flush" {
			cb.raiseTier(3, shellGuardCatastrophicMsg, false, true)
			return true
		}
		if sub == "list" {
			return true
		}
		if inWordSet(shellNftMutating, sub) {
			cb.raiseTier(2, "检测到 nftables 规则变更操作，需人工确认", false, true)
			return true
		}
		cb.raiseTier(2, "未识别为只读查询的 nft 操作，需人工确认", true, false)
		return true
	case "ip":
		_, pos := shellExtractArgs(args, shellIPValFlags)
		obj, verb := "", ""
		if len(pos) > 0 {
			obj = strings.ToLower(pos[0].text)
		}
		if len(pos) > 1 {
			verb = strings.ToLower(pos[1].text)
		}
		if inWordSet(shellIPReadonlyObjs, obj) && (verb == "" || inWordSet(shellIPReadonlyVerbs, verb)) {
			return true
		}
		if inWordSet(shellIPMutatingVerbs, verb) {
			cb.raiseTier(2, "检测到网络接口或路由变更操作，需人工确认", false, true)
			return true
		}
		cb.raiseTier(2, "未确认为只读的 ip 命令，需人工确认", true, false)
		return true
	case "sysctl":
		flags, pos := shellExtractArgs(args, nil)
		for _, f := range flags {
			if f == "--write" || f == "--load" || f == "--system" || shellSysctlMutShortRe.MatchString(f) {
				cb.raiseTier(2, "检测到 sysctl 内核参数修改操作，需人工确认", false, true)
				return true
			}
		}
		for _, p := range pos {
			if strings.Contains(p.text, "=") {
				cb.raiseTier(2, "检测到 sysctl 内核参数修改操作，需人工确认", false, true)
				return true
			}
		}
		shellCheckDynamicArgs(rest, cb, cmd)
		return true
	case "crontab":
		flags, pos := shellExtractArgs(args, shellCrontabValFlags)
		hasL, hasMut := false, false
		for _, f := range flags {
			if f == "-l" {
				hasL = true
			}
			if shellCrontabMutRe.MatchString(f) {
				hasMut = true
			}
		}
		if hasL && !hasMut && len(pos) == 0 {
			return true
		}
		cb.raiseTier(3, shellGuardPrivescMsg, false, true)
		return true
	case "sort":
		var outTargets []string
		for i := 1; i < len(args); i++ {
			t := args[i].text
			if t == "-o" || t == "--output" {
				next := ""
				if i+1 < len(args) {
					next = args[i+1].text
				}
				outTargets = append(outTargets, next)
			} else if strings.HasPrefix(t, "--output=") {
				outTargets = append(outTargets, t[9:])
			} else if shellSortOutShortRe.MatchString(t) && !strings.HasPrefix(t, "--") {
				idx := strings.IndexByte(t, 'o')
				if idx < len(t)-1 {
					outTargets = append(outTargets, t[idx+1:])
				} else if i+1 < len(args) {
					outTargets = append(outTargets, args[i+1].text)
				} else {
					outTargets = append(outTargets, "")
				}
			}
		}
		if len(outTargets) > 0 {
			shellCheckWriteTargetsForPersistence(outTargets, cb)
			cb.raiseTier(2, "检测到 sort -o 写入输出文件，需人工确认", false, true)
			return true
		}
		shellCheckDynamicArgs(rest, cb, cmd)
		return true
	case "sed":
		shellClassifySedCommand(args, rest, cb)
		return true
	case "awk", "gawk", "mawk":
		shellClassifyAwkCommand(cmd, args, rest, cb)
		return true
	case "find":
		for i := 1; i < len(args); i++ {
			t := args[i].text
			if shellFindMutRe.MatchString(t) {
				cb.raiseTier(2, "find "+t+" 会修改或删除文件，需人工确认", false, true)
			} else if shellFindExecRe.MatchString(t) {
				if cb.target == ShellTargetHostExec {
					cb.raiseTier(2, "远端主机 find "+t+" 不在 Tier 0 白名单中，需人工确认", false, true)
				}
				var inner []shellResolvedWord
				for j := i + 1; j < len(args); j++ {
					if args[j].text == ";" || args[j].text == "+" {
						i = j
						break
					}
					inner = append(inner, args[j])
				}
				if len(inner) > 0 {
					cb.classifyNestedCall(inner)
				}
			}
		}
		shellCheckDynamicArgs(rest, cb, cmd)
		return true
	case "top":
		hasBatch := false
		for _, t := range texts {
			if t == "--batch" || shellTopBatchRe.MatchString(t) {
				hasBatch = true
				break
			}
		}
		if !hasBatch {
			cb.raiseTier(2, "top 缺少 -b 批处理参数会交互阻塞，需人工确认", false, true)
		}
		return true
	case "ping", "ping6":
		hasCount := false
		for _, t := range texts {
			if t == "-c" || shellPingCountRe.MatchString(t) {
				hasCount = true
				break
			}
		}
		if !hasCount {
			cb.raiseTier(2, "ping 缺少 -c 次数限制会持续阻塞，需人工确认", false, true)
		} else {
			shellCheckDynamicArgs(rest, cb, cmd)
		}
		return true
	case "sleep":
		_, pos := shellExtractArgs(args, nil)
		allConst := len(pos) > 0
		for _, p := range pos {
			if p.dynamic || !shellSleepConstRe.MatchString(p.text) {
				allConst = false
				break
			}
		}
		if cb.target == ShellTargetLocalBash && allConst {
			return true
		}
		cb.raiseTier(2, "sleep 不在远端 Tier 0 白名单中或参数非常量，需人工确认", true, false)
		return true
	}
	return false
}

func shellClassifyNetAndFileTools(cmd string, args, _ []shellResolvedWord, texts []string, redirs []*syntax.Redirect, pipedIn bool, cb shellLeafCallbacks) bool {
	if isShellInterpreterBin(cmd) {
		hasInline := false
		switch {
		case shellPythonRe.MatchString(cmd):
			for _, t := range texts {
				if t == "-c" || (strings.HasPrefix(t, "-c") && len(t) > 2) {
					hasInline = true
					break
				}
			}
		case cmd == "node" || cmd == "nodejs":
			for _, t := range texts {
				if shellNodeEvalRe.MatchString(t) {
					hasInline = true
					break
				}
			}
		case cmd == "perl" || cmd == "perl5" || cmd == "ruby":
			for _, t := range texts {
				if shellPerlRubyEvalRe.MatchString(t) {
					hasInline = true
					break
				}
			}
		case cmd == "php" || cmd == "lua":
			for _, t := range texts {
				if t == "-r" || t == "-e" {
					hasInline = true
					break
				}
			}
		}
		hasStdin := pipedIn
		if !hasStdin {
			for _, r := range redirs {
				if isShellHdocOp(r.Op) || r.Op == syntax.WordHdoc || r.Op == syntax.RdrIn {
					hasStdin = true
					break
				}
			}
		}
		if hasInline || hasStdin {
			if cb.isSuperAdmin {
				cb.raiseTier(2, "检测到 "+cmd+" 内联/标准输入脚本执行，需人工确认", false, true)
			} else {
				cb.raiseTier(3, shellGuardRevShellMsg, false, true)
			}
			return true
		}
		cb.raiseTier(2, "检测到脚本解释器 "+cmd+" 执行，需人工确认", false, true)
		return true
	}

	switch cmd {
	case "nc", "ncat", "netcat":
		hasExec := false
		for _, t := range texts {
			if shellNcExecShortRe.MatchString(t) || shellNcExecLongRe.MatchString(t) {
				hasExec = true
				break
			}
		}
		if hasExec {
			cb.raiseTier(3, shellGuardRevShellMsg, false, true)
		} else {
			cb.raiseTier(2, "检测到网络外联工具 "+cmd+"，需人工确认", false, true)
		}
		return true
	case "socat":
		hasExec := false
		for _, t := range texts {
			if shellSocatExecRe.MatchString(t) {
				hasExec = true
				break
			}
		}
		if hasExec {
			cb.raiseTier(3, shellGuardRevShellMsg, false, true)
		} else {
			cb.raiseTier(2, "检测到 socat 网络转发工具，需人工确认", false, true)
		}
		return true
	case "curl", "wget":
		mut := false
		for i := 1; i < len(args); i++ {
			t := args[i].text
			if cmd == "curl" {
				if ((t == "-X" || t == "--request") && i+1 < len(args) && shellHTTPMutMethodRe.MatchString(args[i+1].text)) ||
					shellCurlXMutRe.MatchString(t) || shellCurlDataRe.MatchString(t) {
					mut = true
				}
			} else {
				if shellWgetPostRe.MatchString(t) || shellWgetMethodRe.MatchString(t) {
					mut = true
				}
			}
			isOutOpt := (cmd == "curl" && (t == "-o" || t == "--output")) || (cmd == "wget" && (t == "-O" || t == "--output-document"))
			if isOutOpt && i+1 < len(args) && shellIsOutFile(args[i+1].text) {
				shellCheckWriteTargetsForPersistence([]string{args[i+1].text}, cb)
				mut = true
			}
			var attached string
			hasAttached := false
			if cmd == "curl" {
				if strings.HasPrefix(t, "--output=") {
					attached, hasAttached = t[9:], true
				} else if strings.HasPrefix(t, "-o") && len(t) > 2 {
					attached, hasAttached = t[2:], true
				}
			} else {
				if strings.HasPrefix(t, "--output-document=") {
					attached, hasAttached = t[18:], true
				} else if strings.HasPrefix(t, "-O") && len(t) > 2 {
					attached, hasAttached = t[2:], true
				}
			}
			if hasAttached && shellIsOutFile(attached) {
				shellCheckWriteTargetsForPersistence([]string{attached}, cb)
				mut = true
			}
		}
		if mut {
			cb.raiseTier(2, "检测到 "+cmd+" 写 HTTP 请求或输出写入本地文件，需人工确认", false, true)
			return true
		}
		if cb.target == ShellTargetHostExec {
			var urls []string
			for _, t := range texts {
				if shellHTTPURLRe.MatchString(t) {
					urls = append(urls, t)
				}
			}
			allLoopback := cmd == "curl" && len(urls) > 0
			for _, u := range urls {
				if !shellIsLoopbackHTTPURL(u) {
					allLoopback = false
					break
				}
			}
			if allLoopback {
				cb.raiseTier(1, "远端主机回环健康检查 (curl)", false, true)
			} else {
				cb.raiseTier(2, "远端主机 "+cmd+" 外部网络请求，需人工确认", false, true)
			}
		}
		return true
	case "rsync":
		flags, _ := shellExtractArgs(args, shellRsyncValFlags)
		hasDel, hasDry := false, false
		for _, f := range flags {
			if f == "--delete" || strings.HasPrefix(f, "--delete-") || f == "--remove-source-files" {
				hasDel = true
			}
			if f == "-n" || f == "--dry-run" || f == "--list-only" {
				hasDry = true
			}
		}
		if hasDel || !hasDry {
			cb.raiseTier(2, "检测到 rsync 文件同步或删除操作，需人工确认", false, true)
			return true
		}
		if cb.target == ShellTargetHostExec {
			cb.raiseTier(2, "rsync 不在远端 Tier 0 白名单中，需人工确认", false, true)
		}
		return true
	case "git":
		_, pos := shellExtractArgs(args, shellGitValFlags)
		if len(pos) > 0 && pos[0].dynamic {
			cb.raiseTier(2, "git 子命令为动态变量，需人工单次确认", true, false)
			return true
		}
		s, r0 := "", ""
		if len(pos) > 0 {
			s = strings.ToLower(pos[0].text)
		}
		if len(pos) > 1 {
			r0 = pos[1].text
		}
		hasAny := func(pred func(string) bool) bool {
			for _, f := range texts {
				if pred(f) {
					return true
				}
			}
			return false
		}
		isMut := inWordSet(shellGitMutating, s) ||
			(s == "reset" && hasAny(func(f string) bool { return f == "--hard" || f == "--merge" || f == "--keep" })) ||
			(s == "clean" && hasAny(func(f string) bool { return shellGitCleanForceRe.MatchString(f) || f == "--force" })) ||
			(s == "branch" && hasAny(func(f string) bool { return f == "-D" || f == "-d" || f == "--delete" })) ||
			(s == "checkout" && hasAny(func(f string) bool { return f == "--" || f == "-f" || f == "--force" || f == "-b" || f == "-B" })) ||
			(s == "tag" && hasAny(func(f string) bool { return f == "-d" || f == "--delete" })) ||
			(s == "stash" && r0 != "" && r0 != "list" && r0 != "show") ||
			(s == "worktree" && shellGitWorktreeMutRe.MatchString(r0))
		if isMut {
			cb.raiseTier(2, "检测到 git "+s+" 变更操作，需人工确认", false, true)
			return true
		}
		if cb.target == ShellTargetHostExec || (!inWordSet(shellGitReadonly, s) && s != "branch" && s != "tag" && s != "stash" && s != "checkout") {
			cb.raiseTier(2, "git "+s+" 不在只读白名单中，需人工确认", cb.target == ShellTargetHostExec, false)
		}
		return true
	case "rm":
		if shellIsDangerousRm(args, cb.currentCwd, cb.xargsStdinTokens, cb.xargsReplaceStr) {
			cb.raiseTier(3, shellGuardCatastrophicMsg, false, true)
		} else {
			cb.raiseTier(2, "检测到删除文件操作 rm，需人工确认", false, true)
		}
		return true
	case "dd":
		for _, t := range texts {
			if shellDDBlockDevRe.MatchString(t) {
				cb.raiseTier(3, shellGuardCatastrophicMsg, false, true)
				return true
			}
		}
		var ofTargets []string
		for _, t := range texts {
			if strings.HasPrefix(t, "of=") {
				ofTargets = append(ofTargets, t[3:])
			}
		}
		shellCheckWriteTargetsForPersistence(ofTargets, cb)
		cb.raiseTier(2, "检测到 dd 块/文件写入操作，需人工确认", false, true)
		return true
	case "chmod":
		isSuid := false
		for _, t := range texts {
			if shellChmodSuidSymRe.MatchString(t) || shellChmodSuidOctRe.MatchString(t) {
				isSuid = true
				break
			}
		}
		if isSuid {
			cb.raiseTier(3, shellGuardPrivescMsg, false, true)
		} else {
			cb.raiseTier(2, "检测到 chmod 权限修改操作，需人工确认", false, true)
		}
		return true
	case "kill":
		isSigKill, hitsInit := false, false
		pidCount := 0
		for i, t := range texts {
			if shellKillSig9Re.MatchString(t) || (t == "-s" && i+1 < len(texts) && shellKillSig9ValRe.MatchString(texts[i+1])) {
				isSigKill = true
			}
			if t == "1" || t == "-1" {
				hitsInit = true
			}
			if shellKillPIDRe.MatchString(t) && !strings.HasPrefix(t, "-") {
				pidCount++
			}
		}
		if isSigKill && hitsInit {
			cb.raiseTier(3, shellGuardCatastrophicMsg, false, true)
		} else if isSigKill || hitsInit || pidCount == 0 {
			cb.raiseTier(2, "检测到强制终止进程 kill 操作，需人工确认", false, true)
		} else {
			cb.raiseTier(1, "常规进程信号控制 kill", false, true)
		}
		return true
	case "mkdir", "touch", "cp", "mv":
		_, pos := shellExtractArgs(args, shellFileOpValFlags)
		targets := make([]string, len(pos))
		for i, p := range pos {
			targets[i] = p.text
		}
		shellCheckWriteTargetsForPersistence(targets, cb)
		dests := targets
		if (cmd == "cp" || cmd == "mv") && len(targets) > 0 {
			dests = targets[len(targets)-1:]
		}
		allSafeTmp := len(dests) > 0
		for _, p := range pos {
			if p.dynamic {
				allSafeTmp = false
				break
			}
		}
		if allSafeTmp {
			for _, d := range dests {
				if !shellIsSafeTempPath(d, cb.currentCwd) {
					allSafeTmp = false
					break
				}
			}
		}
		if allSafeTmp {
			cb.raiseTier(1, "常规临时目录文件操作 "+cmd, false, true)
		} else {
			cb.raiseTier(2, "检测到文件/目录写操作 "+cmd+"，需人工确认", false, true)
		}
		return true
	case "tee", "install":
		_, pos := shellExtractArgs(args, nil)
		targets := make([]string, len(pos))
		for i, p := range pos {
			targets[i] = p.text
		}
		shellCheckWriteTargetsForPersistence(targets, cb)
		cb.raiseTier(2, "检测到文件写命令 "+cmd+"，需人工确认", false, true)
		return true
	case "tar":
		for _, t := range texts {
			if t == "--extract" || t == "--create" || shellTarMutRe.MatchString(t) {
				cb.raiseTier(2, "检测到 tar 归档创建或解压操作，需人工确认", false, true)
				return true
			}
		}
		if cb.target == ShellTargetHostExec {
			cb.raiseTier(2, "tar 不在远端 Tier 0 白名单中，需人工确认", true, false)
		}
		return true
	}
	return false
}
