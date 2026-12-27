import { useCallback, useEffect, useState, type ReactNode } from 'react'
import { motion, useReducedMotion } from 'motion/react'
import { Maximize2, Minimize2 } from 'lucide-react'
import { cn } from '@/lib/cn'
import { SPRING_PANEL } from '@/lib/motion'

export interface MorphSurfaceProps {
  children: ReactNode
  /** Optional controlled fullscreen focus state. */
  expanded?: boolean
  defaultExpanded?: boolean
  onExpandedChange?: (expanded: boolean) => void
  /** Title shown in the subtle expanded focus bar (optional). */
  title?: ReactNode
  /** Extra right-side actions in the focus bar when expanded. */
  expandedActions?: ReactNode
  /** Hide built-in toggle button if parent renders its own trigger via render prop. */
  showToggle?: boolean
  className?: string
  expandedClassName?: string
  toggleLabel?: string
  collapseLabel?: string
}

/**
 * MIT Cult UI `morph-surface` adapted to KubeZhiwei CDS 4.0:
 * Smooth fullscreen focus expand/collapse with `Esc` exit.
 * Strictly layered at `z-40` (well below `Dialog z-[1000]`) so confirmation dialogs stay interactive.
 */
export function MorphSurface({
  children,
  expanded: expandedProp,
  defaultExpanded = false,
  onExpandedChange,
  title,
  expandedActions,
  showToggle = true,
  className,
  expandedClassName,
  toggleLabel = '全屏专注',
  collapseLabel = '退出全屏',
}: MorphSurfaceProps) {
  const reduce = Boolean(useReducedMotion())
  const [innerExpanded, setInnerExpanded] = useState(defaultExpanded)
  const isExpanded = expandedProp !== undefined ? expandedProp : innerExpanded

  const setExpanded = useCallback(
    (next: boolean) => {
      if (expandedProp === undefined) setInnerExpanded(next)
      onExpandedChange?.(next)
    },
    [expandedProp, onExpandedChange],
  )

  useEffect(() => {
    if (!isExpanded) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.isComposing && e.keyCode !== 229) {
        // Leave Escape to topmost Dialog/ConfirmationDialog if one is open above us.
        if (document.querySelector('[data-cds="ConfirmationDialog"], [data-slot="dialog-content"]')) {
          return
        }
        e.stopPropagation()
        setExpanded(false)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [isExpanded, setExpanded])

  return (
    <motion.div
      layout={reduce ? false : undefined}
      transition={reduce ? { duration: 0 } : SPRING_PANEL}
      data-morph-expanded={isExpanded ? 'true' : 'false'}
      className={cn(
        isExpanded
          ? cn(
              'fixed inset-3 z-40 flex min-h-0 flex-col overflow-hidden rounded-bento bg-[var(--cds-surface-2)] shadow-[var(--cds-shadow-popover)]',
              expandedClassName,
            )
          : cn('relative min-w-0', className),
      )}
    >
      {isExpanded && (
        <div className="flex h-10 shrink-0 items-center justify-between gap-2 border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border-subtle)] bg-[var(--cds-surface-0)] px-3">
          <div className="flex min-w-0 items-center gap-2 text-footnote font-medium text-[var(--cds-text-primary)]">
            {title}
            <span className="text-caption text-[var(--cds-text-muted)]">Esc 退出</span>
          </div>
          <div className="flex shrink-0 items-center gap-1.5">
            {expandedActions}
            <button
              type="button"
              aria-label={collapseLabel}
              onClick={() => setExpanded(false)}
              className="inline-flex h-[var(--cds-h-control--xs)] items-center gap-1 rounded-cds-sm bg-[var(--cds-surface-3)] px-2 text-caption font-medium text-[var(--cds-text-secondary)] outline-none transition-colors hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)] focus-visible:ring-2 focus-visible:ring-[var(--cds-interact)]"
            >
              <Minimize2 size={12} aria-hidden="true" />
              <span>{collapseLabel}</span>
            </button>
          </div>
        </div>
      )}

      {!isExpanded && showToggle && (
        <button
          type="button"
          aria-label={toggleLabel}
          title={toggleLabel}
          onClick={() => setExpanded(true)}
          className="absolute right-2 top-2 z-10 inline-flex size-6 items-center justify-center rounded-cds-sm bg-[var(--cds-surface-3)]/90 text-[var(--cds-text-tertiary)] opacity-75 outline-none transition-[opacity,color,background-color] duration-150 hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)] hover:opacity-100 focus-visible:opacity-100 focus-visible:ring-2 focus-visible:ring-[var(--cds-interact)]"
        >
          <Maximize2 size={12} aria-hidden="true" />
        </button>
      )}

      <div className={cn(isExpanded ? 'flex min-h-0 flex-1 flex-col overflow-hidden' : 'min-w-0 h-full')}>
        {children}
      </div>
    </motion.div>
  )
}
