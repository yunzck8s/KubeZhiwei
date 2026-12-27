import type { ReactNode } from 'react'
import { useNavigate } from 'react-router-dom'
import { ArrowUpRight } from 'lucide-react'
import { ActivityRibbon } from '../../components/motion/ActivityRibbon'
import type { ActivityRibbonPoint } from '../../components/motion/ActivityRibbon'
import { BorderGlow } from '../../components/motion/BorderGlow'
import {
  MorphingDialog,
  MorphingDialogClose,
  MorphingDialogContent,
  MorphingDialogSubtitle,
  MorphingDialogTitle,
  MorphingDialogTrigger,
} from '../../components/motion/MorphingDialog'
import { SpotlightCard } from '../../components/motion/SpotlightCard'
import { CdsButton, RollingNumber, SkeletonSweep } from '../../components/ui'

export type TelemetryHonestState = 'ready' | 'pending' | 'stale' | 'unavailable' | 'zero'

export interface TelemetryMetricDetailRow {
  label: string
  value: ReactNode
}

export interface TelemetryMetricTileProps {
  label: string
  icon: ReactNode
  iconColorClass?: string
  value: number | string
  valueColorClass?: string
  sub?: ReactNode
  foot?: ReactNode
  state?: TelemetryHonestState
  highlight?: boolean
  sparkline?: readonly (number | ActivityRibbonPoint | null)[]
  sparklineUnit?: string
  /** Target route for full list view inside the drill-down MorphingDialog. */
  to: string
  /** Optional breakdown rows displayed inside MorphingDialog. */
  detailRows?: readonly TelemetryMetricDetailRow[]
  detailSummary?: string
}

const STATE_BADGE: Partial<Record<TelemetryHonestState, { label: string; className: string }>> = {
  pending: { label: '采集待就绪', className: 'bg-[var(--cds-surface-3)] text-[var(--cds-text-muted)]' },
  stale: { label: '陈旧', className: 'bg-[var(--cds-tint-warning)] text-[var(--cds-warning)]' },
  unavailable: { label: '不可用', className: 'bg-[var(--cds-tint-error)] text-[var(--cds-error)]' },
  zero: { label: '0', className: 'bg-[var(--cds-surface-3)] text-[var(--cds-text-muted)]' },
}

export function TelemetryMetricTile({
  label,
  icon,
  iconColorClass = 'text-[var(--cds-text-secondary)]',
  value,
  valueColorClass = 'text-[var(--cds-text-primary)]',
  sub,
  foot,
  state = 'ready',
  highlight = false,
  sparkline,
  sparklineUnit = '%',
  to,
  detailRows = [],
  detailSummary,
}: TelemetryMetricTileProps) {
  const navigate = useNavigate()
  const loading = state === 'pending'
  const missing = loading || state === 'unavailable'
  const badge = state !== 'ready' && state !== 'zero' ? STATE_BADGE[state] : undefined
  const isNumeric = typeof value === 'number' && Number.isFinite(value)

  const tileBody = (
    <div className="flex h-full flex-col justify-between gap-2.5 p-4 text-left">
      <div className="flex items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-2">
          <span className="inline-flex size-6 shrink-0 items-center justify-center rounded-[8px] bg-[var(--cds-surface-3)]">
            <span className={iconColorClass}>{icon}</span>
          </span>
          <span className="truncate text-footnote font-medium text-[var(--cds-text-secondary)]">
            {label}
          </span>
        </div>
        {badge ? (
          <span className={`shrink-0 rounded-full px-1.5 py-0.5 text-caption font-medium ${badge.className}`}>
            {badge.label}
          </span>
        ) : (
          <ArrowUpRight size={13} className="shrink-0 text-[var(--cds-text-muted)] opacity-70" aria-hidden="true" />
        )}
      </div>

      <div className="flex items-end justify-between gap-3">
        <div className="min-w-0">
          {loading ? (
            <SkeletonSweep width={68} height={28} radius={6} />
          ) : (
            <div className="flex items-baseline gap-1.5">
              <span className={`font-display-strong text-kpi tracking-[-0.03em] tabular-nums ${valueColorClass}`}>
                {missing ? '—' : isNumeric ? <RollingNumber value={value} /> : value}
              </span>
              {!missing && sub && <span className="truncate text-footnote text-[var(--cds-text-tertiary)]">{sub}</span>}
            </div>
          )}
        </div>
        {!missing && sparkline && sparkline.length > 0 && (
          <div className="w-[88px] shrink-0">
            <ActivityRibbon
              data={sparkline}
              height={28}
              unit={sparklineUnit}
              showReadout={false}
              ariaLabel={`${label} 趋势`}
            />
          </div>
        )}
      </div>

      {!missing && foot && (
        <div className="truncate text-caption text-[var(--cds-text-tertiary)] tabular-nums">
          {foot}
        </div>
      )}
    </div>
  )

  const wrapped = highlight ? (
    <BorderGlow ambient glowColor="var(--cds-error)" className="h-full transition-transform duration-150 ease-[var(--ease-out)] hover:-translate-y-[1px]">
      {tileBody}
    </BorderGlow>
  ) : (
    <SpotlightCard className="h-full transition-transform duration-150 ease-[var(--ease-out)] hover:-translate-y-[1px]">
      {tileBody}
    </SpotlightCard>
  )

  return (
    <MorphingDialog>
      <MorphingDialogTrigger className="block h-full w-full rounded-bento border-0 bg-transparent p-0 text-left">
        {wrapped}
      </MorphingDialogTrigger>

      <MorphingDialogContent className="rounded-bento p-5">
        <MorphingDialogClose />
        <MorphingDialogTitle className="flex items-center gap-2 pr-8 text-heading font-semibold text-[var(--cds-text-primary)]">
          <span className={iconColorClass}>{icon}</span>
          <span>{label} 摘要</span>
        </MorphingDialogTitle>
        <MorphingDialogSubtitle className="mt-1 text-footnote text-[var(--cds-text-tertiary)]">
          {detailSummary ?? `当前 ${label} 实时状态概览，点击下方按钮进入完整管理列表。`}
        </MorphingDialogSubtitle>

        <div className="mt-4 flex items-baseline gap-2 rounded-[10px] bg-[var(--cds-surface-3)] px-4 py-3">
          <span className={`font-display-strong text-hero tabular-nums ${valueColorClass}`}>
            {missing ? '—' : isNumeric ? <RollingNumber value={value} /> : value}
          </span>
          {!missing && sub && <span className="text-footnote text-[var(--cds-text-secondary)]">{sub}</span>}
          {badge && (
            <span className={`ml-auto rounded-full px-2 py-0.5 text-caption font-medium ${badge.className}`}>
              {badge.label}
            </span>
          )}
        </div>

        {!missing && sparkline && sparkline.length > 0 && (
          <div className="mt-3 rounded-[10px] bg-[var(--cds-surface-3)] px-3.5 pb-2.5 pt-3">
            <div className="mb-1.5 text-caption text-[var(--cds-text-muted)]">最近采样趋势（可悬停查看点位）</div>
            <ActivityRibbon data={sparkline} height={54} unit={sparklineUnit} ariaLabel={`${label} 详情趋势`} />
          </div>
        )}

        {!missing && detailRows.length > 0 && (
          <div className="mt-3 flex flex-col divide-y divide-[var(--cds-border-subtle)] rounded-[10px] bg-[var(--cds-surface-3)] px-3.5">
            {detailRows.map((row) => (
              <div key={row.label} className="flex items-center justify-between gap-4 py-2.5 text-footnote">
                <span className="text-[var(--cds-text-tertiary)]">{row.label}</span>
                <span className="font-mono font-medium text-[var(--cds-text-primary)] tabular-nums">
                  {row.value}
                </span>
              </div>
            ))}
          </div>
        )}

        <div className="mt-4 flex justify-end">
          <CdsButton variant="primary" size="sm" onClick={() => navigate(to)}>
            <span>前往 {label}</span>
            <ArrowUpRight size={13} aria-hidden="true" />
          </CdsButton>
        </div>
      </MorphingDialogContent>
    </MorphingDialog>
  )
}
