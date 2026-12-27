import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { ChartLine, ExternalLink, Info, Maximize2, TriangleAlert } from 'lucide-react'
import type { EChartsOption } from 'echarts'
import {
  type GrafanaLogEntry,
  type GrafanaPanelQueryResult,
  type GrafanaSeries,
  type NormalizedPanel,
} from '../../api/grafana'
import { useApp } from '../../context/AppContext'
import type { GrafanaManualPanelWork } from '../../lib/manualRefresh'
import { EChart } from '../../components/EChart'
import { getChartSurfaceColor, getGrafanaSeriesPalette } from '../../components/echartTheme'

const seriesPalette = (t: string) => getGrafanaSeriesPalette(t)
import { Markdown } from '../../components/Markdown'
import { CodeBlock } from '../../components/cds/CodeBlock'
import { CdsButton, Card, EmptyState, Mono, SkeletonBlock, Spinner } from '../../components/ui'
import { MorphSurface } from '../../components/motion/MorphSurface'
import { Badge } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Dialog, DialogBody, DialogContent, DialogHeader, DialogTitle } from '../../components/ui/dialog'
import { SimpleTooltip } from '../../components/ui/tooltip'
import {
  ALL_VAR_SENTINEL,
  applyValueMappings,
  buildExternalUrlWithContext,
  formatGrafanaValue,
  interpolateTextVariables,
  reduceSeriesValue,
  resolveThresholdColor,
  type ConcurrencyPool,
} from './grafanaModel'
import {
  buildAreaGradient,
  buildBarChartOption,
  buildGaugeThresholdStops,
  buildPieChartOption,
  buildTimeseriesChartOption,
  colorWithAlpha,
  computeGaugeLayout,
  computeStatHeroFontSize,
  resolveFieldOverrides,
  resolveSeriesOverrideStyle,
  toggleLegendSeriesIsolation,
  type GrafanaTableDataExtended,
  type NormalizedPanelExtended,
  type PanelGridPlacement,
} from './grafanaOverrides'
import { GrafanaLegend, type GrafanaLegendSeriesItem } from './GrafanaLegend'
import { useGrafanaPanelRequest } from './useGrafanaPanelRequest'
import { isClickHouseNginxPanel } from '../nginx-analytics/nginxAnalyticsModel'

// 面板顶栏的 24px 方形图标钮（antd small text 钮同尺寸）
const ICON_BTN_STYLE = { width: 'var(--cds-h-control--xs)', paddingInline: 0 } as const

function htmlToSafeMarkdown(html: string): string {
  if (!html) return ''
  return html
    .replace(/<script[\s\S]*?<\/script>/gi, '')
    .replace(/<style[\s\S]*?<\/style>/gi, '')
    .replace(/<br\s*\/?>/gi, '\n')
    .replace(/<\/(p|div|h[1-6]|tr)>/gi, '\n\n')
    .replace(/<li[^>]*>/gi, '- ')
    .replace(/<\/li>/gi, '\n')
    .replace(/<a[^>]*href=["']([^"']+)["'][^>]*>([\s\S]*?)<\/a>/gi, '[$2]($1)')
    .replace(/<[^>]+>/g, '')
    .replace(/&nbsp;/gi, ' ')
    .replace(/&lt;/gi, '<')
    .replace(/&gt;/gi, '>')
    .replace(/&amp;/gi, '&')
    .replace(/\n{3,}/g, '\n\n')
    .trim()
}

export interface GrafanaPanelCardProps {
  cluster: string
  dashboardUid: string
  connectGroup: string
  panel: NormalizedPanel
  placement?: PanelGridPlacement
  sectionOpen: boolean
  varsReady: boolean
  vars: Record<string, string[]>
  startSec: number
  endSec: number
  stepSec: number
  refreshTick: number
  manualGen?: number
  manualPanelWork: GrafanaManualPanelWork
  queryPool: ConcurrencyPool
  nginxAnalyticsHref?: string
}

export function GrafanaPanelCard({
  cluster,
  dashboardUid,
  connectGroup,
  panel,
  placement,
  sectionOpen,
  varsReady,
  vars,
  startSec,
  endSec,
  stepSec,
  refreshTick,
  manualGen = 0,
  manualPanelWork,
  queryPool,
  nginxAnalyticsHref,
}: GrafanaPanelCardProps) {
  const cardWrapperRef = useRef<HTMLDivElement | null>(null)
  const bodyRef = useRef<HTMLDivElement | null>(null)
  const [hasEnteredView, setHasEnteredView] = useState(
    () => typeof IntersectionObserver === 'undefined',
  )
  const [zoomOpen, setZoomOpen] = useState(false)
  const [bodySize, setBodySize] = useState<{ width: number; height: number }>({
    width: 0,
    height: 0,
  })

  // 切集群或切大盘时同步清空旧面板结果（Zero-Flicker 铁律）
  const envKey = `${cluster}::${dashboardUid}::${panel.id}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  const [result, setResult] = useState<GrafanaPanelQueryResult | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)

  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setResult(null)
    setError(null)
    setLoading(false)
    setHasEnteredView(typeof IntersectionObserver === 'undefined')
    setZoomOpen(false)
  }

  const isStaticPanel = panel.type === 'text' || panel.type === 'unsupported'
  const varsJsonKey = useMemo(() => JSON.stringify(vars), [vars])
  const queryEligible = !isStaticPanel && sectionOpen && hasEnteredView
  const shouldQuery = queryEligible && varsReady
  const queryKey = shouldQuery
    ? `${envKey}::${startSec}::${endSec}::${stepSec}::${varsJsonKey}::${refreshTick}`
    : ''
  const [prevQueryKey, setPrevQueryKey] = useState(queryKey)
  if (prevQueryKey !== queryKey) {
    setPrevQueryKey(queryKey)
    if (shouldQuery) {
      setLoading(true)
      setError(null)
    } else if (loading) {
      setLoading(false)
    }
  }

  // IntersectionObserver 视口懒加载：滚入视口前 260px 预热，折叠行内面板不触发
  useEffect(() => {
    if (isStaticPanel || hasEnteredView || !sectionOpen) return
    const el = cardWrapperRef.current
    if (!el || typeof IntersectionObserver === 'undefined') return
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          setHasEnteredView(true)
          io.disconnect()
        }
      },
      { rootMargin: '260px 0px' },
    )
    io.observe(el)
    return () => io.disconnect()
  }, [isStaticPanel, hasEnteredView, sectionOpen, envKey])

  useGrafanaPanelRequest({
    eligible: queryEligible, varsReady, cluster, dashboardUid, panelId: panel.id,
    startSec, endSec, stepSec, vars, varsJsonKey, refreshTick, manualGen, manualPanelWork, queryPool,
    setResult, setError, setLoading,
  })

  const displayTitle = useMemo(
    () => interpolateTextVariables(panel.title || `Panel #${panel.id}`, vars),
    [panel.title, panel.id, vars],
  )
  const displayDesc = useMemo(
    () => interpolateTextVariables(panel.description || '', vars),
    [panel.description, vars],
  )
  const externalPanelHref = useMemo(
    () =>
      buildExternalUrlWithContext(panel.externalPanelUrl, {
        startSec,
        endSec,
        vars,
      }),
    [panel.externalPanelUrl, startSec, endSec, vars],
  )

  // 测量面板主体容器真实宽高（驱动 Gauge / Stat / Pie 动态无重叠缩放）
  useEffect(() => {
    const el = bodyRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    let rafId = 0
    const update = () => {
      const w = Math.round(el.clientWidth)
      const h = Math.round(el.clientHeight)
      if (w > 0 && h > 0) {
        setBodySize((prev) =>
          Math.abs(prev.width - w) >= 2 || Math.abs(prev.height - h) >= 2
            ? { width: w, height: h }
            : prev,
        )
      }
    }
    update()
    const ro = new ResizeObserver(() => {
      if (rafId) cancelAnimationFrame(rafId)
      rafId = requestAnimationFrame(update)
    })
    ro.observe(el)
    return () => {
      if (rafId) cancelAnimationFrame(rafId)
      ro.disconnect()
    }
  }, [sectionOpen])

  // Grafana 24 列栅格真实坐标与高度换算
  const colSpan = placement?.w ?? Math.min(24, Math.max(1, Math.round(panel.gridPos?.w || 12)))
  const rawH = placement?.h ?? Math.max(3, panel.gridPos?.h || 8)
  const minCardPx = panel.type === 'stat' ? 100 : 128
  const cardHeight = placement?.cardHeight ?? Math.max(minCardPx, rawH * 28 + (rawH - 1) * 8)
  const fallbackBodyHeight = Math.max(60, cardHeight - 46)
  const bodyHeight = bodySize.height > 0 ? bodySize.height : fallbackBodyHeight
  const bodyWidth = bodySize.width > 0 ? bodySize.width : Math.max(180, colSpan * 48)

  const showSkeleton = !isStaticPanel && (!varsReady || !hasEnteredView || loading) && !result && !error
  const isRevalidating = loading && Boolean(result)

  const gridItemStyle: React.CSSProperties & Record<string, string | number> = {
    '--gf-span': colSpan,
    '--gf-span-md': placement?.mdSpan ?? (colSpan <= 8 ? 12 : 24),
    gridColumn: placement ? `${placement.x + 1} / span ${colSpan}` : `span ${colSpan}`,
    ...(placement ? { gridRow: `${placement.relY + 1} / span ${placement.h}` } : {}),
    minWidth: 0,
  }

  return (
    <div
      ref={cardWrapperRef}
      className="grafana-grid-item"
      style={gridItemStyle}
    >
      <Card
        style={{
          padding: '10px 14px 12px',
          height: panel.type === 'text' ? undefined : '100%',
          minHeight: panel.type === 'text' ? 96 : cardHeight,
          display: 'flex',
          flexDirection: 'column',
          overflow: 'hidden',
        }}
      >
        {/* 面板顶栏（遵循 1-Border Rule，无冗余分割横线） */}
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 8,
            height: 24,
            marginBottom: 6,
            flexShrink: 0,
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0, flex: 1 }}>
            <span
              title={displayTitle}
              style={{
                fontSize: 13,
                fontWeight: 600,
                color: 'var(--cds-text-primary)',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              {displayTitle}
            </span>
            {displayDesc && (
              <SimpleTooltip title={displayDesc}>
                <span role="img" aria-label="面板说明" style={{ display: 'inline-flex', flexShrink: 0 }}>
                  <Info size={12} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />
                </span>
              </SimpleTooltip>
            )}
            {isRevalidating && <Spinner size={12} />}
          </div>

          <div style={{ display: 'flex', alignItems: 'center', gap: 2, flexShrink: 0 }}>
            {externalPanelHref && (
              <SimpleTooltip title="在 Grafana 原站单面板打开">
                <CdsButton
                  variant="ghost"
                  size="xs"
                  style={ICON_BTN_STYLE}
                  aria-label={`在原站打开面板 ${displayTitle}`}
                  icon={<ExternalLink size={12} style={{ color: 'var(--cds-text-tertiary)' }} />}
                  onClick={() => window.open(externalPanelHref, '_blank', 'noopener,noreferrer')}
                />
              </SimpleTooltip>
            )}
            <SimpleTooltip title="全屏放大与查看查询语句">
              <CdsButton
                variant="ghost"
                size="xs"
                style={ICON_BTN_STYLE}
                aria-label={`全屏放大面板 ${displayTitle}`}
                icon={<Maximize2 size={12} style={{ color: 'var(--cds-text-tertiary)' }} />}
                onClick={() => setZoomOpen(true)}
              />
            </SimpleTooltip>
          </div>
        </div>

        {/* 面板主体渲染区 */}
        <div ref={bodyRef} style={{ flex: 1, minHeight: 0, position: 'relative' }}>
          {showSkeleton ? (
            <div style={{ paddingTop: 8 }}>
              <SkeletonBlock rows={Math.max(2, Math.min(6, Math.floor(bodyHeight / 34)))} />
            </div>
          ) : error && !result ? (
            <div
              style={{
                height: '100%',
                display: 'flex',
                flexDirection: 'column',
                alignItems: 'center',
                justifyContent: 'center',
                textAlign: 'center',
                padding: '8px 12px',
                color: 'var(--cds-text-tertiary)',
                fontSize: 12,
                gap: 6,
              }}
            >
              <TriangleAlert size={16} aria-hidden="true" style={{ color: 'var(--cds-warning)' }} />
              <span style={{ maxWidth: 360, wordBreak: 'break-word' }}>{error}</span>
            </div>
          ) : (
            <PanelBodyRenderer
              panel={panel}
              result={result}
              vars={vars}
              startSec={startSec}
              endSec={endSec}
              bodyWidth={bodyWidth}
              bodyHeight={bodyHeight}
              connectGroup={connectGroup}
              externalPanelHref={externalPanelHref}
              dashboardUid={dashboardUid}
              nginxAnalyticsHref={nginxAnalyticsHref}
            />
          )}
        </div>
      </Card>

      {zoomOpen && (
        <PanelZoomModal
          open={zoomOpen}
          onClose={() => setZoomOpen(false)}
          title={displayTitle}
          description={displayDesc}
          panel={panel}
          result={result}
          vars={vars}
          startSec={startSec}
          endSec={endSec}
          externalPanelHref={externalPanelHref}
          dashboardUid={dashboardUid}
          nginxAnalyticsHref={nginxAnalyticsHref}
        />
      )}
    </div>
  )
}

function PanelBodyRenderer({
  panel,
  result,
  vars,
  startSec,
  endSec,
  bodyWidth,
  bodyHeight,
  connectGroup,
  externalPanelHref,
  dashboardUid,
  nginxAnalyticsHref,
}: {
  panel: NormalizedPanel
  result: GrafanaPanelQueryResult | null
  vars: Record<string, string[]>
  startSec: number
  endSec: number
  bodyWidth: number
  bodyHeight: number
  connectGroup?: string
  externalPanelHref: string
  dashboardUid?: string
  nginxAnalyticsHref?: string
}) {
  const runtimeUnsupported = result?.unsupportedReason || panel.unsupportedReason
  if (panel.type === 'unsupported' || Boolean(result?.unsupportedReason)) {
    return (
      <UnsupportedPanelBody
        panel={panel}
        reason={runtimeUnsupported || `暂不支持 ${panel.rawType || '自定义插件'} 面板原生渲染`}
        externalPanelHref={externalPanelHref}
        dashboardUid={dashboardUid}
        nginxAnalyticsHref={nginxAnalyticsHref}
      />
    )
  }

  switch (panel.type) {
    case 'text':
      return <TextPanelBody panel={panel} vars={vars} />
    case 'stat':
      return <StatPanelBody panel={panel} series={result?.series ?? []} bodyWidth={bodyWidth} bodyHeight={bodyHeight} />
    case 'gauge':
      return <GaugePanelBody panel={panel} series={result?.series ?? []} bodyWidth={bodyWidth} bodyHeight={bodyHeight} />
    case 'bargauge':
      return <BarGaugePanelBody panel={panel} series={result?.series ?? []} bodyHeight={bodyHeight} />
    case 'barchart':
      return <BarChartPanelBody panel={panel} series={result?.series ?? []} bodyHeight={bodyHeight} />
    case 'piechart':
      return <PieChartPanelBody panel={panel} series={result?.series ?? []} bodyWidth={bodyWidth} bodyHeight={bodyHeight} />
    case 'table':
      return <TablePanelBody panel={panel} result={result} bodyHeight={bodyHeight} />
    case 'logs':
      return <LogsPanelBody result={result} vars={vars} bodyHeight={bodyHeight} />
    case 'timeseries':
    default:
      return (
        <TimeseriesPanelBody
          panel={panel}
          series={result?.series ?? []}
          startSec={startSec}
          endSec={endSec}
          bodyHeight={bodyHeight}
          connectGroup={connectGroup}
        />
      )
  }
}

// ============================ 1. Timeseries / Graph 面板 ============================

function TimeseriesPanelBody({
  panel, series, startSec, endSec, bodyHeight, connectGroup,
}: {
  panel: NormalizedPanel
  series: GrafanaSeries[]
  startSec: number
  endSec: number
  bodyHeight: number
  connectGroup?: string
}) {
  const { resolvedTheme } = useApp()
  const palette = seriesPalette(resolvedTheme)
  const extPanel = panel as NormalizedPanelExtended
  const [hiddenKeys, setHiddenKeys] = useState<Set<string>>(() => new Set())
  const [legendExpanded, setLegendExpanded] = useState(false)

  const seriesMeta = useMemo<GrafanaLegendSeriesItem[]>(() => {
    return series.map((s, idx) => {
      const ov = resolveSeriesOverrideStyle(extPanel, s)
      const rawColor = ov.color && !ov.color.startsWith('var(') ? ov.color : palette[idx % palette.length]
      return {
        key: `${s.refId}-${s.name}-${idx}`,
        label: ov.displayName || s.name || s.refId || `Series ${idx + 1}`,
        color: rawColor,
        unit: ov.unit || panel.unit,
        decimals: ov.decimals !== undefined ? ov.decimals : panel.decimals,
        series: s,
      }
    })
  }, [series, extPanel, palette, panel.unit, panel.decimals])

  const seriesSig = useMemo(() => seriesMeta.map((m) => m.key).join('|'), [seriesMeta])
  const [prevSeriesSig, setPrevSeriesSig] = useState(seriesSig)
  if (prevSeriesSig !== seriesSig) {
    setPrevSeriesSig(seriesSig)
    if (hiddenKeys.size > 0) setHiddenKeys(new Set())
  }

  const showLegend =
    panel.legendMode !== 'hidden' && series.length > 0 && series.length <= 40 && bodyHeight >= 140
  const isTableLegend = panel.legendMode === 'table' && bodyHeight >= 180
  const tableLegendH = Math.min(104, Math.max(66, 26 + Math.min(series.length, 4) * 20))
  const legendHeight = !showLegend ? 0 : isTableLegend ? tableLegendH : legendExpanded ? 88 : 28
  const chartHeight = Math.max(64, bodyHeight - legendHeight)

  const visibleEntries = useMemo(
    () =>
      seriesMeta
        .map((meta) => ({
          ...meta,
          ov: resolveSeriesOverrideStyle(extPanel, meta.series),
        }))
        .filter((item) => !hiddenKeys.has(item.key)),
    [seriesMeta, extPanel, hiddenKeys],
  )

  const option = useMemo<EChartsOption>(
    () =>
      buildTimeseriesChartOption({
        panel: extPanel,
        visibleEntries,
        startSec,
        endSec,
        chartHeight,
        palette,
      }),
    [extPanel, visibleEntries, startSec, endSec, chartHeight, palette],
  )

  if (series.length === 0) {
    return <PanelNoData />
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', height: '100%' }}>
      <EChart option={option} height={chartHeight} connectGroup={connectGroup} />
      {showLegend && (
        <GrafanaLegend
          items={seriesMeta}
          legendCalcs={panel.legendCalcs}
          isTable={isTableLegend}
          height={legendHeight}
          hiddenKeys={hiddenKeys}
          onExpandChange={setLegendExpanded}
          onToggleSeries={(key, multi) =>
            setHiddenKeys((prev) =>
              toggleLegendSeriesIsolation(
                prev,
                key,
                seriesMeta.map((m) => m.key),
                multi,
              ),
            )
          }
        />
      )}
    </div>
  )
}

// ============================ 2. Stat / Singlestat 面板 ============================

function StatPanelBody({
  panel,
  series,
  bodyWidth,
  bodyHeight,
}: {
  panel: NormalizedPanel
  series: GrafanaSeries[]
  bodyWidth: number
  bodyHeight: number
}) {
  if (series.length === 0) {
    return <PanelNoData />
  }

  // 多序列 Stat 卡片自适应分格展示（alignContent: start 防顶部瓷砖裁切）
  if (series.length > 1) {
    const minTileW = series.length > 4 ? 110 : 140
    const cols = Math.max(1, Math.floor((bodyWidth + 8) / (minTileW + 8)))
    const tileWidth = Math.max(96, Math.floor((bodyWidth - (cols - 1) * 8) / cols))
    const tileHeight = Math.max(54, Math.floor(bodyHeight / Math.max(1, Math.ceil(Math.min(series.length, 12) / cols))))
    return (
      <div
        className="cds-scroll-mask-y"
        style={{
          height: bodyHeight,
          overflowY: 'auto',
          display: 'grid',
          gridTemplateColumns: `repeat(auto-fit, minmax(${minTileW}px, 1fr))`,
          gap: 8,
          alignContent: 'start',
        }}
      >
        {series.slice(0, 12).map((s, idx) => (
          <SingleStatTile
            key={`${s.refId}-${s.name}-${idx}`}
            panel={panel}
            series={s}
            compact
            showLabel
            tileWidth={tileWidth}
            tileHeight={tileHeight}
          />
        ))}
      </div>
    )
  }

  return (
    <SingleStatTile
      panel={panel}
      series={series[0]}
      compact={false}
      showLabel={Boolean(series[0].name && series[0].name !== panel.title && series[0].name !== 'Value')}
      tileWidth={bodyWidth}
      tileHeight={bodyHeight}
    />
  )
}

function SingleStatTile({
  panel, series, compact, showLabel, tileWidth, tileHeight,
}: {
  panel: NormalizedPanel
  series: GrafanaSeries
  compact: boolean
  showLabel: boolean
  tileWidth: number
  tileHeight: number
}) {
  const { resolvedTheme } = useApp()
  const palette = seriesPalette(resolvedTheme)
  const extPanel = panel as NormalizedPanelExtended
  const ov = resolveSeriesOverrideStyle(extPanel, series)
  const numVal = reduceSeriesValue(series, panel.reducer || 'lastNotNull')
  const rawTextVal = (series.textValue ?? '').trim()

  const effUnit = ov.unit || panel.unit
  const effDecimals = ov.decimals !== undefined ? ov.decimals : panel.decimals
  const effThresholds = ov.thresholds?.length ? ov.thresholds : panel.thresholds
  const effMappings = ov.mappings?.length ? ov.mappings : panel.mappings

  const mapped = applyValueMappings(rawTextVal || numVal, effMappings)
  const displayStr = mapped.matched
    ? mapped.text
    : rawTextVal
      ? rawTextVal
      : formatGrafanaValue(numVal, effUnit, effDecimals)

  const semanticColor =
    ov.color || mapped.color || resolveThresholdColor(numVal, effThresholds) || 'var(--cds-text-primary)'
  const isBgMode = extPanel.colorMode === 'background' || extPanel.colorMode === 'background_solid'
  const hasTintBg = isBgMode && semanticColor !== 'var(--cds-text-primary)' && !semanticColor.startsWith('var(')

  const canSparkline =
    !compact && panel.sparkline && (series.points?.length ?? 0) > 2 && tileHeight >= 84
  const sparkHeight = canSparkline ? Math.min(42, Math.floor(tileHeight * 0.36)) : 0

  const sparkOption = useMemo<EChartsOption>(() => {
    if (!canSparkline) return {}
    const sparkOv = resolveSeriesOverrideStyle(extPanel, series)
    const sparkNum = reduceSeriesValue(series, extPanel.reducer || 'lastNotNull')
    const sparkTxt = (series.textValue ?? '').trim()
    const sparkMappings = sparkOv.mappings?.length ? sparkOv.mappings : extPanel.mappings
    const sparkThresholds = sparkOv.thresholds?.length ? sparkOv.thresholds : extPanel.thresholds
    const sparkMapped = applyValueMappings(sparkTxt || sparkNum, sparkMappings)
    const sparkSemantic =
      sparkOv.color || sparkMapped.color || resolveThresholdColor(sparkNum, sparkThresholds) || 'var(--cds-text-primary)'
    const lineColor = sparkSemantic.startsWith('var(') ? palette[0] : sparkSemantic
    return {
      animation: false,
      grid: { left: 0, right: 0, top: 2, bottom: 0 },
      xAxis: { type: 'time', show: false },
      yAxis: { type: 'value', show: false, scale: true },
      tooltip: { show: false },
      series: [
        {
          type: 'line',
          showSymbol: false,
          smooth: false,
          lineStyle: { width: 1.5, color: lineColor },
          areaStyle: { color: buildAreaGradient(lineColor, 0.22) },
          data: (series.points ?? []).map(([t, v]) => [t * 1000, v]),
        },
      ],
    }
  }, [canSparkline, extPanel, series, palette])

  const heroFontSize = computeStatHeroFontSize({
    text: displayStr,
    tileWidth,
    tileHeight,
    compact,
    hasLabel: Boolean(showLabel && series.name),
    hasSparkline: canSparkline,
  })

  return (
    <div
      style={{
        height: '100%',
        display: 'flex',
        flexDirection: 'column',
        justifyContent: 'space-between',
        minWidth: 0,
        ...(hasTintBg
          ? {
              background: colorWithAlpha(semanticColor, 0.14),
              borderRadius: 6,
              padding: compact ? '6px 8px' : '8px 12px',
            }
          : {}),
      }}
    >
      <div
        style={{
          flex: 1,
          display: 'flex',
          flexDirection: 'column',
          justifyContent: 'center',
          minWidth: 0,
        }}
      >
        {showLabel && series.name && (
          <div
            title={ov.displayName || series.name}
            style={{
              fontSize: 11,
              color: 'var(--cds-text-tertiary)',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
              marginBottom: 2,
            }}
          >
            {ov.displayName || series.name}
          </div>
        )}
        <div
          className="tabular-nums"
          title={displayStr}
          style={{
            fontSize: heroFontSize,
            fontWeight: 600,
            lineHeight: 1.2,
            letterSpacing: '-0.02em',
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
          }}
        >
          <span style={{ color: semanticColor }}>{displayStr}</span>
        </div>
      </div>

      {canSparkline && <EChart option={sparkOption} height={sparkHeight} />}
    </div>
  )
}

// ============================ 3. Gauge 圆弧仪表盘面板 ============================

function GaugePanelBody({
  panel,
  series,
  bodyWidth,
  bodyHeight,
}: {
  panel: NormalizedPanel
  series: GrafanaSeries[]
  bodyWidth: number
  bodyHeight: number
}) {
  if (series.length === 0) {
    return <PanelNoData />
  }
  if (series.length > 1) {
    const minTileW = series.length > 4 ? 120 : 150
    const cols = Math.max(1, Math.floor((bodyWidth + 8) / (minTileW + 8)))
    const tileWidth = Math.max(100, Math.floor((bodyWidth - (cols - 1) * 8) / cols))
    const rowsCount = Math.max(1, Math.ceil(Math.min(series.length, 12) / cols))
    const tileHeight = Math.max(96, Math.floor((bodyHeight - (rowsCount - 1) * 8) / rowsCount))
    return (
      <div
        className="cds-scroll-mask-y"
        style={{
          height: bodyHeight,
          overflowY: 'auto',
          display: 'grid',
          gridTemplateColumns: `repeat(auto-fit, minmax(${minTileW}px, 1fr))`,
          gap: 8,
          alignContent: 'start',
        }}
      >
        {series.slice(0, 12).map((s, idx) => (
          <SingleGaugeTile
            key={`${s.refId}-${s.name}-${idx}`}
            panel={panel}
            series={s}
            showLabel
            tileWidth={tileWidth}
            tileHeight={tileHeight}
          />
        ))}
      </div>
    )
  }

  return (
    <SingleGaugeTile
      panel={panel}
      series={series[0]}
      showLabel={false}
      tileWidth={bodyWidth}
      tileHeight={bodyHeight}
    />
  )
}

function SingleGaugeTile({
  panel,
  series,
  showLabel,
  tileWidth,
  tileHeight,
}: {
  panel: NormalizedPanel
  series: GrafanaSeries
  showLabel: boolean
  tileWidth: number
  tileHeight: number
}) {
  const { resolvedTheme } = useApp()
  const palette = seriesPalette(resolvedTheme)
  const numVal = reduceSeriesValue(series, panel.reducer || 'lastNotNull')

  const minBound = panel.min ?? 0
  const maxBound =
    panel.max ??
    (panel.unit === 'percent' ? 100 : panel.unit === 'percentunit' ? 1 : Math.max(100, (numVal ?? 0) * 1.25))

  const barColor =
    resolveThresholdColor(numVal, panel.thresholds) || palette[0]
  const resolvedBarColor = barColor.startsWith('var(') ? palette[0] : barColor
  const trackColor =
    resolvedTheme === 'light' ? 'rgba(20, 20, 19, 0.08)' : 'rgba(255, 255, 255, 0.08)'
  const textColor = resolvedTheme === 'light' ? '#111827' : '#e3e7ee'

  const formattedText = numVal != null ? formatGrafanaValue(numVal, panel.unit, panel.decimals) : '—'
  const chartH = showLabel ? Math.max(74, tileHeight - 18) : tileHeight
  const gaugeLayout = computeGaugeLayout({
    text: formattedText,
    tileWidth,
    tileHeight: chartH,
    hasLabel: showLabel,
  })
  const thresholdStops = useMemo(
    () => buildGaugeThresholdStops(minBound, maxBound > minBound ? maxBound : minBound + 100, panel.thresholds, trackColor),
    [minBound, maxBound, panel.thresholds, trackColor],
  )

  const option = useMemo<EChartsOption>(() => {
    if (numVal == null) return {}
    return {
      animation: false,
      series: [
        {
          type: 'gauge',
          startAngle: 210,
          endAngle: -30,
          min: minBound,
          max: maxBound > minBound ? maxBound : minBound + 100,
          radius: gaugeLayout.radius,
          center: ['50%', gaugeLayout.centerY],
          progress: {
            show: true,
            width: gaugeLayout.lineWidth,
            roundCap: true,
            itemStyle: { color: resolvedBarColor },
          },
          axisLine: {
            roundCap: true,
            lineStyle: { width: gaugeLayout.lineWidth, color: thresholdStops },
          },
          pointer: { show: false },
          axisTick: { show: false },
          splitLine: { show: false },
          axisLabel: { show: false },
          title: { show: false },
          detail: {
            valueAnimation: false,
            offsetCenter: [0, '6%'],
            fontSize: gaugeLayout.fontSize,
            fontWeight: 600,
            color: textColor,
            formatter: () => formattedText,
          },
          data: [{ value: numVal }],
        },
      ],
    }
  }, [numVal, minBound, maxBound, resolvedBarColor, thresholdStops, textColor, gaugeLayout, formattedText])

  if (numVal == null) {
    return <PanelNoData />
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', height: tileHeight, minWidth: 0 }}>
      <EChart option={option} height={chartH} />
      {showLabel && (
        <div
          title={series.name || series.refId}
          style={{
            fontSize: 11,
            color: 'var(--cds-text-tertiary)',
            textAlign: 'center',
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
          }}
        >
          {series.name || series.refId}
        </div>
      )}
    </div>
  )
}

// ============================ 4. BarGauge 进度排行面板 ============================

function BarGaugePanelBody({
  panel,
  series,
  bodyHeight,
}: {
  panel: NormalizedPanel
  series: GrafanaSeries[]
  bodyHeight: number
}) {
  const { resolvedTheme } = useApp()
  const palette = seriesPalette(resolvedTheme)
  const rows = useMemo(() => {
    const items = series
      .map((s, idx) => {
        const val = reduceSeriesValue(s, panel.reducer || 'lastNotNull')
        return {
          key: `${s.refId}-${s.name}-${idx}`,
          label: s.name || s.refId || `#${idx + 1}`,
          value: val,
        }
      })
      .filter((r): r is { key: string; label: string; value: number } => r.value != null && Number.isFinite(r.value))
    return items
  }, [series, panel.reducer])

  if (rows.length === 0) {
    return <PanelNoData />
  }

  const minBound = panel.min ?? 0
  const autoMax = Math.max(...rows.map((r) => r.value), panel.unit === 'percent' ? 100 : panel.unit === 'percentunit' ? 1 : 1)
  const maxBound = panel.max ?? autoMax
  const denom = Math.max(1e-9, maxBound - minBound)

  return (
    <div
      className="cds-scroll-mask-y"
      style={{
        height: bodyHeight,
        overflowY: 'auto',
        display: 'flex',
        flexDirection: 'column',
        justifyContent: rows.length <= 4 ? 'center' : 'flex-start',
        gap: 8,
        paddingRight: 2,
      }}
    >
      {rows.map((r, idx) => {
        const pct = Math.max(0, Math.min(100, ((r.value - minBound) / denom) * 100))
        const mapped = applyValueMappings(r.value, panel.mappings)
        const text = mapped.matched ? mapped.text : formatGrafanaValue(r.value, panel.unit, panel.decimals)
        const barColor =
          mapped.color ||
          resolveThresholdColor(r.value, panel.thresholds) ||
          palette[idx % palette.length]

        return (
          <div key={r.key} style={{ display: 'flex', flexDirection: 'column', gap: 3 }}>
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 8,
                fontSize: 12,
              }}
            >
              <span
                title={r.label}
                style={{
                  color: 'var(--cds-text-secondary)',
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                }}
              >
                {r.label}
              </span>
              <span className="tabular-nums" style={{ fontWeight: 600, flexShrink: 0 }}>
                <span style={{ color: barColor }}>{text}</span>
              </span>
            </div>
            <div
              style={{
                height: 6,
                borderRadius: 999,
                background: 'var(--cds-alpha-2)',
                overflow: 'hidden',
              }}
            >
              <div
                style={{
                  width: `${pct.toFixed(1)}%`,
                  height: '100%',
                  borderRadius: 999,
                  background: barColor,
                }}
              />
            </div>
          </div>
        )
      })}
    </div>
  )
}

// ============================ 5. BarChart 柱状图面板 ============================

function BarChartPanelBody({
  panel,
  series,
  bodyHeight,
}: {
  panel: NormalizedPanel
  series: GrafanaSeries[]
  bodyHeight: number
}) {
  const { resolvedTheme } = useApp()
  const palette = seriesPalette(resolvedTheme)

  const option = useMemo<EChartsOption>(
    () => buildBarChartOption({ panel, series, palette }),
    [panel, series, palette],
  )

  if (series.length === 0) {
    return <PanelNoData />
  }
  return <EChart option={option} height={bodyHeight} />
}

// ============================ 6. PieChart 环形占比面板 ============================

function PieChartPanelBody({
  panel,
  series,
  bodyWidth,
  bodyHeight,
}: {
  panel: NormalizedPanel
  series: GrafanaSeries[]
  bodyWidth: number
  bodyHeight: number
}) {
  const { resolvedTheme } = useApp()
  const palette = seriesPalette(resolvedTheme)
  const borderColor = getChartSurfaceColor(resolvedTheme)

  const slices = useMemo(
    () =>
      series
        .map((s, idx) => ({
          name: s.name || s.refId || `#${idx + 1}`,
          value: Math.max(0, reduceSeriesValue(s, panel.reducer || 'lastNotNull') ?? 0),
        }))
        .filter((d) => d.value > 0),
    [series, panel.reducer],
  )

  const option = useMemo<EChartsOption>(
    () => buildPieChartOption({ panel, slices, bodyWidth, bodyHeight, borderColor, palette }),
    [panel, slices, bodyWidth, bodyHeight, borderColor, palette],
  )

  if (slices.length === 0) {
    return <PanelNoData />
  }
  return <EChart option={option} height={bodyHeight} />
}

// ============================ 7. Table 表格面板（无嵌套外框） ============================

interface GenericTableRow {
  __rowKey: string
  cells: (string | number | boolean | null)[]
}

function TablePanelBody({
  panel,
  result,
  bodyHeight,
}: {
  panel: NormalizedPanel
  result: GrafanaPanelQueryResult | null
  bodyHeight: number
}) {
  const extPanel = panel as NormalizedPanelExtended
  const { columns, columnRefIds, rows } = useMemo(() => {
    const rawTable = result?.table as GrafanaTableDataExtended | undefined
    const rawCols = rawTable?.columns ?? []
    const rawRefs = rawTable?.columnRefIds ?? []
    const rawRows = rawTable?.rows ?? []
    if (rawCols.length > 0 && rawRows.length > 0) {
      return { columns: rawCols, columnRefIds: rawRefs, rows: rawRows }
    }
    const sList = result?.series ?? []
    if (sList.length > 0) {
      return {
        columns: ['Metric / Label', 'Value'],
        columnRefIds: ['', sList[0]?.refId ?? ''],
        rows: sList.map((s) => [
          s.name || s.refId,
          s.textValue || reduceSeriesValue(s, panel.reducer || 'lastNotNull'),
        ]),
      }
    }
    return {
      columns: [] as string[],
      columnRefIds: [] as string[],
      rows: [] as (string | number | boolean | null)[][],
    }
  }, [result, panel.reducer])

  const dataSource = useMemo<GenericTableRow[]>(
    () => rows.map((cells, idx) => ({ __rowKey: String(idx), cells })),
    [rows],
  )

  const tableColumns = useMemo<DataColumn<GenericTableRow>[]>(() => {
    return columns.map((colTitle, colIdx): DataColumn<GenericTableRow> => {
      const colRefId = columnRefIds[colIdx] ?? ''
      const ov = resolveFieldOverrides(extPanel, colTitle, colRefId)
      const isTimeCol = /^(time|timestamp|ts)$/i.test(colTitle)
      const sampleVal = rows.find((r) => r[colIdx] !== null && r[colIdx] !== undefined)?.[colIdx]
      const isNumericCol = !isTimeCol && typeof sampleVal === 'number'

      const effUnit = ov.unit || panel.unit
      const effDecimals = ov.decimals !== undefined ? ov.decimals : panel.decimals
      const effThresholds = ov.thresholds?.length ? ov.thresholds : panel.thresholds
      const effMappings = ov.mappings?.length ? ov.mappings : panel.mappings

      return {
        title: ov.displayName || colTitle,
        key: `${colTitle}-${colIdx}`,
        align: isNumericCol ? 'right' : 'left',
        render: (_, record) => {
          const cell = record.cells[colIdx]
          if (cell === null || cell === undefined) return <span style={{ color: 'var(--cds-text-tertiary)' }}>—</span>
          if (isTimeCol && typeof cell === 'number') {
            const ms = cell > 1e11 ? cell : cell * 1000
            return (
              <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                {new Date(ms).toLocaleString('zh-CN', { hour12: false })}
              </Mono>
            )
          }
          if (typeof cell === 'number') {
            const mapped = applyValueMappings(cell, effMappings)
            const text = mapped.matched
              ? mapped.text
              : formatGrafanaValue(cell, effUnit || 'none', effDecimals)
            const color = ov.color || mapped.color || resolveThresholdColor(cell, effThresholds)
            return (
              <span className="tabular-nums" style={{ fontWeight: 500, color: color || undefined }}>
                {text}
              </span>
            )
          }
          return <span title={String(cell)}>{String(cell)}</span>
        },
      }
    })
  }, [columns, columnRefIds, rows, extPanel, panel.mappings, panel.thresholds, panel.unit, panel.decimals])

  if (columns.length === 0 || rows.length === 0) {
    return <PanelNoData />
  }

  return (
    <div style={{ height: bodyHeight, overflow: 'auto' }}>
      <DataTable<GenericTableRow>
        rowKey="__rowKey"
        size="small"
        scroll={{ x: 'max-content' }}
        columns={tableColumns}
        data={dataSource}
        pagination={dataSource.length > 50 ? { pageSize: 50, showSizeChanger: false } : false}
      />
    </div>
  )
}

// ============================ 8. Logs 日志流面板 ============================

function LogsPanelBody({
  result,
  vars,
  bodyHeight,
}: {
  result: GrafanaPanelQueryResult | null
  vars: Record<string, string[]>
  bodyHeight: number
}) {
  const navigate = useNavigate()

  const normalizedLogs = useMemo(() => {
    const rawLogs = result?.logs ?? []
    return rawLogs.map((entry, idx) => {
      if (typeof entry === 'string') {
        return { key: String(idx), ts: '', level: 'info', line: entry }
      }
      const item = entry as GrafanaLogEntry
      const line = item.line ?? item.message ?? JSON.stringify(item)
      const ts = item.ts ?? item.timestamp ?? ''
      const lvl = (item.level ?? item.labels?.level ?? '').toLowerCase()
      return { key: String(idx), ts, level: lvl, line }
    })
  }, [result?.logs])

  const nsVal = (vars.namespace ?? vars.ns ?? []).find((v) => v && v !== ALL_VAR_SENTINEL) ?? ''

  if (normalizedLogs.length === 0) {
    return <PanelNoData text="当前时间范围内暂无日志条目" />
  }

  return (
    <div style={{ height: bodyHeight, display: 'flex', flexDirection: 'column', gap: 6 }}>
      <div
        className="cds-scroll-mask-y"
        style={{
          flex: 1,
          overflowY: 'auto',
          fontFamily: 'var(--font-anthropic-mono)',
          fontSize: 12,
          lineHeight: 1.55,
          display: 'flex',
          flexDirection: 'column',
          gap: 3,
        }}
      >
        {normalizedLogs.slice(0, 200).map((row) => {
          const isErr = row.level.includes('err') || row.level.includes('fatal')
          const isWarn = row.level.includes('warn')
          const dotColor = isErr ? 'var(--cds-error)' : isWarn ? 'var(--cds-warning)' : 'var(--cds-info)'
          return (
            <div
              key={row.key}
              style={{
                display: 'flex',
                alignItems: 'flex-start',
                gap: 8,
                padding: '2px 4px',
                borderRadius: 4,
              }}
            >
              <span
                style={{
                  width: 6,
                  height: 6,
                  borderRadius: '50%',
                  background: dotColor,
                  marginTop: 6,
                  flexShrink: 0,
                }}
              />
              {row.ts && (
                <span
                  className="tabular-nums"
                  style={{ color: 'var(--cds-text-tertiary)', fontSize: 11, flexShrink: 0 }}
                >
                  {row.ts.slice(11, 23) || row.ts}
                </span>
              )}
              <span
                style={{
                  color: 'var(--cds-text-primary)',
                  wordBreak: 'break-all',
                  whiteSpace: 'pre-wrap',
                }}
              >
                {row.line}
              </span>
            </div>
          )
        })}
      </div>

      <div style={{ display: 'flex', justifyContent: 'flex-end', flexShrink: 0 }}>
        <CdsButton
          variant="link"
          size="xxs"
          style={{ paddingInline: 0, fontSize: 12 }}
          onClick={() => navigate(nsVal ? `/logs?namespace=${encodeURIComponent(nsVal)}` : '/logs')}
        >
          进入日志工作台深度检索 ↗
        </CdsButton>
      </div>
    </div>
  )
}

// ============================ 9. Text 文本说明面板 ============================

function TextPanelBody({
  panel,
  vars,
}: {
  panel: NormalizedPanel
  vars: Record<string, string[]>
}) {
  const renderedMarkdown = useMemo(() => {
    const raw = interpolateTextVariables(panel.textContent || '', vars)
    if (panel.textMode === 'html') {
      return htmlToSafeMarkdown(raw)
    }
    return raw
  }, [panel.textContent, panel.textMode, vars])

  if (!renderedMarkdown.trim()) {
    return <PanelNoData text="空文本面板" />
  }

  return (
    <div style={{ fontSize: 13, color: 'var(--cds-text-secondary)', overflowX: 'auto' }}>
      <Markdown text={renderedMarkdown} embeddedSurface />
    </div>
  )
}

// ============================ 10. Unsupported 生僻插件优雅降级卡 ============================

function UnsupportedPanelBody({
  panel,
  reason,
  externalPanelHref,
  dashboardUid,
  nginxAnalyticsHref,
}: {
  panel: NormalizedPanel
  reason: string
  externalPanelHref: string
  dashboardUid?: string
  nginxAnalyticsHref?: string
}) {
  const navigate = useNavigate()
  const firstExpr = (panel.targetsSummary ?? []).find((t) => t.expr?.trim())?.expr ?? ''
  const showNativeNginxJump =
    Boolean(nginxAnalyticsHref) &&
    (dashboardUid === 'nginx-starsl' || isClickHouseNginxPanel(panel, reason))

  return (
    <div
      style={{
        height: '100%',
        display: 'flex',
        flexDirection: 'column',
        justifyContent: 'space-between',
        gap: 8,
        overflowY: 'auto',
      }}
    >
      <div>
        <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap', marginBottom: 6 }}>
          <Badge tone="warning" size="sm">
            {panel.rawType || 'plugin'}
          </Badge>
          <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{reason}</span>
        </div>

        {firstExpr && (
          <CodeBlock
            code={firstExpr}
            language="sql"
            showLineNumbers={false}
            maxHeight={88}
            style={{ margin: '4px 0' }}
          />
        )}
      </div>

      {(showNativeNginxJump || externalPanelHref) && (
        <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 8, flexWrap: 'wrap' }}>
          {showNativeNginxJump && nginxAnalyticsHref && (
            <CdsButton
              variant="primary"
              size="xs"
              icon={<ChartLine size="1em" aria-hidden="true" />}
              onClick={() => navigate(nginxAnalyticsHref)}
            >
              前往原生 Nginx 流量分析 ↗
            </CdsButton>
          )}
          {externalPanelHref && (
            <CdsButton
              size="xs"
              icon={<ExternalLink size="1em" aria-hidden="true" />}
              onClick={() => window.open(externalPanelHref, '_blank', 'noopener,noreferrer')}
            >
              在 Grafana 原站查看此面板
            </CdsButton>
          )}
        </div>
      )}
    </div>
  )
}

function PanelNoData({ text = '当前区间暂无指标数据' }: { text?: string }) {
  return (
    <div
      style={{
        height: '100%',
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'center',
        fontSize: 12,
        color: 'var(--cds-text-tertiary)',
      }}
    >
      {text}
    </div>
  )
}

// ============================ 单面板放大检视 Modal ============================

function PanelZoomModal({
  open,
  onClose,
  title,
  description,
  panel,
  result,
  vars,
  startSec,
  endSec,
  externalPanelHref,
  dashboardUid,
  nginxAnalyticsHref,
}: {
  open: boolean
  onClose: () => void
  title: string
  description: string
  panel: NormalizedPanel
  result: GrafanaPanelQueryResult | null
  vars: Record<string, string[]>
  startSec: number
  endSec: number
  externalPanelHref: string
  dashboardUid?: string
  nginxAnalyticsHref?: string
}) {
  const targets = (panel.targetsSummary ?? []).filter((t) => t.expr?.trim())
  const zoomHeight = typeof window !== 'undefined' ? Math.max(420, Math.min(680, window.innerHeight - 260)) : 480
  const zoomWidth = typeof window !== 'undefined' ? Math.max(640, Math.min(1360, Math.round(window.innerWidth * 0.88))) : 1080

  return (
    <Dialog open={open} onOpenChange={(next) => { if (!next) onClose() }}>
      <DialogContent width="min(92vw, 1440px)">
        <DialogHeader className="flex-row items-center justify-between">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
            <DialogTitle>{title}</DialogTitle>
            <Badge size="sm">{panel.rawType || panel.type}</Badge>
          </div>
          {externalPanelHref && (
            <CdsButton
              size="xs"
              icon={<ExternalLink size="1em" aria-hidden="true" />}
              onClick={() => window.open(externalPanelHref, '_blank', 'noopener,noreferrer')}
            >
              在原站打开此面板
            </CdsButton>
          )}
        </DialogHeader>
        <DialogBody>
          {description && (
            <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginBottom: 12 }}>
              {description}
            </div>
          )}

          <MorphSurface title={title} className="min-h-0" expandedClassName="p-4">
          <div style={{ minHeight: zoomHeight, marginBottom: targets.length > 0 ? 16 : 0 }}>
            {!result && panel.type !== 'text' && panel.type !== 'unsupported' ? (
              <EmptyState variant="cluster" title="面板数据尚未就绪" />
            ) : (
              <PanelBodyRenderer panel={panel} result={result} vars={vars} startSec={startSec} endSec={endSec} bodyWidth={zoomWidth} bodyHeight={zoomHeight} externalPanelHref={externalPanelHref} dashboardUid={dashboardUid} nginxAnalyticsHref={nginxAnalyticsHref} />
            )}
          </div>
          </MorphSurface>

          {targets.length > 0 && (
            <div>
              <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-secondary)', marginBottom: 6 }}>
                面板查询表达式 ({targets.length})
              </div>
              {targets.map((t, idx) => (
                <CodeBlock
                  key={`${t.refId}-${idx}`}
                  filename={`${t.refId || 'Query'}${t.datasourceType ? ` · ${t.datasourceType}` : ''}`}
                  code={t.expr}
                  language="ini"
                  showLineNumbers={false}
                  maxHeight={140}
                />
              ))}
            </div>
          )}
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}
