import type {
  AgentCostStatus,
  AgentRunSummary,
  AiModel,
  AiProvider,
  AiSession,
  ChatUsage,
  ProviderOwnership,
  QuotaCurrency,
  QuotaMode,
  QuotaPeriod,
  UserQuotaStatus,
} from '../../api/ai.ts'
import { effectiveToolsOf, fmtTokenCount } from '../../lib/sessionListModel.ts'
import type { TurnPresentation } from '../../lib/turnCompletion.ts'
import type { SubagentLiveItem, TurnUsageBreakdown, ZhiweiChatMessage } from '../../stores/useZhiweiStore.ts'
import { normalizeProviderQuotaStatus, resolveReferenceModelPrice } from './settings/quotaUtils.ts'

function isInvestigateKind(s: AiSession): boolean {
  return s.kind === 'investigate' || s.title.startsWith('告警分诊：')
}

function isLegacyInspectionKind(s: AiSession): boolean {
  return s.kind === 'inspection' || s.title.startsWith('智能巡检解读：')
}

function isScheduleKind(s: AiSession): boolean {
  return s.kind === 'schedule'
}

/** 非空且非 `pi:` 前缀的 sdk_session_id 视为旧版只读会话（含旧 Claude UUID 及异常绑定）。 */
export function isLegacyReadonlySdkSessionId(sdkSessionId?: string | null): boolean {
  const id = (sdkSessionId ?? '').trim()
  if (!id) return false
  return !id.startsWith('pi:')
}

export function isLegacyReadonlySession(session?: Pick<AiSession, 'sdk_session_id'> | null): boolean {
  return Boolean(session && isLegacyReadonlySdkSessionId(session.sdk_session_id))
}

export interface WorkbenchUrlInit {
  sessionId: string
  isNew: boolean
  prompt: string
  view: 'chat' | 'schedules' | 'models' | 'memory'
  modeEmpty: boolean
  cluster: string
  namespace: string
  alertContext: string
  skipAutoClaim: boolean
}

export function parseWorkbenchUrlParams(params: URLSearchParams): WorkbenchUrlInit {
  const sessionId = (params.get('session_id') ?? params.get('session') ?? '').trim()
  const isNew = params.get('new') === '1' || params.get('new') === 'true'
  const prompt = params.get('prompt') ?? ''
  const rawView = (params.get('view') ?? '').trim()
  const view: WorkbenchUrlInit['view'] =
    rawView === 'schedules' || rawView === 'models' || rawView === 'memory' ? rawView : 'chat'
  const modeEmpty = params.get('mode') === 'empty'
  const cluster = params.get('cluster') ?? ''
  const namespace = params.get('namespace') ?? ''
  const alertContext = params.get('alert') ?? ''
  const skipAutoClaim = Boolean(isNew || prompt || modeEmpty || view !== 'chat' || alertContext)
  return {
    sessionId,
    isNew,
    prompt,
    view,
    modeEmpty,
    cluster,
    namespace,
    alertContext,
    skipAutoClaim,
  }
}

// 新建与预填是一次性指令，分区、集群及告警上下文应保留。
export function withoutDraftCommands(params: URLSearchParams): URLSearchParams {
  const next = new URLSearchParams(params)
  next.delete('new')
  next.delete('prompt')
  return next
}

export interface MissionRailGroups {
  running: AiSession[]
  pinned: AiSession[]
  mine: AiSession[]
  system: AiSession[]
}

export function isRunActiveStatus(run?: AgentRunSummary): boolean {
  if (!run) return false
  return run.status === undefined || run.status === 'running' || run.status === 'waiting_confirm'
}

function sessionTimestampMs(s: AiSession): number {
  const raw = s.updated_at_sort_key || s.updated_at || s.created_at
  const parsed = Date.parse(raw)
  return Number.isFinite(parsed) ? parsed : 0
}

export function groupSessionsForMissionRail(
  sessions: ReadonlyArray<AiSession>,
  opts: {
    activeRuns: Record<string, AgentRunSummary>
    pinnedIds: ReadonlyArray<string>
    query: string
    localStreamingIds?: ReadonlySet<string>
  },
): MissionRailGroups {
  const q = opts.query.trim().toLowerCase()
  const pinnedOrder = opts.pinnedIds
  const pinnedSet = new Set(pinnedOrder)

  const filtered = sessions.filter((s) => {
    if (isLegacyInspectionKind(s)) return false
    if (!q) return true
    const hay = `${s.title || ''} ${s.provider_name || ''} ${s.model_id || ''} ${s.model_label || ''}`.toLowerCase()
    return hay.includes(q)
  })

  const sessionMap = new Map(filtered.map((s) => [s.id, s]))

  const runningIds = new Set<string>()
  for (const [sid, run] of Object.entries(opts.activeRuns)) {
    if (isRunActiveStatus(run)) runningIds.add(sid)
  }
  if (opts.localStreamingIds) {
    for (const sid of opts.localStreamingIds) {
      runningIds.add(sid)
    }
  }

  const running: AiSession[] = []
  for (const s of filtered) {
    if (runningIds.has(s.id)) running.push(s)
  }
  // Synthesize placeholder entries for active runs not yet in the fetched page
  for (const sid of runningIds) {
    if (!sessionMap.has(sid) && opts.activeRuns[sid]) {
      const run = opts.activeRuns[sid]
      if (q && !run.title.toLowerCase().includes(q)) continue
      running.push({
        id: sid,
        sdk_session_id: '',
        _placeholder: true,
        title: run.title || '后台诊断任务',
        kind: run.kind,
        provider_id: run.provider_id ?? '',
        provider_name: '',
        model_id: run.model_id ?? '',
        effort: 'medium',
        created_at: run.started_at,
        updated_at: run.updated_at || run.started_at,
        total_input_tokens: 0,
        total_output_tokens: 0,
        total_cost_usd: 0,
      })
    }
  }
  running.sort((a, b) => sessionTimestampMs(b) - sessionTimestampMs(a))

  const pinned: AiSession[] = []
  for (const pid of pinnedOrder) {
    const s = sessionMap.get(pid)
    if (s && !runningIds.has(s.id)) pinned.push(s)
  }

  const mine: AiSession[] = []
  const system: AiSession[] = []

  for (const s of filtered) {
    if (runningIds.has(s.id) || pinnedSet.has(s.id)) continue
    if (isInvestigateKind(s) || isScheduleKind(s)) {
      system.push(s)
    } else {
      mine.push(s)
    }
  }

  mine.sort((a, b) => sessionTimestampMs(b) - sessionTimestampMs(a))
  system.sort((a, b) => sessionTimestampMs(b) - sessionTimestampMs(a))

  return { running, pinned, mine, system }
}

export interface ProviderOwnershipGroup {
  ownership: ProviderOwnership
  label: string
  providers: Array<{ provider: AiProvider; models: AiModel[] }>
}

export function resolveProviderOwnership(p: AiProvider): ProviderOwnership {
  if (p.ownership === 'shared') return 'shared'
  if (p.ownership === 'platform' || p.owner_scope === 'platform') return 'platform'
  return 'mine'
}

export function groupProvidersByOwnership(
  providers: ReadonlyArray<AiProvider>,
  query = '',
): ProviderOwnershipGroup[] {
  const q = query.trim().toLowerCase()
  const buckets: Record<ProviderOwnership, Array<{ provider: AiProvider; models: AiModel[] }>> = {
    mine: [],
    shared: [],
    platform: [],
  }

  for (const p of providers) {
    if (!p.enabled || (p.models ?? []).length === 0) continue
    const ownership = resolveProviderOwnership(p)
    let models = p.models ?? []
    if (q) {
      const pMatch =
        p.name.toLowerCase().includes(q) ||
        p.template.toLowerCase().includes(q) ||
        (p.owner_name ?? '').toLowerCase().includes(q)
      if (!pMatch) {
        models = (p.models ?? []).filter(
          (m) =>
            m.id.toLowerCase().includes(q) ||
            (m.label ?? '').toLowerCase().includes(q) ||
            (m.note ?? '').toLowerCase().includes(q),
        )
      }
    }
    if (models.length > 0) {
      buckets[ownership].push({ provider: p, models })
    }
  }

  const meta: Array<{ key: ProviderOwnership; label: string }> = [
    { key: 'mine', label: '我的模型' },
    { key: 'shared', label: '共享给我' },
    { key: 'platform', label: '平台提供' },
  ]
  return meta
    .filter((m) => buckets[m.key].length > 0)
    .map((m) => ({ ownership: m.key, label: m.label, providers: buckets[m.key] }))
}

export function quotaModeLabel(mode?: QuotaMode): string {
  if (mode === 'cost') return '按量费用'
  if (mode === 'weighted_tokens') return '加权 Token'
  if (mode === 'turns') return '周期轮次'
  return '不限额度'
}

export function quotaPeriodLabel(period?: QuotaPeriod): string {
  switch (period) {
    case 'rolling_5h':
      return '5h 滑窗'
    case 'daily':
      return '每日'
    case 'weekly':
      return '每周'
    case 'monthly':
      return '每月'
    case 'total':
      return '总量'
    default:
      return ''
  }
}

export function formatCurrencyAmount(amount: number, currency?: QuotaCurrency | string): string {
  const sym = currency === 'USD' ? '$' : '¥'
  if (!Number.isFinite(amount)) return `${sym}0.00`
  if (amount >= 100) return `${sym}${amount.toFixed(1)}`
  if (amount >= 1) return `${sym}${amount.toFixed(2)}`
  return `${sym}${amount.toFixed(3)}`
}

export interface FormattedQuotaSummary {
  modeLabel: string
  periodLabel: string
  usedText: string
  limitText: string
  remainingText: string
  pct: number
  exhausted: boolean
  resetText: string
  compactLabel: string
}

export function formatQuotaSummary(quota?: UserQuotaStatus | null): FormattedQuotaSummary | null {
  if (!quota) return null
  const modeLabel = quotaModeLabel(quota.quota_mode)
  const periodLabel = quotaPeriodLabel(quota.period)
  const pct =
    quota.limit > 0 ? Math.min(100, Math.max(0, Math.round((quota.used / quota.limit) * 100))) : 0
  const exhausted = !quota.allowed || (quota.limit > 0 && quota.remaining <= 0)

  let usedText: string
  let limitText: string
  let remainingText: string
  let compactLabel: string

  if (quota.quota_mode === 'cost') {
    usedText = formatCurrencyAmount(quota.used, quota.currency)
    limitText = quota.limit > 0 ? formatCurrencyAmount(quota.limit, quota.currency) : '不限'
    remainingText = quota.limit > 0 ? formatCurrencyAmount(Math.max(0, quota.remaining), quota.currency) : '充足'
    compactLabel = quota.limit > 0 ? `余 ${remainingText}` : '按量'
  } else if (quota.quota_mode === 'weighted_tokens') {
    usedText = `${fmtTokenCount(quota.used)} WT`
    limitText = quota.limit > 0 ? `${fmtTokenCount(quota.limit)} WT` : '不限'
    remainingText = quota.limit > 0 ? `${fmtTokenCount(Math.max(0, quota.remaining))} WT` : '充足'
    compactLabel = quota.limit > 0 ? `余 ${fmtTokenCount(Math.max(0, quota.remaining))}` : 'WT'
  } else if (quota.quota_mode === 'turns') {
    usedText = `${Math.round(quota.used)} 次`
    limitText = quota.limit > 0 ? `${Math.round(quota.limit)} 次` : '不限'
    remainingText = quota.limit > 0 ? `${Math.max(0, Math.round(quota.remaining))} 次` : '充足'
    compactLabel = quota.limit > 0 ? `余 ${Math.max(0, Math.round(quota.remaining))} 轮` : '轮次'
  } else {
    usedText = '不限额'
    limitText = '不限'
    remainingText = '充足'
    compactLabel = '不限额'
  }

  let resetText = ''
  if (quota.reset_at) {
    const d = new Date(quota.reset_at)
    if (!Number.isNaN(d.getTime())) {
      resetText = `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')} ${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
    }
  }

  return {
    modeLabel,
    periodLabel,
    usedText,
    limitText,
    remainingText,
    pct,
    exhausted,
    resetText,
    compactLabel,
  }
}

export function formatModelPriceHint(provider: AiProvider, modelId: string): string | null {
  const ref = resolveReferenceModelPrice(provider.template, modelId, provider.model_pricing)
  if (!ref || (ref.input_per_1m <= 0 && ref.output_per_1m <= 0)) return null
  const cur = ref.currency === 'USD' ? '$' : '¥'
  return `入 ${cur}${ref.input_per_1m}/出 ${cur}${ref.output_per_1m} /1M`
}

export function isRecommendedModel(model: AiModel): boolean {
  const note = (model.note ?? '').toLowerCase()
  return note.includes('推荐') || note.includes('default') || note.includes('recommended')
}

export interface SubagentRoleMeta {
  label: string
  shortLabel: string
  tone: 'interact' | 'info' | 'neutral'
}

export function getSubagentRoleMeta(typeOrName?: string | null): SubagentRoleMeta {
  const key = (typeOrName ?? '').trim().toLowerCase()
  if (key === 'k8s-inspector') {
    return { label: '集群资源探查员', shortLabel: 'K8s 探查', tone: 'interact' }
  }
  if (key === 'obs-investigator') {
    return { label: '日志指标分析员', shortLabel: '可观测分析', tone: 'info' }
  }
  if (key === 'host-explorer') {
    return { label: '宿主机探查员', shortLabel: '主机探查', tone: 'info' }
  }
  return {
    label: typeOrName?.trim() || '只读子代理',
    shortLabel: typeOrName?.trim() || '子代理',
    tone: 'neutral',
  }
}

/** 子代理耗时；重建条目或没有开始时间时返回空串，调用处不渲染。 */
export function formatSubagentElapsed(item: SubagentLiveItem, nowMs = Date.now()): string {
  if (item.restored || !item.startedAt) return ''
  const ms =
    typeof item.elapsed_ms === 'number' && item.elapsed_ms > 0
      ? item.elapsed_ms
      : item.endedAt && item.startedAt
        ? Math.max(0, item.endedAt - item.startedAt)
        : Math.max(0, nowMs - item.startedAt)
  if (ms < 1000) return `${ms}ms`
  const sec = ms / 1000
  if (sec < 60) return `${sec.toFixed(1)}s`
  const mins = Math.floor(sec / 60)
  const remSec = Math.round(sec % 60)
  return `${mins}m${String(remSec).padStart(2, '0')}s`
}

export interface MainSubagentBreakdownSummary {
  mainSteps: number
  mainTokens: number
  mainCostsByCurrency: Record<string, number>
  mainFreeSteps: number
  mainUnpricedSteps: number
  mainWriteFailedSteps: number
  subSteps: number
  subTokens: number
  subCostsByCurrency: Record<string, number>
  subFreeSteps: number
  subUnpricedSteps: number
  subWriteFailedSteps: number
  totalFallbackCostUsd?: number
  costStatus?: AgentCostStatus | string
  costIncomplete?: boolean
  unpricedSteps: number
  writeFailedSteps: number
  hasData: boolean
  hasSubagent: boolean
}

export interface RoleCostLabel {
  text: string
  tone: 'default' | 'muted' | 'warning' | 'error'
}

export function formatRoleCostLabel(args: {
  costs: Readonly<Record<string, number>>
  freeSteps?: number
  unpricedSteps?: number
  writeFailedSteps?: number
  costStatus?: AgentCostStatus | string
  costIncomplete?: boolean
}): RoleCostLabel | null {
  const pricedText = formatCostsByCurrency(args.costs)
  const writeFailed = args.writeFailedSteps ?? 0
  const unpriced = args.unpricedSteps ?? 0
  const free = args.freeSteps ?? 0
  if (args.costStatus === 'write_failed' || writeFailed > 0) {
    return {
      text: pricedText ? `${pricedText} · 部分步骤未入账` : '部分步骤未入账',
      tone: 'error',
    }
  }
  if (args.costStatus === 'incomplete' || args.costIncomplete) {
    return {
      text: pricedText ? `${pricedText} · 费用对账中` : '费用对账中',
      tone: 'warning',
    }
  }
  if (pricedText && unpriced > 0) {
    return { text: `${pricedText} +${unpriced} 步未定价`, tone: 'muted' }
  }
  if (pricedText) {
    return { text: pricedText, tone: 'default' }
  }
  if (unpriced > 0 || args.costStatus === 'unpriced') {
    return { text: unpriced > 0 ? `未定价 (${unpriced} 步)` : '未定价', tone: 'muted' }
  }
  if (args.costStatus === 'free' || free > 0) {
    return { text: '免费 ($0)', tone: 'muted' }
  }
  return null
}

export function formatCostsByCurrency(costs: Readonly<Record<string, number>>): string {
  return Object.entries(costs)
    .filter(([, amount]) => Number.isFinite(amount) && amount > 0)
    .toSorted(([a], [b]) => a.localeCompare(b))
    .map(([currency, amount]) => formatCurrencyAmount(amount, currency))
    .join(' + ')
}

function clonePositiveOrZeroCosts(raw?: Readonly<Record<string, number>>): Record<string, number> {
  const out: Record<string, number> = {}
  if (!raw) return out
  for (const [k, v] of Object.entries(raw)) {
    const currency = k.trim().toUpperCase()
    if (!currency || typeof v !== 'number' || !Number.isFinite(v)) continue
    out[currency] = v
  }
  return out
}

export interface TerminalCostMetaInput {
  costStatus?: AgentCostStatus | string
  costIncomplete?: boolean
  unpricedSteps?: number
  writeFailedSteps?: number
}

export function computeMainSubagentSummary(
  breakdown?: TurnUsageBreakdown,
  fallbackUsage?: ChatUsage,
  fallbackCostUsd?: number,
  terminalMeta?: TerminalCostMetaInput,
): MainSubagentBreakdownSummary {
  const m = breakdown?.main
  const s = breakdown?.subagent
  const mainTokFromSteps =
    (m?.input_tokens ?? 0) +
    (m?.output_tokens ?? 0) +
    (m?.cache_read_tokens ?? 0) +
    (m?.cache_write_tokens ?? 0)
  const subTok =
    (s?.input_tokens ?? 0) +
    (s?.output_tokens ?? 0) +
    (s?.cache_read_tokens ?? 0) +
    (s?.cache_write_tokens ?? 0)
  const fallbackTok =
    (fallbackUsage?.input_tokens ?? 0) +
    (fallbackUsage?.output_tokens ?? 0) +
    (fallbackUsage?.cache_read_input_tokens ?? 0) +
    (fallbackUsage?.cache_creation_input_tokens ?? 0)

  const mainTokens = mainTokFromSteps > 0 ? mainTokFromSteps : fallbackTok
  const mainSteps = m?.steps ?? (fallbackTok > 0 ? 1 : 0)
  const subSteps = s?.steps ?? 0
  const mainFreeSteps = m?.free_steps ?? 0
  const mainUnpricedSteps = m?.unpriced_steps ?? 0
  const mainWriteFailedSteps = m?.write_failed_steps ?? 0
  const subFreeSteps = s?.free_steps ?? 0
  const subUnpricedSteps = s?.unpriced_steps ?? 0
  const subWriteFailedSteps = s?.write_failed_steps ?? 0
  const unpricedSteps = Math.max(mainUnpricedSteps + subUnpricedSteps, terminalMeta?.unpricedSteps ?? 0)
  const writeFailedSteps = Math.max(mainWriteFailedSteps + subWriteFailedSteps, terminalMeta?.writeFailedSteps ?? 0)
  const costStatus = terminalMeta?.costStatus
  const costIncomplete = Boolean(terminalMeta?.costIncomplete || costStatus === 'incomplete')
  const subCostsByCurrency = clonePositiveOrZeroCosts(s?.costs_by_currency)
  const hasSubagent = subSteps > 0 || subTok > 0 || Object.keys(subCostsByCurrency).length > 0
  const rawMainSteps = m?.steps ?? 0
  const hasFallbackCost = typeof fallbackCostUsd === 'number' && Number.isFinite(fallbackCostUsd) && fallbackCostUsd > 0
  const hasStatusMeta = Boolean(costStatus && costStatus !== 'none') || costIncomplete || unpricedSteps > 0 || writeFailedSteps > 0

  // 仅当无子代理、无步级主代理记录且存在 token 时，才允许 done.total_cost_usd 回填主代理；
  // 存在子代理、m.steps > 0（含真实 0 费用）或纯零 token 聚合总额时绝不把整轮总额归属给主代理。
  const mainCostsByCurrency = clonePositiveOrZeroCosts(m?.costs_by_currency)
  if (!hasSubagent && rawMainSteps === 0 && mainTokens > 0 && hasFallbackCost && Object.keys(mainCostsByCurrency).length === 0) {
    mainCostsByCurrency.USD = fallbackCostUsd
  }

  return {
    mainSteps,
    mainTokens,
    mainCostsByCurrency,
    mainFreeSteps,
    mainUnpricedSteps,
    mainWriteFailedSteps,
    subSteps,
    subTokens: subTok,
    subCostsByCurrency,
    subFreeSteps,
    subUnpricedSteps,
    subWriteFailedSteps,
    totalFallbackCostUsd: hasFallbackCost ? fallbackCostUsd : undefined,
    costStatus,
    costIncomplete,
    unpricedSteps,
    writeFailedSteps,
    hasData: mainSteps > 0 || mainTokens > 0 || hasSubagent || hasFallbackCost || hasStatusMeta,
    hasSubagent,
  }
}

export type RailDateBucketKey = 'today' | 'yesterday' | '7d' | '30d' | 'older'

export interface RailDateBucket {
  key: RailDateBucketKey
  label: string
  items: AiSession[]
}

const RAIL_DAY_MS = 86_400_000

/** 按自然日把会话切成 今天 / 昨天 / 近 7 天 / 近 30 天 / 更早；key 为稳定 ASCII，可直接用于 DOM id */
export function bucketSessionsByDate(items: AiSession[], nowMs: number): RailDateBucket[] {
  const startOfToday = new Date(nowMs)
  startOfToday.setHours(0, 0, 0, 0)
  const today = startOfToday.getTime()
  const buckets: (RailDateBucket & { min: number })[] = [
    { key: 'today', label: '今天', min: today, items: [] },
    { key: 'yesterday', label: '昨天', min: today - RAIL_DAY_MS, items: [] },
    { key: '7d', label: '近 7 天', min: today - 7 * RAIL_DAY_MS, items: [] },
    { key: '30d', label: '近 30 天', min: today - 30 * RAIL_DAY_MS, items: [] },
    { key: 'older', label: '更早', min: Number.NEGATIVE_INFINITY, items: [] },
  ]
  for (const s of items) {
    const raw = s.updated_at_sort_key || s.updated_at || s.created_at
    const t = raw ? new Date(raw).getTime() : Number.NaN
    const ts = Number.isNaN(t) ? Number.NEGATIVE_INFINITY : t
    const bucket = buckets.find((b) => ts >= b.min) ?? buckets[buckets.length - 1]
    bucket.items.push(s)
  }
  return buckets
    .filter((b) => b.items.length > 0)
    .map(({ key, label, items: bucketItems }) => ({ key, label, items: bucketItems }))
}

/** 供应商是否受额度约束（卡片是否展示额度块、统计磁贴「受限额约束」共用同一判定）。 */
export function isProviderQuotaConstrained(p: AiProvider): boolean {
  const q = normalizeProviderQuotaStatus(p)
  return q !== null && q.quota_mode !== 'unlimited'
}

/** 「可用模型」：已启用且未被额度禁用（兼容 my_quota / my_quota_status）的供应商的模型总数。 */
export function countAvailableModels(providers: ReadonlyArray<AiProvider>): number {
  return providers
    .filter((p) => p.enabled !== false && normalizeProviderQuotaStatus(p)?.allowed !== false)
    .reduce((n, p) => n + (p.models ?? []).length, 0)
}

export function countQuotaConstrainedProviders(providers: ReadonlyArray<AiProvider>): number {
  return providers.filter((p) => p.enabled !== false && isProviderQuotaConstrained(p)).length
}

export interface TurnStructureSegment {
  kind: 'prose' | 'thinking_only' | 'activity_group'
  /** activity_group 是否有可渲染内容（至少一个工具或确认卡）。 */
  renderable?: boolean
  /** prose 首个非空行是否以「【结论】」开头（见 hasConclusionMarker）。 */
  conclusionMarker?: boolean
}

/** 首个非空行以「【结论】」开头，允许 `**`、`#`、`>` 等 Markdown 前缀。 */
export function hasConclusionMarker(text: string): boolean {
  const firstLine = text.split('\n').find((line) => line.trim()) ?? ''
  return /^[\s>#*_]*【结论】/.test(firstLine)
}

type TurnTool = { id: string; name: string; input?: unknown; status?: string; parentId?: string | null }

function isSubagentCall(t: TurnTool): 'Agent' | 'Task' | null {
  const short = t.name.replace(/^mcp__[^_]+__/, '')
  return short === 'Agent' || short === 'Task' ? short : null
}

function textField(rec: Record<string, unknown>, ...keys: string[]): string | undefined {
  for (const k of keys) {
    const v = rec[k]
    if (typeof v === 'string' && v.trim()) return v.trim()
  }
  return undefined
}

/**
 * 从持久化的 Agent/Task 调用重建子代理条目：Agent 每个 tasks[] 元素一条（缺省 1 条），Task 一条。
 * 只带名称与最终状态（工具 done/error；没有结果时 unknown），不含过程与耗时。
 */
export function rebuildTurnSubagents(tools: ReadonlyArray<TurnTool>): SubagentLiveItem[] {
  const out: SubagentLiveItem[] = []
  for (const t of tools) {
    const kind = isSubagentCall(t)
    if (!kind) continue
    const input = t.input && typeof t.input === 'object' ? (t.input as Record<string, unknown>) : {}
    const rawTasks = kind === 'Agent' && Array.isArray(input.tasks) && input.tasks.length > 0 ? input.tasks : [input]
    const failed = t.status === 'error' || t.status === 'denied'
    const pending = t.status !== 'done' && !failed
    rawTasks.forEach((task, i) => {
      const rec = task && typeof task === 'object' ? (task as Record<string, unknown>) : {}
      const type = textField(rec, 'subagent_type')
      out.push({
        id: `restored:${t.id}:${i}`,
        tool_use_id: t.id,
        subagent_type: type ?? null,
        name: type ?? kind,
        description: textField(rec, 'description', 'subagent_type', 'id') ?? kind,
        status: failed ? 'error' : 'done',
        ...(pending ? { raw_status: 'unknown' as const } : {}),
        restored: true,
        startedAt: 0,
      })
    })
  }
  return out
}

/** 本轮子代理数：与 rebuildTurnSubagents 同一口径；直播条目按 tool_use_id 命中本轮调用时取较大值。 */
export function countTurnSubagents(
  tools: ReadonlyArray<TurnTool>,
  subagents: Readonly<Record<string, Pick<SubagentLiveItem, 'tool_use_id'>>>,
): number {
  const topLevel = tools.filter((t) => !t.parentId)
  const callIds = new Set(topLevel.filter((t) => isSubagentCall(t)).map((t) => t.id))
  const live = Object.values(subagents).filter((s) => s.tool_use_id && callIds.has(s.tool_use_id)).length
  return Math.max(rebuildTurnSubagents(topLevel).length, live)
}

/**
 * 右侧态势用的子代理：流式期间或已有直播条目时只用直播（直播条目随事件陆续到达，混用重建会让条数先多后少）；
 * 否则（刷新、打开历史会话）按最近一轮持久化的调用重建。同轮追问分成多条助手消息时按 turnId 合并，为整轮合计。
 */
export function resolveInspectorSubagents(
  live: Readonly<Record<string, SubagentLiveItem>>,
  messages: ReadonlyArray<Pick<ZhiweiChatMessage, 'role' | 'turnId' | 'tools' | 'confirms'>>,
  streaming: boolean,
): Record<string, SubagentLiveItem> {
  if (streaming || Object.keys(live).length > 0) return live as Record<string, SubagentLiveItem>
  const last = messages.findLast((m) => m.role === 'assistant')
  if (!last) return live as Record<string, SubagentLiveItem>
  const turnMsgs = last.turnId
    ? messages.filter((m) => m.role === 'assistant' && m.turnId === last.turnId)
    : [last]
  const tools = turnMsgs.flatMap((m) => effectiveToolsOf(m)).filter((t) => !t.parentId)
  const items = rebuildTurnSubagents(tools)
  return items.length > 0 ? Object.fromEntries(items.map((s) => [s.id, s])) : (live as Record<string, SubagentLiveItem>)
}
export interface ResolveTurnStructureOptions {
  /**
   * 当前消息是否仍在流式输出中。为 true 时只在末段正文以「【结论】」开头、且无运行中工具与待审批时提前标记结论，
   * 避免多步工具播报误显「结论与建议」并反复置灰回退。
   */
  streaming?: boolean
  /** 本回合是否仍有运行中的工具（含子代理子工具）。 */
  hasRunningTool?: boolean
  /** 本回合是否有待审批的确认卡。 */
  hasPendingConfirm?: boolean
  /** 回合出错、停止、暂停或额度耗尽时，不把残余过渡正文标为结论。 */
  interrupted?: boolean
  /** 追问分隔同轮气泡时，过程和结论可能不在同一条消息内。 */
  turnPart?: TurnPresentation['turnPart']
}

export interface TurnStructure {
  /** 至少有一个可渲染的工具分段：显示「排查过程」标签。 */
  hasProcess: boolean
  /** 结论段下标；-1 表示无（回合中断时、或流式期间未满足提前落位条件时不标记）。 */
  conclusionIndex: number
}

/**
 * 回合结构：正常完成后，最后一个可渲染工具分段之后的末段正文为结论。
 * 流式期间末段正文以「【结论】」开头时提前落位；若此前已有标记正文被新工具挤回导轨，本回合不再提前落位。
 */
export function resolveTurnStructure(
  segments: ReadonlyArray<TurnStructureSegment>,
  options?: ResolveTurnStructureOptions,
): TurnStructure {
  let firstGroup = -1
  let lastGroup = -1
  let lastProse = -1
  segments.forEach((s, i) => {
    if (s.kind === 'activity_group' && s.renderable) {
      if (firstGroup === -1) firstGroup = i
      lastGroup = i
    }
    if (s.kind === 'prose') lastProse = i
  })
  const hasProcess = firstGroup !== -1
  const followsTools = hasProcess || options?.turnPart === 'conclusion'
  const settled = !options?.interrupted &&
    options?.turnPart !== 'process' && options?.turnPart !== 'pending'
  const afterTools = followsTools && lastProse > lastGroup
  const early = Boolean(options?.streaming) && settled && afterTools &&
    lastProse === segments.length - 1 &&
    Boolean(segments[lastProse].conclusionMarker) &&
    !options?.hasRunningTool && !options?.hasPendingConfirm &&
    !segments.some((s, i) => i < lastGroup && s.kind === 'prose' && s.conclusionMarker)
  const conclusionIndex = afterTools && settled && (!options?.streaming || early) ? lastProse : -1
  return { hasProcess, conclusionIndex }
}
