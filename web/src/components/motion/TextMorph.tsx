import { useId, useMemo } from 'react'
import { AnimatePresence, motion, useReducedMotion, type Transition } from 'motion/react'
import { cn } from '@/lib/cn'
import { SPRING_NAV } from '@/lib/motion'

export interface TextMorphProps {
  children: string
  as?: 'p' | 'span' | 'h1' | 'h2' | 'h3' | 'div'
  className?: string
  transition?: Transition
}

/**
 * Motion Primitives `text-morph` — character-level morph transition for short status labels.
 */
export function TextMorph({
  children,
  as: Component = 'span',
  className,
  transition = SPRING_NAV,
}: TextMorphProps) {
  const uniqueId = useId()
  const reduce = useReducedMotion()

  const characters = useMemo(() => {
    const counts: Record<string, number> = {}
    return children.split('').map((char) => {
      const key = char.toLowerCase()
      counts[key] = (counts[key] ?? 0) + 1
      return {
        id: `${uniqueId}-${key}-${counts[key]}`,
        label: char === ' ' ? '\u00A0' : char,
      }
    })
  }, [children, uniqueId])

  if (reduce) {
    return <Component className={cn('inline-block', className)}>{children}</Component>
  }

  return (
    <Component className={cn('inline-flex items-baseline whitespace-nowrap', className)} aria-label={children}>
      <AnimatePresence mode="popLayout" initial={false}>
        {characters.map((ch) => (
          <motion.span
            key={ch.id}
            layoutId={ch.id}
            aria-hidden="true"
            className="inline-block"
            initial={{ opacity: 0, y: 2 }}
            animate={{ opacity: 1, y: 0 }}
            exit={{ opacity: 0, y: -2 }}
            transition={transition}
          >
            {ch.label}
          </motion.span>
        ))}
      </AnimatePresence>
    </Component>
  )
}
