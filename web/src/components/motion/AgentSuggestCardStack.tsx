// Adapted from Cult UI `agent-suggest-card-stack` (MIT) onto KubeZhiwei CDS 4.0 tokens.
// Zero Radix dependency; uses motion/react with reduced-motion fallback.
import type { ReactNode } from 'react'
import { motion, useReducedMotion } from 'motion/react'
import { ArrowUpRight } from 'lucide-react'
import { cn } from '../../lib/cn'
import { SPRING_TACTILE } from '../../lib/motion'

export interface AgentSuggestCardItem {
  key: string
  title: string
  desc: string
  prompt: string
  tag?: string
  icon?: ReactNode
}

export interface AgentSuggestCardStackProps {
  items: readonly AgentSuggestCardItem[]
  onSelect: (prompt: string, item: AgentSuggestCardItem) => void
  className?: string
  disabled?: boolean
}

export function AgentSuggestCardStack({
  items,
  onSelect,
  className,
  disabled = false,
}: AgentSuggestCardStackProps) {
  const reduced = useReducedMotion()

  return (
    <div
      data-cds="AgentSuggestCardStack"
      className={cn('grid grid-cols-1 sm:grid-cols-2 gap-2.5 w-full text-left', className)}
    >
      {items.map((item, idx) => (
        <motion.button
          key={item.key}
          type="button"
          disabled={disabled}
          initial={reduced ? false : { opacity: 0, y: 10 }}
          animate={{ opacity: 1, y: 0 }}
          transition={
            reduced
              ? { duration: 0 }
              : { ...SPRING_TACTILE, delay: Math.min(idx * 0.045, 0.2) }
          }
          whileHover={reduced || disabled ? undefined : { y: -1.5 }}
          whileTap={reduced || disabled ? undefined : { scale: 0.985 }}
          onClick={() => onSelect(item.prompt, item)}
          className={cn(
            'group relative flex items-start gap-3 rounded-[12px] p-3 text-left border-0 cursor-pointer',
            'bg-[var(--cds-surface-2)] shadow-[var(--cds-panel-shadow)]',
            'ring-1 ring-[var(--cds-border-subtle)] transition-[background-color,box-shadow] duration-150',
            'hover:bg-[var(--cds-surface-3)] hover:ring-[var(--cds-border-strong)]',
            'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--cds-interact)]',
            'disabled:opacity-50 disabled:cursor-not-allowed',
          )}
        >
          {item.icon && (
            <span className="mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded-[8px] bg-[var(--cds-surface-3)] group-hover:bg-[var(--cds-surface-4)] transition-colors">
              {item.icon}
            </span>
          )}
          <span className="min-w-0 flex-1">
            <span className="flex items-center justify-between gap-1.5">
              <span className="truncate text-body font-medium text-[var(--cds-text-primary)]">
                {item.title}
              </span>
              <ArrowUpRight
                size={13}
                aria-hidden="true"
                className="shrink-0 text-[var(--cds-text-muted)] opacity-0 -translate-x-0.5 transition-[opacity,transform] duration-150 group-hover:opacity-100 group-hover:translate-x-0 group-focus-visible:opacity-100"
              />
            </span>
            <span className="mt-0.5 block truncate text-caption text-[var(--cds-text-tertiary)]">
              {item.desc}
            </span>
            {item.tag && (
              <span className="mt-1.5 inline-flex items-center rounded-[6px] bg-[var(--cds-surface-3)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--cds-text-tertiary)]">
                {item.tag}
              </span>
            )}
          </span>
        </motion.button>
      ))}
    </div>
  )
}
