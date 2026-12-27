// Adapted from React Bits Micro `ThoughtLine` onto KubeZhiwei CDS 4.0 tokens.
// Matte active vertical rail indicator for live reasoning (zero blur, opacity-only pulse).
import { cn } from '../../lib/cn'

export interface ThoughtLineProps {
  active?: boolean
  label?: string
  durationText?: string
  className?: string
}

export function ThoughtLine({
  active = false,
  label,
  durationText,
  className,
}: ThoughtLineProps) {
  return (
    <span
      data-cds="ThoughtLine"
      data-active={active ? 'true' : 'false'}
      className={cn('inline-flex items-center gap-2 min-w-0', className)}
    >
      <span
        aria-hidden="true"
        className={cn(
          'h-3.5 w-[2px] shrink-0 rounded-full',
          active
            ? 'bg-[var(--cds-clay)] animate-pulse motion-reduce:animate-none'
            : 'bg-[var(--cds-border-strong)]',
        )}
      />
      {label && (
        <span className="truncate text-footnote text-[var(--cds-text-secondary)]">
          {label}
        </span>
      )}
      {durationText && (
        <span className="shrink-0 text-caption tabular-nums text-[var(--cds-text-muted)]">
          {durationText}
        </span>
      )}
    </span>
  )
}
