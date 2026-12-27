import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { useReducedMotion } from 'motion/react'
import { Check, ChevronsRight } from 'lucide-react'
import { cn } from '@/lib/cn'
import { useReadonly } from '@/components/ui/readonly-context'

export interface SlideCommitProps {
  label?: ReactNode
  doneLabel?: ReactNode
  variant?: 'danger' | 'brand'
  disabled?: boolean
  loading?: boolean
  className?: string
  ariaLabel?: string
  /** Completion threshold ratio (0.5–0.98, default 0.85). */
  threshold?: number
  onConfirm: () => void | Promise<void>
}

/**
 * React Bits `Micro/SlideCommit` — tactile slide-to-confirm rail for destructive actions.
 * Reads `useReadonly()` internally and NEVER accepts `ignoreReadonly` (DESIGN §4.2 / Gate N5).
 * Full keyboard fallback: `ArrowRight` advances 25%, `ArrowLeft` retreats, `Escape` resets.
 */
export function SlideCommit({
  label = '向右滑动以确认',
  doneLabel = '已确认',
  variant = 'danger',
  disabled = false,
  loading = false,
  className,
  ariaLabel = '滑动确认高危操作',
  threshold = 0.85,
  onConfirm,
}: SlideCommitProps) {
  const readonly = useReadonly()
  const reduce = useReducedMotion()
  const locked = Boolean(disabled || loading || readonly)
  const trackRef = useRef<HTMLDivElement>(null)
  const dragStartRef = useRef<{ pointerX: number; maxDist: number } | null>(null)
  const resetTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const mountedRef = useRef(true)

  const [progress, setProgress] = useState(0)
  const [dragging, setDragging] = useState(false)
  const [committed, setCommitted] = useState(false)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      if (resetTimerRef.current) {
        clearTimeout(resetTimerRef.current)
        resetTimerRef.current = null
      }
    }
  }, [])

  const resetSlide = useCallback(() => {
    dragStartRef.current = null
    setDragging(false)
    if (!committed) setProgress(0)
  }, [committed])

  if (locked && !committed && (dragging || progress !== 0)) {
    setDragging(false)
    setProgress(0)
  }
  useEffect(() => {
    if (locked) dragStartRef.current = null
  }, [locked])

  const triggerConfirm = useCallback(async () => {
    if (locked || busy || committed) return
    setProgress(1)
    setCommitted(true)
    setDragging(false)
    try {
      const res = onConfirm()
      if (res && typeof (res as Promise<void>).then === 'function') {
        setBusy(true)
        await res
      }
    } finally {
      if (mountedRef.current) {
        setBusy(false)
        if (resetTimerRef.current) clearTimeout(resetTimerRef.current)
        resetTimerRef.current = setTimeout(() => {
          resetTimerRef.current = null
          if (mountedRef.current) {
            setCommitted(false)
            setProgress(0)
          }
        }, 520)
      }
    }
  }, [busy, committed, locked, onConfirm])

  const getMaxDist = () => {
    const el = trackRef.current
    if (!el) return 180
    return Math.max(80, el.clientWidth - 40)
  }

  const isDanger = variant === 'danger'
  const accentFill = isDanger ? 'bg-[var(--cds-cta-danger-bg)]' : 'bg-[var(--cds-cta-brand-bg)]'

  return (
    <div
      ref={trackRef}
      role="slider"
      tabIndex={locked || busy ? -1 : 0}
      aria-label={ariaLabel}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={Math.round(progress * 100)}
      aria-disabled={locked || busy}
      data-slot="slide-commit"
      data-disabled={locked || busy ? '' : undefined}
      onBlur={resetSlide}
      onKeyDown={(e) => {
        if (locked || busy || committed) return
        if (e.key === 'Escape' || e.key === 'Home') {
          e.preventDefault()
          resetSlide()
        } else if (e.key === 'ArrowRight' && !e.repeat) {
          e.preventDefault()
          const next = Math.min(1, progress + 0.25)
          if (next >= threshold) void triggerConfirm()
          else setProgress(next)
        } else if (e.key === 'ArrowLeft') {
          e.preventDefault()
          setProgress((p) => Math.max(0, p - 0.25))
        }
      }}
      className={cn(
        'relative flex [container-type:inline-size] h-[var(--cds-h-control--lg)] w-full min-w-[200px] select-none items-center overflow-hidden rounded-full bg-[var(--cds-surface-3)] p-1 shadow-[inset_0_0_0_1px_var(--cds-border-strong)] outline-none touch-none',
        'focus-visible:shadow-[var(--cds-focus-shadow)] data-[disabled]:cursor-not-allowed data-[disabled]:opacity-[0.48]',
        className,
      )}
    >
      <div
        aria-hidden="true"
        className={cn('pointer-events-none absolute inset-0 origin-left rounded-full opacity-90', accentFill)}
        style={{
          transform: `scaleX(${Math.max(0, progress)})`,
          transition: reduce || dragging ? 'none' : 'transform 200ms var(--ease-out)',
        }}
      />
      <span
        className={cn(
          'pointer-events-none relative z-10 w-full text-center text-footnote font-medium transition-colors duration-[160ms]',
          progress > 0.52 || committed ? 'text-[var(--cds-on-dark)]' : 'text-[var(--cds-text-secondary)]',
        )}
      >
        {committed ? doneLabel : label}
      </span>
      <span
        aria-hidden="true"
        onPointerDown={(e) => {
          if (locked || busy || committed || e.button !== 0) return
          e.stopPropagation()
          e.currentTarget.setPointerCapture?.(e.pointerId)
          dragStartRef.current = { pointerX: e.clientX, maxDist: getMaxDist() }
          setDragging(true)
        }}
        onPointerMove={(e) => {
          const st = dragStartRef.current
          if (!st || locked || busy || committed) return
          const ratio = Math.min(1, Math.max(0, (e.clientX - st.pointerX) / st.maxDist))
          setProgress(ratio)
        }}
        onPointerUp={(e) => {
          const st = dragStartRef.current
          dragStartRef.current = null
          setDragging(false)
          if (!st || locked || busy || committed) return
          if ((e.clientX - st.pointerX) / st.maxDist >= threshold) void triggerConfirm()
          else setProgress(0)
        }}
        onPointerCancel={resetSlide}
        className={cn(
          'absolute top-1 z-20 inline-flex size-[calc(var(--cds-h-control--lg)-8px)] items-center justify-center rounded-full shadow-panel',
          locked || busy ? 'cursor-not-allowed' : 'cursor-grab active:cursor-grabbing',
          committed || progress > 0.1 ? cn(accentFill, 'text-[var(--cds-on-dark)]') : 'bg-[var(--cds-surface-2)] text-foreground',
        )}
        style={{
          left: 4,
          transform: `translateX(calc(${progress} * (100cqw - var(--cds-h-control--lg) + 8px)))`,
          transition: reduce || dragging ? 'none' : 'transform 220ms var(--ease-out)',
        }}
      >
        {committed ? <Check className="size-4" /> : <ChevronsRight className="size-4" />}
      </span>
    </div>
  )
}
