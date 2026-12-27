import {
  Children,
  cloneElement,
  isValidElement,
  useId,
  useState,
  type ReactElement,
  type ReactNode,
} from 'react'
import { AnimatePresence, LayoutGroup, motion, useReducedMotion, type Transition } from 'motion/react'
import { cn } from '@/lib/cn'
import { SPRING_NAV } from '@/lib/motion'

export interface AnimatedBackgroundChildProps {
  'data-id': string
  'data-checked'?: 'true' | 'false'
  className?: string
  onClick?: () => void
  onMouseEnter?: () => void
  onMouseLeave?: () => void
  children?: ReactNode
}

export interface AnimatedBackgroundProps {
  children:
    | ReactElement<AnimatedBackgroundChildProps>[]
    | ReactElement<AnimatedBackgroundChildProps>
  defaultValue?: string
  value?: string
  onValueChange?: (newActiveId: string | null) => void
  className?: string
  transition?: Transition
  enableHover?: boolean
  layoutGroupId?: string
}

/**
 * Motion Primitives `animated-background` — scoped `<LayoutGroup>` shared hover/active pill.
 * Uses only compositor transforms/layout projection via `motion/react` and CDS 4.0 tokens.
 */
export function AnimatedBackground({
  children,
  defaultValue,
  value,
  onValueChange,
  className,
  transition = SPRING_NAV,
  enableHover = false,
  layoutGroupId,
}: AnimatedBackgroundProps) {
  const autoId = useId()
  const groupId = layoutGroupId ?? autoId
  const reduce = useReducedMotion()
  const [innerActiveId, setInnerActiveId] = useState<string | null>(defaultValue ?? null)
  const activeId = value !== undefined ? value : innerActiveId

  const handleSetActiveId = (id: string | null) => {
    if (value === undefined) setInnerActiveId(id)
    onValueChange?.(id)
  }

  return (
    <LayoutGroup id={groupId}>
      {Children.map(children, (child) => {
        if (!isValidElement<AnimatedBackgroundChildProps>(child)) return child
        const id = child.props['data-id']
        const isActive = activeId === id
        const interactionProps = enableHover
          ? {
              onMouseEnter: () => {
                child.props.onMouseEnter?.()
                handleSetActiveId(id)
              },
              onMouseLeave: () => {
                child.props.onMouseLeave?.()
                handleSetActiveId(value !== undefined ? value : null)
              },
            }
          : {
              onClick: () => {
                child.props.onClick?.()
                handleSetActiveId(id)
              },
            }

        return cloneElement(
          child,
          {
            key: id,
            className: cn('relative inline-flex items-center justify-center', child.props.className),
            'data-checked': isActive ? 'true' : 'false',
            ...interactionProps,
          },
          <>
            <AnimatePresence initial={false}>
              {isActive ? (
                <motion.span
                  layoutId={`bg-${groupId}`}
                  aria-hidden="true"
                  className={cn(
                    'pointer-events-none absolute inset-0 rounded-[inherit] bg-[var(--cds-surface-3)]',
                    className,
                  )}
                  transition={reduce ? { duration: 0 } : transition}
                  initial={{ opacity: 0 }}
                  animate={{ opacity: 1 }}
                  exit={{ opacity: 0 }}
                />
              ) : null}
            </AnimatePresence>
            <span className="relative z-10 inline-flex items-center justify-center gap-inherit">
              {child.props.children}
            </span>
          </>,
        )
      })}
    </LayoutGroup>
  )
}
