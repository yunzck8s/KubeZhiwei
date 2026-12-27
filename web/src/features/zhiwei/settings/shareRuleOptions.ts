// 共享额度规则编辑用的选项常量与默认限额（纯搬移自 ShareQuotaModal.tsx：总池、全员默认、单用户覆写共用）。
import type { QuotaCurrency, QuotaMode, QuotaPeriod } from '../../../api/ai'
import { QUOTA_MODE_LABEL, QUOTA_PERIOD_LABEL } from './quotaUtils'

export function defaultLimitForQuotaMode(mode: QuotaMode): number {
  switch (mode) {
    case 'cost':
      return 50
    case 'weighted_tokens':
      return 5_000_000
    case 'turns':
      return 100
    case 'unlimited':
    default:
      return 0
  }
}

export const QUOTA_MODE_OPTIONS: { value: QuotaMode; label: string }[] = [
  { value: 'cost', label: QUOTA_MODE_LABEL.cost },
  { value: 'weighted_tokens', label: QUOTA_MODE_LABEL.weighted_tokens },
  { value: 'turns', label: QUOTA_MODE_LABEL.turns },
  { value: 'unlimited', label: QUOTA_MODE_LABEL.unlimited },
]

export const QUOTA_PERIOD_OPTIONS: { value: QuotaPeriod; label: string }[] = [
  { value: 'rolling_5h', label: QUOTA_PERIOD_LABEL.rolling_5h },
  { value: 'daily', label: QUOTA_PERIOD_LABEL.daily },
  { value: 'weekly', label: QUOTA_PERIOD_LABEL.weekly },
  { value: 'monthly', label: QUOTA_PERIOD_LABEL.monthly },
  { value: 'total', label: QUOTA_PERIOD_LABEL.total },
]

export const CURRENCY_OPTIONS: { value: QuotaCurrency; label: string }[] = [
  { value: 'CNY', label: 'CNY (¥)' },
  { value: 'USD', label: 'USD ($)' },
]
