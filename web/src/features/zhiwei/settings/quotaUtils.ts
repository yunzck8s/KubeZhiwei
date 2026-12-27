import type {
  AiProvider,
  ModelPricingOverride,
  OwnerShareUsageUser,
  ProviderShareMode,
  QuotaCurrency,
  QuotaMode,
  QuotaPeriod,
  ShareCandidateUser,
  UserQuotaStatus,
} from '../../../api/ai.ts'

export const DEFAULT_OUTPUT_WEIGHT = 4

export const QUOTA_MODE_LABEL: Record<QuotaMode, string> = {
  cost: '按量费用',
  weighted_tokens: '加权 Token',
  turns: '按轮次',
  unlimited: '不限额',
}

export const QUOTA_PERIOD_LABEL: Record<QuotaPeriod, string> = {
  rolling_5h: '5h 滑窗',
  daily: '按日',
  weekly: '按周',
  monthly: '按月',
  total: '累计总量',
}

export const SHARE_MODE_LABEL: Record<'private' | 'specific_users' | 'all_users', string> = {
  private: '仅自己可用',
  specific_users: '指定成员可用',
  all_users: '全员可用',
}

export const SHARE_MODE_PLATFORM_LABEL: Record<'private' | 'specific_users' | 'all_users', string> = {
  private: '仅后台任务',
  specific_users: '指定成员对话',
  all_users: '全员可用',
}

export function formatShareModeLabel(
  mode?: ProviderShareMode | string | null,
  ownerScope?: 'platform' | 'personal' | string | null,
): string {
  const norm = normalizeShareMode(mode, ownerScope)
  return ownerScope === 'platform' ? SHARE_MODE_PLATFORM_LABEL[norm] : SHARE_MODE_LABEL[norm]
}

export function formatQuotaDenyReason(
  reason?: string | null,
  ownerScope?: 'platform' | 'personal' | string | null,
): string {
  const r = (reason ?? '').trim()
  switch (r) {
    case '':
      return ''
    case 'provider_private':
      return ownerScope === 'platform' ? '仅后台任务可用（未开放人工对话）' : '未共享的私有模型'
    case 'provider_disabled':
      return '供应商已停用'
    case 'provider_not_found':
      return '供应商不存在'
    case 'personal_provider_forbidden':
      return '后台任务禁止使用个人模型'
    case 'not_shared_with_user':
      return '未获授权使用此模型'
    case 'share_disabled_for_user':
      return '共享权限已被停用'
    case 'model_not_shared':
      return '该模型未在共享白名单中'
    case 'pool_quota_exceeded':
      return '共享总配额池已耗尽'
    case 'user_quota_exceeded':
      return '个人分配额度已耗尽'
    case 'quota_exceeded':
      return '可用额度已耗尽'
    default:
      return r
  }
}

export interface RecommendedQuotaSpec {
  quota_mode: QuotaMode
  default_period: QuotaPeriod
  default_currency: QuotaCurrency
  reason: string
}

const WEIGHTED_TOKEN_TEMPLATES = new Set(['bailian-token-plan'])
const SUBSCRIPTION_TURNS_TEMPLATES = new Set([
  'bailian-coding-plan',
  'kimi-coding',
  'glm-coding',
  'minimax-coding',
])

/** 根据供应商模板返回系统推荐计费口径与默认统计周期（对齐 service/agent_pricing.go） */
export function getRecommendedQuotaSpec(template?: string | null): RecommendedQuotaSpec {
  const tpl = (template ?? '').trim()
  if (WEIGHTED_TOKEN_TEMPLATES.has(tpl)) {
    return {
      quota_mode: 'weighted_tokens',
      default_period: 'monthly',
      default_currency: 'CNY',
      reason: '百炼 Token Plan 采用加权 Token 池计费，推荐按月配置加权 Token 配额',
    }
  }
  if (SUBSCRIPTION_TURNS_TEMPLATES.has(tpl)) {
    return {
      quota_mode: 'turns',
      default_period: 'rolling_5h',
      default_currency: 'CNY',
      reason: '订阅套餐含 5 小时滚动频控窗口，推荐按「5h 滑窗」轮次管控',
    }
  }
  if (tpl === 'ollama') {
    return {
      quota_mode: 'unlimited',
      default_period: 'total',
      default_currency: 'CNY',
      reason: '本地或内网自建模型无外部计费，默认不设限额，可按需开启轮次管控',
    }
  }
  return {
    quota_mode: 'cost',
    default_period: 'monthly',
    default_currency: 'CNY',
    reason: '按量计费接口推荐按费用金额（CNY ¥ / USD $）设定周期限额',
  }
}

export interface ReferenceModelPrice {
  currency: QuotaCurrency
  input_per_1m: number
  cache_write_per_1m: number
  cache_read_per_1m: number
  output_per_1m: number
  source: 'custom' | 'builtin' | 'fallback'
}

const BUILTIN_TEMPLATE_DEFAULT_PRICING: Record<string, Omit<ReferenceModelPrice, 'source'>> = {
  'bailian-payg': { currency: 'CNY', input_per_1m: 2.0, cache_write_per_1m: 2.5, cache_read_per_1m: 0.2, output_per_1m: 8.0 },
  'bailian-token-plan': { currency: 'CNY', input_per_1m: 2.0, cache_write_per_1m: 2.5, cache_read_per_1m: 0.2, output_per_1m: 8.0 },
  'bailian-coding-plan': { currency: 'CNY', input_per_1m: 0, cache_write_per_1m: 0, cache_read_per_1m: 0, output_per_1m: 0 },
  deepseek: { currency: 'CNY', input_per_1m: 2.0, cache_write_per_1m: 2.0, cache_read_per_1m: 0.2, output_per_1m: 8.0 },
  'kimi-coding': { currency: 'CNY', input_per_1m: 0, cache_write_per_1m: 0, cache_read_per_1m: 0, output_per_1m: 0 },
  'kimi-platform': { currency: 'CNY', input_per_1m: 4.0, cache_write_per_1m: 5.0, cache_read_per_1m: 0.7, output_per_1m: 16.0 },
  'glm-coding': { currency: 'CNY', input_per_1m: 0, cache_write_per_1m: 0, cache_read_per_1m: 0, output_per_1m: 0 },
  'glm-platform': { currency: 'CNY', input_per_1m: 3.0, cache_write_per_1m: 3.75, cache_read_per_1m: 0.6, output_per_1m: 12.0 },
  'minimax-coding': { currency: 'CNY', input_per_1m: 0, cache_write_per_1m: 0, cache_read_per_1m: 0, output_per_1m: 0 },
  'minimax-platform': { currency: 'CNY', input_per_1m: 2.1, cache_write_per_1m: 2.625, cache_read_per_1m: 0.21, output_per_1m: 8.4 },
  ollama: { currency: 'CNY', input_per_1m: 0, cache_write_per_1m: 0, cache_read_per_1m: 0, output_per_1m: 0 },
  custom: { currency: 'CNY', input_per_1m: 2.0, cache_write_per_1m: 2.5, cache_read_per_1m: 0.2, output_per_1m: 8.0 },
}

const BUILTIN_MODEL_PRICING_OVERRIDES: Record<string, Record<string, Omit<ReferenceModelPrice, 'source'>>> = {
  'bailian-payg': {
    'qwen3.8-max': { currency: 'CNY', input_per_1m: 4.0, cache_write_per_1m: 5.0, cache_read_per_1m: 0.4, output_per_1m: 16.0 },
    'qwen3.8-flash': { currency: 'CNY', input_per_1m: 0.3, cache_write_per_1m: 0.375, cache_read_per_1m: 0.03, output_per_1m: 1.2 },
    'qwen3.7-max': { currency: 'CNY', input_per_1m: 4.0, cache_write_per_1m: 5.0, cache_read_per_1m: 0.4, output_per_1m: 16.0 },
    'qwen3.7-plus': { currency: 'CNY', input_per_1m: 0.8, cache_write_per_1m: 1.0, cache_read_per_1m: 0.08, output_per_1m: 2.0 },
    'qwen3.6-plus': { currency: 'CNY', input_per_1m: 0.8, cache_write_per_1m: 1.0, cache_read_per_1m: 0.08, output_per_1m: 2.0 },
    'qwen3.6-flash': { currency: 'CNY', input_per_1m: 0.15, cache_write_per_1m: 0.19, cache_read_per_1m: 0.015, output_per_1m: 0.6 },
  },
  deepseek: {
    'deepseek-v4-flash': { currency: 'CNY', input_per_1m: 0.5, cache_write_per_1m: 0.5, cache_read_per_1m: 0.05, output_per_1m: 2.0 },
  },
  'glm-platform': {
    'glm-5.3': { currency: 'CNY', input_per_1m: 4.0, cache_write_per_1m: 5.0, cache_read_per_1m: 0.8, output_per_1m: 16.0 },
    'glm-5.3[1m]': { currency: 'CNY', input_per_1m: 6.0, cache_write_per_1m: 7.5, cache_read_per_1m: 1.2, output_per_1m: 24.0 },
    'glm-5.3-flash': { currency: 'CNY', input_per_1m: 0.5, cache_write_per_1m: 0.625, cache_read_per_1m: 0.1, output_per_1m: 2.0 },
  },
  'minimax-platform': {
    'MiniMax-M3.1-Flash': { currency: 'CNY', input_per_1m: 0.7, cache_write_per_1m: 0.875, cache_read_per_1m: 0.07, output_per_1m: 2.8 },
    'MiniMax-M3': { currency: 'CNY', input_per_1m: 1.5, cache_write_per_1m: 1.875, cache_read_per_1m: 0.15, output_per_1m: 6.0 },
  },
}

/** 解析模型参考单价（自定义 model_pricing > 内置模型目录 > 模板通用目录） */
export function resolveReferenceModelPrice(
  template: string,
  modelId?: string,
  customPricing?: Record<string, ModelPricingOverride>,
): ReferenceModelPrice {
  const tpl = template.trim()
  const mid = (modelId ?? '').trim()
  if (customPricing) {
    const hit = (mid && customPricing[mid]) || customPricing['*']
    if (hit) {
      return {
        currency: hit.currency === 'USD' ? 'USD' : 'CNY',
        input_per_1m: Number(hit.input_per_1m ?? 0),
        cache_write_per_1m: Number(hit.cache_write_per_1m ?? 0),
        cache_read_per_1m: Number(hit.cache_read_per_1m ?? 0),
        output_per_1m: Number(hit.output_per_1m ?? 0),
        source: 'custom',
      }
    }
  }
  const byModel = mid ? BUILTIN_MODEL_PRICING_OVERRIDES[tpl]?.[mid] : undefined
  if (byModel) return { ...byModel, source: 'builtin' }
  const tplDef = BUILTIN_TEMPLATE_DEFAULT_PRICING[tpl]
  if (tplDef) return { ...tplDef, source: 'builtin' }
  return {
    currency: 'CNY',
    input_per_1m: 2.0,
    cache_write_per_1m: 2.5,
    cache_read_per_1m: 0.2,
    output_per_1m: 8.0,
    source: 'fallback',
  }
}

export function currencySymbol(currency?: QuotaCurrency | string | null): string {
  return (currency ?? '').toUpperCase() === 'USD' ? '$' : '¥'
}

export function formatCurrencyAmount(amount: number, currency?: QuotaCurrency | string | null): string {
  const sym = currencySymbol(currency)
  const val = Number.isFinite(amount) ? Math.max(0, amount) : 0
  if (val === 0) return `${sym}0.00`
  if (val > 0 && val < 0.01) return `${sym}${val.toFixed(4)}`
  return `${sym}${val.toFixed(2)}`
}

export function formatCompactTokenCount(n: number): string {
  const val = Number.isFinite(n) ? Math.max(0, n) : 0
  if (val >= 1_000_000) return `${(val / 1_000_000).toFixed(2).replace(/\.00$/, '')}M`
  if (val >= 1_000) return `${(val / 1_000).toFixed(1).replace(/\.0$/, '')}K`
  return String(Math.round(val))
}

export function formatQuotaValue(
  mode: QuotaMode | string,
  value: number,
  currency?: QuotaCurrency | string | null,
): string {
  const val = Number.isFinite(value) ? Math.max(0, value) : 0
  switch (mode) {
    case 'cost':
      return formatCurrencyAmount(val, currency)
    case 'weighted_tokens':
      return `${formatCompactTokenCount(val)} wt`
    case 'turns':
      return `${Math.round(val)} 轮`
    case 'unlimited':
      return '不限额'
    default:
      return String(val)
  }
}

export function formatQuotaPeriodLabel(period?: QuotaPeriod | string | null): string {
  const p = (period ?? '').trim()
  if (!p) return '累计总量'
  return QUOTA_PERIOD_LABEL[p as QuotaPeriod] ?? p
}

export function formatQuotaModeLabel(mode?: QuotaMode | string | null): string {
  if (!mode) return '不限额'
  return QUOTA_MODE_LABEL[mode as QuotaMode] ?? mode
}

/** 格式化周期重置倒计时与时刻 */
export function formatQuotaResetText(
  period?: QuotaPeriod | string | null,
  resetAt?: string | null,
  nowMs = Date.now(),
): string {
  if (period === 'total') return '累计总量（不自动重置）'
  if (!resetAt) return period === 'rolling_5h' ? '5h 滚动窗口实时释放' : '—'
  const ts = new Date(resetAt).getTime()
  if (!Number.isFinite(ts)) return '—'
  const diffMs = ts - nowMs
  const d = new Date(ts)
  const pad = (n: number) => String(n).padStart(2, '0')
  const dateLabel = `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
  if (diffMs <= 0) return `即将重置（${dateLabel}）`
  const totalMins = Math.floor(diffMs / 60_000)
  const days = Math.floor(totalMins / (24 * 60))
  const hours = Math.floor((totalMins % (24 * 60)) / 60)
  const mins = totalMins % 60
  if (days > 0) return `${days}d ${hours}h 后重置（${dateLabel}）`
  if (hours > 0) return `${hours}h ${mins}m 后重置（${dateLabel}）`
  if (mins > 0) return `${mins}m 后重置（${dateLabel}）`
  return `<1m 后重置（${dateLabel}）`
}

export function computeQuotaPercent(used: number, limit: number): number {
  if (!Number.isFinite(limit) || limit <= 0) return 0
  if (!Number.isFinite(used) || used <= 0) return 0
  return Math.min(100, Math.round((used / limit) * 1000) / 10)
}

export function buildWeightedTokensFormula(outputWeight?: number | null): string {
  const w = typeof outputWeight === 'number' && outputWeight > 0 ? outputWeight : DEFAULT_OUTPUT_WEIGHT
  return `In×1 + CacheW×1.25 + CacheR×0.1 + Out×${w}`
}

export function estimateWeightedTokens(
  inputTokens: number,
  cacheWriteTokens: number,
  cacheReadTokens: number,
  outputTokens: number,
  outputWeight?: number | null,
): number {
  const w = typeof outputWeight === 'number' && outputWeight > 0 ? outputWeight : DEFAULT_OUTPUT_WEIGHT
  return (
    Math.max(0, inputTokens) * 1.0 +
    Math.max(0, cacheWriteTokens) * 1.25 +
    Math.max(0, cacheReadTokens) * 0.1 +
    Math.max(0, outputTokens) * w
  )
}

export function estimateTokenCost(
  price: Pick<ModelPricingOverride, 'input_per_1m' | 'cache_write_per_1m' | 'cache_read_per_1m' | 'output_per_1m'>,
  inputTokens: number,
  cacheWriteTokens: number,
  cacheReadTokens: number,
  outputTokens: number,
): number {
  return (
    (Math.max(0, inputTokens) * (price.input_per_1m ?? 0) +
      Math.max(0, cacheWriteTokens) * (price.cache_write_per_1m ?? 0) +
      Math.max(0, cacheReadTokens) * (price.cache_read_per_1m ?? 0) +
      Math.max(0, outputTokens) * (price.output_per_1m ?? 0)) /
    1_000_000
  )
}

/** 归一化共享模式（兼容后端 specific_users 与前端 selected_users 历史类型别名） */
export function normalizeShareMode(
  mode?: ProviderShareMode | string | null,
  ownerScope?: 'platform' | 'personal' | string | null,
): 'private' | 'specific_users' | 'all_users' {
  const m = (mode ?? '').trim()
  if (m === 'all_users') return 'all_users'
  if (m === 'specific_users' || m === 'selected_users') return 'specific_users'
  if (m === 'private') return 'private'
  return ownerScope === 'platform' ? 'all_users' : 'private'
}

export function getCandidateUserId(user: ShareCandidateUser): string {
  return (user.user_id || user.id || '').trim()
}

export function getCandidateDisplayLabel(user: ShareCandidateUser): string {
  const dn = (user.display_name ?? '').trim()
  const un = (user.username ?? '').trim()
  if (dn && un && dn !== un) return `${dn} (${un})`
  return dn || un || getCandidateUserId(user)
}

/** 根据关键字过滤可共享成员候选列表，支持按已勾选集合或归属者排除 */
export function filterShareCandidates(
  candidates: readonly ShareCandidateUser[],
  query: string,
  excludeIds?: ReadonlySet<string>,
): ShareCandidateUser[] {
  const q = query.trim().toLowerCase()
  return candidates.filter((u) => {
    const uid = getCandidateUserId(u)
    if (!uid) return false
    if (excludeIds?.has(uid)) return false
    if (!q) return true
    return (
      uid.toLowerCase().includes(q) ||
      (u.username ?? '').toLowerCase().includes(q) ||
      (u.display_name ?? '').toLowerCase().includes(q) ||
      (u.email ?? '').toLowerCase().includes(q)
    )
  })
}

/** 兼容后端 my_quota_status 与前端 my_quota 字段 */
export function normalizeProviderQuotaStatus(provider: AiProvider): UserQuotaStatus | null {
  const withAlt = provider as AiProvider & { my_quota_status?: UserQuotaStatus | null }
  return provider.my_quota ?? withAlt.my_quota_status ?? null
}

/** 对共享/平台供应商安全脱敏，确保永远不在「共享给我 / 平台提供」视图中暴露凭据与上游地址 */
export function redactProviderSecretsForViewer(provider: AiProvider): AiProvider {
  return {
    ...provider,
    api_key: '',
    base_url: '',
  }
}

export interface NormalizedShareUsageUser extends OwnerShareUsageUser {
  quota_mode: QuotaMode
  currency: QuotaCurrency
  period: QuotaPeriod
  quota_limit: number
  used: number
  remaining: number
  enabled: boolean
}

export interface NormalizedShareAnalytics {
  provider_id: string
  provider_name?: string
  period: QuotaPeriod
  total_cost: number
  cost_currency: QuotaCurrency
  total_weighted_tokens: number
  total_turns: number
  total_steps: number
  pool?: RawAnalyticsPayload['pool'] | null
  pool_limit?: number
  pool_used?: number
  pool_mode?: QuotaMode
  pool_quota_mode?: QuotaMode | string
  pool_currency?: QuotaCurrency
  pool_period?: QuotaPeriod | string
  users: NormalizedShareUsageUser[]
}

interface RawAnalyticsUser extends OwnerShareUsageUser {
  user_name?: string
  quota_mode?: string
  currency?: string
  period?: string
  quota_limit?: number
  enabled?: boolean
  turn_count?: number
  step_count?: number
  used?: number
  remaining?: number
}

interface RawAnalyticsPayload {
  provider_id?: string
  provider_name?: string
  period?: QuotaPeriod | string
  total_cost?: number
  cost_currency?: QuotaCurrency | string
  total_weighted_tokens?: number
  total_turns?: number
  total_steps?: number
  pool?: { quota_mode?: string; quota_limit?: number; currency?: string; period?: string; enabled?: boolean } | null
  pool_used?: number
  pool_limit?: number
  pool_period?: QuotaPeriod | string
  pool_quota_mode?: QuotaMode | string
  pool_currency?: QuotaCurrency | string
  total?: {
    weighted_tokens?: number
    cost_amount?: number
    cost_currency?: string
    turn_count?: number
    step_count?: number
  }
  users?: RawAnalyticsUser[]
}

/** 统一兼容 ai.ts OwnerShareAnalytics 与 Go service.ProviderShareAnalytics 字段结构 */
export function normalizeShareAnalytics(raw: unknown): NormalizedShareAnalytics {
  const obj = (raw ?? {}) as RawAnalyticsPayload

  const users: NormalizedShareUsageUser[] = (obj.users ?? []).map((u) => {
    const qStatus = u.quota_status ?? null
    const quotaMode = (qStatus?.quota_mode ?? u.quota_mode ?? 'unlimited') as QuotaMode
    const currency = ((qStatus?.currency ?? u.currency ?? u.cost_currency ?? 'CNY') === 'USD' ? 'USD' : 'CNY') as QuotaCurrency
    const period = (qStatus?.period ?? u.period ?? obj.period ?? 'monthly') as QuotaPeriod
    const quotaLimit = qStatus?.limit ?? u.quota_limit ?? 0
    const turns = u.turns ?? u.turn_count ?? 0
    const steps = u.steps ?? u.step_count ?? 0
    const derivedUsed =
      quotaMode === 'cost'
        ? u.cost_amount
        : quotaMode === 'weighted_tokens'
          ? u.weighted_tokens
          : quotaMode === 'turns'
            ? turns
            : 0
    const used = qStatus?.used ?? u.used ?? derivedUsed ?? 0
    const remaining =
      qStatus?.remaining ?? u.remaining ?? (quotaLimit > 0 ? Math.max(0, quotaLimit - used) : 0)

    return {
      user_id: u.user_id,
      username: u.username,
      display_name: u.display_name || u.user_name || u.username || u.user_id,
      input_tokens: u.input_tokens ?? 0,
      cache_read_tokens: u.cache_read_tokens ?? 0,
      cache_write_tokens: u.cache_write_tokens ?? 0,
      output_tokens: u.output_tokens ?? 0,
      weighted_tokens: u.weighted_tokens ?? 0,
      cost_amount: u.cost_amount ?? 0,
      cost_currency: u.cost_currency || currency,
      turns,
      steps,
      quota_status: qStatus,
      quota_mode: quotaMode,
      currency,
      period,
      quota_limit: quotaLimit,
      used,
      remaining,
      enabled: u.enabled ?? true,
    }
  })

  const totalCost = obj.total_cost ?? obj.total?.cost_amount ?? 0
  const totalWeighted = obj.total_weighted_tokens ?? obj.total?.weighted_tokens ?? 0
  const totalTurns = obj.total_turns ?? obj.total?.turn_count ?? 0
  const totalSteps = obj.total_steps ?? obj.total?.step_count ?? 0
  const costCurrency = ((obj.cost_currency ?? obj.total?.cost_currency ?? obj.pool_currency ?? obj.pool?.currency ?? 'CNY') === 'USD'
    ? 'USD'
    : 'CNY') as QuotaCurrency
  const poolMode = ((obj.pool_quota_mode ?? obj.pool?.quota_mode) as QuotaMode | undefined) ?? undefined
  const poolCurrency = ((obj.pool_currency ?? obj.pool?.currency ?? costCurrency) === 'USD' ? 'USD' : 'CNY') as QuotaCurrency
  const poolPeriod = (obj.pool_period ?? obj.pool?.period ?? 'monthly') as QuotaPeriod | string
  const poolLimit =
    obj.pool_limit !== undefined && obj.pool_limit > 0
      ? obj.pool_limit
      : obj.pool?.enabled
        ? obj.pool.quota_limit
        : undefined
  const poolUsed =
    obj.pool_used !== undefined
      ? obj.pool_used
      : poolMode === 'cost'
        ? totalCost
        : poolMode === 'weighted_tokens'
          ? totalWeighted
          : poolMode === 'turns'
            ? totalTurns
            : undefined

  return {
    provider_id: obj.provider_id ?? '',
    provider_name: obj.provider_name,
    period: ((obj.period ?? obj.pool?.period ?? 'monthly') as QuotaPeriod),
    total_cost: totalCost,
    cost_currency: costCurrency,
    total_weighted_tokens: totalWeighted,
    total_turns: totalTurns,
    total_steps: totalSteps,
    pool: obj.pool ?? null,
    pool_limit: poolLimit,
    pool_used: poolUsed,
    pool_mode: poolMode,
    pool_quota_mode: poolMode,
    pool_currency: poolCurrency,
    pool_period: poolPeriod,
    users,
  }
}

export function isPlatformPolicyAdmin(
  platformPermissions: readonly string[] | null | undefined,
  isSuperAdmin: boolean,
): boolean {
  if (isSuperAdmin) return true
  if (!platformPermissions || platformPermissions.length === 0) return false
  return platformPermissions.some((p) => {
    const code = p.trim()
    return (
      code === '*' ||
      code === 'agent.*' ||
      code === 'agent.settings.write' ||
      code === 'agent.settings.manage' ||
      code === 'agent.skill.manage'
    )
  })
}

export function isExperienceAdmin(
  platformPermissions: readonly string[] | null | undefined,
  isSuperAdmin: boolean,
): boolean {
  if (isSuperAdmin) return true
  if (!platformPermissions || platformPermissions.length === 0) return false
  return platformPermissions.some((p) => {
    const code = p.trim()
    return code === '*' || code === 'agent.*' || code === 'agent.settings.manage'
  })
}
