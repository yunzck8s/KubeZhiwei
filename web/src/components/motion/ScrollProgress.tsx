import { type RefObject } from 'react'
import { motion, useReducedMotion, useScroll, useSpring, type SpringOptions } from 'motion/react'
import { cn } from '@/lib/cn'

export interface ScrollProgressProps {
  className?: string
  springOptions?: SpringOptions
  containerRef?: RefObject<HTMLElement | null>
}

const DEFAULT_SPRING: SpringOptions = {
  stiffness: 240,
  damping: 32,
  restDelta: 0.001,
}

/**
 * Motion Primitives `scroll-progress` — `useScroll` + `useSpring` 2px top reading rail.
 */
export function ScrollProgress({
  className,
  springOptions = DEFAULT_SPRING,
  containerRef,
}: ScrollProgressProps) {
  const reduce = useReducedMotion()
  const { scrollYProgress } = useScroll(containerRef ? { container: containerRef } : undefined)
  const smoothScaleX = useSpring(scrollYProgress, springOptions)

  return (
    <motion.div
      aria-hidden="true"
      className={cn(
        'pointer-events-none h-[2px] w-full origin-left bg-[var(--cds-interact)]',
        className,
      )}
      style={{ scaleX: reduce ? scrollYProgress : smoothScaleX }}
    />
  )
}
