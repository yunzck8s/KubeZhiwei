// Adapted from React Bits Micro `SourceStack` onto KubeZhiwei CDS 4.0 tokens.
// Aggregates K8s resources, logs, alerts, and workspace file references into compact pills.
import { useState } from 'react'
import { ChevronRight, FileCode2, FileText, ScrollText, Server } from 'lucide-react'
import { cn } from '../../lib/cn'

export type SourceStackKind = 'resource' | 'log' | 'alert' | 'file'

export interface SourceStackItem {
  id: string
  label: string
  detail?: string
  kind: SourceStackKind
  href?: string
  path?: string
}

export interface SourceStackProps {
  items: readonly SourceStackItem[]
  onSelect?: (item: SourceStackItem) => void
  className?: string
  maxVisible?: number
  collapsible?: boolean
}

function kindIcon(kind: SourceStackKind) {
  switch (kind) {
    case 'resource':
      return <Server size={11} aria-hidden="true" />
    case 'log':
      return <ScrollText size={11} aria-hidden="true" />
    case 'alert':
      return <FileText size={11} aria-hidden="true" />
    default:
      return <FileCode2 size={11} aria-hidden="true" />
  }
}

export function SourceStack({
  items,
  onSelect,
  className,
  maxVisible = 6,
  collapsible = false,
}: SourceStackProps) {
  const [open, setOpen] = useState(!collapsible)

  if (items.length === 0) return null
  const visible = items.slice(0, maxVisible)
  const overflow = items.length - visible.length

  return (
    <div
      data-cds="SourceStack"
      className={cn('flex flex-wrap items-center gap-1.5', className)}
      role="group"
      aria-label="排查溯源证据"
    >
      {collapsible ? (
        <button
          type="button"
          aria-expanded={open}
          onClick={() => setOpen((v) => !v)}
          className="inline-flex items-center gap-1 rounded-[6px] border-0 bg-[var(--cds-surface-2)] px-2 py-0.5 text-[11px] font-medium text-[var(--cds-text-secondary)] hover:bg-[var(--cds-surface-3)] hover:text-[var(--cds-text-primary)] cursor-pointer transition-colors motion-reduce:transition-none tabular-nums"
        >
          <ScrollText size={11} aria-hidden="true" />
          <span>溯源 {items.length} 项</span>
          <ChevronRight
            size={10}
            aria-hidden="true"
            className={cn('transition-transform duration-150 motion-reduce:transition-none', open && 'rotate-90')}
          />
        </button>
      ) : (
        <span className="text-[11px] font-medium text-[var(--cds-text-muted)] shrink-0">溯源</span>
      )}

      {open && (
        <>
          {visible.map((item) => {
            const clickable = Boolean(onSelect && (item.path || item.href))
            const title = item.detail ?? item.label
            const cls = cn(
              'inline-flex max-w-[280px] items-center gap-1 rounded-[6px] border-0 px-1.5 py-0.5 text-[11px] text-[var(--cds-text-secondary)]',
              'bg-[var(--cds-surface-3)] ring-1 ring-[var(--cds-border-subtle)]',
              clickable ? 'cursor-pointer hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)]' : 'cursor-default',
            )
            const content = (
              <>
                <span className="shrink-0 text-[var(--cds-text-tertiary)]">{kindIcon(item.kind)}</span>
                <span className="truncate">{item.label}</span>
              </>
            )
            return clickable ? (
              <button
                key={item.id}
                type="button"
                onClick={() => onSelect?.(item)}
                title={title}
                className={cls}
              >
                {content}
              </button>
            ) : (
              <span key={item.id} title={title} className={cls}>
                {content}
              </span>
            )
          })}
          {overflow > 0 && (
            <span className="rounded-[6px] bg-[var(--cds-surface-3)] px-1.5 py-0.5 text-[11px] tabular-nums text-[var(--cds-text-muted)]">
              +{overflow}
            </span>
          )}
        </>
      )}
    </div>
  )
}
