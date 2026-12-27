import type { HTMLAttributes, ReactNode } from 'react'
import { cva, type VariantProps } from 'class-variance-authority'
import { AlertTriangle, CheckCircle2, Info, OctagonAlert, X } from 'lucide-react'

import { cn } from '@/lib/cn'

/** 替代 antd Alert（DESIGN.md mapping §5）：type → tone；showIcon、closable、description、banner、action。 */
// eslint-disable-next-line react-refresh/only-export-components
export const alertVariants = cva('relative flex w-full items-start gap-2 px-3 py-2 text-body', {
  variants: {
    tone: {
      info: 'bg-[var(--cds-tint-info)] text-foreground [&>[data-slot=alert-icon]]:text-[var(--cds-info)]',
      success: 'bg-[var(--cds-tint-success)] text-foreground [&>[data-slot=alert-icon]]:text-[var(--cds-success)]',
      warning: 'bg-[var(--cds-tint-warning)] text-foreground [&>[data-slot=alert-icon]]:text-[var(--cds-warning)]',
      error: 'bg-[var(--cds-tint-error)] text-foreground [&>[data-slot=alert-icon]]:text-[var(--cds-error)]',
    },
    banner: { true: 'rounded-none', false: 'rounded-cds' },
  },
  defaultVariants: { tone: 'info', banner: false },
})

const ICONS = { info: Info, success: CheckCircle2, warning: AlertTriangle, error: OctagonAlert } as const

export interface AlertProps extends Omit<HTMLAttributes<HTMLDivElement>, 'title'>, VariantProps<typeof alertVariants> {
  title?: ReactNode
  description?: ReactNode
  showIcon?: boolean
  action?: ReactNode
  onClose?: () => void
}

function Alert({ className, tone = 'info', banner, title, description, showIcon, action, onClose, children, ...props }: AlertProps) {
  const Icon = ICONS[tone ?? 'info']
  return (
    <div role={tone === 'error' || tone === 'warning' ? 'alert' : 'status'} data-slot="alert" data-tone={tone} className={cn(alertVariants({ tone, banner }), className)} {...props}>
      {showIcon ? <Icon data-slot="alert-icon" className="mt-0.5 size-4 shrink-0" aria-hidden="true" /> : null}
      <div className="min-w-0 flex-1">
        {title ? <div data-slot="alert-title" className="font-medium">{title}</div> : null}
        {description ? <div data-slot="alert-description" className="text-[var(--cds-text-secondary)]">{description}</div> : null}
        {children}
      </div>
      {action ? <div className="shrink-0">{action}</div> : null}
      {onClose ? (
        <button type="button" data-slot="alert-close" aria-label="关闭" onClick={onClose} className="shrink-0 text-[var(--cds-text-tertiary)] transition-colors hover:text-foreground">
          <X className="size-4" />
        </button>
      ) : null}
    </div>
  )
}

export { Alert }
