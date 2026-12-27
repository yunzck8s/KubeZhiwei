// Adapted from React Bits Micro `LatticeLoader` onto KubeZhiwei CDS 4.0 tokens.
// Pure CSS opacity lattice pulse (zero rAF, reduced-motion safe).
import { cn } from '../../lib/cn'

export interface LatticeLoaderProps {
  active?: boolean
  size?: number
  className?: string
  tone?: 'interact' | 'clay' | 'info' | 'muted'
}

const DELAYS = [0, 120, 240, 120, 240, 360, 240, 360, 480]

const TONE_CLASS: Record<NonNullable<LatticeLoaderProps['tone']>, string> = {
  interact: 'bg-[var(--cds-interact)]',
  clay: 'bg-[var(--cds-clay)]',
  info: 'bg-[var(--cds-info)]',
  muted: 'bg-[var(--cds-text-tertiary)]',
}

export function LatticeLoader({
  active = true,
  size = 14,
  tone = 'info',
  className,
}: LatticeLoaderProps) {
  const cell = Math.max(2, Math.floor((size - 4) / 3))
  return (
    <span
      data-cds="LatticeLoader"
      data-active={active ? 'true' : 'false'}
      aria-hidden="true"
      className={cn('inline-grid shrink-0 grid-cols-3 gap-[2px]', className)}
      style={{ width: cell * 3 + 4, height: cell * 3 + 4 }}
    >
      {DELAYS.map((delay, i) => (
        <span
          key={i}
          className={cn(
            'rounded-[1px] transition-opacity duration-200',
            TONE_CLASS[tone],
            active ? 'animate-pulse motion-reduce:animate-none' : 'opacity-30',
          )}
          style={{
            width: cell,
            height: cell,
            animationDelay: active ? `${delay}ms` : undefined,
            animationDuration: active ? '1100ms' : undefined,
          }}
        />
      ))}
    </span>
  )
}
