import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type ChangeEvent,
  type CompositionEvent,
  type KeyboardEvent,
  type RefObject,
} from 'react'
import { AnimatePresence, motion, useReducedMotion } from 'motion/react'
import { ArrowRight } from 'lucide-react'
import { cn } from '@/lib/cn'
import { EASE_OUT_APPLE } from '@/lib/motion'

export interface PlaceholdersAndVanishInputProps {
  placeholders: string[]
  value: string
  onChange: (value: string) => void
  onSubmit?: (value: string) => void
  onKeyDown?: (e: KeyboardEvent<HTMLInputElement>) => void
  onCompositionStart?: (e: CompositionEvent<HTMLInputElement>) => void
  onCompositionEnd?: (e: CompositionEvent<HTMLInputElement>) => void
  inputRef?: RefObject<HTMLInputElement | null>
  ariaLabel?: string
  ariaActiveDescendant?: string
  ariaControls?: string
  ariaExpanded?: boolean
  role?: string
  autoFocus?: boolean
  className?: string
  inputClassName?: string
  placeholderClassName?: string
  cycleIntervalMs?: number
  showSubmitButton?: boolean
  vanishOnSubmit?: boolean
}

interface Particle {
  x: number
  y: number
  r: number
  color: string
  vx: number
  vy: number
  alpha: number
}

/**
 * Clean Aceternity `placeholders-and-vanish-input` adaptation for KubeZhiwei CDS 4.0.
 * - Uses `lucide-react` (zero `@tabler/icons-react`).
 * - Always attaches `data-cds-bare-input=""` on its `<input>` to satisfy bare-input focus shield contract.
 * - Pauses placeholder rotation when `document.hidden` or `prefers-reduced-motion`.
 */
export function PlaceholdersAndVanishInput({
  placeholders,
  value,
  onChange,
  onSubmit,
  onKeyDown,
  onCompositionStart,
  onCompositionEnd,
  inputRef: externalRef,
  ariaLabel,
  ariaActiveDescendant,
  ariaControls,
  ariaExpanded,
  role,
  autoFocus = false,
  className,
  inputClassName,
  placeholderClassName,
  cycleIntervalMs = 3400,
  showSubmitButton = false,
  vanishOnSubmit = false,
}: PlaceholdersAndVanishInputProps) {
  const reduce = useReducedMotion()
  const [placeholderIdx, setPlaceholderIdx] = useState(0)
  const [animating, setAnimating] = useState(false)
  const internalRef = useRef<HTMLInputElement | null>(null)
  const canvasRef = useRef<HTMLCanvasElement | null>(null)
  const rafRef = useRef<number | null>(null)
  const activeRef = externalRef ?? internalRef

  useEffect(() => {
    if (placeholders.length <= 1 || value.length > 0 || reduce) return
    let timerId: number | null = null
    const tick = () => {
      if (typeof document !== 'undefined' && document.hidden) return
      setPlaceholderIdx((prev) => (prev + 1) % placeholders.length)
    }
    const start = () => {
      if (timerId !== null) window.clearInterval(timerId)
      timerId = window.setInterval(tick, cycleIntervalMs)
    }
    const onVisibility = () => {
      if (document.hidden && timerId !== null) {
        window.clearInterval(timerId)
        timerId = null
      } else if (!document.hidden && timerId === null) {
        start()
      }
    }
    start()
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      if (timerId !== null) window.clearInterval(timerId)
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [placeholders.length, value.length, reduce, cycleIntervalMs])

  useEffect(() => {
    return () => {
      if (rafRef.current !== null) cancelAnimationFrame(rafRef.current)
    }
  }, [])

  const runVanish = useCallback(
    (text: string) => {
      const canvas = canvasRef.current
      const input = activeRef.current
      if (!canvas || !input || reduce || !text.trim()) {
        onSubmit?.(text)
        return
      }
      const ctx = canvas.getContext('2d')
      if (!ctx) {
        onSubmit?.(text)
        return
      }
      const w = Math.max(240, Math.round(input.clientWidth || 320))
      const h = Math.max(32, Math.round(input.clientHeight || 36))
      canvas.width = w
      canvas.height = h
      ctx.clearRect(0, 0, w, h)
      const cs = window.getComputedStyle(input)
      ctx.font = `${cs.fontWeight || '400'} ${cs.fontSize || '15px'} ${cs.fontFamily || 'sans-serif'}`
      ctx.fillStyle = cs.color || '#e8edf5'
      ctx.textBaseline = 'middle'
      ctx.fillText(text, 0, h / 2)

      let imageData: ImageData
      try {
        imageData = ctx.getImageData(0, 0, w, h)
      } catch {
        onSubmit?.(text)
        return
      }
      const particles: Particle[] = []
      const data = imageData.data
      for (let y = 0; y < h; y += 2) {
        for (let x = 0; x < w; x += 2) {
          const idx = (y * w + x) * 4
          if (data[idx + 3] > 90) {
            particles.push({
              x,
              y,
              r: 1 + Math.random() * 0.9,
              color: `rgba(${data[idx]}, ${data[idx + 1]}, ${data[idx + 2]}, 1)`,
              vx: -0.6 + Math.random() * 2.2,
              vy: (Math.random() - 0.5) * 1.4,
              alpha: 1,
            })
          }
        }
      }

      if (particles.length === 0) {
        onSubmit?.(text)
        return
      }

      setAnimating(true)
      const step = () => {
        ctx.clearRect(0, 0, w, h)
        let alive = 0
        for (const p of particles) {
          p.x += p.vx
          p.y += p.vy
          p.alpha -= 0.045
          if (p.alpha <= 0) continue
          alive++
          ctx.globalAlpha = p.alpha
          ctx.fillStyle = p.color
          ctx.fillRect(p.x, p.y, p.r, p.r)
        }
        ctx.globalAlpha = 1
        if (alive > 0) {
          rafRef.current = requestAnimationFrame(step)
        } else {
          rafRef.current = null
          setAnimating(false)
          ctx.clearRect(0, 0, w, h)
          onSubmit?.(text)
        }
      }
      rafRef.current = requestAnimationFrame(step)
    },
    [activeRef, onSubmit, reduce],
  )

  const handleChange = (e: ChangeEvent<HTMLInputElement>) => {
    if (animating) return
    onChange(e.target.value)
  }

  const handleTriggerSubmit = () => {
    if (animating || !value.trim()) return
    if (vanishOnSubmit && !reduce) runVanish(value)
    else onSubmit?.(value)
  }

  const currentPlaceholder = placeholders[placeholderIdx % Math.max(1, placeholders.length)] ?? ''

  return (
    <div className={cn('relative flex min-w-0 flex-1 items-center', className)}>
      <canvas
        ref={canvasRef}
        aria-hidden="true"
        className={cn(
          'pointer-events-none absolute inset-y-0 left-0 h-full w-full',
          animating ? 'opacity-100' : 'opacity-0',
        )}
      />
      <input
        ref={activeRef}
        data-cds-bare-input=""
        type="text"
        value={value}
        onChange={handleChange}
        onKeyDown={onKeyDown}
        onCompositionStart={onCompositionStart}
        onCompositionEnd={onCompositionEnd}
        autoFocus={autoFocus}
        aria-label={ariaLabel}
        aria-activedescendant={ariaActiveDescendant}
        aria-controls={ariaControls}
        aria-expanded={ariaExpanded}
        role={role}
        autoComplete="off"
        spellCheck={false}
        className={cn(
          'relative z-10 w-full min-w-0 border-0 bg-transparent text-[var(--cds-text-primary)] outline-none shadow-none',
          animating && 'text-transparent',
          inputClassName,
        )}
        style={{
          border: 'none',
          outline: 'none',
          boxShadow: 'none',
          background: 'transparent',
          fontSize: 15,
          fontFamily: 'var(--font-anthropic-sans)',
        }}
      />
      <div
        aria-hidden="true"
        className={cn(
          'pointer-events-none absolute inset-y-0 left-0 right-0 flex items-center overflow-hidden',
          placeholderClassName,
        )}
      >
        <AnimatePresence mode="wait" initial={false}>
          {!value && currentPlaceholder ? (
            <motion.span
              key={`ph-${placeholderIdx}-${currentPlaceholder}`}
              initial={reduce ? { opacity: 1 } : { opacity: 0, y: 5 }}
              animate={{ opacity: 1, y: 0 }}
              exit={reduce ? { opacity: 0 } : { opacity: 0, y: -5 }}
              transition={reduce ? { duration: 0 } : { duration: 0.22, ease: EASE_OUT_APPLE }}
              className="truncate text-[var(--cds-text-muted)]"
              style={{ fontSize: 14 }}
            >
              {currentPlaceholder}
            </motion.span>
          ) : null}
        </AnimatePresence>
      </div>
      {showSubmitButton ? (
        <button
          type="button"
          onClick={handleTriggerSubmit}
          disabled={!value.trim() || animating}
          aria-label="提交"
          className="ml-2 inline-flex h-7 w-7 flex-none cursor-pointer items-center justify-center rounded-full border-0 bg-[var(--cds-cta-bg)] text-[var(--cds-cta-text)] transition-opacity disabled:cursor-not-allowed disabled:opacity-35"
        >
          <ArrowRight size={14} />
        </button>
      ) : null}
    </div>
  )
}
