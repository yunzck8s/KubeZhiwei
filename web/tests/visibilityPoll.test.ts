import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  shouldCatchUpOnVisible,
  startVisibilityPoll,
  type VisibilityPollEnv,
} from '../src/hooks/useVisibilityPoll.ts'

const __dirname = dirname(fileURLToPath(import.meta.url))
const WEB_ROOT = resolve(__dirname, '..')

function readWebFile(relPath: string): string {
  return readFileSync(resolve(WEB_ROOT, relPath), 'utf8')
}

interface FakeHarness {
  env: VisibilityPollEnv
  setHidden: (next: boolean) => void
  advanceBy: (ms: number) => void
  intervalCount: () => number
  timeoutCount: () => number
  visibilityListenerCount: () => number
}

function createFakeHarness(initialHidden = false): FakeHarness {
  let nowMs = 1_000_000
  let hidden = initialHidden
  let nextId = 1
  const intervals = new Map<number, { cb: () => void; ms: number; nextAt: number }>()
  const timeouts = new Map<number, { cb: () => void; at: number }>()
  const listeners = new Set<() => void>()

  const env: VisibilityPollEnv = {
    now: () => nowMs,
    isHidden: () => hidden,
    setTimer: (cb, ms) => {
      const id = nextId++
      intervals.set(id, { cb, ms, nextAt: nowMs + ms })
      return id
    },
    clearTimer: (id) => {
      intervals.delete(id as number)
    },
    setTimeoutFn: (cb, ms) => {
      const id = nextId++
      timeouts.set(id, { cb, at: nowMs + ms })
      return id
    },
    clearTimeoutFn: (id) => {
      timeouts.delete(id as number)
    },
    subscribeVisibility: (listener) => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
  }

  return {
    env,
    setHidden(next) {
      hidden = next
      for (const fn of [...listeners]) fn()
    },
    advanceBy(ms) {
      const target = nowMs + ms
      while (true) {
        let earliestAt = target + 1
        let kind: 'interval' | 'timeout' | null = null
        let chosenId = -1

        for (const [id, entry] of intervals) {
          if (entry.nextAt <= target && entry.nextAt < earliestAt) {
            earliestAt = entry.nextAt
            kind = 'interval'
            chosenId = id
          }
        }
        for (const [id, entry] of timeouts) {
          if (entry.at <= target && entry.at < earliestAt) {
            earliestAt = entry.at
            kind = 'timeout'
            chosenId = id
          }
        }
        if (kind === null) break
        nowMs = earliestAt
        if (kind === 'interval') {
          const entry = intervals.get(chosenId)
          if (entry) {
            entry.nextAt += entry.ms
            entry.cb()
          }
        } else {
          const entry = timeouts.get(chosenId)
          timeouts.delete(chosenId)
          entry?.cb()
        }
      }
      nowMs = target
    },
    intervalCount: () => intervals.size,
    timeoutCount: () => timeouts.size,
    visibilityListenerCount: () => listeners.size,
  }
}

describe('shouldCatchUpOnVisible', () => {
  it('returns true only when visible, intervalMs > 0, and at least one interval elapsed', () => {
    assert.equal(shouldCatchUpOnVisible(false, 20_000, 10_000, 10_000), true)
    assert.equal(shouldCatchUpOnVisible(false, 25_000, 10_000, 10_000), true)
    assert.equal(shouldCatchUpOnVisible(false, 19_999, 10_000, 10_000), false)
    assert.equal(shouldCatchUpOnVisible(true, 30_000, 10_000, 10_000), false)
    assert.equal(shouldCatchUpOnVisible(false, 30_000, 10_000, 0), false)
    assert.equal(shouldCatchUpOnVisible(false, 30_000, 10_000, Number.NaN), false)
  })
})

describe('startVisibilityPoll interval mode', () => {
  it('skips ticks while hidden and catches up immediately when becoming visible after >= intervalMs', () => {
    const h = createFakeHarness(false)
    let ticks = 0
    const stop = startVisibilityPoll({
      intervalMs: 5_000,
      onTick: () => {
        ticks += 1
      },
      env: h.env,
    })

    h.advanceBy(5_000)
    assert.equal(ticks, 1)

    h.setHidden(true)
    h.advanceBy(15_000)
    assert.equal(ticks, 1, 'must not poll while document.hidden is true')

    h.setHidden(false)
    assert.equal(ticks, 2, 'must catch up immediately when tab becomes visible after >= 1 interval')

    // Re-armed interval must wait a full 5_000ms after catch-up instead of double-firing immediately
    h.advanceBy(4_999)
    assert.equal(ticks, 2)
    h.advanceBy(1)
    assert.equal(ticks, 3)

    stop()
    assert.equal(h.intervalCount(), 0)
    assert.equal(h.visibilityListenerCount(), 0)
    h.advanceBy(10_000)
    assert.equal(ticks, 3)
  })

  it('does not catch up early if visible again before intervalMs elapsed', () => {
    const h = createFakeHarness(false)
    let ticks = 0
    const stop = startVisibilityPoll({
      intervalMs: 10_000,
      onTick: () => {
        ticks += 1
      },
      env: h.env,
    })

    h.advanceBy(3_000)
    h.setHidden(true)
    h.advanceBy(3_000)
    h.setHidden(false)
    assert.equal(ticks, 0)

    h.advanceBy(4_000)
    assert.equal(ticks, 1)
    stop()
  })

  it('skips overlapping timer and visibility catch-up ticks while an async tick is still in flight', async () => {
    const h = createFakeHarness(false)
    const resolvers: Array<() => void> = []
    let calls = 0
    const stop = startVisibilityPoll({
      intervalMs: 1_000,
      onTick: () => {
        calls += 1
        return new Promise<void>((resolve) => {
          resolvers.push(resolve)
        })
      },
      env: h.env,
    })

    h.advanceBy(1_000)
    assert.equal(calls, 1)

    // Subsequent timer ticks & visibility catch-ups must not overlap while previous promise is pending
    h.advanceBy(2_000)
    assert.equal(calls, 1)
    h.setHidden(true)
    h.advanceBy(2_000)
    h.setHidden(false)
    assert.equal(calls, 1)

    // Finish the pending async tick and verify next scheduled tick fires normally
    resolvers.shift()?.()
    await Promise.resolve()
    h.advanceBy(1_000)
    assert.equal(calls, 2)

    resolvers.shift()?.()
    await Promise.resolve()
    stop()
  })

  it('returns no-op cleanup for non-positive or non-finite intervals', () => {
    const h = createFakeHarness(false)
    let ticks = 0
    const stopZero = startVisibilityPoll({ intervalMs: 0, onTick: () => (ticks += 1), env: h.env })
    const stopNeg = startVisibilityPoll({ intervalMs: -100, onTick: () => (ticks += 1), env: h.env })
    assert.equal(h.intervalCount(), 0)
    assert.equal(h.visibilityListenerCount(), 0)
    stopZero()
    stopNeg()
    assert.equal(ticks, 0)
  })
})

describe('startVisibilityPoll once (delay) mode', () => {
  it('defers single-shot delay expired while hidden until tab becomes visible', () => {
    const h = createFakeHarness(false)
    let ticks = 0
    const stop = startVisibilityPoll({
      intervalMs: 3_500,
      once: true,
      onTick: () => {
        ticks += 1
      },
      env: h.env,
    })

    h.setHidden(true)
    h.advanceBy(5_000)
    assert.equal(ticks, 0, 'must not trigger single-shot backfill while hidden')
    assert.equal(h.timeoutCount(), 0)
    assert.equal(h.visibilityListenerCount(), 1)

    h.setHidden(false)
    assert.equal(ticks, 1, 'must fire once when becoming visible after delay elapsed')
    assert.equal(h.visibilityListenerCount(), 0, 'single-shot cleans up listener after firing')

    // Subsequent visibility toggles must not re-fire
    h.setHidden(true)
    h.advanceBy(10_000)
    h.setHidden(false)
    assert.equal(ticks, 1)
    stop()
  })

  it('fires normally at delay completion when tab returns visible before deadline', () => {
    const h = createFakeHarness(false)
    let ticks = 0
    const stop = startVisibilityPoll({
      intervalMs: 3_500,
      once: true,
      onTick: () => {
        ticks += 1
      },
      env: h.env,
    })

    h.setHidden(true)
    h.advanceBy(1_000)
    h.setHidden(false)
    assert.equal(ticks, 0)

    h.advanceBy(2_500)
    assert.equal(ticks, 1)
    assert.equal(h.visibilityListenerCount(), 0)
    stop()
  })
})

describe('Batch 4D polling callers use visibility-aware polling', () => {
  it('replaces raw polling intervals in Alerts, TopNav, ZhiweiChatController, SchedulesWorkbench, and MarketDeployWizard', () => {
    const targets = [
      'src/views/Alerts.tsx',
      'src/components/layout/TopNav.tsx',
      'src/features/zhiwei/useZhiweiChatController.ts',
      'src/components/ai/schedules/SchedulesWorkbench.tsx',
      'src/views/market/MarketDeployWizard.tsx',
    ]
    for (const file of targets) {
      const src = readWebFile(file)
      assert.match(src, /useVisibilityPoll/, `${file} must use useVisibilityPoll`)
      assert.doesNotMatch(src, /\bsetInterval\s*\(/, `${file} must not leave raw setInterval polling loops`)
    }
    const aiSrc = readWebFile('src/features/zhiwei/useZhiweiChatController.ts')
    assert.match(aiSrc, /startVisibilityPoll\(/, 'ZhiweiChatController title backfill must use startVisibilityPoll')
  })
})
