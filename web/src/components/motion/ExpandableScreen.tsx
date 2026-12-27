// Adapted from Cult UI `expandable-screen` (MIT) onto KubeZhiwei CDS 4.0 tokens.
// Fullscreen focus container strictly bounded at z-40 (<= Dialog z-[1000]).
// Reusable by Phase 4 ArtifactPanel and Phase 5 LogViewer/PodTerminal/GrafanaPanelCard.
import { useEffect } from 'react'
import type { ReactNode } from 'react'
import { AnimatePresence, motion, useReducedMotion } from 'motion/react'
import { cn } from '../../lib/cn'
import { SPRING_PANEL } from '../../lib/motion'

export interface ExpandableScreenProps {
  expanded: boolean
  onExpandedChange: (expanded: boolean) => void
  children: ReactNode
  className?: string
  expandedClassName?: string
  ariaLabel?: string
}

export function ExpandableScreen({
  expanded,
  onExpandedChange,
  children,
  className,
  expandedClassName,
  ariaLabel = '全屏专注视图',
}: ExpandableScreenProps) {
  const reduced = useReducedMotion()

  useEffect(() => {
    if (!expanded) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.defaultPrevented && !e.isComposing && e.keyCode !== 229) {
        if (document.querySelector('[data-cds="ConfirmationDialog"], [data-slot="dialog-content"]')) {
          return
        }
        e.preventDefault()
        onExpandedChange(false)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [expanded, onExpandedChange])

  return (
    <>
      <AnimatePresence>
        {expanded && (
          <motion.div
            key="expandable-backdrop"
            aria-hidden="true"
            initial={reduced ? false : { opacity: 0 }}
            animate={{ opacity: 1 }}
            exit={reduced ? undefined : { opacity: 0 }}
            transition={reduced ? { duration: 0 } : { duration: 0.16 }}
            onClick={() => onExpandedChange(false)}
            className="fixed inset-0 z-40 bg-[color-mix(in_srgb,var(--cds-overlay)_56%,transparent)]"
          />
        )}
      </AnimatePresence>
      <motion.div
        layout={reduced ? false : 'position'}
        transition={reduced ? { duration: 0 } : SPRING_PANEL}
        data-cds="ExpandableScreen"
        data-expanded={expanded ? 'true' : 'false'}
        role={expanded ? 'region' : undefined}
        aria-label={expanded ? ariaLabel : undefined}
        className={cn(
          expanded
            ? 'fixed inset-4 z-40 flex flex-col overflow-hidden rounded-[14px] bg-[var(--cds-surface-2)] shadow-[var(--cds-shadow-popover)] ring-1 ring-[var(--cds-border-strong)]'
            : 'relative flex min-h-0 min-w-0 flex-1 flex-col',
          expanded ? expandedClassName : className,
        )}
      >
        {children}
      </motion.div>
    </>
  )
}
