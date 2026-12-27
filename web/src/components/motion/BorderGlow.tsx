import { useRef, type HTMLAttributes, type PointerEvent as ReactPointerEvent, type ReactNode } from 'react'
import { useReducedMotion } from 'motion/react'
import { cn } from '@/lib/cn'

export interface BorderGlowProps extends HTMLAttributes<HTMLDivElement> {
  children: ReactNode
  /** Glow accent CSS color (defaults to var(--cds-interact)). */
  glowColor?: string
  /** Subtle ambient edge visibility even before hover (for active anomaly cards). */
  ambient?: boolean
  /** Disable cursor tracking explicitly. */
  disabled?: boolean
  className?: string
}

/**
 * React Bits `Components/BorderGlow` — single-slot cursor-tracking mesh border glow card.
 * Zero WebGL, uses CSS mask-composite border ring and `--cds-*` tokens.
 */
export function BorderGlow({
  children,
  glowColor = 'var(--cds-interact)',
  ambient = false,
  disabled = false,
  className,
  onPointerMove,
  onPointerLeave,
  ...props
}: BorderGlowProps) {
  const hostRef = useRef<HTMLDivElement>(null)
  const reduced = Boolean(useReducedMotion())

  const handleMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    onPointerMove?.(e)
    if (disabled || reduced || e.pointerType !== 'mouse') return
    const el = hostRef.current
    if (!el) return
    const rect = el.getBoundingClientRect()
    el.style.setProperty('--bglow-x', `${Math.round(e.clientX - rect.left)}px`)
    el.style.setProperty('--bglow-y', `${Math.round(e.clientY - rect.top)}px`)
    el.style.setProperty('--bglow-opacity', '1')
  }

  const handleLeave = (e: ReactPointerEvent<HTMLDivElement>) => {
    onPointerLeave?.(e)
    const el = hostRef.current
    if (!el) return
    el.style.setProperty('--bglow-opacity', ambient ? '0.45' : '0')
  }

  return (
    <div
      ref={hostRef}
      onPointerMove={handleMove}
      onPointerLeave={handleLeave}
      className={cn(
        'relative overflow-hidden rounded-bento bg-[var(--cds-surface-2)] shadow-[var(--cds-panel-shadow)]',
        className,
      )}
      {...props}
    >
      {!disabled && (
        <div
          aria-hidden="true"
          style={{
            padding: '1px',
            opacity: reduced ? (ambient ? 0.45 : 0) : `var(--bglow-opacity, ${ambient ? 0.45 : 0})`,
            background: `radial-gradient(240px circle at var(--bglow-x, 50%) var(--bglow-y, 0%), color-mix(in srgb, ${glowColor} 80%, white 20%), color-mix(in srgb, ${glowColor} 22%, transparent) 48%, transparent 74%)`,
            WebkitMask: 'linear-gradient(#fff 0 0) content-box, linear-gradient(#fff 0 0)',
            WebkitMaskComposite: 'xor',
            maskComposite: 'exclude',
          }}
          className="pointer-events-none absolute inset-0 z-[2] rounded-bento transition-opacity duration-300 ease-[var(--ease-out)]"
        />
      )}
      <div className="relative z-[1] h-full">{children}</div>
    </div>
  )
}
