import type { ReactNode } from 'react'
import { useReducedMotion } from 'motion/react'
import { cn } from '@/lib/cn'

export interface GlareHoverProps {
  children: ReactNode
  /** Disable sheen effect (e.g., calm mode or loading). */
  disabled?: boolean
  className?: string
}

/**
 * React Bits `Animations/GlareHover` — zero-WebGL compositor-only light-streak sheen wrapper.
 * Sweeps only on pointer hover on fine pointers; strictly respects `prefers-reduced-motion`.
 */
export function GlareHover({ children, disabled = false, className }: GlareHoverProps) {
  const reduced = Boolean(useReducedMotion())
  const active = !disabled && !reduced

  return (
    <div className={cn('group relative overflow-hidden rounded-cds', className)}>
      {children}
      {active && (
        <span
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 -translate-x-full skew-x-[-20deg] bg-[linear-gradient(90deg,transparent_0%,rgba(255,255,255,0.22)_50%,transparent_100%)] opacity-0 transition-[transform,opacity] duration-500 ease-[var(--ease-out)] [@media(hover:hover)_and_(pointer:fine)]:group-hover:translate-x-[140%] [@media(hover:hover)_and_(pointer:fine)]:group-hover:opacity-100 motion-reduce:hidden"
        />
      )}
    </div>
  )
}
