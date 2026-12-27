// 思考强度光柱内高分屏 Canvas 2D 粒子、反射冲击波与极高档闪电渲染层 (EffortParticleCanvas)
// - 严格挂载并裁剪于 <Slider.Indicator>（overflow: hidden; border-radius: inherit），绝不溢出光柱外
// - 实时耦合弹簧滑块瞬时速度（springCenterMV.getVelocity()），产生升档抽吸、降档挤压与刹停反射冲击波
// - 遵循 prefers-reduced-motion：减弱动效时仅绘制单帧静态粒子（极高档附带一条静态闪电），不启动动画循环
import { useEffect, useRef } from 'react'
import type { RefObject } from 'react'
import type { MotionValue } from 'motion/react'
import type { Effort } from '../../api/ai'
import {
  applyMomentumImpulse,
  EFFORT_PARTICLE_PROFILE,
  generateLightningBolt,
  spawnAmbientParticle,
  spawnBurstParticles,
  spawnShockwave,
  spawnTrailParticle,
  stepEffortParticles,
  stepShockwaves,
} from '../../lib/effortParticles'
import type {
  EffortParticle,
  EffortParticleBounds,
  EffortShockwave,
  LightningBolt,
  LightningPoint,
} from '../../lib/effortParticles'

interface Props {
  trackRef: RefObject<HTMLDivElement | null>
  indicatorRef: RefObject<HTMLDivElement | null>
  effort: Effort
  active: boolean
  dragging: boolean
  burstNonce: number
  springCenterMV?: MotionValue<number>
  switchDelta?: number
}

function readIsDarkTheme(): boolean {
  if (typeof document === 'undefined') return true
  const root = document.documentElement
  return root.dataset.mode === 'dark' || root.classList.contains('dark')
}

function measureBarBounds(
  track: HTMLDivElement | null,
  indicator: HTMLDivElement | null,
  springCenterMV?: MotionValue<number>,
): EffortParticleBounds {
  const trackW = Math.max(1, track?.clientWidth || 204)
  const trackH = Math.max(1, track?.clientHeight || indicator?.clientHeight || 16)
  const rawW = springCenterMV ? springCenterMV.get() : (indicator?.clientWidth ?? 0)
  return {
    barWidth: Math.max(0, Math.min(trackW, rawW)),
    barHeight: trackH,
  }
}

function strokePolyline(ctx: CanvasRenderingContext2D, pts: readonly LightningPoint[]) {
  if (pts.length < 2) return
  ctx.beginPath()
  ctx.moveTo(pts[0].x, pts[0].y)
  for (let i = 1; i < pts.length; i++) {
    ctx.lineTo(pts[i].x, pts[i].y)
  }
  ctx.stroke()
}

function drawShockwaves(
  ctx: CanvasRenderingContext2D,
  waves: readonly EffortShockwave[],
  barHeight: number,
  isDark: boolean,
) {
  if (waves.length === 0) return
  ctx.save()
  ctx.globalCompositeOperation = isDark ? 'lighter' : 'source-over'
  for (let i = 0; i < waves.length; i++) {
    const w = waves[i]
    const progress = w.maxLife > 0 ? Math.max(0, Math.min(1, w.life / w.maxLife)) : 0
    const fade = Math.pow(Math.max(0, 1 - progress), 1.15) * w.intensity
    if (fade <= 0.02) continue

    const left = w.x - w.width * 0.5
    const right = w.x + w.width * 0.5
    const grad = ctx.createLinearGradient(left, 0, right, 0)
    grad.addColorStop(0, 'transparent')
    grad.addColorStop(0.55, w.color)
    grad.addColorStop(0.85, '#ffffff')
    grad.addColorStop(1, 'transparent')

    ctx.globalAlpha = fade * (isDark ? 0.55 : 0.45)
    ctx.fillStyle = grad
    ctx.fillRect(left, 0, w.width, barHeight)

    ctx.globalAlpha = fade * 0.85
    ctx.fillStyle = '#ffffff'
    ctx.fillRect(w.x - 0.75, 1, 1.5, Math.max(1, barHeight - 2))
  }
  ctx.restore()
}

function drawLightningBolts(
  ctx: CanvasRenderingContext2D,
  bolts: readonly LightningBolt[],
  isDark: boolean,
) {
  if (bolts.length === 0) return
  ctx.save()
  ctx.globalCompositeOperation = isDark ? 'lighter' : 'source-over'
  ctx.lineJoin = 'round'
  ctx.lineCap = 'round'

  for (let i = 0; i < bolts.length; i++) {
    const bolt = bolts[i]
    const progress = bolt.maxLife > 0 ? Math.max(0, Math.min(1, bolt.life / bolt.maxLife)) : 0
    const flicker = 0.72 + 0.28 * Math.sin(progress * Math.PI * 5)
    const alpha = Math.max(0, Math.pow(1 - progress, 0.75) * flicker)
    if (alpha <= 0.02) continue

    ctx.shadowColor = '#fb923c'
    ctx.shadowBlur = 6
    ctx.strokeStyle = '#fb923c'
    ctx.lineWidth = 3
    ctx.globalAlpha = alpha * (isDark ? 0.44 : 0.36)
    strokePolyline(ctx, bolt.points)

    ctx.shadowColor = '#fde68a'
    ctx.shadowBlur = 3
    ctx.strokeStyle = '#fde68a'
    ctx.lineWidth = 1.5
    ctx.globalAlpha = alpha * 0.9
    strokePolyline(ctx, bolt.points)
    for (let b = 0; b < bolt.branches.length; b++) {
      ctx.lineWidth = 1.05
      ctx.globalAlpha = alpha * 0.72
      strokePolyline(ctx, bolt.branches[b])
    }

    ctx.shadowBlur = 0
    ctx.strokeStyle = '#ffffff'
    ctx.lineWidth = 0.75
    ctx.globalAlpha = alpha
    strokePolyline(ctx, bolt.points)
    for (let b = 0; b < bolt.branches.length; b++) {
      ctx.lineWidth = 0.55
      ctx.globalAlpha = alpha * 0.85
      strokePolyline(ctx, bolt.branches[b])
    }

    ctx.fillStyle = '#ffffff'
    for (let p = 2; p < bolt.points.length - 1; p += 3) {
      ctx.globalAlpha = alpha * 0.88
      ctx.beginPath()
      ctx.arc(bolt.points[p].x, bolt.points[p].y, 0.95, 0, Math.PI * 2)
      ctx.fill()
    }
  }

  ctx.restore()
}

function drawBarFrame(
  ctx: CanvasRenderingContext2D,
  canvasWidth: number,
  canvasHeight: number,
  particles: readonly EffortParticle[],
  waves: readonly EffortShockwave[],
  bolts: readonly LightningBolt[],
  bounds: EffortParticleBounds,
  effort: Effort,
  isDark: boolean,
) {
  ctx.clearRect(0, 0, canvasWidth, canvasHeight)
  if (bounds.barWidth < 4) return

  const profile = EFFORT_PARTICLE_PROFILE[effort]

  ctx.save()
  ctx.beginPath()
  ctx.rect(0, 0, bounds.barWidth, bounds.barHeight)
  ctx.clip()

  ctx.globalCompositeOperation = isDark ? 'lighter' : 'source-over'

  // 1. 流动粒子与横向速度拖影
  for (let i = 0; i < particles.length; i++) {
    const p = particles[i]
    if (p.x < -2 || p.x > bounds.barWidth + 2) continue
    const ratio = p.maxLife > 0 ? Math.max(0, Math.min(1, p.life / p.maxLife)) : 0
    const fade =
      p.kind === 'ambient'
        ? Math.sin(ratio * Math.PI)
        : Math.pow(Math.max(0, 1 - ratio), 1.25)
    const alpha = p.alpha * fade * (isDark ? 0.95 : 0.88)
    if (alpha <= 0.01) continue

    ctx.globalAlpha = alpha
    ctx.shadowColor = p.color
    ctx.shadowBlur = profile.glowBlur

    const speedSq = p.vx * p.vx + p.vy * p.vy
    if (speedSq > 260) {
      ctx.strokeStyle = p.color
      ctx.lineWidth = Math.max(0.8, p.size * 0.85)
      ctx.lineCap = 'round'
      ctx.beginPath()
      ctx.moveTo(p.x, p.y)
      ctx.lineTo(p.x - p.vx * 0.026, p.y - p.vy * 0.026)
      ctx.stroke()
    }

    ctx.fillStyle = p.color
    ctx.beginPath()
    ctx.arc(p.x, p.y, p.size, 0, Math.PI * 2)
    ctx.fill()

    if (fade > 0.35) {
      ctx.shadowBlur = 0
      ctx.globalAlpha = alpha * 0.82
      ctx.fillStyle = '#ffffff'
      ctx.beginPath()
      ctx.arc(p.x, p.y, Math.max(0.45, p.size * 0.42), 0, Math.PI * 2)
      ctx.fill()
    }
  }

  // 2. 刹停反射压力冲击波
  drawShockwaves(ctx, waves, bounds.barHeight, isDark)

  // 3. 极高档（max）闪电电弧叠加
  if (profile.lightning && bounds.barWidth >= 24) {
    drawLightningBolts(ctx, bolts, isDark)
  }

  ctx.restore()
}

export function EffortParticleCanvas({
  trackRef,
  indicatorRef,
  effort,
  active,
  dragging,
  burstNonce,
  springCenterMV,
  switchDelta = 0,
}: Props) {
  const canvasRef = useRef<HTMLCanvasElement | null>(null)
  const particlesRef = useRef<EffortParticle[]>([])
  const shockwavesRef = useRef<EffortShockwave[]>([])
  const boltsRef = useRef<LightningBolt[]>([])
  const pendingImpactRef = useRef<{ delta: number; effort: Effort; timerSec: number } | null>(null)
  const lastBurstNonceRef = useRef<number>(0)

  const latestRef = useRef({
    effort,
    dragging,
    switchDelta,
  })
  useEffect(() => {
    latestRef.current = { effort, dragging, switchDelta }
  }, [effort, dragging, switchDelta])

  const drawStaticRef = useRef<(() => void) | null>(null)

  // 切换档位时注入方向动量、延时刹停反射波与极高档双闪电爆发
  useEffect(() => {
    if (burstNonce <= 0 || burstNonce === lastBurstNonceRef.current) return
    lastBurstNonceRef.current = burstNonce
    if (!active) return
    const reduced =
      typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
    if (reduced) return

    const bounds = measureBarBounds(trackRef.current, indicatorRef.current, springCenterMV)
    const isDark = readIsDarkTheme()
    const delta = latestRef.current.switchDelta

    particlesRef.current = applyMomentumImpulse(particlesRef.current, delta, effort)

    if (bounds.barWidth >= 4) {
      const bursts = spawnBurstParticles(
        Math.max(4, bounds.barWidth - 4),
        bounds.barHeight / 2,
        bounds,
        effort,
        isDark,
      )
      particlesRef.current = [...particlesRef.current, ...bursts]
    }

    if (delta > 0) {
      pendingImpactRef.current = { delta, effort, timerSec: 0.085 }
    } else if (delta < 0) {
      shockwavesRef.current = [
        ...shockwavesRef.current,
        spawnShockwave(Math.max(20, bounds.barWidth), delta, effort, isDark),
      ]
    }

    if (EFFORT_PARTICLE_PROFILE[effort].lightning) {
      const targetEndX = Math.max(bounds.barWidth - 3, (trackRef.current?.clientWidth ?? 0) - 9)
      if (targetEndX >= 24) {
        boltsRef.current = [
          ...boltsRef.current,
          generateLightningBolt(3, targetEndX, bounds.barHeight, 13),
          generateLightningBolt(Math.max(3, targetEndX * 0.2), targetEndX, bounds.barHeight, 10),
        ]
      }
    }
  }, [burstNonce, active, trackRef, indicatorRef, springCenterMV, effort])

  // 减弱动效模式下，档位变化时重绘一帧静态光柱星点（极高档附带一条静态闪电）
  useEffect(() => {
    if (!active) return
    const reduced =
      typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
    if (reduced) {
      drawStaticRef.current?.()
    }
  }, [active, effort])

  useEffect(() => {
    const canvas = canvasRef.current
    const track = trackRef.current
    if (!canvas || !track || !active) {
      particlesRef.current = []
      shockwavesRef.current = []
      boltsRef.current = []
      pendingImpactRef.current = null
      drawStaticRef.current = null
      return
    }

    const ctx = canvas.getContext('2d')
    if (!ctx) return

    let isDark = readIsDarkTheme()
    const mql = typeof window !== 'undefined' ? window.matchMedia?.('(prefers-reduced-motion: reduce)') : null
    let reducedMotion = Boolean(mql?.matches)
    let canvasCssW = Math.max(1, track.clientWidth)
    let canvasCssH = Math.max(1, track.clientHeight)

    const syncCanvasSize = () => {
      const dpr = Math.min(window.devicePixelRatio || 1, 2)
      canvasCssW = Math.max(1, track.clientWidth)
      canvasCssH = Math.max(1, track.clientHeight)
      const targetW = Math.round(canvasCssW * dpr)
      const targetH = Math.round(canvasCssH * dpr)
      if (canvas.width !== targetW || canvas.height !== targetH) {
        canvas.width = targetW
        canvas.height = targetH
      }
      canvas.style.width = `${canvasCssW}px`
      canvas.style.height = `${canvasCssH}px`
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
    }

    const drawStaticConstellation = () => {
      syncCanvasSize()
      const st = latestRef.current
      const bounds = measureBarBounds(track, indicatorRef.current, springCenterMV)
      const profile = EFFORT_PARTICLE_PROFILE[st.effort]
      const staticMotes: EffortParticle[] = []
      for (let i = 0; i < profile.ambientCount; i++) {
        const p = spawnAmbientParticle(bounds, st.effort, isDark, Math.random, true)
        staticMotes.push({ ...p, life: p.maxLife * 0.5 })
      }
      const staticBolts: LightningBolt[] =
        profile.lightning && bounds.barWidth >= 24
          ? [generateLightningBolt(4, bounds.barWidth - 3, bounds.barHeight, 12)]
          : []
      drawBarFrame(
        ctx,
        canvasCssW,
        canvasCssH,
        staticMotes,
        [],
        staticBolts,
        bounds,
        st.effort,
        isDark,
      )
    }
    drawStaticRef.current = drawStaticConstellation

    syncCanvasSize()

    let rafId = 0
    let lastTs = performance.now()
    let trailAcc = 0

    const tick = (now: number) => {
      const dtSec = Math.min(0.05, Math.max(0.001, (now - lastTs) / 1000))
      lastTs = now

      const st = latestRef.current
      const bounds = measureBarBounds(track, indicatorRef.current, springCenterMV)
      const liveVelocity = springCenterMV ? springCenterMV.getVelocity() : 0
      const profile = EFFORT_PARTICLE_PROFILE[st.effort]

      if (pendingImpactRef.current) {
        pendingImpactRef.current.timerSec -= dtSec
        if (pendingImpactRef.current.timerSec <= 0) {
          const imp = pendingImpactRef.current
          pendingImpactRef.current = null
          if (bounds.barWidth >= 12) {
            shockwavesRef.current = [
              ...shockwavesRef.current,
              spawnShockwave(bounds.barWidth, imp.delta, imp.effort, isDark),
            ]
            const impactBursts = spawnBurstParticles(
              Math.max(4, bounds.barWidth - 4),
              bounds.barHeight / 2,
              bounds,
              imp.effort,
              isDark,
            )
            particlesRef.current = [...particlesRef.current, ...impactBursts]
          }
        }
      }

      if (bounds.barWidth >= 4) {
        if (st.dragging) {
          trailAcc += dtSec * profile.trailRate * 24
          while (trailAcc >= 1) {
            trailAcc -= 1
            particlesRef.current.push(
              spawnTrailParticle(
                Math.max(4, bounds.barWidth - 3),
                bounds.barHeight / 2,
                bounds,
                st.effort,
                isDark,
              ),
            )
          }
        } else {
          trailAcc = 0
        }

        particlesRef.current = stepEffortParticles(
          particlesRef.current,
          dtSec,
          bounds,
          st.effort,
          isDark,
          Math.random,
          liveVelocity,
        )
        shockwavesRef.current = stepShockwaves(shockwavesRef.current, dtSec, bounds.barWidth)

        if (profile.lightning && bounds.barWidth >= 24) {
          const alive: LightningBolt[] = []
          for (let i = 0; i < boltsRef.current.length; i++) {
            const b = boltsRef.current[i]
            const nextLife = b.life + dtSec
            if (nextLife < b.maxLife) {
              alive.push({ ...b, life: nextLife })
            }
          }
          while (alive.length < 2) {
            const segs = alive.length === 0 ? 12 : 9
            const startX = alive.length === 0 ? 3 : Math.max(3, bounds.barWidth * 0.25)
            alive.push(generateLightningBolt(startX, bounds.barWidth - 2, bounds.barHeight, segs))
          }
          boltsRef.current = alive
        } else {
          boltsRef.current = []
        }
      } else {
        shockwavesRef.current = []
        boltsRef.current = []
      }

      drawBarFrame(
        ctx,
        canvasCssW,
        canvasCssH,
        particlesRef.current,
        shockwavesRef.current,
        boltsRef.current,
        bounds,
        st.effort,
        isDark,
      )
      rafId = requestAnimationFrame(tick)
    }

    const startOrRender = () => {
      cancelAnimationFrame(rafId)
      if (reducedMotion) {
        drawStaticConstellation()
      } else {
        lastTs = performance.now()
        rafId = requestAnimationFrame(tick)
      }
    }

    const ro = new ResizeObserver(() => {
      syncCanvasSize()
      if (reducedMotion) drawStaticConstellation()
    })
    ro.observe(track)
    if (indicatorRef.current) {
      ro.observe(indicatorRef.current)
    }

    const unsubscribeMV = springCenterMV?.on('change', () => {
      if (reducedMotion) drawStaticConstellation()
    })

    const mo = new MutationObserver(() => {
      const nextDark = readIsDarkTheme()
      if (nextDark !== isDark) {
        isDark = nextDark
        if (reducedMotion) drawStaticConstellation()
      }
    })
    mo.observe(document.documentElement, { attributes: true, attributeFilter: ['data-mode', 'class'] })

    const onMotionChange = () => {
      reducedMotion = Boolean(mql?.matches)
      startOrRender()
    }
    mql?.addEventListener('change', onMotionChange)

    startOrRender()

    return () => {
      cancelAnimationFrame(rafId)
      ro.disconnect()
      unsubscribeMV?.()
      mo.disconnect()
      mql?.removeEventListener('change', onMotionChange)
      drawStaticRef.current = null
    }
  }, [active, trackRef, indicatorRef, springCenterMV])

  return <canvas ref={canvasRef} aria-hidden="true" className="cds-effort-bar-canvas" />
}
