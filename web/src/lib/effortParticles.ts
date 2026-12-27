// 思考强度光柱内高对比粒子与闪电物理引擎（零 DOM 依赖纯模块）
// - 所有粒子与闪电坐标严格约束在光柱内部 [0, barWidth] × [1.5, barHeight - 1.5]
// - 随档位低 → 中 → 高 → 极高呈能量递进；极高档（max）触发高频闪电电弧与微分支
import type { Effort } from '../api/ai.ts'

export interface EffortParticleProfile {
  ambientCount: number
  speedScale: number
  burstCount: number
  trailRate: number
  glowBlur: number
  lightning: boolean
  paletteDark: readonly string[]
  paletteLight: readonly string[]
}

export interface EffortParticle {
  kind: 'ambient' | 'burst' | 'spark'
  x: number
  y: number
  vx: number
  vy: number
  size: number
  alpha: number
  life: number
  maxLife: number
  color: string
  phase: number
}

export interface EffortParticleBounds {
  barWidth: number
  barHeight: number
}

export interface LightningPoint {
  x: number
  y: number
}

export interface LightningBolt {
  points: LightningPoint[]
  branches: LightningPoint[][]
  life: number
  maxLife: number
}

export interface EffortSwitchPhysics {
  delta: number
  direction: -1 | 0 | 1
  span: number
  recoilPx: number
  impulseVx: number
  shockwaveIntensity: number
  passedDetents: number[]
}

export interface EffortShockwave {
  x: number
  vx: number
  width: number
  life: number
  maxLife: number
  intensity: number
  color: string
}

export const EFFORT_PARTICLE_PROFILE: Record<Effort, EffortParticleProfile> = {
  low: {
    ambientCount: 6,
    speedScale: 0.55,
    burstCount: 8,
    trailRate: 1,
    glowBlur: 3,
    lightning: false,
    paletteDark: ['#ccfbf1', '#99f6e4', '#5eead4', '#ffffff'],
    paletteLight: ['#ffffff', '#f0fdfa', '#ccfbf1', '#99f6e4'],
  },
  medium: {
    ambientCount: 14,
    speedScale: 0.9,
    burstCount: 14,
    trailRate: 2,
    glowBlur: 4,
    lightning: false,
    paletteDark: ['#dbeafe', '#93c5fd', '#60a5fa', '#ffffff'],
    paletteLight: ['#ffffff', '#eff6ff', '#dbeafe', '#bfdbfe'],
  },
  high: {
    ambientCount: 24,
    speedScale: 1.3,
    burstCount: 20,
    trailRate: 3,
    glowBlur: 5,
    lightning: false,
    paletteDark: ['#fef3c7', '#fde68a', '#fcd34d', '#ffffff'],
    paletteLight: ['#ffffff', '#fffbeb', '#fef3c7', '#fde68a'],
  },
  max: {
    ambientCount: 36,
    speedScale: 1.85,
    burstCount: 28,
    trailRate: 4,
    glowBlur: 6,
    lightning: true,
    paletteDark: ['#fed7aa', '#fde68a', '#fef08a', '#ffffff'],
    paletteLight: ['#ffffff', '#fff7ed', '#fef3c7', '#fed7aa'],
  },
}

function clamp(v: number, min: number, max: number): number {
  return Math.max(min, Math.min(max, v))
}

function pickPaletteColor(profile: EffortParticleProfile, isDark: boolean, rand: () => number): string {
  const list = isDark ? profile.paletteDark : profile.paletteLight
  const idx = Math.min(list.length - 1, Math.floor(rand() * list.length))
  return list[idx] ?? list[0]
}

/** 在光柱内部生成从左向右流动的能量微粒 */
export function spawnAmbientParticle(
  bounds: EffortParticleBounds,
  effort: Effort,
  isDark: boolean,
  rand: () => number = Math.random,
  initialScatter = false,
): EffortParticle {
  const profile = EFFORT_PARTICLE_PROFILE[effort]
  const usableW = Math.max(4, bounds.barWidth - 4)
  const minY = 2
  const maxY = Math.max(minY, bounds.barHeight - 2)
  const x = initialScatter
    ? 2 + rand() * usableW
    : 2 + rand() * Math.min(8, Math.max(2, usableW * 0.18))
  const y = minY + rand() * (maxY - minY)
  const maxLife = 1.1 + rand() * 1.3
  return {
    kind: 'ambient',
    x,
    y,
    vx: (22 + rand() * 34) * profile.speedScale,
    vy: (rand() - 0.5) * 8 * profile.speedScale,
    size: 0.9 + rand() * 1.15,
    alpha: 0.5 + rand() * 0.45,
    life: initialScatter ? rand() * maxLife : 0,
    maxLife,
    color: pickPaletteColor(profile, isDark, rand),
    phase: rand() * Math.PI * 2,
  }
}

/** 切换档位时在光柱右端沿向光柱内部迸发高能火花 */
export function spawnBurstParticles(
  originX: number,
  originY: number,
  bounds: EffortParticleBounds,
  effort: Effort,
  isDark: boolean,
  rand: () => number = Math.random,
): EffortParticle[] {
  const profile = EFFORT_PARTICLE_PROFILE[effort]
  const minY = 1.5
  const maxY = Math.max(minY, bounds.barHeight - 1.5)
  const startX = clamp(originX, 2, Math.max(2, bounds.barWidth - 2))
  const startY = clamp(originY, minY, maxY)
  const out: EffortParticle[] = []
  for (let i = 0; i < profile.burstCount; i++) {
    // 主要向光柱内部（左侧与上下扇面）回冲
    const angle = Math.PI + (rand() - 0.5) * 1.75
    const speed = (38 + rand() * 88) * (0.7 + profile.speedScale * 0.35)
    out.push({
      kind: 'burst',
      x: startX,
      y: startY,
      vx: Math.cos(angle) * speed,
      vy: Math.sin(angle) * speed * 0.36,
      size: 1.0 + rand() * 1.25,
      alpha: 0.8 + rand() * 0.2,
      life: 0,
      maxLife: 0.32 + rand() * 0.24,
      color: pickPaletteColor(profile, isDark, rand),
      phase: rand() * Math.PI * 2,
    })
  }
  return out
}

/** 拖拽滑块时向光柱内部尾迹喷洒彗星火花 */
export function spawnTrailParticle(
  originX: number,
  originY: number,
  bounds: EffortParticleBounds,
  effort: Effort,
  isDark: boolean,
  rand: () => number = Math.random,
): EffortParticle {
  const profile = EFFORT_PARTICLE_PROFILE[effort]
  const minY = 1.5
  const maxY = Math.max(minY, bounds.barHeight - 1.5)
  return {
    kind: 'spark',
    x: clamp(originX - rand() * 4, 2, Math.max(2, bounds.barWidth - 2)),
    y: clamp(originY + (rand() - 0.5) * 6, minY, maxY),
    vx: -(35 + rand() * 65) * profile.speedScale,
    vy: (rand() - 0.5) * 18 * profile.speedScale,
    size: 0.85 + rand() * 1.0,
    alpha: 0.78 + rand() * 0.22,
    life: 0,
    maxLife: 0.24 + rand() * 0.18,
    color: pickPaletteColor(profile, isDark, rand),
    phase: rand() * Math.PI * 2,
  }
}

/** 计算档位切换的物理遥测：反冲幅度、粒子动量冲量、冲击波强度与经过刻度顺序 */
export function computeSwitchPhysics(
  prevIdx: number,
  nextIdx: number,
  totalSteps: number,
): EffortSwitchPhysics {
  const maxIdx = Math.max(0, totalSteps - 1)
  const p = clamp(prevIdx, 0, maxIdx)
  const n = clamp(nextIdx, 0, maxIdx)
  const delta = n - p
  const direction: -1 | 0 | 1 = delta > 0 ? 1 : delta < 0 ? -1 : 0
  const span = Math.abs(delta)
  const recoilPx = direction === 0 ? 0 : direction * Math.min(4.5, 1.4 + span * 1.05)
  const impulseVx = direction * (55 + span * 42)
  const shockwaveIntensity = direction === 0 ? 0 : Math.min(1, 0.45 + span * 0.22)
  const passedDetents: number[] = []
  if (direction !== 0) {
    for (let idx = p + direction; direction > 0 ? idx <= n : idx >= n; idx += direction) {
      passedDetents.push(idx)
    }
  }
  return {
    delta,
    direction,
    span,
    recoilPx,
    impulseVx,
    shockwaveIntensity,
    passedDetents,
  }
}

/** 切档瞬间给光柱内现有粒子注入方向动量（升档拉长抽吸 / 降档活塞挤压聚亮） */
export function applyMomentumImpulse(
  particles: readonly EffortParticle[],
  delta: number,
  effort: Effort,
): EffortParticle[] {
  if (delta === 0) return [...particles]
  const profile = EFFORT_PARTICLE_PROFILE[effort]
  const direction = delta > 0 ? 1 : -1
  const span = Math.abs(delta)
  const kick = direction * (55 + span * 42) * (0.65 + profile.speedScale * 0.25)

  return particles.map((p) => ({
    ...p,
    vx: p.vx + kick,
    alpha: direction < 0 ? Math.min(1, p.alpha + 0.18) : p.alpha,
  }))
}

/** 在光柱右端生成向光柱内部反射的高亮压力冲击波 */
export function spawnShockwave(
  barWidth: number,
  delta: number,
  effort: Effort,
  isDark: boolean,
): EffortShockwave {
  const palette = isDark
    ? EFFORT_PARTICLE_PROFILE[effort].paletteDark
    : EFFORT_PARTICLE_PROFILE[effort].paletteLight
  const span = Math.max(1, Math.abs(delta))
  return {
    x: Math.max(4, barWidth - 3),
    vx: -(150 + span * 55),
    width: 16 + span * 6,
    life: 0,
    maxLife: 0.34,
    intensity: Math.min(1, 0.55 + span * 0.18),
    color: palette[palette.length - 1] ?? '#ffffff',
  }
}

/** 推进光柱内部反射冲击波并回收衰减完成的波前 */
export function stepShockwaves(
  waves: readonly EffortShockwave[],
  dtSec: number,
  barWidth: number,
): EffortShockwave[] {
  const dt = Math.max(0, Math.min(0.05, Number.isFinite(dtSec) ? dtSec : 0))
  const damp = Math.pow(0.28, dt)
  const next: EffortShockwave[] = []
  for (let i = 0; i < waves.length; i++) {
    const w = waves[i]
    const nextLife = w.life + dt
    const nextX = w.x + w.vx * dt
    if (nextLife >= w.maxLife || nextX < -w.width || nextX > barWidth + w.width) {
      continue
    }
    next.push({
      ...w,
      x: nextX,
      vx: w.vx * damp,
      life: nextLife,
    })
  }
  return next
}

/** 推进光柱内部粒子物理状态，支持滑块实时速度耦合，严格限幅在光柱高度与宽度之内 */
export function stepEffortParticles(
  particles: EffortParticle[],
  dtSec: number,
  bounds: EffortParticleBounds,
  effort: Effort,
  isDark: boolean,
  rand: () => number = Math.random,
  barVelocityPxPerSec = 0,
): EffortParticle[] {
  const dt = Math.max(0, Math.min(0.05, Number.isFinite(dtSec) ? dtSec : 0))
  const profile = EFFORT_PARTICLE_PROFILE[effort]
  const drag = Math.pow(0.12, dt)
  const coupledDrift = Number.isFinite(barVelocityPxPerSec)
    ? clamp(barVelocityPxPerSec * 0.14, -140, 140)
    : 0
  const minY = 1.5
  const maxY = Math.max(minY, bounds.barHeight - 1.5)
  const maxX = Math.max(2, bounds.barWidth - 1.5)
  const next: EffortParticle[] = []
  let ambientAlive = 0

  for (let i = 0; i < particles.length; i++) {
    const p = particles[i]
    const nextLife = p.life + dt
    if (p.kind !== 'ambient' && nextLife >= p.maxLife) {
      continue
    }

    if (p.kind === 'ambient') {
      if (ambientAlive >= profile.ambientCount) {
        continue
      }
      if (nextLife >= p.maxLife || p.x > bounds.barWidth + 2 || p.x < -2) {
        next.push(spawnAmbientParticle(bounds, effort, isDark, rand, p.x < -2))
        ambientAlive += 1
        continue
      }
      const nextPhase = p.phase + dt * (2.6 + profile.speedScale)
      const swayVy = Math.sin(nextPhase) * 6 * profile.speedScale
      const nextX = p.x + (p.vx + coupledDrift) * dt
      let nextY = p.y + (p.vy + swayVy) * dt
      if (nextY < minY || nextY > maxY) {
        nextY = clamp(nextY, minY, maxY)
      }
      next.push({
        ...p,
        x: nextX,
        y: nextY,
        life: nextLife,
        phase: nextPhase,
      })
      ambientAlive += 1
    } else {
      const nextX = clamp(p.x + (p.vx + coupledDrift * 0.5) * dt, 1.5, maxX)
      const rawY = p.y + p.vy * dt
      const bouncedVy = rawY < minY || rawY > maxY ? -p.vy * 0.55 : p.vy
      next.push({
        ...p,
        x: nextX,
        y: clamp(rawY, minY, maxY),
        vx: p.vx * drag,
        vy: bouncedVy * drag,
        life: nextLife,
      })
    }
  }

  while (ambientAlive < profile.ambientCount) {
    next.push(spawnAmbientParticle(bounds, effort, isDark, rand, true))
    ambientAlive += 1
  }

  return next
}

/** 在光柱内部生成极高档（max）专属锯齿闪电电弧与 1-2 条微分支 */
export function generateLightningBolt(
  startX: number,
  endX: number,
  barHeight: number,
  segments = 12,
  rand: () => number = Math.random,
): LightningBolt {
  const segCount = Math.max(4, Math.floor(segments))
  const minX = Math.min(startX, endX)
  const maxX = Math.max(minX + 4, Math.max(startX, endX))
  const minY = 2
  const maxY = Math.max(minY, barHeight - 2)
  const midY = (minY + maxY) / 2
  const amp = Math.max(1, (maxY - minY) * 0.46)

  const points: LightningPoint[] = []
  for (let i = 0; i <= segCount; i++) {
    const t = i / segCount
    const x = minX + (maxX - minX) * t
    const env = i === 0 || i === segCount ? 0.35 : 1
    const y = clamp(midY + (rand() - 0.5) * 2 * amp * env, minY, maxY)
    points.push({ x, y })
  }

  const branchCount = rand() > 0.45 ? 2 : 1
  const branchMinY = 1.5
  const branchMaxY = Math.max(branchMinY, barHeight - 1.5)
  const branches: LightningPoint[][] = []
  for (let b = 0; b < branchCount; b++) {
    const anchorIdx = clamp(Math.floor(1 + rand() * (segCount - 2)), 1, points.length - 2)
    const origin = points[anchorIdx]
    const subSegs = 2 + Math.floor(rand() * 2)
    const stepX = Math.max(3, (maxX - minX) / (segCount * 1.15))
    const dirY = origin.y >= midY ? -1 : 1
    const branch: LightningPoint[] = [{ x: origin.x, y: origin.y }]
    let cx = origin.x
    let cy = origin.y
    for (let s = 1; s <= subSegs; s++) {
      cx = clamp(cx + stepX * (0.65 + rand() * 0.65), minX, maxX)
      cy = clamp(cy + dirY * (1.2 + rand() * 2.6), branchMinY, branchMaxY)
      branch.push({ x: cx, y: cy })
    }
    branches.push(branch)
  }

  return {
    points,
    branches,
    life: 0,
    maxLife: 0.14 + rand() * 0.08,
  }
}
