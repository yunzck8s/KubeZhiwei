// Adapted from Cult UI `intro-disclosure` (MIT) onto KubeZhiwei CDS 4.0 tokens.
// Persists dismissal in localStorage and supports keyboard navigation.
import { useState } from 'react'
import { ChevronRight, Sparkles, X } from 'lucide-react'
import { cn } from '../../lib/cn'

export interface IntroDisclosureStep {
  key: string
  title: string
  desc: string
  shortcut?: string
}

export interface IntroDisclosureProps {
  storageKey: string
  title?: string
  steps: readonly IntroDisclosureStep[]
  className?: string
  onDismiss?: () => void
}

function readDismissed(storageKey: string): boolean {
  if (typeof window === 'undefined') return false
  try {
    return window.localStorage.getItem(storageKey) === '1'
  } catch {
    return false
  }
}

function writeDismissed(storageKey: string): void {
  if (typeof window === 'undefined') return
  try {
    window.localStorage.setItem(storageKey, '1')
  } catch {
    // ignore quota / private mode failures
  }
}

export function IntroDisclosure({
  storageKey,
  title = '快速上手知微工作台',
  steps,
  className,
  onDismiss,
}: IntroDisclosureProps) {
  const [dismissed, setDismissed] = useState<boolean>(() => readDismissed(storageKey))
  const [prevKey, setPrevKey] = useState(storageKey)
  if (prevKey !== storageKey) {
    setPrevKey(storageKey)
    setDismissed(readDismissed(storageKey))
  }
  const [open, setOpen] = useState(false)
  const [activeIndex, setActiveIndex] = useState(0)

  if (dismissed || steps.length === 0) return null

  const current = steps[Math.min(activeIndex, steps.length - 1)]

  const handleDismiss = () => {
    writeDismissed(storageKey)
    setDismissed(true)
    onDismiss?.()
  }

  return (
    <div
      data-cds="IntroDisclosure"
      className={cn(
        'w-full rounded-[12px] bg-[var(--cds-surface-2)] ring-1 ring-[var(--cds-border-subtle)] text-left overflow-hidden',
        className,
      )}
    >
      <div className="flex items-center justify-between gap-2 px-3 py-2">
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          aria-expanded={open}
          className="flex min-w-0 flex-1 items-center gap-2 border-0 bg-transparent p-0 text-left text-footnote font-medium text-[var(--cds-text-secondary)] hover:text-[var(--cds-text-primary)] cursor-pointer"
        >
          <Sparkles size={13} className="shrink-0 text-[var(--cds-clay)]" aria-hidden="true" />
          <span className="truncate">{title}</span>
          <ChevronRight
            size={13}
            aria-hidden="true"
            className={cn(
              'shrink-0 text-[var(--cds-text-muted)] transition-transform duration-150',
              open && 'rotate-90',
            )}
          />
        </button>
        <button
          type="button"
          onClick={handleDismiss}
          aria-label="不再提示快速上手指引"
          title="关闭指引"
          className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[6px] border-0 bg-transparent text-[var(--cds-text-muted)] hover:bg-[var(--cds-surface-3)] hover:text-[var(--cds-text-primary)] cursor-pointer"
        >
          <X size={12} aria-hidden="true" />
        </button>
      </div>

      <div className="cds-grid-collapse" data-open={open} inert={!open}>
        <div className="cds-grid-collapse-inner">
          <div className="grid grid-cols-1 sm:grid-cols-[180px_1fr] gap-2 border-t border-[var(--cds-border-subtle)] p-2.5">
            <div className="flex flex-col gap-0.5" role="tablist" aria-label={title}>
              {steps.map((step, i) => (
                <button
                  key={step.key}
                  type="button"
                  role="tab"
                  aria-selected={i === activeIndex}
                  onClick={() => setActiveIndex(i)}
                  className={cn(
                    'flex items-center justify-between gap-2 rounded-[8px] border-0 px-2.5 py-1.5 text-left text-footnote cursor-pointer transition-colors',
                    i === activeIndex
                      ? 'bg-[var(--cds-tint-interact)] font-medium text-[var(--cds-interact-text)]'
                      : 'bg-transparent text-[var(--cds-text-secondary)] hover:bg-[var(--cds-surface-3)]',
                  )}
                >
                  <span className="truncate">{step.title}</span>
                  {step.shortcut && (
                    <kbd className="shrink-0 rounded-[4px] bg-[var(--cds-surface-3)] px-1 py-0.5 font-mono text-[11px] text-[var(--cds-text-tertiary)]">
                      {step.shortcut}
                    </kbd>
                  )}
                </button>
              ))}
            </div>
            <div className="flex flex-col justify-between gap-2 rounded-[8px] bg-[var(--cds-surface-3)] px-3 py-2.5">
              <div>
                <div className="text-body font-medium text-[var(--cds-text-primary)]">
                  {current.title}
                </div>
                <p className="m-0 mt-1 text-footnote leading-relaxed text-[var(--cds-text-secondary)]">
                  {current.desc}
                </p>
              </div>
              <div className="flex items-center justify-between gap-2 pt-1">
                <span className="text-caption tabular-nums text-[var(--cds-text-muted)]">
                  {activeIndex + 1} / {steps.length}
                </span>
                <div className="flex items-center gap-1.5">
                  {activeIndex < steps.length - 1 ? (
                    <button
                      type="button"
                      onClick={() => setActiveIndex((i) => Math.min(steps.length - 1, i + 1))}
                      className="rounded-[6px] border-0 bg-[var(--cds-surface-4)] px-2.5 py-1 text-caption font-medium text-[var(--cds-text-primary)] hover:bg-[var(--cds-fill-secondary-hover)] cursor-pointer"
                    >
                      下一步
                    </button>
                  ) : (
                    <button
                      type="button"
                      onClick={handleDismiss}
                      className="rounded-[6px] border-0 bg-[var(--cds-cta-bg)] px-2.5 py-1 text-caption font-medium text-[var(--cds-cta-text)] hover:bg-[var(--cds-cta-hover)] cursor-pointer"
                    >
                      知道了
                    </button>
                  )}
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}
