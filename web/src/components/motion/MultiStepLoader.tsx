import { AnimatePresence, motion, useReducedMotion } from 'motion/react'
import { CheckCircle2, Circle, Loader2, XCircle } from 'lucide-react'
import { cn } from '@/lib/cn'
import { EASE_OUT_APPLE, SPRING_PANEL } from '@/lib/motion'

export interface MultiStepLoaderItem {
  id?: string
  label: string
  detail?: string
  status?: 'pending' | 'active' | 'done' | 'error'
}

export interface MultiStepLoaderProps {
  loading: boolean
  steps: (string | MultiStepLoaderItem)[]
  currentStep?: number
  title?: string
  className?: string
  /** Render inline inside a card/modal rather than floating overlay. */
  inline?: boolean
}

/**
 * Free Aceternity `multi-step-loader` rewritten with `lucide-react` & `--cds-*` tokens.
 * Used for Helm install/upgrade, Release cutover, Backup, and Node Drain step feedback.
 * Layered at `z-40` when overlaid (strictly below `Dialog z-[1000]`).
 */
export function MultiStepLoader({
  loading,
  steps,
  currentStep = 0,
  title = '正在执行操作',
  className,
  inline = false,
}: MultiStepLoaderProps) {
  const reduce = Boolean(useReducedMotion())

  const normalized: MultiStepLoaderItem[] = steps.map((step, idx) => {
    if (typeof step !== 'string') {
      return {
        ...step,
        status: step.status ?? (idx < currentStep ? 'done' : idx === currentStep ? 'active' : 'pending'),
      }
    }
    return {
      id: `${idx}-${step}`,
      label: step,
      status: idx < currentStep ? 'done' : idx === currentStep ? 'active' : 'pending',
    }
  })

  const content = (
    <motion.div
      initial={reduce ? { opacity: 0 } : { opacity: 0, scale: 0.97, y: 6 }}
      animate={reduce ? { opacity: 1 } : { opacity: 1, scale: 1, y: 0 }}
      exit={reduce ? { opacity: 0 } : { opacity: 0, scale: 0.98, y: 4 }}
      transition={reduce ? { duration: 0 } : SPRING_PANEL}
      role="status"
      aria-live="polite"
      className={cn(
        'w-full max-w-[380px] rounded-bento bg-[var(--cds-surface-popover)] p-4 shadow-[var(--cds-shadow-popover)]',
        inline && 'max-w-none bg-[var(--cds-surface-3)] shadow-none',
        className,
      )}
    >
      <div className="mb-3 flex items-center justify-between gap-2">
        <span className="text-footnote font-semibold text-[var(--cds-text-primary)]">{title}</span>
        <span className="text-caption tabular-nums text-[var(--cds-text-muted)]">
          {Math.min(normalized.filter((s) => s.status === 'done').length, normalized.length)}/{normalized.length}
        </span>
      </div>

      <ol className="m-0 flex list-none flex-col gap-2 p-0">
        {normalized.map((item, idx) => {
          const isDone = item.status === 'done'
          const isActive = item.status === 'active'
          const isError = item.status === 'error'
          return (
            <motion.li
              key={item.id ?? `${idx}-${item.label}`}
              initial={reduce ? false : { opacity: 0.4, x: -4 }}
              animate={{ opacity: isDone || isActive || isError ? 1 : 0.48, x: 0 }}
              transition={reduce ? { duration: 0 } : { duration: 0.2, ease: EASE_OUT_APPLE }}
              className="flex items-start gap-2.5"
            >
              <span className="mt-0.5 shrink-0">
                {isDone ? (
                  <CheckCircle2 size={15} className="text-[var(--cds-success)]" aria-hidden="true" />
                ) : isError ? (
                  <XCircle size={15} className="text-[var(--cds-error)]" aria-hidden="true" />
                ) : isActive ? (
                  <Loader2 size={15} className="animate-spin text-[var(--cds-interact)] motion-reduce:animate-none" aria-hidden="true" />
                ) : (
                  <Circle size={15} className="text-[var(--cds-text-muted)]" aria-hidden="true" />
                )}
              </span>
              <div className="min-w-0 flex-1">
                <div
                  className={cn(
                    'text-footnote leading-snug',
                    isActive
                      ? 'font-medium text-[var(--cds-text-primary)]'
                      : isDone
                        ? 'text-[var(--cds-text-secondary)]'
                        : isError
                          ? 'font-medium text-[var(--cds-error)]'
                          : 'text-[var(--cds-text-muted)]',
                  )}
                >
                  {item.label}
                </div>
                {item.detail && (
                  <div className="mt-0.5 truncate text-caption text-[var(--cds-text-tertiary)]">
                    {item.detail}
                  </div>
                )}
              </div>
            </motion.li>
          )
        })}
      </ol>
    </motion.div>
  )

  if (inline) {
    return (
      <AnimatePresence initial={false}>
        {loading && content}
      </AnimatePresence>
    )
  }

  return (
    <AnimatePresence>
      {loading && (
        <motion.div
          initial={{ opacity: 0 }}
          animate={{ opacity: 1 }}
          exit={{ opacity: 0 }}
          transition={reduce ? { duration: 0 } : { duration: 0.16 }}
          className="fixed inset-0 z-40 flex items-center justify-center bg-[color-mix(in_srgb,var(--cds-overlay)_42%,transparent)] p-4 backdrop-blur-[3px]"
        >
          {content}
        </motion.div>
      )}
    </AnimatePresence>
  )
}
