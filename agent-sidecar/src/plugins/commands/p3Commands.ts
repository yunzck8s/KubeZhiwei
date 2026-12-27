import type { SlashCommandContext, SlashCommandDefinition } from '../../extensions/api.ts';
import { summarizeSessionTree, type SessionTreeSummary } from '../../harness/pi/sessionTree.ts';
import type { PiSessionEntry } from '../../harness/pi/sessionStore.ts';
import type {
  CheckpointDiffResult,
  CheckpointRestoreResult,
  SessionCommandResult,
  WorkspaceCheckpointRecord,
} from '../../harness/types.ts';
import {
  WorkspaceCheckpointManager,
  notifyCheckpointToGo,
} from '../workspace-checkpoints/index.ts';

export const P3_SLASH_COMMANDS = ['/tree', '/checkpoint', '/rewind', '/watch'] as const;

export interface P3SlashCommandHandlers {
  getSessionTree?: (signal?: AbortSignal) => Promise<SessionTreeSummary>;
  listCheckpoints?: () => Promise<WorkspaceCheckpointRecord[]>;
  createCheckpoint?: () => Promise<WorkspaceCheckpointRecord>;
  diffCheckpoint?: (checkpointId: string) => Promise<CheckpointDiffResult>;
  restoreCheckpoint?: (checkpointId: string) => Promise<CheckpointRestoreResult>;
  watchAction?: (action: ParsedWatchCommand, signal?: AbortSignal) => Promise<SessionCommandResult>;
}

export interface P3SlashCommandContext extends SlashCommandContext {
  readonly p3?: P3SlashCommandHandlers;
}

export type ParsedWatchCommand =
  | { kind: 'list' }
  | { kind: 'cancel'; watchId: string }
  | {
      kind: 'create';
      prompt: string;
      intervalSec: number;
      maxRounds: number;
      maxCostUsd?: number;
      stopCondition?: string;
    };

export function parseWatchCommandArgs(rawArgs: string): { ok: true; parsed: ParsedWatchCommand } | { ok: false; error: string } {
  const trimmed = rawArgs.trim();
  if (!trimmed || trimmed.toLowerCase() === 'list' || trimmed.toLowerCase() === 'status') {
    return { ok: true, parsed: { kind: 'list' } };
  }
  const cancelMatch = /^cancel\s+([a-zA-Z0-9_-]{3,80})$/i.exec(trimmed);
  if (cancelMatch) {
    return { ok: true, parsed: { kind: 'cancel', watchId: cancelMatch[1] } };
  }
  if (trimmed.toLowerCase().startsWith('cancel')) {
    return { ok: false, error: '用法: /watch cancel <watch_id>' };
  }

  let intervalSec = 120;
  let maxRounds = 5;
  let maxCostUsd: number | undefined;
  let stopCondition: string | undefined;

  const tokens = trimmed.match(/(?:[^\s"']+|"[^"]*"|'[^']*')+/g) ?? [];
  const promptParts: string[] = [];
  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i];
    const unquote = (s: string) => s.replace(/^["']|["']$/g, '');
    if (tok === '--interval' && tokens[i + 1]) {
      const n = Number(unquote(tokens[++i]));
      if (!Number.isFinite(n) || n < 30 || n > 3600) return { ok: false, error: '--interval 必须在 30..3600 秒之间' };
      intervalSec = Math.floor(n);
    } else if (tok === '--rounds' && tokens[i + 1]) {
      const n = Number(unquote(tokens[++i]));
      if (!Number.isFinite(n) || n < 1 || n > 20) return { ok: false, error: '--rounds 必须在 1..20 之间' };
      maxRounds = Math.floor(n);
    } else if (tok === '--max-cost' && tokens[i + 1]) {
      const n = Number(unquote(tokens[++i]));
      if (!Number.isFinite(n) || n < 0) return { ok: false, error: '--max-cost 必须为非负数字' };
      maxCostUsd = n;
    } else if (tok === '--stop' && tokens[i + 1]) {
      stopCondition = unquote(tokens[++i]).trim();
    } else {
      promptParts.push(unquote(tok));
    }
  }
  const prompt = promptParts.join(' ').trim();
  if (!prompt) {
    return { ok: false, error: '请显式提供盯盘目标提示词，例如: /watch 检查支付服务重启次数 --interval 120 --rounds 5' };
  }
  return {
    ok: true,
    parsed: {
      kind: 'create',
      prompt,
      intervalSec,
      maxRounds,
      ...(maxCostUsd !== undefined ? { maxCostUsd } : {}),
      ...(stopCondition ? { stopCondition } : {}),
    },
  };
}

/**
 * Build explicit user-invoked P3 slash commands (`/tree`, `/checkpoint`, `/rewind`, `/watch`).
 * Executed ONLY through `POST /session/:id/command` (`TurnCommandRegistry`), never from model output or history replay.
 */
export function buildP3CommandDefinitions(): SlashCommandDefinition[] {
  return [
    {
      name: '/tree',
      description: '查看当前会话分支树、活跃叶节点与分支点（分支派生/切换请经明确确认操作）',
      readOnly: true,
      async execute(rawCtx) {
        const ctx = rawCtx as P3SlashCommandContext;
        const summary = ctx.p3?.getSessionTree
          ? await ctx.p3.getSessionTree(ctx.signal)
          : { total_entries: 0, active_entries: 0, branched: false, active_leaf_entry_id: '', branch_points: [], nodes: [] };
        const text = [
          `会话分支树 (总节点: ${summary.total_entries} | 活跃链: ${summary.active_entries} | 已分叉: ${summary.branched ? '是' : '否'})`,
          `- 活跃叶节点: ${summary.active_leaf_entry_id || '(空)'}`,
          `- 分支点数量: ${summary.branch_points.length}${summary.branch_points.length > 0 ? ` (${summary.branch_points.slice(0, 5).join(', ')})` : ''}`,
        ].join('\n');
        return { ok: true, status: 200, command: '/tree', summary: text, text, data: { ...summary } };
      },
    },
    {
      name: '/checkpoint',
      description: '显式创建当前工作区只读外置快照或查看检查点列表（仅覆盖工作区文件）',
      readOnly: false,
      async execute(rawCtx) {
        const ctx = rawCtx as P3SlashCommandContext;
        const arg = ctx.args.trim().toLowerCase();
        if (arg === 'list') {
          if (!ctx.p3?.listCheckpoints) {
            return { ok: false, status: 409, command: '/checkpoint', error: '当前会话未绑定工作区，无法查看检查点' };
          }
          const items = await ctx.p3.listCheckpoints();
          const text = items.length > 0
            ? [`工作区检查点列表 (共 ${items.length} 个):`, ...items.slice(0, 10).map((c) => `- ${c.checkpoint_id} [${c.source_tool}] files=${c.manifest.length}${c.partial ? ' (partial)' : ''} skipped=${c.skipped.length}`)].join('\n')
            : '当前会话尚无工作区检查点。';
          return { ok: true, status: 200, command: '/checkpoint', summary: text, text, data: { checkpoints: items } };
        }
        if (!ctx.p3?.createCheckpoint) {
          return { ok: false, status: 409, command: '/checkpoint', error: '当前会话未绑定工作区，无法创建文件检查点' };
        }
        const cp = await ctx.p3.createCheckpoint();
        const text = `已创建工作区检查点 ${cp.checkpoint_id}（记录 ${cp.manifest.length} 个文件，跳过 ${cp.skipped.length} 项，${cp.total_bytes} B${cp.partial ? '，部分快照' : ''}）。`;
        return {
          ok: true,
          status: 200,
          command: '/checkpoint',
          summary: text,
          text,
          data: { checkpoint: cp, external_ops_not_rolled_back: true },
        };
      },
    },
    {
      name: '/rewind',
      description: '预览工作区检查点 Diff 或显式确认恢复文件（不撤销 K8s/主机/企微/自愈等外部操作）',
      readOnly: false,
      async execute(rawCtx) {
        const ctx = rawCtx as P3SlashCommandContext;
        const tokens = ctx.args.trim().split(/\s+/).filter(Boolean);
        if (tokens.length === 0 || tokens[0].toLowerCase() === 'list') {
          const items = ctx.p3?.listCheckpoints ? await ctx.p3.listCheckpoints() : [];
          const text = [
            `可回退工作区检查点 (${items.length} 个；注意：仅恢复工作区文件，不撤销 K8s/主机/企微/自愈操作):`,
            ...(items.length > 0
              ? items.slice(0, 10).map((c) => `- ${c.checkpoint_id} [${c.source_tool}] changes=${c.manifest.length}${c.partial ? ' [partial]' : ''}`)
              : ['- (暂无检查点)']),
            '用法: /rewind diff <checkpoint_id> 预览差异；/rewind restore <checkpoint_id> --confirm 执行恢复',
          ].join('\n');
          return { ok: true, status: 200, command: '/rewind', summary: text, text, data: { checkpoints: items, external_ops_not_rolled_back: true } };
        }

        const sub = tokens[0].toLowerCase();
        if (sub === 'diff' || (sub !== 'restore' && tokens.length === 1)) {
          const cid = sub === 'diff' ? (tokens[1] ?? '') : tokens[0];
          if (!cid) return { ok: false, status: 400, command: '/rewind', error: '请指定 checkpoint_id' };
          if (!ctx.p3?.diffCheckpoint) return { ok: false, status: 409, command: '/rewind', error: '当前会话未绑定工作区' };
          const diffRes = await ctx.p3.diffCheckpoint(cid);
          const text = [
            `检查点 ${cid} Diff 预览（变更文件: ${diffRes.diffs.length}，跳过: ${diffRes.skipped.length}${diffRes.partial ? '，部分快照' : ''}）`,
            '注意：恢复仅影响工作区文件，不会撤销已执行的 K8s/主机/通知/自愈操作。',
            '确认恢复请执行: /rewind restore ' + cid + ' --confirm',
          ].join('\n');
          return { ok: true, status: 200, command: '/rewind', summary: text, text, data: { ...diffRes, requires_confirmation: true } };
        }

        if (sub === 'restore') {
          const cid = tokens[1] ?? '';
          const confirmed = tokens.includes('--confirm');
          if (!cid) return { ok: false, status: 400, command: '/rewind', error: '用法: /rewind restore <checkpoint_id> --confirm' };
          if (!confirmed) {
            return {
              ok: false,
              status: 409,
              command: '/rewind',
              error: '恢复工作区文件前须显式追加 --confirm 确认（先用 /rewind diff 预览；不会撤销 K8s/主机/通知/自愈操作）',
              data: { requires_confirmation: true, checkpoint_id: cid, external_ops_not_rolled_back: true },
            };
          }
          if (!ctx.p3?.restoreCheckpoint) return { ok: false, status: 409, command: '/rewind', error: '当前会话未绑定工作区' };
          const res = await ctx.p3.restoreCheckpoint(cid);
          if (!res.ok) {
            return { ok: false, status: res.status, command: '/rewind', error: res.error ?? 'restore failed', data: { ...res } };
          }
          const text = `已恢复检查点 ${cid}（恢复 ${res.restored.length} 个、删除 ${res.deleted.length} 个，已先行创建保护快照 ${res.protection_checkpoint_id ?? '-'}；注意外部运维操作未回滚）。`;
          return { ok: true, status: 200, command: '/rewind', summary: text, text, data: { ...res } };
        }

        return { ok: false, status: 400, command: '/rewind', error: '用法: /rewind [list | diff <id> | restore <id> --confirm]' };
      },
    },
    {
      name: '/watch',
      description: '显式创建、查看或取消当前会话的有界只读盯盘任务（默认 120s 间隔、最多 5 轮）',
      readOnly: false,
      async execute(rawCtx) {
        const ctx = rawCtx as P3SlashCommandContext;
        const parsedRes = parseWatchCommandArgs(ctx.args);
        if (!parsedRes.ok) {
          return { ok: false, status: 400, command: '/watch', error: parsedRes.error };
        }
        if (ctx.p3?.watchAction) {
          return ctx.p3.watchAction(parsedRes.parsed, ctx.signal);
        }
        const p = parsedRes.parsed;
        if (p.kind === 'list') {
          return { ok: true, status: 200, command: '/watch', summary: '当前无在线盯盘任务（需连接 Go 控制面）', text: '当前无在线盯盘任务（需连接 Go 控制面）', data: { watches: [], source: 'offline_fallback' } };
        }
        if (p.kind === 'cancel') {
          return { ok: false, status: 503, command: '/watch', error: `无法取消盯盘 ${p.watchId}：控制面未连接` };
        }
        const text = `有界盯盘参数已校验（间隔 ${p.intervalSec}s，最多 ${p.maxRounds} 轮），请通过控制面提交创建。`;
        return { ok: true, status: 200, command: '/watch', summary: text, text, data: { spec: p, source: 'offline_fallback' } };
      },
    },
  ];
}

export function createP3CommandHandlers(opts: {
  sessionId: string;
  userId?: string;
  workspaceCwd: string;
  workspaceBase: string;
  activeLeafEntryId?: string;
  getEntries: () => readonly PiSessionEntry[];
  hasActiveModifyingTurn?: () => boolean;
  checkpointManager?: WorkspaceCheckpointManager;
  bffUrl?: string;
  sidecarToken?: string;
  mcpScopeToken?: string;
  notifyBff?: boolean;
  fetchFn?: typeof fetch;
}): P3SlashCommandHandlers {
  const mgr = opts.checkpointManager ?? new WorkspaceCheckpointManager({ workspaceBase: opts.workspaceBase });
  const base = (opts.bffUrl ?? '').trim().replace(/\/+$/, '');
  const fetchFn = opts.fetchFn ?? globalThis.fetch;

  return {
    getSessionTree: async () => summarizeSessionTree(opts.getEntries(), opts.activeLeafEntryId),
    listCheckpoints: opts.workspaceCwd
      ? () => mgr.listCheckpoints(opts.sessionId, opts.workspaceCwd)
      : undefined,
    createCheckpoint: opts.workspaceCwd
      ? async () => {
          const cp = await mgr.createManualSnapshot({
            sessionId: opts.sessionId,
            ownerUserId: opts.userId,
            workspaceCwd: opts.workspaceCwd,
          });
          if (opts.notifyBff && base) {
            void notifyCheckpointToGo({ bffUrl: base, sidecarToken: opts.sidecarToken, mcpScopeToken: opts.mcpScopeToken, record: cp, fetchFn });
          }
          return cp;
        }
      : undefined,
    diffCheckpoint: opts.workspaceCwd
      ? (cid) => mgr.diffCheckpoint({ sessionId: opts.sessionId, checkpointId: cid, workspaceCwd: opts.workspaceCwd })
      : undefined,
    restoreCheckpoint: opts.workspaceCwd
      ? (cid) => mgr.restoreCheckpoint({
          sessionId: opts.sessionId,
          checkpointId: cid,
          workspaceCwd: opts.workspaceCwd,
          ownerUserId: opts.userId,
          hasActiveModifyingTurn: opts.hasActiveModifyingTurn,
        })
      : undefined,
    watchAction: async (action, signal) => {
      if (!opts.notifyBff || !base) {
        if (action.kind === 'list') {
          return { ok: true, status: 200, command: '/watch', summary: '当前无活跃盯盘任务', text: '当前无活跃盯盘任务', data: { watches: [], source: 'offline_fallback' } };
        }
        if (action.kind === 'cancel') {
          return { ok: false, status: 503, command: '/watch', error: '控制面未配置，无法取消盯盘' };
        }
        const text = `有界盯盘已校验：interval=${action.intervalSec}s, max_rounds=${action.maxRounds}`;
        return { ok: true, status: 200, command: '/watch', summary: text, text, data: { spec: action, source: 'offline_fallback' } };
      }
      const headers: Record<string, string> = {
        'content-type': 'application/json',
        ...(opts.sidecarToken ? { authorization: `Bearer ${opts.sidecarToken}` } : {}),
        ...(opts.userId ? { 'X-Kubea-User-Id': opts.userId } : {}),
      };
      const reqSig = signal ? AbortSignal.any([signal, AbortSignal.timeout(5000)]) : AbortSignal.timeout(5000);
      try {
        if (action.kind === 'list') {
          const r = await fetchFn(`${base}/api/agent/sessions/${encodeURIComponent(opts.sessionId)}/watches`, { headers, signal: reqSig });
          if (!r.ok) return { ok: false, status: r.status, command: '/watch', error: `查询盯盘失败 (${r.status})` };
          const body = (await r.json().catch(() => ({}))) as { data?: unknown };
          const text = '已获取当前会话盯盘列表。';
          return { ok: true, status: 200, command: '/watch', summary: text, text, data: { watches: body.data ?? body, source: 'bff' } };
        }
        if (action.kind === 'cancel') {
          const r = await fetchFn(`${base}/api/agent/sessions/${encodeURIComponent(opts.sessionId)}/watches/${encodeURIComponent(action.watchId)}/cancel`, { method: 'POST', headers, signal: reqSig });
          if (!r.ok) return { ok: false, status: r.status, command: '/watch', error: `取消盯盘失败 (${r.status})` };
          const text = `已取消盯盘任务 ${action.watchId}。`;
          return { ok: true, status: 200, command: '/watch', summary: text, text, data: { watch_id: action.watchId, status: 'cancelled' } };
        }
        const r = await fetchFn(`${base}/api/agent/sessions/${encodeURIComponent(opts.sessionId)}/watches`, {
          method: 'POST',
          headers,
          body: JSON.stringify({
            prompt: action.prompt,
            interval_sec: action.intervalSec,
            max_rounds: action.maxRounds,
            ...(action.maxCostUsd !== undefined ? { max_cost_usd: action.maxCostUsd } : {}),
            ...(action.stopCondition ? { stop_condition: action.stopCondition } : {}),
          }),
          signal: reqSig,
        });
        if (!r.ok) return { ok: false, status: r.status, command: '/watch', error: `创建盯盘失败 (${r.status})` };
        const body = (await r.json().catch(() => ({}))) as { data?: unknown };
        const text = `已创建有界盯盘任务（间隔 ${action.intervalSec}s，最多 ${action.maxRounds} 轮）。`;
        return { ok: true, status: 200, command: '/watch', summary: text, text, data: { watch: body.data ?? body } };
      } catch (err) {
        return { ok: false, status: 503, command: '/watch', error: err instanceof Error ? err.message : String(err) };
      }
    },
  };
}
