import type { ReactNode } from 'react'
import { motion, useReducedMotion } from 'motion/react'
import { cn } from '@/lib/cn'
import { EASE_OUT_APPLE } from '@/lib/motion'

export interface BlurTextSegment {
  text: string
  className?: string
}

export interface BlurTextProps {
  /** Plain text split by spaces or characters. */
  text?: string
  /** Optional rich segments for mixed Display Sans + Instrument Serif italic accents. */
  segments?: readonly BlurTextSegment[]
  /** Delay step between segments in seconds (kept tight so total span <= 280ms). */
  delayStep?: number
  /** Disable animation explicitly (e.g., Login calm mode). */
  disabled?: boolean
  className?: string
  as?: 'h1' | 'h2' | 'p' | 'span' | 'div'
  children?: ReactNode
}

/**
 * Motion-powered soft-focus entrance (replaces GSAP SplitText with zero extra deps).
 * Strictly respects `prefers-reduced-motion` and explicit `disabled` mode.
 */
export function BlurText({
  text,
  segments,
  delayStep = 0.045,
  disabled = false,
  className,
  as = 'span',
  children,
}: BlurTextProps) {
  const reduced = Boolean(useReducedMotion())
  const staticMode = disabled || reduced
  const items: readonly BlurTextSegment[] = segments
    ? segments
    : text
      ? text.split(/\s+/).filter(Boolean).map((w, i, arr) => ({
          text: i < arr.length - 1 ? `${w} ` : w,
        }))
      : []

  const Tag = as

  if (!items.length && children) {
    return (
      <Tag className={className}>
        {staticMode ? (
          children
        ) : (
          <motion.span
            className="inline-block"
            initial={{ opacity: 0, filter: 'blur(8px)', y: 8 }}
            animate={{ opacity: 1, filter: 'blur(0px)', y: 0 }}
            transition={{ duration: 0.48, ease: EASE_OUT_APPLE }}
          >
            {children}
          </motion.span>
        )}
      </Tag>
    )
  }

  return (
    <Tag className={cn('inline', className)}>
      {items.map((seg, idx) =>
        staticMode ? (
          <span key={`${idx}-${seg.text}`} className={seg.className}>
            {seg.text}
          </span>
        ) : (
          <motion.span
            key={`${idx}-${seg.text}`}
            initial={{ opacity: 0, filter: 'blur(7px)', y: 6 }}
            animate={{ opacity: 1, filter: 'blur(0px)', y: 0 }}
            transition={{
              duration: 0.44,
              delay: Math.min(idx * delayStep, 0.24),
              ease: EASE_OUT_APPLE,
            }}
            className={cn('inline-block whitespace-pre', seg.className)}
          >
            {seg.text}
          </motion.span>
        ),
      )}
    </Tag>
  )
}
