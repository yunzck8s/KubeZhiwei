import { useCallback, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { useReducedMotion } from 'motion/react'
import { cn } from '@/lib/cn'
import { useReadonly } from '@/components/ui/readonly-context'

export interface HoldButtonProps {
  children: ReactNode
  holdLabel?: ReactNode
  doneLabel?: ReactNode
  /** Hold duration in milliseconds (default 2000ms per Apple WWDC Hold-to-Confirm spec). */
  durationMs?: number
  variant?: 'danger' | 'brand'
  size?: 'sm' | 'md'
  disabled?: boolean
  loading?: boolean
  className?: string
  ariaLabel?: string
  onConfirm: () => void | Promise<void>
}

/**
 * React Bits `Micro/HoldButton` — asymmetric Hold-to-Confirm (`2000ms linear` fill vs `200ms var(--ease-out)` rebound).
 * Reads `useReadonly()` internally and NEVER accepts `ignoreReadonly` (DESIGN §4.2 / Gate N5).
 * Full keyboard fallback: press & hold `Space` or `Enter` to confirm; `Escape` or releasing early cancels cleanly.
 */
export function HoldButton({
  children,
  holdLabel,
  doneLabel,
  durationMs = 2000,
  variant = 'danger',
  size = 'md',
  disabled = false,
  loading = false,
  className,
  ariaLabel,
  onConfirm,
}: HoldButtonProps) {
  const readonly = useReadonly()
  const reduce = useReducedMotion()
  const locked = Boolean(disabled || loading || readonly)
  const [holding, setHolding] = useState(false)
  const [holdStep, setHoldStep] = useState(0)
  const [confirmed, setConfirmed] = useState(false)
  const [busy, setBusy] = useState(false)
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const resetTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const stepIntervalRef = useRef<ReturnType<typeof setInterval> | null>(null)
  const activeRef = useRef(false)
  const mountedRef = useRef(true)

  const clearHoldTimer = useCallback(() => {
    if (timerRef.current) {
      clearTimeout(timerRef.current)
      timerRef.current = null
    }
    if (stepIntervalRef.current) {
      clearInterval(stepIntervalRef.current)
      stepIntervalRef.current = null
    }
  }, [])

  const clearResetTimer = useCallback(() => {
    if (resetTimerRef.current) {
      clearTimeout(resetTimerRef.current)
      resetTimerRef.current = null
    }
  }, [])

  useLayoutEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      clearHoldTimer()
      clearResetTimer()
    }
  }, [clearHoldTimer, clearResetTimer])

  const cancelHold = useCallback(() => {
    activeRef.current = false
    clearHoldTimer()
    if (mountedRef.current) {
      setHolding(false)
      setHoldStep(0)
    }
  }, [clearHoldTimer])

  useLayoutEffect(() => {
    if (locked && activeRef.current) cancelHold()
    window.addEventListener('blur', cancelHold)
    return () => window.removeEventListener('blur', cancelHold)
  }, [locked, cancelHold])

  const finishHold = useCallback(async () => {
    if (!activeRef.current || locked) return
    activeRef.current = false
    clearHoldTimer()
    if (!mountedRef.current) return
    setHolding(false)
    setHoldStep(4)
    setConfirmed(true)
    try {
      const res = onConfirm()
      if (res && typeof (res as Promise<void>).then === 'function') {
        setBusy(true)
        await res
      }
    } finally {
      if (mountedRef.current) {
        setBusy(false)
        clearResetTimer()
        resetTimerRef.current = setTimeout(() => {
          resetTimerRef.current = null
          if (mountedRef.current) {
            setConfirmed(false)
            setHoldStep(0)
          }
        }, 420)
      }
    }
  }, [clearHoldTimer, clearResetTimer, locked, onConfirm])

  const startHold = useCallback(() => {
    if (locked || busy || activeRef.current) return
    activeRef.current = true
    clearResetTimer()
    setConfirmed(false)
    setHolding(true)
    setHoldStep(1)
    clearHoldTimer()
    if (reduce) {
      const stepMs = Math.max(80, Math.floor(durationMs / 4))
      let step = 1
      stepIntervalRef.current = setInterval(() => {
        step = Math.min(4, step + 1)
        if (mountedRef.current) setHoldStep(step)
      }, stepMs)
    }
    timerRef.current = setTimeout(() => {
      void finishHold()
    }, durationMs)
  }, [busy, clearHoldTimer, clearResetTimer, durationMs, finishHold, locked, reduce])

  const isDanger = variant === 'danger'
  const fillBg = isDanger ? 'bg-[var(--cds-cta-danger-bg)]' : 'bg-[var(--cds-cta-brand-bg)]'
  const baseBg = isDanger
    ? 'bg-[var(--cds-tint-error)] text-[var(--cds-error)] shadow-[inset_0_0_0_1px_color-mix(in_srgb,var(--cds-error)_42%,transparent)]'
    : 'bg-[var(--cds-surface-3)] text-[var(--cds-text-primary)] shadow-[inset_0_0_0_1px_var(--cds-border-strong)]'
  const heightCls = size === 'sm' ? 'h-[var(--cds-h-control--sm)] px-3 text-footnote' : 'h-[var(--cds-h-control)] px-4 text-body'

  return (
    <button
      type="button"
      data-slot="hold-button"
      data-holding={holding ? 'true' : undefined}
      disabled={locked || busy}
      aria-disabled={locked || busy}
      aria-label={ariaLabel}
      aria-busy={busy || loading || undefined}
      onPointerDown={(e) => {
        if (e.button !== 0) return
        e.currentTarget.setPointerCapture?.(e.pointerId)
        startHold()
      }}
      onPointerMove={(e) => {
        if (!activeRef.current) return
        // 指针捕获时浏览器不会在越界时立即派发 pointerleave。
        const rect = e.currentTarget.getBoundingClientRect()
        if (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom) cancelHold()
      }}
      onPointerUp={cancelHold}
      onPointerCancel={cancelHold}
      onLostPointerCapture={cancelHold}
      onPointerLeave={cancelHold}
      onKeyDown={(e) => {
        if (e.key === 'Escape') {
          cancelHold()
          return
        }
        if ((e.key === ' ' || e.key === 'Enter') && !e.repeat && !e.nativeEvent.isComposing && e.keyCode !== 229) {
          e.preventDefault()
          startHold()
        }
      }}
      onKeyUp={(e) => {
        if (e.key === ' ' || e.key === 'Enter') cancelHold()
      }}
      onBlur={cancelHold}
      onContextMenu={(e) => {
        if (holding) e.preventDefault()
      }}
      className={cn(
        'relative inline-flex select-none items-center justify-center overflow-hidden rounded-cds font-medium outline-none touch-none',
        'focus-visible:shadow-[var(--cds-focus-shadow)] disabled:cursor-not-allowed disabled:opacity-[0.48]',
        baseBg,
        heightCls,
        className,
      )}
    >
      <span
        aria-hidden="true"
        className={cn(
          'pointer-events-none absolute inset-0',
          reduce && holding && !confirmed && !busy ? 'bottom-0 top-auto h-[3px]' : '',
          fillBg,
        )}
        style={
          reduce && holding && !confirmed && !busy
            ? { width: `${Math.min(100, holdStep * 25)}%`, transition: 'none' }
            : {
                clipPath: confirmed || busy || (!reduce && holding) ? 'inset(0 0% 0 0)' : 'inset(0 100% 0 0)',
                transition: reduce
                  ? 'none'
                  : holding
                    ? `clip-path ${durationMs}ms linear`
                    : 'clip-path 200ms var(--ease-out)',
              }
        }
      />
      <span
        className={cn(
          'relative z-10 inline-flex items-center gap-1.5 whitespace-nowrap transition-colors duration-[160ms]',
          (confirmed || busy || (!reduce && holding)) && 'text-[var(--cds-on-dark)]',
        )}
      >
        {confirmed ? (doneLabel ?? children) : holding ? (holdLabel ?? children) : children}
      </span>
      <span className="sr-only" aria-live="polite">
        {readonly
          ? '只读模式已锁定'
          : holding
            ? `长按确认中，保持 ${Math.round(durationMs / 1000)} 秒`
            : confirmed
              ? '已确认执行'
              : `按住 ${Math.round(durationMs / 1000)} 秒或按住空格/回车键确认`}
      </span>
    </button>
  )
}
