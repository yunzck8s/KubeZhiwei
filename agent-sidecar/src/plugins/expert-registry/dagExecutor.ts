import type { AgentMessage } from '@earendil-works/pi-agent-core';
import type { PluginStorageView } from '../../extensions/api.ts';
import { sanitizeArchiveContent } from '../../extensions/storage.ts';
import type { SubagentTaskRecord, SubagentTaskStatus, SubagentTaskUsageSummary } from '../../harness/types.ts';
import { stripThinkTags } from '../../thinking.ts';
import type { ExpertSpec } from './loader.ts';

export const MAX_DAG_NODES = 8;
export const DEFAULT_SUBAGENT_RESUME_TTL_MS = 60 * 60 * 1000;
export const DEFAULT_MAX_MANAGED_TRANSCRIPTS = 256;
export const DEFAULT_MAX_MANAGED_WHITEBOARD_ENTRIES = 256;
const DAG_NODE_ID_RE = /^[a-zA-Z0-9._-]{1,64}$/;

export interface DagTaskSpec {
  id: string; subagent_type: string; description?: string; prompt: string;
  depends_on?: string[]; artifact_key?: string; resume_task_id?: string;
}

export interface DagNodeOutcome {
  id: string; task_id: string; subagent_type: string; status: SubagentTaskStatus;
  summary: string; artifact_key?: string; evidence_refs: string[];
  usage: SubagentTaskUsageSummary; error?: string;
}

export function validateDagTasks(
  tasks: readonly DagTaskSpec[],
  allowedSpecs: Readonly<Record<string, Pick<ExpertSpec, 'name'>>>,
  maxNodes = MAX_DAG_NODES,
): { ok: true; order: string[] } | { ok: false; error: string } {
  const cap = Math.max(1, Math.min(MAX_DAG_NODES, Math.floor(maxNodes)));
  if (!Array.isArray(tasks) || tasks.length === 0) return { ok: false, error: 'DAG tasks 不能为空' };
  if (tasks.length > cap) return { ok: false, error: `DAG 节点数 ${tasks.length} 超过上限 ${cap}` };

  const byId = new Map<string, DagTaskSpec>();
  for (const t of tasks) {
    const id = typeof t?.id === 'string' ? t.id.trim() : '';
    if (!id || !DAG_NODE_ID_RE.test(id)) return { ok: false, error: `非法 DAG 节点 ID: "${String(t?.id ?? '')}"` };
    if (byId.has(id)) return { ok: false, error: `重复的 DAG 节点 ID: "${id}"` };
    const role = typeof t.subagent_type === 'string' ? t.subagent_type.trim() : '';
    if (!role || role === 'general-purpose' || !Object.prototype.hasOwnProperty.call(allowedSpecs, role)) {
      return { ok: false, error: `DAG 节点 "${id}" 引用了未授权或未知专家角色: "${role}"` };
    }
    if (typeof t.prompt !== 'string' || !t.prompt.trim()) return { ok: false, error: `DAG 节点 "${id}" 缺少 prompt` };
    byId.set(id, { ...t, id, subagent_type: role });
  }

  const inDegree = new Map<string, number>();
  const children = new Map<string, string[]>();
  for (const id of byId.keys()) {
    inDegree.set(id, 0);
    children.set(id, []);
  }

  for (const t of byId.values()) {
    const seenDep = new Set<string>();
    for (const rawDep of Array.isArray(t.depends_on) ? t.depends_on : []) {
      const dep = typeof rawDep === 'string' ? rawDep.trim() : '';
      if (!dep) continue;
      if (dep === t.id) return { ok: false, error: `DAG 节点 "${t.id}" 禁止自依赖` };
      if (!byId.has(dep)) return { ok: false, error: `DAG 节点 "${t.id}" 依赖不存在的前置节点 "${dep}"` };
      if (seenDep.has(dep)) continue;
      seenDep.add(dep);
      children.get(dep)!.push(t.id);
      inDegree.set(t.id, (inDegree.get(t.id) ?? 0) + 1);
    }
  }

  const ready = [...inDegree.entries()].filter(([, d]) => d === 0).map(([id]) => id);
  const order: string[] = [];
  while (ready.length > 0) {
    const cur = ready.shift()!;
    order.push(cur);
    for (const next of children.get(cur) ?? []) {
      const nextDeg = (inDegree.get(next) ?? 1) - 1;
      inDegree.set(next, nextDeg);
      if (nextDeg === 0) ready.push(next);
    }
  }

  if (order.length !== byId.size) {
    const stuck = [...inDegree.entries()].filter(([, d]) => d > 0).map(([id]) => id);
    return { ok: false, error: `DAG 检测到循环依赖: ${stuck.join(', ')}` };
  }
  return { ok: true, order };
}

export interface WhiteboardEntry {
  artifactKey: string; taskId: string; subagentType: string;
  ownerUserId: string; sessionId: string; branchId: string;
  summary: string; evidenceRefs: string[]; archivedRefId?: string; createdAt: number;
}

export interface StoredSubagentTranscript {
  taskId: string; ownerUserId: string; sessionId: string; branchId: string; subagentType: string;
  messages: AgentMessage[]; evidenceRefs: string[]; artifactRefId?: string; createdAt: number; expiresAt: number;
}

export function sanitizeSubagentMessages(messages: readonly AgentMessage[]): AgentMessage[] {
  const out: AgentMessage[] = [];
  for (const m of messages) {
    const rec = m as { role?: string; content?: unknown; stopReason?: string };
    if (rec.role === 'system') continue;
    if (rec.role === 'assistant' && rec.stopReason === 'error') continue;
    if (typeof rec.content === 'string') {
      out.push({ ...m, content: sanitizeArchiveContent(stripThinkTags(rec.content)) } as AgentMessage);
    } else if (Array.isArray(rec.content)) {
      const cleaned = rec.content
        .filter((b: { type?: string }) => b?.type !== 'thinking')
        .map((b: Record<string, unknown>) => {
          const cp = { ...b };
          delete cp.thinkingSignature;
          delete cp.textSignature;
          delete cp.thoughtSignature;
          if (cp.type === 'text' && typeof cp.text === 'string') {
            cp.text = sanitizeArchiveContent(stripThinkTags(cp.text));
          }
          return cp;
        });
      out.push({ ...m, content: cleaned } as unknown as AgentMessage);
    } else {
      out.push(structuredClone(m));
    }
  }
  return out;
}

/**
 * Managed whiteboard & transcript store scoped strictly to `(ownerUserId, sessionId, branchId)`.
 * NEVER writes to `.kubea-subagents` inside the user workspace; delegates blob archival to `PluginStorageView`.
 */
export class SubagentManagedStore {
  private readonly whiteboard = new Map<string, WhiteboardEntry>();
  private readonly transcripts = new Map<string, StoredSubagentTranscript>();
  private readonly now: () => number;
  private readonly maxTranscripts: number;
  private readonly maxWhiteboardEntries: number;

  constructor(
    now: () => number = Date.now,
    opts?: { maxTranscripts?: number; maxWhiteboardEntries?: number },
  ) {
    this.now = now;
    this.maxTranscripts = Math.max(8, Math.floor(opts?.maxTranscripts ?? DEFAULT_MAX_MANAGED_TRANSCRIPTS));
    this.maxWhiteboardEntries = Math.max(8, Math.floor(opts?.maxWhiteboardEntries ?? DEFAULT_MAX_MANAGED_WHITEBOARD_ENTRIES));
  }

  prune(nowMs = this.now()): { removedTranscripts: number; removedWhiteboard: number } {
    let removedTranscripts = 0;
    let removedWhiteboard = 0;
    for (const [id, rec] of this.transcripts) {
      if (rec.expiresAt <= nowMs) {
        this.transcripts.delete(id);
        removedTranscripts += 1;
      }
    }
    if (this.transcripts.size > this.maxTranscripts) {
      const oldest = [...this.transcripts.entries()].sort((a, b) => a[1].createdAt - b[1].createdAt);
      for (const [id] of oldest.slice(0, this.transcripts.size - this.maxTranscripts)) {
        this.transcripts.delete(id);
        removedTranscripts += 1;
      }
    }
    if (this.whiteboard.size > this.maxWhiteboardEntries) {
      const oldest = [...this.whiteboard.entries()].sort((a, b) => a[1].createdAt - b[1].createdAt);
      for (const [key] of oldest.slice(0, this.whiteboard.size - this.maxWhiteboardEntries)) {
        this.whiteboard.delete(key);
        removedWhiteboard += 1;
      }
    }
    return { removedTranscripts, removedWhiteboard };
  }

  private wbKey(ownerUserId: string, sessionId: string, branchId: string, artifactKey: string): string {
    return JSON.stringify([ownerUserId, sessionId, branchId, artifactKey]);
  }

  async writeWhiteboard(opts: {
    ownerUserId?: string;
    sessionId: string;
    branchId?: string;
    artifactKey: string;
    taskId: string;
    subagentType: string;
    summary: string;
    evidenceRefs?: string[];
    storage?: PluginStorageView;
  }): Promise<WhiteboardEntry> {
    const owner = opts.ownerUserId?.trim() ?? '';
    const branch = opts.branchId?.trim() ?? '';
    const safeSummary = sanitizeArchiveContent(stripThinkTags(opts.summary)).trim();
    const refs = [...new Set((opts.evidenceRefs ?? []).filter(Boolean))];
    let archivedRefId: string | undefined;
    if (opts.storage) {
      const archived = await opts.storage.archiveOutput({
        sourceTool: 'Agent',
        kind: 'subagent_whiteboard',
        taskId: opts.taskId,
        branchId: branch,
        content: JSON.stringify({
          artifact_key: opts.artifactKey,
          task_id: opts.taskId,
          subagent_type: opts.subagentType,
          summary: safeSummary,
          evidence_refs: refs,
        }),
      });
      if (archived.ok && archived.refId) {
        archivedRefId = archived.refId;
        if (!refs.includes(archived.refId)) refs.push(archived.refId);
      }
    }
    const entry: WhiteboardEntry = {
      artifactKey: opts.artifactKey, taskId: opts.taskId, subagentType: opts.subagentType,
      ownerUserId: owner, sessionId: opts.sessionId, branchId: branch,
      summary: safeSummary, evidenceRefs: refs, archivedRefId, createdAt: this.now(),
    };
    this.whiteboard.set(this.wbKey(owner, opts.sessionId, branch, opts.artifactKey), entry);
    this.prune();
    return entry;
  }

  readWhiteboard(opts: { ownerUserId?: string; sessionId: string; branchId?: string; artifactKey: string }): WhiteboardEntry | undefined {
    return this.whiteboard.get(this.wbKey(opts.ownerUserId?.trim() ?? '', opts.sessionId, opts.branchId?.trim() ?? '', opts.artifactKey));
  }

  async saveTranscript(opts: {
    taskId: string; ownerUserId?: string; sessionId: string; branchId?: string; subagentType: string;
    messages: readonly AgentMessage[]; evidenceRefs?: string[]; ttlMs?: number; storage?: PluginStorageView;
  }): Promise<StoredSubagentTranscript> {
    const owner = opts.ownerUserId?.trim() ?? '';
    const branch = opts.branchId?.trim() ?? '';
    const cleanMessages = sanitizeSubagentMessages(opts.messages);
    const refs = [...new Set((opts.evidenceRefs ?? []).filter(Boolean))];
    const createdAt = this.now();
    const ttlMs = typeof opts.ttlMs === 'number' && opts.ttlMs > 0 ? opts.ttlMs : DEFAULT_SUBAGENT_RESUME_TTL_MS;
    let artifactRefId: string | undefined;
    if (opts.storage) {
      const archived = await opts.storage.archiveOutput({
        sourceTool: 'Agent',
        kind: 'subagent_transcript',
        taskId: opts.taskId,
        branchId: branch,
        content: JSON.stringify({
          task_id: opts.taskId,
          subagent_type: opts.subagentType,
          messages: cleanMessages,
          evidence_refs: refs,
        }),
      });
      if (archived.ok && archived.refId) {
        artifactRefId = archived.refId;
        if (!refs.includes(archived.refId)) refs.push(archived.refId);
      }
    }
    const record: StoredSubagentTranscript = {
      taskId: opts.taskId, ownerUserId: owner, sessionId: opts.sessionId, branchId: branch, subagentType: opts.subagentType,
      messages: cleanMessages, evidenceRefs: refs, artifactRefId, createdAt, expiresAt: createdAt + ttlMs,
    };
    this.transcripts.set(opts.taskId, record);
    this.prune();
    return record;
  }

  loadTranscriptForResume(opts: {
    taskId: string;
    ownerUserId?: string;
    sessionId: string;
    branchId?: string;
  }):
    | { ok: true; record: StoredSubagentTranscript }
    | { ok: false; status: 'not_found' | 'forbidden' | 'expired'; error: string } {
    const rec = this.transcripts.get(opts.taskId);
    if (!rec) return { ok: false, status: 'not_found', error: `未找到可续接的子任务: ${opts.taskId}` };
    const reqOwner = opts.ownerUserId?.trim() ?? '';
    const reqBranch = opts.branchId?.trim() ?? '';
    if (rec.sessionId !== opts.sessionId || rec.ownerUserId !== reqOwner || rec.branchId !== reqBranch) {
      return { ok: false, status: 'forbidden', error: '子任务续接被拒绝：用户、会话或分支归属不匹配' };
    }
    if (this.now() > rec.expiresAt) {
      this.transcripts.delete(opts.taskId);
      return { ok: false, status: 'expired', error: `子任务 ${opts.taskId} 转录已过期，无法续接` };
    }
    return {
      ok: true,
      record: { ...rec, messages: rec.messages.map((m) => structuredClone(m)), evidenceRefs: [...rec.evidenceRefs] },
    };
  }
}

export interface ExecuteDagBatchOptions {
  tasks: readonly DagTaskSpec[]; specs: Readonly<Record<string, Pick<ExpertSpec, 'name'>>>;
  sessionId: string; turnId: string; ownerUserId?: string; branchId?: string; parentTaskId?: string;
  maxNodes?: number; store?: SubagentManagedStore; signal?: AbortSignal;
  allocateTaskId: (nodeId: string) => string;
  persistTask?: (record: SubagentTaskRecord) => Promise<void> | void;
  onNodeCancelled?: (node: DagTaskSpec, taskId: string, reason: string) => void;
  runNode: (ctx: { node: DagTaskSpec; taskId: string; upstreamContext: string; signal?: AbortSignal }) => Promise<DagNodeOutcome>;
}

/**
 * Execute an acyclic subagent DAG without EVER holding a semaphore slot while waiting on `depends_on`.
 * Upstream failure/cancellation cascades to dependent nodes as `cancelled` with reason.
 */
export async function executeDagBatch(opts: ExecuteDagBatchOptions): Promise<{
  ok: boolean;
  error?: string;
  outcomes: DagNodeOutcome[];
}> {
  const valid = validateDagTasks(opts.tasks, opts.specs, opts.maxNodes);
  if (!valid.ok) return { ok: false, error: valid.error, outcomes: [] };

  const taskMap = new Map<string, DagTaskSpec>();
  const taskIdByNode = new Map<string, string>();
  const statusByNode = new Map<string, SubagentTaskStatus>();
  const outcomeByNode = new Map<string, DagNodeOutcome>();
  const children = new Map<string, string[]>();

  for (const raw of opts.tasks) {
    const id = raw.id.trim();
    const deps = [...new Set((raw.depends_on ?? []).map((d) => d.trim()).filter(Boolean))];
    taskMap.set(id, { ...raw, id, depends_on: deps });
    taskIdByNode.set(id, opts.allocateTaskId(id));
    statusByNode.set(id, 'queued');
    children.set(id, []);
  }
  for (const node of taskMap.values()) {
    for (const dep of node.depends_on ?? []) children.get(dep)!.push(node.id);
  }

  const persist = async (node: DagTaskSpec, status: SubagentTaskStatus, extra?: Partial<SubagentTaskRecord>) => {
    await opts.persistTask?.({
      task_id: taskIdByNode.get(node.id)!,
      session_id: opts.sessionId,
      turn_id: opts.turnId,
      parent_task_id: opts.parentTaskId,
      owner_user_id: opts.ownerUserId,
      subagent_type: node.subagent_type,
      depends_on: node.depends_on,
      status,
      artifact_key: node.artifact_key,
      ...extra,
    });
  };

  for (const id of valid.order) await persist(taskMap.get(id)!, 'queued');

  const inFlight = new Set<Promise<void>>();
  const cancelNode = async (nodeId: string, reason: string) => {
    if (statusByNode.get(nodeId) !== 'queued') return;
    const node = taskMap.get(nodeId)!;
    const taskId = taskIdByNode.get(nodeId)!;
    statusByNode.set(nodeId, 'cancelled');
    outcomeByNode.set(nodeId, {
      id: nodeId,
      task_id: taskId,
      subagent_type: node.subagent_type,
      status: 'cancelled',
      summary: reason,
      artifact_key: node.artifact_key,
      evidence_refs: [],
      usage: { total_tokens: 0, tool_uses: 0, duration_ms: 0 },
      error: reason,
    });
    opts.onNodeCancelled?.(node, taskId, reason);
    await persist(node, 'cancelled', { error_msg: reason });
    for (const childId of children.get(nodeId) ?? []) {
      await cancelNode(childId, `上游依赖任务 ${nodeId} 未成功完成（${reason}）`);
    }
  };

  const buildUpstreamContext = (node: DagTaskSpec): string =>
    (node.depends_on ?? [])
      .map((depId) => {
        const depNode = taskMap.get(depId);
        const depOut = outcomeByNode.get(depId);
        if (!depOut) return '';
        const wb =
          depNode?.artifact_key && opts.store
            ? opts.store.readWhiteboard({
                ownerUserId: opts.ownerUserId,
                sessionId: opts.sessionId,
                branchId: opts.branchId,
                artifactKey: depNode.artifact_key,
              })
            : undefined;
        const refs = wb?.evidenceRefs ?? depOut.evidence_refs;
        return `[上游白板 ${depId}${depNode?.artifact_key ? ` / artifact_key=${depNode.artifact_key}` : ''} (${depOut.subagent_type})]${
          refs.length > 0 ? `\nevidence_refs: ${refs.join(', ')}` : ''
        }\n${wb?.summary ?? depOut.summary}`;
      })
      .filter(Boolean)
      .join('\n\n');

  const scheduleReady = async () => {
    for (const id of valid.order) {
      if (statusByNode.get(id) !== 'queued') continue;
      const node = taskMap.get(id)!;
      if (opts.signal?.aborted) {
        await cancelNode(id, '主回合已中止');
        continue;
      }
      const deps = node.depends_on ?? [];
      const failedDep = deps.find((d) => statusByNode.get(d) === 'failed' || statusByNode.get(d) === 'cancelled');
      if (failedDep) {
        await cancelNode(id, `上游依赖任务 ${failedDep} 失败或取消`);
        continue;
      }
      if (!deps.every((d) => statusByNode.get(d) === 'completed')) continue;

      statusByNode.set(id, 'running');
      const taskId = taskIdByNode.get(id)!;
      const upstreamContext = buildUpstreamContext(node);
      const p = (async () => {
        try {
          const outcome = await opts.runNode({ node, taskId, upstreamContext, signal: opts.signal });
          statusByNode.set(id, outcome.status);
          outcomeByNode.set(id, outcome);
          if (outcome.status === 'failed' || outcome.status === 'cancelled') {
            for (const childId of children.get(id) ?? []) {
              await cancelNode(childId, `上游依赖任务 ${id} ${outcome.status === 'failed' ? '失败' : '取消'}`);
            }
          }
        } catch (err) {
          const msg = err instanceof Error ? err.message : String(err);
          statusByNode.set(id, 'failed');
          outcomeByNode.set(id, {
            id,
            task_id: taskId,
            subagent_type: node.subagent_type,
            status: 'failed',
            summary: msg,
            artifact_key: node.artifact_key,
            evidence_refs: [],
            usage: { total_tokens: 0, tool_uses: 0, duration_ms: 0 },
            error: msg,
          });
          await persist(node, 'failed', { error_msg: msg });
          for (const childId of children.get(id) ?? []) {
            await cancelNode(childId, `上游依赖任务 ${id} 异常失败`);
          }
        }
      })();
      inFlight.add(p);
      void p.finally(() => inFlight.delete(p));
    }
  };

  while (true) {
    await scheduleReady();
    if (inFlight.size === 0) break;
    await Promise.race(inFlight);
  }
  for (const id of valid.order) {
    if (statusByNode.get(id) === 'queued') await cancelNode(id, '依赖未满足');
  }
  const outcomes = valid.order.map((id) => outcomeByNode.get(id)!);
  return { ok: outcomes.every((o) => o.status === 'completed'), outcomes };
}
