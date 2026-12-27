import {
  BinCmdOperator,
  LangVariant,
  parse,
  type ArithmExpr,
  type Command,
  type File,
  type Redirect,
  type Stmt,
  type TestExpr,
  type Word,
  type WordPart,
} from 'sh-syntax/sync';
import {
  classifyLeafCommand,
  extractArgs,
  isInterpreterBin,
  isOutFile,
  type ResolvedWord,
} from './commandRules.ts';
import {
  consumeShortCluster,
  inspectSensitivePathText,
  isPersistenceWritePath,
  looksLikePath,
  matchLongOpt,
  resolveAgainstCwd,
} from './pathGuard.ts';
import {
  ADMIN_CONF_MSG,
  ANSI_C_MAP,
  BOTH_BYPASS_MSG,
  CATASTROPHIC_MSG,
  CROSS_NS_LOG_MSG,
  FORK_BOMB_RE,
  GENERIC_WRAPPERS,
  K8S_MUT_MSG,
  MAX_AST_DEPTH,
  MAX_BASH_INPUT_BYTES,
  MAX_PARSE_MS,
  MAX_WRAPPER_DEPTH,
  PIPE_TO_SHELL_SOURCES,
  PRIVESC_MSG,
  REDIR_DUP_OUT_OP,
  REDIR_HDOC_OPS,
  REDIR_IN_OP,
  REDIR_OUT_OPS,
  REDIR_WORD_HDOC_OP,
  REVSHELL_MSG,
  SECRET_EXFIL_ENV_NAMES,
  SECRET_MSG,
  SHELL_VAL_FLAGS,
  SHELL_WRAPPERS,
  TIER3_HARD_BLOCKED_CMDS,
  WRAPPER_VAL_FLAGS,
} from './rules.ts';

export { MAX_AST_DEPTH, MAX_BASH_INPUT_BYTES, MAX_PARSE_MS, MAX_WRAPPER_DEPTH };

export type ShellTarget = 'local_bash' | 'host_exec';
export type ShellRiskTier = 0 | 1 | 2 | 3;
export type ShellGuardDecision = 'allow' | 'ask' | 'deny';
export type BashGuardDecision = 'deny' | 'require_once' | 'readonly' | 'unknown';

export interface ShellClassifyOptions {
  target?: ShellTarget;
  isSuperAdmin?: boolean;
  allowAllNamespaces?: boolean;
  maxBytes?: number;
  maxDepth?: number;
  maxWrapperDepth?: number;
  maxParseMs?: number;
}

export interface ShellInspectionReport {
  tier: ShellRiskTier;
  decision: ShellGuardDecision;
  reason: string;
  binaries: string[];
  touchedPaths: string[];
  redirections: string[];
  flags: string[];
  hostK8sBypass: boolean;
  hostK8sBypassReason: string | null;
  hardBlocked: boolean;
  astSummary: string;
  isGrayzone: boolean;
  legacyDecision: BashGuardDecision;
}

export interface BashClassification {
  decision: BashGuardDecision;
  reason?: string;
  mutating: boolean;
  hostK8sBypass: string | null;
  hardBlocked: boolean;
}

export interface BashClassifyOptions {
  maxBytes?: number;
  maxDepth?: number;
  maxWrapperDepth?: number;
  maxParseMs?: number;
}

interface ScanCtx {
  target: ShellTarget;
  isSuperAdmin: boolean;
  allowAllNamespaces: boolean;
  deadline: number;
  maxDepth: number;
  maxWrapperDepth: number;
  tier: ShellRiskTier;
  reason: string;
  isGrayzone: boolean;
  hasExplicitMutation: boolean;
  hasAdminConf: boolean;
  hasK8sBypass: boolean;
  currentCwd: string;
  prevPipeTokens: string[];
  xargsStdinTokens: string[];
  xargsReplaceStr: string;
  binaries: string[];
  touchedPaths: string[];
  redirections: string[];
  flags: string[];
  aborted?: string;
}

let warmedUp = false;
export function warmupBashAstParser(): void {
  if (warmedUp) return;
  try { parse('', { variant: LangVariant.LangBash }); warmedUp = true; } catch { /* surfaced on classify */ }
}

const pushUnique = (arr: string[], val: string, cap = 50): void => {
  if (!val || arr.length >= cap || arr.includes(val)) return;
  arr.push(val);
};

const raiseTier = (
  ctx: ScanCtx,
  tier: ShellRiskTier,
  reason: string,
  opts?: { grayzone?: boolean; explicitMutation?: boolean },
): void => {
  if (tier > ctx.tier) {
    ctx.tier = tier;
    ctx.reason = reason;
    ctx.isGrayzone = Boolean(opts?.grayzone);
    ctx.hasExplicitMutation = Boolean(opts?.explicitMutation);
  } else if (tier === ctx.tier) {
    if (!ctx.reason && reason) ctx.reason = reason;
    if (opts?.explicitMutation) ctx.hasExplicitMutation = true;
    if (opts?.grayzone) ctx.isGrayzone = true;
  }
};

const checkLimits = (ctx: ScanCtx, depth: number): boolean => {
  if (ctx.aborted) return false;
  if (depth > ctx.maxDepth) {
    ctx.aborted = '命令嵌套深度超过安全解析上限，需人工单次确认';
    raiseTier(ctx, 2, ctx.aborted, { grayzone: true });
    return false;
  }
  if (performance.now() > ctx.deadline) {
    ctx.aborted = '命令 AST 解析耗时超过预算上限，需人工单次确认';
    raiseTier(ctx, 2, ctx.aborted, { grayzone: true });
    return false;
  }
  return true;
};

const decodeAnsiC = (s: string): string =>
  s.replace(/\\(?:x([0-9a-fA-F]{1,2})|u([0-9a-fA-F]{1,4})|U([0-9a-fA-F]{1,8})|([0-7]{1,3})|c(.)|(.))/gs,
    (_m, hx, u4, u8, oct, ctrl, ch) => {
      if (hx) return String.fromCodePoint(Number.parseInt(hx, 16));
      if (u4) return String.fromCodePoint(Number.parseInt(u4, 16));
      if (u8) { const cp = Number.parseInt(u8, 16); return cp <= 0x10ffff ? String.fromCodePoint(cp) : ''; }
      if (oct) return String.fromCodePoint(Number.parseInt(oct, 8) & 0xff);
      if (ctrl) return String.fromCodePoint(ctrl.toUpperCase().charCodeAt(0) & 0x1f);
      return ANSI_C_MAP[ch] ?? ch;
    });

const cmdBase = (raw: string): string => {
  const i = raw.lastIndexOf('/');
  return (i >= 0 ? raw.slice(i + 1) : raw).toLowerCase();
};

const checkText = (text: string, ctx: ScanCtx): void => {
  if (!text) return;
  const hit = inspectSensitivePathText(text, ctx.currentCwd, ctx.allowAllNamespaces);
  if (hit.blocked) {
    if (hit.adminConf) ctx.hasAdminConf = true;
    const msg = hit.reverseShellNet
      ? REVSHELL_MSG
      : hit.crossNsLog
        ? CROSS_NS_LOG_MSG
        : hit.adminConf
          ? ADMIN_CONF_MSG
          : SECRET_MSG;
    raiseTier(ctx, 3, msg, { explicitMutation: true });
  }
};

function resolvePart(part: WordPart, ctx: ScanCtx, depth: number, inDbl: boolean, wd: number): ResolvedWord {
  if (!checkLimits(ctx, depth)) return { text: '', dynamic: true, secretEnv: false };
  switch (part.type) {
    case 'Lit': {
      const text = inDbl
        ? part.value.replace(/\\\r?\n/g, '').replace(/\\(["\\$`])/g, '$1')
        : part.value.replace(/\\\r?\n/g, '').replace(/\\(.)/gs, '$1');
      return { text, dynamic: false, secretEnv: false };
    }
    case 'SglQuoted':
      return { text: part.dollar ? decodeAnsiC(part.value) : part.value, dynamic: false, secretEnv: false };
    case 'DblQuoted': {
      let text = ''; let dynamic = false; let secretEnv = false;
      for (const p of part.parts) {
        const r = resolvePart(p, ctx, depth + 1, true, wd);
        text += r.text; dynamic ||= r.dynamic; secretEnv ||= r.secretEnv;
      }
      return { text, dynamic, secretEnv };
    }
    case 'ParamExp': {
      const pName = part.param?.value ?? '';
      const secretEnv = SECRET_EXFIL_ENV_NAMES.has(pName);
      if (secretEnv) raiseTier(ctx, 3, SECRET_MSG, { explicitMutation: true });
      if (part.nestedParam) resolvePart(part.nestedParam, ctx, depth + 1, inDbl, wd);
      if (part.index) visitArithm(part.index, ctx, depth + 1, wd);
      for (const sub of part.subscripts) visitArithm(sub, ctx, depth + 1, wd);
      if (part.slice?.offset) visitArithm(part.slice.offset, ctx, depth + 1, wd);
      if (part.slice?.length) visitArithm(part.slice.length, ctx, depth + 1, wd);
      if (part.exp?.word) resolveWord(part.exp.word, ctx, depth + 1, wd);
      if (part.repl?.orig) resolveWord(part.repl.orig, ctx, depth + 1, wd);
      if (part.repl?.with) resolveWord(part.repl.with, ctx, depth + 1, wd);
      return { text: pName ? `$${pName}` : '$', dynamic: true, secretEnv };
    }
    case 'CmdSubst':
    case 'ProcSubst':
      visitStmts(part.stmts, ctx, depth + 1, wd);
      return { text: '', dynamic: true, secretEnv: false };
    case 'BraceExp': {
      const ts: string[] = []; let dynamic = false; let secretEnv = false;
      for (const el of part.elems) {
        const r = resolveWord(el, ctx, depth + 1, wd);
        ts.push(r.text); dynamic ||= r.dynamic; secretEnv ||= r.secretEnv;
      }
      return { text: ts.join(' '), dynamic, secretEnv };
    }
    case 'ArithmExp':
      if (part.x) visitArithm(part.x, ctx, depth + 1, wd);
      return { text: '', dynamic: true, secretEnv: false };
    default:
      return { text: '', dynamic: true, secretEnv: false };
  }
}

function resolveWord(word: Word, ctx: ScanCtx, depth: number, wd: number): ResolvedWord {
  let text = ''; let dynamic = false; let secretEnv = false;
  for (const part of word.parts) {
    const r = resolvePart(part, ctx, depth + 1, false, wd);
    text += r.text; dynamic ||= r.dynamic; secretEnv ||= r.secretEnv;
  }
  checkText(text, ctx);
  return { text, dynamic, secretEnv };
}

function classifyScript(script: string, dynamic: boolean, ctx: ScanCtx, depth: number, wd: number, label: string): void {
  if (wd >= ctx.maxWrapperDepth) { raiseTier(ctx, 2, `${label} 嵌套层级超过上限，需人工单次确认`, { grayzone: true }); return; }
  if (dynamic || !script.trim()) {
    if (dynamic) raiseTier(ctx, 2, `${label} 执行内容为动态变量，无法静态确定`, { grayzone: true });
    return;
  }
  if (FORK_BOMB_RE.test(script)) { raiseTier(ctx, 3, CATASTROPHIC_MSG, { explicitMutation: true }); return; }
  checkText(script, ctx);
  try { visitStmts(parse(script, { variant: LangVariant.LangBash }).stmts, ctx, depth + 1, wd + 1); }
  catch { raiseTier(ctx, 2, `${label} 内嵌脚本解析失败，需人工单次确认`, { grayzone: true }); }
}

function peekCommandName(cmd: Command | null): string | null {
  if (!cmd || cmd.type !== 'CallExpr' || cmd.args.length === 0) return null;
  const first = cmd.args[0].parts
    .map((p) => (p.type === 'Lit' ? p.value.replace(/\\(.)/gs, '$1') : p.type === 'SglQuoted' ? (p.dollar ? decodeAnsiC(p.value) : p.value) : ''))
    .join('');
  return first ? cmdBase(first) : null;
}

const isShellWrapperStmt = (cmd: Command | null): string | null => {
  const name = peekCommandName(cmd);
  return name && SHELL_WRAPPERS.has(name) ? name : null;
};

function classifyCallArgs(
  args: ResolvedWord[],
  ctx: ScanCtx,
  depth: number,
  wd: number,
  redirs: Redirect[],
  pipedIn = false,
): void {
  if (args.length === 0 || !checkLimits(ctx, depth)) return;
  if (args[0].dynamic || !args[0].text) {
    raiseTier(ctx, 2, '动态命令名（变量或命令替换）无法静态判定，需人工单次确认', { grayzone: true });
    return;
  }
  const cmd = cmdBase(args[0].text);
  pushUnique(ctx.binaries, cmd);
  const rest = args.slice(1);
  const texts = rest.map((a) => a.text);

  for (const a of rest) {
    if (a.text.startsWith('-') && a.text !== '-') pushUnique(ctx.flags, a.text);
    else if (looksLikePath(a.text) || (ctx.currentCwd && !a.dynamic && a.text && cmd !== 'echo' && cmd !== 'printf')) {
      const resolved = resolveAgainstCwd(a.text, ctx.currentCwd);
      if (looksLikePath(resolved)) pushUnique(ctx.touchedPaths, resolved);
    }
  }

  // `cd` / `pushd` working-directory tracking
  if (cmd === 'cd' || cmd === 'pushd') {
    const { pos } = extractArgs(args, new Set());
    if (pos.length === 0) { ctx.currentCwd = '~'; return; }
    if (pos[0].dynamic) {
      ctx.currentCwd = '';
      raiseTier(ctx, 2, `${cmd} 目标路径包含动态变量，需人工单次确认`, { grayzone: true });
      return;
    }
    const nextCwd = resolveAgainstCwd(pos[0].text, ctx.currentCwd);
    ctx.currentCwd = nextCwd;
    pushUnique(ctx.touchedPaths, nextCwd);
    checkText(nextCwd, ctx);
    return;
  }
  if (cmd === 'popd') { ctx.currentCwd = ''; return; }

  // `eval` / `source` / `.`
  if (cmd === 'eval') {
    if (ctx.target === 'host_exec') raiseTier(ctx, 3, REVSHELL_MSG, { explicitMutation: true });
    classifyScript(texts.join(' '), rest.some((a) => a.dynamic), ctx, depth, wd, 'eval');
    return;
  }
  if (cmd === 'source' || cmd === '.') {
    const dyn = rest.some((a) => a.dynamic);
    if (ctx.target === 'host_exec') raiseTier(ctx, 3, REVSHELL_MSG, { explicitMutation: true });
    else raiseTier(ctx, 2, dyn ? `${cmd} 目标脚本为动态变量，需人工单次确认` : `检测到 ${cmd} 执行外部脚本，需人工确认`, { grayzone: dyn, explicitMutation: !dyn });
    return;
  }

  // Shell wrappers (sh, bash, zsh, dash, ksh, ash)
  if (SHELL_WRAPPERS.has(cmd)) {
    let hasC = false;
    let firstNonOpt = -1;
    for (let i = 1; i < args.length; i++) {
      const t = args[i].text;
      if (t === '--' || t === '-') { firstNonOpt = i + 1; break; }
      if (t.length > 1 && (t[0] === '-' || t[0] === '+')) {
        if (!t.startsWith('--')) {
          if (t[0] === '-' && t.indexOf('c', 1) >= 0) hasC = true;
          let oCount = 0;
          for (let k = 1; k < t.length; k++) {
            if (t[k] === 'o' || t[k] === 'O') oCount++;
          }
          if (oCount > 0) i += oCount;
          continue;
        }
        if (SHELL_VAL_FLAGS.has(t) && i + 1 < args.length) i++;
        continue;
      }
      firstNonOpt = i;
      break;
    }
    if (hasC) {
      if (firstNonOpt >= 0 && firstNonOpt < args.length) {
        classifyScript(args[firstNonOpt].text, args[firstNonOpt].dynamic, ctx, depth, wd, `${cmd} -c`);
      } else {
        raiseTier(ctx, 2, `${cmd} -c 缺少可执行脚本参数，需人工单次确认`, { grayzone: true });
      }
      return;
    }
    let sawStaticInput = false;
    for (const r of redirs) {
      if (REDIR_HDOC_OPS.has(r.op) && r.hdoc) {
        const body = resolveWord(r.hdoc, ctx, depth + 1, wd);
        classifyScript(body.text, body.dynamic, ctx, depth, wd, `${cmd} heredoc`);
        sawStaticInput = !body.dynamic;
      } else if (r.op === REDIR_WORD_HDOC_OP && r.word) {
        const body = resolveWord(r.word, ctx, depth + 1, wd);
        classifyScript(body.text, body.dynamic, ctx, depth, wd, `${cmd} <<<`);
        sawStaticInput = !body.dynamic;
      }
    }
    if (!sawStaticInput) {
      const hasPosScript = extractArgs(args, SHELL_VAL_FLAGS).pos.length > 0;
      if (pipedIn && ctx.target === 'host_exec') raiseTier(ctx, 3, REVSHELL_MSG, { explicitMutation: true });
      else raiseTier(ctx, 2, hasPosScript ? `检测到 ${cmd} 执行脚本文件，需人工确认` : `检测到 ${cmd} 从标准输入执行命令，无法静态确定，需人工单次确认`, { grayzone: !hasPosScript, explicitMutation: hasPosScript });
    }
    return;
  }

  // Tier 3 always hard-blocked commands
  if (cmd === 'su') {
    raiseTier(ctx, 3, PRIVESC_MSG, { explicitMutation: true });
    for (let i = 1; i < args.length; i++) {
      if (args[i].text === '-c' && i + 1 < args.length) classifyScript(args[i + 1].text, args[i + 1].dynamic, ctx, depth, wd, 'su -c');
    }
    return;
  }
  if (TIER3_HARD_BLOCKED_CMDS.has(cmd) || /^mkfs(?:\.[a-z0-9]+)?$/.test(cmd)) {
    const isCat = /^(?:mkfs|wipefs|fdisk|parted|gdisk|sfdisk|mkswap|blkdiscard|shutdown|reboot|halt|poweroff|kexec)/.test(cmd);
    raiseTier(ctx, 3, isCat ? CATASTROPHIC_MSG : PRIVESC_MSG, { explicitMutation: true });
    return;
  }
  if ((cmd === 'init' || cmd === 'telinit') && (texts[0] === '0' || texts[0] === '6')) {
    raiseTier(ctx, 3, CATASTROPHIC_MSG, { explicitMutation: true });
    return;
  }

  // Generic wrappers (sudo, env, command, nohup, timeout, taskset, chrt, exec, time, xargs, ...)
  if (GENERIC_WRAPPERS.has(cmd) || cmd === 'xargs') {
    classifyGenericWrapper(cmd, args, ctx, depth, wd, redirs, pipedIn);
    return;
  }

  classifyLeafCommand(cmd, args, redirs, pipedIn, {
    target: ctx.target,
    isSuperAdmin: ctx.isSuperAdmin,
    currentCwd: ctx.currentCwd,
    xargsStdinTokens: ctx.xargsStdinTokens,
    xargsReplaceStr: ctx.xargsReplaceStr,
    markK8sBypass: () => { ctx.hasK8sBypass = true; },
    checkText: (text) => checkText(text, ctx),
    raiseTier: (t, reason, o) => raiseTier(ctx, t, reason, o),
    classifyNestedCall: (inner) => classifyCallArgs(inner, ctx, depth + 1, wd + 1, [], false),
  });
}

function classifyGenericWrapper(
  cmd: string,
  args: ResolvedWord[],
  ctx: ScanCtx,
  depth: number,
  wd: number,
  redirs: Redirect[],
  pipedIn: boolean,
): void {
  if (cmd === 'sudo' && ctx.target === 'host_exec') raiseTier(ctx, 3, PRIVESC_MSG, { explicitMutation: true });
  if (cmd === 'env' && ctx.target === 'host_exec') raiseTier(ctx, 2, '远端主机 env 命令不在 Tier 0 白名单中，需人工确认', { explicitMutation: true });
  if (cmd === 'strace') raiseTier(ctx, 2, '检测到 strace 进程跟踪命令，需人工确认', { explicitMutation: true });
  if (cmd === 'xargs' && (ctx.target === 'host_exec' || pipedIn)) raiseTier(ctx, 2, '检测到 xargs 动态参数展开执行，需人工确认', { explicitMutation: true });

  const savedCwd = ctx.currentCwd;
  let cwdChanged = false;
  const applyChdir = (val: string, dyn: boolean) => {
    cwdChanged = true;
    if (dyn) {
      ctx.currentCwd = '';
      raiseTier(ctx, 2, `${cmd} 切换工作目录目标包含动态变量，需人工单次确认`, { grayzone: true });
      return;
    }
    const nextCwd = resolveAgainstCwd(val, ctx.currentCwd);
    ctx.currentCwd = nextCwd;
    pushUnique(ctx.touchedPaths, nextCwd);
    checkText(nextCwd, ctx);
  };
  const recordOutFile = (val: string, dyn: boolean, label: string) => {
    if (val) {
      pushUnique(ctx.redirections, `>${val}`);
      if (looksLikePath(val)) pushUnique(ctx.touchedPaths, resolveAgainstCwd(val, ctx.currentCwd));
      checkText(val, ctx);
    }
    if (!dyn && isPersistenceWritePath(val, ctx.currentCwd)) {
      raiseTier(ctx, 3, PRIVESC_MSG, { explicitMutation: true });
    } else if (dyn) {
      raiseTier(ctx, 2, `${label} 输出目标为动态变量，需人工单次确认`, { grayzone: true });
    } else if (isOutFile(val)) {
      raiseTier(ctx, 2, `检测到 ${label} 写入输出文件，需人工确认`, { explicitMutation: true });
    }
  };

  const vf = WRAPPER_VAL_FLAGS[cmd] ?? new Set<string>();
  let splitScript: { text: string; dynamic: boolean } | null = null;
  let nonWrapperPidMode = false;
  let commandQueryMode = false;
  let xargsReplaceStr = '';

  let i = 1;
  while (i < args.length) {
    const t = args[i].text;
    if (t === '--') { i++; break; }
    if (cmd === 'env' && (t === '-' || /^[A-Za-z_][A-Za-z0-9_]*=/.test(t))) { i++; continue; }
    if (cmd === 'nice' && /^\+\d+$/.test(t)) { i++; continue; }
    if (!t.startsWith('-') || t === '-') break;

    if (t.startsWith('--')) {
      let m: { val: string; dyn: boolean; adv: number } | null;
      if (cmd === 'env') {
        if ((m = matchLongOpt(args, i, '--split-string'))) { splitScript = { text: m.val, dynamic: m.dyn }; i += m.adv; break; }
        if ((m = matchLongOpt(args, i, '--chdir'))) { applyChdir(m.val, m.dyn); i += m.adv; continue; }
      } else if (cmd === 'time' || cmd === 'strace') {
        if ((m = matchLongOpt(args, i, '--output'))) { recordOutFile(m.val, m.dyn, `${cmd} --output`); i += m.adv; continue; }
      } else if (cmd === 'sudo') {
        if ((m = matchLongOpt(args, i, '--chdir'))) { applyChdir(m.val, m.dyn); i += m.adv; continue; }
      } else if ((cmd === 'taskset' || cmd === 'chrt') && t === '--pid') {
        nonWrapperPidMode = true; i++; continue;
      } else if (cmd === 'ionice' && (t === '--pid' || t === '--pgid' || t === '--uid' || t.startsWith('--pid=') || t.startsWith('--pgid=') || t.startsWith('--uid='))) {
        nonWrapperPidMode = true;
      } else if (cmd === 'xargs') {
        if (t === '--replace') xargsReplaceStr = '{}';
        else if (t.startsWith('--replace=')) xargsReplaceStr = t.slice(10) || '{}';
      }
      i += !t.includes('=') && vf.has(t) ? 2 : 1;
      continue;
    }

    if (cmd === 'env') {
      let stopped = false;
      i += consumeShortCluster(args, i, 'SCua', (ch, val, dyn) => {
        if (ch === 'S') { splitScript = { text: val, dynamic: dyn }; stopped = true; }
        else if (ch === 'C') applyChdir(val, dyn);
        return false;
      });
      if (stopped) break;
    } else if (cmd === 'exec') {
      i += consumeShortCluster(args, i, 'a', () => false);
    } else if (cmd === 'time') {
      i += consumeShortCluster(args, i, 'fo', (ch, val, dyn) => {
        if (ch === 'o') recordOutFile(val, dyn, 'time -o');
        return false;
      });
    } else if (cmd === 'taskset' || cmd === 'chrt') {
      i += consumeShortCluster(args, i, cmd === 'chrt' ? 'TPD' : '', (ch) => {
        if (ch === 'p') nonWrapperPidMode = true;
        return false;
      });
    } else if (cmd === 'timeout') {
      i += consumeShortCluster(args, i, 'sk', () => false);
    } else if (cmd === 'nice') {
      i += consumeShortCluster(args, i, 'n', () => false);
    } else if (cmd === 'stdbuf') {
      i += consumeShortCluster(args, i, 'ioe', () => false);
    } else if (cmd === 'command') {
      i += consumeShortCluster(args, i, '', (ch) => {
        if (ch === 'v' || ch === 'V') commandQueryMode = true;
        return false;
      });
    } else if (cmd === 'xargs') {
      i += consumeShortCluster(args, i, 'nPIdLsaE', (ch, val) => {
        if (ch === 'I') xargsReplaceStr = val;
        else if (ch === 'i') { xargsReplaceStr = val || '{}'; return true; }
        return false;
      });
    } else if (cmd === 'sudo') {
      i += consumeShortCluster(args, i, 'ughpCDRT', (ch, val, dyn) => {
        if (ch === 'D') applyChdir(val, dyn);
        return false;
      });
    } else if (cmd === 'strace') {
      i += consumeShortCluster(args, i, 'oeps', (ch, val, dyn) => {
        if (ch === 'o') recordOutFile(val, dyn, 'strace -o');
        return false;
      });
    } else if (cmd === 'ionice') {
      i += consumeShortCluster(args, i, 'cnpPu', (ch) => {
        if (ch === 'p' || ch === 'P' || ch === 'u') nonWrapperPidMode = true;
        return false;
      });
    } else {
      i += !t.includes('=') && vf.has(t) ? 2 : 1;
    }
  }

  try {
    if (cmd === 'command' && commandQueryMode) return;
    if (nonWrapperPidMode) { raiseTier(ctx, 2, `检测到 ${cmd} 进程属性操作，需人工确认`, { explicitMutation: true }); return; }
    if (cmd === 'env') {
      while (i < args.length && /^[A-Za-z_][A-Za-z0-9_]*=/.test(args[i].text)) i++;
      if (splitScript) { classifyScript(splitScript.text, splitScript.dynamic, ctx, depth, wd, 'env -S'); return; }
    }
    if ((cmd === 'timeout' || cmd === 'taskset' || cmd === 'chrt') && i < args.length) i++;
    if (cwdChanged) {
      for (let k = i; k < args.length; k++) checkText(args[k].text, ctx);
    }
    const prevTokens = ctx.xargsStdinTokens;
    const prevRepl = ctx.xargsReplaceStr;
    if (cmd === 'xargs') {
      const tokens = [...ctx.prevPipeTokens];
      for (const r of redirs) {
        const rw = REDIR_HDOC_OPS.has(r.op) ? r.hdoc : r.op === REDIR_WORD_HDOC_OP ? r.word : null;
        if (rw) {
          const body = resolveWord(rw, ctx, depth + 1, wd);
          if (!body.dynamic) tokens.push(...body.text.trim().split(/\s+/).filter(Boolean));
        }
      }
      if (xargsReplaceStr && tokens.length > 0) {
        for (let k = i; k < args.length; k++) {
          if (args[k].text.includes(xargsReplaceStr)) {
            for (const tok of tokens) checkText(args[k].text.split(xargsReplaceStr).join(tok), ctx);
          }
        }
      }
      ctx.xargsStdinTokens = tokens;
      ctx.xargsReplaceStr = xargsReplaceStr;
    }
    try {
      if (i < args.length) {
        if (cmd === 'sudo') {
          const innerBase = cmdBase(args[i].text);
          if (innerBase === 'su' || innerBase === 'pkexec') raiseTier(ctx, 3, PRIVESC_MSG, { explicitMutation: true });
        }
        classifyCallArgs(args.slice(i), ctx, depth + 1, wd + 1, redirs, false);
      } else if (cmd !== 'time' && cmd !== 'exec' && cmd !== 'command' && cmd !== 'builtin' && cmd !== 'nohup' && cmd !== 'setsid') {
        raiseTier(ctx, 2, `检测到 ${cmd} 命令，需人工确认`, { explicitMutation: true });
      }
    } finally {
      if (cmd === 'xargs') { ctx.xargsStdinTokens = prevTokens; ctx.xargsReplaceStr = prevRepl; }
    }
  } finally {
    if (cwdChanged) ctx.currentCwd = savedCwd;
  }
}

function visitRedirs(redirs: Redirect[], ctx: ScanCtx, depth: number, wd: number): void {
  for (const r of redirs) {
    if (r.hdoc) resolveWord(r.hdoc, ctx, depth + 1, wd);
    if (!r.word) continue;
    const t = resolveWord(r.word, ctx, depth + 1, wd);
    const fd = r.n?.value ?? '';
    if (r.op === REDIR_IN_OP || REDIR_HDOC_OPS.has(r.op) || r.op === REDIR_WORD_HDOC_OP) {
      pushUnique(ctx.redirections, `${fd}<${t.text}`);
      if (looksLikePath(t.text)) pushUnique(ctx.touchedPaths, resolveAgainstCwd(t.text, ctx.currentCwd));
      checkText(t.text, ctx);
      continue;
    }
    if (r.op === REDIR_DUP_OUT_OP && !t.dynamic && /^(?:\d+|-)$/.test(t.text)) {
      pushUnique(ctx.redirections, `${fd}>&${t.text}`);
      continue;
    }
    pushUnique(ctx.redirections, `${fd}>${t.text}`);
    if (looksLikePath(t.text)) pushUnique(ctx.touchedPaths, resolveAgainstCwd(t.text, ctx.currentCwd));
    if (REDIR_OUT_OPS.has(r.op) || r.op === REDIR_DUP_OUT_OP) {
      if (!t.dynamic && isPersistenceWritePath(t.text, ctx.currentCwd)) {
        raiseTier(ctx, 3, PRIVESC_MSG, { explicitMutation: true });
      } else if (t.dynamic || t.text !== '/dev/null') {
        raiseTier(ctx, 2, t.dynamic ? '输出重定向目标为动态变量，需人工单次确认' : '检测到文件输出重定向写操作，需人工确认', { grayzone: t.dynamic, explicitMutation: !t.dynamic });
      }
    }
  }
}

function visitArithm(expr: ArithmExpr, ctx: ScanCtx, depth: number, wd: number): void {
  if (!checkLimits(ctx, depth)) return;
  if (expr.type === 'Word') resolveWord(expr, ctx, depth + 1, wd);
  else if (expr.type === 'BinaryArithm') { if (expr.x) visitArithm(expr.x, ctx, depth + 1, wd); if (expr.y) visitArithm(expr.y, ctx, depth + 1, wd); }
  else if (expr.type === 'UnaryArithm' || expr.type === 'ParenArithm' || expr.type === 'FlagsArithm') { if (expr.x) visitArithm(expr.x, ctx, depth + 1, wd); }
  else if (expr.type === 'CallArithm') for (const a of expr.args) visitArithm(a, ctx, depth + 1, wd);
}

function visitTest(expr: TestExpr, ctx: ScanCtx, depth: number, wd: number): void {
  if (!checkLimits(ctx, depth)) return;
  if (expr.type === 'Word') resolveWord(expr, ctx, depth + 1, wd);
  else if (expr.type === 'BinaryTest') { if (expr.x) visitTest(expr.x, ctx, depth + 1, wd); if (expr.y) visitTest(expr.y, ctx, depth + 1, wd); }
  else if (expr.type === 'UnaryTest' || expr.type === 'ParenTest') { if (expr.x) visitTest(expr.x, ctx, depth + 1, wd); }
}

function collectPipeline(stmt: Stmt): Stmt[] {
  if (stmt.cmd?.type === 'BinaryCmd' && (stmt.cmd.op === BinCmdOperator.Pipe || stmt.cmd.op === BinCmdOperator.PipeAll)) {
    return [...(stmt.cmd.x ? collectPipeline(stmt.cmd.x) : []), ...(stmt.cmd.y ? collectPipeline(stmt.cmd.y) : [])];
  }
  return [stmt];
}

function extractStagePipeTokens(st: Stmt, ctx: ScanCtx, depth: number, wd: number): string[] {
  if (!st.cmd || st.cmd.type !== 'CallExpr' || st.cmd.args.length === 0) return [];
  const name = peekCommandName(st.cmd);
  const tokens: string[] = [];
  if (name === 'echo' || name === 'printf') {
    let decodeEsc = name === 'printf';
    let afterOpts = false;
    for (let i = 1; i < st.cmd.args.length; i++) {
      const w = resolveWord(st.cmd.args[i], ctx, depth + 1, wd);
      if (w.dynamic) continue;
      if (!afterOpts && name === 'echo' && w.text.startsWith('-') && w.text.length > 1) {
        if (w.text.slice(1).includes('e')) decodeEsc = true;
        continue;
      }
      if (!afterOpts && w.text === '--') { afterOpts = true; continue; }
      afterOpts = true;
      const txt = decodeEsc ? decodeAnsiC(w.text) : w.text;
      tokens.push(...txt.trim().split(/\s+/).filter(Boolean));
    }
  } else if (name === 'cat') {
    for (const r of st.redirs) {
      const rw = REDIR_HDOC_OPS.has(r.op) ? r.hdoc : r.op === REDIR_WORD_HDOC_OP ? r.word : null;
      if (rw) {
        const body = resolveWord(rw, ctx, depth + 1, wd);
        if (!body.dynamic) tokens.push(...body.text.trim().split(/\s+/).filter(Boolean));
      }
    }
  }
  return tokens;
}

function visitPipeline(stages: Stmt[], ctx: ScanCtx, depth: number, wd: number): void {
  let sawDangerousPipeSource = false;
  const savedPipeTokens = ctx.prevPipeTokens;
  ctx.prevPipeTokens = [];
  try {
    for (let i = 0; i < stages.length; i++) {
      const st = stages[i];
      const name = peekCommandName(st.cmd);
      if (i > 0 && name) {
        if (SHELL_WRAPPERS.has(name) && sawDangerousPipeSource) raiseTier(ctx, 3, REVSHELL_MSG, { explicitMutation: true });
        if (isInterpreterBin(name) && !ctx.isSuperAdmin) raiseTier(ctx, 3, REVSHELL_MSG, { explicitMutation: true });
      }
      const savedCwd = ctx.currentCwd;
      visitSingleStmt(st, ctx, depth + 1, wd, i > 0);
      ctx.currentCwd = savedCwd;
      ctx.prevPipeTokens = extractStagePipeTokens(st, ctx, depth + 1, wd);
      if (name && PIPE_TO_SHELL_SOURCES.has(name)) sawDangerousPipeSource = true;
    }
  } finally {
    ctx.prevPipeTokens = savedPipeTokens;
  }
}

function visitCmd(cmd: Command | null, ctx: ScanCtx, depth: number, wd: number, redirs: Redirect[], pipedIn = false): void {
  if (!cmd || !checkLimits(ctx, depth)) return;
  switch (cmd.type) {
    case 'CallExpr':
      for (const a of cmd.assigns) {
        if (a.value) resolveWord(a.value, ctx, depth + 1, wd);
        if (a.array) for (const el of a.array.elems) if (el.value) resolveWord(el.value, ctx, depth + 1, wd);
      }
      classifyCallArgs(cmd.args.map((w) => resolveWord(w, ctx, depth + 1, wd)), ctx, depth + 1, wd, redirs, pipedIn);
      break;
    case 'BinaryCmd':
      if (cmd.op === BinCmdOperator.Pipe || cmd.op === BinCmdOperator.PipeAll) {
        visitPipeline([...(cmd.x ? collectPipeline(cmd.x) : []), ...(cmd.y ? collectPipeline(cmd.y) : [])], ctx, depth + 1, wd);
      } else {
        visitStmts([cmd.x, cmd.y].filter((s): s is Stmt => Boolean(s)), ctx, depth + 1, wd);
      }
      break;
    case 'Subshell': { const saved = ctx.currentCwd; visitStmts(cmd.stmts, ctx, depth + 1, wd); ctx.currentCwd = saved; break; }
    case 'Block': visitStmts(cmd.stmts, ctx, depth + 1, wd); break;
    case 'IfClause': visitStmts(cmd.cond, ctx, depth + 1, wd); visitStmts(cmd.then, ctx, depth + 1, wd); if (cmd.else) visitCmd(cmd.else, ctx, depth + 1, wd, []); break;
    case 'WhileClause': visitStmts(cmd.cond, ctx, depth + 1, wd); visitStmts(cmd.do, ctx, depth + 1, wd); break;
    case 'ForClause':
      if (cmd.loop?.type === 'WordIter') for (const it of cmd.loop.items) resolveWord(it, ctx, depth + 1, wd);
      else if (cmd.loop?.type === 'CStyleLoop') for (const ex of [cmd.loop.init, cmd.loop.cond, cmd.loop.post]) if (ex) visitArithm(ex, ctx, depth + 1, wd);
      visitStmts(cmd.do, ctx, depth + 1, wd);
      break;
    case 'CaseClause':
      if (cmd.word) resolveWord(cmd.word, ctx, depth + 1, wd);
      for (const item of cmd.items) { for (const pat of item.patterns) resolveWord(pat, ctx, depth + 1, wd); visitStmts(item.stmts, ctx, depth + 1, wd); }
      break;
    case 'FuncDecl': if (cmd.body) visitStmts([cmd.body], ctx, depth + 1, wd); break;
    case 'TimeClause': case 'CoprocClause': if (cmd.stmt) visitStmts([cmd.stmt], ctx, depth + 1, wd); break;
    case 'TryClause': if (cmd.try) visitStmts(cmd.try.stmts, ctx, depth + 1, wd); if (cmd.always) visitStmts(cmd.always.stmts, ctx, depth + 1, wd); break;
    case 'DeclClause': for (const a of [...cmd.args, ...cmd.assigns]) if (a.value) resolveWord(a.value, ctx, depth + 1, wd); break;
    case 'TestClause': if (cmd.x) visitTest(cmd.x, ctx, depth + 1, wd); break;
    case 'ArithmCmd': if (cmd.x) visitArithm(cmd.x, ctx, depth + 1, wd); break;
    default: break;
  }
}

function visitSingleStmt(st: Stmt, ctx: ScanCtx, depth: number, wd: number, pipedIn: boolean): void {
  if (!checkLimits(ctx, depth)) return;
  if (st.redirs.length > 0 && !isShellWrapperStmt(st.cmd)) visitRedirs(st.redirs, ctx, depth + 1, wd);
  visitCmd(st.cmd, ctx, depth + 1, wd, st.redirs, pipedIn);
  if (st.redirs.length > 0 && isShellWrapperStmt(st.cmd)) visitRedirs(st.redirs, ctx, depth + 1, wd);
}

function visitStmts(stmts: Stmt[], ctx: ScanCtx, depth: number, wd: number): void {
  for (const st of stmts) {
    if (!checkLimits(ctx, depth)) return;
    visitSingleStmt(st, ctx, depth, wd, false);
  }
}

function buildAstSummary(
  target: ShellTarget,
  tier: ShellRiskTier,
  decision: ShellGuardDecision,
  binaries: readonly string[],
  touchedPaths: readonly string[],
  redirections: readonly string[],
  reason: string,
): string {
  const parts = [`tier=${tier}`, `decision=${decision}`, `target=${target}`];
  if (binaries.length > 0) parts.push(`binaries=[${binaries.slice(0, 10).join(',')}]`);
  if (touchedPaths.length > 0) parts.push(`paths=[${touchedPaths.slice(0, 10).join(',')}]`);
  if (redirections.length > 0) parts.push(`redirs=[${redirections.slice(0, 6).join(',')}]`);
  if (reason) parts.push(`reason=${reason}`);
  return parts.join(' ');
}

export function classifyShellCommand(rawCmd: string, opts?: ShellClassifyOptions): ShellInspectionReport {
  const target: ShellTarget = opts?.target ?? 'local_bash';
  const isSuperAdmin = Boolean(opts?.isSuperAdmin);
  const allowAllNamespaces = Boolean(opts?.allowAllNamespaces);
  const cmd = rawCmd.trim();
  if (!cmd) {
    return {
      tier: 0, decision: 'allow', reason: '', binaries: [], touchedPaths: [], redirections: [], flags: [],
      hostK8sBypass: false, hostK8sBypassReason: null, hardBlocked: false,
      astSummary: `tier=0 decision=allow target=${target} (empty)`, isGrayzone: false, legacyDecision: 'readonly',
    };
  }
  const maxBytes = opts?.maxBytes ?? MAX_BASH_INPUT_BYTES;
  if (Buffer.byteLength(cmd, 'utf8') > maxBytes) {
    const reason = `命令长度超过 ${maxBytes} 字节解析上限，需人工单次确认`;
    return {
      tier: 2, decision: 'ask', reason, binaries: [], touchedPaths: [], redirections: [], flags: [],
      hostK8sBypass: false, hostK8sBypassReason: null, hardBlocked: false,
      astSummary: buildAstSummary(target, 2, 'ask', [], [], [], reason), isGrayzone: true, legacyDecision: 'unknown',
    };
  }
  if (FORK_BOMB_RE.test(cmd)) {
    return {
      tier: 3, decision: 'deny', reason: CATASTROPHIC_MSG, binaries: [], touchedPaths: [], redirections: [], flags: [],
      hostK8sBypass: false, hostK8sBypassReason: null, hardBlocked: true,
      astSummary: buildAstSummary(target, 3, 'deny', [], [], [], CATASTROPHIC_MSG), isGrayzone: false, legacyDecision: 'deny',
    };
  }
  const deadline = performance.now() + (opts?.maxParseMs ?? MAX_PARSE_MS);
  let ast: File;
  try {
    ast = parse(cmd, { variant: LangVariant.LangBash });
    warmedUp = true;
  } catch {
    const reason = '命令语法无法被静态解析器识别，按 fail-closed 策略需人工单次确认';
    return {
      tier: 2, decision: 'ask', reason, binaries: [], touchedPaths: [], redirections: [], flags: [],
      hostK8sBypass: false, hostK8sBypassReason: null, hardBlocked: false,
      astSummary: buildAstSummary(target, 2, 'ask', [], [], [], reason), isGrayzone: true, legacyDecision: 'unknown',
    };
  }

  const ctx: ScanCtx = {
    target, isSuperAdmin, allowAllNamespaces, deadline,
    maxDepth: opts?.maxDepth ?? MAX_AST_DEPTH,
    maxWrapperDepth: opts?.maxWrapperDepth ?? MAX_WRAPPER_DEPTH,
    tier: 0, reason: '', isGrayzone: false, hasExplicitMutation: false,
    hasAdminConf: false, hasK8sBypass: false, currentCwd: '',
    prevPipeTokens: [], xargsStdinTokens: [], xargsReplaceStr: '',
    binaries: [], touchedPaths: [], redirections: [], flags: [],
  };
  visitStmts(ast.stmts, ctx, 0, 0);

  const decision: ShellGuardDecision = ctx.tier === 0 ? 'allow' : ctx.tier === 3 ? 'deny' : 'ask';
  const legacyDecision: BashGuardDecision =
    ctx.tier === 0 ? 'readonly' : ctx.tier === 3 ? 'deny' : (ctx.isGrayzone && !ctx.hasExplicitMutation) ? 'unknown' : 'require_once';
  const hostK8sBypassReason =
    ctx.hasAdminConf && ctx.hasK8sBypass
      ? BOTH_BYPASS_MSG
      : ctx.hasAdminConf
        ? ADMIN_CONF_MSG
        : ctx.hasK8sBypass
          ? K8S_MUT_MSG
          : null;
  const hardBlocked = ctx.tier === 3;
  const reason = ctx.reason || (ctx.tier === 0 ? '' : '检测到需人工确认的命令');

  return {
    tier: ctx.tier, decision, reason,
    binaries: ctx.binaries, touchedPaths: ctx.touchedPaths, redirections: ctx.redirections, flags: ctx.flags,
    hostK8sBypass: hostK8sBypassReason !== null, hostK8sBypassReason, hardBlocked,
    astSummary: buildAstSummary(target, ctx.tier, decision, ctx.binaries, ctx.touchedPaths, ctx.redirections, reason),
    isGrayzone: ctx.tier === 2 && (ctx.isGrayzone || !ctx.hasExplicitMutation),
    legacyDecision,
  };
}

/** Backward-compatible local Bash classifier wrapper. */
export function classifyBashCommand(rawCmd: string, opts?: BashClassifyOptions): BashClassification {
  const report = classifyShellCommand(rawCmd, {
    ...opts,
    target: 'local_bash',
    isSuperAdmin: true,
    allowAllNamespaces: true,
  });
  return {
    decision: report.legacyDecision,
    ...(report.reason ? { reason: report.reason } : {}),
    mutating: report.tier > 0,
    hostK8sBypass: report.hostK8sBypassReason,
    hardBlocked: report.hardBlocked,
  };
}

export const detectHostK8sBypassViaAst = (rawCmd: string): string | null =>
  classifyBashCommand(rawCmd).hostK8sBypass;
