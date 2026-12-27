import { Progress as ProgressPrimitive } from '@animate-ui/react/primitives/base-ui/progress'

import { cn } from '@/lib/cn'

export interface ProgressProps extends Omit<ProgressPrimitive.Root.Props, 'value'> {
  /** 0–100，对应 antd percent */
  percent?: number
  /** 对应 antd status；默认随 percent 为交互色 */
  status?: 'normal' | 'success' | 'exception'
  showInfo?: boolean
}

const BAR: Record<NonNullable<ProgressProps['status']>, string> = {
  normal: 'bg-[var(--cds-interact)]',
  success: 'bg-[var(--cds-success)]',
  exception: 'bg-[var(--cds-error)]',
}

/** 替代 antd Progress（line）。基于 Animate UI Base UI v2（内建 spring 宽度过渡与 ReducedMotionConfig）。 */
function Progress({ className, percent = 0, status = 'normal', showInfo = false, ...props }: ProgressProps) {
  const value = Math.min(100, Math.max(0, percent))
  return (
    <ProgressPrimitive.Root data-slot="progress" value={value} className={cn('flex items-center gap-2', className)} {...props}>
      <ProgressPrimitive.Track data-slot="progress-track" className="relative h-[var(--cds-h-track)] flex-1 overflow-hidden rounded-full bg-[var(--cds-surface-3)]">
        <ProgressPrimitive.Indicator
          data-slot="progress-indicator"
          className={cn('h-full rounded-full', BAR[status])}
        />
      </ProgressPrimitive.Track>
      {showInfo ? <span className="w-10 text-right text-footnote tabular-nums text-[var(--cds-text-secondary)]">{Math.round(value)}%</span> : null}
    </ProgressPrimitive.Root>
  )
}

export { Progress }
