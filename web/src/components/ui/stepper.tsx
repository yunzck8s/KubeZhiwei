import type { HTMLAttributes, ReactNode } from 'react'
import { Check } from 'lucide-react'

import { cn } from '@/lib/cn'

export interface StepItem {
  key?: string
  title: ReactNode
  description?: ReactNode
  /** 覆盖按 current 推断的状态（antd status） */
  status?: 'wait' | 'process' | 'finish' | 'error'
}

export interface StepperProps extends HTMLAttributes<HTMLOListElement> {
  items: StepItem[]
  /** 当前步骤下标（antd current） */
  current?: number
  direction?: 'horizontal' | 'vertical'
}

const DOT: Record<NonNullable<StepItem['status']>, string> = {
  wait: 'bg-[var(--cds-surface-3)] text-[var(--cds-text-muted)]',
  process: 'bg-[var(--cds-cta-bg)] text-[var(--cds-cta-text)]',
  finish: 'bg-[var(--cds-tint-success)] text-[var(--cds-success)]',
  error: 'bg-[var(--cds-tint-error)] text-[var(--cds-error)]',
}

/** 替代 antd Steps（自研，无对应 shadcn 原语）。 */
function Stepper({ items, current = 0, direction = 'horizontal', className, ...props }: StepperProps) {
  return (
    <ol
      data-slot="stepper"
      className={cn('m-0 flex list-none gap-3 p-0', direction === 'vertical' ? 'flex-col' : 'flex-row items-start', className)}
      {...props}
    >
      {items.map((it, i) => {
        const status = it.status ?? (i < current ? 'finish' : i === current ? 'process' : 'wait')
        return (
          <li key={it.key ?? i} data-status={status} aria-current={status === 'process' ? 'step' : undefined} className="flex min-w-0 flex-1 items-start gap-2">
            <span className={cn('inline-flex size-6 shrink-0 items-center justify-center rounded-full text-footnote font-semibold tabular-nums', DOT[status])}>
              {status === 'finish' ? <Check className="size-3.5" /> : i + 1}
            </span>
            <span className="min-w-0">
              <span className={cn('block text-body font-medium', status === 'wait' ? 'text-[var(--cds-text-tertiary)]' : 'text-foreground')}>{it.title}</span>
              {it.description ? <span className="block text-footnote text-[var(--cds-text-tertiary)]">{it.description}</span> : null}
            </span>
          </li>
        )
      })}
    </ol>
  )
}

export { Stepper }
