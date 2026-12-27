import { useEffect, useState } from 'react'
import { useReducedMotion } from 'motion/react'
import { cn } from '@/lib/cn'

export interface DecryptedTextProps {
  text: string
  /** Scramble duration per step in ms. */
  speed?: number
  /** Disable animation explicitly (e.g., calm mode). */
  disabled?: boolean
  className?: string
}

const GLYPHS = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789·/-:'

/**
 * React Bits `TextAnimations/DecryptedText` — one-shot ops-telemetry reveal on mount.
 * Strictly NEVER loops and resolves immediately under `prefers-reduced-motion` or `disabled`.
 */
export function DecryptedText({
  text,
  speed = 24,
  disabled = false,
  className,
}: DecryptedTextProps) {
  const reduced = Boolean(useReducedMotion())
  const staticMode = disabled || reduced
  const [display, setDisplay] = useState(() => text)

  useEffect(() => {
    if (staticMode) return

    let revealed = 0
    let step = 0
    const totalLen = text.length
    const maxSteps = Math.max(8, Math.min(26, totalLen + 6))

    const timer = window.setInterval(() => {
      step += 1
      revealed = Math.floor((step / maxSteps) * totalLen)
      if (step >= maxSteps) {
        window.clearInterval(timer)
        setDisplay(text)
        return
      }
      const next = text
        .split('')
        .map((ch, idx) => {
          if (ch === ' ' || ch === '·' || ch === '—' || ch === '，' || ch === '。') return ch
          if (idx < revealed) return ch
          const code = (idx * 17 + step * 31) % GLYPHS.length
          return GLYPHS[code]
        })
        .join('')
      setDisplay(next)
    }, speed)

    return () => window.clearInterval(timer)
  }, [text, speed, staticMode])

  return (
    <span className={cn('tabular-nums', className)} aria-label={text}>
      <span aria-hidden="true">{staticMode ? text : display}</span>
    </span>
  )
}
