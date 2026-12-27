import type { QuotaPeriod } from '../../../api/ai'
import { EmptyState, ErrorState, SegmentedControl } from '../../../components/ui'
import { DataTable } from '../../../components/ui/data-table'
import type { DataColumn } from '../../../components/ui/data-table-model'
import { ZwBadge, ZwQuotaBar, ZwSkeleton } from '../ui/primitives'
import {
  QUOTA_PERIOD_LABEL,
  formatCompactTokenCount,
  formatCurrencyAmount,
  formatQuotaDenyReason,
  formatQuotaModeLabel,
  formatQuotaPeriodLabel,
  formatQuotaValue,
  type NormalizedShareAnalytics,
  type NormalizedShareUsageUser,
} from './quotaUtils'

const QUOTA_PERIOD_OPTIONS: { value: QuotaPeriod; label: string }[] = [
  { value: 'rolling_5h', label: QUOTA_PERIOD_LABEL.rolling_5h },
  { value: 'daily', label: QUOTA_PERIOD_LABEL.daily },
  { value: 'weekly', label: QUOTA_PERIOD_LABEL.weekly },
  { value: 'monthly', label: QUOTA_PERIOD_LABEL.monthly },
  { value: 'total', label: QUOTA_PERIOD_LABEL.total },
]

export function ShareUsageAnalyticsView({
  period,
  onPeriodChange,
  loading,
  error,
  analytics,
  onRetry,
}: {
  period: QuotaPeriod
  onPeriodChange: (p: QuotaPeriod) => void
  loading: boolean
  error: string | null
  analytics: NormalizedShareAnalytics | null
  onRetry: () => void
}) {
  const columns: DataColumn<NormalizedShareUsageUser>[] = [
    {
      title: '成员',
      key: 'user',
      width: 150,
      render: (_, r) => (
        <div className="min-w-0">
          <div className="text-body font-medium text-ink truncate">{r.display_name || r.user_id}</div>
          {r.username && r.username !== r.display_name && (
            <div className="text-caption text-ink-tertiary truncate">@{r.username}</div>
          )}
        </div>
      ),
    },
    {
      title: '筛选周期 Token 明细',
      key: 'tokens',
      width: 210,
      render: (_, r) => (
        <div className="text-caption text-ink-secondary tabular-nums leading-relaxed">
          <div>
            In {formatCompactTokenCount(r.input_tokens)} · Out {formatCompactTokenCount(r.output_tokens)}
          </div>
          <div className="text-ink-tertiary">
            CR {formatCompactTokenCount(r.cache_read_tokens)} · CW {formatCompactTokenCount(r.cache_write_tokens)}
          </div>
        </div>
      ),
    },
    {
      title: '筛选周期费用 / 轮次',
      key: 'turns',
      width: 140,
      align: 'right',
      render: (_, r) => (
        <div className="text-caption tabular-nums">
          <div className="text-ink font-medium">{formatCurrencyAmount(r.cost_amount, r.cost_currency)}</div>
          <div className="text-ink-tertiary">
            {r.turns} 轮 · {r.steps} 步
          </div>
        </div>
      ),
    },
    {
      title: '当前配额状态（按规则周期）',
      key: 'quota',
      width: 250,
      render: (_, r) => {
        const qs = r.quota_status
        const blockedText = qs && !qs.allowed ? formatQuotaDenyReason(qs.reason) : ''
        if (qs && r.quota_mode === 'unlimited' && (qs.pool_limit ?? 0) > 0) {
          return (
            <div className="flex flex-col gap-1">
              <div className="flex items-center gap-1.5 flex-wrap">
                <ZwBadge tone={qs.allowed ? 'interact' : 'error'}>受共享总池约束</ZwBadge>
                {blockedText && <span className="text-caption text-[var(--cds-error)]">{blockedText}</span>}
              </div>
              <span className="text-caption text-ink-tertiary">未单独设限，实时共享总池额度</span>
            </div>
          )
        }
        if (r.quota_limit <= 0) {
          return (
            <div className="flex items-center gap-1.5 flex-wrap">
              <ZwBadge tone={r.enabled ? 'neutral' : 'warning'}>{r.enabled ? '不限额' : '已停用'}</ZwBadge>
              {blockedText && <span className="text-caption text-[var(--cds-error)]">{blockedText}</span>}
            </div>
          )
        }
        return (
          <div className="flex flex-col gap-1">
            <div className="flex items-center gap-1.5 flex-wrap">
              <ZwBadge tone={!r.enabled || (qs && !qs.allowed) ? 'error' : 'interact'}>
                {formatQuotaModeLabel(r.quota_mode)} · {formatQuotaPeriodLabel(r.period)}
              </ZwBadge>
              {blockedText && <span className="text-caption text-[var(--cds-error)]">{blockedText}</span>}
            </div>
            <ZwQuotaBar
              label="规则周期占用"
              used={Number(r.used.toFixed(r.quota_mode === 'cost' ? 4 : 0))}
              limit={r.quota_limit}
              unit={
                r.quota_mode === 'cost'
                  ? r.currency
                  : r.quota_mode === 'weighted_tokens'
                    ? 'wt'
                    : r.quota_mode === 'turns'
                      ? '轮'
                      : ''
              }
              extra={
                <span className="text-caption text-ink-muted tabular-nums">
                  剩余 {formatQuotaValue(r.quota_mode, r.remaining, r.currency)}
                </span>
              }
            />
          </div>
        )
      },
    },
  ]

  return (
    <div className="flex flex-col gap-3.5 pt-1">
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="text-footnote text-ink-secondary">
          按统计周期汇总该供应商的分成员 Token、费用与轮次消耗
        </div>
        <SegmentedControl<QuotaPeriod>
          size="sm"
          value={period}
          onChange={onPeriodChange}
          options={QUOTA_PERIOD_OPTIONS}
        />
      </div>

      {error && <ErrorState message={error} retry={onRetry} />}

      {loading && !analytics ? (
        <div className="flex flex-col gap-3">
          <ZwSkeleton className="h-16 w-full" />
          <ZwSkeleton className="h-40 w-full" />
        </div>
      ) : analytics ? (
        <>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
            <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-2.5">
              <div className="text-caption text-ink-tertiary">周期总费用</div>
              <div className="text-heading font-semibold text-ink tabular-nums mt-0.5">
                {formatCurrencyAmount(analytics.total_cost, analytics.cost_currency)}
              </div>
            </div>
            <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-2.5">
              <div className="text-caption text-ink-tertiary">加权 Token</div>
              <div className="text-heading font-semibold text-ink tabular-nums mt-0.5">
                {formatCompactTokenCount(analytics.total_weighted_tokens)} wt
              </div>
            </div>
            <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-2.5">
              <div className="text-caption text-ink-tertiary">对话轮次</div>
              <div className="text-heading font-semibold text-ink tabular-nums mt-0.5">
                {analytics.total_turns}
              </div>
            </div>
            <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-2.5">
              <div className="text-caption text-ink-tertiary">模型调用步数</div>
              <div className="text-heading font-semibold text-ink tabular-nums mt-0.5">
                {analytics.total_steps}
              </div>
            </div>
          </div>

          {analytics.pool_limit !== undefined && analytics.pool_limit > 0 && analytics.pool_mode && (
            <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-2.5">
              <ZwQuotaBar
                label={`共享总池实时占用（规则周期：${formatQuotaPeriodLabel(analytics.pool_period ?? analytics.pool?.period)}）`}
                used={Number((analytics.pool_used ?? 0).toFixed(analytics.pool_mode === 'cost' ? 4 : 0))}
                limit={analytics.pool_limit}
                unit={
                  analytics.pool_mode === 'cost'
                    ? (analytics.pool_currency ?? analytics.cost_currency)
                    : analytics.pool_mode === 'weighted_tokens'
                      ? 'wt'
                      : analytics.pool_mode === 'turns'
                        ? '轮'
                        : ''
                }
              />
            </div>
          )}

          {analytics.users.length === 0 ? (
            <EmptyState title="该周期暂无用量记录" hint="成员通过此供应商发起对话后将在此统计分用户消耗明细" />
          ) : (
            <DataTable<NormalizedShareUsageUser>
              rowKey="user_id"
              size="small"
              pagination={false}
              loading={loading}
              tableLayout="fixed"
              scroll={{ x: 820 }}
              data={analytics.users}
              columns={columns}
            />
          )}
        </>
      ) : null}
    </div>
  )
}
