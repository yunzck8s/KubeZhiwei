import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { CorootHeatmapBucket, CorootTraceHeatmap } from '../src/api/coroot.ts'
import {
  buildOrderedHeatmapRows,
  computeHeatmapMaxRates,
  estimateColumnQuantileMs,
  getHeatmapCellMetrics,
  interpolateHeatmapColor,
  isUnboundedLatencyBucket,
  mapLatencyMsToY,
  normalizeHeatmapIntensity,
  resolveHeatmapSelectionRange,
  resolveHighlightedRowRange,
  resolveTraceSpanCount,
} from '../src/views/apm/traceHeatmapModel.ts'

function buildStandardBuckets(): CorootHeatmapBucket[] {
  const specs: Array<[string, number, number]> = [
    ['0–5ms', 0, 5],
    ['5–10ms', 5, 10],
    ['10–25ms', 10, 25],
    ['25–50ms', 25, 50],
    ['50–100ms', 50, 100],
    ['100–250ms', 100, 250],
    ['250–500ms', 250, 500],
    ['500ms–1s', 500, 1000],
    ['1–2.5s', 1000, 2500],
    ['2.5–5s', 2500, 5000],
    ['5–10s', 5000, 10000],
    ['>10s', 10000, 60000],
  ]
  return specs.map(([title, minMs, maxMs], idx) => ({
    name: String(idx),
    title,
    minMs,
    maxMs,
    counts: [0, 0, 0],
    raw_counts: [0, 0, 0],
  }))
}

function buildHeatmap(overrides: Partial<CorootTraceHeatmap> = {}): CorootTraceHeatmap {
  return {
    title: '请求延迟与错误热力分布 (req/s)',
    timestampsMs: [1733550000000, 1733550060000, 1733550120000],
    stepMs: 60000,
    buckets: buildStandardBuckets(),
    errors: [0, 0, 0],
    error_raw_counts: [0, 0, 0],
    ...overrides,
  }
}

describe('traceHeatmapModel low-rate normalization & CVD-safe color ramps', () => {
  it('dynamically normalizes low-rate cells (<0.2 req/s) without collapsing to a flat floor', () => {
    const hm = buildHeatmap({
      errors: [0, 0.017, 0.05],
      error_raw_counts: [0, 1, 3],
    })
    hm.buckets[3].counts = [0.017, 0.08, 0.15]
    hm.buckets[3].raw_counts = [1, 5, 9]

    const rows = buildOrderedHeatmapRows(hm)
    const { maxNormalRate, maxErrorRate } = computeHeatmapMaxRates(rows, 3, hm.stepMs)

    assert.equal(maxNormalRate, 0.15)
    assert.equal(maxErrorRate, 0.05)

    assert.equal(normalizeHeatmapIntensity(0, maxNormalRate), 0)
    const tLow = normalizeHeatmapIntensity(0.017, maxNormalRate)
    const tMid = normalizeHeatmapIntensity(0.08, maxNormalRate)
    const tPeak = normalizeHeatmapIntensity(0.15, maxNormalRate)

    assert.ok(tLow > 0 && tLow < tMid)
    assert.ok(tMid < tPeak)
    assert.equal(tPeak, 1)

    const cLow = interpolateHeatmapColor(tLow, 'normal', 'dark')
    const cPeak = interpolateHeatmapColor(tPeak, 'normal', 'dark')
    assert.notEqual(cLow, cPeak)

    const eLow = interpolateHeatmapColor(normalizeHeatmapIntensity(0.017, maxErrorRate), 'errors', 'light')
    const ePeak = interpolateHeatmapColor(normalizeHeatmapIntensity(0.05, maxErrorRate), 'errors', 'light')
    assert.notEqual(eLow, ePeak)
  })

  it('recovers effective rate from raw_counts when rounded rate is 0', () => {
    const hm = buildHeatmap()
    hm.buckets[0].counts = [0, 0, 0]
    hm.buckets[0].raw_counts = [0, 2, 0]
    const rows = buildOrderedHeatmapRows(hm)
    const { maxNormalRate } = computeHeatmapMaxRates(rows, 3, 60000)
    assert.ok(Math.abs(maxNormalRate - 2 / 60) < 1e-9)
  })
})

describe('traceHeatmapModel selection bounds & single-bucket row highlighting', () => {
  it('treats 5–10s (maxMs = 10000) as bounded and >=10s / maxMs <= 0 as unbounded', () => {
    assert.equal(isUnboundedLatencyBucket({ minMs: 5000, maxMs: 10000 }), false)
    assert.equal(isUnboundedLatencyBucket({ minMs: 10000, maxMs: 60000 }), true)
    assert.equal(isUnboundedLatencyBucket({ minMs: 10000, maxMs: 0 }), true)

    const hm = buildHeatmap()
    const rows = buildOrderedHeatmapRows(hm)
    assert.equal(rows.length, 13)
    assert.equal(rows[0].label, 'Errors')
    assert.equal(rows[1].label, '>10s')
    assert.equal(rows[2].label, '5–10s')

    const sel5to10 = resolveHeatmapSelectionRange(rows, hm.timestampsMs, hm.stepMs, 2, 2, 1, 1)
    assert.deepEqual(sel5to10, {
      tsFrom: hm.timestampsMs[1],
      tsTo: hm.timestampsMs[1] + hm.stepMs,
      durFromMs: 5000,
      durToMs: 10000,
      errors: undefined,
    })

    const selOver10 = resolveHeatmapSelectionRange(rows, hm.timestampsMs, hm.stepMs, 1, 1, 0, 0)
    assert.deepEqual(selOver10, {
      tsFrom: hm.timestampsMs[0],
      tsTo: hm.timestampsMs[0] + hm.stepMs,
      durFromMs: 10000,
      durToMs: undefined,
      errors: undefined,
    })

    const selErrors = resolveHeatmapSelectionRange(rows, hm.timestampsMs, hm.stepMs, 0, 0, 2, 2)
    assert.deepEqual(selErrors, {
      tsFrom: hm.timestampsMs[2],
      tsTo: hm.timestampsMs[2] + hm.stepMs,
      errors: true,
    })
  })

  it('highlights ONLY the selected single bucket row (no 3-row bleed)', () => {
    const hm = buildHeatmap()
    const rows = buildOrderedHeatmapRows(hm)

    // 选中 100–250ms（在倒序矩阵中处于第 7 行：Errors=0, >10s=1, 5-10s=2, 2.5-5s=3, 1-2.5s=4, 500ms-1s=5, 250-500ms=6, 100-250ms=7）
    const idx100to250 = rows.findIndex((r) => r.label === '100–250ms')
    assert.equal(idx100to250, 7)

    const selSingle = resolveHeatmapSelectionRange(
      rows,
      hm.timestampsMs,
      hm.stepMs,
      idx100to250,
      idx100to250,
      1,
      1,
    )
    const highlighted = resolveHighlightedRowRange(rows, selSingle)
    assert.equal(highlighted.rStart, idx100to250)
    assert.equal(highlighted.rEnd, idx100to250)

    // 5–10s 仅高亮第 2 行，绝不溢出到 2.5–5s 或 >10s
    const sel5to10 = resolveHeatmapSelectionRange(rows, hm.timestampsMs, hm.stepMs, 2, 2, 0, 0)
    assert.deepEqual(resolveHighlightedRowRange(rows, sel5to10), { rStart: 2, rEnd: 2 })

    // 快捷按钮 >500ms 慢调用高亮 500ms–1s 至 >10s（行 1..5），不误包含 250–500ms（行 6）
    assert.deepEqual(
      resolveHighlightedRowRange(rows, { durFromMs: 500, durToMs: undefined }),
      { rStart: 1, rEnd: 5 },
    )
  })
})

describe('traceHeatmapModel tooltip formatting, quantile curves & spanCount', () => {
  it('formats integer raw_count + rate + errors cleanly and never emits fractional counts like "0.017 次"', () => {
    const hm = buildHeatmap({
      errors: [0, 0.05, 0],
      error_raw_counts: [0, 3, 0],
      p50_ms: [12, 145, 20],
      p95_ms: [45, 420, 80],
    })
    const b100 = hm.buckets.find((b) => b.title === '100–250ms')
    assert.ok(b100)
    b100.counts = [0, 0.7, 0.017]
    b100.raw_counts = [0, 42, undefined as unknown as number]

    const rows = buildOrderedHeatmapRows(hm)
    const rowIdx = rows.findIndex((r) => r.label === '100–250ms')

    const tipExplicit = getHeatmapCellMetrics(hm, rows, rowIdx, 1)
    assert.ok(tipExplicit)
    assert.equal(tipExplicit.rawCount, 42)
    assert.equal(tipExplicit.rawCountText, '42 次')
    assert.equal(tipExplicit.rateText, '0.70 req/s')
    assert.equal(tipExplicit.errorText, '3 次')
    assert.equal(tipExplicit.rowLabel, '100–250ms')
    assert.equal(tipExplicit.p50Ms, 145)
    assert.equal(tipExplicit.p95Ms, 420)
    assert.match(tipExplicit.timeSliceText, /^\d{2}:\d{2}:\d{2} – \d{2}:\d{2}:\d{2}$/)

    // 当缺失 raw_counts 时也必须折算为整数请求次数，严禁出现 "0.017 次"
    b100.raw_counts = undefined
    const tipFallback = getHeatmapCellMetrics(hm, rows, rowIdx, 2)
    assert.ok(tipFallback)
    assert.equal(tipFallback.rawCount, 1)
    assert.equal(tipFallback.rawCountText, '1 次')
    assert.equal(tipFallback.rateText, '0.017 req/s')
  })

  it('estimates quantiles & maps latency ms monotonically onto Y coordinates', () => {
    const hm = buildHeatmap()
    hm.buckets[4].counts = [1, 0, 0] // 50–100ms
    hm.buckets[5].counts = [1, 0, 0] // 100–250ms
    const rows = buildOrderedHeatmapRows(hm)

    assert.equal(estimateColumnQuantileMs(rows, 1, 0.5, hm.stepMs), null)
    const p50 = estimateColumnQuantileMs(rows, 0, 0.5, hm.stepMs)
    assert.ok(p50 !== null && p50 >= 95 && p50 <= 105)

    const yLow = mapLatencyMsToY(20, rows, 10, 14)
    const yHigh = mapLatencyMsToY(400, rows, 10, 14)
    assert.ok(yLow !== null && yHigh !== null && yHigh < yLow)
  })

  it('resolves eBPF span count from spanCount / span_count with fallback 1', () => {
    assert.equal(resolveTraceSpanCount({ spanCount: 7 }), 7)
    assert.equal(resolveTraceSpanCount({ span_count: 5 }), 5)
    assert.equal(resolveTraceSpanCount({}), 1)
  })
})
