import type { CSSProperties } from 'react'
import { cn } from '@/lib/cn'

const GRADIENT_DIRECTIONS = {
  top: 'to top',
  right: 'to right',
  bottom: 'to bottom',
  left: 'to left',
} as const

export interface ProgressiveBlurProps {
  direction?: keyof typeof GRADIENT_DIRECTIONS
  /** Kept for API compatibility; renders a single compositor-free fade gradient. */
  blurLayers?: number
  className?: string
  /** Kept for API compatibility; tunes fade stop opacity subtly (0–1). */
  blurIntensity?: number
  style?: CSSProperties
}

/**
 * Lightweight optical scroll-edge fade replacing stacked `backdrop-filter` blur layers.
 * Automatically hidden under `prefers-reduced-transparency: reduce` and `prefers-contrast: more`.
 */
export function ProgressiveBlur({
  direction = 'bottom',
  blurIntensity = 0.35,
  className,
  style,
}: ProgressiveBlurProps) {
  const dir = GRADIENT_DIRECTIONS[direction]
  const peak = Math.min(0.96, Math.max(0.72, 0.78 + blurIntensity * 0.25))
  const mid = Math.round(peak * 52)
  const gradient = `linear-gradient(${dir}, transparent 0%, color-mix(in srgb, var(--cds-surface-0) ${mid}%, transparent) 52%, color-mix(in srgb, var(--cds-surface-0) ${Math.round(peak * 100)}%, transparent) 100%)`

  return (
    <div
      aria-hidden="true"
      className={cn(
        'pointer-events-none relative [@media(prefers-reduced-transparency:reduce)]:hidden [@media(prefers-contrast:more)]:hidden',
        className,
      )}
      style={{
        background: gradient,
        ...style,
      }}
    />
  )
}
