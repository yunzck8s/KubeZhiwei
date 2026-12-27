import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  buildInlineDisplayItems,
  type InlineContextEntryState,
  type InlineContextSize,
  type InlineDisplayItem,
} from '../src/views/logs/useInlineContextMap.ts'

interface MockLog {
  stream: string
  timestamp: string
  message: string
}

function makeStreamLines(
  stream: string,
  count: number,
  opts?: { startSec?: number; stepMs?: number; fixedTs?: string; prefix?: string },
): MockLog[] {
  const startMs = Date.UTC(2026, 10, 2, 9, 0, opts?.startSec ?? 0, 0)
  const stepMs = opts?.stepMs ?? 1000
  const prefix = opts?.prefix ?? 'L'
  const out: MockLog[] = []
  for (let i = 1; i <= count; i++) {
    const ts = opts?.fixedTs ?? new Date(startMs + (i - 1) * stepMs).toISOString()
    out.push({
      stream,
      timestamp: ts,
      message: `${prefix}${i}`,
    })
  }
  return out
}

function makeContextLookup(
  streams: Record<string, MockLog[]>,
  contextSize: InlineContextSize,
  overrides?: Record<string, InlineContextEntryState<MockLog> | undefined>,
) {
  return (hitKey: string, entry: MockLog): InlineContextEntryState<MockLog> | undefined => {
    if (overrides && hitKey in overrides) {
      return overrides[hitKey]
    }
    const list = streams[entry.stream] ?? []
    const aIdx = list.findIndex(
      (item) => item.timestamp === entry.timestamp && item.message === entry.message,
    )
    if (aIdx < 0) {
      return { status: 'ready', entries: [], anchorIndex: -1 }
    }
    const start = Math.max(0, aIdx - contextSize)
    const end = Math.min(list.length, aIdx + 1 + contextSize)
    return {
      status: 'ready',
      entries: list.slice(start, end),
      anchorIndex: aIdx - start,
    }
  }
}

function formatDisplayTokens(items: InlineDisplayItem<MockLog>[]): string[] {
  return items.map((item) => {
    if (item.kind === 'divider') return '--'
    if (item.kind === 'hit') return `HIT:${item.entry.message}`
    const sign = item.offsetFromAnchor > 0 ? `+${item.offsetFromAnchor}` : `${item.offsetFromAnchor}`
    return `CTX(${sign}):${item.entry.message}`
  })
}

describe('buildInlineDisplayItems (grep -C N block merger)', () => {
  it('handles empty hits, disabled mode, and contextSize = 0 without extra items', () => {
    const lines = makeStreamLines('pod-a', 5)
    assert.deepEqual(
      buildInlineDisplayItems<MockLog>({
        enabled: true,
        contextSize: 3,
        sortedHits: [],
        sortAsc: true,
        getStreamKey: (e) => e.stream,
        getContextForHit: () => undefined,
      }),
      [],
    )

    const hits = [
      { key: 'h1', entry: lines[1] },
      { key: 'h2', entry: lines[3] },
    ]
    const lookup = makeContextLookup({ 'pod-a': lines }, 3)

    const disabledOut = buildInlineDisplayItems({
      enabled: false,
      contextSize: 3,
      sortedHits: hits,
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(disabledOut), ['HIT:L2', 'HIT:L4'])

    const zeroCtxOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 0,
      sortedHits: hits,
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(zeroCtxOut), ['HIT:L2', 'HIT:L4'])
  })

  it('merges consecutive hits (L4, L5) without leaking L6/L7 before L5 or duplicating lines', () => {
    // Use 15s stepMs to verify contiguity never relies on a 2000ms timestamp heuristic
    const lines = makeStreamLines('pod-a', 9, { stepMs: 15_000 })
    const lookup = makeContextLookup({ 'pod-a': lines }, 3)

    const ascHits = [
      { key: 'h4', entry: lines[3] }, // L4
      { key: 'h5', entry: lines[4] }, // L5
    ]
    const ascOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: ascHits,
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(ascOut), [
      'CTX(-3):L1',
      'CTX(-2):L2',
      'CTX(-1):L3',
      'HIT:L4',
      'HIT:L5',
      'CTX(+1):L6',
      'CTX(+2):L7',
      'CTX(+3):L8',
    ])

    const descOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: ascHits.toReversed(),
      sortAsc: false,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(descOut), [
      'CTX(+3):L8',
      'CTX(+2):L7',
      'CTX(+1):L6',
      'HIT:L5',
      'HIT:L4',
      'CTX(-1):L3',
      'CTX(-2):L2',
      'CTX(-3):L1',
    ])
  })

  it('merges three consecutive hits (L4, L5, L6) cleanly', () => {
    const lines = makeStreamLines('pod-a', 9)
    const lookup = makeContextLookup({ 'pod-a': lines }, 3)
    const ascHits = [
      { key: 'h4', entry: lines[3] },
      { key: 'h5', entry: lines[4] },
      { key: 'h6', entry: lines[5] },
    ]
    const ascOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: ascHits,
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(ascOut), [
      'CTX(-3):L1',
      'CTX(-2):L2',
      'CTX(-1):L3',
      'HIT:L4',
      'HIT:L5',
      'HIT:L6',
      'CTX(+1):L7',
      'CTX(+2):L8',
      'CTX(+3):L9',
    ])
  })

  it('merges nearby hits within N lines (L4, L6 with contextSize=3) without crossing or duplicating L5/L7', () => {
    const lines = makeStreamLines('pod-a', 9)
    const lookup = makeContextLookup({ 'pod-a': lines }, 3)

    const ascHits = [
      { key: 'h4', entry: lines[3] }, // L4
      { key: 'h6', entry: lines[5] }, // L6
    ]
    const ascOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: ascHits,
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(ascOut), [
      'CTX(-3):L1',
      'CTX(-2):L2',
      'CTX(-1):L3',
      'HIT:L4',
      'CTX(+1):L5',
      'HIT:L6',
      'CTX(+1):L7',
      'CTX(+2):L8',
      'CTX(+3):L9',
    ])

    const descOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: ascHits.toReversed(),
      sortAsc: false,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(descOut), [
      'CTX(+3):L9',
      'CTX(+2):L8',
      'CTX(+1):L7',
      'HIT:L6',
      'CTX(-1):L5',
      'HIT:L4',
      'CTX(-1):L3',
      'CTX(-2):L2',
      'CTX(-3):L1',
    ])
  })

  it('merges nearby overlapping hits between N and 2*N-1 lines (L4, L9 with contextSize=3)', () => {
    const lines = makeStreamLines('pod-a', 12)
    const lookup = makeContextLookup({ 'pod-a': lines }, 3)

    const ascHits = [
      { key: 'h4', entry: lines[3] }, // L4 -> trail [L5, L6, L7]
      { key: 'h9', entry: lines[8] }, // L9 -> lead  [L6, L7, L8]
    ]
    const ascOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: ascHits,
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(ascOut), [
      'CTX(-3):L1',
      'CTX(-2):L2',
      'CTX(-1):L3',
      'HIT:L4',
      'CTX(+1):L5',
      'CTX(+2):L6',
      'CTX(+3):L7',
      'CTX(-1):L8',
      'HIT:L9',
      'CTX(+1):L10',
      'CTX(+2):L11',
      'CTX(+3):L12',
    ])

    const descOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: ascHits.toReversed(),
      sortAsc: false,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(descOut), [
      'CTX(+3):L12',
      'CTX(+2):L11',
      'CTX(+1):L10',
      'HIT:L9',
      'CTX(-1):L8',
      'CTX(-2):L7',
      'CTX(-3):L6',
      'CTX(+1):L5',
      'HIT:L4',
      'CTX(-1):L3',
      'CTX(-2):L2',
      'CTX(-3):L1',
    ])
  })

  it('inserts a divider between distant separated hits (L4, L15 with contextSize=3) in both sort directions', () => {
    const lines = makeStreamLines('pod-a', 18)
    const lookup = makeContextLookup({ 'pod-a': lines }, 3)

    const ascHits = [
      { key: 'h4', entry: lines[3] }, // L4 [L1..L7]
      { key: 'h15', entry: lines[14] }, // L15 [L12..L18]
    ]
    const ascOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: ascHits,
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(ascOut), [
      'CTX(-3):L1',
      'CTX(-2):L2',
      'CTX(-1):L3',
      'HIT:L4',
      'CTX(+1):L5',
      'CTX(+2):L6',
      'CTX(+3):L7',
      '--',
      'CTX(-3):L12',
      'CTX(-2):L13',
      'CTX(-1):L14',
      'HIT:L15',
      'CTX(+1):L16',
      'CTX(+2):L17',
      'CTX(+3):L18',
    ])

    const descOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: ascHits.toReversed(),
      sortAsc: false,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(descOut), [
      'CTX(+3):L18',
      'CTX(+2):L17',
      'CTX(+1):L16',
      'HIT:L15',
      'CTX(-1):L14',
      'CTX(-2):L13',
      'CTX(-3):L12',
      '--',
      'CTX(+3):L7',
      'CTX(+2):L6',
      'CTX(+1):L5',
      'HIT:L4',
      'CTX(-1):L3',
      'CTX(-2):L2',
      'CTX(-3):L1',
    ])
  })

  it('handles same-nanosecond multi-line stack traces (including VLog tie-break order and distant same-ns windows)', () => {
    const sameNano = '2026-11-02T09:00:00.123456789Z'
    const stackLines: MockLog[] = [
      { stream: 'pod-a', timestamp: '2026-11-02T08:59:59.999000000Z', message: 'S0: before' },
      { stream: 'pod-a', timestamp: sameNano, message: 'S1: ERROR order failed' },
      { stream: 'pod-a', timestamp: sameNano, message: 'S2: Caused by SQLTimeoutException' },
      { stream: 'pod-a', timestamp: sameNano, message: 'S3:   at OrderDao.commit (ERROR)' },
      { stream: 'pod-a', timestamp: sameNano, message: 'S4:   at OrderService.pay' },
      { stream: 'pod-a', timestamp: '2026-11-02T09:00:00.200000000Z', message: 'S5: after' },
    ]
    const lookup = makeContextLookup({ 'pod-a': stackLines }, 3)

    // 1. sortAsc = true
    const ascOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 's1', entry: stackLines[1] },
        { key: 's3', entry: stackLines[3] },
      ],
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(ascOut), [
      'CTX(-1):S0: before',
      'HIT:S1: ERROR order failed',
      'CTX(+1):S2: Caused by SQLTimeoutException',
      'HIT:S3:   at OrderDao.commit (ERROR)',
      'CTX(+1):S4:   at OrderService.pay',
      'CTX(+2):S5: after',
    ])

    // 2. sortAsc = false with Loki-style reverse stream hits [S3, S1]
    const descLokiOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 's3', entry: stackLines[3] },
        { key: 's1', entry: stackLines[1] },
      ],
      sortAsc: false,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(descLokiOut), [
      'CTX(+2):S5: after',
      'CTX(+1):S4:   at OrderService.pay',
      'HIT:S3:   at OrderDao.commit (ERROR)',
      'CTX(-1):S2: Caused by SQLTimeoutException',
      'HIT:S1: ERROR order failed',
      'CTX(-1):S0: before',
    ])

    // 3. sortAsc = false with VLog-style same-nanosecond block scan tie-break [S1, S3]
    const descVlogOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 's1', entry: stackLines[1] },
        { key: 's3', entry: stackLines[3] },
      ],
      sortAsc: false,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(descVlogOut), formatDisplayTokens(descLokiOut))

    // 4. Distant separated hits where ALL 18 lines share the exact same nanosecond (must keep lead & divider)
    const burstSameNs = makeStreamLines('pod-a', 18, { fixedTs: sameNano, prefix: 'B' })
    const burstLookup = makeContextLookup({ 'pod-a': burstSameNs }, 3)
    const burstOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'b4', entry: burstSameNs[3] },
        { key: 'b15', entry: burstSameNs[14] },
      ],
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: burstLookup,
    })
    assert.deepEqual(formatDisplayTokens(burstOut), [
      'CTX(-3):B1',
      'CTX(-2):B2',
      'CTX(-1):B3',
      'HIT:B4',
      'CTX(+1):B5',
      'CTX(+2):B6',
      'CTX(+3):B7',
      '--',
      'CTX(-3):B12',
      'CTX(-2):B13',
      'CTX(-1):B14',
      'HIT:B15',
      'CTX(+1):B16',
      'CTX(+2):B17',
      'CTX(+3):B18',
    ])

    // 5. Duplicate identical (timestamp, message) hits in the same nanosecond
    const dupStream: MockLog[] = [
      { stream: 'pod-a', timestamp: sameNano, message: 'D0: start' },
      { stream: 'pod-a', timestamp: sameNano, message: 'DUP: retry failed' },
      { stream: 'pod-a', timestamp: sameNano, message: 'D2: backoff 100ms' },
      { stream: 'pod-a', timestamp: sameNano, message: 'DUP: retry failed' },
      { stream: 'pod-a', timestamp: sameNano, message: 'D4: abort' },
    ]
    // Simulate real backend returning anchorIndex=1 (first match) for both identical hits
    const dupBackendWindow: InlineContextEntryState<MockLog> = {
      status: 'ready',
      entries: dupStream,
      anchorIndex: 1,
    }
    const dupAscOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'd-first', entry: dupStream[1] },
        { key: 'd-second', entry: dupStream[3] },
      ],
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: () => dupBackendWindow,
    })
    assert.deepEqual(formatDisplayTokens(dupAscOut), [
      'CTX(-1):D0: start',
      'HIT:DUP: retry failed',
      'CTX(+1):D2: backoff 100ms',
      'HIT:DUP: retry failed',
      'CTX(+1):D4: abort',
    ])
  })

  it('deduplicates same-stream overlapping windows across interleaved multi-pod streams with dividers', () => {
    const podA = makeStreamLines('pod-a', 12, { startSec: 0, stepMs: 1000, prefix: 'A' })
    const podB = makeStreamLines('pod-b', 9, { startSec: 0, stepMs: 1000, prefix: 'B' })
    const lookup = makeContextLookup({ 'pod-a': podA, 'pod-b': podB }, 3)

    // Interleaved: PodA A4 (t=3s), PodB B5 (t=4s), PodA A6 (t=5s)
    const interleavedAsc = [
      { key: 'a4', entry: podA[3] },
      { key: 'b5', entry: podB[4] },
      { key: 'a6', entry: podA[5] },
    ]
    const ascOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: interleavedAsc,
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(ascOut), [
      'CTX(-3):A1',
      'CTX(-2):A2',
      'CTX(-1):A3',
      'HIT:A4',
      'CTX(+1):A5',
      '--',
      'CTX(-3):B2',
      'CTX(-2):B3',
      'CTX(-1):B4',
      'HIT:B5',
      'CTX(+1):B6',
      'CTX(+2):B7',
      'CTX(+3):B8',
      '--',
      'HIT:A6',
      'CTX(+1):A7',
      'CTX(+2):A8',
      'CTX(+3):A9',
    ])

    // Reverse interleaved: PodA A6, PodB B5, PodA A4
    const descOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: interleavedAsc.toReversed(),
      sortAsc: false,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(descOut), [
      'CTX(+3):A9',
      'CTX(+2):A8',
      'CTX(+1):A7',
      'HIT:A6',
      'CTX(-1):A5',
      '--',
      'CTX(+3):B8',
      'CTX(+2):B7',
      'CTX(+1):B6',
      'HIT:B5',
      'CTX(-1):B4',
      'CTX(-2):B3',
      'CTX(-3):B2',
      '--',
      'HIT:A4',
      'CTX(-1):A3',
      'CTX(-2):A2',
      'CTX(-3):A1',
    ])

    // Partial overlap across interleaved pod: PodA A4 (trail A5,A6,A7), PodB B5, PodA A9 (lead A6,A7,A8 -> only A8 rendered)
    const partialInterleavedOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'a4', entry: podA[3] },
        { key: 'b5', entry: podB[4] },
        { key: 'a9', entry: podA[8] },
      ],
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(partialInterleavedOut), [
      'CTX(-3):A1',
      'CTX(-2):A2',
      'CTX(-1):A3',
      'HIT:A4',
      'CTX(+1):A5',
      'CTX(+2):A6',
      'CTX(+3):A7',
      '--',
      'CTX(-3):B2',
      'CTX(-2):B3',
      'CTX(-1):B4',
      'HIT:B5',
      'CTX(+1):B6',
      'CTX(+2):B7',
      'CTX(+3):B8',
      '--',
      'CTX(-1):A8',
      'HIT:A9',
      'CTX(+1):A10',
      'CTX(+2):A11',
      'CTX(+3):A12',
    ])
  })

  it('prevents context lines from crossing unloaded/loading/errored neighbor hits and avoids offscreen divider spam', () => {
    const lines = makeStreamLines('pod-a', 15)
    const lookup = makeContextLookup({ 'pod-a': lines }, 3, {
      h6: { status: 'loading', entries: [], anchorIndex: -1 },
      h12: undefined,
      h14: undefined,
    })

    const out = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'h4', entry: lines[3] }, // ready [L1..L7], next hit is L6 (loading)
        { key: 'h6', entry: lines[5] }, // loading
        { key: 'h12', entry: lines[11] }, // offscreen unloaded
        { key: 'h14', entry: lines[13] }, // offscreen unloaded
      ],
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })

    // L4 must truncate at L6 (no L7 leaked before L6!), merge with L6 without divider,
    // emit 1 closing divider before unloaded h12, and NOT spam dividers between unloaded h12 and h14.
    assert.deepEqual(formatDisplayTokens(out), [
      'CTX(-3):L1',
      'CTX(-2):L2',
      'CTX(-1):L3',
      'HIT:L4',
      'CTX(+1):L5',
      'HIT:L6',
      '--',
      'HIT:L12',
      'HIT:L14',
    ])
    assert.equal(out[5].kind === 'hit' && out[5].loadingContext, true)
  })

  it('satisfies strict monotonicity, zero-duplication, and exact grep -C N union coverage across all 1-hit, 2-hit, and 3-hit combinations', () => {
    const M = 13
    const N: InlineContextSize = 3
    const distinctLines = makeStreamLines('pod-a', M, { stepMs: 500 })
    const sameNsLines = makeStreamLines('pod-a', M, {
      fixedTs: '2026-11-02T09:00:00.999999999Z',
      prefix: 'N',
    })

    for (const lines of [distinctLines, sameNsLines]) {
      const lookup = makeContextLookup({ 'pod-a': lines }, N)
      const indexByMsg = new Map(lines.map((l, idx) => [l.message, idx]))

      const verifyCombination = (hitIndicesChrono: number[], sortAsc: boolean) => {
        const orderedIdx = sortAsc ? hitIndicesChrono : hitIndicesChrono.toReversed()
        const sortedHits = orderedIdx.map((idx, k) => ({
          key: `h-${k}-${idx}`,
          entry: lines[idx],
        }))

        const out = buildInlineDisplayItems({
          enabled: true,
          contextSize: N,
          sortedHits,
          sortAsc,
          getStreamKey: (e) => e.stream,
          getContextForHit: lookup,
        })

        // Expected covered line indices in chronological order
        const coveredSet = new Set<number>()
        const hitIdxSet = new Set<number>(hitIndicesChrono)
        for (const hIdx of hitIndicesChrono) {
          for (let x = Math.max(0, hIdx - N); x <= Math.min(M - 1, hIdx + N); x++) {
            coveredSet.add(x)
          }
        }
        const expectedOrder = [...coveredSet].toSorted((a, b) => (sortAsc ? a - b : b - a))

        const renderedNonDividers = out.filter((item) => item.kind !== 'divider')
        const renderedIndices = renderedNonDividers.map((item) => indexByMsg.get(item.entry.message)!)

        // 1. Exact coverage & strict monotonic stream order & zero duplicates
        assert.deepEqual(renderedIndices, expectedOrder)

        // 2. Exact hit vs context classification
        for (const item of renderedNonDividers) {
          const idx = indexByMsg.get(item.entry.message)!
          assert.equal(item.kind, hitIdxSet.has(idx) ? 'hit' : 'context')
        }

        // 3. Exact divider count: divider iff gap between consecutive hits has >= 2*N lines strictly between them
        let expectedDividers = 0
        for (let k = 1; k < hitIndicesChrono.length; k++) {
          if (hitIndicesChrono[k] - hitIndicesChrono[k - 1] - 1 >= 2 * N) {
            expectedDividers++
          }
        }
        const actualDividers = out.filter((item) => item.kind === 'divider').length
        assert.equal(actualDividers, expectedDividers)
      }

      // Check all pairs (p < q) and all triples (p < q < r) in both sortAsc directions,
      // including VictoriaLogs same-nanosecond tie-break permutations (forward in desc, reversed in asc)
      const isSameNs = lines === sameNsLines
      for (let p = 0; p < M; p++) {
        verifyCombination([p], true)
        verifyCombination([p], false)
        for (let q = p + 1; q < M; q++) {
          verifyCombination([p, q], true)
          verifyCombination([p, q], false)
          for (let r = q + 1; r < M; r++) {
            verifyCombination([p, q, r], true)
            verifyCombination([p, q, r], false)
            if (isSameNs) {
              // VictoriaLogs returns same-ts rows in forward block order [p, q, r] during sortAsc=false,
              // which Logs.tsx reverses into [r, q, p] when sortAsc=true.
              for (const [inputOrder, sortAsc] of [
                [[p, q, r], false],
                [[r, q, p], true],
              ] as const) {
                const out: InlineDisplayItem<MockLog>[] = buildInlineDisplayItems<MockLog>({
                  enabled: true,
                  contextSize: N,
                  sortedHits: inputOrder.map((idx, k) => ({ key: `vlog-${k}-${idx}`, entry: lines[idx] })),
                  sortAsc,
                  getStreamKey: (e) => e.stream,
                  getContextForHit: lookup,
                })
                // Whenever consecutive hits are within comparable overlap reach (<= 2*N),
                // topological ordering must reconstruct exact monotonic stream order with zero duplicates.
                if (q - p - 1 < 2 * N && r - q - 1 < 2 * N) {
                  const coveredSet = new Set<number>()
                  for (const hIdx of [p, q, r]) {
                    for (let x = Math.max(0, hIdx - N); x <= Math.min(M - 1, hIdx + N); x++) {
                      coveredSet.add(x)
                    }
                  }
                  const expectedOrder: number[] = [...coveredSet].toSorted((a, b) => (sortAsc ? a - b : b - a))
                  const renderedIndices: number[] = out
                    .filter((item) => item.kind !== 'divider')
                    .map((item) => indexByMsg.get(item.entry.message)!)
                  assert.deepEqual(renderedIndices, expectedOrder)
                }
              }
            }
          }
        }
      }
    }
  })

  it('orders >=3 chained same-nanosecond VictoriaLogs hits transitively and stays antisymmetric on repeated separator lines', () => {
    const sameNano = '2026-11-02T10:00:00.123456789Z'
    const stackLines = makeStreamLines('pod-a', 12, { fixedTs: sameNano, prefix: 'S' })
    const lookup = makeContextLookup({ 'pod-a': stackLines }, 3)

    // Hits at S2 (idx 1), S6 (idx 5), S10 (idx 9): (S2,S6) and (S6,S10) overlap, while (S2,S10) are 8 lines apart
    const vlogDescOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'v-s2', entry: stackLines[1] },
        { key: 'v-s6', entry: stackLines[5] },
        { key: 'v-s10', entry: stackLines[9] },
      ],
      sortAsc: false,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(vlogDescOut), [
      'CTX(+2):S12',
      'CTX(+1):S11',
      'HIT:S10',
      'CTX(-1):S9',
      'CTX(-2):S8',
      'CTX(-3):S7',
      'HIT:S6',
      'CTX(-1):S5',
      'CTX(-2):S4',
      'CTX(-3):S3',
      'HIT:S2',
      'CTX(-1):S1',
    ])

    const vlogAscOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'v-s10', entry: stackLines[9] },
        { key: 'v-s6', entry: stackLines[5] },
        { key: 'v-s2', entry: stackLines[1] },
      ],
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: lookup,
    })
    assert.deepEqual(formatDisplayTokens(vlogAscOut), [
      'CTX(-1):S1',
      'HIT:S2',
      'CTX(+1):S3',
      'CTX(+2):S4',
      'CTX(+3):S5',
      'HIT:S6',
      'CTX(+1):S7',
      'CTX(+2):S8',
      'CTX(+3):S9',
      'HIT:S10',
      'CTX(+1):S11',
      'CTX(+2):S12',
    ])

    // Repeated separator line '===' around two same-nanosecond hits (ovAB = 2 > ovBA = 1)
    const sepStream: MockLog[] = [
      { stream: 'pod-a', timestamp: sameNano, message: '===' },
      { stream: 'pod-a', timestamp: sameNano, message: 'A_HIT' },
      { stream: 'pod-a', timestamp: sameNano, message: 'F1' },
      { stream: 'pod-a', timestamp: sameNano, message: 'F2' },
      { stream: 'pod-a', timestamp: sameNano, message: 'B_HIT' },
      { stream: 'pod-a', timestamp: sameNano, message: '===' },
    ]
    const sepLookup = (hitKey: string): InlineContextEntryState<MockLog> =>
      hitKey === 'a'
        ? { status: 'ready', entries: sepStream.slice(0, 4), anchorIndex: 1 } // ['===', 'A_HIT', 'F1', 'F2']
        : { status: 'ready', entries: sepStream.slice(2, 6), anchorIndex: 2 } // ['F1', 'F2', 'B_HIT', '===']

    for (const hits of [
      [
        { key: 'a', entry: sepStream[1] },
        { key: 'b', entry: sepStream[4] },
      ],
      [
        { key: 'b', entry: sepStream[4] },
        { key: 'a', entry: sepStream[1] },
      ],
    ]) {
      const outAsc = buildInlineDisplayItems({
        enabled: true,
        contextSize: 3,
        sortedHits: hits,
        sortAsc: true,
        getStreamKey: (e) => e.stream,
        getContextForHit: sepLookup,
      })
      assert.deepEqual(formatDisplayTokens(outAsc), [
        'CTX(-1):===',
        'HIT:A_HIT',
        'CTX(+1):F1',
        'CTX(+2):F2',
        'HIT:B_HIT',
        'CTX(+1):===',
      ])
    }
  })

  it('keeps separated duplicate (stream, timestamp, message) hits strictly ordered and duplicate-free', () => {
    const sameNano = '2026-11-02T10:05:00.555555555Z'
    const stream: MockLog[] = [
      { stream: 'pod-a', timestamp: sameNano, message: 'L0' },
      { stream: 'pod-a', timestamp: sameNano, message: 'DUP: retry failed' },
      { stream: 'pod-a', timestamp: sameNano, message: 'L2' },
      { stream: 'pod-a', timestamp: sameNano, message: 'L3' },
      { stream: 'pod-a', timestamp: sameNano, message: 'L4' },
      { stream: 'pod-a', timestamp: sameNano, message: 'DUP: retry failed' },
      { stream: 'pod-a', timestamp: sameNano, message: 'L6' },
      { stream: 'pod-a', timestamp: sameNano, message: 'L7' },
    ]

    // 1. With occurrence-aware backend windows (anchor_occurrence=0 vs anchor_occurrence=1)
    const occ0Window: InlineContextEntryState<MockLog> = {
      status: 'ready',
      entries: stream.slice(0, 6), // [L0, DUP, L2, L3, L4, DUP]
      anchorIndex: 1,
    }
    const occ1Window: InlineContextEntryState<MockLog> = {
      status: 'ready',
      entries: stream.slice(1, 8), // [DUP, L2, L3, L4, DUP, L6, L7]
      anchorIndex: 4,
    }

    const ascWithOcc = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'dup-0', entry: stream[1] },
        { key: 'dup-1', entry: stream[5] },
      ],
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: (hk) => (hk === 'dup-0' ? occ0Window : occ1Window),
    })
    assert.deepEqual(formatDisplayTokens(ascWithOcc), [
      'CTX(-1):L0',
      'HIT:DUP: retry failed',
      'CTX(+1):L2',
      'CTX(+2):L3',
      'CTX(+3):L4',
      'HIT:DUP: retry failed',
      'CTX(+1):L6',
      'CTX(+2):L7',
    ])

    const descWithOcc = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'dup-1', entry: stream[5] },
        { key: 'dup-0', entry: stream[1] },
      ],
      sortAsc: false,
      getStreamKey: (e) => e.stream,
      getContextForHit: (hk) => (hk === 'dup-0' ? occ0Window : occ1Window),
    })
    assert.deepEqual(formatDisplayTokens(descWithOcc), [
      'CTX(+2):L7',
      'CTX(+1):L6',
      'HIT:DUP: retry failed',
      'CTX(-1):L4',
      'CTX(-2):L3',
      'CTX(-3):L2',
      'HIT:DUP: retry failed',
      'CTX(-1):L0',
    ])

    // 2. Legacy/un-disambiguated window (only covers first occurrence [L0, DUP, L2, L3, L4]):
    // must NEVER re-emit L0..L4 out of order around the second DUP!
    const legacySingleWindow: InlineContextEntryState<MockLog> = {
      status: 'ready',
      entries: stream.slice(0, 5),
      anchorIndex: 1,
    }
    const ascLegacy = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'dup-0', entry: stream[1] },
        { key: 'dup-1', entry: stream[5] },
      ],
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: () => legacySingleWindow,
    })
    assert.deepEqual(formatDisplayTokens(ascLegacy), [
      'CTX(-1):L0',
      'HIT:DUP: retry failed',
      'CTX(+1):L2',
      'CTX(+2):L3',
      'CTX(+3):L4',
      '--',
      'HIT:DUP: retry failed',
    ])
  })

  it('merges exact d = 2*N adjacent non-overlapping blocks without divider when ±(N+1) peek is present, while separating d >= 2*N+1', () => {
    const lines = makeStreamLines('pod-a', 16)
    // Simulate useInlineContextMap fetching N + 1 = 4 lines for contextSize = 3
    const peekLookup = (hitKey: string, entry: MockLog): InlineContextEntryState<MockLog> => {
      void hitKey
      const aIdx = lines.findIndex((item) => item.timestamp === entry.timestamp && item.message === entry.message)
      const start = Math.max(0, aIdx - 4)
      const end = Math.min(lines.length, aIdx + 1 + 4)
      return {
        status: 'ready',
        entries: lines.slice(start, end),
        anchorIndex: aIdx - start,
      }
    }

    // d = 2*N = 6 lines between L4 (idx 3) and L11 (idx 10): L1..L7 + L8..L14 -> 0 omitted lines -> NO divider!
    const adjAsc = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'h4', entry: lines[3] },
        { key: 'h11', entry: lines[10] },
      ],
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: peekLookup,
    })
    assert.equal(adjAsc.some((x) => x.kind === 'divider'), false)
    assert.deepEqual(
      adjAsc.map((x) => (x.kind === 'divider' ? '--' : x.entry.message)),
      ['L1', 'L2', 'L3', 'L4', 'L5', 'L6', 'L7', 'L8', 'L9', 'L10', 'L11', 'L12', 'L13', 'L14'],
    )

    const adjDesc = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'h11', entry: lines[10] },
        { key: 'h4', entry: lines[3] },
      ],
      sortAsc: false,
      getStreamKey: (e) => e.stream,
      getContextForHit: peekLookup,
    })
    assert.equal(adjDesc.some((x) => x.kind === 'divider'), false)
    assert.deepEqual(
      adjDesc.map((x) => (x.kind === 'divider' ? '--' : x.entry.message)),
      ['L14', 'L13', 'L12', 'L11', 'L10', 'L9', 'L8', 'L7', 'L6', 'L5', 'L4', 'L3', 'L2', 'L1'],
    )

    // d = 2*N + 1 = 7 lines between L4 (idx 3) and L12 (idx 11): L8 omitted -> MUST emit '--' divider!
    const gappedAsc = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'h4', entry: lines[3] },
        { key: 'h12', entry: lines[11] },
      ],
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: peekLookup,
    })
    assert.equal(gappedAsc.filter((x) => x.kind === 'divider').length, 1)

    // Adversarial blank-line trap at same nanosecond: prev's +4 peek is "" AND distant cur's -3 lead starts with "",
    // but cur's -4 peek ("OTHER_76") !== prev's last trail ("T7") -> MUST still emit '--' divider!
    const sameNano = '2026-11-02T11:00:00.111111111Z'
    const trapPrevHit: MockLog = { stream: 'pod-a', timestamp: sameNano, message: 'TRAP_A' }
    const trapCurHit: MockLog = { stream: 'pod-a', timestamp: sameNano, message: 'TRAP_B' }
    const blank: MockLog = { stream: 'pod-a', timestamp: sameNano, message: '' }
    const trapOut = buildInlineDisplayItems({
      enabled: true,
      contextSize: 3,
      sortedHits: [
        { key: 'ta', entry: trapPrevHit },
        { key: 'tb', entry: trapCurHit },
      ],
      sortAsc: true,
      getStreamKey: (e) => e.stream,
      getContextForHit: (hk) =>
        hk === 'ta'
          ? {
              status: 'ready',
              entries: [
                trapPrevHit,
                { stream: 'pod-a', timestamp: sameNano, message: 'T5' },
                { stream: 'pod-a', timestamp: sameNano, message: 'T6' },
                { stream: 'pod-a', timestamp: sameNano, message: 'T7' },
                blank, // +4 peek happens to be ""
              ],
              anchorIndex: 0,
            }
          : {
              status: 'ready',
              entries: [
                { stream: 'pod-a', timestamp: sameNano, message: 'OTHER_76' }, // -4 peek !== T7!
                blank, // -3 lead starts with ""
                { stream: 'pod-a', timestamp: sameNano, message: 'T78' },
                { stream: 'pod-a', timestamp: sameNano, message: 'T79' },
                trapCurHit,
              ],
              anchorIndex: 4,
            },
    })
    assert.equal(trapOut.filter((x) => x.kind === 'divider').length, 1)

    // Exhaustive 1/2/3-hit grep -C N divider check with ±(N+1) peek: divider iff omitted lines >= 1 (gap > 2*N)
    const M = 13
    const N: InlineContextSize = 3
    const sameNsLines = makeStreamLines('pod-a', M, {
      fixedTs: '2026-11-02T11:30:00.999999999Z',
      prefix: 'P',
    })
    const sameNsPeekLookup = (_hk: string, entry: MockLog): InlineContextEntryState<MockLog> => {
      const aIdx = sameNsLines.findIndex((x) => x.message === entry.message)
      const s = Math.max(0, aIdx - (N + 1))
      const e = Math.min(M, aIdx + 1 + (N + 1))
      return { status: 'ready', entries: sameNsLines.slice(s, e), anchorIndex: aIdx - s }
    }
    const idxByMsg = new Map(sameNsLines.map((l, idx) => [l.message, idx]))
    for (let p = 0; p < M; p++) {
      for (let q = p + 1; q < M; q++) {
        for (let r = q + 1; r < M; r++) {
          for (const sortAsc of [true, false]) {
            // Feed VLog tie-break order ([p, q, r] in desc, [r, q, p] in asc)
            const inputIdx = sortAsc ? [r, q, p] : [p, q, r]
            const out: InlineDisplayItem<MockLog>[] = buildInlineDisplayItems<MockLog>({
              enabled: true,
              contextSize: N,
              sortedHits: inputIdx.map((idx, k) => ({ key: `pk-${k}-${idx}`, entry: sameNsLines[idx] })),
              sortAsc,
              getStreamKey: (e) => e.stream,
              getContextForHit: sameNsPeekLookup,
            })
            if (q - p - 1 <= 2 * (N + 1) - 1 && r - q - 1 <= 2 * (N + 1) - 1) {
              const covered = new Set<number>()
              for (const hIdx of [p, q, r]) {
                for (let x = Math.max(0, hIdx - N); x <= Math.min(M - 1, hIdx + N); x++) {
                  covered.add(x)
                }
              }
              const expectedOrder: number[] = [...covered].toSorted((a, b) => (sortAsc ? a - b : b - a))
              assert.deepEqual(
                out.filter((x) => x.kind !== 'divider').map((x) => idxByMsg.get(x.entry.message)!),
                expectedOrder,
              )
              const expectedDividers: number =
                (q - p - 1 > 2 * N ? 1 : 0) + (r - q - 1 > 2 * N ? 1 : 0)
              assert.equal(out.filter((x) => x.kind === 'divider').length, expectedDividers)
            }
          }
        }
      }
    }
  })
})


