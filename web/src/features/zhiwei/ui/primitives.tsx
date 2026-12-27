import { forwardRef } from 'react'
import type { ButtonHTMLAttributes, HTMLAttributes, InputHTMLAttributes, ReactNode, TextareaHTMLAttributes } from 'react'
import { cva } from 'class-variance-authority'
import type { VariantProps } from 'class-variance-authority'
import { Streamdown } from 'streamdown'
import type { StreamdownProps } from 'streamdown'
import { AssistantRuntimeProvider } from '@assistant-ui/react'
import type { AssistantRuntime } from '@assistant-ui/react'
import { useReadonly } from '../../../components/ui/readonly-context'
import { cn } from '../../../lib/cn'

const buttonVariants = cva(
  [
    'inline-flex items-center justify-center gap-1.5 whitespace-nowrap font-medium border-0',
    'transition-[background-color,box-shadow,color,transform] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none',
    'select-none cursor-pointer disabled:pointer-events-none disabled:opacity-[0.48]',
    'not-disabled:active:scale-[0.985] motion-reduce:active:scale-100',
  ].join(' '),
  {
    variants: {
      variant: {
        primary:
          'bg-[var(--cds-cta-bg)] text-[var(--cds-cta-text)] shadow-cta hover:bg-[var(--cds-cta-hover)] hover:shadow-cta-hover',
        brand:
          'bg-[var(--cds-cta-brand-bg)] text-[var(--cds-on-dark)] hover:bg-[var(--cds-cta-brand-hover)] active:bg-[var(--cds-cta-brand-active)]',
        tinted:
          'bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)] shadow-[inset_0_0_0_1px_color-mix(in_srgb,var(--cds-interact)_28%,transparent)] hover:bg-[color-mix(in_srgb,var(--cds-interact)_20%,transparent)]',
        secondary:
          'bg-[var(--cds-fill-secondary)] text-[var(--cds-text-primary)] hover:bg-[var(--cds-fill-secondary-hover)]',
        outline:
          'bg-[var(--cds-surface-2)] text-[var(--cds-text-primary)] shadow-[inset_0_0_0_1px_var(--cds-border-strong)] hover:bg-[var(--cds-fill-ghost-hover)]',
        ghost:
          'bg-transparent text-[var(--cds-text-secondary)] hover:bg-[var(--cds-fill-ghost-hover)] hover:text-[var(--cds-text-primary)]',
        danger:
          'bg-[var(--cds-tint-error)] text-[var(--cds-error)] hover:bg-[color-mix(in_srgb,var(--cds-error)_22%,transparent)]',
      },
      size: {
        xxs: 'h-[var(--cds-h-control-xxs)] px-2 text-caption rounded-cds-sm',
        xs: 'h-[var(--cds-h-control--xs)] px-2.5 text-footnote rounded-cds-sm',
        sm: 'h-[var(--cds-h-control--sm)] px-3 text-footnote rounded-[var(--cds-radius)]',
        md: 'h-[var(--cds-h-control)] px-3.5 text-body rounded-[var(--cds-radius)]',
        lg: 'h-[var(--cds-h-control--lg)] px-4 text-prose rounded-[var(--cds-panel-radius)]',
        icon: 'h-[var(--cds-h-control--sm)] w-[var(--cds-h-control--sm)] p-0 text-body rounded-[var(--cds-radius)]',
      },
    },
    defaultVariants: {
      variant: 'secondary',
      size: 'md',
    },
  },
)

export interface ZwButtonProps
  extends ButtonHTMLAttributes<HTMLButtonElement>,
    VariantProps<typeof buttonVariants> {
  loading?: boolean
}

export const ZwButton = forwardRef<HTMLButtonElement, ZwButtonProps>(function ZwButton(
  { className, variant, size, type = 'button', disabled, loading, children, ...props },
  ref,
) {
  const readonly = useReadonly()
  return (
    <button
      ref={ref}
      type={type}
      disabled={Boolean(disabled || loading || readonly)}
      className={cn(buttonVariants({ variant, size }), className)}
      {...props}
    >
      {children}
    </button>
  )
})

const badgeVariants = cva(
  'inline-flex items-center gap-1 rounded-cds-sm px-2 py-0.5 text-caption font-medium tabular-nums whitespace-nowrap',
  {
    variants: {
      tone: {
        neutral: 'bg-[var(--cds-surface-3)] text-[var(--cds-text-secondary)]',
        interact: 'bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)]',
        success: 'bg-[var(--cds-tint-success)] text-[var(--cds-success)]',
        warning: 'bg-[var(--cds-tint-warning)] text-[var(--cds-warning)]',
        high: 'bg-[var(--cds-tint-high)] text-[var(--cds-high)]',
        error: 'bg-[var(--cds-tint-error)] text-[var(--cds-error)]',
        info: 'bg-[var(--cds-tint-info)] text-[var(--cds-info)]',
      },
    },
    defaultVariants: {
      tone: 'neutral',
    },
  },
)

export interface ZwBadgeProps
  extends HTMLAttributes<HTMLSpanElement>,
    VariantProps<typeof badgeVariants> {}

export function ZwBadge({ className, tone, ...props }: ZwBadgeProps) {
  return <span className={cn(badgeVariants({ tone }), className)} {...props} />
}

export interface ZwCardProps extends HTMLAttributes<HTMLDivElement> {
  interactive?: boolean
  surface?: 'surface-2' | 'surface-3'
}

export const ZwCard = forwardRef<HTMLDivElement, ZwCardProps>(function ZwCard(
  { className, interactive = false, surface = 'surface-2', ...props },
  ref,
) {
  return (
    <div
      ref={ref}
      data-cds="Card"
      className={cn(
        'rounded-cds-card shadow-panel',
        surface === 'surface-3' ? 'bg-[var(--cds-surface-3)]' : 'bg-[var(--cds-surface-2)]',
        interactive && 'cds-card-interactive cursor-pointer',
        className,
      )}
      {...props}
    />
  )
})

export function ZwCardHeader({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return <div className={cn('flex items-center justify-between gap-3 px-4 pt-3.5 pb-2', className)} {...props} />
}

export function ZwCardTitle({ className, ...props }: HTMLAttributes<HTMLHeadingElement>) {
  return (
    <h3
      className={cn('m-0 text-heading font-semibold tracking-[-0.01em] text-[var(--cds-text-primary)]', className)}
      {...props}
    />
  )
}

export function ZwCardDescription({ className, ...props }: HTMLAttributes<HTMLParagraphElement>) {
  return <p className={cn('m-0 text-footnote text-[var(--cds-text-tertiary)]', className)} {...props} />
}

export function ZwCardContent({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return <div className={cn('px-4 pb-4', className)} {...props} />
}

export const ZwInput = forwardRef<HTMLInputElement, InputHTMLAttributes<HTMLInputElement>>(function ZwInput(
  { className, disabled, ...props },
  ref,
) {
  const readonly = useReadonly()
  return (
    <input
      ref={ref}
      data-slot="input"
      data-cds-bare-input=""
      disabled={Boolean(disabled || readonly)}
      className={cn(
        'w-full h-[var(--cds-h-control)] px-3 rounded-[var(--cds-radius)] text-body',
        'bg-[var(--cds-surface-3)] text-[var(--cds-text-primary)] placeholder:text-[var(--cds-text-muted)]',
        'border border-[var(--cds-input-border)] outline-none transition-[background-color,border-color] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none',
        'hover:bg-[var(--cds-surface-4)] hover:border-[var(--cds-border-strong)]',
        'focus:bg-[var(--cds-surface-2)] focus:border-[var(--cds-interact)]',
        'disabled:bg-[var(--cds-surface-4)] disabled:opacity-[0.48] disabled:cursor-not-allowed',
        className,
      )}
      {...props}
    />
  )
})

export const ZwTextarea = forwardRef<HTMLTextAreaElement, TextareaHTMLAttributes<HTMLTextAreaElement>>(
  function ZwTextarea({ className, disabled, ...props }, ref) {
    const readonly = useReadonly()
    return (
      <textarea
        ref={ref}
        data-slot="textarea"
        data-cds-bare-input=""
        disabled={Boolean(disabled || readonly)}
        className={cn(
          'w-full px-3 py-2 rounded-[var(--cds-radius)] text-body',
          'bg-[var(--cds-surface-3)] text-[var(--cds-text-primary)] placeholder:text-[var(--cds-text-muted)]',
          'border border-[var(--cds-input-border)] outline-none transition-[background-color,border-color] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none',
          'hover:bg-[var(--cds-surface-4)] hover:border-[var(--cds-border-strong)]',
          'focus:bg-[var(--cds-surface-2)] focus:border-[var(--cds-interact)]',
          'disabled:bg-[var(--cds-surface-4)] disabled:opacity-[0.48] disabled:cursor-not-allowed',
          className,
        )}
        {...props}
      />
    )
  },
)

export function ZwSeparator({
  orientation = 'horizontal',
  className,
}: {
  orientation?: 'horizontal' | 'vertical'
  className?: string
}) {
  return (
    <div
      role="separator"
      aria-orientation={orientation}
      className={cn(
        'shrink-0 bg-[var(--cds-border-subtle)]',
        orientation === 'horizontal' ? 'h-px w-full' : 'w-px self-stretch',
        className,
      )}
    />
  )
}

export function ZwSkeleton({ className }: { className?: string }) {
  return (
    <div
      aria-hidden="true"
      className={cn('cds-skeleton-shimmer rounded-cds-sm', className)}
    />
  )
}

export interface ZwQuotaBarProps {
  label: string
  used: number
  limit: number
  unit?: string
  extra?: ReactNode
  className?: string
}

export function ZwQuotaBar({ label, used, limit, unit = '', extra, className }: ZwQuotaBarProps) {
  const safeLimit = limit > 0 ? limit : 0
  const pct = safeLimit > 0 ? Math.min(100, Math.max(0, (used / safeLimit) * 100)) : 0
  const barColor =
    pct >= 95
      ? 'bg-[var(--cds-error)]'
      : pct >= 80
        ? 'bg-[var(--cds-warning)]'
        : 'bg-[var(--cds-interact)]'

  return (
    <div className={cn('flex flex-col gap-1', className)}>
      <div className="flex items-center justify-between gap-2 text-footnote">
        <span className="text-[var(--cds-text-secondary)] truncate">{label}</span>
        <span className="tabular-nums text-[var(--cds-text-tertiary)] shrink-0">
          {used}
          {safeLimit > 0 ? ` / ${safeLimit}` : ''}
          {unit ? ` ${unit}` : ''}
          {extra ? <span className="ml-1.5">{extra}</span> : null}
        </span>
      </div>
      {safeLimit > 0 && (
        <div className="h-[var(--cds-h-track)] w-full overflow-hidden rounded-full bg-[var(--cds-alpha-2)]">
          <div
            className={cn('h-full rounded-full transition-[width] duration-200', barColor)}
            style={{ width: `${pct.toFixed(1)}%` }}
          />
        </div>
      )}
    </div>
  )
}

export function ZwStreamMarkdown({
  className,
  ...props
}: StreamdownProps & { className?: string }) {
  return (
    <div className={cn('md text-prose text-[var(--cds-text-secondary)]', className)}>
      <Streamdown {...props} />
    </div>
  )
}

export function ZwAssistantProvider({
  runtime,
  children,
}: {
  runtime: AssistantRuntime
  children: ReactNode
}) {
  return <AssistantRuntimeProvider runtime={runtime}>{children}</AssistantRuntimeProvider>
}

export {
  ZwButton as Button,
  ZwBadge as Badge,
  ZwCard as Card,
  ZwCardHeader as CardHeader,
  ZwCardTitle as CardTitle,
  ZwCardDescription as CardDescription,
  ZwCardContent as CardContent,
  ZwInput as Input,
  ZwTextarea as Textarea,
  ZwSeparator as Separator,
  ZwSkeleton as Skeleton,
}
