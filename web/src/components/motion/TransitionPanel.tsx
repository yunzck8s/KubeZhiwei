import { type ReactNode } from 'react'
import { AnimatePresence, motion, useReducedMotion, type TargetAndTransition, type Transition } from 'motion/react'
import { cn } from '@/lib/cn'
import { EASE_OUT_APPLE, fasterExit } from '@/lib/motion'

export interface TransitionPanelProps {
  children: ReactNode[]
  activeIndex: number
  className?: string
  transition?: Transition
  variants?: {
    enter: TargetAndTransition
    center: TargetAndTransition
    exit: TargetAndTransition
  }
  direction?: 1 | -1
}

/**
 * Motion Primitives `transition-panel` — directional panel swap with smooth blur/opacity/x transition.
 */
export function TransitionPanel({
  children,
  activeIndex,
  className,
  transition = { duration: 0.22, ease: EASE_OUT_APPLE },
  variants,
  direction = 1,
}: TransitionPanelProps) {
  const reduce = useReducedMotion()
  const enter: TargetAndTransition = reduce
    ? { opacity: 0 }
    : (variants?.enter ?? { opacity: 0, x: direction * 12, filter: 'blur(2px)' })
  const center: TargetAndTransition = reduce
    ? { opacity: 1 }
    : (variants?.center ?? { opacity: 1, x: 0, filter: 'blur(0px)' })
  const exit: TargetAndTransition = reduce
    ? { opacity: 0 }
    : (variants?.exit ?? {
        opacity: 0,
        x: direction * -10,
        filter: 'blur(2px)',
        transition: { duration: fasterExit(0.22), ease: EASE_OUT_APPLE },
      })

  return (
    <div className={cn('relative overflow-hidden', className)}>
      <AnimatePresence initial={false} mode="popLayout">
        <motion.div
          key={activeIndex}
          initial={enter}
          animate={center}
          exit={exit}
          transition={reduce ? { duration: 0 } : transition}
          className="w-full"
        >
          {children[activeIndex]}
        </motion.div>
      </AnimatePresence>
    </div>
  )
}
