import { spawn, type ChildProcess } from 'node:child_process';
import { accessSync, constants, lstatSync, mkdirSync } from 'node:fs';
import { checkBashCommand, postAgentAuditRecord, sanitizeChildProcessEnv, STRIPPED_CHILD_ENV_KEYS, type ExecutionScope } from './chatScope.ts';
import { config } from './config.ts';
import { appendShellHistory, toolPreview } from './harness/historyFormat.ts';
import { isPiSessionId, type ChatRequest, type SseEmitter } from './harness/types.ts';
import { getBaseClaudeConfigDir, verifyConfinedDir, verifyNoSymlinkSegments } from './userConfigDir.ts';

export const BASH_STRIPPED_ENV_KEYS = [
  'BASH_ENV',
  'ENV',
  'CDPATH',
  'PROMPT_COMMAND',
  'GLOBIGNORE',
  ...STRIPPED_CHILD_ENV_KEYS,
] as const;

const DEFAULT_BASH_PATH = '/bin/bash';
const DEFAULT_DIRECT_SHELL_TIMEOUT_MS = 5 * 60_000;
const DEFAULT_MAX_SHELL_OUTPUT = 256 * 1024;

export interface BashSpawnSpec {
  file: string;
  args: string[];
  shell: boolean;
  detached: boolean;
}

/**
 * Resolve and validate the bash executable for shell turns.
 * On Linux/POSIX, requires an existing executable `/bin/bash` (never falls back to `/bin/sh`).
 */
export function resolveBashSpawnSpec(
  command: string,
  opts?: { platform?: NodeJS.Platform; bashPath?: string },
): BashSpawnSpec {
  const platform = opts?.platform ?? process.platform;
  if (platform === 'win32') {
    return { file: command, args: [], shell: true, detached: false };
  }
  const bashPath = opts?.bashPath ?? DEFAULT_BASH_PATH;
  let lst;
  try {
    lst = lstatSync(bashPath);
  } catch (err) {
    throw new Error(`Validated bash interpreter missing at ${bashPath}: ${err instanceof Error ? err.message : String(err)}`);
  }
  if (!lst.isFile() && !lst.isSymbolicLink()) {
    throw new Error(`Validated bash interpreter at ${bashPath} is not executable file`);
  }
  try {
    accessSync(bashPath, constants.X_OK);
  } catch {
    throw new Error(`Validated bash interpreter at ${bashPath} is not executable`);
  }
  return { file: bashPath, args: ['-c', command], shell: false, detached: true };
}

/**
 * Build a sanitized environment for shell execution: strips bash startup hooks
 * (BASH_ENV/ENV/CDPATH/PROMPT_COMMAND/GLOBIGNORE) and internal platform tokens.
 */
export function buildSafeBashEnv(
  baseEnv: Record<string, string | undefined> = process.env,
  extras?: Record<string, string | undefined>,
): Record<string, string | undefined> {
  const out = sanitizeChildProcessEnv(baseEnv);
  const stripSet = new Set(BASH_STRIPPED_ENV_KEYS.map((k) => k.toUpperCase()));
  for (const key of Object.keys(out)) {
    if (stripSet.has(key.toUpperCase())) {
      delete out[key];
    }
  }
  return {
    ...out,
    TERM: 'dumb',
    PAGER: 'cat',
    ...(extras ?? {}),
  };
}

/**
 * Terminate a child process and (on POSIX detached spawns) its entire process group (`-pid`).
 */
export function killProcessGroup(
  child: Pick<ChildProcess, 'pid' | 'kill'>,
  sig: NodeJS.Signals = 'SIGKILL',
  platform: NodeJS.Platform = process.platform,
): void {
  if (platform !== 'win32' && typeof child.pid === 'number' && child.pid > 0) {
    try {
      process.kill(-child.pid, sig);
      return;
    } catch {
      // Fallback to direct child kill if group already exited or ESRCH
    }
  }
  try {
    child.kill(sig);
  } catch {
    // ignore already-exited child
  }
}

export interface DirectShellConfirmRequest {
  command: string;
  decision: 'require_once' | 'unknown';
  reason?: string;
  hostK8sBypass?: string | null;
  signal: AbortSignal;
}

export interface DirectShellOptions {
  workspaceCwd?: string;
  workspaceBase?: string;
  claudeConfigDir?: string;
  timeoutMs?: number;
  maxOutputBytes?: number;
  auditFn?: (sessionId: string, fields: Record<string, unknown>, scope?: ExecutionScope) => void;
  confirmFn?: (req: DirectShellConfirmRequest) => Promise<boolean>;
  spawnFn?: typeof spawn;
  appendHistoryFn?: typeof appendShellHistory;
  platform?: NodeJS.Platform;
  bashPath?: string;
}

function isReadonlyLegacyBinding(sdkSessionId?: string): boolean {
  if (!sdkSessionId) return false;
  return !isPiSessionId(sdkSessionId);
}

/**
 * Execute a `!`-prefixed Direct Shell turn with readonly guard before `init`,
 * fail-closed `execution_scope`, validated `/bin/bash`, detached `-pid` process group kill,
 * stripped startup env & internal tokens, pre-spawn abort check, and non-zero/signal exit failure.
 */
export async function runDirectShellTurn(
  req: ChatRequest,
  emit: SseEmitter,
  signal: AbortSignal,
  opts?: DirectShellOptions,
): Promise<void> {
  const sessionId = req.session_id ?? '';
  const rawMessage = req.message ?? '';
  const rawCmd = rawMessage.trimStart().slice(1).trim();
  const auditFn =
    opts?.auditFn ??
    ((sid, fields, scope) =>
      postAgentAuditRecord(config.kubeaBffUrl, config.token, sid, fields, scope, req.mcp_scope_token));
  const appendHistoryFn = opts?.appendHistoryFn ?? appendShellHistory;
  const spawnFn = opts?.spawnFn ?? spawn;
  const platform = opts?.platform ?? process.platform;
  const timeoutMs =
    typeof opts?.timeoutMs === 'number' && Number.isFinite(opts.timeoutMs) && opts.timeoutMs > 0
      ? opts.timeoutMs
      : DEFAULT_DIRECT_SHELL_TIMEOUT_MS;
  const maxOutputBytes =
    typeof opts?.maxOutputBytes === 'number' && opts.maxOutputBytes > 0
      ? opts.maxOutputBytes
      : DEFAULT_MAX_SHELL_OUTPUT;

  // Reject legacy Claude UUID / _shell_only_ / invalid bindings BEFORE emitting init or spawning.
  if (isReadonlyLegacyBinding(req.sdk_session_id)) {
    emit({
      event: 'error',
      data: {
        code: 'legacy_session_readonly',
        message: '历史 Claude 会话仅支持只读查看，请新建会话后继续执行命令',
      },
    });
    return;
  }

  if (signal.aborted) {
    emit({ event: 'error', data: { code: 'aborted', message: '操作已取消' } });
    return;
  }

  emit({ event: 'init', data: { sdk_session_id: req.sdk_session_id ?? '', session_id: sessionId } });

  if (signal.aborted) {
    emit({ event: 'error', data: { code: 'aborted', message: '操作已取消' } });
    return;
  }

  // Fail-closed execution_scope check (missing scope or allow_platform_shell !== true is denied).
  if (!req.execution_scope || req.execution_scope.allow_platform_shell !== true) {
    const denyMsg = !req.execution_scope
      ? '缺少执行作用域，已拒绝执行宿主机直连终端命令'
      : '权限不足：当前账号未获授权使用 `!` 宿主机直连终端（仅超级管理员可用）';
    auditFn(
      sessionId,
      { tool_name: 'DirectShell', tool_input: { command: rawCmd }, decision: 'deny', reason: denyMsg },
      req.execution_scope,
    );
    emit({ event: 'error', data: { code: 'permission_denied', message: denyMsg } });
    return;
  }

  if (!rawCmd) {
    emit({
      event: 'message_delta',
      data: { text: '请在 `!` 后输入要执行的终端命令，例如：`! kubectl get pods -A`', parent_id: null },
    });
    emit({
      event: 'done',
      data: { usage: { input_tokens: 0, output_tokens: 0 }, total_cost_usd: 0, num_turns: 1, duration_ms: 0 },
    });
    return;
  }

  const bashCheck = checkBashCommand(rawCmd);
  if (!bashCheck.allowed) {
    const reason = bashCheck.reason ?? '安全策略拦截该终端命令';
    auditFn(
      sessionId,
      {
        tool_name: 'DirectShell',
        tool_input: {
          command: rawCmd,
          classification: bashCheck.decision ?? 'deny',
          hard_blocked: Boolean(bashCheck.hardBlocked),
        },
        decision: 'deny',
        reason,
      },
      req.execution_scope,
    );
    emit({ event: 'error', data: { code: 'permission_denied', message: reason } });
    return;
  }

  let confirmed = false;
  if (bashCheck.decision === 'require_once' || bashCheck.decision === 'unknown') {
    const confirmReason =
      bashCheck.hostK8sBypass ??
      bashCheck.reason ??
      (bashCheck.decision === 'unknown'
        ? '命令语法或动态内容无法静态确定，需人工单次确认'
        : '检测到高风险或变更命令，需人工单次确认');
    if (!opts?.confirmFn) {
      const failClosedMsg = `安全策略要求单次确认，但当前直连终端缺少安全确认通道，已拒绝执行：${confirmReason}`;
      auditFn(
        sessionId,
        {
          tool_name: 'DirectShell',
          tool_input: {
            command: rawCmd,
            classification: bashCheck.decision,
            ...(bashCheck.hostK8sBypass ? { host_k8s_bypass: bashCheck.hostK8sBypass } : {}),
          },
          decision: 'deny',
          reason: failClosedMsg,
        },
        req.execution_scope,
      );
      emit({ event: 'error', data: { code: 'confirmation_required', message: failClosedMsg } });
      return;
    }
    let approved = false;
    try {
      approved = await opts.confirmFn({
        command: rawCmd,
        decision: bashCheck.decision,
        reason: confirmReason,
        hostK8sBypass: bashCheck.hostK8sBypass,
        signal,
      });
    } catch (err) {
      if (signal.aborted) {
        emit({ event: 'error', data: { code: 'aborted', message: '操作已取消' } });
        return;
      }
      const errMsg = `直连终端确认通道异常，已按 fail-closed 策略拒绝执行：${err instanceof Error ? err.message : String(err)}`;
      auditFn(
        sessionId,
        {
          tool_name: 'DirectShell',
          tool_input: {
            command: rawCmd,
            classification: bashCheck.decision,
            ...(bashCheck.hostK8sBypass ? { host_k8s_bypass: bashCheck.hostK8sBypass } : {}),
          },
          decision: 'deny',
          reason: errMsg,
        },
        req.execution_scope,
      );
      emit({ event: 'error', data: { code: 'permission_denied', message: errMsg } });
      return;
    }
    if (signal.aborted) {
      emit({ event: 'error', data: { code: 'aborted', message: '操作已取消' } });
      return;
    }
    if (!approved) {
      const denyMsg = `用户未确认高风险直连终端命令，已取消执行：${confirmReason}`;
      auditFn(
        sessionId,
        {
          tool_name: 'DirectShell',
          tool_input: {
            command: rawCmd,
            classification: bashCheck.decision,
            ...(bashCheck.hostK8sBypass ? { host_k8s_bypass: bashCheck.hostK8sBypass } : {}),
          },
          decision: 'deny',
          reason: denyMsg,
        },
        req.execution_scope,
      );
      emit({ event: 'error', data: { code: 'permission_denied', message: denyMsg } });
      return;
    }
    confirmed = true;
  }

  let spawnSpec: BashSpawnSpec;
  try {
    spawnSpec = resolveBashSpawnSpec(rawCmd, { platform, bashPath: opts?.bashPath });
  } catch (err) {
    const reason = err instanceof Error ? err.message : String(err);
    auditFn(
      sessionId,
      { tool_name: 'DirectShell', tool_input: { command: rawCmd }, decision: 'deny', reason },
      req.execution_scope,
    );
    emit({ event: 'error', data: { code: 'shell_unavailable', message: reason } });
    return;
  }

  // Final pre-spawn abort check so no child process or tool_call_start leaks on pre-cancel.
  if (signal.aborted) {
    emit({ event: 'error', data: { code: 'aborted', message: '操作已取消' } });
    return;
  }

  const toolUseId = `shell-${Date.now()}`;
  const workspaceCwd = opts?.workspaceCwd ?? '';
  const cwd = workspaceCwd || process.cwd();

  // Safely ensure brand-new workspace cwd exists AFTER permission/scope/command checks,
  // verifying non-symlink segments + realpath confinement inside workspaceBase both before and after mkdir.
  if (workspaceCwd) {
    if (opts?.workspaceBase) {
      const preSeg = verifyNoSymlinkSegments(opts.workspaceBase, cwd);
      if (!preSeg.ok) {
        auditFn(
          sessionId,
          { tool_name: 'DirectShell', tool_input: { command: rawCmd }, decision: 'deny', reason: preSeg.error },
          req.execution_scope,
        );
        emit({ event: 'error', data: { code: 'invalid_workspace', message: preSeg.error } });
        return;
      }
      const preDir = verifyConfinedDir(opts.workspaceBase, cwd);
      if (!preDir.ok && preDir.reason === 'forbidden') {
        const msg = preDir.error ?? 'Workspace path failed confinement check';
        auditFn(
          sessionId,
          { tool_name: 'DirectShell', tool_input: { command: rawCmd }, decision: 'deny', reason: msg },
          req.execution_scope,
        );
        emit({ event: 'error', data: { code: 'invalid_workspace', message: msg } });
        return;
      }
    }
    if (signal.aborted) {
      emit({ event: 'error', data: { code: 'aborted', message: '操作已取消' } });
      return;
    }
    try {
      mkdirSync(cwd, { recursive: true });
    } catch (err) {
      const msg = `创建工作区目录失败: ${err instanceof Error ? err.message : String(err)}`;
      auditFn(
        sessionId,
        { tool_name: 'DirectShell', tool_input: { command: rawCmd }, decision: 'deny', reason: msg },
        req.execution_scope,
      );
      emit({ event: 'error', data: { code: 'invalid_workspace', message: msg } });
      return;
    }
    if (opts?.workspaceBase) {
      const postSeg = verifyNoSymlinkSegments(opts.workspaceBase, cwd);
      if (!postSeg.ok) {
        auditFn(
          sessionId,
          { tool_name: 'DirectShell', tool_input: { command: rawCmd }, decision: 'deny', reason: postSeg.error },
          req.execution_scope,
        );
        emit({ event: 'error', data: { code: 'invalid_workspace', message: postSeg.error } });
        return;
      }
      const postDir = verifyConfinedDir(opts.workspaceBase, cwd);
      if (!postDir.ok) {
        const msg = postDir.error ?? 'Workspace path failed confinement check after creation';
        auditFn(
          sessionId,
          { tool_name: 'DirectShell', tool_input: { command: rawCmd }, decision: 'deny', reason: msg },
          req.execution_scope,
        );
        emit({ event: 'error', data: { code: 'invalid_workspace', message: msg } });
        return;
      }
    }
  }

  // Re-check abort right after directory creation / confinement checks before emitting tool_call_start or spawning.
  if (signal.aborted) {
    emit({ event: 'error', data: { code: 'aborted', message: '操作已取消' } });
    return;
  }

  const startedAt = Date.now();
  const env = buildSafeBashEnv(process.env, {
    CLAUDE_CONFIG_DIR: opts?.claudeConfigDir ?? getBaseClaudeConfigDir(),
  });

  emit({
    event: 'tool_call_start',
    data: {
      id: toolUseId,
      name: 'Bash',
      input: { command: rawCmd, description: '终端直连执行 (!)', _shell_mode: true },
      parent_id: null,
    },
  });
  emit({ event: 'message_delta', data: { text: `\`\`\`text\n$ ${rawCmd}\n`, parent_id: null } });

  let fullOutput = '';
  let hasOutput = false;
  let aborted = false;
  let timedOut = false;

  const outcome = await new Promise<{ exitCode: number; signalName: string | null; spawnError?: string }>(
    (resolveOutcome) => {
      // Declare timer before finish/onAbort so synchronous abort callbacks never hit TDZ.
      let timer: ReturnType<typeof setTimeout> | undefined;
      let settled = false;
      let child: ChildProcess | undefined;

      const finish = (res: { exitCode: number; signalName: string | null; spawnError?: string }) => {
        if (settled) return;
        settled = true;
        if (timer) clearTimeout(timer);
        signal.removeEventListener('abort', onAbort);
        resolveOutcome(res);
      };

      const onAbort = () => {
        aborted = true;
        if (child) killProcessGroup(child, 'SIGKILL', platform);
        finish({ exitCode: 130, signalName: 'SIGKILL' });
      };

      if (signal.aborted) {
        onAbort();
        return;
      }

      try {
        child = spawnFn(spawnSpec.file, spawnSpec.args, {
          cwd,
          shell: spawnSpec.shell,
          detached: spawnSpec.detached,
          env,
          stdio: ['ignore', 'pipe', 'pipe'],
        });
      } catch (err) {
        finish({ exitCode: 1, signalName: null, spawnError: err instanceof Error ? err.message : String(err) });
        return;
      }

      signal.addEventListener('abort', onAbort, { once: true });

      timer = setTimeout(() => {
        timedOut = true;
        const msg = `\n[命令执行超过 ${Math.round(timeoutMs / 1000)} 秒，已自动终止]\n`;
        fullOutput += msg;
        hasOutput = true;
        emit({ event: 'message_delta', data: { text: msg, parent_id: null } });
        if (child) killProcessGroup(child, 'SIGKILL', platform);
      }, timeoutMs);
      timer.unref?.();

      const onChunk = (buf: Buffer) => {
        const text = buf.toString('utf8');
        if (!text) return;
        hasOutput = true;
        if (fullOutput.length < maxOutputBytes) {
          fullOutput += text.slice(0, maxOutputBytes - fullOutput.length);
        }
        emit({ event: 'message_delta', data: { text, parent_id: null } });
      };

      child.stdout?.on('data', onChunk);
      child.stderr?.on('data', onChunk);
      child.on('error', (err) => {
        const msg = `执行失败: ${err instanceof Error ? err.message : String(err)}\n`;
        fullOutput += msg;
        hasOutput = true;
        emit({ event: 'message_delta', data: { text: msg, parent_id: null } });
        finish({ exitCode: 1, signalName: null, spawnError: err.message });
      });
      child.on('close', (code, sig) => {
        if (sig) {
          finish({ exitCode: code && code !== 0 ? code : 128, signalName: sig });
          return;
        }
        if (code === null || code === undefined) {
          finish({ exitCode: 1, signalName: null });
          return;
        }
        finish({ exitCode: code, signalName: null });
      });
    },
  );

  const durationMs = Date.now() - startedAt;
  const failed = outcome.exitCode !== 0 || Boolean(outcome.signalName) || aborted || timedOut;

  let tail = '';
  if (!hasOutput) tail += '(无输出)\n';
  else if (!fullOutput.endsWith('\n')) tail += '\n';
  if (outcome.signalName) tail += `[terminated by signal: ${outcome.signalName}]\n`;
  else if (outcome.exitCode !== 0) tail += `[exit code: ${outcome.exitCode}]\n`;
  tail += '```';
  emit({ event: 'message_delta', data: { text: tail, parent_id: null } });

  const previewSource =
    fullOutput.trim() ||
    (outcome.signalName ? `(terminated by signal: ${outcome.signalName})` : `(exit code: ${outcome.exitCode})`);
  emit({
    event: 'tool_call_result',
    data: {
      tool_use_id: toolUseId,
      is_error: failed,
      parent_id: null,
      ...toolPreview(previewSource),
    },
  });

  if (workspaceCwd) {
    try {
      await appendHistoryFn(
        workspaceCwd,
        {
          id: toolUseId,
          command: rawCmd,
          rawMessage,
          output: fullOutput.trim(),
          exitCode: outcome.exitCode,
          durationMs,
          createdAt: new Date().toISOString(),
          injectedToAi: false,
        },
        opts?.workspaceBase ? { workspaceBase: opts.workspaceBase } : undefined,
      );
    } catch (err) {
      console.warn('[shell] 写入直连命令历史失败:', err);
    }
  }

  auditFn(
    sessionId,
    {
      tool_name: 'DirectShell',
      tool_input: {
        command: rawCmd,
        exit_code: outcome.exitCode,
        ...(outcome.signalName ? { signal: outcome.signalName } : {}),
        destructive: bashCheck.destructive,
        classification: bashCheck.decision ?? 'readonly',
        ...(confirmed ? { confirmed: true } : {}),
      },
      decision: 'allow',
      is_error: failed,
      duration_ms: durationMs,
    },
    req.execution_scope,
  );

  if (aborted || signal.aborted) {
    emit({ event: 'error', data: { code: 'aborted', message: '操作已取消' } });
    return;
  }

  emit({
    event: 'done',
    data: {
      usage: { input_tokens: 0, output_tokens: 0 },
      total_cost_usd: 0,
      num_turns: 1,
      duration_ms: durationMs,
    },
  });
}
