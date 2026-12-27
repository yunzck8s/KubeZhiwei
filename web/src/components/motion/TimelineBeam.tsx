import { useRef, type ReactNode } from 'react'
import { motion, useReducedMotion, useScroll, useSpring } from 'motion/react'
import { cn } from '@/lib/cn'

export interface TimelineBeamItem {
  id: string
  time?: ReactNode
  title: ReactNode
  description?: ReactNode
  meta?: ReactNode
  tone?: 'default' | 'interact' | 'success' | 'warning' | 'error' | 'info'
  icon?: ReactNode
}

export interface TimelineBeamProps {
  items: TimelineBeamItem[]
  className?: string
  /** Optional scroll container ref when placed inside an overflow-y pane instead of window scroll. */
  scrollContainerRef?: React.RefObject<HTMLElement | null>
  /** Show compact vertical rhythm for dense ops views. */
  compact?: boolean
}

const TONE_DOT: Record<NonNullable<TimelineBeamItem['tone']>, string> = {
  default: 'bg-[var(--cds-text-muted)]',
  interact: 'bg-[var(--cds-interact)]',
  success: 'bg-[var(--cds-success)]',
  warning: 'bg-[var(--cds-warning)]',
  error: 'bg-[var(--cds-error)]',
  info: 'bg-[var(--cds-info)]',
}

/**
 * Free Aceternity `timeline` + `tracing-beam` scroll-linked progress rail
 * adapted to KubeZhiwei CDS 4.0 for AuditLog, Release, and Diagnosis timelines.
 * Animates only compositor `scaleY` on the beam rail.
 */
export function TimelineBeam({
  items,
  className,
  scrollContainerRef,
  compact = false,
}: TimelineBeamProps) {
  const containerRef = useRef<HTMLDivElement>(null)
  const reduce = Boolean(useReducedMotion())

  const { scrollYProgress } = useScroll({
    target: containerRef,
    container: scrollContainerRef,
    offset: ['start 85%', 'end 55%'],
  })

  const smoothProgress = useSpring(scrollYProgress, {
    stiffness: 260,
    damping: 32,
    restDelta: 0.001,
  })

  return (
    <div ref={containerRef} className={cn('relative min-w-0 pl-5', className)}>
      {/* Static rail track */}
      <span
        aria-hidden="true"
        className="pointer-events-none absolute bottom-1 left-[7px] top-1 w-[2px] rounded-full bg-[var(--cds-border-subtle)]"
      />
      {/* Scroll-linked beam (compositor scaleY only) */}
      <motion.span
        aria-hidden="true"
        style={{
          scaleY: reduce ? 1 : smoothProgress,
          transformOrigin: 'top',
        }}
        className="pointer-events-none absolute bottom-1 left-[7px] top-1 w-[2px] rounded-full bg-[linear-gradient(180deg,var(--cds-interact)_0%,var(--cds-info)_70%,var(--cds-clay)_100%)]"
      />

      <ol className={cn('m-0 flex list-none flex-col p-0', compact ? 'gap-2.5' : 'gap-3.5')}>
        {items.map((item) => {
          const tone = item.tone ?? 'default'
          return (
            <li key={item.id} className="relative min-w-0">
              <span
                aria-hidden="true"
                className={cn(
                  'absolute -left-5 top-1 flex size-4 items-center justify-center rounded-full bg-[var(--cds-surface-2)] ring-2 ring-[var(--cds-surface-1)]',
                )}
              >
                {item.icon ? (
                  <span className="inline-flex items-center text-[var(--cds-text-secondary)]">{item.icon}</span>
                ) : (
                  <span className={cn('size-2 rounded-full', TONE_DOT[tone])} />
                )}
              </span>

              <div className="min-w-0 rounded-cds bg-[var(--cds-surface-2)] px-3 py-2 shadow-[var(--cds-panel-shadow)]">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="min-w-0 text-footnote font-medium text-[var(--cds-text-primary)]">
                    {item.title}
                  </div>
                  {item.time && (
                    <span className="shrink-0 text-caption tabular-nums text-[var(--cds-text-muted)]">
                      {item.time}
                    </span>
                  )}
                </div>
                {item.description && (
                  <div className="mt-1 text-caption leading-relaxed text-[var(--cds-text-secondary)]">
                    {item.description}
                  </div>
                )}
                {item.meta && (
                  <div className="mt-1.5 flex flex-wrap items-center gap-1.5 text-caption text-[var(--cds-text-tertiary)]">
                    {item.meta}
                  </div>
                )}
              </div>
            </li>
          )
        })}
      </ol>
    </div>
  )
}
