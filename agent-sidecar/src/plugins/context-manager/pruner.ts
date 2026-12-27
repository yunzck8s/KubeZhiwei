import type { AgentMessage } from '@earendil-works/pi-agent-core';
import {
  isKubeaK8sWriteTool,
  isKubeaMemoryWriteTool,
  isKubeaNotifyTool,
} from '../../remediationPermissions.ts';
import { SECRET_OOB_TOOL_NAME } from '../../interactiveTools.ts';
import { IMAGE_BLOCK_EQUIV_CHARS, countImageBlocks, estimateContentChars } from '../../harness/pi/contentEstimate.ts';

const PROTECTED_TOOLS = new Set([
  'TodoWrite',
  'Agent',
  'Task',
  'Write',
  'Edit',
  'MultiEdit',
  'AskUserQuestion',
  'ExitPlanMode',
  'EnterPlanMode',
  'ToolSearch',
  'mcp__kubea__host_exec',
  SECRET_OOB_TOOL_NAME,
]);

const WRITE_K8S_MCP_TOOLS = new Set([
  'mcp__kubernetes__pods_delete',
  'mcp__kubernetes__pods_exec',
  'mcp__kubernetes__pods_run',
  'mcp__kubernetes__resources_create_or_update',
  'mcp__kubernetes__resources_delete',
  'mcp__kubernetes__resources_scale',
]);

const REF_ID_EXTRACT_RE = /ref_id=([a-zA-Z0-9_-]{4,64})/;

export interface PruneDecision {
  readonly triggered: boolean;
  readonly reason: string;
  readonly freed_tokens: number;
  readonly cache_rebuild_cost_tokens: number;
  readonly pruned_count: number;
  readonly protected_count: number;
  readonly overflow_risk: boolean;
}

export interface PrunerOptions {
  contextWindow: number;
  protectRecentSteps?: number;
  minPruneChars?: number;
  overflowRatio?: number;
  expectedRemainingTurns?: number;
  lastRealInputTokens?: number;
  cacheReadTokens?: number;
  archiveBeforePrune?: (toolName: string, content: string) => Promise<string | undefined>;
}

export interface PruneResult {
  readonly messages: AgentMessage[];
  readonly decision: PruneDecision;
}

function isProtectedToolResult(toolName: string, text: string, isError: boolean): boolean {
  if (isError) return true;
  if (PROTECTED_TOOLS.has(toolName)) return true;
  if (WRITE_K8S_MCP_TOOLS.has(toolName)) return true;
  if (isKubeaK8sWriteTool(toolName) || isKubeaMemoryWriteTool(toolName) || isKubeaNotifyTool(toolName)) return true;
  if (toolName.startsWith('mcp__kubea__remediate_')) return true;
  if (text.includes('ticket_id') || text.includes('receipt')) return true;
  return false;
}

function getToolResultText(msg: AgentMessage): string {
  const content = (msg as { content?: unknown }).content;
  if (typeof content === 'string') return content;
  if (!Array.isArray(content)) return '';
  return content
    .filter((b: { type?: string }) => b?.type === 'text')
    .map((b: { text?: string }) => b.text ?? '')
    .join('\n');
}

function approxTokens(chars: number): number {
  return Math.ceil(chars / 3.5);
}

/**
 * Evaluate whether L1 pruning yields positive net token/cache benefit or prevents overflow.
 * When prompt caching is warm (`cacheReadTokens > 0`), mutating an earlier prefix invalidates
 * downstream cache entries (~1.25x cache write penalty on rewritten suffix) versus saving
 * `freedTokens * expectedRemainingTurns` over subsequent steps.
 */
export function evaluateCachePruningBenefit(opts: {
  freedTokens: number;
  cacheReadTokens: number;
  suffixTokens: number;
  currentContextTokens: number;
  contextWindow: number;
  overflowRatio: number;
  expectedRemainingTurns: number;
}): { shouldPrune: boolean; overflowRisk: boolean; cacheRebuildCostTokens: number; reason: string } {
  const overflowRisk =
    opts.contextWindow > 0 && opts.currentContextTokens >= Math.floor(opts.contextWindow * opts.overflowRatio);
  if (opts.freedTokens <= 0) {
    return { shouldPrune: false, overflowRisk, cacheRebuildCostTokens: 0, reason: 'no_prunable_candidates' };
  }
  const hasWarmCache = opts.cacheReadTokens > 0;
  // Cache rebuild cost: re-writing the invalidated suffix costs ~0.25x surcharge per token on Anthropic cache_write
  // vs normal read, plus losing 0.9x cache-read discount on one step (~1.15x equivalent of uncached suffix fraction).
  const cacheRebuildCostTokens = hasWarmCache ? Math.round(opts.suffixTokens * 0.35) : 0;
  const projectedSavings = opts.freedTokens * Math.max(1, opts.expectedRemainingTurns);

  if (overflowRisk) {
    return {
      shouldPrune: true,
      overflowRisk: true,
      cacheRebuildCostTokens,
      reason: 'overflow_risk',
    };
  }
  if (!hasWarmCache || projectedSavings > cacheRebuildCostTokens) {
    return {
      shouldPrune: true,
      overflowRisk: false,
      cacheRebuildCostTokens,
      reason: hasWarmCache ? 'positive_cache_benefit' : 'cold_cache_savings',
    };
  }
  return {
    shouldPrune: false,
    overflowRisk: false,
    cacheRebuildCostTokens,
    reason: 'cache_rebuild_exceeds_savings',
  };
}

/**
 * L1 cache-aware dynamic pruning over old read-only tool results.
 * - Strictly preserves the last `protectRecentSteps` assistant/toolResult batches.
 * - Never drops toolCall/toolResult pairing, write receipts, OOB receipts, TodoWrite, subagent results, or errors.
 * - Never mutates original message objects in place (returns shallow copies).
 */
export async function pruneContextMessagesL1(
  messages: readonly AgentMessage[],
  opts: PrunerOptions,
): Promise<PruneResult> {
  const protectSteps = Math.max(1, opts.protectRecentSteps ?? 3);
  const minPruneChars = Math.max(256, opts.minPruneChars ?? 1200);
  const overflowRatio = opts.overflowRatio ?? 0.7;
  const expectedRemainingTurns = Math.max(1, opts.expectedRemainingTurns ?? 3);

  // Locate start index of the protected recent tail (last N assistant steps + their toolResults)
  let assistantSeen = 0;
  let protectedStartIdx = messages.length;
  for (let i = messages.length - 1; i >= 0; i--) {
    if (messages[i].role === 'assistant') {
      assistantSeen += 1;
      protectedStartIdx = i;
      if (assistantSeen >= protectSteps) break;
    }
  }

  // Track latest occurrence per toolName so superseded queries can be detected.
  const latestByTool = new Map<string, number>();
  for (let i = 0; i < messages.length; i++) {
    const m = messages[i] as { role?: string; toolName?: string };
    if (m.role === 'toolResult' && m.toolName) {
      latestByTool.set(m.toolName, i);
    }
  }

  let totalChars = 0;
  for (const m of messages) {
    totalChars += estimateContentChars((m as { content?: unknown }).content);
  }
  const currentContextTokens = opts.lastRealInputTokens && opts.lastRealInputTokens > 0
    ? opts.lastRealInputTokens
    : approxTokens(totalChars);

  const candidates: Array<{ index: number; toolName: string; text: string; imageCount: number; effectiveChars: number; superseded: boolean; existingRefId?: string }> = [];
  let protectedCount = 0;

  for (let i = 0; i < protectedStartIdx; i++) {
    const m = messages[i] as { role?: string; toolName?: string; isError?: boolean; content?: unknown };
    if (m.role !== 'toolResult') continue;
    const toolName = m.toolName ?? '';
    const text = getToolResultText(messages[i]);
    const imageCount = countImageBlocks(m.content);
    const effectiveChars = text.length + imageCount * IMAGE_BLOCK_EQUIV_CHARS;
    if (isProtectedToolResult(toolName, text, Boolean(m.isError))) {
      protectedCount += 1;
      continue;
    }
    if (text.startsWith('[L1 已裁剪旧只读结果')) {
      protectedCount += 1;
      continue;
    }
    const superseded = (latestByTool.get(toolName) ?? -1) > i;
    if (effectiveChars < minPruneChars && !superseded) {
      protectedCount += 1;
      continue;
    }
    if (effectiveChars < 300) {
      protectedCount += 1;
      continue;
    }
    const refMatch = REF_ID_EXTRACT_RE.exec(text);
    candidates.push({
      index: i,
      toolName,
      text,
      imageCount,
      effectiveChars,
      superseded,
      existingRefId: refMatch?.[1],
    });
  }

  if (candidates.length === 0) {
    return {
      messages: [...messages],
      decision: {
        triggered: false,
        reason: 'no_prunable_candidates',
        freed_tokens: 0,
        cache_rebuild_cost_tokens: 0,
        pruned_count: 0,
        protected_count: protectedCount,
        overflow_risk: opts.contextWindow > 0 && currentContextTokens >= Math.floor(opts.contextWindow * overflowRatio),
      },
    };
  }

  const firstCandidateIdx = candidates[0].index;
  let suffixChars = 0;
  for (let i = firstCandidateIdx; i < messages.length; i++) {
    suffixChars += estimateContentChars((messages[i] as { content?: unknown }).content);
  }
  const estimatedFreedChars = candidates.reduce((sum, c) => sum + Math.max(0, c.effectiveChars - 180), 0);
  const freedTokens = approxTokens(estimatedFreedChars);

  const benefit = evaluateCachePruningBenefit({
    freedTokens,
    cacheReadTokens: opts.cacheReadTokens ?? 0,
    suffixTokens: approxTokens(suffixChars),
    currentContextTokens,
    contextWindow: opts.contextWindow,
    overflowRatio,
    expectedRemainingTurns,
  });

  if (!benefit.shouldPrune) {
    return {
      messages: [...messages],
      decision: {
        triggered: false,
        reason: benefit.reason,
        freed_tokens: freedTokens,
        cache_rebuild_cost_tokens: benefit.cacheRebuildCostTokens,
        pruned_count: 0,
        protected_count: protectedCount,
        overflow_risk: benefit.overflowRisk,
      },
    };
  }

  const out = [...messages];
  let prunedCount = 0;
  let actualFreedChars = 0;

  for (const c of candidates) {
    let refId = c.existingRefId;
    if (!refId && opts.archiveBeforePrune && c.text.length >= 300) {
      refId = await opts.archiveBeforePrune(c.toolName, c.text).catch(() => undefined);
    }
    const headerLine = c.text.split(/\r?\n/).find((l) => l.trim().length > 0)?.slice(0, 120) ?? '';
    const refHint = refId
      ? `ref_id=${refId}（可用 recall_archived_output 回查）`
      : '未归档（如需精确明细请重新调用该只读工具）';
    const reasonTag = c.superseded ? '已被更新查询覆盖' : '较早的长只读结果';
    const imgTag = c.imageCount > 0 ? ` | 含 ${c.imageCount} 张图片` : '';
    const tombstone = `[L1 已裁剪旧只读结果: tool=${c.toolName} | reason=${reasonTag} | orig_chars=${c.effectiveChars}${imgTag} | ${refHint}${headerLine ? ` | 首行=${headerLine}` : ''}]`;
    const orig = out[c.index] as Record<string, unknown>;
    out[c.index] = {
      ...orig,
      content: [{ type: 'text', text: tombstone }],
    } as AgentMessage;
    prunedCount += 1;
    actualFreedChars += Math.max(0, c.effectiveChars - tombstone.length);
  }

  return {
    messages: out,
    decision: {
      triggered: prunedCount > 0,
      reason: benefit.reason,
      freed_tokens: approxTokens(actualFreedChars),
      cache_rebuild_cost_tokens: benefit.cacheRebuildCostTokens,
      pruned_count: prunedCount,
      protected_count: protectedCount,
      overflow_risk: benefit.overflowRisk,
    },
  };
}
