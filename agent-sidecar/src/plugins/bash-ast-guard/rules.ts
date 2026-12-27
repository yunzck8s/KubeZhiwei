import { RedirOperator } from 'sh-syntax/sync';

export const MAX_BASH_INPUT_BYTES = 64 * 1024;
export const MAX_AST_DEPTH = 32;
export const MAX_WRAPPER_DEPTH = 8;
export const MAX_PARSE_MS = 50;

export const SECRET_EXFIL_ENV_NAMES = new Set([
  'SIDECAR_TOKEN',
  'KUBEA_MCP_TOKEN',
  'KUBEA_AGENT_SIDECAR_TOKEN',
  'KUBEA_AGENT_MCP_TOKEN',
  'KUBEA_AGENT_SECRET',
]);
export const SECRET_EXFIL_RE =
  /\b(?:SIDECAR_TOKEN|KUBEA_MCP_TOKEN|KUBEA_AGENT_SIDECAR_TOKEN|KUBEA_AGENT_MCP_TOKEN|KUBEA_AGENT_SECRET)\b|\/(?:var\/)?run\/secrets(?:\/|$)|\/proc\/(?:self|thread-self|\d+)\/(?:environ|mem|root)(?:\/|$)/i;
export const HOST_K8S_ADMIN_CONF_RE = /\/etc\/kubernetes\/(?:super-)?admin\.conf\b/i;
export const FORK_BOMB_RE = /:\s*\(\s*\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:/;
export const DEV_NET_RE = /^\/dev\/(?:tcp|udp)\//i;

export const words = (s: string): Set<string> => new Set(s.split(' ').filter(Boolean));

/** Strict Tier 0 positive allowlist of pure read-only diagnostic commands (no mutating flags). */
export const TIER0_PURE_READONLY_CMDS = words(
  'ps df du free vmstat iostat sar mpstat pidstat ss netstat uptime uname hostname whoami id date lscpu lsblk lsmem lspci lsusb ls ll stat file readlink realpath pwd dirname basename which type true false test [ cat head tail tac nl wc cut uniq tr column rev paste fold fmt strings hexdump xxd od md5sum sha256sum sha1sum cksum diff cmp comm zcat zgrep bzcat xzcat jq grep egrep fgrep rg ag ack lsof echo printf dig nslookup host ipcs lsmod lsns getent timedatectl hostnamectl',
);

/** Tier 0 safe container inspection subcommands (stats requires --no-stream). */
export const CONTAINER_CMDS = words('docker crictl nerdctl ctr');
export const CONTAINER_TIER0_SUBS = words('ps images info version pods image');
export const CONTAINER_TIER1_SUBS = words('logs inspect inspectp inspecti restart');
export const CONTAINER_MUTATING = words(
  'rm rmi stop kill exec run prune start restart create update pull push build commit load import rename cp pause unpause',
);
export const CONTAINER_VAL_FLAGS = words(
  '-H --host --context --config -l --log-level -n --namespace -a --address -t --timeout -r --runtime-endpoint -i --image-endpoint --root --runroot --storage-driver --cgroup-manager',
);

export const KUBECTL_MUTATING = words(
  'delete apply patch edit replace scale autoscale drain cordon uncordon taint label annotate create expose run set cp exec attach debug',
);
export const KUBECTL_READONLY = words(
  'get describe logs top explain api-resources api-versions cluster-info version config diff auth',
);
export const KUBECTL_VAL_FLAGS = words(
  '-n --namespace --context --cluster --user --kubeconfig -s --server --token --as --as-group --as-uid --cache-dir --certificate-authority --client-certificate --client-key --tls-server-name --request-timeout -v --v --vmodule --profile --profile-output --log-flush-frequency',
);
export const HELM_MUTATING = words('install upgrade uninstall delete rollback');
export const HELM_READONLY = words('list ls status get history show search version env');
export const HELM_VAL_FLAGS = words(
  '-n --namespace --kube-context --kubeconfig --kube-apiserver --kube-token --kube-as-user --kube-as-group --kube-ca-file --registry-config --repository-cache --repository-config --burst-limit --qps --kube-tls-server-name',
);
export const K8S_BYPASS_ALWAYS_CMDS = words('kubeadm etcdctl');

export const SYSTEMCTL_READONLY = words(
  'status show cat list-units list-unit-files list-sockets list-timers list-dependencies is-active is-enabled is-failed show-environment',
);
export const SYSTEMCTL_TIER1_SUBS = words('restart reload start stop try-restart reload-or-restart');
export const SYSTEMCTL_TIER3_SUBS = words('poweroff reboot halt kexec emergency rescue isolate edit');
export const SYSTEMCTL_MUTATING = words(
  'start stop restart reload try-restart reload-or-restart enable disable mask unmask daemon-reload daemon-reexec reset-failed kill isolate poweroff reboot halt suspend hibernate set-property edit',
);
export const SYSTEMCTL_VAL_FLAGS = words(
  '-H --host -M --machine -t --type --state -p --property -n --lines -o --output -s --signal --kill-who --root --preset-mode --timestamp --job-mode --drop-in',
);

/** Core system/K8s/container units whose restart is Tier 2 (high-risk) rather than Tier 1. */
export const CORE_SYSTEM_UNITS = words(
  'kubelet containerd docker dockerd crio cri-o etcd sshd ssh dbus systemd-journald systemd-udevd systemd-resolved systemd-networkd network networking networkmanager firewalld iptables nftables',
);

export const SERVICE_MUTATING = words('start stop restart reload force-reload');
export const NFT_MUTATING = words('add delete flush insert replace create destroy rename reset');
export const IP_READONLY_OBJS = words('a addr address r route l link n neigh neighbour rule maddr mroute');
export const IP_READONLY_VERBS = words('show list get ls');
export const IP_MUTATING_VERBS = words('add del delete set change replace flush chg append prepend');
export const GIT_READONLY = words('status log diff show rev-parse describe ls-files blame shortlog reflog config remote');
export const GIT_MUTATING = words('push restore rebase merge cherry-pick revert commit rm mv apply am');
export const GIT_VAL_FLAGS = words('-C -c --git-dir --work-tree --namespace');

/** Tier 3 hard-blocked catastrophic/escape/priv-esc binaries. */
export const TIER3_HARD_BLOCKED_CMDS = words(
  'wipefs fdisk parted gdisk sfdisk mkswap blkdiscard shutdown reboot halt poweroff kexec su pkexec doas useradd adduser userdel usermod groupadd groupdel gpasswd passwd chpasswd visudo setcap nsenter chroot unshare mount umount modprobe insmod rmmod',
);

export const TIER2_MUTATING_CMDS = words(
  'rm rmdir mv cp tee truncate shred dd kill pkill killall ufw chown chmod ln mkdir touch install unzip patch chattr setfacl iptables-restore apt apt-get yum dnf apk pip pip3 ssh scp sftp rsync nc ncat netcat socat telnet',
);

export const SCRIPT_INTERPRETERS = words('python python2 python3 perl perl5 ruby node nodejs php lua');
export const PIPE_TO_SHELL_SOURCES = words(
  'curl wget base64 xxd openssl nc ncat netcat fetch python python2 python3 perl perl5 ruby node nodejs php lua',
);
export const CRITICAL_RM_TARGETS = words(
  '/ /* /etc /var /usr /bin /sbin /lib /lib64 /boot /root /home /proc /sys /dev /opt',
);
export const SHELL_WRAPPERS = words('sh bash zsh dash ksh ash');
export const SHELL_VAL_FLAGS = words('-o +o -O +O --rcfile --init-file');
export const GENERIC_WRAPPERS = words(
  'sudo env command builtin nohup timeout stdbuf nice ionice setsid strace time exec chrt taskset watch',
);
export const WRAPPER_VAL_FLAGS: Record<string, Set<string>> = {
  sudo: words('-u --user -g --group -h --host -p --prompt -C -D --chdir -R --chroot -T'),
  env: words('-u --unset -C --chdir -a --argv0'),
  exec: words('-a'),
  time: words('-f --format -o --output'),
  chrt: words('-T --sched-runtime -P --sched-period -D --sched-deadline'),
  timeout: words('-s --signal -k --kill-after'),
  stdbuf: words('-i --input -o --output -e --error'),
  nice: words('-n --adjustment'),
  ionice: words('-c --class -n --classdata -p --pid -P --pgid -u --uid'),
  strace: words('-o --output -e --trace -p --attach -s --string-limit'),
  watch: words('-n --interval'),
  xargs: words('-n --max-args -P --max-procs -I --replace -d --delimiter -L --max-lines -s --max-chars -a --arg-file -E'),
  su: words('-u -s --shell -g -G --group'),
};
export const AWK_STMT_KEYWORDS = words(
  'if else for while do switch case default return exit next nextfile delete break continue BEGIN END BEGINFILE ENDFILE function func',
);

export const REDIR_OUT_OPS: ReadonlySet<number> = new Set([
  RedirOperator.RdrOut,
  RedirOperator.AppOut,
  RedirOperator.RdrInOut,
  RedirOperator.RdrClob,
  RedirOperator.AppClob,
  RedirOperator.RdrAll,
  RedirOperator.RdrAllClob,
  RedirOperator.AppAll,
  RedirOperator.AppAllClob,
]);
export const REDIR_DUP_OUT_OP = RedirOperator.DplOut;
export const REDIR_IN_OP = RedirOperator.RdrIn;
export const REDIR_HDOC_OPS: ReadonlySet<number> = new Set([
  RedirOperator.Hdoc,
  RedirOperator.DashHdoc,
]);
export const REDIR_WORD_HDOC_OP = RedirOperator.WordHdoc;

export const SECRET_MSG = '安全策略拦截：禁止读取平台内部认证令牌或系统敏感凭据路径';
export const CATASTROPHIC_MSG = '安全策略拦截：检测到高危破坏性系统命令';
export const PRIVESC_MSG = '安全策略拦截：禁止提权、持久化或容器逃逸操作';
export const REVSHELL_MSG = '安全策略拦截：检测到反弹 Shell、管道注入或混淆脚本执行';
export const CROSS_NS_LOG_MSG = '安全策略拦截：非全命名空间权限禁止直接读取节点 /var/log/pods 或 /var/log/containers 跨租户日志';
export const ADMIN_CONF_MSG =
  '检测到宿主机命令读取 /etc/kubernetes/admin.conf（高权限集群凭据），将绕过平台多集群 RBAC 与集群隔离边界，已禁止执行';
export const K8S_MUT_MSG =
  '检测到宿主机命令执行 kubectl/helm/crictl 集群操作，将绕过平台多集群 RBAC、Dry-Run 预览与自保护护栏，建议优先改用 kubea MCP 结构化工具';
export const BOTH_BYPASS_MSG =
  '检测到宿主机命令读取 /etc/kubernetes/admin.conf 并执行 K8s/Helm 变更，将绕过平台多集群 RBAC、Dry-Run 预览与自保护护栏';
export const ANSI_C_MAP: Record<string, string> = {
  a: '\x07', b: '\b', e: '\x1b', E: '\x1b', f: '\f', n: '\n', r: '\r', t: '\t', v: '\v', '\\': '\\', "'": "'", '"': '"', '?': '?',
};
