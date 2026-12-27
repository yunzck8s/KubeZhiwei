import { useState, type ReactNode } from 'react'
import { motion, useReducedMotion, type Transition } from 'motion/react'
import { cn } from '@/lib/cn'
import { SPRING_PANEL } from '@/lib/motion'

export interface ToolbarDynamicItem {
  id: string
  label: string
  icon: ReactNode
  content: ReactNode
}

export interface ToolbarDynamicProps {
  items: ToolbarDynamicItem[]
  className?: string
  defaultOpenId?: string | null
  activeId?: string | null
  onActiveChange?: (id: string | null) => void
  transition?: Transition
}

/**
 * Motion Primitives `toolbar-dynamic` — zero `react-use-measure` dependency.
 * Expands cleanly using Motion layout projection and CDS 4.0 surface tokens.
 */
export function ToolbarDynamic({
  items,
  className,
  defaultOpenId = null,
  activeId: activeIdProp,
  onActiveChange,
  transition = SPRING_PANEL,
}: ToolbarDynamicProps) {
  const reduce = useReducedMotion()
  const [innerId, setInnerId] = useState<string | null>(defaultOpenId)
  const activeId = activeIdProp !== undefined ? activeIdProp : innerId
  const activeItem = items.find((it) => it.id === activeId) ?? null

  const setActive = (next: string | null) => {
    if (activeIdProp === undefined) setInnerId(next)
    onActiveChange?.(next)
  }

  return (
    <motion.div
      layout={!reduce}
      transition={reduce ? { duration: 0 } : transition}
      className={cn(
        'inline-flex flex-col overflow-hidden rounded-cds-lg bg-[var(--cds-surface-2)] text-foreground shadow-popover',
        className,
      )}
    >
      {activeItem ? (
        <motion.div
          key={activeItem.id}
          initial={reduce ? { opacity: 0 } : { opacity: 0, y: 4 }}
          animate={{ opacity: 1, y: 0 }}
          transition={reduce ? { duration: 0 } : transition}
          className="border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border-subtle)] p-2"
        >
          {activeItem.content}
        </motion.div>
      ) : null}
      <div className="flex items-center gap-1 p-1.5">
        {items.map((item) => {
          const isActive = item.id === activeId
          return (
            <button
              key={item.id}
              type="button"
              aria-label={item.label}
              aria-pressed={isActive}
              onClick={() => setActive(isActive ? null : item.id)}
              className={cn(
                'inline-flex h-[var(--cds-h-control--sm)] items-center gap-1.5 rounded-cds-sm px-2 text-footnote font-medium transition-colors duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] outline-none',
                isActive
                  ? 'bg-[var(--cds-surface-3)] text-[var(--cds-interact-text)] shadow-[var(--cds-pill-active-shadow)]'
                  : 'text-[var(--cds-text-secondary)] hover:bg-[var(--cds-fill-ghost-hover)] hover:text-foreground',
              )}
            >
              {item.icon}
              <span className="whitespace-nowrap">{item.label}</span>
            </button>
          )
        })}
      </div>
    </motion.div>
  )
}
