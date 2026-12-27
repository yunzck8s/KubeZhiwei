import type { Redirect } from 'sh-syntax/sync';
import {
  consumeShortCluster,
  inspectAwkProgram,
  inspectSedScript,
  isLoopbackHttpUrl,
  isPersistenceWritePath,
  isSafeTempPath,
  matchLongOpt,
  normPath,
  resolveAgainstCwd,
} from './pathGuard.ts';
import {
  CATASTROPHIC_MSG,
  CONTAINER_CMDS,
  CONTAINER_MUTATING,
  CONTAINER_TIER0_SUBS,
  CONTAINER_TIER1_SUBS,
  CONTAINER_VAL_FLAGS,
  CORE_SYSTEM_UNITS,
  CRITICAL_RM_TARGETS,
  GIT_MUTATING,
  GIT_READONLY,
  GIT_VAL_FLAGS,
  HELM_MUTATING,
  HELM_READONLY,
  HELM_VAL_FLAGS,
  IP_MUTATING_VERBS,
  IP_READONLY_OBJS,
  IP_READONLY_VERBS,
  K8S_BYPASS_ALWAYS_CMDS,
  K8S_MUT_MSG,
  KUBECTL_MUTATING,
  KUBECTL_READONLY,
  KUBECTL_VAL_FLAGS,
  NFT_MUTATING,
  PRIVESC_MSG,
  REDIR_HDOC_OPS,
  REDIR_IN_OP,
  REDIR_WORD_HDOC_OP,
  REVSHELL_MSG,
  SCRIPT_INTERPRETERS,
  SERVICE_MUTATING,
  SYSTEMCTL_MUTATING,
  SYSTEMCTL_READONLY,
  SYSTEMCTL_TIER1_SUBS,
  SYSTEMCTL_TIER3_SUBS,
  SYSTEMCTL_VAL_FLAGS,
  TIER0_PURE_READONLY_CMDS,
  TIER2_MUTATING_CMDS,
  words,
} from './rules.ts';

export interface ResolvedWord {
  text: string;
  dynamic: boolean;
  secretEnv: boolean;
}

export interface CommandRuleCallbacks {
  target: 'local_bash' | 'host_exec';
  isSuperAdmin: boolean;
  currentCwd: string;
  xargsStdinTokens?: readonly string[];
  xargsReplaceStr?: string;
  markK8sBypass: () => void;
  checkText: (text: string) => void;
  raiseTier: (tier: 0 | 1 | 2 | 3, reason: string, opts?: { grayzone?: boolean; explicitMutation?: boolean }) => void;
  classifyNestedCall: (args: ResolvedWord[]) => void;
}

export const isInterpreterBin = (cmd: string): boolean =>
  SCRIPT_INTERPRETERS.has(cmd) || /^python(?:\d+(?:\.\d+)*)?$/.test(cmd) || /^perl\d*$/.test(cmd);

export function extractArgs(args: ResolvedWord[], valFlags: Set<string>): { flags: string[]; pos: ResolvedWord[] } {
  const flags: string[] = [];
  const pos: ResolvedWord[] = [];
  let afterDD = false;
  for (let i = 1; i < args.length; i++) {
    const tok = args[i].text;
    if (!afterDD && tok === '--') { afterDD = true; continue; }
    if (!afterDD && tok.startsWith('-') && tok !== '-') {
      flags.push(tok);
      if (!tok.includes('=') && valFlags.has(tok) && i + 1 < args.length) i++;
      continue;
    }
    pos.push(args[i]);
  }
  return { flags, pos };
}

export const isOutFile = (dest: string): boolean => {
  const d = dest.trim();
  return d !== '/dev/null' && d !== '-';
};

function isDangerousRm(
  args: ResolvedWord[],
  currentCwd: string,
  xargsTokens?: readonly string[],
  xargsReplaceStr?: string,
): boolean {
  const { flags, pos } = extractArgs(args, new Set());
  const rec = flags.some((f) => f === '--recursive' || (f.startsWith('-') && !f.startsWith('--') && /[rR]/.test(f.slice(1))));
  if (!rec) return false;
  const isCritical = (rawInput: string): boolean => {
    const raw = rawInput.trim();
    if (!raw) return false;
    const resolved = resolveAgainstCwd(raw, currentCwd);
    return CRITICAL_RM_TARGETS.has(normPath(raw)) || CRITICAL_RM_TARGETS.has(resolved) || raw === '/*';
  };
  for (const p of pos) {
    if (p.dynamic) continue;
    if (isCritical(p.text)) return true;
    if (xargsReplaceStr && p.text.includes(xargsReplaceStr) && xargsTokens) {
      for (const tok of xargsTokens) {
        if (isCritical(p.text.split(xargsReplaceStr).join(tok))) return true;
      }
    }
  }
  if (!xargsReplaceStr && xargsTokens) {
    for (const tok of xargsTokens) {
      if (isCritical(tok)) return true;
    }
  }
  return false;
}

function checkWriteTargetsForPersistence(targets: readonly string[], cb: CommandRuleCallbacks): void {
  for (const t of targets) {
    if (isPersistenceWritePath(t, cb.currentCwd)) {
      cb.raiseTier(3, PRIVESC_MSG, { explicitMutation: true });
    }
  }
}

function checkDynamicArgs(rest: ResolvedWord[], cb: CommandRuleCallbacks, cmd: string): void {
  if (rest.some((a) => a.dynamic)) {
    cb.raiseTier(2, `${cmd} 参数包含动态变量或命令替换，无法静态验证路径安全，需人工单次确认`, { grayzone: true });
  }
}

/**
 * Classify standard (non-wrapper, non-Tier-3-always) binaries using strict positive allowlist for Tier 0,
 * bounded reversible Tier 1 ops, high-risk/grayzone Tier 2, and Tier 3 escalations.
 */
export function classifyLeafCommand(
  cmd: string,
  args: ResolvedWord[],
  redirs: Redirect[],
  pipedIn: boolean,
  cb: CommandRuleCallbacks,
): void {
  const rest = args.slice(1);
  const texts = rest.map((a) => a.text);

  // K8s bypass binaries (kubectl, helm, kubeadm, etcdctl)
  if (K8S_BYPASS_ALWAYS_CMDS.has(cmd)) {
    cb.markK8sBypass();
    cb.raiseTier(cb.isSuperAdmin ? 2 : 3, K8S_MUT_MSG, { explicitMutation: true });
    return;
  }
  if (cmd === 'kubectl' || cmd === 'helm') {
    const isK = cmd === 'kubectl';
    const { pos } = extractArgs(args, isK ? KUBECTL_VAL_FLAGS : HELM_VAL_FLAGS);
    if (cb.target === 'host_exec') {
      cb.markK8sBypass();
      cb.raiseTier(cb.isSuperAdmin ? 2 : 3, K8S_MUT_MSG, { explicitMutation: true });
      return;
    }
    if (pos[0]?.dynamic) {
      cb.raiseTier(2, `${cmd} 子命令为动态变量，需人工单次确认`, { grayzone: true });
      return;
    }
    const v = pos[0]?.text.toLowerCase() ?? '';
    if (isK && v === 'rollout') {
      if (pos[1]?.dynamic) { cb.raiseTier(2, 'kubectl rollout 子命令为动态变量，需人工单次确认', { grayzone: true }); return; }
      const sv = pos[1]?.text.toLowerCase() ?? '';
      if (sv && sv !== 'status' && sv !== 'history') {
        cb.markK8sBypass();
        cb.raiseTier(2, K8S_MUT_MSG, { explicitMutation: true });
      }
      return;
    }
    if ((isK ? KUBECTL_MUTATING : HELM_MUTATING).has(v)) {
      cb.markK8sBypass();
      cb.raiseTier(2, K8S_MUT_MSG, { explicitMutation: true });
      return;
    }
    if (!(isK ? KUBECTL_READONLY : HELM_READONLY).has(v)) {
      cb.raiseTier(2, `未确认只读的 ${cmd} 子命令 (${v || 'empty'})，需人工确认`, { grayzone: true });
    }
    return;
  }

  // Container runtimes (docker, crictl, nerdctl, ctr)
  if (CONTAINER_CMDS.has(cmd)) {
    const { flags, pos } = extractArgs(args, CONTAINER_VAL_FLAGS);
    if (pos[0]?.dynamic) { cb.raiseTier(2, `${cmd} 子命令为动态变量，需人工单次确认`, { grayzone: true }); return; }
    const sub = pos[0]?.text.toLowerCase() ?? '';
    if (cmd === 'crictl' && sub === 'exec') {
      cb.markK8sBypass();
      cb.raiseTier(cb.isSuperAdmin ? 2 : 3, K8S_MUT_MSG, { explicitMutation: true });
      return;
    }
    if (sub === 'stats') {
      if (!flags.includes('--no-stream')) cb.raiseTier(2, `${cmd} stats 缺少 --no-stream 会持续阻塞，需人工确认`, { explicitMutation: true });
      return;
    }
    if (CONTAINER_TIER0_SUBS.has(sub)) return;
    if (CONTAINER_TIER1_SUBS.has(sub)) { cb.raiseTier(1, `常规容器运维操作 ${cmd} ${sub}`, { explicitMutation: true }); return; }
    if (CONTAINER_MUTATING.has(sub) || (sub === 'system' && pos[1]?.text === 'prune')) {
      cb.raiseTier(2, `检测到容器运行时变更命令 ${cmd} ${sub}，需人工确认`, { explicitMutation: true });
      return;
    }
    cb.raiseTier(2, `未识别的容器运行时子命令 ${cmd} ${sub || '(empty)'}，需人工确认`, { grayzone: true });
    return;
  }

  // systemctl / service / nginx
  if (cmd === 'systemctl') {
    const { pos } = extractArgs(args, SYSTEMCTL_VAL_FLAGS);
    if (pos[0]?.dynamic) { cb.raiseTier(2, 'systemctl 子命令为动态变量，需人工单次确认', { grayzone: true }); return; }
    const sub = pos[0]?.text.toLowerCase() ?? '';
    if (SYSTEMCTL_TIER3_SUBS.has(sub)) { cb.raiseTier(3, sub === 'edit' ? PRIVESC_MSG : CATASTROPHIC_MSG, { explicitMutation: true }); return; }
    if (SYSTEMCTL_READONLY.has(sub)) return;
    if (SYSTEMCTL_TIER1_SUBS.has(sub)) {
      const units = pos.slice(1).map((u) => u.text.toLowerCase().replace(/\.service$/, ''));
      const touchesCore = units.length === 0 || units.some((u) => CORE_SYSTEM_UNITS.has(u) || u.startsWith('systemd-'));
      cb.raiseTier(touchesCore ? 2 : 1, touchesCore ? '检测到核心系统服务变更操作，需高危人工确认' : '检测到 systemctl 常规服务变更操作，需人工确认', { explicitMutation: true });
      return;
    }
    if (SYSTEMCTL_MUTATING.has(sub)) { cb.raiseTier(2, '检测到 systemctl 服务配置变更操作，需人工确认', { explicitMutation: true }); return; }
    cb.raiseTier(2, `未识别的 systemctl 子命令 (${sub})，需人工确认`, { grayzone: true });
    return;
  }
  if (cmd === 'service') {
    const { flags, pos } = extractArgs(args, new Set());
    if (flags.includes('--status-all') || (pos.length >= 2 && pos[1].text.toLowerCase() === 'status')) return;
    if (pos.length >= 2 && SERVICE_MUTATING.has(pos[1].text.toLowerCase())) {
      const unit = pos[0].text.toLowerCase().replace(/\.service$/, '');
      cb.raiseTier(CORE_SYSTEM_UNITS.has(unit) ? 2 : 1, '检测到 service 服务变更操作，需人工确认', { explicitMutation: true });
      return;
    }
    cb.raiseTier(2, '检测到 service 操作，需人工确认', { grayzone: true });
    return;
  }
  if (cmd === 'nginx') {
    const { flags } = extractArgs(args, words('-s -c -p -e -g'));
    if (texts.some((t, idx) => t === '-s' && /^(?:reload|reopen)$/i.test(texts[idx + 1] ?? '')) || texts.some((t) => /^-s(?:reload|reopen)$/i.test(t))) {
      cb.raiseTier(1, '常规运维操作 nginx reload', { explicitMutation: true });
      return;
    }
    if (flags.length > 0 && flags.every((f) => /^-(?:t|T|v|V|q)$/.test(f))) return;
    cb.raiseTier(2, '检测到 nginx 进程控制操作，需人工确认', { explicitMutation: true });
    return;
  }

  // journalctl / dmesg / iptables / nft / ip / sysctl / crontab
  if (cmd === 'journalctl') {
    if (texts.some((t) => /^--(?:rotate|flush|relinquish-var|sync|setup-keys|update-catalog)(?:=|$)/.test(t))) {
      cb.raiseTier(2, '检测到 journalctl 日志管理写操作，需人工确认', { explicitMutation: true });
    } else if (texts.some((t) => /^--vacuum-(?:size|time|files)(?:=|$)/.test(t))) {
      cb.raiseTier(1, '常规运维操作 journalctl 日志清理', { explicitMutation: true });
    } else {
      checkDynamicArgs(rest, cb, cmd);
    }
    return;
  }
  if (cmd === 'dmesg') {
    const { flags } = extractArgs(args, words('-f --facility -l --level -n --console-level -F --file'));
    if (flags.some((f) => /^--(?:clear|read-clear|console-off|console-on|console-level)(?:=|$)/.test(f) || /^-[a-zA-Z]*[cCDEn]/.test(f))) {
      cb.raiseTier(2, '检测到 dmesg 清空或修改内核日志缓冲区操作，需人工确认', { explicitMutation: true });
    } else {
      checkDynamicArgs(rest, cb, cmd);
    }
    return;
  }
  if (cmd === 'iptables' || cmd === 'ip6tables') {
    const { flags } = extractArgs(args, new Set());
    if (flags.some((f) => /^-[a-zA-Z]*[FX]/.test(f) || /^--(?:flush|delete-chain)(?:=|$)/.test(f))) { cb.raiseTier(3, CATASTROPHIC_MSG, { explicitMutation: true }); return; }
    if (flags.some((f) => /^-[a-zA-Z]*[ZAIDRPN]/.test(f) || /^--(?:delete|insert|append|replace|policy|new-chain|zero|rename-chain)(?:=|$)/.test(f))) {
      cb.raiseTier(2, '检测到防火墙规则变更操作，需人工确认', { explicitMutation: true }); return;
    }
    if (flags.some((f) => /^-[a-zA-Z]*[LS]/.test(f) || f === '--list' || f === '--list-rules')) return;
    cb.raiseTier(2, '未识别为只读查询的 iptables 操作，需人工确认', { grayzone: true });
    return;
  }
  if (cmd === 'nft') {
    const sub = extractArgs(args, new Set()).pos[0]?.text.toLowerCase() ?? '';
    if (sub === 'flush') { cb.raiseTier(3, CATASTROPHIC_MSG, { explicitMutation: true }); return; }
    if (sub === 'list') return;
    if (NFT_MUTATING.has(sub)) { cb.raiseTier(2, '检测到 nftables 规则变更操作，需人工确认', { explicitMutation: true }); return; }
    cb.raiseTier(2, '未识别为只读查询的 nft 操作，需人工确认', { grayzone: true });
    return;
  }
  if (cmd === 'ip') {
    const { pos } = extractArgs(args, words('-f -family -n -netns -b -batch'));
    const obj = pos[0]?.text.toLowerCase() ?? '';
    const verb = pos[1]?.text.toLowerCase() ?? '';
    if (IP_READONLY_OBJS.has(obj) && (!verb || IP_READONLY_VERBS.has(verb))) return;
    if (IP_MUTATING_VERBS.has(verb)) { cb.raiseTier(2, '检测到网络接口或路由变更操作，需人工确认', { explicitMutation: true }); return; }
    cb.raiseTier(2, '未确认为只读的 ip 命令，需人工确认', { grayzone: true });
    return;
  }
  if (cmd === 'sysctl') {
    const { flags, pos } = extractArgs(args, new Set());
    if (flags.some((f) => f === '--write' || f === '--load' || f === '--system' || /^-[a-zA-Z]*[wpf]/.test(f)) || pos.some((p) => p.text.includes('='))) {
      cb.raiseTier(2, '检测到 sysctl 内核参数修改操作，需人工确认', { explicitMutation: true }); return;
    }
    checkDynamicArgs(rest, cb, cmd);
    return;
  }
  if (cmd === 'crontab') {
    const { flags, pos } = extractArgs(args, words('-u'));
    if (flags.includes('-l') && !flags.some((f) => /^-[a-zA-Z]*[eri]/.test(f)) && pos.length === 0) return;
    cb.raiseTier(3, PRIVESC_MSG, { explicitMutation: true });
    return;
  }

  // sort / sed / awk / find / top / ping
  if (cmd === 'sort') {
    const outTargets: string[] = [];
    for (let i = 1; i < args.length; i++) {
      const t = args[i].text;
      if (t === '-o' || t === '--output') outTargets.push(args[i + 1]?.text ?? '');
      else if (t.startsWith('--output=')) outTargets.push(t.slice(9));
      else if (/^-[a-zA-Z]*o/.test(t) && !t.startsWith('--')) {
        const idx = t.indexOf('o');
        outTargets.push(idx < t.length - 1 ? t.slice(idx + 1) : (args[i + 1]?.text ?? ''));
      }
    }
    if (outTargets.length > 0) {
      checkWriteTargetsForPersistence(outTargets, cb);
      cb.raiseTier(2, '检测到 sort -o 写入输出文件，需人工确认', { explicitMutation: true });
      return;
    }
    checkDynamicArgs(rest, cb, cmd);
    return;
  }
  if (cmd === 'sed') {
    let inPlace = false;
    let hasScriptFile = false;
    let afterDD = false;
    const scripts: string[] = [];
    const scriptFiles: string[] = [];
    const pos: ResolvedWord[] = [];
    for (let i = 1; i < args.length; ) {
      const t = args[i].text;
      if (!afterDD && t === '--') { afterDD = true; i++; continue; }
      if (!afterDD && t.startsWith('--')) {
        let m: { val: string; dyn: boolean; adv: number } | null;
        if (t === '--in-place' || t.startsWith('--in-place=')) { inPlace = true; i++; }
        else if ((m = matchLongOpt(args, i, '--file'))) { hasScriptFile = true; scriptFiles.push(m.val); i += m.adv; }
        else if ((m = matchLongOpt(args, i, '--expression'))) { scripts.push(m.val); i += m.adv; }
        else if ((m = matchLongOpt(args, i, '--line-length'))) { i += m.adv; }
        else { i++; }
        continue;
      }
      if (!afterDD && t.startsWith('-') && t.length > 1) {
        i += consumeShortCluster(args, i, 'efl', (ch, val) => {
          if (ch === 'i') { inPlace = true; return true; }
          if (ch === 'e') scripts.push(val);
          else if (ch === 'f') { hasScriptFile = true; scriptFiles.push(val); }
          return false;
        });
        continue;
      }
      pos.push(args[i++]);
    }
    let fileTargets = pos;
    if (scripts.length === 0 && !hasScriptFile && pos.length > 0) {
      scripts.push(pos[0].text);
      fileTargets = pos.slice(1);
    }
    for (const sf of scriptFiles) cb.checkText(sf);
    if (inPlace) {
      checkWriteTargetsForPersistence(fileTargets.map((p) => p.text), cb);
      cb.raiseTier(2, '检测到 sed 原地修改文件操作，需人工确认', { explicitMutation: true });
    }
    if (hasScriptFile) {
      cb.raiseTier(2, '检测到 sed 从脚本文件加载指令 (-f)，无法静态确认只读，需人工确认', { explicitMutation: true });
    }
    for (const sc of scripts) {
      const info = inspectSedScript(sc);
      checkWriteTargetsForPersistence(info.writeTargets, cb);
      for (const wt of info.writeTargets) cb.checkText(wt);
      for (const rt of info.readTargets) cb.checkText(rt);
      if (info.hasExec || info.hasWrite) {
        cb.raiseTier(2, '检测到 sed 含文件写入或命令执行指令，需人工确认', { explicitMutation: true });
      }
    }
    checkDynamicArgs(rest, cb, cmd);
    return;
  }
  if (cmd === 'awk' || cmd === 'gawk' || cmd === 'mawk') {
    let hasExternalFile = false;
    let hasInplace = false;
    let hasMutFlag = false;
    let afterDD = false;
    const programs: string[] = [];
    const varVals: string[] = [];
    const writeFlagTargets: string[] = [];
    const scriptFiles: string[] = [];
    const pos: ResolvedWord[] = [];
    const addAssign = (s: string) => { const eq = s.indexOf('='); if (eq >= 0) varVals.push(s.slice(eq + 1)); };
    for (let i = 1; i < args.length; ) {
      const t = args[i].text;
      if (!afterDD && t === '--') { afterDD = true; i++; continue; }
      if (!afterDD && t.startsWith('--')) {
        let m: { val: string; dyn: boolean; adv: number } | null;
        if ((m = matchLongOpt(args, i, '--file', '--exec'))) { hasExternalFile = true; scriptFiles.push(m.val); i += m.adv; }
        else if ((m = matchLongOpt(args, i, '--include', '--load'))) { hasMutFlag = true; if (m.val === 'inplace') hasInplace = true; scriptFiles.push(m.val); i += m.adv; }
        else if ((m = matchLongOpt(args, i, '--source'))) { programs.push(m.val); i += m.adv; }
        else if ((m = matchLongOpt(args, i, '--assign'))) { addAssign(m.val); i += m.adv; }
        else if ((m = matchLongOpt(args, i, '--field-separator'))) { i += m.adv; }
        else if (t === '--pretty-print' || t === '--profile' || t.startsWith('--pretty-print=') || t.startsWith('--profile=')) {
          hasMutFlag = true;
          const eq = t.indexOf('=');
          if (eq >= 0) writeFlagTargets.push(t.slice(eq + 1));
          i++;
        } else { i++; }
        continue;
      }
      if (!afterDD && t.startsWith('-') && t.length > 1) {
        i += consumeShortCluster(args, i, 'FvfEeil', (ch, val) => {
          if (ch === 'v') addAssign(val);
          else if (ch === 'f' || ch === 'E') { hasExternalFile = true; scriptFiles.push(val); }
          else if (ch === 'e') programs.push(val);
          else if (ch === 'i' || ch === 'l') { hasMutFlag = true; if (val === 'inplace') hasInplace = true; scriptFiles.push(val); }
          else if (ch === 'o' || ch === 'p') { hasMutFlag = true; if (val) writeFlagTargets.push(val); return true; }
          return false;
        });
        continue;
      }
      pos.push(args[i++]);
    }
    let fileTargets = pos;
    if (programs.length === 0 && !hasExternalFile && pos.length > 0) {
      programs.push(pos[0].text);
      fileTargets = pos.slice(1);
    }
    for (const sf of scriptFiles) cb.checkText(sf);
    checkWriteTargetsForPersistence(writeFlagTargets, cb);
    if (hasInplace) checkWriteTargetsForPersistence(fileTargets.map((p) => p.text), cb);
    if (hasExternalFile || hasMutFlag) {
      cb.raiseTier(2, '检测到 awk 加载外部脚本/扩展或写文件选项，需人工确认', { explicitMutation: true });
    }
    for (const prog of programs) {
      const info = inspectAwkProgram(prog);
      for (const lit of info.stringLiterals) cb.checkText(lit);
      if (info.hasOutputRedir) {
        checkWriteTargetsForPersistence(info.stringLiterals, cb);
        checkWriteTargetsForPersistence(varVals, cb);
      }
      if (info.hasExecOrPipe || info.hasOutputRedir) {
        cb.raiseTier(2, '检测到 awk 执行外部命令或写文件重定向，需人工确认', { explicitMutation: true });
      }
    }
    checkDynamicArgs(rest, cb, cmd);
    return;
  }
  if (cmd === 'find') {
    for (let i = 1; i < args.length; i++) {
      const t = args[i].text;
      if (/^-(?:delete|fls|fprint|fprint0|fprintf)$/.test(t)) {
        cb.raiseTier(2, `find ${t} 会修改或删除文件，需人工确认`, { explicitMutation: true });
      } else if (/^-(?:exec|execdir|ok|okdir)$/.test(t)) {
        if (cb.target === 'host_exec') cb.raiseTier(2, `远端主机 find ${t} 不在 Tier 0 白名单中，需人工确认`, { explicitMutation: true });
        const inner: ResolvedWord[] = [];
        for (let j = i + 1; j < args.length; j++) {
          if (args[j].text === ';' || args[j].text === '+') { i = j; break; }
          inner.push(args[j]);
        }
        if (inner.length > 0) cb.classifyNestedCall(inner);
      }
    }
    checkDynamicArgs(rest, cb, cmd);
    return;
  }
  if (cmd === 'top') {
    if (!texts.some((t) => t === '--batch' || /^-[a-zA-Z]*b/.test(t))) cb.raiseTier(2, 'top 缺少 -b 批处理参数会交互阻塞，需人工确认', { explicitMutation: true });
    return;
  }
  if (cmd === 'ping' || cmd === 'ping6') {
    if (!texts.some((t) => t === '-c' || /^-c\d+/.test(t))) cb.raiseTier(2, 'ping 缺少 -c 次数限制会持续阻塞，需人工确认', { explicitMutation: true });
    else checkDynamicArgs(rest, cb, cmd);
    return;
  }
  if (cmd === 'sleep') {
    const { pos } = extractArgs(args, new Set());
    if (cb.target === 'local_bash' && pos.length > 0 && pos.every((p) => !p.dynamic && /^\d+(?:\.\d+)?[smhd]?$/.test(p.text))) {
      return;
    }
    cb.raiseTier(2, 'sleep 不在远端 Tier 0 白名单中或参数非常量，需人工确认', { grayzone: true });
    return;
  }

  // Interpreters / nc / socat / curl / wget / rsync / git
  if (isInterpreterBin(cmd)) {
    const hasInline =
      (/^python(?:\d+(?:\.\d+)*)?$/.test(cmd) && texts.some((t) => t === '-c' || (t.startsWith('-c') && t.length > 2))) ||
      ((cmd === 'node' || cmd === 'nodejs') && texts.some((t) => /^(?:-e|--eval(?:=|$)|-p|--print(?:=|$))/.test(t))) ||
      ((cmd === 'perl' || cmd === 'perl5' || cmd === 'ruby') && texts.some((t) => /^-[a-zA-Z]*[eEi]/.test(t))) ||
      ((cmd === 'php' || cmd === 'lua') && texts.some((t) => t === '-r' || t === '-e'));
    const hasStdin = pipedIn || redirs.some((r) => REDIR_HDOC_OPS.has(r.op) || r.op === REDIR_WORD_HDOC_OP || r.op === REDIR_IN_OP);
    if (hasInline || hasStdin) {
      cb.raiseTier(cb.isSuperAdmin ? 2 : 3, cb.isSuperAdmin ? `检测到 ${cmd} 内联/标准输入脚本执行，需人工确认` : REVSHELL_MSG, { explicitMutation: true });
      return;
    }
    cb.raiseTier(2, `检测到脚本解释器 ${cmd} 执行，需人工确认`, { explicitMutation: true });
    return;
  }
  if (cmd === 'nc' || cmd === 'ncat' || cmd === 'netcat') {
    const hasExec = texts.some((t) => /^-[a-zA-Z]*[ec]/.test(t) || /^--(?:sh-exec|exec|lua-exec)(?:=|$)/.test(t));
    cb.raiseTier(hasExec ? 3 : 2, hasExec ? REVSHELL_MSG : `检测到网络外联工具 ${cmd}，需人工确认`, { explicitMutation: true });
    return;
  }
  if (cmd === 'socat') {
    const hasExec = texts.some((t) => /\b(?:EXEC|SYSTEM):/i.test(t));
    cb.raiseTier(hasExec ? 3 : 2, hasExec ? REVSHELL_MSG : '检测到 socat 网络转发工具，需人工确认', { explicitMutation: true });
    return;
  }
  if (cmd === 'curl' || cmd === 'wget') {
    let mut = false;
    for (let i = 1; i < args.length; i++) {
      const t = args[i].text;
      if (cmd === 'curl' && (((t === '-X' || t === '--request') && /^(?:POST|PUT|DELETE|PATCH)$/i.test(args[i + 1]?.text ?? '')) || /^(?:-X|--request=)(?:POST|PUT|DELETE|PATCH)$/i.test(t) || /^(?:-d|--data(?:|-raw|-binary|-urlencode|-ascii)|--json|-F|--form(?:|-string)|-T|--upload-file|-O|--remote-name)(?:=|$)/.test(t))) mut = true;
      if (cmd === 'wget' && (/^--(?:post-data|post-file|body-data|body-file)(?:=|$)/.test(t) || /^--method=(?:POST|PUT|DELETE|PATCH)$/i.test(t))) mut = true;
      const isOutOpt = cmd === 'curl' ? (t === '-o' || t === '--output') : (t === '-O' || t === '--output-document');
      if (isOutOpt && i + 1 < args.length && isOutFile(args[i + 1].text)) { checkWriteTargetsForPersistence([args[i + 1].text], cb); mut = true; }
      const attachedVal = cmd === 'curl'
        ? (t.startsWith('--output=') ? t.slice(9) : t.startsWith('-o') && t.length > 2 ? t.slice(2) : null)
        : (t.startsWith('--output-document=') ? t.slice(18) : t.startsWith('-O') && t.length > 2 ? t.slice(2) : null);
      if (attachedVal !== null && isOutFile(attachedVal)) { checkWriteTargetsForPersistence([attachedVal], cb); mut = true; }
    }
    if (mut) { cb.raiseTier(2, `检测到 ${cmd} 写 HTTP 请求或输出写入本地文件，需人工确认`, { explicitMutation: true }); return; }
    if (cb.target === 'host_exec') {
      const urls = texts.filter((t) => /^https?:\/\//i.test(t));
      const allLoopback = cmd === 'curl' && urls.length > 0 && urls.every((u) => isLoopbackHttpUrl(u));
      cb.raiseTier(allLoopback ? 1 : 2, allLoopback ? '远端主机回环健康检查 (curl)' : `远端主机 ${cmd} 外部网络请求，需人工确认`, { explicitMutation: true });
    }
    return;
  }
  if (cmd === 'rsync') {
    const { flags } = extractArgs(args, words('-e --rsh --exclude --include --filter --log-file'));
    if (flags.some((f) => f === '--delete' || f.startsWith('--delete-') || f === '--remove-source-files') || !flags.some((f) => f === '-n' || f === '--dry-run' || f === '--list-only')) {
      cb.raiseTier(2, '检测到 rsync 文件同步或删除操作，需人工确认', { explicitMutation: true }); return;
    }
    if (cb.target === 'host_exec') cb.raiseTier(2, 'rsync 不在远端 Tier 0 白名单中，需人工确认', { explicitMutation: true });
    return;
  }
  if (cmd === 'git') {
    const { pos } = extractArgs(args, GIT_VAL_FLAGS);
    if (pos[0]?.dynamic) { cb.raiseTier(2, 'git 子命令为动态变量，需人工单次确认', { grayzone: true }); return; }
    const s = pos[0]?.text.toLowerCase() ?? '';
    const r0 = pos[1]?.text ?? '';
    if (GIT_MUTATING.has(s) || (s === 'reset' && texts.some((f) => f === '--hard' || f === '--merge' || f === '--keep')) || (s === 'clean' && texts.some((f) => /^-[a-zA-Z]*f/.test(f) || f === '--force')) || (s === 'branch' && texts.some((f) => f === '-D' || f === '-d' || f === '--delete')) || (s === 'checkout' && texts.some((f) => f === '--' || f === '-f' || f === '--force' || f === '-b' || f === '-B')) || (s === 'tag' && texts.some((f) => f === '-d' || f === '--delete')) || (s === 'stash' && r0 !== '' && r0 !== 'list' && r0 !== 'show') || (s === 'worktree' && /^(?:add|remove|prune|move)$/.test(r0))) {
      cb.raiseTier(2, `检测到 git ${s} 变更操作，需人工确认`, { explicitMutation: true }); return;
    }
    if (cb.target === 'host_exec' || (!GIT_READONLY.has(s) && s !== 'branch' && s !== 'tag' && s !== 'stash' && s !== 'checkout')) {
      cb.raiseTier(2, `git ${s || ''} 不在只读白名单中，需人工确认`, { grayzone: cb.target === 'host_exec' });
    }
    return;
  }

  // File/process mutators
  if (cmd === 'rm') {
    const dangerous = isDangerousRm(args, cb.currentCwd, cb.xargsStdinTokens, cb.xargsReplaceStr);
    cb.raiseTier(dangerous ? 3 : 2, dangerous ? CATASTROPHIC_MSG : '检测到删除文件操作 rm，需人工确认', { explicitMutation: true });
    return;
  }
  if (cmd === 'dd') {
    if (texts.some((t) => /^of=\/dev\/(?:sd|nvme|vd|hd|xvd|loop|mmcblk|dm-|md)[a-z0-9]*/i.test(t))) {
      cb.raiseTier(3, CATASTROPHIC_MSG, { explicitMutation: true });
    } else {
      checkWriteTargetsForPersistence(texts.filter((t) => t.startsWith('of=')).map((t) => t.slice(3)), cb);
      cb.raiseTier(2, '检测到 dd 块/文件写入操作，需人工确认', { explicitMutation: true });
    }
    return;
  }
  if (cmd === 'chmod') {
    const isSuid = texts.some((t) => /[ugoa]*\+[^-\s]*s/.test(t) || /^[2467][0-7]{3}$/.test(t));
    cb.raiseTier(isSuid ? 3 : 2, isSuid ? PRIVESC_MSG : '检测到 chmod 权限修改操作，需人工确认', { explicitMutation: true });
    return;
  }
  if (cmd === 'kill') {
    const isSigKill = texts.some((t) => /^-(?:9|KILL|SIGKILL)$/i.test(t) || (t === '-s' && /^(?:9|KILL|SIGKILL)$/i.test(texts[texts.indexOf(t) + 1] ?? '')));
    const pids = texts.filter((t) => /^-?\d+$/.test(t) && !t.startsWith('-'));
    const hitsInit = texts.some((t) => t === '1' || t === '-1');
    if (isSigKill && hitsInit) cb.raiseTier(3, CATASTROPHIC_MSG, { explicitMutation: true });
    else if (isSigKill || hitsInit || pids.length === 0) cb.raiseTier(2, '检测到强制终止进程 kill 操作，需人工确认', { explicitMutation: true });
    else cb.raiseTier(1, '常规进程信号控制 kill', { explicitMutation: true });
    return;
  }
  if (cmd === 'mkdir' || cmd === 'touch' || cmd === 'cp' || cmd === 'mv') {
    const { pos } = extractArgs(args, words('-m -t -S --mode --target-directory'));
    const targets = pos.map((p) => p.text);
    checkWriteTargetsForPersistence(targets, cb);
    const dests = cmd === 'cp' || cmd === 'mv' ? targets.slice(-1) : targets;
    const allSafeTmp = dests.length > 0 && pos.every((p) => !p.dynamic) && dests.every((d) => isSafeTempPath(d, cb.currentCwd));
    cb.raiseTier(allSafeTmp ? 1 : 2, allSafeTmp ? `常规临时目录文件操作 ${cmd}` : `检测到文件/目录写操作 ${cmd}，需人工确认`, { explicitMutation: true });
    return;
  }
  if (cmd === 'tee' || cmd === 'install') {
    checkWriteTargetsForPersistence(extractArgs(args, new Set()).pos.map((p) => p.text), cb);
    cb.raiseTier(2, `检测到文件写命令 ${cmd}，需人工确认`, { explicitMutation: true });
    return;
  }
  if (cmd === 'tar') {
    if (texts.some((t) => t === '--extract' || t === '--create' || /^-[a-zA-Z]*[xc]/.test(t))) {
      cb.raiseTier(2, '检测到 tar 归档创建或解压操作，需人工确认', { explicitMutation: true }); return;
    }
    if (cb.target === 'host_exec') cb.raiseTier(2, 'tar 不在远端 Tier 0 白名单中，需人工确认', { grayzone: true });
    return;
  }
  if (TIER2_MUTATING_CMDS.has(cmd)) { cb.raiseTier(2, `检测到高风险或文件/系统写命令 ${cmd}，需人工确认`, { explicitMutation: true }); return; }

  // Strict Tier 0 positive allowlist
  if (TIER0_PURE_READONLY_CMDS.has(cmd)) { checkDynamicArgs(rest, cb, cmd); return; }

  // Unrecognized binary -> NEVER Tier 0! Fail-closed to Tier 2 grayzone
  cb.raiseTier(2, `未在只读白名单中的命令 ${cmd}，按 fail-closed 策略需人工单次确认`, { grayzone: true });
}
