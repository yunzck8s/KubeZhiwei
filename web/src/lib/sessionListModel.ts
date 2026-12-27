// AI 会话列表与分类纯函数工具（供 SessionList、AiAssistant 及 node:test 复用）。
import type {
  AgentCostStatus,
  AiModel,
  AiProvider,
  AiSession,
  AiSessionMessage,
  ChatUsage,
  ContextUsageCategory,
  ContextUsageInfo,
  Effort,
  ModelRef,
} from '../api/ai.ts'
import { formatAssistantCostMetric } from './assistantCostFormat.ts'
import { withHistoryStatus } from './turnCompletion.ts'
import { isDeniedToolPreview, isTimeoutToolPreview } from './aiInspectorModel.ts'
import type { PendingConfirmEntry, SettledToolEntry } from './aiInspectorModel.ts'

export const PINNED_STORAGE_KEY = 'kubea_ai_pinned_sessions'
export const AI_SIDEBAR_COLLAPSED_KEY = 'kubea_ai_sidebar_collapsed'

export type SessionFilterMode = 'human' | 'investigate' | 'schedule'

function isInvestigateKind(s: AiSession): boolean {
  return s.kind === 'investigate' || s.title.startsWith('告警分诊：')
}

function isLegacyInspectionKind(s: AiSession): boolean {
  return s.kind === 'inspection' || s.title.startsWith('智能巡检解读：')
}

function isScheduleKind(s: AiSession): boolean {
  return s.kind === 'schedule'
}

export interface ClassifiedAiSessions {
  human: AiSession[]
  investigate: AiSession[]
  schedule: AiSession[]
  humanCount: number
  investigateCount: number
  scheduleCount: number
  pendingTitleCount: number
}

export function classifyAiSessions(sessions: AiSession[]): ClassifiedAiSessions {
  const human: AiSession[] = []
  const investigate: AiSession[] = []
  const schedule: AiSession[] = []
  let pendingTitleCount = 0

  for (const s of sessions) {
    if (isLegacyInspectionKind(s)) continue
    if (isScheduleKind(s)) {
      schedule.push(s)
    } else if (isInvestigateKind(s)) {
      investigate.push(s)
    } else {
      human.push(s)
      if (s.title?.trim() && !s.title_source) pendingTitleCount++
    }
  }

  return {
    human,
    investigate,
    schedule,
    humanCount: human.length,
    investigateCount: investigate.length,
    scheduleCount: schedule.length,
    pendingTitleCount,
  }
}

export function filterVisibleAiSessions(
  sessions: AiSession[],
  mode: SessionFilterMode,
  activeSessionId = '',
): AiSession[] {
  if (mode === 'investigate') {
    return sessions.filter((s) => isInvestigateKind(s))
  }
  if (mode === 'schedule') {
    return sessions.filter((s) => isScheduleKind(s))
  }
  return sessions.filter(
    (s) =>
      (!isInvestigateKind(s) && !isLegacyInspectionKind(s) && !isScheduleKind(s)) ||
      (Boolean(activeSessionId) && s.id === activeSessionId),
  )
}

export function formatSessionDisplayTitle(s: AiSession): string {
  let raw = s.title ?? ''
  const attachIdx = raw.indexOf('[已上传附件至工作区：')
  if (attachIdx >= 0) raw = raw.slice(0, attachIdx)
  const firstLine =
    raw
      .split('\n')
      .map((l) => l.trim())
      .find(Boolean) ?? ''
  const cleaned = isInvestigateKind(s)
    ? firstLine.replace(/^告警分诊[：:]\s*/, '')
    : firstLine
  return cleaned.replace(/\s+/g, ' ').trim() || '未命名会话'
}

export function loadPinnedIds(): string[] {
  try {
    if (typeof localStorage === 'undefined') return []
    const raw = localStorage.getItem(PINNED_STORAGE_KEY)
    if (!raw) return []
    const parsed = JSON.parse(raw)
    return Array.isArray(parsed) ? parsed.filter((x): x is string => typeof x === 'string') : []
  } catch {
    return []
  }
}

export function savePinnedIds(ids: string[]): void {
  try {
    if (typeof localStorage === 'undefined') return
    localStorage.setItem(PINNED_STORAGE_KEY, JSON.stringify(ids))
  } catch {
    // ignore
  }
}

export function loadSidebarCollapsed(): boolean {
  try {
    if (typeof localStorage === 'undefined') return false
    return localStorage.getItem(AI_SIDEBAR_COLLAPSED_KEY) === 'true'
  } catch {
    return false
  }
}

export function saveSidebarCollapsed(collapsed: boolean): void {
  try {
    if (typeof localStorage === 'undefined') return
    localStorage.setItem(AI_SIDEBAR_COLLAPSED_KEY, String(collapsed))
  } catch {
    // ignore
  }
}

export function sinceCn(iso: string, nowMs: number): string {
  const t = new Date(iso).getTime()
  if (Number.isNaN(t)) return '-'
  const s = Math.max(0, Math.floor((nowMs - t) / 1000))
  const d = Math.floor(s / 86400)
  if (d > 0) return `${d} 天前`
  const h = Math.floor(s / 3600)
  if (h > 0) return `${h} 小时前`
  const m = Math.floor(s / 60)
  if (m > 0) return `${m} 分钟前`
  return '刚刚'
}

export function shortAgeCn(iso: string, nowMs: number): string {
  const t = new Date(iso).getTime()
  if (Number.isNaN(t)) return ''
  const s = Math.max(0, Math.floor((nowMs - t) / 1000))
  if (s < 60) return '刚刚'
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m`
  const h = Math.floor(s / 3600)
  if (h < 24) return `${h}h`
  const d = Math.floor(s / 86400)
  if (d === 1) return '昨天'
  if (d < 30) return `${d}天`
  if (d < 365) return `${Math.floor(d / 30)}月`
  return `${Math.floor(d / 365)}年`
}

export function elapsedCn(iso: string, nowMs: number): string {
  const t = new Date(iso).getTime()
  if (Number.isNaN(t)) return ''
  const s = Math.max(0, Math.floor((nowMs - t) / 1000))
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m${String(s % 60).padStart(2, '0')}s` // taste-skill-ignore: clock elapsed
}

export function timeBucketOf(iso: string, nowMs: number): 'today' | 'week' | 'older' {
  const t = new Date(iso).getTime()
  if (Number.isNaN(t)) return 'older'
  const ageMs = nowMs - t
  if (ageMs < 24 * 3600_000) return 'today'
  if (ageMs < 7 * 24 * 3600_000) return 'week'
  return 'older'
}

export function buildSessionTooltip(s: AiSession, displayTitle: string, nowMs: number): string {
  const tokens = (s.total_input_tokens ?? 0) + (s.total_output_tokens ?? 0)
  const tokText =
    tokens > 0 ? `${tokens >= 1000 ? `${(tokens / 1000).toFixed(1)}k` : tokens} tok` : ''
  const meta = [
    s.provider_name || '',
    s.model_id || '',
    tokText,
    sinceCn(s.updated_at || s.created_at, nowMs),
  ]
    .filter(Boolean)
    .join(' · ')
  return meta ? `${displayTitle}\n${meta}` : displayTitle
}

export type AssistantBlock =
  | {
      id: string
      kind: 'thinking'
      text: string
      thinkingSince?: number
      durationMs?: number
      live?: boolean
    }
  | {
      id: string
      kind: 'text'
      text: string
    }
  | {
      id: string
      kind: 'tool_group'
      toolIds: string[]
    }

export interface ChatTurnMsg<
  T extends SettledToolEntry = SettledToolEntry,
  C extends PendingConfirmEntry = PendingConfirmEntry,
> {
  role: 'user' | 'assistant'
  text: string
  tools: T[]
  confirms: C[]
  segs?: string[]
  blocks?: AssistantBlock[]
  thinking?: string
  thinkingDurationMs?: number
  streaming?: boolean
  /** 无消息级 error 的非正常终态，不能把工具后的过程播报当成结论。 */
  interruption?: 'stopped' | 'quota_exhausted' | 'max_turns_paused' | 'error'
  /** 重连核实结果的时间。首帧前断线时，工具导轨直到这一刻才首次挂载。 */
  recoveredAt?: number
  /** 有回合标识但原始历史缺少可核实的正常末答。 */
  historyUnconfirmed?: boolean
  error?: { code: string; message: string }
  meta?: string
  startedAt?: number
  firstDeltaAt?: number
  thinkingSince?: number
  writingSince?: number
  replayTruncated?: boolean
  durationMs?: number
  durationApiMs?: number
  ttftMs?: number
  decodeDurationMs?: number
  tokensPerSec?: number
  usage?: ChatUsage
  lastStepUsage?: ChatUsage
  contextUsage?: ContextUsageInfo
  costUSD?: number
  costStatus?: AgentCostStatus | string
  costIncomplete?: boolean
  unpricedSteps?: number
  writeFailedSteps?: number
  costsByCurrency?: Record<string, number>; turnId?: string; costVersion?: number; reconciled?: boolean
}

export function settleThinkingBlocks(blocks: readonly AssistantBlock[], at = Date.now()): AssistantBlock[] {
  let changed = false
  const next = blocks.map((b) => {
    if (b.kind !== 'thinking' || !b.live) return b
    changed = true
    const added = b.thinkingSince ? Math.max(0, at - b.thinkingSince) : 0
    return {
      ...b,
      live: false,
      thinkingSince: undefined,
      durationMs: (b.durationMs ?? 0) + added,
    }
  })
  return changed ? next : (blocks as AssistantBlock[])
}

export function appendThinkingToBlocks(
  blocks: readonly AssistantBlock[],
  text: string,
  at = Date.now(),
): AssistantBlock[] {
  if (!text) return blocks as AssistantBlock[]
  const last = blocks[blocks.length - 1]
  if (last?.kind === 'thinking' && last.live) {
    return [...blocks.slice(0, -1), { ...last, text: last.text + text }]
  }
  const settled = settleThinkingBlocks(blocks, at)
  return [
    ...settled,
    {
      id: `think-${settled.length}`,
      kind: 'thinking',
      text,
      thinkingSince: at,
      live: true,
    },
  ]
}

export function appendTextToBlocks(
  blocks: readonly AssistantBlock[],
  text: string,
  at = Date.now(),
): AssistantBlock[] {
  if (!text) return blocks as AssistantBlock[]
  const settled = settleThinkingBlocks(blocks, at)
  const last = settled[settled.length - 1]
  if (last?.kind === 'text') {
    return [...settled.slice(0, -1), { ...last, text: last.text + text }]
  }
  return [
    ...settled,
    {
      id: `text-${settled.length}`,
      kind: 'text',
      text,
    },
  ]
}

export function appendToolIdToBlocks(
  blocks: readonly AssistantBlock[],
  toolId: string,
  at = Date.now(),
): AssistantBlock[] {
  const settled = settleThinkingBlocks(blocks, at)
  if (!toolId) return settled
  if (settled.some((b) => b.kind === 'tool_group' && b.toolIds.includes(toolId))) {
    return settled
  }
  const last = settled[settled.length - 1]
  if (last?.kind === 'tool_group') {
    return [...settled.slice(0, -1), { ...last, toolIds: [...last.toolIds, toolId] }]
  }
  return [
    ...settled,
    {
      id: `tools-${settled.length}`,
      kind: 'tool_group',
      toolIds: [toolId],
    },
  ]
}

export function mergeHistoryStepBlocks(
  existing: readonly AssistantBlock[],
  step: { thinking?: string; text?: string; topToolIds: readonly string[] },
): AssistantBlock[] {
  let next = [...existing]
  if (step.thinking?.trim()) {
    next.push({
      id: `think-${next.length}`,
      kind: 'thinking',
      text: step.thinking.trim(),
      live: false,
    })
  }
  if (step.text?.trim()) {
    const last = next[next.length - 1]
    if (last?.kind === 'text') {
      next = [...next.slice(0, -1), { ...last, text: `${last.text}\n\n${step.text}` }]
    } else {
      next.push({ id: `text-${next.length}`, kind: 'text', text: step.text })
    }
  }
  if (step.topToolIds.length > 0) {
    const last = next[next.length - 1]
    if (last?.kind === 'tool_group') {
      const mergedIds = [...last.toolIds]
      for (const id of step.topToolIds) {
        if (!mergedIds.includes(id)) mergedIds.push(id)
      }
      next = [...next.slice(0, -1), { ...last, toolIds: mergedIds }]
    } else {
      next.push({
        id: `tools-${next.length}`,
        kind: 'tool_group',
        toolIds: [...step.topToolIds],
      })
    }
  }
  return next
}

export function buildFallbackBlocksFromMessage(m: {
  tools: readonly Pick<SettledToolEntry, 'id' | 'parentId'>[]
  confirms: readonly Pick<PendingConfirmEntry, 'tool_use_id'>[]
  thinking?: string
  segs?: readonly string[]
  text: string
  thinkingSince?: number
  thinkingDurationMs?: number
  streaming?: boolean
}): AssistantBlock[] {
  const blocks: AssistantBlock[] = []
  const topIds = [
    ...m.tools.filter((t) => !t.parentId).map((t) => t.id),
    ...m.confirms.map((c) => c.tool_use_id),
  ].filter(Boolean)
  if (topIds.length > 0) {
    blocks.push({ id: 'tools-0', kind: 'tool_group', toolIds: Array.from(new Set(topIds)) })
  }
  if (m.thinking?.trim()) {
    blocks.push({
      id: `think-${blocks.length}`,
      kind: 'thinking',
      text: m.thinking,
      thinkingSince: m.thinkingSince,
      durationMs: m.thinkingDurationMs,
      live: Boolean(m.streaming && m.thinkingSince != null),
    })
  }
  const md = m.segs && m.segs.length > 0 ? m.segs.filter((s) => s.trim()).join('\n\n') : m.text
  if (md.trim()) {
    blocks.push({ id: `text-${blocks.length}`, kind: 'text', text: md })
  }
  return blocks
}

export function settleThinking<M extends ChatTurnMsg>(m: M, at = Date.now()): M {
  const nextBlocks = m.blocks ? settleThinkingBlocks(m.blocks, at) : m.blocks
  if (!m.thinkingSince && nextBlocks === m.blocks) return m
  const added = m.thinkingSince ? Math.max(0, at - m.thinkingSince) : 0
  return {
    ...m,
    ...(nextBlocks !== m.blocks ? { blocks: nextBlocks } : {}),
    thinkingSince: undefined,
    thinkingDurationMs: (m.thinkingDurationMs ?? 0) + added,
  }
}

export function settleTurnEnd<
  T extends SettledToolEntry,
  C extends PendingConfirmEntry,
  M extends ChatTurnMsg<T, C>,
>(m: M, at = Date.now(), abortPreview = '回合已结束，操作已取消'): M {
  const settledThink = settleThinking(m, at)
  const hasUnsettledConfirms = settledThink.confirms.length > 0
  const hasRunningTools = settledThink.tools.some((t) => t.status === 'running')
  if (!settledThink.streaming && !hasUnsettledConfirms && !hasRunningTools) {
    return settledThink
  }
  let nextTools: T[] = settledThink.tools.map((t) =>
    t.status === 'running' ? { ...t, status: 'error' as const, preview: t.preview || '执行已中断' } : t,
  )
  for (const c of settledThink.confirms) {
    const isPending = c.status === 'pending'
    const merged = {
      id: c.tool_use_id,
      name: c.name,
      input: c.input,
      status: isPending || c.status === 'denied' || c.status === 'timeout' ? 'denied' : 'error',
      startedAt: c.execStartedAt ?? c.startedAt,
      preview: c.preview || (isPending ? abortPreview : '执行已中断'),
      deniedReason: isPending ? '操作已取消' : c.status === 'timeout' ? '确认超时' : undefined,
    } as T
    nextTools = nextTools.some((t) => t.id === c.tool_use_id)
      ? nextTools.map((t) => (t.id === c.tool_use_id ? { ...t, ...merged } : t))
      : [...nextTools, merged]
  }
  return {
    ...settledThink,
    streaming: false,
    confirms: [] as C[],
    tools: nextTools,
  }
}

export function effectiveToolsOf<T extends SettledToolEntry, C extends PendingConfirmEntry>(
  m: Pick<ChatTurnMsg<T, C>, 'tools' | 'confirms'>,
): T[] {
  if (m.confirms.length === 0) return m.tools
  const fromConfirms = m.confirms
    .filter((c) => c.status !== 'pending')
    .map(
      (c) =>
        ({
          id: c.tool_use_id,
          name: c.name,
          input: c.input,
          status:
            c.status === 'running'
              ? 'running'
              : c.status === 'done'
                ? 'done'
                : c.status === 'denied'
                  ? 'denied'
                  : 'error',
          startedAt: c.execStartedAt ?? c.startedAt,
          preview: c.preview,
          truncated: c.truncated,
          fullLen: c.fullLen,
          deniedReason:
            c.status === 'denied' ? '已人工拒绝' : c.status === 'timeout' ? '确认超时' : undefined,
        }) as T,
    )
  return [...m.tools, ...fromConfirms]
}

export function sumChatUsage(a?: ChatUsage, b?: ChatUsage): ChatUsage | undefined {
  if (!a && !b) return undefined
  return {
    input_tokens: (a?.input_tokens ?? 0) + (b?.input_tokens ?? 0),
    output_tokens: (a?.output_tokens ?? 0) + (b?.output_tokens ?? 0),
    cache_read_input_tokens: (a?.cache_read_input_tokens ?? 0) + (b?.cache_read_input_tokens ?? 0),
    cache_creation_input_tokens:
      (a?.cache_creation_input_tokens ?? 0) + (b?.cache_creation_input_tokens ?? 0),
  }
}

export function resolveContextTokensFromUsage(
  u?: ContextUsageInfo | ChatUsage | null,
): number | undefined {
  if (!u) return undefined
  if ('total_context_tokens' in u && typeof u.total_context_tokens === 'number' && u.total_context_tokens > 0) {
    return u.total_context_tokens
  }
  const sum =
    (u.input_tokens ?? 0) +
    (u.cache_read_input_tokens ?? 0) +
    (u.cache_creation_input_tokens ?? 0) +
    (u.output_tokens ?? 0)
  return sum > 0 ? sum : undefined
}

export interface SessionUsageMetricsResult {
  inputTokens: number
  outputTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  contextTokens?: number
  contextWindow?: number
  autoCompactThreshold?: number
  contextPercentage?: number
  contextCategories?: ContextUsageCategory[]
  contextSource?: string
}

export function computeSessionUsageMetrics(
  messages: ReadonlyArray<{
    usage?: ChatUsage
    lastStepUsage?: ChatUsage
    contextUsage?: ContextUsageInfo
  }>,
  sessionId: string,
  sessions: ReadonlyArray<
    Pick<
      AiSession,
      | 'id'
      | 'total_input_tokens'
      | 'total_output_tokens'
      | 'last_context_tokens'
      | 'last_context_window'
      | 'last_context_usage'
    >
  >,
  activeSession?: Pick<
    AiSession,
    | 'id'
    | 'total_input_tokens'
    | 'total_output_tokens'
    | 'last_context_tokens'
    | 'last_context_window'
    | 'last_context_usage'
  > | null,
): SessionUsageMetricsResult {
  let inputTokens = 0
  let outputTokens = 0
  let cacheReadTokens = 0
  let cacheWriteTokens = 0
  let liveContextUsage: ContextUsageInfo | undefined
  let lastStepUsage: ChatUsage | undefined

  for (const m of messages) {
    if (m.usage) {
      inputTokens += m.usage.input_tokens ?? 0
      outputTokens += m.usage.output_tokens ?? 0
      cacheReadTokens += m.usage.cache_read_input_tokens ?? 0
      cacheWriteTokens += m.usage.cache_creation_input_tokens ?? 0
    }
    if (m.lastStepUsage) {
      lastStepUsage = m.lastStepUsage
    } else if (m.usage) {
      lastStepUsage = m.usage
    }
    if (m.contextUsage) {
      liveContextUsage = m.contextUsage
    }
  }

  const curSess =
    (activeSession && (!sessionId || activeSession.id === sessionId) ? activeSession : undefined) ??
    (sessionId ? sessions.find((s) => s.id === sessionId) : undefined)

  if (inputTokens === 0 && outputTokens === 0 && cacheReadTokens === 0 && cacheWriteTokens === 0 && curSess) {
    inputTokens = curSess.total_input_tokens ?? 0
    outputTokens = curSess.total_output_tokens ?? 0
  }

  const effectiveCtx = liveContextUsage ?? curSess?.last_context_usage ?? undefined
  let contextTokens = resolveContextTokensFromUsage(effectiveCtx)
  if (contextTokens === undefined && curSess?.last_context_tokens && curSess.last_context_tokens > 0) {
    contextTokens = curSess.last_context_tokens
  }
  if (contextTokens === undefined) {
    contextTokens = resolveContextTokensFromUsage(lastStepUsage)
  }

  const contextWindow =
    effectiveCtx?.context_window && effectiveCtx.context_window > 0
      ? effectiveCtx.context_window
      : curSess?.last_context_window && curSess.last_context_window > 0
        ? curSess.last_context_window
        : undefined

  return {
    inputTokens,
    outputTokens,
    cacheReadTokens,
    cacheWriteTokens,
    contextTokens,
    contextWindow,
    autoCompactThreshold: effectiveCtx?.auto_compact_threshold,
    contextPercentage: effectiveCtx?.percentage,
    contextCategories: effectiveCtx?.categories,
    contextSource: effectiveCtx?.source,
  }
}

export function resolveProviderAndModelSelection(
  providers: ReadonlyArray<AiProvider>,
  targetProviderId: string,
  targetModelId: string | undefined,
  currentEffort: Effort,
  effortsOf: (m?: AiModel) => Effort[],
  preferredEffort?: string,
): { providerId: string; modelId: string; effort: Effort } | null {
  const provider = providers.find((p) => p.id === targetProviderId)
  if (!provider) return null
  const model = (targetModelId ? provider.models.find((m) => m.id === targetModelId) : undefined) ?? provider.models[0]
  const levels = effortsOf(model)
  const pref = preferredEffort as Effort | undefined
  const nextEffort =
    pref && levels.includes(pref)
      ? pref
      : levels.includes(currentEffort)
        ? currentEffort
        : levels[0]
  return {
    providerId: provider.id,
    modelId: model?.id ?? '',
    effort: nextEffort,
  }
}

export function filterProviderModels(
  providers: ReadonlyArray<AiProvider>,
  query: string,
): Array<{ provider: AiProvider; models: AiModel[] }> {
  const q = query.trim().toLowerCase()
  const out: Array<{ provider: AiProvider; models: AiModel[] }> = []
  for (const p of providers) {
    if (!p.enabled || p.models.length === 0) continue
    if (!q) {
      out.push({ provider: p, models: p.models })
      continue
    }
    const providerMatched = p.name.toLowerCase().includes(q) || p.template.toLowerCase().includes(q)
    if (providerMatched) {
      out.push({ provider: p, models: p.models })
      continue
    }
    const matchedModels = p.models.filter(
      (m) =>
        m.id.toLowerCase().includes(q) ||
        (m.label ?? '').toLowerCase().includes(q) ||
        (m.note ?? '').toLowerCase().includes(q),
    )
    if (matchedModels.length > 0) {
      out.push({ provider: p, models: matchedModels })
    }
  }
  return out
}

export function fmtTokenCount(n: number): string {
  if (n <= 0) return '0'
  if (n < 1000) return String(n)
  if (n < 1_000_000) return `${(n / 1000).toFixed(1)}k`
  return `${(n / 1_000_000).toFixed(2)}M`
}

export function formatTurnDurationSec(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return ''
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`
  const mins = Math.floor(ms / 60_000)
  const secs = Math.round((ms % 60_000) / 1000)
  return `${mins}m${secs}s`
}

export interface AssistantTurnMetricsFormatted {
  summaryParts: string[]
  summaryText: string
  tokensPerSec?: number
  outputTokens: number
  inputTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  tooltipRows: Array<{ label: string; value: string }>
}

export function formatAssistantTurnMetrics(opts: {
  durationMs?: number
  durationApiMs?: number
  ttftMs?: number
  decodeDurationMs?: number
  tokensPerSec?: number
  usage?: ChatUsage
  costUSD?: number
  costStatus?: AgentCostStatus | string
  costIncomplete?: boolean
  unpricedSteps?: number
  writeFailedSteps?: number
  costsByCurrency?: Record<string, number>
  meta?: string
}): AssistantTurnMetricsFormatted {
  const outputTokens = opts.usage?.output_tokens ?? 0
  const inputTokens = opts.usage?.input_tokens ?? 0
  const cacheReadTokens = opts.usage?.cache_read_input_tokens ?? 0
  const cacheWriteTokens = opts.usage?.cache_creation_input_tokens ?? 0

  let tps: number | undefined
  if (typeof opts.tokensPerSec === 'number' && Number.isFinite(opts.tokensPerSec) && opts.tokensPerSec > 0) {
    tps = opts.tokensPerSec
  } else if (
    typeof opts.decodeDurationMs === 'number' &&
    opts.decodeDurationMs > 0 &&
    outputTokens > 0
  ) {
    tps = Number((outputTokens / (opts.decodeDurationMs / 1000)).toFixed(1))
  }

  const summaryParts: string[] = []
  if (tps !== undefined && tps > 0) {
    summaryParts.push(`⚡ ${tps.toFixed(1)} tok/s`)
  }
  if (outputTokens > 0) {
    summaryParts.push(`输出 ${outputTokens.toLocaleString('en-US')} tok`)
  }
  if (typeof opts.ttftMs === 'number' && opts.ttftMs > 0) {
    summaryParts.push(`首字 ${formatTurnDurationSec(opts.ttftMs)}`)
  }
  if (typeof opts.durationMs === 'number' && opts.durationMs > 0) {
    summaryParts.push(`耗时 ${formatTurnDurationSec(opts.durationMs)}`)
  }

  const tooltipRows: Array<{ label: string; value: string }> = []
  if (opts.meta) tooltipRows.push({ label: '模型配置', value: opts.meta })
  if (tps !== undefined && tps > 0) {
    const decodeText =
      opts.decodeDurationMs && opts.decodeDurationMs > 0
        ? `（解码 ${formatTurnDurationSec(opts.decodeDurationMs)}）`
        : ''
    tooltipRows.push({ label: '生成速度', value: `${tps.toFixed(1)} tok/s${decodeText}` })
  }
  if (outputTokens > 0) {
    tooltipRows.push({ label: '输出 Token', value: outputTokens.toLocaleString('en-US') })
  }
  if (inputTokens > 0 || cacheReadTokens > 0 || cacheWriteTokens > 0) {
    tooltipRows.push({ label: '输入 Token', value: inputTokens.toLocaleString('en-US') })
  }
  if (cacheReadTokens > 0) {
    tooltipRows.push({ label: '缓存读取', value: cacheReadTokens.toLocaleString('en-US') })
  }
  if (cacheWriteTokens > 0) {
    tooltipRows.push({ label: '缓存写入', value: cacheWriteTokens.toLocaleString('en-US') })
  }
  if (typeof opts.ttftMs === 'number' && opts.ttftMs > 0) {
    tooltipRows.push({ label: '首字延迟', value: formatTurnDurationSec(opts.ttftMs) })
  }
  if (typeof opts.durationApiMs === 'number' && opts.durationApiMs > 0) {
    tooltipRows.push({ label: 'API 耗时', value: formatTurnDurationSec(opts.durationApiMs) })
  }
  if (typeof opts.durationMs === 'number' && opts.durationMs > 0) {
    tooltipRows.push({ label: '总耗时', value: formatTurnDurationSec(opts.durationMs) })
  }
  const costMetric = formatAssistantCostMetric(opts)
  if (costMetric.summaryLabel) summaryParts.push(costMetric.summaryLabel)
  if (costMetric.tooltipRow) tooltipRows.push(costMetric.tooltipRow)

  return {
    summaryParts,
    summaryText: summaryParts.join(' · '),
    tokensPerSec: tps,
    outputTokens,
    inputTokens,
    cacheReadTokens,
    cacheWriteTokens,
    tooltipRows,
  }
}

export function buildHistoryChatMessages<
  T extends SettledToolEntry = SettledToolEntry,
  C extends PendingConfirmEntry = PendingConfirmEntry,
>(
  rawMessages: ReadonlyArray<AiSessionMessage>,
  isTaskTool: (name: string) => boolean,
): ChatTurnMsg<T, C>[] {
  const merged: ChatTurnMsg<T, C>[] = []
  for (let idx = 0; idx < rawMessages.length; idx++) {
    const m = rawMessages[idx]
    const resultMap = new Map<string, { is_error?: boolean; preview?: string; truncated?: boolean; full_len?: number }>()
    if ((m.tools ?? []).length > 0) {
      for (let j = idx + 1; j < rawMessages.length && rawMessages[j].role !== 'assistant'; j++) {
        for (const r of rawMessages[j].results ?? []) {
          if (r.tool_use_id && !resultMap.has(r.tool_use_id)) resultMap.set(r.tool_use_id, r)
        }
      }
    }
    const lastBefore = merged[merged.length - 1]
    const usedIds = new Set(m.role === 'assistant' && lastBefore?.role === 'assistant' ? lastBefore.tools.map((x) => x.id) : [])
    const tools = (m.tools ?? [])
      .filter((t) => !isTaskTool(t.name))
      .map((t, i) => {
        const r = t.id ? resultMap.get(t.id) : undefined
        const rawId = t.id || `h-${merged.length}-${i}`
        const toolId = usedIds.has(rawId) ? `${rawId}#${idx}-${i}` : rawId
        usedIds.add(toolId)
        const inp = t.input as { subagent_type?: string; description?: string } | null | undefined
        const isDenied = Boolean(r?.is_error && isDeniedToolPreview(r?.preview))
        const isTimeout = Boolean(isDenied && isTimeoutToolPreview(r?.preview))
        return {
          id: toolId,
          name: t.name,
          input: t.input,
          status: isDenied ? 'denied' : r?.is_error ? 'error' : 'done',
          preview: r?.preview,
          truncated: r?.truncated,
          fullLen: r?.full_len,
          deniedReason: isDenied ? (isTimeout ? '确认超时' : '已人工拒绝') : undefined,
          parentId: t.parent_id ?? null,
          subagentType: typeof inp?.subagent_type === 'string' ? inp.subagent_type : undefined,
          description: typeof inp?.description === 'string' ? inp.description : undefined,
        } as T
      })

    const thinkText = m.thinking?.trim() || undefined
    const interruption = m.stop_reason === 'aborted' ? 'stopped'
      : m.stop_reason === 'error' || m.stop_reason === 'length' ? 'error' : undefined
    if (!m.text && !thinkText && tools.length === 0) {
      // 历史最后一步可能只记录了中断原因，不另建空气泡。
      if (interruption && m.turn_id && lastBefore?.turnId === m.turn_id) {
        lastBefore.interruption = interruption
      }
      continue
    }

    const topToolIds = tools.filter((t) => !t.parentId).map((t) => t.id)
    const last = merged[merged.length - 1]
    if (m.role === 'assistant' && last?.role === 'assistant' && m.turn_id === last.turnId) {
      if (interruption) last.interruption = interruption
      else if (m.stop_reason === 'stop') delete last.interruption
      last.tools.push(...tools)
      if (thinkText) {
        last.thinking = last.thinking ? `${last.thinking}\n\n${thinkText}` : thinkText
      }
      if (m.text) last.text = last.text ? `${last.text}\n\n${m.text}` : m.text
      last.blocks = mergeHistoryStepBlocks(last.blocks ?? [], {
        thinking: thinkText,
        text: m.text,
        topToolIds,
      })
      last.usage = sumChatUsage(last.usage, m.usage)
      if (m.usage) last.lastStepUsage = m.usage
      if (m.context_usage) last.contextUsage = m.context_usage
    } else {
      const blocks =
        m.role === 'assistant'
          ? mergeHistoryStepBlocks([], {
              thinking: thinkText,
              text: m.text,
              topToolIds,
            })
          : undefined
      merged.push({
        role: m.role,
        ...(m.turn_id ? { turnId: m.turn_id } : {}),
        ...(interruption ? { interruption } : {}),
        text: m.text,
        thinking: thinkText,
        tools,
        confirms: [] as C[],
        blocks,
        usage: m.usage,
        lastStepUsage: m.usage,
        contextUsage: m.context_usage ?? undefined,
      })
    }
  }
  return withHistoryStatus(merged, rawMessages)
}

export function resolveDefaultModelSelection(
  providers: ReadonlyArray<AiProvider>,
  chatDefault: ModelRef | undefined,
  defaultEffort: Effort,
  effortsOf: (m?: AiModel) => Effort[],
): { providerId: string; modelId: string; effort: Effort } | null {
  if (providers.length === 0) return null
  const defProvider = chatDefault?.provider_id
    ? providers.find((p) => p.id === chatDefault.provider_id)
    : undefined
  const defModel = defProvider?.models.find((m) => m.id === chatDefault?.model_id)
  if (chatDefault && defProvider && defModel) {
    const levels = effortsOf(defModel)
    return {
      providerId: defProvider.id,
      modelId: defModel.id,
      effort: levels.includes(chatDefault.effort) ? chatDefault.effort : levels[0],
    }
  }
  const m0 = providers[0].models[0]
  const levels = effortsOf(m0)
  return {
    providerId: providers[0].id,
    modelId: m0.id,
    effort: levels.includes(defaultEffort) ? defaultEffort : levels[0],
  }
}

export interface ContextUsageSummary {
  contextWindow: number
  contextTokens: number | undefined
  usageRatio: number
  totalTokens: number
  totalPromptTokens: number
  cacheHitRate: number
  isContextWarn: boolean
  isContextCritical: boolean
  pctLabel: string
}

export function computeContextUsageSummary(
  metrics: {
    inputTokens: number
    outputTokens: number
    cacheReadTokens: number
    cacheWriteTokens: number
    contextTokens?: number
    contextWindow?: number
    contextPercentage?: number
  },
  modelContextWindow?: number,
): ContextUsageSummary {
  const contextWindow =
    metrics.contextWindow && metrics.contextWindow > 0
      ? metrics.contextWindow
      : modelContextWindow && modelContextWindow > 0
        ? modelContextWindow
        : 200_000
  const contextTokens = metrics.contextTokens
  const usageRatio =
    contextTokens !== undefined && contextWindow > 0
      ? Math.min(1, contextTokens / contextWindow)
      : metrics.contextPercentage !== undefined && metrics.contextPercentage > 0
        ? Math.min(1, metrics.contextPercentage / 100)
        : 0
  const totalTokens =
    metrics.inputTokens +
    metrics.outputTokens +
    metrics.cacheReadTokens +
    metrics.cacheWriteTokens
  const totalPromptTokens =
    metrics.inputTokens + metrics.cacheReadTokens + metrics.cacheWriteTokens
  const cacheHitRate = totalPromptTokens > 0 ? (metrics.cacheReadTokens / totalPromptTokens) * 100 : 0
  const pctLabel =
    metrics.contextPercentage !== undefined && metrics.contextPercentage > 0
      ? `${metrics.contextPercentage.toFixed(1)}%`
      : `${Math.round(usageRatio * 100)}%`
  return {
    contextWindow,
    contextTokens,
    usageRatio,
    totalTokens,
    totalPromptTokens,
    cacheHitRate,
    isContextWarn: usageRatio > 0.75,
    isContextCritical: usageRatio > 0.9,
    pctLabel,
  }
}
