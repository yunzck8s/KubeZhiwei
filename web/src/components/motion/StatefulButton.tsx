import { useEffect, useState, type ButtonHTMLAttributes, type MouseEvent, type ReactNode } from 'react'
import { AnimatePresence, motion, useReducedMotion } from 'motion/react'
import { Check, Loader2, X } from 'lucide-react'
import { cn } from '@/lib/cn'
import { SPRING_TACTILE } from '@/lib/motion'
import { useReadonly } from '@/components/ui/readonly-context'

export type StatefulButtonState = 'idle' | 'loading' | 'success' | 'error'

export interface StatefulButtonProps extends Omit<ButtonHTMLAttributes<HTMLButtonElement>, 'onClick'> {
  children: ReactNode
  icon?: ReactNode
  loadingLabel?: ReactNode
  successLabel?: ReactNode
  errorLabel?: ReactNode
  /** External controlled state (overrides internal promise tracking). */
  state?: StatefulButtonState
  /** Async handler that automatically drives idle → loading → success/error transitions. */
  onClick?: (e: MouseEvent<HTMLButtonElement>) => void | Promise<unknown>
  /** Optional error callback when async `onClick` rejects. */
  onError?: (err: unknown) => void
  variant?: 'primary' | 'secondary' | 'brand' | 'danger' | 'tinted'
  size?: 'xs' | 'sm' | 'md'
  /** Duration in ms before success/error reverts to idle. Defaults to 1600ms. */
  resetDelayMs?: number
}

const VARIANT_CLASSES: Record<NonNullable<StatefulButtonProps['variant']>, string> = {
  primary: 'bg-[var(--cds-cta-bg)] text-[var(--cds-cta-text)] shadow-[var(--cds-cta-shadow)] hover:bg-[var(--cds-cta-hover)]',
  brand: 'bg-[var(--cds-cta-brand-bg)] text-[var(--cds-on-dark)] hover:opacity-92',
  danger: 'bg-[var(--cds-tint-error)] text-[var(--cds-error)] hover:bg-[color-mix(in_srgb,var(--cds-error)_22%,transparent)]',
  tinted: 'bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)] hover:bg-[color-mix(in_srgb,var(--cds-interact)_22%,transparent)]',
  secondary: 'bg-[var(--cds-surface-3)] text-[var(--cds-text-primary)] shadow-[var(--cds-panel-shadow)] hover:bg-[var(--cds-surface-4)]',
}

const SIZE_CLASSES: Record<NonNullable<StatefulButtonProps['size']>, string> = {
  xs: 'h-[var(--cds-h-control--xs)] px-2 text-caption',
  sm: 'h-[var(--cds-h-control--sm)] px-2.5 text-footnote',
  md: 'h-[var(--cds-h-control)] px-3.5 text-body',
}

/**
 * Free Aceternity `stateful-button` rewritten with `lucide-react` & `--cds-*` tokens.
 * Respects `ReadonlyContext` fail-closed (never accepts `ignoreReadonly`).
 */
export function StatefulButton({
  children,
  icon,
  loadingLabel,
  successLabel = '已完成',
  errorLabel = '执行失败',
  state: controlledState,
  onClick,
  onError,
  variant = 'primary',
  size = 'sm',
  resetDelayMs = 1600,
  disabled,
  className,
  type = 'button',
  ...props
}: StatefulButtonProps) {
  const readonly = useReadonly()
  const reduce = Boolean(useReducedMotion())
  const [innerState, setInnerState] = useState<StatefulButtonState>('idle')
  const state = controlledState ?? innerState
  const isLocked = Boolean(readonly || disabled || state === 'loading')

  useEffect(() => {
    if (controlledState !== undefined) return
    if (innerState !== 'success' && innerState !== 'error') return
    const timer = window.setTimeout(() => setInnerState('idle'), resetDelayMs)
    return () => window.clearTimeout(timer)
  }, [controlledState, innerState, resetDelayMs])

  const handleClick = async (e: MouseEvent<HTMLButtonElement>) => {
    if (isLocked || !onClick) return
    try {
      const result = onClick(e)
      if (result && typeof (result as Promise<unknown>).then === 'function') {
        if (controlledState === undefined) setInnerState('loading')
        await result
        if (controlledState === undefined) setInnerState('success')
      }
    } catch (err) {
      onError?.(err)
      if (controlledState === undefined) setInnerState('error')
      else throw err
    }
  }

  return (
    <motion.button
      type={type}
      whileTap={isLocked || reduce ? undefined : { scale: 0.97 }}
      transition={reduce ? { duration: 0 } : SPRING_TACTILE}
      disabled={isLocked}
      onClick={handleClick}
      data-state={state}
      className={cn(
        'inline-flex shrink-0 items-center justify-center gap-1.5 overflow-hidden rounded-cds font-medium whitespace-nowrap outline-none transition-colors duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] focus-visible:ring-2 focus-visible:ring-[var(--cds-interact)] disabled:cursor-not-allowed disabled:opacity-48',
        VARIANT_CLASSES[variant],
        SIZE_CLASSES[size],
        state === 'success' && 'bg-[var(--cds-tint-success)] text-[var(--cds-success)] shadow-none',
        state === 'error' && 'bg-[var(--cds-tint-error)] text-[var(--cds-error)] shadow-none',
        className,
      )}
      {...(props as Omit<React.ComponentProps<typeof motion.button>, 'children'>)}
    >
      <AnimatePresence mode="popLayout" initial={false}>
        <motion.span
          key={state}
          initial={reduce ? { opacity: 0 } : { opacity: 0, y: 6 }}
          animate={{ opacity: 1, y: 0 }}
          exit={reduce ? { opacity: 0 } : { opacity: 0, y: -6 }}
          transition={reduce ? { duration: 0 } : { duration: 0.14 }}
          className="inline-flex items-center gap-1.5"
        >
          {state === 'loading' ? (
            <>
              <Loader2 size={13} className="animate-spin motion-reduce:animate-none" aria-hidden="true" />
              <span>{loadingLabel ?? children}</span>
            </>
          ) : state === 'success' ? (
            <>
              <Check size={13} strokeWidth={2.2} aria-hidden="true" />
              <span>{successLabel}</span>
            </>
          ) : state === 'error' ? (
            <>
              <X size={13} strokeWidth={2.2} aria-hidden="true" />
              <span>{errorLabel}</span>
            </>
          ) : (
            <>
              {icon}
              <span>{children}</span>
            </>
          )}
        </motion.span>
      </AnimatePresence>
    </motion.button>
  )
}
