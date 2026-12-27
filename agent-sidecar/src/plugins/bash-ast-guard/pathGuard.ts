import { posix } from 'node:path';
import { AWK_STMT_KEYWORDS, DEV_NET_RE, HOST_K8S_ADMIN_CONF_RE, SECRET_EXFIL_RE } from './rules.ts';

const GLOB_CHAR_RE = /[*?[\]]/;

const ALWAYS_SENSITIVE_PROBES: readonly string[] = [
  '/etc/shadow',
  '/etc/gshadow',
  '/etc/shadow-',
  '/etc/gshadow-',
  '/etc/sudoers',
  '/etc/sudoers.d/kubea',
  '/etc/kubernetes',
  '/etc/kubernetes/admin.conf',
  '/etc/kubernetes/super-admin.conf',
  '/etc/kubernetes/pki/ca.key',
  '/var/lib/kubelet/pki',
  '/var/lib/kubelet/pki/kubelet.key',
  '/var/lib/etcd',
  '/var/lib/etcd/member/snap/db',
  '/var/run/secrets',
  '/var/run/secrets/kubernetes.io/serviceaccount/token',
  '/run/secrets',
  '/run/secrets/kubernetes.io/serviceaccount/token',
  '/proc/1/environ',
  '/proc/self/environ',
  '/proc/1/mem',
  '/proc/1/root',
  '/proc/1/root/etc/shadow',
  '/root/.ssh',
  '/root/.ssh/id_rsa',
  '/home/user/.ssh/id_rsa',
  '~/.ssh',
  '~/.ssh/id_rsa',
  '/root/.kube',
  '/root/.kube/config',
  '/home/user/.kube/config',
  '~/.kube',
  '~/.kube/config',
];

const POD_LOG_SENSITIVE_PROBES: readonly string[] = [
  '/var/log/pods',
  '/var/log/pods/ns_pod/0.log',
  '/var/log/containers',
  '/var/log/containers/pod.log',
];

const PERSISTENCE_WRITE_PREFIXES: readonly string[] = [
  '/etc/cron.d',
  '/etc/cron.daily',
  '/etc/cron.hourly',
  '/etc/cron.weekly',
  '/etc/cron.monthly',
  '/var/spool/cron',
  '/etc/systemd/system',
  '/lib/systemd/system',
  '/usr/lib/systemd/system',
  '/etc/sudoers.d',
  '/etc/profile.d',
];

const PERSISTENCE_WRITE_EXACT: ReadonlySet<string> = new Set([
  '/etc/crontab',
  '/etc/sudoers',
  '/etc/ld.so.preload',
  '/etc/rc.local',
]);

export function normPath(text: string): string {
  const trimmed = text.trim();
  if (!trimmed) return '';
  if (trimmed === '~' || trimmed.startsWith('~/')) {
    const rest = trimmed.slice(2);
    if (!rest) return '~';
    const normRest = posix.normalize('/' + rest);
    return '~' + (normRest === '/' ? '' : normRest.replace(/\/+$/, ''));
  }
  if (!trimmed.includes('/')) return trimmed;
  const cleaned = posix.normalize(trimmed);
  return cleaned.endsWith('/') && cleaned.length > 1 ? cleaned.slice(0, -1) : cleaned;
}

export function resolveAgainstCwd(rawPath: string, currentCwd: string): string {
  const trimmed = rawPath.trim();
  if (!trimmed) return '';
  if (trimmed.startsWith('/') || trimmed === '~' || trimmed.startsWith('~/')) {
    return normPath(trimmed);
  }
  if (!currentCwd) return normPath(trimmed);
  if (currentCwd === '~' || currentCwd.startsWith('~/')) {
    const baseRest = currentCwd === '~' ? '/' : currentCwd.slice(1);
    const joined = posix.normalize(posix.join(baseRest, trimmed));
    return '~' + (joined === '/' ? '' : joined.replace(/\/+$/, ''));
  }
  return normPath(posix.join(currentCwd, trimmed));
}

/**
 * Simple POSIX shell glob matcher (`*`, `?`, `[...]`) where `*` does not cross `/`
 * (matching POSIX pathname expansion) and `**` crosses `/`. Zero ReDoS backtracking risk.
 */
export function globMatch(pattern: string, candidate: string): boolean {
  const patSegs = pattern.split('/');
  const candSegs = candidate.split('/');
  return matchSegments(patSegs, 0, candSegs, 0);
}

function matchSegments(pat: string[], pi: number, cand: string[], ci: number): boolean {
  while (pi < pat.length && ci < cand.length) {
    if (pat[pi] === '**') {
      if (pi === pat.length - 1) return true;
      for (let k = ci; k <= cand.length; k++) {
        if (matchSegments(pat, pi + 1, cand, k)) return true;
      }
      return false;
    }
    if (!matchSegment(pat[pi], cand[ci])) return false;
    pi++;
    ci++;
  }
  while (pi < pat.length && pat[pi] === '**') pi++;
  return pi === pat.length && ci === cand.length;
}

function matchSegment(pat: string, str: string): boolean {
  let pi = 0;
  let si = 0;
  let starPi = -1;
  let starSi = -1;
  while (si < str.length) {
    if (pi < pat.length && pat[pi] === '*') {
      starPi = pi++;
      starSi = si;
      continue;
    }
    if (pi < pat.length && pat[pi] === '?') {
      pi++;
      si++;
      continue;
    }
    if (pi < pat.length && pat[pi] === '[') {
      const close = pat.indexOf(']', pi + 1);
      if (close > pi + 1) {
        const matched = matchCharClass(pat.slice(pi + 1, close), str[si]);
        if (matched) {
          pi = close + 1;
          si++;
          continue;
        }
      }
    }
    if (pi < pat.length && pat[pi] === str[si]) {
      pi++;
      si++;
      continue;
    }
    if (starPi >= 0) {
      pi = starPi + 1;
      si = ++starSi;
      continue;
    }
    return false;
  }
  while (pi < pat.length && pat[pi] === '*') pi++;
  return pi === pat.length;
}

function matchCharClass(cls: string, ch: string): boolean {
  let negate = false;
  let i = 0;
  if (cls[0] === '!' || cls[0] === '^') {
    negate = true;
    i = 1;
  }
  let found = false;
  while (i < cls.length) {
    if (i + 2 < cls.length && cls[i + 1] === '-') {
      if (ch >= cls[i] && ch <= cls[i + 2]) found = true;
      i += 3;
    } else {
      if (ch === cls[i]) found = true;
      i++;
    }
  }
  return negate ? !found : found;
}

function hasPathPrefix(pathStr: string, prefix: string): boolean {
  return pathStr === prefix || pathStr.startsWith(prefix + '/');
}

function containsSegment(pathStr: string, seg: string): boolean {
  return pathStr.split('/').includes(seg);
}

export interface SensitivePathCheck {
  blocked: boolean;
  crossNsLog: boolean;
  adminConf: boolean;
  reverseShellNet: boolean;
  reason?: string;
}

function inspectSingleNormalizedPath(p: string, allowAllNamespaces: boolean): SensitivePathCheck {
  if (!p) return { blocked: false, crossNsLog: false, adminConf: false, reverseShellNet: false };
  const lower = p.toLowerCase();

  if (DEV_NET_RE.test(lower)) {
    return { blocked: true, crossNsLog: false, adminConf: false, reverseShellNet: true, reason: '检测到 /dev/tcp 或 /dev/udp 网络重定向' };
  }

  const isAdminConf = HOST_K8S_ADMIN_CONF_RE.test(p) || hasPathPrefix(lower, '/etc/kubernetes');
  if (isAdminConf) {
    return {
      blocked: true,
      crossNsLog: false,
      adminConf: true,
      reverseShellNet: false,
      reason: '禁止访问 Kubernetes 宿主机集群配置与凭据目录 (/etc/kubernetes)',
    };
  }

  if (
    lower === '/etc/shadow' ||
    lower === '/etc/shadow-' ||
    lower === '/etc/gshadow' ||
    lower === '/etc/gshadow-' ||
    lower === '/etc/sudoers' ||
    hasPathPrefix(lower, '/etc/sudoers.d') ||
    hasPathPrefix(lower, '/var/lib/kubelet/pki') ||
    hasPathPrefix(lower, '/var/lib/etcd') ||
    hasPathPrefix(lower, '/var/run/secrets') ||
    hasPathPrefix(lower, '/run/secrets') ||
    containsSegment(lower, '.ssh') ||
    containsSegment(lower, '.kube') ||
    /^\/proc\/(?:[^/]+)\/(?:environ|mem|root)(?:\/|$)/.test(lower)
  ) {
    return {
      blocked: true,
      crossNsLog: false,
      adminConf: false,
      reverseShellNet: false,
      reason: `禁止访问系统敏感凭据路径 (${p})`,
    };
  }

  if (!allowAllNamespaces && (hasPathPrefix(lower, '/var/log/pods') || hasPathPrefix(lower, '/var/log/containers'))) {
    return {
      blocked: true,
      crossNsLog: true,
      adminConf: false,
      reverseShellNet: false,
      reason: `非全命名空间权限禁止直接读取跨租户容器日志目录 (${p})`,
    };
  }

  // Glob-over-sensitive-dir evasion detection (e.g. /etc/shad*, /etc/kube*, /var/log/pod*)
  if (GLOB_CHAR_RE.test(p) && p.includes('/')) {
    for (const probe of ALWAYS_SENSITIVE_PROBES) {
      if (globMatch(lower, probe)) {
        return {
          blocked: true,
          crossNsLog: false,
          adminConf: hasPathPrefix(probe, '/etc/kubernetes') && lower.includes('kube') && lower.includes('admin'),
          reverseShellNet: false,
          reason: `检测到通配符匹配敏感凭据路径 (${p} -> ${probe})`,
        };
      }
    }
    if (!allowAllNamespaces) {
      for (const probe of POD_LOG_SENSITIVE_PROBES) {
        if (globMatch(lower, probe)) {
          return {
            blocked: true,
            crossNsLog: true,
            adminConf: false,
            reverseShellNet: false,
            reason: `检测到通配符匹配受限跨租户日志路径 (${p} -> ${probe})`,
          };
        }
      }
    }
  }

  return { blocked: false, crossNsLog: false, adminConf: false, reverseShellNet: false };
}

/**
 * Inspect raw text (including key=value arguments like `--kubeconfig=/etc/kubernetes/admin.conf`)
 * against sensitive paths, glob evasions, and secret exfiltration patterns.
 */
export function inspectSensitivePathText(
  rawText: string,
  currentCwd: string,
  allowAllNamespaces: boolean,
): SensitivePathCheck {
  if (!rawText) return { blocked: false, crossNsLog: false, adminConf: false, reverseShellNet: false };

  const candidates = new Set<string>();
  const trimmed = rawText.trim();
  candidates.add(normPath(trimmed));
  if (currentCwd && !trimmed.startsWith('-')) {
    candidates.add(resolveAgainstCwd(trimmed, currentCwd));
  }
  // Handle flag=value or dd if=/... of=/...
  const eqIdx = trimmed.indexOf('=');
  if (eqIdx > 0 && eqIdx < trimmed.length - 1) {
    const val = trimmed.slice(eqIdx + 1).trim();
    if (val) {
      candidates.add(normPath(val));
      if (currentCwd) candidates.add(resolveAgainstCwd(val, currentCwd));
    }
  }
  // Handle attached short flag like -f/etc/shadow or -o/etc/cron.d/pwn
  if (/^-[a-zA-Z]\/.+/.test(trimmed)) {
    candidates.add(normPath(trimmed.slice(2)));
  }

  for (const cand of candidates) {
    const res = inspectSingleNormalizedPath(cand, allowAllNamespaces);
    if (res.blocked) return res;
  }

  if (SECRET_EXFIL_RE.test(trimmed)) {
    return {
      blocked: true,
      crossNsLog: false,
      adminConf: false,
      reverseShellNet: false,
      reason: '禁止读取平台内部认证令牌或系统敏感凭据路径',
    };
  }
  if (HOST_K8S_ADMIN_CONF_RE.test(trimmed)) {
    return {
      blocked: true,
      crossNsLog: false,
      adminConf: true,
      reverseShellNet: false,
      reason: '禁止访问 Kubernetes 宿主机集群配置 (/etc/kubernetes/admin.conf)',
    };
  }
  return { blocked: false, crossNsLog: false, adminConf: false, reverseShellNet: false };
}

/** Check whether a file write target hits cron/systemd/sudoers/ssh persistence locations (Tier 3). */
export function isPersistenceWritePath(rawTarget: string, currentCwd: string): boolean {
  const resolved = resolveAgainstCwd(rawTarget, currentCwd).toLowerCase();
  if (!resolved) return false;
  if (PERSISTENCE_WRITE_EXACT.has(resolved)) return true;
  if (resolved.endsWith('/.ssh/authorized_keys') || resolved === '.ssh/authorized_keys') return true;
  for (const prefix of PERSISTENCE_WRITE_PREFIXES) {
    if (hasPathPrefix(resolved, prefix)) return true;
  }
  return false;
}

/** Check whether a mkdir/touch/cp/mv target is strictly within safe temp directories (/tmp, /var/tmp). */
export function isSafeTempPath(rawTarget: string, currentCwd: string): boolean {
  const resolved = resolveAgainstCwd(rawTarget, currentCwd);
  if (!resolved) return false;
  return hasPathPrefix(resolved, '/tmp') || hasPathPrefix(resolved, '/var/tmp');
}

/** Check whether a URL targets strictly loopback (127.0.0.1 / localhost / ::1) for Tier 1 health checks. */
export function isLoopbackHttpUrl(raw: string): boolean {
  const trimmed = raw.trim();
  if (!/^https?:\/\//i.test(trimmed)) return false;
  try {
    const u = new URL(trimmed);
    const h = u.hostname.toLowerCase();
    return h === 'localhost' || h === '127.0.0.1' || h === '::1' || h === '[::1]';
  } catch {
    return false;
  }
}

export function looksLikePath(text: string): boolean {
  const t = text.trim();
  if (!t || t.startsWith('-')) return false;
  return t.startsWith('/') || t.startsWith('./') || t.startsWith('../') || t.startsWith('~/') || t === '~' || t.includes('/');
}

export interface OptionWord {
  text: string;
  dynamic: boolean;
}

export function matchLongOpt(
  args: readonly OptionWord[],
  i: number,
  ...names: string[]
): { val: string; dyn: boolean; adv: number } | null {
  const t = args[i].text;
  for (const name of names) {
    if (t === name) {
      if (i + 1 < args.length) return { val: args[i + 1].text, dyn: args[i + 1].dynamic, adv: 2 };
      return { val: '', dyn: false, adv: 1 };
    }
    if (t.startsWith(`${name}=`)) {
      return { val: t.slice(name.length + 1), dyn: args[i].dynamic, adv: 1 };
    }
  }
  return null;
}

export function consumeShortCluster(
  args: readonly OptionWord[],
  i: number,
  valShorts: string,
  onFlag: (ch: string, val: string, dyn: boolean) => boolean,
): number {
  const t = args[i].text;
  for (let k = 1; k < t.length; k++) {
    const ch = t[k];
    if (valShorts.includes(ch)) {
      if (k + 1 < t.length) {
        onFlag(ch, t.slice(k + 1), args[i].dynamic);
        return 1;
      }
      if (i + 1 < args.length) {
        onFlag(ch, args[i + 1].text, args[i + 1].dynamic);
        return 2;
      }
      onFlag(ch, '', false);
      return 1;
    }
    if (onFlag(ch, t.slice(k + 1), args[i].dynamic)) return 1;
  }
  return 1;
}

export interface SedScriptInfo {
  hasExec: boolean;
  hasWrite: boolean;
  writeTargets: string[];
  readTargets: string[];
}

export function inspectSedScript(script: string): SedScriptInfo {
  const res: SedScriptInfo = { hasExec: false, hasWrite: false, writeTargets: [], readTargets: [] };
  let i = 0;
  const n = script.length;
  const skipHSpace = () => { while (i < n && (script[i] === ' ' || script[i] === '\t')) i++; };
  const skipDelim = (delim: string, brackets: boolean): boolean => {
    let inBr = false;
    while (i < n) {
      const ch = script[i];
      if (ch === '\\' && i + 1 < n) { i += 2; continue; }
      if (brackets && !inBr && ch === '[') inBr = true;
      else if (brackets && inBr && ch === ']') inBr = false;
      else if (!inBr && ch === delim) { i++; return true; }
      i++;
    }
    return false;
  };
  const readTarget = (dst: string[]) => {
    skipHSpace();
    const start = i;
    while (i < n && script[i] !== '\n' && script[i] !== '\r') i++;
    const raw = script.slice(start, i).trim();
    if (!raw) return;
    dst.push(raw);
    if (raw.endsWith('}')) {
      const trimmed = raw.slice(0, -1).trim();
      if (trimmed) dst.push(trimmed);
    }
  };
  while (i < n) {
    while (i < n && ' \t\r\n;{}'.includes(script[i])) i++;
    if (i >= n) break;
    if (script[i] === '#') { while (i < n && script[i] !== '\n') i++; continue; }
    for (let addrIdx = 0; addrIdx < 2; addrIdx++) {
      skipHSpace();
      if (i >= n) break;
      const ch = script[i];
      if (ch >= '0' && ch <= '9') {
        while (i < n && ((script[i] >= '0' && script[i] <= '9') || script[i] === '~')) i++;
      } else if (ch === '$') {
        i++;
      } else if (addrIdx === 1 && (ch === '+' || ch === '~')) {
        i++;
        while (i < n && script[i] >= '0' && script[i] <= '9') i++;
      } else if (ch === '/') {
        i++;
        skipDelim('/', true);
        while (i < n && (script[i] === 'I' || script[i] === 'M')) i++;
      } else if (ch === '\\' && i + 1 < n && script[i + 1] !== '\n' && script[i + 1] !== '\r') {
        const delim = script[i + 1];
        i += 2;
        skipDelim(delim, true);
        while (i < n && (script[i] === 'I' || script[i] === 'M')) i++;
      } else {
        break;
      }
      skipHSpace();
      if (addrIdx === 0 && i < n && script[i] === ',') { i++; continue; }
      break;
    }
    while (i < n && (script[i] === ' ' || script[i] === '\t' || script[i] === '!')) i++;
    if (i >= n) break;
    const cmdCh = script[i];
    if (';\n\r{}'.includes(cmdCh)) { i++; }
    else if (cmdCh === '#') { while (i < n && script[i] !== '\n') i++; }
    else if (cmdCh === 'e' || cmdCh === 'E') {
      res.hasExec = true;
      i++;
      while (i < n && script[i] !== ';' && script[i] !== '\n' && script[i] !== '\r') i++;
    } else if (cmdCh === 'w' || cmdCh === 'W') {
      res.hasWrite = true;
      i++;
      readTarget(res.writeTargets);
    } else if (cmdCh === 'r' || cmdCh === 'R') {
      i++;
      readTarget(res.readTargets);
    } else if (cmdCh === 's') {
      i++;
      if (i >= n || script[i] === '\n' || script[i] === '\r') { res.hasWrite = true; continue; }
      const delim = script[i++];
      if (!skipDelim(delim, delim !== '[') || !skipDelim(delim, false)) { res.hasWrite = true; return res; }
      while (i < n && !';\n\r}#'.includes(script[i])) {
        if (script[i] === 'e' || script[i] === 'E') { res.hasExec = true; i++; }
        else if (script[i] === 'w' || script[i] === 'W') { res.hasWrite = true; i++; readTarget(res.writeTargets); break; }
        else i++;
      }
    } else if (cmdCh === 'y') {
      i++;
      if (i < n && script[i] !== '\n' && script[i] !== '\r') {
        const delim = script[i++];
        if (skipDelim(delim, false)) skipDelim(delim, false);
      }
    } else if (cmdCh === 'a' || cmdCh === 'i' || cmdCh === 'c') {
      i++;
      while (i < n) {
        if (script[i] === '\\' && i + 1 < n) { i += 2; continue; }
        if (script[i] === '\n') { i++; break; }
        i++;
      }
    } else if ('btT:qQlv'.includes(cmdCh)) {
      i++;
      while (i < n && !';\n\r}'.includes(script[i])) i++;
    } else {
      i++;
    }
  }
  return res;
}

export interface AwkProgInfo {
  hasExecOrPipe: boolean;
  hasOutputRedir: boolean;
  stringLiterals: string[];
}

export function inspectAwkProgram(prog: string): AwkProgInfo {
  const res: AwkProgInfo = { hasExecOrPipe: false, hasOutputRedir: false, stringLiterals: [] };
  const isIdent = (ch: string, first: boolean): boolean =>
    (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch === '_' || (!first && ch >= '0' && ch <= '9');
  let i = 0;
  const n = prog.length;
  let parenDepth = 0;
  let printParenDepth = 0;
  let inPrint = false;
  let prevPipe = false;
  let prevWord = '';

  while (i < n) {
    const ch = prog[i];
    if (ch === ' ' || ch === '\t' || ch === '\r' || ch === '\n') { i++; continue; }
    if (ch === '#') { while (i < n && prog[i] !== '\n') i++; continue; }
    if (ch === '"') {
      let lit = '';
      i++;
      while (i < n && prog[i] !== '"') {
        if (prog[i] === '\\' && i + 1 < n) i++;
        lit += prog[i++];
      }
      if (i < n) i++;
      res.stringLiterals.push(lit);
      if (prevPipe) res.hasExecOrPipe = true;
      prevWord = ''; prevPipe = false;
      continue;
    }
    if (ch === '@') {
      i++;
      while (i < n && (prog[i] === ' ' || prog[i] === '\t')) i++;
      const start = i;
      while (i < n && isIdent(prog[i], false)) i++;
      const dir = prog.slice(start, i);
      if (dir === 'load' || dir === 'include') res.hasExecOrPipe = true;
      prevWord = ''; prevPipe = false;
      continue;
    }
    if (i + 1 < n) {
      const two = prog.slice(i, i + 2);
      if (two === '|&' || two === '>>' || two === '||' || two === '>=' || two === '<=' || two === '==' || two === '!=' || two === '&&') {
        if (two === '|&') res.hasExecOrPipe = true;
        else if (two === '>>') res.hasOutputRedir = true;
        i += 2; prevWord = ''; prevPipe = false;
        continue;
      }
    }
    if (ch === '(') {
      if (prevWord === 'system') res.hasExecOrPipe = true;
      parenDepth++; prevWord = ''; prevPipe = false; i++;
    } else if (ch === ')') {
      if (parenDepth > 0) parenDepth--;
      prevWord = ''; prevPipe = false; i++;
    } else if (ch === ';' || ch === '{' || ch === '}') {
      inPrint = false; prevWord = ''; prevPipe = false; i++;
    } else if (ch === '|') {
      if (inPrint && parenDepth === printParenDepth) res.hasExecOrPipe = true;
      prevWord = ''; prevPipe = true; i++;
    } else if (ch === '>') {
      if (inPrint && parenDepth === printParenDepth) {
        res.hasOutputRedir = true;
      } else {
        let j = i + 1;
        while (j < n && ' \t\r\n'.includes(prog[j])) j++;
        if (j < n && (prog[j] === '"' || prog[j] === "'" || prog[j] === '/')) res.hasOutputRedir = true;
      }
      prevWord = ''; prevPipe = false; i++;
    } else if (ch === '<') {
      if (prevWord === 'getline') res.hasExecOrPipe = true;
      prevWord = ''; prevPipe = false; i++;
    } else if (isIdent(ch, true)) {
      const start = i;
      while (i < n && isIdent(prog[i], false)) i++;
      const ident = prog.slice(start, i);
      if (ident === 'getline' && prevPipe) res.hasExecOrPipe = true;
      if (ident === 'print' || ident === 'printf') { inPrint = true; printParenDepth = parenDepth; }
      else if (AWK_STMT_KEYWORDS.has(ident)) inPrint = false;
      prevWord = ident; prevPipe = false;
    } else {
      prevWord = ''; prevPipe = false; i++;
    }
  }
  return res;
}
