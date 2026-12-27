import { useId, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useVirtualizer } from '@tanstack/react-virtual'
import {
  ArrowLeft,
  Boxes,
  ChevronDown,
  ChevronRight,
  FileSearch,
  Maximize2,
  Minimize2,
  Search,
  Zap,
  ZoomOut,
} from 'lucide-react'
import { getCorootAppTraceDetail, getCorootTraceDetail } from '../../api/coroot'
import type { CorootAppTracingSource, CorootTraceSpan } from '../../api/coroot'
import { ListCard } from '../../components/list'
import {
  CdsButton,
  CdsMetaGrid,
  CodeBlock,
  CopyButton,
  Dot,
  EmptyState,
  ErrorState,
  MiddleEllipsisMono,
  Mono,
  SkeletonBlock,
  SplitWorkbench,
} from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Input } from '../../components/ui/input'
import { Slider } from '../../components/ui/slider'
import { Switch } from '../../components/ui/switch'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useApp } from '../../context/AppContext'
import { useApi } from '../../hooks/useApi'
import {
  buildPodLogsContextHref,
  buildTraceLogsContextHref,
  flattenVisibleWaterfallSpans,
  formatDurationMs,
} from './apmModel'
import { WaterfallRuler } from './WaterfallRuler'
import type { RulerBrush } from './WaterfallRuler'
import { WaterfallSash } from './WaterfallSash'

const SERVICE_BAR_PALETTE = [
  '#d97757',
  '#60a5fa',
  '#3fb950',
  '#e39e36',
  '#a78bfa',
  '#38bdf8',
  '#fb7185',
  '#34d399',
]

function serviceAccent(colorIdx: number): string {
  return SERVICE_BAR_PALETTE[Math.abs(colorIdx) % SERVICE_BAR_PALETTE.length]
}

export function TraceWaterfallWorkspace({
  traceId,
  corootFrom,
  refreshRevision = 0,
  appTracing,
  onBack,
}: {
  traceId: string
  corootFrom: string
  refreshRevision?: number
  appTracing?: { appId: string; source?: CorootAppTracingSource }
  onBack?: () => void
}) {
  const navigate = useNavigate()
  const { cluster, refreshToken } = useApp()

  const leftPaneRef = useRef<HTMLDivElement | null>(null)
  const scrollParentRef = useRef<HTMLDivElement | null>(null)

  const [collapsedIds, setCollapsedIds] = useState<Set<string>>(() => new Set())
  const [selectedSpanId, setSelectedSpanId] = useState<string>('')
  const [searchQuery, setSearchQuery] = useState('')
  const [attrSearch, setAttrSearch] = useState('')
  const [onlyCriticalPath, setOnlyCriticalPath] = useState(false)
  const [focusService, setFocusService] = useState<string>('')
  const [windowPct, setWindowPct] = useState<[number, number]>([0, 100])
  const windowRangeId = useId()
  const [leftWidthPct, setLeftWidthPct] = useState<number>(34)
  const [isDraggingSash, setIsDraggingSash] = useState<boolean>(false)
  const [rulerBrush, setRulerBrush] = useState<RulerBrush | null>(null)

  const resetKey = `${cluster}/${traceId}`
  const [prevKey, setPrevKey] = useState(resetKey)
  if (prevKey !== resetKey) {
    setPrevKey(resetKey)
    setCollapsedIds(new Set())
    setSelectedSpanId('')
    setSearchQuery('')
    setAttrSearch('')
    setFocusService('')
    setWindowPct([0, 100])
    setRulerBrush(null)
  }

  const detailApi = useApi(
    () =>
      appTracing
        ? getCorootAppTraceDetail({
            cluster,
            appId: appTracing.appId,
            source: appTracing.source,
            traceId,
            from: corootFrom,
          })
        : getCorootTraceDetail({
            cluster,
            traceId,
            from: corootFrom,
          }),
    [cluster, traceId, corootFrom, refreshToken, refreshRevision, appTracing?.appId, appTracing?.source],
    { enabled: Boolean(traceId), resetKey },
  )

  const detail = detailApi.data
  const totalDurationMs = Math.max(detail?.totalDurationMs ?? 0, 0.001)

  const visibleRows = useMemo(() => {
    const rawRows = flattenVisibleWaterfallSpans(
      detail?.spans ?? [],
      collapsedIds,
      totalDurationMs,
      windowPct,
      searchQuery,
    )
    return rawRows.filter((r) => {
      if (onlyCriticalPath && !r.span.onCriticalPath) return false
      if (focusService && r.span.service !== focusService) return false
      return true
    })
  }, [detail?.spans, collapsedIds, totalDurationMs, windowPct, searchQuery, onlyCriticalPath, focusService])

  const selectedSpan: CorootTraceSpan | null = useMemo(() => {
    if (!selectedSpanId || !detail?.spans) return null
    return detail.spans.find((s) => s.id === selectedSpanId) ?? null
  }, [selectedSpanId, detail?.spans])

  // eslint-disable-next-line react-hooks/incompatible-library
  const rowVirtualizer = useVirtualizer({
    count: visibleRows.length,
    getScrollElement: () => scrollParentRef.current,
    estimateSize: () => 30,
    overscan: 18,
  })

  const toggleCollapse = (spanId: string) => {
    setCollapsedIds((prev) => {
      const next = new Set(prev)
      if (next.has(spanId)) {
        next.delete(spanId)
      } else {
        next.add(spanId)
      }
      return next
    })
  }

  const collapseAll = () => {
    if (!detail?.spans) return
    const parents = detail.spans.filter((s) => s.depth >= 1 && s.childIds.length > 0).map((s) => s.id)
    setCollapsedIds(new Set(parents))
  }

  const expandAll = () => setCollapsedIds(new Set())

  const filteredAttributes = useMemo(() => {
    if (!selectedSpan) return []
    const merged: Array<{ scope: 'span' | 'resource'; key: string; value: string }> = []
    for (const [k, v] of Object.entries(selectedSpan.attributes ?? {})) {
      merged.push({ scope: 'span', key: k, value: v })
    }
    for (const [k, v] of Object.entries(selectedSpan.resourceAttributes ?? {})) {
      if (!(k in (selectedSpan.attributes ?? {}))) {
        merged.push({ scope: 'resource', key: k, value: v })
      }
    }
    const kw = attrSearch.trim().toLowerCase()
    if (!kw) return merged
    return merged.filter(
      (item) => item.key.toLowerCase().includes(kw) || item.value.toLowerCase().includes(kw),
    )
  }, [selectedSpan, attrSearch])

  const traceLogsHref = useMemo(() => {
    if (!detail) return null
    const startedAtMs = detail.startedAtMs || detail.spans[0]?.timestampMs || 0
    return buildTraceLogsContextHref({
      traceId,
      startedAtMs,
      totalDurationMs: detail.totalDurationMs,
      spans: detail.spans,
    })
  }, [detail, traceId])

  const selectedSpanHasK8sNs = Boolean(
    selectedSpan?.k8sNamespace && selectedSpan.k8sNamespace !== '_',
  )

  const podLogsHref = selectedSpan
    ? buildPodLogsContextHref({
        namespace: selectedSpan.k8sNamespace,
        app:
          selectedSpanHasK8sNs && !selectedSpan.k8sPod
            ? selectedSpan.k8sDeployment || undefined
            : undefined,
        pod: selectedSpan.k8sPod,
        timestampMs: selectedSpan.timestampMs,
        durationMs: selectedSpan.durationMs,
      })
    : null

  const podTraceLogsHref = selectedSpan
    ? buildPodLogsContextHref({
        namespace: selectedSpan.k8sNamespace,
        app:
          selectedSpanHasK8sNs && !selectedSpan.k8sPod
            ? selectedSpan.k8sDeployment || undefined
            : undefined,
        pod: selectedSpan.k8sPod,
        keyword: traceId,
        timestampMs: selectedSpan.timestampMs,
        durationMs: selectedSpan.durationMs,
      })
    : null

  const waterfallGridCols = `minmax(180px, ${leftWidthPct.toFixed(2)}%) 1fr`

  return (
    <ListCard>
      {/* 1. 顶部工作台导航与全局全链路指标条 */}
      <div
        className="flex flex-wrap items-center justify-between gap-2.5"
        style={{
          padding: '10px 14px',
          borderBottom: 'var(--cds-ring-hairline, 1px) solid var(--cds-border-subtle)',
        }}
      >
        <div className="flex min-w-0 flex-wrap items-center gap-2.5">
          {onBack && (
            <CdsButton size="sm" variant="secondary" icon={<ArrowLeft size="1em" aria-hidden="true" />} onClick={onBack}>
              返回列表
            </CdsButton>
          )}
          <span className="text-body font-semibold text-[var(--cds-text-primary)]">
            {detail?.rootService ? `${detail.rootService} · ${detail.rootSpanName}` : '调用链瀑布分析'}
          </span>
          <div className="flex items-center gap-1">
            <MiddleEllipsisMono
              text={traceId}
              style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', maxWidth: 220 }}
            />
            <CopyButton text={traceId} size="xxs" iconOnly />
          </div>
        </div>

        {detail && (
          <div className="tabular-nums flex flex-wrap items-center gap-3.5 text-footnote">
            <span style={{ color: 'var(--cds-text-tertiary)' }}>
              端到端耗时{' '}
              <Mono style={{ color: 'var(--cds-text-primary)', fontWeight: 600 }}>
                {formatDurationMs(detail.totalDurationMs)}
              </Mono>
            </span>
            <span style={{ color: 'var(--cds-text-tertiary)' }}>
              总 Span <Mono style={{ color: 'var(--cds-text-primary)' }}>{detail.spanCount}</Mono>
            </span>
            <span style={{ color: 'var(--cds-text-tertiary)' }}>
              途经服务 <Mono style={{ color: 'var(--cds-text-primary)' }}>{detail.serviceCount}</Mono>
            </span>
            {detail.errorCount > 0 && (
              <span style={{ color: 'var(--cds-error)', fontWeight: 600 }}>
                异常 Span <Mono>{detail.errorCount}</Mono>
              </span>
            )}
            {traceLogsHref && (
              <CdsButton
                size="sm"
                variant="secondary"
                icon={<FileSearch size="1em" aria-hidden="true" />}
                onClick={() => navigate(traceLogsHref)}
              >
                查看关联容器日志
              </CdsButton>
            )}
          </div>
        )}
      </div>

      {/* 2. 服务耗时分布胶囊 + 搜索/关键路径/时间窗缩放栏 */}
      <div
        className="flex flex-wrap items-center justify-between gap-2.5"
        style={{
          padding: '8px 14px',
          background: 'var(--cds-surface-1)',
          borderBottom: 'var(--cds-ring-hairline, 1px) solid var(--cds-border-subtle)',
        }}
      >
        <div className="flex flex-wrap items-center gap-1.5">
          {(detail?.services ?? []).map((svc) => {
            const active = focusService === svc.name
            const color = serviceAccent(svc.colorIndex)
            return (
              <button
                key={svc.name}
                type="button"
                aria-pressed={active}
                onClick={() => setFocusService(active ? '' : svc.name)}
                className="tabular-nums"
                style={{
                  display: 'inline-flex',
                  alignItems: 'center',
                  gap: 5,
                  height: 24,
                  padding: '0 8px',
                  borderRadius: 999,
                  border: 'none',
                  background: active ? 'var(--cds-surface-3)' : 'var(--cds-surface-2)',
                  boxShadow: active
                    ? `inset 0 0 0 1px ${color}, var(--cds-sandbox-shadow)`
                    : 'var(--cds-sandbox-shadow)',
                  color: 'var(--cds-text-primary)',
                  fontSize: 11,
                  cursor: 'pointer',
                }}
              >
                <span
                  style={{
                    width: 7,
                    height: 7,
                    borderRadius: '50%',
                    background: color,
                    flexShrink: 0,
                  }}
                />
                <span style={{ fontWeight: active ? 600 : 500 }}>{svc.name}</span>
                <Mono style={{ color: 'var(--cds-text-tertiary)' }}>
                  ({svc.spanCount}) · {formatDurationMs(svc.selfDurationMs)}
                </Mono>
              </button>
            )
          })}
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <div className="w-[200px]">
            <Input
              allowClear
              size="sm"
              aria-label="高亮搜索操作名 / SQL / Pod"
              prefix={<Search size={14} aria-hidden="true" />}
              placeholder="高亮搜索操作名 / SQL / Pod…"
              value={searchQuery}
              onValueChange={setSearchQuery}
              onClear={() => setSearchQuery('')}
            />
          </div>
          <div className="flex items-center gap-[5px]">
            <Zap size={12} aria-hidden="true" className="text-[var(--cds-interact)]" />
            <span className="text-footnote text-[var(--cds-text-secondary)]">关键路径</span>
            <Switch size="sm" aria-label="只看关键路径" checked={onlyCriticalPath} onCheckedChange={setOnlyCriticalPath} />
          </div>
          <div
            role="group"
            aria-label="时间窗范围"
            aria-describedby={windowRangeId}
            className="flex items-center gap-1.5"
          >
            <div className="w-[140px] px-1.5">
              <Slider
                min={0}
                max={100}
                step={0.5}
                value={windowPct}
                aria-label="时间窗范围"
                getAriaLabel={(i) => (i === 0 ? '时间窗起点' : '时间窗终点')}
                getAriaValueText={(_formatted, v) => `${v.toFixed(1)}%`}
                onValueChange={(val) => {
                  if (Array.isArray(val) && val.length === 2 && val[1] - val[0] >= 0.5) {
                    setWindowPct([val[0], val[1]])
                  }
                }}
              />
            </div>
            <span id={windowRangeId} className="text-footnote tabular-nums text-[var(--cds-text-tertiary)]">
              {windowPct[0].toFixed(1)}% - {windowPct[1].toFixed(1)}%
            </span>
          </div>
          {(windowPct[0] > 0 || windowPct[1] < 100) && (
            <SimpleTooltip title="重置时间窗缩放">
              <CdsButton
                size="icon"
                variant="secondary"
                aria-label="重置时间窗缩放"
                icon={<ZoomOut size={14} aria-hidden="true" />}
                onClick={() => setWindowPct([0, 100])}
              />
            </SimpleTooltip>
          )}
          <SimpleTooltip title="展开全部子树">
            <CdsButton
              size="icon"
              variant="secondary"
              aria-label="展开全部子树"
              icon={<Maximize2 size={14} aria-hidden="true" />}
              onClick={expandAll}
            />
          </SimpleTooltip>
          <SimpleTooltip title="折叠二级以下子树">
            <CdsButton
              size="icon"
              variant="secondary"
              aria-label="折叠二级以下子树"
              icon={<Minimize2 size={14} aria-hidden="true" />}
              onClick={collapseAll}
            />
          </SimpleTooltip>
        </div>
      </div>

      {detailApi.error && <ErrorState message={detailApi.error} retry={detailApi.retry} />}

      {/* 3. 全宽全高虚拟滚动瀑布主体 + 按需滑出 Span 属性检查器（默认关闭！） */}
      <div style={{ height: 'calc(100vh - 238px)', minHeight: 500 }}>
        {detailApi.loading && !detail ? (
          <div style={{ padding: '42px 28px' }}>
            <SkeletonBlock rows={8} label="正在加载调用链瀑布树…" />
          </div>
        ) : !detail || detail.spans.length === 0 ? (
          <div style={{ padding: '48px 24px' }}>
            <EmptyState
              variant="workload"
              title="未查询到该 Trace ID 的 Span 明细"
              hint="可能已超过 ClickHouse TTL 保留期，或所选时间窗口未覆盖该调用链。"
            />
          </div>
        ) : (
          <SplitWorkbench
            storageKey="kubea_apm_waterfall_span_split"
            defaultRightRatio={0.36}
            minLeftWidth={480}
            minRightWidth={340}
            fullHeight
            rightOpen={Boolean(selectedSpan)}
            onRightOpenChange={(open) => {
              if (!open) setSelectedSpanId('')
            }}
            rightTitle={
              selectedSpan ? (
                <div className="flex min-w-0 items-center gap-1.5">
                  <Dot kind={selectedSpan.error ? 'error' : 'ready'} />
                  <span
                    style={{
                      fontWeight: 600,
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                      whiteSpace: 'nowrap',
                    }}
                  >
                    {selectedSpan.service} · {selectedSpan.name}
                  </span>
                </div>
              ) : (
                'Span 详情'
              )
            }
            leftPane={
              <div
                ref={leftPaneRef}
                style={{
                  position: 'relative',
                  display: 'flex',
                  flexDirection: 'column',
                  height: '100%',
                  userSelect: isDraggingSash || rulerBrush ? 'none' : undefined,
                }}
              >
                {/* 左栏与甘特图区拖拽分割手柄（限制 [22%, 58%]，双击恢复默认 34%） */}
                <WaterfallSash
                  paneRef={leftPaneRef}
                  leftWidthPct={leftWidthPct}
                  dragging={isDraggingSash}
                  onDraggingChange={setIsDraggingSash}
                  onLeftWidthPctChange={setLeftWidthPct}
                />

                {/* 固定时间标尺表头（右侧支持鼠标按下拖拽框选子区间局部放大 Zoom-to-range） */}
                <WaterfallRuler
                  gridCols={waterfallGridCols}
                  rowCount={visibleRows.length}
                  windowPct={windowPct}
                  onWindowPctChange={setWindowPct}
                  totalDurationMs={totalDurationMs}
                  brush={rulerBrush}
                  onBrushChange={setRulerBrush}
                />

                {/* @tanstack/react-virtual 高密度虚拟滚动视口 */}
                <div
                  ref={scrollParentRef}
                  style={{
                    flex: 1,
                    overflow: 'auto',
                    position: 'relative',
                  }}
                >
                  <div
                    style={{
                      height: `${rowVirtualizer.getTotalSize()}px`,
                      width: '100%',
                      position: 'relative',
                    }}
                  >
                    {rowVirtualizer.getVirtualItems().map((virtualRow) => {
                      const row = visibleRows[virtualRow.index]
                      if (!row) return null
                      const { span } = row
                      const isSelected = span.id === selectedSpanId
                      const color = span.error
                        ? 'var(--cds-error)'
                        : serviceAccent(span.serviceColorIndex)
                      const indentPx = Math.min(span.depth, 14) * 14

                      return (
                        <div
                          key={span.id}
                          data-selected={isSelected ? 'true' : undefined}
                          className="cds-waterfall-row"
                          onClick={() => setSelectedSpanId(isSelected ? '' : span.id)}
                          style={{
                            position: 'absolute',
                            top: 0,
                            left: 0,
                            width: '100%',
                            height: `${virtualRow.size}px`,
                            transform: `translateY(${virtualRow.start}px)`,
                            display: 'grid',
                            gridTemplateColumns: waterfallGridCols,
                            alignItems: 'center',
                            cursor: 'pointer',
                            borderBottom:
                              'var(--cds-ring-hairline, 1px) solid var(--cds-border-subtle)',
                            background: row.searchMatched
                              ? 'var(--cds-tint-warning)'
                              : isSelected
                                ? 'var(--cds-tint-interact)'
                                : undefined,
                          }}
                        >
                          {/* 左栏：层级缩进 + 展开箭头 + 服务色点 + 操作名 + 根因异常标签 */}
                          <div
                            style={{
                              display: 'flex',
                              alignItems: 'center',
                              gap: 5,
                              paddingLeft: 10 + indentPx,
                              paddingRight: 8,
                              minWidth: 0,
                              height: '100%',
                              borderRight:
                                'var(--cds-ring-hairline, 1px) solid var(--cds-border-subtle)',
                            }}
                          >
                            {row.hasChildren ? (
                              <button
                                type="button"
                                aria-label={row.collapsed ? '展开子调用' : '折叠子调用'}
                                onClick={(e) => {
                                  e.stopPropagation()
                                  toggleCollapse(span.id)
                                }}
                                style={{
                                  border: 'none',
                                  background: 'transparent',
                                  color: 'var(--cds-text-tertiary)',
                                  padding: 0,
                                  width: 14,
                                  height: 14,
                                  cursor: 'pointer',
                                  flexShrink: 0,
                                  display: 'inline-flex',
                                  alignItems: 'center',
                                  justifyContent: 'center',
                                }}
                              >
                                {row.collapsed ? (
                                  <ChevronRight size={12} aria-hidden="true" />
                                ) : (
                                  <ChevronDown size={12} aria-hidden="true" />
                                )}
                              </button>
                            ) : (
                              <span style={{ width: 14, flexShrink: 0 }} />
                            )}

                            <span
                              style={{
                                width: 4,
                                height: 16,
                                borderRadius: 2,
                                background: serviceAccent(span.serviceColorIndex),
                                boxShadow: span.error ? '0 0 0 1px var(--cds-error)' : undefined,
                                flexShrink: 0,
                              }}
                            />

                            <span
                              style={{
                                fontSize: 11,
                                fontWeight: 600,
                                color: 'var(--cds-text-secondary)',
                                flexShrink: 0,
                              }}
                            >
                              {span.service}
                            </span>

                            <span
                              title={span.name}
                              style={{
                                fontSize: 12,
                                color: span.error
                                  ? 'var(--cds-error)'
                                  : 'var(--cds-text-primary)',
                                fontWeight: span.isLeafError || isSelected ? 600 : 400,
                                overflow: 'hidden',
                                textOverflow: 'ellipsis',
                                whiteSpace: 'nowrap',
                                minWidth: 0,
                                flex: 1,
                              }}
                            >
                              {span.name}
                            </span>

                            {span.isLeafError && (
                              <Badge size="sm" tone="error">
                                根因
                              </Badge>
                            )}

                            {row.collapsed && row.hiddenDescendantCount > 0 && (
                              <Mono
                                style={{
                                  fontSize: 11,
                                  color: 'var(--cds-text-tertiary)',
                                  padding: '0 5px',
                                  borderRadius: 4,
                                  background: 'var(--cds-surface-3)',
                                }}
                              >
                                +{row.hiddenDescendantCount}
                              </Mono>
                            )}
                          </div>

                          {/* 右栏：比例时间条 + Self-Time 实心核 + 关键路径描边 + 耗时数值 */}
                          <div
                            style={{
                              position: 'relative',
                              height: '100%',
                              marginInline: '8px 14px',
                            }}
                          >
                            {row.outOfWindow ? (
                              <Mono
                                style={{
                                  position: 'absolute',
                                  left: row.outOfWindow === 'before' ? 0 : undefined,
                                  right: row.outOfWindow === 'after' ? 0 : undefined,
                                  top: '50%',
                                  transform: 'translateY(-50%)',
                                  fontSize: 11,
                                  color: 'var(--cds-text-muted)',
                                  whiteSpace: 'nowrap',
                                  pointerEvents: 'none',
                                }}
                              >
                                {row.outOfWindow === 'before'
                                  ? `← ${formatDurationMs(span.durationMs)}`
                                  : `${formatDurationMs(span.durationMs)} →`}
                              </Mono>
                            ) : (
                              <>
                                <div
                                  style={{
                                    position: 'absolute',
                                    left: `${row.barLeftPct}%`,
                                    width: `${row.barWidthPct}%`,
                                    top: 7,
                                    height: 15,
                                    borderRadius: 3,
                                    background: color,
                                    opacity: span.onCriticalPath || span.error ? 0.42 : 0.26,
                                    boxShadow: span.onCriticalPath
                                      ? `inset 0 -2px 0 0 ${color}`
                                      : undefined,
                                  }}
                                />
                                <div
                                  title={`自耗时 ${formatDurationMs(span.selfDurationMs)} / 总耗时 ${formatDurationMs(span.durationMs)}`}
                                  style={{
                                    position: 'absolute',
                                    left: `${row.barLeftPct}%`,
                                    width: `${Math.max(0.25, row.selfWidthPct)}%`,
                                    top: 7,
                                    height: 15,
                                    borderRadius: 3,
                                    background: color,
                                    opacity: 0.92,
                                  }}
                                />
                                <Mono
                                  style={{
                                    position: 'absolute',
                                    left:
                                      row.barLeftPct + row.barWidthPct > 84
                                        ? `${Math.max(0, row.barLeftPct - 1)}%`
                                        : `${Math.min(96, row.barLeftPct + row.barWidthPct + 0.8)}%`,
                                    transform:
                                      row.barLeftPct + row.barWidthPct > 84
                                        ? 'translate(-100%, -50%)'
                                        : 'translate(0, -50%)',
                                    top: '50%',
                                    fontSize: 11,
                                    color: span.error
                                      ? 'var(--cds-error)'
                                      : 'var(--cds-text-secondary)',
                                    whiteSpace: 'nowrap',
                                    pointerEvents: 'none',
                                  }}
                                >
                                  {formatDurationMs(span.durationMs)}
                                </Mono>
                              </>
                            )}
                          </div>
                        </div>
                      )
                    })}
                  </div>
                </div>
              </div>
            }
            rightPane={
              selectedSpan ? (
                <div className="flex flex-col gap-3">
                  <div className="flex flex-wrap gap-2">
                    {podLogsHref && (
                      <CdsButton
                        size="sm"
                        variant="primary"
                        icon={<FileSearch size="1em" aria-hidden="true" />}
                        onClick={() => navigate(podLogsHref)}
                      >
                        {selectedSpan.k8sPod ? '查看该时刻 Pod 日志' : '查看该时刻容器日志'}
                      </CdsButton>
                    )}
                    {podTraceLogsHref && (
                      <CdsButton
                        size="sm"
                        variant="secondary"
                        icon={<FileSearch size="1em" aria-hidden="true" />}
                        onClick={() => navigate(podTraceLogsHref)}
                      >
                        按 TraceID 过滤日志
                      </CdsButton>
                    )}
                    {selectedSpan.kubeaRef?.route && (
                      <CdsButton
                        size="sm"
                        variant="secondary"
                        icon={<Boxes size="1em" aria-hidden="true" />}
                        onClick={() => navigate(selectedSpan.kubeaRef!.route)}
                      >
                        跳转 K8s 负载
                      </CdsButton>
                    )}
                  </div>

                  <CdsMetaGrid
                    size="sm"
                    columns={2}
                    items={[
                      { key: 'svc', label: '所属服务', value: selectedSpan.service },
                      { key: 'kind', label: 'Span Kind', mono: true, value: selectedSpan.kind || 'INTERNAL' },
                      {
                        key: 'dur',
                        label: '总耗时 / 自耗时',
                        mono: true,
                        value: `${formatDurationMs(selectedSpan.durationMs)} / ${formatDurationMs(selectedSpan.selfDurationMs)}`,
                      },
                      {
                        key: 'offset',
                        label: '起始偏移',
                        mono: true,
                        value: `+${formatDurationMs(selectedSpan.startOffsetMs)}`,
                      },
                      {
                        key: 'pod',
                        label: 'K8s Pod / 命名空间',
                        mono: true,
                        copyText: selectedSpan.k8sPod,
                        value: selectedSpan.k8sPod
                          ? `${selectedSpan.k8sNamespace ? `${selectedSpan.k8sNamespace}/` : ''}${selectedSpan.k8sPod}`
                          : '—',
                      },
                      {
                        key: 'spanId',
                        label: 'Span ID',
                        mono: true,
                        copyText: selectedSpan.id,
                        value: selectedSpan.id,
                      },
                    ]}
                  />

                  {selectedSpan.statusMessage && (
                    <div>
                      <div
                        style={{
                          fontSize: 12,
                          fontWeight: 600,
                          color: selectedSpan.error ? 'var(--cds-error)' : 'var(--cds-text-secondary)',
                          marginBottom: 4,
                        }}
                      >
                        状态消息 / 异常原因
                      </div>
                      <CodeBlock
                        language="plaintext"
                        showLineNumbers={false}
                        maxHeight={160}
                        code={selectedSpan.statusMessage}
                      />
                    </div>
                  )}

                  {selectedSpan.codeStatement && (
                    <div>
                      <div
                        style={{
                          fontSize: 12,
                          fontWeight: 600,
                          color: 'var(--cds-text-secondary)',
                          marginBottom: 4,
                        }}
                      >
                        调用语句 ({selectedSpan.dbSystem || selectedSpan.codeLang || 'Payload'})
                      </div>
                      <CodeBlock
                        language={selectedSpan.codeLang || 'sql'}
                        showLineNumbers={false}
                        maxHeight={220}
                        code={selectedSpan.codeStatement}
                      />
                    </div>
                  )}

                  {selectedSpan.events && selectedSpan.events.length > 0 && (
                    <div>
                      <div
                        style={{
                          fontSize: 12,
                          fontWeight: 600,
                          color: 'var(--cds-text-secondary)',
                          marginBottom: 6,
                        }}
                      >
                        Span 事件与异常堆栈 ({selectedSpan.events.length})
                      </div>
                      <div className="flex flex-col gap-2">
                        {selectedSpan.events.map((ev, idx) => {
                          const stack =
                            ev.attributes?.['exception.stacktrace'] ||
                            ev.attributes?.['exception.message'] ||
                            ''
                          return (
                            <div
                              key={idx}
                              style={{
                                padding: '8px 10px',
                                borderRadius: 6,
                                background: 'var(--cds-surface-3)',
                              }}
                            >
                              <div className="flex items-center justify-between gap-2">
                                <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-primary)' }}>
                                  {ev.name}
                                </span>
                                <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                                  {new Date(ev.timestampMs).toLocaleTimeString('zh-CN', { hour12: false })}
                                </Mono>
                              </div>
                              {stack && (
                                <CodeBlock
                                  language="plaintext"
                                  showLineNumbers={false}
                                  maxHeight={200}
                                  code={stack}
                                />
                              )}
                            </div>
                          )
                        })}
                      </div>
                    </div>
                  )}

                  <div>
                    <div className="mb-1.5 flex items-center justify-between">
                      <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-secondary)' }}>
                        OTel 属性标签 ({filteredAttributes.length})
                      </span>
                      <div className="w-[150px]">
                        <Input
                          allowClear
                          size="sm"
                          aria-label="搜索属性键值"
                          placeholder="搜索属性键值…"
                          value={attrSearch}
                          onValueChange={setAttrSearch}
                          onClear={() => setAttrSearch('')}
                        />
                      </div>
                    </div>
                    {filteredAttributes.length === 0 ? (
                      <EmptyState variant="search" title="无匹配属性标签" />
                    ) : (
                      <CdsMetaGrid
                        size="sm"
                        columns={1}
                        items={filteredAttributes.map((attr) => ({
                          key: `${attr.scope}:${attr.key}`,
                          label: `${attr.key}${attr.scope === 'resource' ? ' (resource)' : ''}`,
                          mono: true,
                          copyText: attr.value,
                          value: attr.value,
                        }))}
                      />
                    )}
                  </div>
                </div>
              ) : null
            }
          />
        )}
      </div>
    </ListCard>
  )
}
