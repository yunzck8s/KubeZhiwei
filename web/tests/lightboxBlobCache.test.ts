import test from 'node:test'
import assert from 'node:assert/strict'
import { createLightboxBlobCache, getLightboxWindowIndices } from '../src/lib/lightboxBlobCache.ts'
import type { LightboxCacheItem } from '../src/lib/lightboxBlobCache.ts'

test('getLightboxWindowIndices bounds window radius around currentIndex cleanly', () => {
  assert.deepEqual(getLightboxWindowIndices(0, 0), [])
  assert.deepEqual(getLightboxWindowIndices(0, 7, 2), [0, 1, 2])
  assert.deepEqual(getLightboxWindowIndices(3, 7, 2), [1, 2, 3, 4, 5])
  assert.deepEqual(getLightboxWindowIndices(6, 7, 2), [4, 5, 6])
})

test('lazy loads only visible window, reuses cached blob URLs on revisit without duplicate fetch, and revokes on dispose', async () => {
  const fetchCounts = new Array<number>(7).fill(0)
  const revoked: string[] = []
  const items: LightboxCacheItem[] = Array.from({ length: 7 }, (_, idx) => ({
    loadSrc: async () => {
      fetchCounts[idx] += 1
      return `blob:slide-${idx}-run-${fetchCounts[idx]}`
    },
  }))

  const cache = createLightboxBlobCache(items, {
    revokeObjectUrl: (url) => revoked.push(url),
    windowRadius: 2,
  })

  // Open at index 0 -> only slides 0, 1, 2 should load
  await cache.syncWindow(0)
  assert.deepEqual(fetchCounts, [1, 1, 1, 0, 0, 0, 0])
  assert.equal(cache.getSlideState(0).src, 'blob:slide-0-run-1')
  assert.equal(cache.getSlideState(2).src, 'blob:slide-2-run-1')

  // Move to index 4 -> loads 3, 4, 5, 6 while reusing cached slide 2
  await cache.syncWindow(4)
  assert.deepEqual(fetchCounts, [1, 1, 1, 1, 1, 1, 1])

  // Revisit index 0 -> zero additional fetches
  await cache.syncWindow(0)
  assert.deepEqual(fetchCounts, [1, 1, 1, 1, 1, 1, 1])
  assert.equal(cache.getSlideState(1).src, 'blob:slide-1-run-1')

  // Dispose revokes every created blob URL exactly once
  cache.dispose()
  assert.equal(cache.isDisposed(), true)
  assert.equal(revoked.length, 7)
  assert.deepEqual(revoked.toSorted(), [
    'blob:slide-0-run-1',
    'blob:slide-1-run-1',
    'blob:slide-2-run-1',
    'blob:slide-3-run-1',
    'blob:slide-4-run-1',
    'blob:slide-5-run-1',
    'blob:slide-6-run-1',
  ])

  // Further dispose or syncWindow after dispose is a safe no-op
  cache.dispose()
  await cache.syncWindow(0)
  assert.equal(revoked.length, 7)
  assert.deepEqual(fetchCounts, [1, 1, 1, 1, 1, 1, 1])
})

test('deduplicates concurrent loads, keeps static src unrevoked, and revokes late in-flight blobs resolved after dispose', async () => {
  const revoked: string[] = []
  let resolveSlow!: (url: string) => void
  let slowCalls = 0
  let fastCalls = 0

  const slowPromise = new Promise<string>((r) => {
    resolveSlow = r
  })

  const items: LightboxCacheItem[] = [
    { src: 'https://example.com/static.png' },
    {
      loadSrc: async () => {
        fastCalls += 1
        return 'blob:fast-1'
      },
    },
    {
      loadSrc: () => {
        slowCalls += 1
        return slowPromise
      },
    },
  ]

  const cache = createLightboxBlobCache(items, {
    revokeObjectUrl: (url) => revoked.push(url),
  })

  // Concurrent loads for index 1 deduplicate to 1 loadSrc call
  const [u1, u2] = await Promise.all([cache.ensureLoaded(1), cache.ensureLoaded(1)])
  assert.equal(u1, 'blob:fast-1')
  assert.equal(u2, 'blob:fast-1')
  assert.equal(fastCalls, 1)

  // Static item returns src directly and does not trigger loadSrc
  assert.equal(await cache.ensureLoaded(0), 'https://example.com/static.png')

  // Start slow load for index 2, then dispose BEFORE it resolves
  const inflight = cache.ensureLoaded(2)
  assert.equal(slowCalls, 1)
  assert.equal(cache.getSlideState(2).loading, true)

  cache.dispose()
  assert.deepEqual(revoked, ['blob:fast-1'])

  // Resolve slow load after dispose -> late blob must be immediately revoked and never cached
  resolveSlow('blob:late-orphan-2')
  const lateResult = await inflight
  assert.equal(lateResult, undefined)
  assert.deepEqual(revoked, ['blob:fast-1', 'blob:late-orphan-2'])
  assert.equal(cache.getResolvedUrls().size, 0)
})

test('records load errors and supports retry plus StrictMode activate lifecycle isolation', async () => {
  const revoked: string[] = []
  let attempt = 0
  let resolveFirstGen!: (url: string) => void

  const items: LightboxCacheItem[] = [
    {
      loadSrc: async () => {
        attempt += 1
        if (attempt === 1) throw new Error('network error')
        return `blob:recovered-${attempt}`
      },
    },
    {
      loadSrc: () => {
        if (!resolveFirstGen) {
          return new Promise<string>((r) => {
            resolveFirstGen = r
          })
        }
        return Promise.resolve('blob:second-gen-1')
      },
    },
  ]

  const cache = createLightboxBlobCache(items, {
    revokeObjectUrl: (url) => revoked.push(url),
  })

  await cache.ensureLoaded(0)
  assert.equal(cache.getSlideState(0).error, 'network error')
  assert.equal(cache.getSlideState(0).loading, false)

  await cache.retry(0)
  assert.equal(cache.getSlideState(0).error, undefined)
  assert.equal(cache.getSlideState(0).src, 'blob:recovered-2')

  // Simulate React StrictMode unmount/remount while index 1 was in flight
  const gen1Promise = cache.ensureLoaded(1)
  cache.dispose()
  cache.activate()
  await cache.ensureLoaded(1)
  assert.equal(cache.getSlideState(1).src, 'blob:second-gen-1')

  // Late gen1 resolution must be revoked and must not overwrite gen3
  resolveFirstGen('blob:stale-gen1')
  await gen1Promise
  assert.equal(cache.getSlideState(1).src, 'blob:second-gen-1')
  assert.ok(revoked.includes('blob:recovered-2'))
  assert.ok(revoked.includes('blob:stale-gen1'))
})
