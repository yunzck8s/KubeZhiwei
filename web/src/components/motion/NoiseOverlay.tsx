import { cn } from '@/lib/cn'

export interface NoiseOverlayProps {
  /** Subtle grain opacity (default 0.04 per CDS 4.0 spec). */
  opacity?: number
  className?: string
}

const NOISE_SVG_DATA_URI =
  'url("data:image/svg+xml,%3Csvg viewBox=\'0 0 180 180\' xmlns=\'http://www.w3.org/2000/svg\'%3E%3Cfilter id=\'n\'%3E%3CfeTurbulence type=\'fractalNoise\' baseFrequency=\'0.82\' numOctaves=\'3\' stitchTiles=\'stitch\'/%3E%3C/filter%3E%3Crect width=\'100%25\' height=\'100%25\' filter=\'url(%23n)\'/%3E%3C/svg%3E")'

/**
 * React Bits `Animations/Noise` — lightweight CSS/SVG 4% film-grain overlay.
 * Zero rAF loop, zero canvas allocation, strictly `pointer-events: none`.
 */
export function NoiseOverlay({ opacity = 0.04, className }: NoiseOverlayProps) {
  return (
    <div
      aria-hidden="true"
      style={{
        opacity,
        backgroundImage: NOISE_SVG_DATA_URI,
        backgroundRepeat: 'repeat',
        backgroundSize: '180px 180px',
      }}
      className={cn('pointer-events-none absolute inset-0 select-none mix-blend-soft-light', className)}
    />
  )
}
