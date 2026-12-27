import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { EFFORTS } from '../src/lib/effortLevels.ts'
import {
  applyMomentumImpulse,
  computeSwitchPhysics,
  EFFORT_PARTICLE_PROFILE,
  generateLightningBolt,
  spawnAmbientParticle,
  spawnBurstParticles,
  spawnShockwave,
  spawnTrailParticle,
  stepEffortParticles,
  stepShockwaves,
  type EffortParticleBounds,
} from '../src/lib/effortParticles.ts'

describe('effortParticles bar-confined physics & lightning generator', () => {
  const bounds: EffortParticleBounds = {
    barWidth: 140,
    barHeight: 16,
  }

  it('escalates particle density, speed, burst count, and enables lightning strictly on max tier', () => {
    let prevAmbient = 0
    let prevSpeed = 0
    let prevBurst = 0

    for (const tier of EFFORTS) {
      const p = EFFORT_PARTICLE_PROFILE[tier]
      assert.ok(p, `missing profile for ${tier}`)
      assert.ok(p.ambientCount > prevAmbient, `${tier} ambientCount should exceed previous tier`)
      assert.ok(p.speedScale > prevSpeed, `${tier} speedScale should exceed previous tier`)
      assert.ok(p.burstCount > prevBurst, `${tier} burstCount should exceed previous tier`)
      assert.equal(p.lightning, tier === 'max', `${tier} lightning flag mismatch`)
      assert.ok(p.paletteDark.length >= 3, `${tier} paletteDark must have >= 3 colors`)
      assert.ok(p.paletteLight.length >= 3, `${tier} paletteLight must have >= 3 colors`)
      prevAmbient = p.ambientCount
      prevSpeed = p.speedScale
      prevBurst = p.burstCount
    }
  })

  it('spawns ambient, burst, and trail particles strictly confined within light bar bounds', () => {
    const amb = spawnAmbientParticle(bounds, 'high', true, () => 0.5, true)
    assert.ok(amb.x >= 0 && amb.x <= bounds.barWidth)
    assert.ok(amb.y >= 1.5 && amb.y <= bounds.barHeight - 1.5)
    assert.ok(amb.vx > 0)

    const bursts = spawnBurstParticles(136, 8, bounds, 'max', true, () => 0.5)
    assert.equal(bursts.length, EFFORT_PARTICLE_PROFILE.max.burstCount)
    for (const b of bursts) {
      assert.equal(b.kind, 'burst')
      assert.ok(b.x >= 0 && b.x <= bounds.barWidth)
      assert.ok(b.y >= 1.5 && b.y <= bounds.barHeight - 1.5)
      assert.ok(Number.isFinite(b.vx) && Number.isFinite(b.vy))
      assert.ok(b.maxLife > 0)
    }

    const spark = spawnTrailParticle(136, 8, bounds, 'high', false, () => 0.5)
    assert.equal(spark.kind, 'spark')
    assert.ok(spark.x >= 0 && spark.x <= bounds.barWidth)
    assert.ok(spark.y >= 1.5 && spark.y <= bounds.barHeight - 1.5)
    assert.ok(spark.vx < 0)
    assert.ok(EFFORT_PARTICLE_PROFILE.high.paletteLight.includes(spark.color))
  })

  it('steps bar-confined motion, clamps dt spikes, expires bursts, and converges ambient count', () => {
    const initial = spawnBurstParticles(136, 8, bounds, 'medium', true, () => 0.5)
    const stepped = stepEffortParticles(initial, 10, bounds, 'low', true, () => 0.5)

    // dt clamped to 0.05s keeps bursts alive and strictly within bar bounds
    const aliveBursts = stepped.filter((p) => p.kind === 'burst')
    assert.equal(aliveBursts.length, initial.length)
    for (const p of aliveBursts) {
      assert.ok(Math.abs(p.life - 0.05) < 1e-6)
      assert.ok(p.x >= 0 && p.x <= bounds.barWidth)
      assert.ok(p.y >= 1.5 && p.y <= bounds.barHeight - 1.5)
    }

    // Ambient count converges cleanly to target tier
    const ambient = stepped.filter((p) => p.kind === 'ambient')
    assert.equal(ambient.length, EFFORT_PARTICLE_PROFILE.low.ambientCount)
    for (const a of ambient) {
      assert.ok(a.y >= 1.5 && a.y <= bounds.barHeight - 1.5)
    }

    // Stepping bursts past maxLife prunes them while maintaining target ambient count
    let cur = stepped
    for (let i = 0; i < 20; i++) {
      cur = stepEffortParticles(cur, 0.05, bounds, 'max', false, () => 0.5)
    }
    assert.equal(cur.filter((p) => p.kind === 'burst').length, 0)
    assert.equal(cur.filter((p) => p.kind === 'ambient').length, EFFORT_PARTICLE_PROFILE.max.ambientCount)
  })

  it('generates jagged max-tier lightning bolts and branches strictly inside light bar height', () => {
    const bolt = generateLightningBolt(4, bounds.barWidth - 2, bounds.barHeight, 12, () => 0.72)
    assert.equal(bolt.points.length, 13)
    assert.ok(bolt.branches.length >= 1)
    assert.ok(bolt.maxLife > 0)

    let prevX = -Infinity
    for (const pt of bolt.points) {
      assert.ok(pt.x >= prevX, 'lightning X must be monotonically non-decreasing')
      assert.ok(pt.y >= 2 && pt.y <= bounds.barHeight - 2, `main Y=${pt.y} out of bar height`)
      prevX = pt.x
    }

    for (const branch of bolt.branches) {
      assert.ok(branch.length >= 2)
      for (const pt of branch) {
        assert.ok(pt.x >= 4 && pt.x <= bounds.barWidth - 2)
        assert.ok(pt.y >= 1.5 && pt.y <= bounds.barHeight - 1.5, `branch Y=${pt.y} out of bar height`)
      }
    }
  })

  it('computes switch physics recoil, directional impulse, and ordered detent ripples', () => {
    const up1 = computeSwitchPhysics(1, 2, 4)
    const up3 = computeSwitchPhysics(0, 3, 4)
    assert.equal(up1.direction, 1)
    assert.equal(up3.direction, 1)
    assert.ok(up3.recoilPx > up1.recoilPx)
    assert.deepEqual(up3.passedDetents, [1, 2, 3])

    const down2 = computeSwitchPhysics(3, 1, 4)
    assert.equal(down2.direction, -1)
    assert.ok(down2.recoilPx < 0)
    assert.deepEqual(down2.passedDetents, [2, 1])

    const noop = computeSwitchPhysics(2, 2, 4)
    assert.equal(noop.direction, 0)
    assert.equal(noop.recoilPx, 0)
    assert.deepEqual(noop.passedDetents, [])
  })

  it('applies directional momentum impulses, steps shockwaves, and couples bar velocity', () => {
    const base = [spawnAmbientParticle(bounds, 'medium', true, () => 0.5, true)]
    const boosted = applyMomentumImpulse(base, 2, 'high')
    assert.ok(boosted[0].vx > base[0].vx)

    const compressed = applyMomentumImpulse(base, -2, 'low')
    assert.ok(compressed[0].vx < base[0].vx)
    assert.ok(compressed[0].alpha >= base[0].alpha)

    const wave = spawnShockwave(bounds.barWidth, 3, 'max', true)
    assert.ok(wave.vx < 0)
    let waves = stepShockwaves([wave], 0.04, bounds.barWidth)
    assert.equal(waves.length, 1)
    assert.ok(waves[0].x < wave.x)
    for (let i = 0; i < 12; i++) {
      waves = stepShockwaves(waves, 0.05, bounds.barWidth)
    }
    assert.equal(waves.length, 0)

    const coupled = stepEffortParticles(base, 0.03, bounds, 'high', true, () => 0.5, 600)
    assert.ok(coupled.length >= 1)
    for (const p of coupled) {
      assert.ok(p.y >= 1.5 && p.y <= bounds.barHeight - 1.5)
      assert.ok(Number.isFinite(p.x) && Number.isFinite(p.vx))
    }
  })
})
