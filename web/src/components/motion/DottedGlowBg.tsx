import { useEffect, useRef } from 'react'
import { cn } from '@/lib/cn'

export interface DottedGlowBgProps {
  /** Spacing between dots in CSS px. */
  gap?: number
  /** Base dot radius in CSS px. */
  radius?: number
  /** Static / calm mode disables pulsing animation loop. */
  calm?: boolean
  /** CSS var read for glowing dots. */
  glowColorVar?: string
  /** Fallback hex for glow color. */
  glowFallbackHex?: string
  className?: string
}

function parseColor(raw: string, fallback: string): [number, number, number] {
  const s = (raw || fallback).trim()
  if (s.startsWith('#')) {
    const h = s.slice(1)
    if (h.length >= 6) {
      const r = parseInt(h.slice(0, 2), 16)
      const g = parseInt(h.slice(2, 4), 16)
      const b = parseInt(h.slice(4, 6), 16)
      if ([r, g, b].every(Number.isFinite)) return [r, g, b]
    }
  }
  const m = /rgba?\(\s*([\d.]+)[,\s]+([\d.]+)[,\s]+([\d.]+)/i.exec(s)
  if (m) return [Number(m[1]), Number(m[2]), Number(m[3])]
  return [16, 152, 173]
}

/**
 * Zero-WebGL Aceternity `dotted-glow-background` adapted to KubeZhiwei CDS 4.0 tokens.
 * - Uses Canvas2D radial dot matrix with subtle breathing glow accents.
 * - Automatically falls back to a crisp static dot frame under `calm`, `prefers-reduced-motion`, or hidden tabs.
 */
export function DottedGlowBg({
  gap = 22,
  radius = 1.15,
  calm = false,
  glowColorVar = '--cds-interact',
  glowFallbackHex = '#1098AD',
  className,
}: DottedGlowBgProps) {
  const canvasRef = useRef<HTMLCanvasElement>(null)
  const calmRef = useRef(calm)
  const syncRef = useRef<(() => void) | null>(null)

  useEffect(() => {
    calmRef.current = calm
    syncRef.current?.()
  }, [calm])

  useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas) return
    const ctx = canvas.getContext('2d')
    if (!ctx) return

    let width = 0
    let height = 0
    let rafId = 0
    let phase = 0
    let disposed = false

    interface DotNode {
      x: number
      y: number
      seed: number
      speed: number
    }
    let dots: DotNode[] = []

    const motionQuery =
      typeof window.matchMedia === 'function' ? window.matchMedia('(prefers-reduced-motion: reduce)') : null

    const isAnimated = () => !disposed && !calmRef.current && !(motionQuery?.matches ?? false) && !document.hidden

    const buildDots = () => {
      dots = []
      const cols = Math.ceil(width / gap) + 1
      const rows = Math.ceil(height / gap) + 1
      for (let r = 0; r < rows; r += 1) {
        for (let c = 0; c < cols; c += 1) {
          const hash = Math.sin(r * 127.1 + c * 311.7) * 43758.5453
          const seed = hash - Math.floor(hash)
          dots.push({
            x: c * gap + (r % 2 === 0 ? 0 : gap * 0.5),
            y: r * gap,
            seed,
            speed: 0.45 + seed * 0.75,
          })
        }
      }
    }

    const resize = () => {
      const parent = canvas.parentElement
      const dpr = Math.min(window.devicePixelRatio || 1, 2)
      width = parent ? parent.clientWidth : window.innerWidth
      height = parent ? parent.clientHeight : window.innerHeight
      canvas.width = Math.max(1, Math.floor(width * dpr))
      canvas.height = Math.max(1, Math.floor(height * dpr))
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
      buildDots()
    }

    let cachedTheme: { isDark: boolean; rgb: [number, number, number] } = {
      isDark: document.documentElement.dataset.mode === 'dark',
      rgb: parseColor(glowFallbackHex, glowFallbackHex),
    }

    const refreshTheme = () => {
      const isDark = document.documentElement.dataset.mode === 'dark'
      const glowRaw = getComputedStyle(document.documentElement).getPropertyValue(glowColorVar).trim()
      cachedTheme = { isDark, rgb: parseColor(glowRaw, glowFallbackHex) }
    }

    refreshTheme()

    const draw = (animate: boolean) => {
      if (width <= 0 || height <= 0) return
      if (animate) phase += 0.014

      ctx.clearRect(0, 0, width, height)
      const { isDark, rgb: [gr, gg, gb] } = cachedTheme
      const baseRgb = isDark ? '232, 237, 245' : '15, 23, 42'
      const baseAlpha = isDark ? 0.08 : 0.09

      // Subtle atmospheric radial wash anchored left-center
      const wash = ctx.createRadialGradient(
        width * 0.3,
        height * 0.44,
        0,
        width * 0.3,
        height * 0.44,
        Math.max(width, height) * 0.52,
      )
      wash.addColorStop(0, `rgba(${gr}, ${gg}, ${gb}, ${isDark ? 0.1 : 0.06})`)
      wash.addColorStop(1, 'rgba(0, 0, 0, 0)')
      ctx.fillStyle = wash
      ctx.fillRect(0, 0, width, height)

      for (let i = 0; i < dots.length; i += 1) {
        const d = dots[i]
        const dx = (d.x - width * 0.32) / Math.max(1, width * 0.58)
        const dy = (d.y - height * 0.48) / Math.max(1, height * 0.62)
        const mask = Math.max(0, 1 - (dx * dx + dy * dy))
        if (mask <= 0.04) continue

        const wave = 0.5 + 0.5 * Math.sin(phase * d.speed + d.seed * Math.PI * 2)
        const isGlowing = d.seed > 0.78 && wave > 0.55

        if (isGlowing) {
          const glowAlpha = (wave - 0.55) * 0.9 * mask * (isDark ? 0.52 : 0.34)
          ctx.fillStyle = `rgba(${gr}, ${gg}, ${gb}, ${glowAlpha})`
          ctx.beginPath()
          ctx.arc(d.x, d.y, radius * 1.45, 0, Math.PI * 2)
          ctx.fill()
        } else {
          ctx.fillStyle = `rgba(${baseRgb}, ${baseAlpha * mask})`
          ctx.beginPath()
          ctx.arc(d.x, d.y, radius, 0, Math.PI * 2)
          ctx.fill()
        }
      }
    }

    const stopLoop = () => {
      if (rafId) {
        cancelAnimationFrame(rafId)
        rafId = 0
      }
    }

    const tick = () => {
      if (!isAnimated()) {
        stopLoop()
        draw(false)
        return
      }
      draw(true)
      rafId = requestAnimationFrame(tick)
    }

    const syncLoop = () => {
      stopLoop()
      if (isAnimated()) {
        rafId = requestAnimationFrame(tick)
      } else {
        draw(false)
      }
    }

    syncRef.current = syncLoop
    resize()
    syncLoop()

    const parentEl = canvas.parentElement
    let ro: ResizeObserver | null = null
    if (typeof ResizeObserver !== 'undefined' && parentEl) {
      ro = new ResizeObserver(() => {
        resize()
        draw(false)
      })
      ro.observe(parentEl)
    }

    const mo = new MutationObserver(() => {
      refreshTheme()
      draw(false)
    })
    mo.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ['data-mode', 'data-accent', 'class'],
    })

    document.addEventListener('visibilitychange', syncLoop)
    motionQuery?.addEventListener('change', syncLoop)

    return () => {
      disposed = true
      syncRef.current = null
      stopLoop()
      ro?.disconnect()
      mo.disconnect()
      document.removeEventListener('visibilitychange', syncLoop)
      motionQuery?.removeEventListener('change', syncLoop)
    }
  }, [gap, radius, glowColorVar, glowFallbackHex])

  return (
    <canvas
      ref={canvasRef}
      aria-hidden="true"
      className={cn('pointer-events-none absolute inset-0 block size-full', className)}
    />
  )
}
