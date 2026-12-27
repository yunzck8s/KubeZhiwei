import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { compareRfc3339Nano } from '../../lib/keywordExpr.ts'

export type InlineContextSize = 0 | 3 | 5 | 10

export interface ContextWindowResult<T> {
  entries: T[]
  anchor_index: number
}

export interface InlineContextEntryState<T> {
  status: 'loading' | 'ready' | 'error'
  entries: T[]
  anchorIndex: number
}

export interface BuildInlineDisplayItemsOptions<T extends { timestamp: string; message: string }> {
  enabled: boolean
  contextSize: InlineContextSize
  sortedHits: Array<{ key: string; entry: T }>
  sortAsc: boolean
  getStreamKey: (entry: T) => string
  getContextForHit: (hitKey: string, entry: T) => InlineContextEntryState<T> | undefined
}

export type InlineDisplayItem<T extends { timestamp: string; message: string }> =
  | {
      kind: 'hit'
      key: string
      entry: T
      hitKey: string
      loadingContext: boolean
    }
  | {
      kind: 'context'
      key: string
      entry: T
      parentHitKey: string
      offsetFromAnchor: number // negative = earlier in time, positive = later in time
    }
  | {
      kind: 'divider'
      key: string
    }

type CacheRecord<T> = InlineContextEntryState<T>

const MAX_CACHE_ENTRIES = 600
const MAX_CONCURRENCY = 3
const INITIAL_EAGER_ROWS = 12

interface UseInlineContextOptions<T extends { timestamp: string; message: string }> {
  enabled: boolean
  contextSize: InlineContextSize
  sortedHits: Array<{ key: string; entry: T }>
  sortAsc: boolean
  resetToken: string
  getStreamKey: (entry: T) => string
  fetchContext: (entry: T, lineCount: number, occurrence?: number) => Promise<ContextWindowResult<T>>
}

function lineEq<T extends { timestamp: string; message: string }>(a: T, b: T): boolean {
  return a.timestamp === b.timestamp && a.message === b.message
}

function contextWindowEq<T extends { timestamp: string; message: string }>(
  a: InlineContextEntryState<T>,
  b: InlineContextEntryState<T>,
): boolean {
  if (a.anchorIndex !== b.anchorIndex || a.entries.length !== b.entries.length) return false
  for (let i = 0; i < a.entries.length; i++) {
    if (!lineEq(a.entries[i], b.entries[i])) return false
  }
  return true
}

function setBoundedRecord<T>(
  prev: Record<string, CacheRecord<T>>,
  key: string,
  val: CacheRecord<T>,
): Record<string, CacheRecord<T>> {
  const keys = Object.keys(prev)
  if (!(key in prev) && keys.length >= MAX_CACHE_ENTRIES) {
    const rest = { ...prev }
    delete rest[keys[0]]
    rest[key] = val
    return rest
  }
  return { ...prev, [key]: val }
}

export function useInlineContextMap<T extends { timestamp: string; message: string }>({
  enabled,
  contextSize,
  sortedHits,
  sortAsc,
  resetToken,
  getStreamKey,
  fetchContext,
}: UseInlineContextOptions<T>) {
  const [cacheByKey, setCacheByKey] = useState<Record<string, CacheRecord<T>>>({})
  const cacheRef = useRef<Record<string, CacheRecord<T>>>({})
  const [prevResetToken, setPrevResetToken] = useState(resetToken)
  if (prevResetToken !== resetToken) {
    setPrevResetToken(resetToken)
    setCacheByKey({})
  }

  useEffect(() => {
    cacheRef.current = cacheByKey
  }, [cacheByKey])

  const updateCacheRecord = useCallback((ck: string, val: CacheRecord<T>) => {
    setCacheByKey((prev) => {
      const next = setBoundedRecord(prev, ck, val)
      cacheRef.current = next
      return next
    })
  }, [])

  const hitOccurrenceMap = useMemo(() => {
    const dupTotals = new Map<string, number>()
    for (const h of sortedHits) {
      const dk = `${getStreamKey(h.entry)}\0${h.entry.timestamp}\0${h.entry.message}`
      dupTotals.set(dk, (dupTotals.get(dk) ?? 0) + 1)
    }
    const dupSeen = new Map<string, number>()
    const occByKey = new Map<string, number>()
    for (const h of sortedHits) {
      const dk = `${getStreamKey(h.entry)}\0${h.entry.timestamp}\0${h.entry.message}`
      const rank = dupSeen.get(dk) ?? 0
      dupSeen.set(dk, rank + 1)
      const total = dupTotals.get(dk) ?? 1
      occByKey.set(h.key, sortAsc ? rank : total - 1 - rank)
    }
    return occByKey
  }, [getStreamKey, sortAsc, sortedHits])

  const queueRef = useRef<string[]>([])
  const inFlightOrQueuedRef = useRef<Set<string>>(new Set())
  const failedThisActivationRef = useRef<Set<string>>(new Set())
  const cacheKeyToMetaRef = useRef<Map<string, { entry: T; size: number; occurrence: number }>>(new Map())
  const activeWorkersRef = useRef(0)
  const generationRef = useRef(0)
  const hitLookupRef = useRef<Map<string, { entry: T; occurrence: number }>>(new Map())
  const fetchContextRef = useRef(fetchContext)

  useEffect(() => {
    fetchContextRef.current = fetchContext
  }, [fetchContext])

  useEffect(() => {
    const map = new Map<string, { entry: T; occurrence: number }>()
    for (const h of sortedHits) {
      map.set(h.key, { entry: h.entry, occurrence: hitOccurrenceMap.get(h.key) ?? 0 })
    }
    hitLookupRef.current = map
  }, [hitOccurrenceMap, sortedHits])

  // Reset imperative worker queue when resetToken changes
  useEffect(() => {
    generationRef.current += 1
    queueRef.current = []
    inFlightOrQueuedRef.current.clear()
    failedThisActivationRef.current.clear()
    cacheKeyToMetaRef.current.clear()
    cacheRef.current = {}
    activeWorkersRef.current = 0
  }, [resetToken])

  // Flush obsolete unstarted queue items whenever contextSize or enabled changes
  useEffect(() => {
    failedThisActivationRef.current.clear()
    if (!enabled || contextSize === 0) {
      for (const ck of queueRef.current) {
        inFlightOrQueuedRef.current.delete(ck)
      }
      queueRef.current = []
      return
    }
    const activePrefix = `${resetToken}::${contextSize}::`
    if (queueRef.current.length > 0) {
      const kept: string[] = []
      for (const ck of queueRef.current) {
        if (ck.startsWith(activePrefix)) {
          kept.push(ck)
        } else {
          inFlightOrQueuedRef.current.delete(ck)
        }
      }
      queueRef.current = kept
    }
  }, [contextSize, enabled, resetToken])

  const makeCacheKey = useCallback(
    (hitKey: string, entry: T, size: number, occurrence: number) =>
      `${resetToken}::${size}::${getStreamKey(entry)}::${entry.timestamp}::${occurrence}::${hitKey}`,
    [getStreamKey, resetToken],
  )

  const pumpQueue = useCallback(() => {
    const runNext = () => {
      const gen = generationRef.current
      while (activeWorkersRef.current < MAX_CONCURRENCY && queueRef.current.length > 0) {
        const ck = queueRef.current.shift()!
        const meta = cacheKeyToMetaRef.current.get(ck)
        if (!meta) {
          inFlightOrQueuedRef.current.delete(ck)
          continue
        }

        activeWorkersRef.current += 1
        updateCacheRecord(ck, { status: 'loading', entries: [], anchorIndex: -1 })

        // Fetch size + 1 lines so buildInlineDisplayItems has a 1-line boundary peek to merge
        // exact d = 2*N adjacent blocks without a false '--' divider while rendering ±size lines.
        fetchContextRef
          .current(meta.entry, meta.size + 1, meta.occurrence)
          .then((res) => {
            if (generationRef.current !== gen) return
            inFlightOrQueuedRef.current.delete(ck)
            updateCacheRecord(ck, {
              status: 'ready',
              entries: res.entries ?? [],
              anchorIndex: res.anchor_index ?? -1,
            })
          })
          .catch(() => {
            if (generationRef.current !== gen) return
            inFlightOrQueuedRef.current.delete(ck)
            failedThisActivationRef.current.add(ck)
            updateCacheRecord(ck, { status: 'error', entries: [], anchorIndex: -1 })
          })
          .finally(() => {
            if (generationRef.current === gen) {
              activeWorkersRef.current = Math.max(0, activeWorkersRef.current - 1)
              runNext()
            }
          })
      }
    }
    runNext()
  }, [updateCacheRecord])

  const enqueueHit = useCallback(
    (hitKey: string, entry: T, occurrence: number) => {
      if (!enabled || contextSize === 0) return
      const ck = makeCacheKey(hitKey, entry, contextSize, occurrence)
      if (inFlightOrQueuedRef.current.has(ck) || failedThisActivationRef.current.has(ck)) return
      const existing = cacheRef.current[ck]
      if (existing && (existing.status === 'ready' || existing.status === 'loading')) return
      inFlightOrQueuedRef.current.add(ck)
      cacheKeyToMetaRef.current.set(ck, { entry, size: contextSize, occurrence })
      queueRef.current.push(ck)
      pumpQueue()
    },
    [contextSize, enabled, makeCacheKey, pumpQueue],
  )

  // Eagerly seed the first visible batch whenever contextSize > 0 or sortedHits change
  useEffect(() => {
    if (!enabled || contextSize === 0 || sortedHits.length === 0) return
    const limit = Math.min(INITIAL_EAGER_ROWS, sortedHits.length)
    for (let i = 0; i < limit; i++) {
      const h = sortedHits[i]
      enqueueHit(h.key, h.entry, hitOccurrenceMap.get(h.key) ?? 0)
    }
  }, [contextSize, enabled, enqueueHit, hitOccurrenceMap, sortedHits])

  // Single shared IntersectionObserver for lazy-loading offscreen rows as user scrolls
  const observerRef = useRef<IntersectionObserver | null>(null)
  const elToHitKeyRef = useRef<WeakMap<Element, string>>(new WeakMap())
  const mountedElementsRef = useRef<Map<string, HTMLElement>>(new Map())

  useEffect(() => {
    if (!enabled || contextSize === 0 || typeof IntersectionObserver === 'undefined') {
      observerRef.current?.disconnect()
      observerRef.current = null
      return
    }
    const io = new IntersectionObserver(
      (entries) => {
        for (const ioEntry of entries) {
          if (!ioEntry.isIntersecting) continue
          const hk = elToHitKeyRef.current.get(ioEntry.target)
          if (!hk) continue
          const hitMeta = hitLookupRef.current.get(hk)
          if (hitMeta) enqueueHit(hk, hitMeta.entry, hitMeta.occurrence)
        }
      },
      { rootMargin: '320px 0px' },
    )
    observerRef.current = io
    for (const [hk, el] of mountedElementsRef.current.entries()) {
      elToHitKeyRef.current.set(el, hk)
      io.observe(el)
    }
    return () => {
      io.disconnect()
      observerRef.current = null
    }
  }, [contextSize, enabled, enqueueHit])

  const bindHitRef = useCallback((hitKey: string, el: HTMLElement | null) => {
    const prevEl = mountedElementsRef.current.get(hitKey)
    if (prevEl && prevEl !== el) {
      observerRef.current?.unobserve(prevEl)
      mountedElementsRef.current.delete(hitKey)
    }
    if (!el) return
    mountedElementsRef.current.set(hitKey, el)
    elToHitKeyRef.current.set(el, hitKey)
    observerRef.current?.observe(el)
  }, [])

  // Build merged grep -C N display items without duplicate or out-of-order context lines
  const displayItems = useMemo<InlineDisplayItem<T>[]>(
    () =>
      buildInlineDisplayItems({
        enabled,
        contextSize,
        sortedHits,
        sortAsc,
        getStreamKey,
        getContextForHit: (hitKey, entry) =>
          cacheByKey[makeCacheKey(hitKey, entry, contextSize, hitOccurrenceMap.get(hitKey) ?? 0)],
      }),
    [cacheByKey, contextSize, enabled, getStreamKey, hitOccurrenceMap, makeCacheKey, sortAsc, sortedHits],
  )

  return {
    displayItems,
    bindHitRef,
    hitOccurrenceMap,
  }
}

function findSuffixPrefixOverlapEntries<T extends { timestamp: string; message: string }>(
  trail: T[],
  lead: T[],
): number {
  const maxOverlap = Math.min(trail.length, lead.length)
  for (let k = maxOverlap; k >= 1; k--) {
    let match = true
    for (let j = 0; j < k; j++) {
      if (!lineEq(trail[trail.length - k + j], lead[j])) {
        match = false
        break
      }
    }
    if (match) return k
  }
  return 0
}

function findSuffixPrefixOverlap<T extends { timestamp: string; message: string }>(
  trail: Array<{ entry: T; offset: number }>,
  lead: Array<{ entry: T; offset: number }>,
): number {
  const maxOverlap = Math.min(trail.length, lead.length)
  for (let k = maxOverlap; k >= 1; k--) {
    let match = true
    for (let j = 0; j < k; j++) {
      if (!lineEq(trail[trail.length - k + j].entry, lead[j].entry)) {
        match = false
        break
      }
    }
    if (match) return k
  }
  return 0
}

function resolveSingleAnchorIndex<T extends { timestamp: string; message: string }>(
  rec: InlineContextEntryState<T> | undefined,
  entry: T,
): number {
  if (!rec || rec.status !== 'ready' || rec.entries.length === 0) return -1
  if (
    rec.anchorIndex >= 0 &&
    rec.anchorIndex < rec.entries.length &&
    lineEq(rec.entries[rec.anchorIndex], entry)
  ) {
    return rec.anchorIndex
  }
  const found = rec.entries.findIndex((e) => lineEq(e, entry))
  if (found >= 0) return found
  return rec.anchorIndex >= 0 && rec.anchorIndex < rec.entries.length ? rec.anchorIndex : -1
}

function chronoCompareSameTsHits<T extends { timestamp: string; message: string }>(
  aEntry: T,
  aRec: InlineContextEntryState<T> | undefined,
  bEntry: T,
  bRec: InlineContextEntryState<T> | undefined,
  contextSize: number,
): number {
  if (lineEq(aEntry, bEntry)) return 0

  const aIdx = resolveSingleAnchorIndex(aRec, aEntry)
  const bIdx = resolveSingleAnchorIndex(bRec, bEntry)

  let voteA = 0
  if (aIdx >= 0 && aRec) {
    let seenAfter = false
    let seenBefore = false
    for (let k = aIdx + 1; k < aRec.entries.length; k++) {
      if (lineEq(aRec.entries[k], bEntry)) {
        seenAfter = true
        break
      }
    }
    for (let k = aIdx - 1; k >= 0; k--) {
      if (lineEq(aRec.entries[k], bEntry)) {
        seenBefore = true
        break
      }
    }
    if (seenAfter && !seenBefore) voteA = -1
    else if (seenBefore && !seenAfter) voteA = 1
  }

  let voteB = 0
  if (bIdx >= 0 && bRec) {
    let seenBefore = false
    let seenAfter = false
    for (let k = bIdx - 1; k >= 0; k--) {
      if (lineEq(bRec.entries[k], aEntry)) {
        seenBefore = true
        break
      }
    }
    for (let k = bIdx + 1; k < bRec.entries.length; k++) {
      if (lineEq(bRec.entries[k], aEntry)) {
        seenAfter = true
        break
      }
    }
    if (seenBefore && !seenAfter) voteB = -1
    else if (seenAfter && !seenBefore) voteB = 1
  }

  const directSum = voteA + voteB
  if (directSum < 0) return -1
  if (directSum > 0) return 1

  if (aIdx >= 0 && bIdx >= 0 && aRec && bRec) {
    const maxWin = contextSize + 1
    const aAfter = aRec.entries.slice(aIdx + 1, aIdx + 1 + maxWin)
    const bBefore = bRec.entries.slice(Math.max(0, bIdx - maxWin), bIdx)
    const ovAB = findSuffixPrefixOverlapEntries(aAfter, bBefore)

    const bAfter = bRec.entries.slice(bIdx + 1, bIdx + 1 + maxWin)
    const aBefore = aRec.entries.slice(Math.max(0, aIdx - maxWin), aIdx)
    const ovBA = findSuffixPrefixOverlapEntries(bAfter, aBefore)

    if (ovAB !== ovBA) return ovAB > ovBA ? -1 : 1
  }

  return 0
}

function topoSortSameTsRun<T extends { timestamp: string; message: string }>(
  runItems: Array<{ key: string; entry: T }>,
  sortAsc: boolean,
  contextSize: number,
  getContextForHit: (hitKey: string, entry: T) => InlineContextEntryState<T> | undefined,
): Array<{ key: string; entry: T }> {
  const n = runItems.length
  if (n < 2) return runItems

  const recs = runItems.map((item) => getContextForHit(item.key, item.entry))
  const adj: number[][] = Array.from({ length: n }, () => [])
  const inDeg = new Array<number>(n).fill(0)

  for (let u = 0; u < n; u++) {
    for (let v = u + 1; v < n; v++) {
      const chronoCmp = chronoCompareSameTsHits(
        runItems[u].entry,
        recs[u],
        runItems[v].entry,
        recs[v],
        contextSize,
      )
      const desiredCmp = sortAsc ? chronoCmp : -chronoCmp
      if (desiredCmp < 0) {
        adj[u].push(v)
        inDeg[v] += 1
      } else if (desiredCmp > 0) {
        adj[v].push(u)
        inDeg[u] += 1
      }
    }
  }

  const visited = new Array<boolean>(n).fill(false)
  const result: Array<{ key: string; entry: T }> = []
  for (let step = 0; step < n; step++) {
    let pick = -1
    for (let i = 0; i < n; i++) {
      if (!visited[i] && inDeg[i] === 0) {
        pick = i
        break
      }
    }
    if (pick < 0) {
      let bestInDeg = Number.POSITIVE_INFINITY
      for (let i = 0; i < n; i++) {
        if (!visited[i] && inDeg[i] < bestInDeg) {
          bestInDeg = inDeg[i]
          pick = i
        }
      }
    }
    visited[pick] = true
    result.push(runItems[pick])
    for (const next of adj[pick]) {
      if (!visited[next]) {
        inDeg[next] = Math.max(0, inDeg[next] - 1)
      }
    }
  }
  return result
}

/**
 * Pure grep -C N context block merger:
 * 1. Bounds each hit's leading/trailing context strictly inside neighboring same-stream hits
 *    so context lines never cross over adjacent hits or render out of display order.
 * 2. Deduplicates overlapping context lines across same-stream windows even when multiple
 *    pod/instance streams interleave between hits.
 * 3. Topologically orders same-nanosecond stack hits across transitive overlap chains,
 *    merges exact d = 2*N adjacent blocks when a ±(N+1) boundary peek is available, and
 *    inserts dividers only between non-contiguous context blocks or stream switches.
 */
export function buildInlineDisplayItems<T extends { timestamp: string; message: string }>({
  enabled,
  contextSize,
  sortedHits,
  sortAsc,
  getStreamKey,
  getContextForHit,
}: BuildInlineDisplayItemsOptions<T>): InlineDisplayItem<T>[] {
  if (sortedHits.length === 0) return []
  if (!enabled || contextSize === 0) {
    return sortedHits.map((h) => ({
      kind: 'hit',
      key: h.key,
      entry: h.entry,
      hitKey: h.key,
      loadingContext: false,
    }))
  }

  // Align same-stream, same-nanosecond tie-breaks with true stream order via topological sort
  const orderedHits = [...sortedHits]
  const streamHitIndices = new Map<string, number[]>()
  for (let i = 0; i < orderedHits.length; i++) {
    const sk = getStreamKey(orderedHits[i].entry)
    const list = streamHitIndices.get(sk)
    if (list) list.push(i)
    else streamHitIndices.set(sk, [i])
  }

  for (const indices of streamHitIndices.values()) {
    let rStart = 0
    while (rStart < indices.length) {
      let rEnd = rStart + 1
      const baseTs = orderedHits[indices[rStart]].entry.timestamp
      while (
        rEnd < indices.length &&
        compareRfc3339Nano(orderedHits[indices[rEnd]].entry.timestamp, baseTs) === 0
      ) {
        rEnd++
      }
      if (rEnd - rStart >= 2) {
        const runIndices = indices.slice(rStart, rEnd)
        const runItems = runIndices.map((idx) => orderedHits[idx])
        const sortedRun = topoSortSameTsRun(runItems, sortAsc, contextSize, getContextForHit)
        for (let p = 0; p < runIndices.length; p++) {
          orderedHits[runIndices[p]] = sortedRun[p]
        }
      }
      rStart = rEnd
    }
  }

  // Count duplicate identical (streamKey, timestamp, message) hits so each anchors on its distinct occurrence
  const dupTotals = new Map<string, number>()
  for (const h of orderedHits) {
    const dupKey = `${getStreamKey(h.entry)}\0${h.entry.timestamp}\0${h.entry.message}`
    dupTotals.set(dupKey, (dupTotals.get(dupKey) ?? 0) + 1)
  }

  // Record chronoRank=0 context windows so un-disambiguated legacy clones never repeat on later occurrences
  const chronoFirstRecByDupKey = new Map<string, InlineContextEntryState<T>>()
  {
    const preSeen = new Map<string, number>()
    for (const h of orderedHits) {
      const dupKey = `${getStreamKey(h.entry)}\0${h.entry.timestamp}\0${h.entry.message}`
      const totalDup = dupTotals.get(dupKey) ?? 1
      if (totalDup <= 1) continue
      const rank = preSeen.get(dupKey) ?? 0
      preSeen.set(dupKey, rank + 1)
      const chronoRank = sortAsc ? rank : totalDup - 1 - rank
      if (chronoRank === 0) {
        const r0 = getContextForHit(h.key, h.entry)
        if (r0 && r0.status === 'ready') {
          chronoFirstRecByDupKey.set(dupKey, r0)
        }
      }
    }
  }

  const dupSeen = new Map<string, number>()

  type OffsetItem = { entry: T; offset: number }
  type PreparedBlock = {
    hitKey: string
    entry: T
    streamKey: string
    ready: boolean
    loading: boolean
    rawLead: OffsetItem[]
    rawTrail: OffsetItem[]
    rawLeadPeek: T | undefined
    rawTrailPeek: T | undefined
    boundedLead: OffsetItem[]
    boundedTrail: OffsetItem[]
    leadToRender: OffsetItem[]
    trailToRender: OffsetItem[]
    leadTouchedPrev: boolean
    trailTouchedNext: boolean
    contiguousWithPrevInStream: boolean
    inContextGroup: boolean
  }

  const blocks: PreparedBlock[] = orderedHits.map((h) => {
    const streamKey = getStreamKey(h.entry)
    const dupKey = `${streamKey}\0${h.entry.timestamp}\0${h.entry.message}`
    const rank = dupSeen.get(dupKey) ?? 0
    dupSeen.set(dupKey, rank + 1)
    const totalDup = dupTotals.get(dupKey) ?? 1
    const chronoRank = sortAsc ? rank : totalDup - 1 - rank

    const rec = getContextForHit(h.key, h.entry)
    const makeEmptyBlock = (loading: boolean, ready: boolean): PreparedBlock => ({
      hitKey: h.key,
      entry: h.entry,
      streamKey,
      ready,
      loading,
      rawLead: [],
      rawTrail: [],
      rawLeadPeek: undefined,
      rawTrailPeek: undefined,
      boundedLead: [],
      boundedTrail: [],
      leadToRender: [],
      trailToRender: [],
      leadTouchedPrev: false,
      trailTouchedNext: false,
      contiguousWithPrevInStream: false,
      inContextGroup: ready,
    })

    if (!rec || rec.status === 'loading') {
      return makeEmptyBlock(rec?.status === 'loading', false)
    }
    if (rec.status !== 'ready' || rec.entries.length === 0) {
      return makeEmptyBlock(false, false)
    }

    let aIdx = -1
    if (totalDup > 1) {
      const matchIdxs: number[] = []
      for (let idx = 0; idx < rec.entries.length; idx++) {
        if (lineEq(rec.entries[idx], h.entry)) matchIdxs.push(idx)
      }
      if (chronoRank > 0 && matchIdxs.length <= chronoRank) {
        const firstRec = chronoFirstRecByDupKey.get(dupKey)
        if (firstRec && contextWindowEq(rec, firstRec)) {
          return makeEmptyBlock(false, false)
        }
      }
      if (
        rec.anchorIndex >= 0 &&
        rec.anchorIndex < rec.entries.length &&
        lineEq(rec.entries[rec.anchorIndex], h.entry) &&
        (chronoRank === 0 || matchIdxs.length === 1 || rec.anchorIndex !== matchIdxs[0])
      ) {
        aIdx = rec.anchorIndex
      } else if (matchIdxs.length > 0) {
        aIdx = matchIdxs[Math.min(chronoRank, matchIdxs.length - 1)]
      }
    }
    if (aIdx < 0) {
      aIdx = resolveSingleAnchorIndex(rec, h.entry)
    }
    if (aIdx < 0) {
      return makeEmptyBlock(false, false)
    }

    const beforeStart = Math.max(0, aIdx - contextSize)
    const beforeChrono: OffsetItem[] = rec.entries.slice(beforeStart, aIdx).map((e, idx) => ({
      entry: e,
      offset: beforeStart + idx - aIdx,
    }))
    const afterChrono: OffsetItem[] = rec.entries
      .slice(aIdx + 1, aIdx + 1 + contextSize)
      .map((e, idx) => ({
        entry: e,
        offset: idx + 1,
      }))

    const beforePeek = beforeStart > 0 ? rec.entries[beforeStart - 1] : undefined
    const afterPeek =
      aIdx + 1 + contextSize < rec.entries.length ? rec.entries[aIdx + 1 + contextSize] : undefined

    const rawLead = sortAsc ? beforeChrono : afterChrono.toReversed()
    const rawTrail = sortAsc ? afterChrono : beforeChrono.toReversed()
    const rawLeadPeek = sortAsc ? beforePeek : afterPeek
    const rawTrailPeek = sortAsc ? afterPeek : beforePeek

    return {
      hitKey: h.key,
      entry: h.entry,
      streamKey,
      ready: true,
      loading: false,
      rawLead,
      rawTrail,
      rawLeadPeek,
      rawTrailPeek,
      boundedLead: rawLead,
      boundedTrail: rawTrail,
      leadToRender: rawLead,
      trailToRender: rawTrail,
      leadTouchedPrev: false,
      trailTouchedNext: false,
      contiguousWithPrevInStream: false,
      inContextGroup: true,
    }
  })

  // Per-stream neighbor bounding & overlap deduplication
  for (const indices of streamHitIndices.values()) {
    const m = indices.length
    for (let pos = 0; pos < m; pos++) {
      const cur = blocks[indices[pos]]
      const prevInStream = pos > 0 ? blocks[indices[pos - 1]] : null
      const nextInStream = pos + 1 < m ? blocks[indices[pos + 1]] : null

      if (prevInStream && cur.rawLead.length > 0) {
        const earlierSigs = new Set<string>()
        for (let q = 0; q < pos; q++) {
          const e = blocks[indices[q]].entry
          earlierSigs.add(`${e.timestamp}\0${e.message}`)
        }
        let cutLeadAfter = -1
        for (let k = cur.rawLead.length - 1; k >= 0; k--) {
          const item = cur.rawLead[k]
          const sig = `${item.entry.timestamp}\0${item.entry.message}`
          const isEarlierHit =
            lineEq(item.entry, prevInStream.entry) || earlierSigs.has(sig)
          const cmp = compareRfc3339Nano(item.entry.timestamp, prevInStream.entry.timestamp)
          const passedPrevTs = sortAsc ? cmp < 0 : cmp > 0
          if (isEarlierHit || passedPrevTs) {
            cutLeadAfter = k
            cur.leadTouchedPrev = true
            break
          }
        }
        if (cutLeadAfter >= 0) {
          cur.boundedLead = cur.rawLead.slice(cutLeadAfter + 1)
        }
      }

      if (nextInStream && cur.rawTrail.length > 0) {
        const laterSigs = new Set<string>()
        for (let q = pos + 1; q < m; q++) {
          const e = blocks[indices[q]].entry
          laterSigs.add(`${e.timestamp}\0${e.message}`)
        }
        let cutTrailAt = cur.rawTrail.length
        for (let k = 0; k < cur.rawTrail.length; k++) {
          const item = cur.rawTrail[k]
          const sig = `${item.entry.timestamp}\0${item.entry.message}`
          const isLaterHit =
            lineEq(item.entry, nextInStream.entry) || laterSigs.has(sig)
          const cmp = compareRfc3339Nano(item.entry.timestamp, nextInStream.entry.timestamp)
          const passedNextTs = sortAsc ? cmp > 0 : cmp < 0
          if (isLaterHit || passedNextTs) {
            cutTrailAt = k
            cur.trailTouchedNext = true
            break
          }
        }
        if (cutTrailAt < cur.rawTrail.length) {
          cur.boundedTrail = cur.rawTrail.slice(0, cutTrailAt)
        }
      }
    }

    for (let pos = 0; pos < m; pos++) {
      const cur = blocks[indices[pos]]
      cur.trailToRender = cur.boundedTrail
      if (pos === 0) {
        cur.leadToRender = cur.boundedLead
        cur.contiguousWithPrevInStream = false
      } else {
        const prev = blocks[indices[pos - 1]]
        const overlapCount = findSuffixPrefixOverlap(prev.trailToRender, cur.boundedLead)
        cur.leadToRender =
          overlapCount > 0 ? cur.boundedLead.slice(overlapCount) : cur.boundedLead
        const peekAdjacent =
          overlapCount === 0 &&
          !prev.trailTouchedNext &&
          !cur.leadTouchedPrev &&
          prev.trailToRender.length === contextSize &&
          cur.boundedLead.length === contextSize &&
          prev.rawTrailPeek !== undefined &&
          cur.rawLeadPeek !== undefined &&
          lineEq(prev.rawTrailPeek, cur.boundedLead[0].entry) &&
          lineEq(cur.rawLeadPeek, prev.trailToRender[prev.trailToRender.length - 1].entry)
        cur.contiguousWithPrevInStream =
          prev.trailTouchedNext || cur.leadTouchedPrev || overlapCount > 0 || peekAdjacent
      }
    }
  }

  const out: InlineDisplayItem<T>[] = []
  for (let i = 0; i < blocks.length; i++) {
    const cur = blocks[i]
    const prev = i > 0 ? blocks[i - 1] : null
    const mergedWithImmediatePrev =
      prev !== null && prev.streamKey === cur.streamKey && cur.contiguousWithPrevInStream

    cur.inContextGroup =
      cur.ready ||
      cur.leadToRender.length > 0 ||
      cur.trailToRender.length > 0 ||
      (mergedWithImmediatePrev && prev.inContextGroup)

    if (prev !== null && !mergedWithImmediatePrev && (prev.inContextGroup || cur.inContextGroup)) {
      out.push({
        kind: 'divider',
        key: `div-${cur.hitKey}`,
      })
    }

    for (let j = 0; j < cur.leadToRender.length; j++) {
      const item = cur.leadToRender[j]
      out.push({
        kind: 'context',
        key: `ctx-lead-${cur.hitKey}-${item.offset}-${j}`,
        entry: item.entry,
        parentHitKey: cur.hitKey,
        offsetFromAnchor: item.offset,
      })
    }

    out.push({
      kind: 'hit',
      key: cur.hitKey,
      entry: cur.entry,
      hitKey: cur.hitKey,
      loadingContext: cur.loading,
    })

    for (let j = 0; j < cur.trailToRender.length; j++) {
      const item = cur.trailToRender[j]
      out.push({
        kind: 'context',
        key: `ctx-trail-${cur.hitKey}-${item.offset}-${j}`,
        entry: item.entry,
        parentHitKey: cur.hitKey,
        offsetFromAnchor: item.offset,
      })
    }
  }

  return out
}

