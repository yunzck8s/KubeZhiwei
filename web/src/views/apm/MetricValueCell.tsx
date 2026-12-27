import type { CorootMetricCell } from '../../api/coroot'
import { Dot, Mono } from '../../components/ui'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { cn } from '@/lib/cn'
import { corootStatusColor, corootStatusDotKind } from './apmStatus'

/** 应用全景列表里的一格指标：主值 + 状态点，可带次值，整格可点（鼠标快捷方式，键盘入口是行菜单与名称）。 */
export function MetricValueCell({
  cell,
  secondaryCell,
  tooltip,
  onClick,
}: {
  cell: CorootMetricCell
  secondaryCell?: CorootMetricCell
  tooltip?: string
  onClick?: () => void
}) {
  const val = (cell.value || '').trim()
  const isEmpty = !val || val === '—' || val === '-'
  const isAlert = cell.status === 'critical' || cell.status === 'warning'
  const secVal = (secondaryCell?.value || '').trim()
  const hasSec = Boolean(secVal && secVal !== '—' && secVal !== '-')

  const node = (
    <div
      onClick={onClick}
      className={cn('inline-flex flex-col items-end gap-px rounded-cds-xs px-1 py-0.5', onClick && 'cursor-pointer')}
    >
      <div className="flex items-center justify-end gap-[5px]">
        {!isEmpty && cell.status !== 'unknown' && <Dot kind={corootStatusDotKind(cell.status)} />}
        <Mono
          style={{
            fontSize: 'var(--cds-font-size-footnote)',
            fontWeight: isAlert ? 'var(--cds-wght-semibold)' : undefined,
            color: isEmpty
              ? 'var(--cds-text-muted)'
              : isAlert
                ? corootStatusColor(cell.status)
                : 'var(--cds-text-primary)',
          }}
        >
          {isEmpty ? '—' : val}
        </Mono>
      </div>
      {hasSec && <Mono style={{ fontSize: 'var(--cds-font-size-caption)', color: 'var(--cds-text-tertiary)' }}>{secVal}</Mono>}
    </div>
  )

  return tooltip ? <SimpleTooltip title={tooltip}>{node}</SimpleTooltip> : node
}
