// Shared visibility-aware tick clock unifying Zhiwei timers (HUD, Subagents, Timeline, Thinking).
// Buckets: 200ms (thinking), 500ms (HUD/subagents), 1000ms (timeline).
// Auto-pauses while document.hidden is true to eliminate idle CPU wakeups.
import { useCallback, useSyncExternalStore } from 'react'

export type ZhiweiClockBucket = 200 | 500 | 1000

interface BucketState {
  intervalMs: ZhiweiClockBucket
  now: number
  listeners: Set<() => void>
  timer: ReturnType<typeof setInterval> | null
}

const buckets: Record<ZhiweiClockBucket, BucketState> = {
  200: { intervalMs: 200, now: Date.now(), listeners: new Set(), timer: null },
  500: { intervalMs: 500, now: Date.now(), listeners: new Set(), timer: null },
  1000: { intervalMs: 1000, now: Date.now(), listeners: new Set(), timer: null },
}

let visibilityWired = false

function isDocumentHidden(): boolean {
  return typeof document !== 'undefined' && document.hidden
}

function stopBucketTimer(bucket: BucketState): void {
  if (bucket.timer !== null) {
    clearInterval(bucket.timer)
    bucket.timer = null
  }
}

function startBucketTimer(bucket: BucketState): void {
  if (bucket.timer !== null || bucket.listeners.size === 0 || isDocumentHidden()) return
  bucket.timer = setInterval(() => {
    if (isDocumentHidden()) {
      stopBucketTimer(bucket)
      return
    }
    bucket.now = Date.now()
    for (const listener of bucket.listeners) listener()
  }, bucket.intervalMs)
}

function handleVisibilityChange(): void {
  if (typeof document === 'undefined') return
  const hidden = document.hidden
  for (const key of [200, 500, 1000] as const) {
    const bucket = buckets[key]
    if (hidden) {
      stopBucketTimer(bucket)
    } else if (bucket.listeners.size > 0) {
      bucket.now = Date.now()
      for (const listener of bucket.listeners) listener()
      startBucketTimer(bucket)
    }
  }
}

function ensureVisibilityListener(): void {
  if (visibilityWired || typeof document === 'undefined') return
  visibilityWired = true
  document.addEventListener('visibilitychange', handleVisibilityChange)
}

function teardownVisibilityListenerIfIdle(): void {
  if (!visibilityWired || typeof document === 'undefined') return
  const anyActive = (Object.values(buckets) as BucketState[]).some((b) => b.listeners.size > 0)
  if (!anyActive) {
    document.removeEventListener('visibilitychange', handleVisibilityChange)
    visibilityWired = false
  }
}

export function subscribeZhiweiClock(bucketMs: ZhiweiClockBucket, listener: () => void): () => void {
  const bucket = buckets[bucketMs]
  ensureVisibilityListener()
  if (bucket.listeners.size === 0) {
    bucket.now = Date.now()
  }
  bucket.listeners.add(listener)
  startBucketTimer(bucket)
  return () => {
    bucket.listeners.delete(listener)
    if (bucket.listeners.size === 0) {
      stopBucketTimer(bucket)
      teardownVisibilityListenerIfIdle()
    }
  }
}

export function getZhiweiClockNow(bucketMs: ZhiweiClockBucket): number {
  return buckets[bucketMs].now
}

export function getZhiweiClockActiveBucketCount(): number {
  return (Object.values(buckets) as BucketState[]).filter((b) => b.timer !== null).length
}

/**
 * Subscribe to the shared Zhiwei tick clock only while `active` is true.
 * Returns a stable epoch timestamp snapshot in ms without allocating per-component intervals.
 */
export function useZhiweiClock(active: boolean, bucketMs: ZhiweiClockBucket = 1000): number {
  const subscribe = useCallback(
    (cb: () => void) => (active ? subscribeZhiweiClock(bucketMs, cb) : () => {}),
    [active, bucketMs],
  )
  const getSnapshot = useCallback(() => getZhiweiClockNow(bucketMs), [bucketMs])
  return useSyncExternalStore(subscribe, getSnapshot, getSnapshot)
}
