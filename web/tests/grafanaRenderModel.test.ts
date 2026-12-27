import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import type { GrafanaSeries, NormalizedPanel } from '../src/api/grafana.ts'
import {
  buildBarChartOption,
  buildGaugeThresholdStops,
  buildPieChartOption,
  buildPieLayout,
  buildTimeseriesChartOption,
  computeGaugeLayout,
  computeSectionGridLayout,
  computeStatHeroFontSize,
  resolveFieldOverrides,
  resolveLegendCalcs,
  toggleLegendSeriesIsolation,
  truncateLegendLabel,
  type NormalizedPanelExtended,
} from '../src/views/grafana/grafanaOverrides.ts'

const TEST_PALETTE = ['#60a5fa', '#2dd4bf', '#a78bfa', '#38bdf8', '#f472b6']

function makePanel(patch: Partial<NormalizedPanelExtended> = {}): NormalizedPanelExtended {
  return {
    id: 1,
    title: 'Test Panel',
    description: '',
    type: 'timeseries',
    rawType: 'timeseries',
    gridPos: { x: 0, y: 0, w: 12, h: 8 },
    unit: 'percent',
    decimals: null,
    min: null,
    max: null,
    stackMode: 'none',
    fillOpacity: 15,
    drawStyle: 'line',
    legendMode: 'list',
    legendCalcs: [],
    reducer: 'lastNotNull',
    sparkline: false,
    orientation: 'vertical',
    textMode: 'markdown',
    textContent: '',
    thresholds: [],
    mappings: [],
    targetsSummary: [],
    unsupportedReason: '',
    externalPanelUrl: '',
    ...patch,
  }
}

describe('grafanaOverrides: true gridPos.x/y asymmetric layout', () => {
  it('preserves asymmetric column & relative row spans and compresses empty vertical gaps', () => {
    const panels: NormalizedPanel[] = [
      makePanel({ id: 1, gridPos: { x: 0, y: 20, w: 12, h: 12 } }),
      makePanel({ id: 2, gridPos: { x: 12, y: 20, w: 12, h: 6 } }),
      makePanel({ id: 3, gridPos: { x: 12, y: 26, w: 12, h: 6 } }),
      // Empty gap y=32..49 should collapse cleanly to relY=12
      makePanel({ id: 4, gridPos: { x: 0, y: 50, w: 24, h: 8 } }),
    ]

    const layout = computeSectionGridLayout(panels)
    assert.deepEqual(
      { x: layout.get(1)?.x, relY: layout.get(1)?.relY, w: layout.get(1)?.w, h: layout.get(1)?.h },
      { x: 0, relY: 0, w: 12, h: 12 },
    )
    assert.deepEqual(
      { x: layout.get(2)?.x, relY: layout.get(2)?.relY, w: layout.get(2)?.w, h: layout.get(2)?.h },
      { x: 12, relY: 0, w: 12, h: 6 },
    )
    assert.deepEqual(
      { x: layout.get(3)?.x, relY: layout.get(3)?.relY, w: layout.get(3)?.w, h: layout.get(3)?.h },
      { x: 12, relY: 6, w: 12, h: 6 },
    )
    assert.deepEqual(
      { x: layout.get(4)?.x, relY: layout.get(4)?.relY, w: layout.get(4)?.w, h: layout.get(4)?.h },
      { x: 0, relY: 12, w: 24, h: 8 },
    )
  })

  it('pushes colliding panels downward when raw gridPos overlaps', () => {
    const panels: NormalizedPanel[] = [
      makePanel({ id: 10, gridPos: { x: 0, y: 0, w: 12, h: 8 } }),
      makePanel({ id: 11, gridPos: { x: 0, y: 0, w: 12, h: 6 } }),
    ]
    const layout = computeSectionGridLayout(panels)
    assert.equal(layout.get(10)?.relY, 0)
    assert.equal(layout.get(11)?.relY, 8)
  })
})

describe('grafanaOverrides: fieldConfig.overrides & legend controls', () => {
  it('resolves byName, byRegexp, and byFrameRefID overrides in declaration order', () => {
    const panel = makePanel({
      overrides: [
        {
          matcherId: 'byRegexp',
          matcherOptions: '/tx/i',
          transform: 'negative-Y',
          axisPlacement: 'right',
          color: 'orange',
        },
        {
          matcherId: 'byFrameRefID',
          matcherOptions: 'B',
          unit: 'Bps',
          decimals: 1,
          drawStyle: 'bars',
        },
        {
          matcherId: 'byName',
          matcherOptions: 'net-tx',
          displayName: 'Outbound TX',
        },
      ],
    })

    const resolved = resolveFieldOverrides(panel, 'net-tx', 'B')
    assert.equal(resolved.transform, 'negative-Y')
    assert.equal(resolved.axisPlacement, 'right')
    assert.equal(resolved.color, '#d97757')
    assert.equal(resolved.unit, 'Bps')
    assert.equal(resolved.decimals, 1)
    assert.equal(resolved.drawStyle, 'bars')
    assert.equal(resolved.displayName, 'Outbound TX')
  })

  it('normalizes legendCalcs and handles click-to-isolate + Ctrl+click toggle', () => {
    const cols = resolveLegendCalcs(['min', 'mean', 'lastNotNull'])
    assert.deepEqual(
      cols.map((c) => c.label),
      ['Min', 'Avg', 'Last'],
    )
    assert.deepEqual(
      resolveLegendCalcs([]).map((c) => c.label),
      ['Min', 'Max', 'Last'],
    )

    const all = ['s1', 's2', 's3']
    const isolated = toggleLegendSeriesIsolation(new Set(), 's1', all, false)
    assert.deepEqual(Array.from(isolated), ['s2', 's3'])

    // Clicking the already isolated series restores all
    const restored = toggleLegendSeriesIsolation(isolated, 's1', all, false)
    assert.equal(restored.size, 0)

    // Ctrl+click toggles individual series visibility
    const toggled = toggleLegendSeriesIsolation(isolated, 's2', all, true)
    assert.deepEqual(Array.from(toggled), ['s3'])
  })
})

describe('grafanaOverrides: ResizeObserver dynamic scaling & PieChart/BarChart collision fixes', () => {
  it('scales Stat hero fontSize by both string length and container width', () => {
    const wideShort = computeStatHeroFontSize({
      text: '98%',
      tileWidth: 280,
      tileHeight: 120,
      compact: false,
      hasLabel: false,
      hasSparkline: false,
    })
    const narrowLong = computeStatHeroFontSize({
      text: '123.45 GiB/s',
      tileWidth: 110,
      tileHeight: 90,
      compact: true,
      hasLabel: true,
      hasSparkline: false,
    })
    assert.ok(wideShort >= 22 && Number.isInteger(wideShort))
    assert.ok(narrowLong >= 12 && narrowLong < wideShort && Number.isInteger(narrowLong))
  })

  it('scales Gauge fontSize/lineWidth and builds monotonic threshold stops', () => {
    const small = computeGaugeLayout({
      text: '88.4 GiB',
      tileWidth: 112,
      tileHeight: 96,
      hasLabel: true,
    })
    const large = computeGaugeLayout({
      text: '42%',
      tileWidth: 320,
      tileHeight: 220,
      hasLabel: false,
    })
    assert.ok(small.fontSize >= 11 && small.fontSize < large.fontSize)
    assert.ok(small.lineWidth >= 5 && small.lineWidth <= 11)

    const stops = buildGaugeThresholdStops(
      0,
      100,
      [
        { value: null, color: 'green' },
        { value: 70, color: 'yellow' },
        { value: 90, color: 'red' },
      ],
      'rgba(0,0,0,0.1)',
    )
    assert.equal(stops.length, 3)
    assert.equal(stops[0][0], 0.7)
    assert.equal(stops[1][0], 0.9)
    assert.equal(stops[2][0], 1)
  })

  it('switches PieChart legend to bottom on narrow panels and caps vertical legend <= 42% on wide panels', () => {
    const narrow = buildPieLayout(260, 200)
    assert.equal(narrow.legendOrient, 'horizontal')
    assert.deepEqual(narrow.center, ['50%', '42%'])

    const wide = buildPieLayout(500, 240)
    assert.equal(wide.legendOrient, 'vertical')
    assert.ok(wide.legendMaxWidth <= Math.floor(500 * 0.42))
    assert.equal(truncateLegendLabel('very-long-pod-name-123456', 10), 'very-long…')

    const pieOpt = buildPieChartOption({
      panel: makePanel({ type: 'piechart', unit: 'short' }),
      slices: [{ name: 'kube-apiserver-master-01', value: 42 }],
      bodyWidth: 480,
      bodyHeight: 240,
      borderColor: '#181a20',
      palette: TEST_PALETTE,
    })
    const legend = pieOpt.legend as { width?: number; tooltip?: { show?: boolean } }
    assert.ok((legend.width ?? 999) <= Math.floor(480 * 0.42))
    assert.equal(legend.tooltip?.show, true)
  })

  it('configures BarChart axes with hideOverlap, containLabel, and edge label alignment', () => {
    const barOpt = buildBarChartOption({
      panel: makePanel({ type: 'barchart', orientation: 'vertical', unit: 'short' }),
      series: [
        { name: 'pod-a', refId: 'A', points: [[1700000000, 12]] },
        { name: 'pod-b', refId: 'B', points: [[1700000000, 24]] },
      ],
      palette: TEST_PALETTE,
    })
    assert.equal((barOpt.grid as { containLabel?: boolean }).containLabel, true)
    const xAxis = barOpt.xAxis as { axisLabel?: { hideOverlap?: boolean; alignMinLabel?: string; alignMaxLabel?: string } }
    const yAxis = barOpt.yAxis as { axisLabel?: { hideOverlap?: boolean } }
    assert.equal(xAxis.axisLabel?.hideOverlap, true)
    assert.equal(xAxis.axisLabel?.alignMinLabel, 'left')
    assert.equal(xAxis.axisLabel?.alignMaxLabel, 'right')
    assert.equal(yAxis.axisLabel?.hideOverlap, true)
  })
})

describe('grafanaOverrides: Timeseries interpolation, sampling, gradient & palette contract', () => {
  it('applies stepAfter interpolation, disables lttb on stacked/short series, and builds area gradients', () => {
    const shortPoints: [number, number | null][] = [
      [1700000000, 10],
      [1700000060, 80],
      [1700000120, 20],
    ]
    const s1: GrafanaSeries = { name: 'rx', refId: 'A', points: shortPoints }
    const s2: GrafanaSeries = { name: 'tx', refId: 'B', points: shortPoints }

    const opt = buildTimeseriesChartOption({
      panel: makePanel({
        lineInterpolation: 'stepAfter',
        fillOpacity: 25,
        overrides: [
          {
            matcherId: 'byName',
            matcherOptions: 'tx',
            transform: 'negative-Y',
            axisPlacement: 'right',
          },
        ],
      }),
      visibleEntries: [
        { label: 'rx', color: '#60a5fa', unit: 'Bps', series: s1, ov: {} },
        {
          label: 'tx',
          color: '#2dd4bf',
          unit: 'Bps',
          series: s2,
          ov: { transform: 'negative-Y', axisPlacement: 'right' },
        },
      ],
      startSec: 1700000000,
      endSec: 1700000120,
      chartHeight: 220,
      palette: TEST_PALETTE,
    })

    const seriesArr = opt.series as { step?: string; sampling?: string; yAxisIndex?: number; data?: [number, number | null][]; areaStyle?: { color?: { type?: string } } }[]
    assert.equal(seriesArr[0].step, 'end')
    assert.equal(seriesArr[0].sampling, undefined)
    assert.equal(seriesArr[0].areaStyle?.color?.type, 'linear')
    assert.equal(seriesArr[1].yAxisIndex, 1)
    assert.equal(seriesArr[1].data?.[1]?.[1], -80)
    assert.ok(Array.isArray(opt.yAxis) && opt.yAxis.length === 2)
  })

  it('preserves CDS palettes and exposes Grafana high-contrast CVD-safe palette without error red', () => {
    const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
    const themeSrc = readFileSync(join(srcRoot, 'components', 'echartTheme.ts'), 'utf8')
    assert.match(themeSrc, /export const CDS_DARK_SERIES_PALETTE/)
    assert.match(themeSrc, /export const CDS_LIGHT_SERIES_PALETTE/)
    assert.match(themeSrc, /export const GRAFANA_DARK_SERIES_PALETTE/)
    assert.match(themeSrc, /export const GRAFANA_LIGHT_SERIES_PALETTE/)
    assert.match(themeSrc, /export function getGrafanaSeriesPalette/)

    const grafanaBlock = themeSrc.slice(
      themeSrc.indexOf('GRAFANA_DARK_SERIES_PALETTE'),
      themeSrc.indexOf('export function getGrafanaSeriesPalette'),
    )
    assert.doesNotMatch(
      grafanaBlock,
      /#f87171|#dc2626|#f59e0b|#d97706|#fb923c|#ea580c|#34d399|#059669|#facc15|#ca8a04/i,
    )
  })
})
