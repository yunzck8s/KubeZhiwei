import { useCallback, useId, useState, type ReactNode } from 'react'
import { LayoutGroup, motion, useReducedMotion } from 'motion/react'
import { Check, ChevronRight } from 'lucide-react'
import { cn } from '@/lib/cn'
import { SPRING_NAV, SPRING_PANEL } from '@/lib/motion'
import { TransitionPanel } from './TransitionPanel'

/**
 * Pure React controllable-state hook replacing `@radix-ui/react-use-controllable-state`.
 */
function useControllableValue<T>(
  prop: T | undefined,
  defaultProp: T,
  onChange?: (value: T) => void,
): [T, (next: T) => void] {
  const [uncontrolled, setUncontrolled] = useState<T>(defaultProp)
  const isControlled = prop !== undefined
  const value = isControlled ? prop : uncontrolled

  const setValue = useCallback(
    (next: T) => {
      if (!isControlled) setUncontrolled(next)
      onChange?.(next)
    },
    [isControlled, onChange],
  )

  return [value, setValue]
}

export interface WizardExpandableStep {
  id: string
  title: ReactNode
  description?: ReactNode
  badge?: ReactNode
  disabled?: boolean
}

export interface WizardExpandableProps {
  steps: WizardExpandableStep[]
  activeStep?: number
  defaultStep?: number
  onStepChange?: (stepIndex: number) => void
  /** Whether clicking completed/earlier steps jumps back directly. */
  allowJumpBack?: boolean
  /** Whether clicking any non-disabled step is allowed. */
  allowFreeJump?: boolean
  /** Compact inline mode for modal/drawer wizards. */
  compact?: boolean
  className?: string
  /** Optional expandable step summary or body slot rendered inside the active shell. */
  children?: ReactNode
  /** Optional footer actions slot. */
  footer?: ReactNode
}

/**
 * MIT Cult UI `wizard-expandable` rewritten with zero Radix deps (pure React controllable hook)
 * and KubeZhiwei CDS 4.0 surface tokens.
 */
export function WizardExpandable({
  steps,
  activeStep: activeStepProp,
  defaultStep = 0,
  onStepChange,
  allowJumpBack = true,
  allowFreeJump = false,
  compact = false,
  className,
  children,
  footer,
}: WizardExpandableProps) {
  const groupId = useId()
  const reduce = Boolean(useReducedMotion())
  const [currentStep, setCurrentStep] = useControllableValue<number>(
    activeStepProp,
    defaultStep,
    onStepChange,
  )

  const clamped = Math.max(0, Math.min(currentStep, Math.max(0, steps.length - 1)))
  const [track, setTrack] = useState<{ prev: number; dir: 1 | -1 }>({ prev: clamped, dir: 1 })
  let dir: 1 | -1 = track.dir
  if (track.prev !== clamped) {
    dir = clamped > track.prev ? 1 : -1
    setTrack({ prev: clamped, dir })
  }

  const canJumpTo = (idx: number, step: WizardExpandableStep) => {
    if (step.disabled || idx === clamped) return false
    if (allowFreeJump) return true
    if (allowJumpBack && idx < clamped) return true
    return false
  }

  return (
    <LayoutGroup id={`wizard-${groupId}`}>
      <div
        className={cn(
          'rounded-cds-lg bg-[var(--cds-surface-2)] shadow-[var(--cds-panel-shadow)]',
          compact ? 'p-3' : 'p-4',
          className,
        )}
      >
        <ol
          aria-label="向导步骤"
          className={cn(
            'm-0 flex list-none flex-wrap items-center gap-1.5 p-0',
            children ? (compact ? 'mb-3 pb-2.5' : 'mb-4 pb-3') : '',
            children && 'border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border-subtle)]',
          )}
        >
          {steps.map((step, idx) => {
            const isActive = idx === clamped
            const isDone = idx < clamped
            const interactive = canJumpTo(idx, step)
            return (
              <li key={step.id} className="flex min-w-0 items-center gap-1.5">
                <button
                  type="button"
                  disabled={!interactive && !isActive}
                  aria-current={isActive ? 'step' : undefined}
                  onClick={() => {
                    if (interactive) setCurrentStep(idx)
                  }}
                  className={cn(
                    'relative inline-flex min-w-0 items-center gap-2 rounded-cds px-2.5 py-1.5 text-left outline-none transition-colors duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)]',
                    interactive ? 'cursor-pointer hover:bg-[var(--cds-surface-3)]' : isActive ? 'cursor-default' : 'cursor-not-allowed opacity-60',
                  )}
                >
                  {isActive && (
                    <motion.span
                      layoutId={`wizard-active-${groupId}`}
                      transition={reduce ? { duration: 0 } : SPRING_NAV}
                      aria-hidden="true"
                      className="pointer-events-none absolute inset-0 rounded-cds bg-[var(--cds-surface-3)] shadow-[var(--cds-pill-active-shadow)]"
                    />
                  )}
                  <span
                    className={cn(
                      'relative z-[1] inline-flex size-5 shrink-0 items-center justify-center rounded-full text-caption font-semibold tabular-nums transition-colors duration-200',
                      isDone
                        ? 'bg-[var(--cds-tint-success)] text-[var(--cds-success)]'
                        : isActive
                          ? 'bg-[var(--cds-cta-bg)] text-[var(--cds-cta-text)]'
                          : 'bg-[var(--cds-alpha-2)] text-[var(--cds-text-muted)]',
                    )}
                  >
                    {isDone ? <Check size={12} strokeWidth={2.2} aria-hidden="true" /> : idx + 1}
                  </span>
                  <span className="relative z-[1] min-w-0">
                    <span
                      className={cn(
                        'block truncate text-footnote font-medium leading-tight',
                        isActive ? 'text-[var(--cds-text-primary)]' : isDone ? 'text-[var(--cds-text-secondary)]' : 'text-[var(--cds-text-muted)]',
                      )}
                    >
                      {step.title}
                    </span>
                    {!compact && step.description && (
                      <span className="mt-0.5 block truncate text-caption text-[var(--cds-text-muted)]">
                        {step.description}
                      </span>
                    )}
                  </span>
                  {step.badge && <span className="relative z-[1] shrink-0">{step.badge}</span>}
                </button>
                {idx < steps.length - 1 && (
                  <ChevronRight size={13} aria-hidden="true" className="shrink-0 text-[var(--cds-text-muted)] opacity-60" />
                )}
              </li>
            )
          })}
        </ol>

        {children && (
          <TransitionPanel
            activeIndex={clamped}
            direction={dir}
            transition={reduce ? { duration: 0 } : SPRING_PANEL}
            className="min-w-0"
          >
            {steps.map((step, idx) => (
              <div key={step.id} className="w-full min-w-0">
                {idx === clamped ? children : null}
              </div>
            ))}
          </TransitionPanel>
        )}

        {footer && (
          <div
            className={cn(
              'flex items-center justify-between gap-2 border-t-[length:var(--cds-ring-hairline)] border-t-[var(--cds-border-subtle)]',
              compact ? 'mt-3 pt-2.5' : 'mt-4 pt-3',
            )}
          >
            {footer}
          </div>
        )}
      </div>
    </LayoutGroup>
  )
}
