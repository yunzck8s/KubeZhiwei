import { useId, useMemo, useState, type ReactNode } from 'react'
import { AnimatePresence, LayoutGroup, motion, useReducedMotion } from 'motion/react'
import { cn } from '@/lib/cn'
import { EASE_OUT_APPLE, fasterExit, SPRING_NAV } from '@/lib/motion'

export interface DirectionAwareTabItem<T extends string = string> {
  id: T
  label: ReactNode
  icon?: ReactNode
  badge?: ReactNode
  disabled?: boolean
  content?: ReactNode
}

export interface DirectionAwareTabsProps<T extends string = string> {
  tabs: DirectionAwareTabItem<T>[]
  activeTab?: T
  defaultTab?: T
  onChange?: (tabId: T) => void
  className?: string
  tabListClassName?: string
  contentClassName?: string
  /** Optional scoped LayoutGroup id (auto-generated when omitted). */
  layoutGroupId?: string
  /** Visual variant matching KubeZhiwei Swiss workbenches. */
  variant?: 'pill' | 'underline'
  /** Hide built-in content panel when caller renders its own tab body with DirectionalTabPanel. */
  renderContent?: boolean
  'aria-label'?: string
}

/**
 * MIT Cult UI `direction-aware-tabs` adapted to KubeZhiwei CDS 4.0:
 * Tracks previous/next tab index and animates panel slides directionally
 * with `AnimatePresence mode="popLayout"` + scoped `<LayoutGroup>`.
 */
export function DirectionAwareTabs<T extends string = string>({
  tabs,
  activeTab: controlledTab,
  defaultTab,
  onChange,
  className,
  tabListClassName,
  contentClassName,
  layoutGroupId,
  variant = 'pill',
  renderContent = true,
  'aria-label': ariaLabel,
}: DirectionAwareTabsProps<T>) {
  const autoId = useId()
  const groupId = layoutGroupId ?? `dir-tabs-${autoId}`
  const reduce = Boolean(useReducedMotion())

  const [internalTab, setInternalTab] = useState<T>(() => defaultTab ?? tabs[0]?.id)
  const currentTab = controlledTab !== undefined ? controlledTab : internalTab

  const currentIndex = useMemo(() => {
    const idx = tabs.findIndex((t) => t.id === currentTab)
    return idx >= 0 ? idx : 0
  }, [tabs, currentTab])

  const [directionState, setDirectionState] = useState<{ prevIndex: number; direction: 1 | -1 }>({
    prevIndex: currentIndex,
    direction: 1,
  })
  if (directionState.prevIndex !== currentIndex) {
    setDirectionState({ prevIndex: currentIndex, direction: currentIndex > directionState.prevIndex ? 1 : -1 })
  }

  const handleSelect = (tab: DirectionAwareTabItem<T>) => {
    if (tab.disabled || tab.id === currentTab) return
    if (controlledTab === undefined) setInternalTab(tab.id)
    onChange?.(tab.id)
  }

  const activeItem = tabs[currentIndex]

  return (
    <LayoutGroup id={groupId}>
      <div className={cn('min-w-0', className)}>
        <div
          role="tablist"
          aria-label={ariaLabel}
          className={cn(
            'inline-flex max-w-full items-center gap-0.5 overflow-x-auto',
            variant === 'pill'
              ? 'rounded-full bg-[var(--cds-segmented-track)] p-[2px]'
              : 'border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border-subtle)] gap-1 rounded-none bg-transparent pb-px',
            tabListClassName,
          )}
        >
          {tabs.map((tab) => {
            const active = tab.id === currentTab
            return (
              <button
                key={tab.id}
                type="button"
                role="tab"
                aria-selected={active}
                disabled={tab.disabled}
                onClick={() => handleSelect(tab)}
                className={cn(
                  'relative inline-flex shrink-0 items-center justify-center gap-1.5 whitespace-nowrap font-medium outline-none transition-colors duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] disabled:cursor-not-allowed disabled:opacity-45',
                  variant === 'pill'
                    ? 'h-[var(--cds-h-control--sm)] rounded-full px-3 text-footnote'
                    : 'h-[var(--cds-h-control)] px-3 text-body',
                  active
                    ? 'text-[var(--cds-text-primary)]'
                    : 'text-[var(--cds-text-tertiary)] hover:text-[var(--cds-text-secondary)]',
                )}
              >
                {active && variant === 'pill' && (
                  <motion.span
                    layoutId={`${groupId}-pill`}
                    transition={reduce ? { duration: 0 } : SPRING_NAV}
                    aria-hidden="true"
                    className="pointer-events-none absolute inset-0 rounded-full bg-[var(--cds-segmented-thumb)] shadow-[var(--cds-pill-active-shadow)]"
                  />
                )}
                {active && variant === 'underline' && (
                  <motion.span
                    layoutId={`${groupId}-line`}
                    transition={reduce ? { duration: 0 } : SPRING_NAV}
                    aria-hidden="true"
                    className="pointer-events-none absolute inset-x-1.5 bottom-[-1px] h-[2px] rounded-full bg-[var(--cds-interact)]"
                  />
                )}
                {tab.icon && <span className="relative z-[1] inline-flex items-center">{tab.icon}</span>}
                <span className="relative z-[1]">{tab.label}</span>
                {tab.badge !== undefined && tab.badge !== null && (
                  <span className="relative z-[1] inline-flex items-center">{tab.badge}</span>
                )}
              </button>
            )
          })}
        </div>

        {renderContent && activeItem?.content !== undefined && (
          <DirectionalTabPanel
            activeKey={activeItem.id}
            index={currentIndex}
            className={cn('mt-3', contentClassName)}
          >
            {activeItem.content}
          </DirectionalTabPanel>
        )}
      </div>
    </LayoutGroup>
  )
}

export interface DirectionalTabPanelProps {
  activeKey: string
  index: number
  children: ReactNode
  className?: string
  /** Slide distance in px (kept subtle for Swiss workbenches). */
  distance?: number
}

/**
 * Standalone directional content container for existing Base UI `<Tabs>` or route-driven tabs.
 * Tracks previous/next tab index automatically and animates along the horizontal axis.
 */
export function DirectionalTabPanel({
  activeKey,
  index,
  children,
  className,
  distance = 14,
}: DirectionalTabPanelProps) {
  const reduce = Boolean(useReducedMotion())
  const [nav, setNav] = useState<{ prevIndex: number; dir: 1 | -1 }>({ prevIndex: index, dir: 1 })
  let dir: 1 | -1 = nav.dir
  if (nav.prevIndex !== index) {
    dir = index > nav.prevIndex ? 1 : -1
    setNav({ prevIndex: index, dir })
  }

  return (
    <div className={cn('relative min-w-0 overflow-x-clip', className)}>
      <AnimatePresence mode="popLayout" initial={false} custom={dir}>
        <motion.div
          key={activeKey}
          custom={dir}
          initial={reduce ? { opacity: 0 } : { opacity: 0, x: dir * distance }}
          animate={reduce ? { opacity: 1 } : { opacity: 1, x: 0 }}
          exit={
            reduce
              ? { opacity: 0 }
              : {
                  opacity: 0,
                  x: dir * -Math.round(distance * 0.75),
                  transition: { duration: fasterExit(0.2), ease: EASE_OUT_APPLE },
                }
          }
          transition={reduce ? { duration: 0 } : { duration: 0.22, ease: EASE_OUT_APPLE }}
          className="w-full min-w-0"
        >
          {children}
        </motion.div>
      </AnimatePresence>
    </div>
  )
}
