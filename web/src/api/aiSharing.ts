// 知微台供应商共享、配额池与用量分析 API（从 ai.ts 拆分以满足单文件行数门禁，并由 ai.ts 统一重导出）。
import { rawGet, rawSend } from './client'
import type {
  ProviderShareMode,
  QuotaCurrency,
  QuotaMode,
  QuotaPeriod,
  UserQuotaStatus,
} from './ai'

export interface ProviderShareSummary {
  shared_user_count: number
  has_wildcard?: boolean
  pool_enabled: boolean
  pool_quota_mode?: QuotaMode | string
  pool_currency?: QuotaCurrency | string
  pool_period?: QuotaPeriod | string
  pool_limit?: number
  pool_used?: number
}

export interface QuotaRuleFields {
  quota_mode: QuotaMode
  currency: QuotaCurrency
  quota_limit: number
  period: QuotaPeriod
  output_weight: number
  enabled: boolean
  created_at?: string
  updated_at?: string
}

export interface ProviderQuotaPool extends QuotaRuleFields {
  provider_id: string
}

export interface ProviderShareRule extends QuotaRuleFields {
  id?: string
  provider_id?: string
  target_user_id: string
  target_user_name?: string
}

export interface ProviderSharingConfig {
  share_mode: ProviderShareMode | string
  shared_models: string[]
  pool?: ProviderQuotaPool | null
  shares: ProviderShareRule[]
}

export interface ShareCandidateUser {
  id?: string
  user_id: string
  username: string
  display_name: string
  email?: string
  status?: string
}

export interface OwnerShareUsageUser {
  user_id: string
  username?: string
  display_name?: string
  input_tokens: number
  cache_read_tokens: number
  cache_write_tokens: number
  output_tokens: number
  weighted_tokens: number
  cost_amount: number
  cost_currency: QuotaCurrency | string
  turns: number
  steps: number
  quota_status?: UserQuotaStatus | null
}

export interface OwnerShareAnalytics {
  provider_id: string
  provider_name?: string
  period?: QuotaPeriod | string
  total_cost: number
  cost_currency: QuotaCurrency | string
  total_weighted_tokens: number
  total_turns: number
  total_steps: number
  pool?: ProviderQuotaPool | null
  pool_used?: number
  pool_limit?: number
  pool_period?: QuotaPeriod | string
  pool_quota_mode?: QuotaMode | string
  pool_currency?: QuotaCurrency | string
  users: OwnerShareUsageUser[]
}

export const getProviderSharing = (id: string) =>
  rawGet<ProviderSharingConfig>(`/api/agent/providers/${encodeURIComponent(id)}/sharing`)

export const putProviderSharing = (id: string, body: ProviderSharingConfig) =>
  rawSend<ProviderSharingConfig>('PUT', `/api/agent/providers/${encodeURIComponent(id)}/sharing`, body)

export const getProviderUsageAnalytics = (id: string, params?: { days?: number; period?: string }) =>
  rawGet<OwnerShareAnalytics>(`/api/agent/providers/${encodeURIComponent(id)}/usage`, params)

export async function listProviderShareCandidates(q?: string, providerId?: string): Promise<ShareCandidateUser[]> {
  const params: Record<string, string> = {}
  if (q && q.trim()) params.q = q.trim()
  if (providerId && providerId.trim()) params.provider_id = providerId.trim()
  const res = await rawGet<ShareCandidateUser[] | { users?: ShareCandidateUser[]; items?: ShareCandidateUser[] }>(
    '/api/agent/providers/share-candidates',
    Object.keys(params).length > 0 ? params : undefined,
  )
  return Array.isArray(res) ? res : (res?.users ?? res?.items ?? [])
}
