import { useRef, type HTMLAttributes, type PointerEvent as ReactPointerEvent, type ReactNode } from 'react'
import { useReducedMotion } from 'motion/react'
import { cn } from '@/lib/cn'

export interface SpotlightCardProps extends HTMLAttributes<HTMLDivElement> {
  children: ReactNode
  /** Optional override for spotlight color (defaults to CDS monochrome spotlight token). */
  spotlightColor?: string
  /** Disable tracking effect explicitly. */
  disabled?: boolean
  className?: string
}

/**
 * React Bits `Components/SpotlightCard` — single-slot cursor-tracking surface spotlight card.
 * Zero WebGL, uses `--cds-*` tokens, disabled automatically on `prefers-reduced-motion` and touch pointers.
 */
export function SpotlightCard({
  children,
  spotlightColor,
  disabled = false,
  className,
  onPointerMove,
  onPointerLeave,
  ...props
}: SpotlightCardProps) {
  const hostRef = useRef<HTMLDivElement>(null)
  const reduced = Boolean(useReducedMotion())

  const handleMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    onPointerMove?.(e)
    if (disabled || reduced || e.pointerType !== 'mouse') return
    const el = hostRef.current
    if (!el) return
    const rect = el.getBoundingClientRect()
    el.style.setProperty('--spot-x', `${Math.round(e.clientX - rect.left)}px`)
    el.style.setProperty('--spot-y', `${Math.round(e.clientY - rect.top)}px`)
    el.style.setProperty('--spot-opacity', '1')
  }

  const handleLeave = (e: ReactPointerEvent<HTMLDivElement>) => {
    onPointerLeave?.(e)
    const el = hostRef.current
    if (!el) return
    el.style.setProperty('--spot-opacity', '0')
  }

  const radialColor = spotlightColor ?? 'color-mix(in srgb, var(--cds-interact) 11%, var(--cds-spotlight-color))'

  return (
    <div
      ref={hostRef}
      onPointerMove={handleMove}
      onPointerLeave={handleLeave}
      className={cn(
        'relative overflow-hidden rounded-bento bg-[var(--cds-surface-2)] shadow-[var(--cds-panel-shadow)] transition-shadow duration-200 ease-[var(--ease-out)]',
        className,
      )}
      {...props}
    >
      {!disabled && !reduced && (
        <div
          aria-hidden="true"
          style={{
            opacity: 'var(--spot-opacity, 0)',
            background: `radial-gradient(280px circle at var(--spot-x, 50%) var(--spot-y, 50%), ${radialColor}, transparent 68%)`,
          }}
          className="pointer-events-none absolute inset-0 z-0 transition-opacity duration-300 ease-[var(--ease-out)] [@media(hover:none)]:hidden motion-reduce:hidden"
        />
      )}
      <div className="relative z-[1] h-full">{children}</div>
    </div>
  )
}
