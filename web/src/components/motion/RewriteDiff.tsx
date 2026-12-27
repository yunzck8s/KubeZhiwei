// Adapted from React Bits Micro `RewriteDiff` onto KubeZhiwei CDS 4.0 tokens.
// Post-stream hunk review bar allowing per-hunk accept, reject, and undo.
import { Check, RotateCcw, X } from 'lucide-react'
import { cn } from '../../lib/cn'

export type HunkDecision = 'accepted' | 'rejected'

export interface RewriteDiffProps {
  hunkIndex: number
  decision?: HunkDecision
  disabled?: boolean
  onAccept: (hunkIndex: number) => void
  onReject: (hunkIndex: number) => void
  onUndo: (hunkIndex: number) => void
  className?: string
}

export function RewriteDiff({
  hunkIndex,
  decision,
  disabled = false,
  onAccept,
  onReject,
  onUndo,
  className,
}: RewriteDiffProps) {
  return (
    <div
      data-cds="RewriteDiff"
      data-decision={decision ?? 'pending'}
      className={cn(
        'inline-flex items-center gap-1 rounded-[7px] bg-[var(--cds-surface-3)] px-1.5 py-0.5 ring-1 ring-[var(--cds-border-subtle)]',
        className,
      )}
    >
      {decision ? (
        <>
          <span
            className={cn(
              'text-[11px] font-medium px-1',
              decision === 'accepted' ? 'text-[var(--cds-success)]' : 'text-[var(--cds-text-tertiary)]',
            )}
          >
            {decision === 'accepted' ? '已接受' : '已忽略'}
          </span>
          <button
            type="button"
            disabled={disabled}
            onClick={() => onUndo(hunkIndex)}
            aria-label={`撤销第 ${hunkIndex + 1} 处变更决定`}
            title="撤销"
            className="inline-flex h-5 items-center gap-0.5 rounded-[5px] border-0 bg-transparent px-1 text-[11px] text-[var(--cds-text-secondary)] hover:bg-[var(--cds-surface-4)] cursor-pointer disabled:opacity-50"
          >
            <RotateCcw size={10} aria-hidden="true" />
            <span>撤销</span>
          </button>
        </>
      ) : (
        <>
          <button
            type="button"
            disabled={disabled}
            onClick={() => onAccept(hunkIndex)}
            aria-label={`接受第 ${hunkIndex + 1} 处变更`}
            className="inline-flex h-5 items-center gap-0.5 rounded-[5px] border-0 bg-[var(--cds-tint-success)] px-1.5 text-[11px] font-medium text-[var(--cds-success)] hover:opacity-90 cursor-pointer disabled:opacity-50"
          >
            <Check size={10} aria-hidden="true" />
            <span>接受</span>
          </button>
          <button
            type="button"
            disabled={disabled}
            onClick={() => onReject(hunkIndex)}
            aria-label={`忽略第 ${hunkIndex + 1} 处变更`}
            className="inline-flex h-5 items-center gap-0.5 rounded-[5px] border-0 bg-transparent px-1.5 text-[11px] text-[var(--cds-text-secondary)] hover:bg-[var(--cds-tint-error)] hover:text-[var(--cds-error)] cursor-pointer disabled:opacity-50"
          >
            <X size={10} aria-hidden="true" />
            <span>忽略</span>
          </button>
        </>
      )}
    </div>
  )
}
