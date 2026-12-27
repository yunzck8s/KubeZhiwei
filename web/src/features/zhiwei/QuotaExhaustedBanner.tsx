import { AlertTriangle, ArrowLeftRight } from 'lucide-react'
import { fmtTokenCount } from '../../lib/sessionListModel'
import type { QuotaAlertState } from '../../stores/useZhiweiStore'
import { ZwBadge, ZwButton, ZwCard } from './ui/primitives'
import { formatQuotaDenyReason } from './settings/quotaUtils'
import { formatCurrencyAmount, quotaModeLabel } from './workbenchModel'

interface QuotaExhaustedBannerProps {
  alert: QuotaAlertState
  onSwitchModel?: () => void
  onOpenModels?: () => void
}

function formatQuotaVal(
  mode: QuotaAlertState['quota_mode'],
  val?: number,
  currency?: QuotaAlertState['currency'],
): string {
  if (typeof val !== 'number' || !Number.isFinite(val)) return '—'
  if (mode === 'cost') return formatCurrencyAmount(val, currency)
  if (mode === 'weighted_tokens') return `${fmtTokenCount(val)} WT`
  if (mode === 'turns') return `${Math.round(val)} 轮`
  return String(val)
}

function formatResetAt(resetAt?: string): string {
  if (!resetAt) return ''
  const d = new Date(resetAt)
  if (Number.isNaN(d.getTime())) return resetAt
  return d.toLocaleString('zh-CN', { hour12: false })
}

export function QuotaExhaustedBanner({
  alert,
  onSwitchModel,
  onOpenModels,
}: QuotaExhaustedBannerProps) {
  const modeText = quotaModeLabel(alert.quota_mode)
  const scopeText = alert.quota_scope === 'pool' ? '共享池上限' : '个人额度'
  const resetText = formatResetAt(alert.reset_at)
  const headline =
    (alert.message ? formatQuotaDenyReason(alert.message) : '') ||
    (alert.code ? formatQuotaDenyReason(alert.code) : '') ||
    '当前模型配额已用尽'

  return (
    <ZwCard
      data-cds="QuotaExhaustedBanner"
      className="my-2 px-4 py-3 border-l-[3px] border-l-[var(--cds-error)]"
    >
      <div className="flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between">
        <div className="flex items-start gap-2.5 min-w-0">
          <AlertTriangle
            size={18}
            className="text-[var(--cds-error)] shrink-0 mt-0.5"
            aria-hidden="true"
          />
          <div className="min-w-0">
            <div className="flex items-center gap-2 flex-wrap">
              <span className="text-body font-semibold text-[var(--cds-text-primary)]">
                {headline}
              </span>
              <ZwBadge tone="error">{modeText}</ZwBadge>
              {alert.quota_scope && <ZwBadge tone="neutral">{scopeText}</ZwBadge>}
            </div>
            <div className="mt-1 flex items-center gap-3 flex-wrap text-footnote text-[var(--cds-text-secondary)] tabular-nums">
              {(alert.quota_used !== undefined || alert.quota_limit !== undefined) && (
                <span>
                  当前消耗：{formatQuotaVal(alert.quota_mode, alert.quota_used, alert.currency)} /{' '}
                  {formatQuotaVal(alert.quota_mode, alert.quota_limit, alert.currency)}
                </span>
              )}
              {resetText && <span>预计重置时间：{resetText}</span>}
            </div>
          </div>
        </div>

        <div className="flex items-center gap-2 shrink-0">
          {onSwitchModel && (
            <ZwButton variant="tinted" size="sm" onClick={onSwitchModel}>
              <ArrowLeftRight size={13} aria-hidden="true" />
              <span>切换模型</span>
            </ZwButton>
          )}
          {onOpenModels && (
            <ZwButton variant="secondary" size="sm" onClick={onOpenModels}>
              <span>查看额度</span>
            </ZwButton>
          )}
        </div>
      </div>
    </ZwCard>
  )
}
