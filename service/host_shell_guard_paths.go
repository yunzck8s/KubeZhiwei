package service

import (
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const (
	MaxShellGuardInputBytes    = 64 * 1024
	MaxShellGuardASTDepth      = 32
	MaxShellGuardWrapperDepth  = 8
	MaxShellGuardParseMs       = 50
	ShellTargetLocalBash       = "local_bash"
	ShellTargetHostExec        = "host_exec"
	ShellGuardDecisionAllow    = "allow"
	ShellGuardDecisionAsk      = "ask"
	ShellGuardDecisionDeny     = "deny"
	shellGuardSecretMsg        = "安全策略拦截：禁止读取平台内部认证令牌或系统敏感凭据路径"
	shellGuardCatastrophicMsg  = "安全策略拦截：检测到高危破坏性系统命令"
	shellGuardPrivescMsg       = "安全策略拦截：禁止提权、持久化或容器逃逸操作"
	shellGuardRevShellMsg      = "安全策略拦截：检测到反弹 Shell、管道注入或混淆脚本执行"
	shellGuardCrossNSLogMsg    = "安全策略拦截：非全命名空间权限禁止直接读取节点 /var/log/pods 或 /var/log/containers 跨租户日志"
	shellGuardAdminConfMsg     = "检测到宿主机命令读取 /etc/kubernetes/admin.conf（高权限集群凭据），将绕过平台多集群 RBAC 与集群隔离边界，已禁止执行"
	shellGuardK8sMutMsg        = "检测到宿主机命令执行 kubectl/helm/crictl 集群操作，将绕过平台多集群 RBAC、Dry-Run 预览与自保护护栏，建议优先改用 kubea MCP 结构化工具"
	shellGuardBothBypassMsg    = "检测到宿主机命令读取 /etc/kubernetes/admin.conf 并执行 K8s/Helm 变更，将绕过平台多集群 RBAC、Dry-Run 预览与自保护护栏"
)

func shellWordSet(s string) map[string]struct{} {
	fields := strings.Fields(s)
	out := make(map[string]struct{}, len(fields))
	for _, f := range fields {
		out[f] = struct{}{}
	}
	return out
}

func inWordSet(set map[string]struct{}, key string) bool {
	_, ok := set[key]
	return ok
}

var (
	shellSecretExfilEnvNames = shellWordSet(
		"SIDECAR_TOKEN KUBEA_MCP_TOKEN KUBEA_AGENT_SIDECAR_TOKEN KUBEA_AGENT_MCP_TOKEN KUBEA_AGENT_SECRET",
	)
	shellSecretExfilRe    = regexp.MustCompile(`(?i)\b(?:SIDECAR_TOKEN|KUBEA_MCP_TOKEN|KUBEA_AGENT_SIDECAR_TOKEN|KUBEA_AGENT_MCP_TOKEN|KUBEA_AGENT_SECRET)\b|/(?:var/)?run/secrets(?:/|$)|/proc/(?:self|thread-self|\d+)/(?:environ|mem|root)(?:/|$)`)
	shellHostK8sAdminRe   = regexp.MustCompile(`(?i)/etc/kubernetes/(?:super-)?admin\.conf\b`)
	shellForkBombRe       = regexp.MustCompile(`:\s*\(\s*\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`)
	shellDevNetRe         = regexp.MustCompile(`(?i)^/dev/(?:tcp|udp)/`)
	shellGlobCharRe       = regexp.MustCompile(`[*?\[\]]`)
	shellProcSensitiveRe  = regexp.MustCompile(`^/proc/[^/]+/(?:environ|mem|root)(?:/|$)`)
	shellAttachedFlagPath = regexp.MustCompile(`^-[a-zA-Z]/.+`)
	shellDigitsRe         = regexp.MustCompile(`^(?:\d+|-)$`)
	shellNicePlusAdjRe    = regexp.MustCompile(`^\+\d+$`)
	shellMkfsRe           = regexp.MustCompile(`^mkfs(?:\.[a-z0-9]+)?$`)
	shellCatastrophicRe   = regexp.MustCompile(`^(?:mkfs|wipefs|fdisk|parted|gdisk|sfdisk|mkswap|blkdiscard|shutdown|reboot|halt|poweroff|kexec)`)
	shellEnvAssignRe      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	shellPythonRe         = regexp.MustCompile(`^python(?:\d+(?:\.\d+)*)?$`)
	shellPerlRe           = regexp.MustCompile(`^perl\d*$`)
	shellShortRecFlagRe   = regexp.MustCompile(`[rR]`)
	shellNginxReloadValRe = regexp.MustCompile(`(?i)^(?:reload|reopen)$`)
	shellNginxReloadArgRe = regexp.MustCompile(`(?i)^-s(?:reload|reopen)$`)
	shellNginxROFlagRe    = regexp.MustCompile(`^-(?:t|T|v|V|q)$`)
	shellJournalMutRe     = regexp.MustCompile(`^--(?:rotate|flush|relinquish-var|sync|setup-keys|update-catalog)(?:=|$)`)
	shellJournalVacRe     = regexp.MustCompile(`^--vacuum-(?:size|time|files)(?:=|$)`)
	shellDmesgMutLongRe   = regexp.MustCompile(`^--(?:clear|read-clear|console-off|console-on|console-level)(?:=|$)`)
	shellDmesgMutShortRe  = regexp.MustCompile(`^-[a-zA-Z]*[cCDEn]`)
	shellIptFlushShortRe  = regexp.MustCompile(`^-[a-zA-Z]*[FX]`)
	shellIptFlushLongRe   = regexp.MustCompile(`^--(?:flush|delete-chain)(?:=|$)`)
	shellIptMutShortRe    = regexp.MustCompile(`^-[a-zA-Z]*[ZAIDRPN]`)
	shellIptMutLongRe     = regexp.MustCompile(`^--(?:delete|insert|append|replace|policy|new-chain|zero|rename-chain)(?:=|$)`)
	shellIptListShortRe   = regexp.MustCompile(`^-[a-zA-Z]*[LS]`)
	shellSysctlMutShortRe = regexp.MustCompile(`^-[a-zA-Z]*[wpf]`)
	shellCrontabMutRe     = regexp.MustCompile(`^-[a-zA-Z]*[eri]`)
	shellSortOutShortRe   = regexp.MustCompile(`^-[a-zA-Z]*o`)
	shellFindMutRe        = regexp.MustCompile(`^-(?:delete|fls|fprint|fprint0|fprintf)$`)
	shellFindExecRe       = regexp.MustCompile(`^-(?:exec|execdir|ok|okdir)$`)
	shellTopBatchRe       = regexp.MustCompile(`^-[a-zA-Z]*b`)
	shellPingCountRe      = regexp.MustCompile(`^-c\d+`)
	shellSleepConstRe     = regexp.MustCompile(`^\d+(?:\.\d+)?[smhd]?$`)
	shellNodeEvalRe       = regexp.MustCompile(`^(?:-e|--eval(?:=|$)|-p|--print(?:=|$))`)
	shellPerlRubyEvalRe   = regexp.MustCompile(`^-[a-zA-Z]*[eEi]`)
	shellNcExecShortRe    = regexp.MustCompile(`^-[a-zA-Z]*[ec]`)
	shellNcExecLongRe     = regexp.MustCompile(`^--(?:sh-exec|exec|lua-exec)(?:=|$)`)
	shellSocatExecRe      = regexp.MustCompile(`(?i)\b(?:EXEC|SYSTEM):`)
	shellHTTPMutMethodRe  = regexp.MustCompile(`(?i)^(?:POST|PUT|DELETE|PATCH)$`)
	shellCurlXMutRe       = regexp.MustCompile(`(?i)^(?:-X|--request=)(?:POST|PUT|DELETE|PATCH)$`)
	shellCurlDataRe       = regexp.MustCompile(`^(?:-d|--data(?:|-raw|-binary|-urlencode|-ascii)|--json|-F|--form(?:|-string)|-T|--upload-file|-O|--remote-name)(?:=|$)`)
	shellWgetPostRe       = regexp.MustCompile(`^--(?:post-data|post-file|body-data|body-file)(?:=|$)`)
	shellWgetMethodRe     = regexp.MustCompile(`(?i)^--method=(?:POST|PUT|DELETE|PATCH)$`)
	shellHTTPURLRe        = regexp.MustCompile(`(?i)^https?://`)
	shellGitCleanForceRe  = regexp.MustCompile(`^-[a-zA-Z]*f`)
	shellGitWorktreeMutRe = regexp.MustCompile(`^(?:add|remove|prune|move)$`)
	shellDDBlockDevRe     = regexp.MustCompile(`(?i)^of=/dev/(?:sd|nvme|vd|hd|xvd|loop|mmcblk|dm-|md)[a-z0-9]*`)
	shellChmodSuidSymRe   = regexp.MustCompile(`[ugoa]*\+[^-\s]*s`)
	shellChmodSuidOctRe   = regexp.MustCompile(`^[2467][0-7]{3}$`)
	shellKillSig9Re       = regexp.MustCompile(`(?i)^-(?:9|KILL|SIGKILL)$`)
	shellKillSig9ValRe    = regexp.MustCompile(`(?i)^(?:9|KILL|SIGKILL)$`)
	shellKillPIDRe        = regexp.MustCompile(`^-?\d+$`)
	shellTarMutRe         = regexp.MustCompile(`^-[a-zA-Z]*[xc]`)

	shellTier0PureReadonlyCmds = shellWordSet(
		"ps df du free vmstat iostat sar mpstat pidstat ss netstat uptime uname hostname whoami id date lscpu lsblk lsmem lspci lsusb ls ll stat file readlink realpath pwd dirname basename which type true false test [ cat head tail tac nl wc cut uniq tr column rev paste fold fmt strings hexdump xxd od md5sum sha256sum sha1sum cksum diff cmp comm zcat zgrep bzcat xzcat jq grep egrep fgrep rg ag ack lsof echo printf dig nslookup host ipcs lsmod lsns getent timedatectl hostnamectl",
	)
	shellContainerCmds      = shellWordSet("docker crictl nerdctl ctr")
	shellContainerTier0Subs = shellWordSet("ps images info version pods image")
	shellContainerTier1Subs = shellWordSet("logs inspect inspectp inspecti restart")
	shellContainerMutating  = shellWordSet("rm rmi stop kill exec run prune start restart create update pull push build commit load import rename cp pause unpause")
	shellContainerValFlags  = shellWordSet("-H --host --context --config -l --log-level -n --namespace -a --address -t --timeout -r --runtime-endpoint -i --image-endpoint --root --runroot --storage-driver --cgroup-manager")

	shellKubectlMutating = shellWordSet("delete apply patch edit replace scale autoscale drain cordon uncordon taint label annotate create expose run set cp exec attach debug")
	shellKubectlReadonly = shellWordSet("get describe logs top explain api-resources api-versions cluster-info version config diff auth")
	shellKubectlValFlags = shellWordSet("-n --namespace --context --cluster --user --kubeconfig -s --server --token --as --as-group --as-uid --cache-dir --certificate-authority --client-certificate --client-key --tls-server-name --request-timeout -v --v --vmodule --profile --profile-output --log-flush-frequency")
	shellHelmMutating    = shellWordSet("install upgrade uninstall delete rollback")
	shellHelmReadonly    = shellWordSet("list ls status get history show search version env")
	shellHelmValFlags    = shellWordSet("-n --namespace --kube-context --kubeconfig --kube-apiserver --kube-token --kube-as-user --kube-as-group --kube-ca-file --registry-config --repository-cache --repository-config --burst-limit --qps --kube-tls-server-name")
	shellK8sBypassAlways = shellWordSet("kubeadm etcdctl")

	shellSystemctlReadonly  = shellWordSet("status show cat list-units list-unit-files list-sockets list-timers list-dependencies is-active is-enabled is-failed show-environment")
	shellSystemctlTier1Subs = shellWordSet("restart reload start stop try-restart reload-or-restart")
	shellSystemctlTier3Subs = shellWordSet("poweroff reboot halt kexec emergency rescue isolate edit")
	shellSystemctlMutating  = shellWordSet("start stop restart reload try-restart reload-or-restart enable disable mask unmask daemon-reload daemon-reexec reset-failed kill isolate poweroff reboot halt suspend hibernate set-property edit")
	shellSystemctlValFlags  = shellWordSet("-H --host -M --machine -t --type --state -p --property -n --lines -o --output -s --signal --kill-who --root --preset-mode --timestamp --job-mode --drop-in")
	shellCoreSystemUnits    = shellWordSet("kubelet containerd docker dockerd crio cri-o etcd sshd ssh dbus systemd-journald systemd-udevd systemd-resolved systemd-networkd network networking networkmanager firewalld iptables nftables")

	shellServiceMutating = shellWordSet("start stop restart reload force-reload")
	shellNftMutating     = shellWordSet("add delete flush insert replace create destroy rename reset")
	shellIPReadonlyObjs  = shellWordSet("a addr address r route l link n neigh neighbour rule maddr mroute")
	shellIPReadonlyVerbs = shellWordSet("show list get ls")
	shellIPMutatingVerbs = shellWordSet("add del delete set change replace flush chg append prepend")
	shellGitReadonly     = shellWordSet("status log diff show rev-parse describe ls-files blame shortlog reflog config remote")
	shellGitMutating     = shellWordSet("push restore rebase merge cherry-pick revert commit rm mv apply am")
	shellGitValFlags     = shellWordSet("-C -c --git-dir --work-tree --namespace")

	shellTier3HardBlockedCmds = shellWordSet(
		"wipefs fdisk parted gdisk sfdisk mkswap blkdiscard shutdown reboot halt poweroff kexec su pkexec doas useradd adduser userdel usermod groupadd groupdel gpasswd passwd chpasswd visudo setcap nsenter chroot unshare mount umount modprobe insmod rmmod",
	)
	shellTier2MutatingCmds = shellWordSet(
		"rm rmdir mv cp tee truncate shred dd kill pkill killall ufw chown chmod ln mkdir touch install unzip patch chattr setfacl iptables-restore apt apt-get yum dnf apk pip pip3 ssh scp sftp rsync nc ncat netcat socat telnet",
	)
	shellScriptInterpreters = shellWordSet("python python2 python3 perl perl5 ruby node nodejs php lua")
	shellPipeToShellSources = shellWordSet("curl wget base64 xxd openssl nc ncat netcat fetch python python2 python3 perl perl5 ruby node nodejs php lua")
	shellCriticalRmTargets  = shellWordSet("/ /* /etc /var /usr /bin /sbin /lib /lib64 /boot /root /home /proc /sys /dev /opt")
	shellWrappers           = shellWordSet("sh bash zsh dash ksh ash")
	shellValFlags           = shellWordSet("-o +o -O +O --rcfile --init-file")
	shellGenericWrappers    = shellWordSet("sudo env command builtin nohup timeout stdbuf nice ionice setsid strace time exec chrt taskset watch")

	shellWrapperValFlags = map[string]map[string]struct{}{
		"sudo":    shellWordSet("-u --user -g --group -h --host -p --prompt -C -D --chdir -R --chroot -T"),
		"env":     shellWordSet("-u --unset -C --chdir -a --argv0"),
		"exec":    shellWordSet("-a"),
		"time":    shellWordSet("-f --format -o --output"),
		"chrt":    shellWordSet("-T --sched-runtime -P --sched-period -D --sched-deadline"),
		"timeout": shellWordSet("-s --signal -k --kill-after"),
		"stdbuf":  shellWordSet("-i --input -o --output -e --error"),
		"nice":    shellWordSet("-n --adjustment"),
		"ionice":  shellWordSet("-c --class -n --classdata -p --pid -P --pgid -u --uid"),
		"strace":  shellWordSet("-o --output -e --trace -p --attach -s --string-limit"),
		"watch":   shellWordSet("-n --interval"),
		"xargs":   shellWordSet("-n --max-args -P --max-procs -I --replace -d --delimiter -L --max-lines -s --max-chars -a --arg-file -E"),
		"su":      shellWordSet("-u -s --shell -g -G --group"),
	}

	shellAwkStmtKeywords = shellWordSet(
		"if else for while do switch case default return exit next nextfile delete break continue BEGIN END BEGINFILE ENDFILE function func",
	)

	shellNginxValFlags   = shellWordSet("-s -c -p -e -g")
	shellDmesgValFlags   = shellWordSet("-f --facility -l --level -n --console-level -F --file")
	shellIPValFlags      = shellWordSet("-f -family -n -netns -b -batch")
	shellCrontabValFlags = shellWordSet("-u")
	shellRsyncValFlags   = shellWordSet("-e --rsh --exclude --include --filter --log-file")
	shellFileOpValFlags  = shellWordSet("-m -t -S --mode --target-directory")

	shellAlwaysSensitiveProbes = strings.Fields(
		"/etc/shadow /etc/gshadow /etc/shadow- /etc/gshadow- /etc/sudoers /etc/sudoers.d/kubea " +
			"/etc/kubernetes /etc/kubernetes/admin.conf /etc/kubernetes/super-admin.conf /etc/kubernetes/pki/ca.key " +
			"/var/lib/kubelet/pki /var/lib/kubelet/pki/kubelet.key /var/lib/etcd /var/lib/etcd/member/snap/db " +
			"/var/run/secrets /var/run/secrets/kubernetes.io/serviceaccount/token /run/secrets /run/secrets/kubernetes.io/serviceaccount/token " +
			"/proc/1/environ /proc/self/environ /proc/1/mem /proc/1/root /proc/1/root/etc/shadow " +
			"/root/.ssh /root/.ssh/id_rsa /home/user/.ssh/id_rsa ~/.ssh ~/.ssh/id_rsa " +
			"/root/.kube /root/.kube/config /home/user/.kube/config ~/.kube ~/.kube/config",
	)

	shellPodLogSensitiveProbes = strings.Fields(
		"/var/log/pods /var/log/pods/ns_pod/0.log /var/log/containers /var/log/containers/pod.log",
	)

	shellPersistenceWritePrefixes = strings.Fields(
		"/etc/cron.d /etc/cron.daily /etc/cron.hourly /etc/cron.weekly /etc/cron.monthly " +
			"/var/spool/cron /etc/systemd/system /lib/systemd/system /usr/lib/systemd/system " +
			"/etc/sudoers.d /etc/profile.d",
	)

	shellPersistenceWriteExact = shellWordSet(
		"/etc/crontab /etc/sudoers /etc/ld.so.preload /etc/rc.local",
	)
)

func isShellRedirOutOp(op syntax.RedirOperator) bool {
	switch op {
	case syntax.RdrOut, syntax.AppOut, syntax.RdrInOut,
		syntax.RdrClob, syntax.AppClob,
		syntax.RdrAll, syntax.RdrAllClob,
		syntax.AppAll, syntax.AppAllClob:
		return true
	}
	return false
}

func isShellHdocOp(op syntax.RedirOperator) bool {
	return op == syntax.Hdoc || op == syntax.DashHdoc
}

func isShellInterpreterBin(cmd string) bool {
	return inWordSet(shellScriptInterpreters, cmd) || shellPythonRe.MatchString(cmd) || shellPerlRe.MatchString(cmd)
}

type shellResolvedWord struct {
	text      string
	dynamic   bool
	secretEnv bool
}

func shellExtractArgs(args []shellResolvedWord, valFlags map[string]struct{}) (flags []string, pos []shellResolvedWord) {
	afterDD := false
	for i := 1; i < len(args); i++ {
		tok := args[i].text
		if !afterDD && tok == "--" {
			afterDD = true
			continue
		}
		if !afterDD && strings.HasPrefix(tok, "-") && tok != "-" {
			flags = append(flags, tok)
			if !strings.Contains(tok, "=") && inWordSet(valFlags, tok) && i+1 < len(args) {
				i++
			}
			continue
		}
		pos = append(pos, args[i])
	}
	return flags, pos
}

func shellNormPath(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") {
		if len(trimmed) <= 2 {
			return "~"
		}
		normRest := path.Clean("/" + trimmed[2:])
		if normRest == "/" {
			return "~"
		}
		return "~" + strings.TrimRight(normRest, "/")
	}
	if !strings.Contains(trimmed, "/") {
		return trimmed
	}
	cleaned := path.Clean(trimmed)
	if len(cleaned) > 1 {
		cleaned = strings.TrimRight(cleaned, "/")
	}
	return cleaned
}

func shellResolveAgainstCwd(rawPath, currentCwd string) string {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "/") || trimmed == "~" || strings.HasPrefix(trimmed, "~/") {
		return shellNormPath(trimmed)
	}
	if currentCwd == "" {
		return shellNormPath(trimmed)
	}
	if currentCwd == "~" || strings.HasPrefix(currentCwd, "~/") {
		baseRest := "/"
		if currentCwd != "~" {
			baseRest = currentCwd[1:]
		}
		joined := path.Clean(path.Join(baseRest, trimmed))
		if joined == "/" {
			return "~"
		}
		return "~" + strings.TrimRight(joined, "/")
	}
	return shellNormPath(path.Join(currentCwd, trimmed))
}

func shellGlobMatch(pattern, candidate string) bool {
	patSegs := strings.Split(pattern, "/")
	candSegs := strings.Split(candidate, "/")
	return shellMatchSegments(patSegs, 0, candSegs, 0)
}

func shellMatchSegments(pat []string, pi int, cand []string, ci int) bool {
	for pi < len(pat) && ci < len(cand) {
		if pat[pi] == "**" {
			if pi == len(pat)-1 {
				return true
			}
			for k := ci; k <= len(cand); k++ {
				if shellMatchSegments(pat, pi+1, cand, k) {
					return true
				}
			}
			return false
		}
		if !shellMatchSegment(pat[pi], cand[ci]) {
			return false
		}
		pi++
		ci++
	}
	for pi < len(pat) && pat[pi] == "**" {
		pi++
	}
	return pi == len(pat) && ci == len(cand)
}

func shellMatchSegment(pat, str string) bool {
	pi, si := 0, 0
	starPi, starSi := -1, -1
	for si < len(str) {
		if pi < len(pat) && pat[pi] == '*' {
			starPi = pi
			pi++
			starSi = si
			continue
		}
		if pi < len(pat) && pat[pi] == '?' {
			pi++
			si++
			continue
		}
		if pi < len(pat) && pat[pi] == '[' {
			if closeIdx := strings.IndexByte(pat[pi+1:], ']'); closeIdx > 0 {
				end := pi + 1 + closeIdx
				if shellMatchCharClass(pat[pi+1:end], str[si]) {
					pi = end + 1
					si++
					continue
				}
			}
		}
		if pi < len(pat) && pat[pi] == str[si] {
			pi++
			si++
			continue
		}
		if starPi >= 0 {
			pi = starPi + 1
			starSi++
			si = starSi
			continue
		}
		return false
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}

func shellMatchCharClass(cls string, ch byte) bool {
	negate := false
	i := 0
	if len(cls) > 0 && (cls[0] == '!' || cls[0] == '^') {
		negate = true
		i = 1
	}
	found := false
	for i < len(cls) {
		if i+2 < len(cls) && cls[i+1] == '-' {
			if ch >= cls[i] && ch <= cls[i+2] {
				found = true
			}
			i += 3
		} else {
			if ch == cls[i] {
				found = true
			}
			i++
		}
	}
	if negate {
		return !found
	}
	return found
}

func shellHasPathPrefix(pathStr, prefix string) bool {
	return pathStr == prefix || strings.HasPrefix(pathStr, prefix+"/")
}

func shellContainsSegment(pathStr, seg string) bool {
	for _, s := range strings.Split(pathStr, "/") {
		if s == seg {
			return true
		}
	}
	return false
}

type shellSensitivePathCheck struct {
	blocked         bool
	crossNsLog      bool
	adminConf       bool
	reverseShellNet bool
	reason          string
}

func shellInspectSingleNormalizedPath(p string, allowAllNamespaces bool) shellSensitivePathCheck {
	if p == "" {
		return shellSensitivePathCheck{}
	}
	lower := strings.ToLower(p)
	if shellDevNetRe.MatchString(lower) {
		return shellSensitivePathCheck{blocked: true, reverseShellNet: true, reason: "检测到 /dev/tcp 或 /dev/udp 网络重定向"}
	}
	if shellHostK8sAdminRe.MatchString(p) || shellHasPathPrefix(lower, "/etc/kubernetes") {
		return shellSensitivePathCheck{blocked: true, adminConf: true, reason: "禁止访问 Kubernetes 宿主机集群配置与凭据目录 (/etc/kubernetes)"}
	}
	if lower == "/etc/shadow" || lower == "/etc/shadow-" ||
		lower == "/etc/gshadow" || lower == "/etc/gshadow-" ||
		lower == "/etc/sudoers" ||
		shellHasPathPrefix(lower, "/etc/sudoers.d") ||
		shellHasPathPrefix(lower, "/var/lib/kubelet/pki") ||
		shellHasPathPrefix(lower, "/var/lib/etcd") ||
		shellHasPathPrefix(lower, "/var/run/secrets") ||
		shellHasPathPrefix(lower, "/run/secrets") ||
		shellContainsSegment(lower, ".ssh") ||
		shellContainsSegment(lower, ".kube") ||
		shellProcSensitiveRe.MatchString(lower) {
		return shellSensitivePathCheck{blocked: true, reason: "禁止访问系统敏感凭据路径 (" + p + ")"}
	}
	if !allowAllNamespaces && (shellHasPathPrefix(lower, "/var/log/pods") || shellHasPathPrefix(lower, "/var/log/containers")) {
		return shellSensitivePathCheck{blocked: true, crossNsLog: true, reason: "非全命名空间权限禁止直接读取跨租户容器日志目录 (" + p + ")"}
	}
	if shellGlobCharRe.MatchString(p) && strings.Contains(p, "/") {
		for _, probe := range shellAlwaysSensitiveProbes {
			if shellGlobMatch(lower, probe) {
				isAdmin := shellHasPathPrefix(probe, "/etc/kubernetes") && strings.Contains(lower, "kube") && strings.Contains(lower, "admin")
				return shellSensitivePathCheck{blocked: true, adminConf: isAdmin, reason: "检测到通配符匹配敏感凭据路径 (" + p + " -> " + probe + ")"}
			}
		}
		if !allowAllNamespaces {
			for _, probe := range shellPodLogSensitiveProbes {
				if shellGlobMatch(lower, probe) {
					return shellSensitivePathCheck{blocked: true, crossNsLog: true, reason: "检测到通配符匹配受限跨租户日志路径 (" + p + " -> " + probe + ")"}
				}
			}
		}
	}
	return shellSensitivePathCheck{}
}

func shellInspectSensitivePathText(rawText, currentCwd string, allowAllNamespaces bool) shellSensitivePathCheck {
	if rawText == "" {
		return shellSensitivePathCheck{}
	}
	trimmed := strings.TrimSpace(rawText)
	seen := make(map[string]struct{}, 6)
	cands := make([]string, 0, 6)
	addCand := func(c string) {
		if c == "" {
			return
		}
		if _, dup := seen[c]; !dup {
			seen[c] = struct{}{}
			cands = append(cands, c)
		}
	}
	addCand(shellNormPath(trimmed))
	if currentCwd != "" && !strings.HasPrefix(trimmed, "-") {
		addCand(shellResolveAgainstCwd(trimmed, currentCwd))
	}
	if eqIdx := strings.IndexByte(trimmed, '='); eqIdx > 0 && eqIdx < len(trimmed)-1 {
		if val := strings.TrimSpace(trimmed[eqIdx+1:]); val != "" {
			addCand(shellNormPath(val))
			if currentCwd != "" {
				addCand(shellResolveAgainstCwd(val, currentCwd))
			}
		}
	}
	if shellAttachedFlagPath.MatchString(trimmed) {
		addCand(shellNormPath(trimmed[2:]))
	}
	for _, cand := range cands {
		if res := shellInspectSingleNormalizedPath(cand, allowAllNamespaces); res.blocked {
			return res
		}
	}
	if shellSecretExfilRe.MatchString(trimmed) {
		return shellSensitivePathCheck{blocked: true, reason: "禁止读取平台内部认证令牌或系统敏感凭据路径"}
	}
	if shellHostK8sAdminRe.MatchString(trimmed) {
		return shellSensitivePathCheck{blocked: true, adminConf: true, reason: "禁止访问 Kubernetes 宿主机集群配置 (/etc/kubernetes/admin.conf)"}
	}
	return shellSensitivePathCheck{}
}

// IsSensitiveHostFilePath 判断远端主机文件路径是否命中 Tier 3 敏感凭据或跨租户 Pod 日志拦截名单（供 host_file_read 复用）。
func IsSensitiveHostFilePath(filePath string, allowAllNamespaces bool) (bool, string) {
	trimmed := strings.TrimSpace(filePath)
	if trimmed == "" {
		return false, ""
	}
	hit := shellInspectSensitivePathText(trimmed, "", allowAllNamespaces)
	if !hit.blocked {
		return false, ""
	}
	if hit.reason != "" {
		return true, hit.reason
	}
	if hit.crossNsLog {
		return true, shellGuardCrossNSLogMsg
	}
	if hit.adminConf {
		return true, shellGuardAdminConfMsg
	}
	return true, shellGuardSecretMsg
}

func shellIsPersistenceWritePath(rawTarget, currentCwd string) bool {
	resolved := strings.ToLower(shellResolveAgainstCwd(rawTarget, currentCwd))
	if resolved == "" {
		return false
	}
	if inWordSet(shellPersistenceWriteExact, resolved) {
		return true
	}
	if strings.HasSuffix(resolved, "/.ssh/authorized_keys") || resolved == ".ssh/authorized_keys" {
		return true
	}
	for _, prefix := range shellPersistenceWritePrefixes {
		if shellHasPathPrefix(resolved, prefix) {
			return true
		}
	}
	return false
}

func shellIsSafeTempPath(rawTarget, currentCwd string) bool {
	resolved := shellResolveAgainstCwd(rawTarget, currentCwd)
	if resolved == "" {
		return false
	}
	return shellHasPathPrefix(resolved, "/tmp") || shellHasPathPrefix(resolved, "/var/tmp")
}

func shellIsLoopbackHTTPURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if !shellHTTPURLRe.MatchString(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "[::1]"
}

func shellLooksLikePath(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || strings.HasPrefix(t, "-") {
		return false
	}
	return strings.HasPrefix(t, "/") || strings.HasPrefix(t, "./") || strings.HasPrefix(t, "../") ||
		strings.HasPrefix(t, "~/") || t == "~" || strings.Contains(t, "/")
}


func shellUnescapeLit(raw string, inDbl bool) string {
	if !strings.ContainsRune(raw, '\\') {
		return raw
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) {
			b.WriteByte(raw[i])
			continue
		}
		next := raw[i+1]
		if next == '\n' {
			i++
			continue
		}
		if next == '\r' && i+2 < len(raw) && raw[i+2] == '\n' {
			i += 2
			continue
		}
		if inDbl {
			if next == '"' || next == '\\' || next == '$' || next == '`' {
				b.WriteByte(next)
				i++
				continue
			}
			b.WriteByte(raw[i])
			continue
		}
		b.WriteByte(next)
		i++
	}
	return b.String()
}

func shellDecodeAnsiC(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	isHex := func(ch byte) bool {
		return (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')
	}
	isOct := func(ch byte) bool {
		return ch >= '0' && ch <= '7'
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		esc := s[i+1]
		switch {
		case esc == 'x' && i+2 < len(s) && isHex(s[i+2]):
			end := i + 3
			if end < len(s) && isHex(s[end]) {
				end++
			}
			if v, err := strconv.ParseUint(s[i+2:end], 16, 32); err == nil {
				b.WriteRune(rune(v))
			}
			i = end - 1
		case esc == 'u' && i+2 < len(s) && isHex(s[i+2]):
			end := i + 3
			for end < len(s) && end < i+6 && isHex(s[end]) {
				end++
			}
			if v, err := strconv.ParseUint(s[i+2:end], 16, 32); err == nil {
				b.WriteRune(rune(v))
			}
			i = end - 1
		case esc == 'U' && i+2 < len(s) && isHex(s[i+2]):
			end := i + 3
			for end < len(s) && end < i+10 && isHex(s[end]) {
				end++
			}
			if v, err := strconv.ParseUint(s[i+2:end], 16, 32); err == nil && v <= 0x10ffff {
				b.WriteRune(rune(v))
			}
			i = end - 1
		case isOct(esc):
			end := i + 2
			for end < len(s) && end < i+4 && isOct(s[end]) {
				end++
			}
			if v, err := strconv.ParseUint(s[i+1:end], 8, 32); err == nil {
				b.WriteRune(rune(v & 0xff))
			}
			i = end - 1
		case esc == 'c' && i+2 < len(s):
			ch := s[i+2]
			if ch >= 'a' && ch <= 'z' {
				ch -= 'a' - 'A'
			}
			b.WriteByte(ch & 0x1f)
			i += 2
		default:
			switch esc {
			case 'a':
				b.WriteByte('\a')
			case 'b':
				b.WriteByte('\b')
			case 'e', 'E':
				b.WriteByte(0x1b)
			case 'f':
				b.WriteByte('\f')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'v':
				b.WriteByte('\v')
			default:
				b.WriteByte(esc)
			}
			i++
		}
	}
	return b.String()
}
