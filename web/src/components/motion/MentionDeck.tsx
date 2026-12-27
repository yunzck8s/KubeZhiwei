// Adapted from React Bits Micro `MentionDeck` onto KubeZhiwei CDS 4.0 tokens.
// Crisp animated wrapper for composer trigger mentions (/, @, #, !).
import type { ReactNode } from 'react'
import { motion, useReducedMotion } from 'motion/react'
import { cn } from '../../lib/cn'
import { SPRING_TACTILE } from '../../lib/motion'

export interface MentionDeckProps {
  children: ReactNode
  className?: string
  ariaLabel?: string
}

export function MentionDeck({ children, className, ariaLabel = '快捷提及候选列表' }: MentionDeckProps) {
  const reduced = useReducedMotion()
  return (
    <motion.div
      data-cds="MentionDeck"
      role="listbox"
      aria-label={ariaLabel}
      initial={reduced ? false : { opacity: 0, y: 4, scale: 0.98 }}
      animate={{ opacity: 1, y: 0, scale: 1 }}
      transition={reduced ? { duration: 0 } : SPRING_TACTILE}
      className={cn(
        'rounded-[12px] bg-[var(--cds-surface-popover-glass)] shadow-[var(--cds-shadow-popover)] ring-1 ring-[var(--cds-border-subtle)] overflow-hidden',
        className,
      )}
    >
      {children}
    </motion.div>
  )
}
