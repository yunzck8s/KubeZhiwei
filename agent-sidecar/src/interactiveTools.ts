import { lstatSync, realpathSync } from 'node:fs';
import { basename, dirname, join, posix, relative, resolve, sep } from 'node:path';

/**
 * 需要前端向用户呈现交互界面（选题作答 / 方案审阅 / 带外 Secret 凭据录入）的工具。
 * 这类工具绝不能在 bypassPermissions 或 allow_always 下静默自动放行，
 * 否则 AskUserQuestion 会以空答案继续、ExitPlanMode 会跳过方案确认、
 * k8s_prepare_secret_update 会跳过前端安全表单提交与 ticket_id 注入。
 */
export const INTERACTIVE_USER_TOOLS = new Set([
  'AskUserQuestion',
  'ExitPlanMode',
  'mcp__kubea__k8s_prepare_secret_update',
]);

export function isInteractiveUserTool(toolName: string): boolean {
  return INTERACTIVE_USER_TOOLS.has(toolName);
}

/**
 * Auto 模式下本地确定性放行的只读与编排内置工具（不含任何外部写或进程破坏副作用）。
 */
export const SAFE_AUTO_TOOLS = new Set([
  'Read',
  'Glob',
  'Grep',
  'WebFetch',
  'WebSearch',
  'Agent',
  'Task',
  'Skill',
  'ToolSearch',
  'NotebookRead',
  'TaskOutput',
  'TaskStop',
  'EnterPlanMode',
  'ListMcpResourcesTool',
  'ReadMcpResourceTool',
  'ReadMcpResourceDirTool',
]);

function pathExistsOrSymlink(p: string): boolean {
  try {
    lstatSync(p);
    return true;
  } catch {
    return false;
  }
}

/**
 * 沿 dirname 向上找到磁盘上首个已存在的祖先节点并解析 realpathSync，再拼回尾部尚未创建的相对路径。
 * 遇到悬空或循环软链（lstat 成功但 realpath 失败）时返回 null（fail-closed）；
 * 若整条祖先链均不存在（纯虚拟路径单测）则回退返回词法绝对路径。
 */
function resolveWithRealAncestor(baseDir: string, target?: string): string | null {
  const lex = target !== undefined ? resolve(baseDir, target) : resolve(baseDir);
  let cur = lex;
  const tail: string[] = [];

  while (!pathExistsOrSymlink(cur)) {
    const parent = dirname(cur);
    if (parent === cur) return lex;
    tail.unshift(basename(cur));
    cur = parent;
  }

  try {
    const realCur = realpathSync(cur);
    return tail.length > 0 ? join(realCur, ...tail) : realCur;
  } catch {
    return null;
  }
}

/**
 * 校验目标路径是否在指定根目录（realAbs 解析软链祖先后）之内。
 */
export function isWithinRealDir(target: string, baseDir: string): boolean {
  const trimmed = target.trim();
  const base = baseDir.trim();
  if (!trimmed || !base) return false;
  const realBase = resolveWithRealAncestor(base);
  const realAbs = resolveWithRealAncestor(base, trimmed);
  if (!realBase || !realAbs) return false;
  const prefix = realBase.endsWith(sep) ? realBase : realBase + sep;
  return realAbs === realBase || realAbs.startsWith(prefix);
}

/**
 * 判定带路径参数的写工具目标是否落在允许写入的物理目录边界内（解析已有软链祖先防逃逸）：
 * 1. 会话工作区（workspaceCwd）内部全部放行；
 * 2. CLAUDE_CONFIG_DIR 下仅当 allowMemoryWrite 为 true 时精确放行 CLAUDE.md、plans/ 与 memory/；
 * 3. /tmp、../other、settings.json、skills/、软链越界目标与悬空软链一律拒绝。
 */
export function isAllowedWritePath(
  target: string,
  workspaceCwd: string,
  claudeConfigDir?: string,
  allowMemoryWrite = true,
): boolean {
  if (!workspaceCwd?.trim()) return false;
  const trimmed = target.trim();
  if (!trimmed) return false;

  const realCwd = resolveWithRealAncestor(workspaceCwd);
  const realAbs = resolveWithRealAncestor(workspaceCwd, trimmed);
  if (!realCwd || !realAbs) return false;

  const cwdPrefix = realCwd.endsWith(sep) ? realCwd : realCwd + sep;
  if (realAbs === realCwd || realAbs.startsWith(cwdPrefix)) return true;

  if (!allowMemoryWrite) return false;

  const cfg = claudeConfigDir?.trim();
  if (cfg) {
    const realCfg = resolveWithRealAncestor(cfg);
    if (!realCfg) return false;
    if (realAbs === resolve(realCfg, 'CLAUDE.md')) return true;
    const plansPrefix = resolve(realCfg, 'plans') + sep;
    const memoryPrefix = resolve(realCfg, 'memory') + sep;
    if (realAbs.startsWith(plansPrefix) || realAbs.startsWith(memoryPrefix)) return true;
  }

  return false;
}

export const READ_PATH_TOOLS = new Set(['Read', 'Glob', 'Grep', 'NotebookRead']);
export const WRITE_PATH_TOOLS = new Set(['Write', 'Edit', 'MultiEdit', 'NotebookEdit']);

function isSensitiveSystemPath(target: string, workspaceCwd: string): boolean {
  const normalizedRaw = target.replace(/\\/g, '/').trim();
  const resolved = workspaceCwd ? resolve(workspaceCwd, target).replace(/\\/g, '/') : posix.normalize(normalizedRaw);
  for (const p of [normalizedRaw, resolved]) {
    const clean = p.replace(/^[A-Za-z]:/, '');
    if (
      clean === '/proc' ||
      clean.startsWith('/proc/') ||
      clean === '/var/run/secrets' ||
      clean.startsWith('/var/run/secrets/')
    ) {
      return true;
    }
  }
  return false;
}

function extractToolTargetPath(input: Record<string, unknown>): string {
  for (const key of ['file_path', 'notebook_path', 'path'] as const) {
    const val = input[key];
    if (typeof val === 'string' && val.trim()) return val.trim();
  }
  return '';
}

export function isAllowedScopedReadPath(target: string, workspaceCwd: string): boolean {
  if (!workspaceCwd?.trim() || !target?.trim()) return false;
  if (isSensitiveSystemPath(target, workspaceCwd)) return false;
  return isWithinRealDir(target, workspaceCwd);
}

export function isAllowedScopedWritePath(
  target: string,
  workspaceCwd: string,
  claudeConfigDir: string,
  allowMemoryWrite: boolean,
): boolean {
  if (!workspaceCwd?.trim() || !target?.trim()) return false;
  if (isSensitiveSystemPath(target, workspaceCwd)) return false;
  if (isWithinRealDir(target, workspaceCwd)) return true;
  if (!allowMemoryWrite) return false;
  return isAllowedWritePath(target, workspaceCwd, claudeConfigDir, true);
}

export function checkToolPathScope(
  toolName: string,
  input: Record<string, unknown>,
  opts: { workspaceCwd: string; claudeConfigDir: string; restricted: boolean; allowMemoryWrite: boolean },
): { allowed: boolean; reason?: string } {
  const target = extractToolTargetPath(input);

  if (WRITE_PATH_TOOLS.has(toolName)) {
    if (!opts.workspaceCwd?.trim()) {
      return {
        allowed: false,
        reason: '权限不足：未绑定会话工作区目录（workspaceCwd），拒绝执行文件写入操作',
      };
    }
    if (opts.restricted) {
      if (!target || !isAllowedScopedWritePath(target, opts.workspaceCwd, opts.claudeConfigDir, opts.allowMemoryWrite)) {
        return {
          allowed: false,
          reason:
            `禁止写入工作区以外的路径 ${target || '(empty)'}。当前权限作用域仅允许操作本会话工作区内的相对路径` +
            `（如 ./${basename(target || 'output')}）。`,
        };
      }
      return { allowed: true };
    }
    if (target && !isAllowedWritePath(target, opts.workspaceCwd, opts.claudeConfigDir, opts.allowMemoryWrite)) {
      return {
        allowed: false,
        reason:
          `禁止写入工作区以外的路径 ${target}。当前工作目录（cwd）就是本会话工作区，` +
          `请改用相对路径重试（如 ./${basename(target) || 'output'}）——写到工作区之外的文件，用户在页面文件面板里看不到。`,
      };
    }
    return { allowed: true };
  }

  if (opts.restricted && READ_PATH_TOOLS.has(toolName)) {
    if (!opts.workspaceCwd?.trim()) {
      return { allowed: false, reason: '权限不足：受限作用域要求绑定会话工作区目录后才能读取文件' };
    }
    if (toolName === 'Read' || toolName === 'NotebookRead') {
      if (!isAllowedScopedReadPath(target, opts.workspaceCwd)) {
        return { allowed: false, reason: `禁止读取工作区以外的路径 ${target || '(empty)'}：受限作用域仅允许读取当前工作区内文件` };
      }
      return { allowed: true };
    }
    const pattern = typeof input.pattern === 'string' ? input.pattern.trim() : '';
    if (pattern && (pattern.startsWith('/') || pattern.startsWith('\\') || /(?:^|[\\/])\.\.(?:$|[\\/])/.test(pattern))) {
      return { allowed: false, reason: `禁止越出工作区检索模式: ${pattern}` };
    }
    if (target && !isAllowedScopedReadPath(target, opts.workspaceCwd)) {
      return { allowed: false, reason: `禁止检索工作区以外的路径 ${target}：受限作用域仅允许访问当前工作区` };
    }
    return { allowed: true };
  }

  return { allowed: true };
}

/**
 * 将模型传入的相对或绝对路径折算为工作区内相对路径（正斜杠）；
 * 越出 workspaceCwd 的路径（如 ${CLAUDE_CONFIG_DIR}/plans/xxx.md 或 CLAUDE.md）一律返回空串，
 * 避免前端文件面板把系统路径误识别为工作区产物。
 */
export function normalizeWorkspaceRelPath(target: string, workspaceCwd: string): string {
  const trimmed = target.trim();
  if (!trimmed) return '';
  if (workspaceCwd) {
    const cwdRoot = resolve(workspaceCwd);
    const abs = resolve(cwdRoot, trimmed);
    if (abs === cwdRoot) return '';
    const cwdPrefix = cwdRoot.endsWith(sep) ? cwdRoot : cwdRoot + sep;
    if (abs.startsWith(cwdPrefix)) {
      return relative(cwdRoot, abs).split(sep).join('/');
    }
    return '';
  }
  return trimmed.replace(/^\.\/+/, '').replace(/^\/+/, '');
}

/**
 * 校验并提取前端回传的用户问答答案映射。
 * 显式传入空对象 `{}` 时保留返回 `{}`（代表「跳过提问」，触发 SDK 原生无报错跳过语义）；
 * 非对象/数组/undefined 返回 undefined。
 */
export function sanitizeUserAnswers(raw: unknown): Record<string, string> | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(raw as Record<string, unknown>)) {
    if (typeof v === 'string') out[k] = v;
  }
  return out;
}

const INLINE_REASON_SECRET_RE =
  /(?:-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----|\b(?:Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{6,}|\bsk-[A-Za-z0-9]{12,}|\bghp_[A-Za-z0-9]{16,})/gi;
const KV_REASON_SECRET_RE =
  /((?:password|passwd|pwd|secret|secret_key|token|access_token|refresh_token|api[_-]?key|private[_-]?key|authorization|cookie)\s*[:=]\s*)(?:'[^']*'|"[^"]*"|[^\s,;}"'\]]+)/gi;

export const SECRET_OOB_TOOL_NAME = 'mcp__kubea__k8s_prepare_secret_update';
export const SECRET_OOB_SAFE_ALLOW_REASON = 'Secret 带外提交已确认';
export const SECRET_OOB_SAFE_DENY_REASON = 'Secret 带外操作已拒绝';
export const SECRET_OOB_SAFE_MISSING_TICKET_REASON = '缺少有效的 Secret 带外提交票据 (ticket_id)，已拒绝执行';
export const SECRET_OOB_SAFE_TIMEOUT_REASON = 'Secret 带外确认超时，操作已自动取消';
export const SECRET_OOB_SAFE_ABORT_REASON = 'Secret 带外操作已取消';

/**
 * Resolve a safe confirmation/audit reason:
 * - For Secret OOB (`mcp__kubea__k8s_prepare_secret_update`), ALWAYS returns a fixed safe constant
 *   so raw free-text reasons never echo into SSE, tool errors, or audit logs.
 * - For all other tools, applies inline/KV secret redaction and length bounding.
 */
export function resolveSafeConfirmReason(
  toolName: string,
  decision: string,
  rawReason?: unknown,
  opts?: { missingSecretTicket?: boolean },
): string | undefined {
  if (toolName === SECRET_OOB_TOOL_NAME) {
    if (opts?.missingSecretTicket) return SECRET_OOB_SAFE_MISSING_TICKET_REASON;
    if (decision === 'timeout') return SECRET_OOB_SAFE_TIMEOUT_REASON;
    if (decision === 'cancelled') return SECRET_OOB_SAFE_ABORT_REASON;
    if (decision === 'allow' || decision === 'allow_always') return SECRET_OOB_SAFE_ALLOW_REASON;
    return SECRET_OOB_SAFE_DENY_REASON;
  }
  return sanitizeAuditReason(rawReason);
}

/**
 * Extract a valid non-empty Secret OOB ticket_id from confirm answers.
 * Returns undefined when missing or invalid so callers fail closed.
 */
export function extractSecretTicketId(answers?: Record<string, string>): string | undefined {
  const raw = answers?.ticket_id;
  if (typeof raw !== 'string') return undefined;
  const trimmed = raw.trim();
  return trimmed.length > 0 ? trimmed : undefined;
}

/**
 * Filter tool confirmation answers before emitting SSE `tool_confirm_resolved` or passing downstream:
 * - Only allow/allow_always carry answers; deny/timeout always omit them.
 * - Secret OOB (`mcp__kubea__k8s_prepare_secret_update`): keep ONLY `{ ticket_id }`.
 * - AskUserQuestion: keep sanitized string map (preserving explicit `{}` skip semantics).
 * - All other tools: omit answers.
 */
export function filterToolConfirmAnswers(
  toolName: string,
  decision: string,
  answers?: Record<string, string>,
): Record<string, string> | undefined {
  if (decision !== 'allow' && decision !== 'allow_always') return undefined;
  if (toolName === 'mcp__kubea__k8s_prepare_secret_update') {
    const ticketId = extractSecretTicketId(answers);
    return ticketId ? { ticket_id: ticketId } : undefined;
  }
  if (toolName === 'AskUserQuestion') {
    return sanitizeUserAnswers(answers);
  }
  return undefined;
}

/**
 * Redact inline credentials/secrets from approval/denial reason strings and bound length.
 */
export function sanitizeAuditReason(raw: unknown, maxLen = 500): string | undefined {
  if (typeof raw !== 'string') return undefined;
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  return trimmed
    .replace(INLINE_REASON_SECRET_RE, '[REDACTED]')
    .replace(KV_REASON_SECRET_RE, '$1[REDACTED]')
    .slice(0, maxLen);
}

/**
 * 构造传回工具执行的确认后入参：
 * - AskUserQuestion：在用户作答时注入 answers 字段（保留显式 `{}` 跳过语义）；
 * - k8s_prepare_secret_update：仅注入带外提交回传的合法 ticket_id，缺票时返回 null（调用方 fail-closed 拒绝）；
 * - 其余工具保持原入参不变。
 */
export function buildConfirmedToolInput(
  toolName: string,
  originalInput: Record<string, unknown>,
  answers?: Record<string, string>,
): Record<string, unknown> {
  if (toolName === 'AskUserQuestion' && answers !== undefined) {
    return { ...originalInput, answers };
  }
  if (toolName === 'mcp__kubea__k8s_prepare_secret_update') {
    const ticketId = extractSecretTicketId(answers);
    if (!ticketId) {
      throw new Error('缺少有效的 Secret 带外提交票据 (ticket_id)');
    }
    return { ...originalInput, ticket_id: ticketId };
  }
  return originalInput;
}
