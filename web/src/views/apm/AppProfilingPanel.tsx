import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Eraser, GitCompare, Search, ZoomIn } from 'lucide-react'
import type { EChartsOption, EChartsType } from 'echarts'
import type { CorootChart } from '../../api/coroot'
import { getCorootApplicationProfile } from '../../api/corootProfiling'
import type { CorootProfileFrame } from '../../api/corootProfiling'
import { EChart } from '../../components/EChart'
import {
  Card,
  CardTitle,
  CdsButton,
  EmptyState,
  ErrorState,
  Mono,
  SkeletonBlock,
} from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Input } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { useApp } from '../../context/AppContext'
import { useApi } from '../../hooks/useApi'
import { formatBytes } from '../../lib/format'
import '../../styles/apm.css'
import { CorootDisconnectedCard } from './ApmToolbarExtras'
import { formatDurationMs } from './apmModel'
import {
  buildProfileFlameRows,
  computeFrameDiffPercent,
  isFlameFrameMatch,
  resolveFlameFrameBackground,
  resolveProfileFocus,
  summarizeFlameSearch,
} from './profileFlamegraph'

const TIMELINE_PALETTE = [
  '#d97757',
  '#60a5fa',
  '#3fb950',
  '#e39e36',
  '#a78bfa',
  '#38bdf8',
]

function formatWeight(weight: number, profileType: string): string {
  const unit = profileType.split(':').at(-1)
  if (unit === 'nanoseconds') {
    return weight < 1000 ? `${Math.round(weight)} ns` : formatDurationMs(weight / 1e6)
  }
  if (unit === 'bytes') return formatBytes(weight)
  return Math.round(weight).toLocaleString('zh-CN')
}

function formatShortTime(tsMs: number): string {
  const d = new Date(tsMs)
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  const ss = String(d.getSeconds()).padStart(2, '0')
  return `${hh}:${mm}:${ss}`
}

function ProfileTimelineBrushChart({
  chart,
  hasSelection,
  onBrushSelect,
}: {
  chart: CorootChart
  hasSelection: boolean
  onBrushSelect: (range: { fromMs: number; toMs: number } | null) => void
}) {
  const timestamps = useMemo(() => chart.timestampsMs ?? [], [chart.timestampsMs])
  const series = useMemo(() => chart.series ?? [], [chart.series])
  const chartRef = useRef<EChartsType | null>(null)

  const option = useMemo<EChartsOption>(() => {
    const xLabels = timestamps.map((ts) => formatShortTime(ts))
    return {
      animation: false,
      grid: { top: 14, right: 14, bottom: 24, left: 48 },
      tooltip: {
        trigger: 'axis',
        axisPointer: { type: 'line' },
      },
      toolbox: {
        show: false,
      },
      brush: {
        xAxisIndex: 0,
        brushLink: 'all',
        outOfBrush: { colorAlpha: 0.25 },
        brushStyle: {
          borderWidth: 1,
          color: 'rgba(217, 119, 87, 0.18)',
          borderColor: '#d97757',
        },
      },
      xAxis: {
        type: 'category',
        data: xLabels,
        boundaryGap: true,
        axisLabel: { fontSize: 11 },
      },
      yAxis: {
        type: 'value',
        splitNumber: 3,
        axisLabel: { fontSize: 11 },
      },
      series: series.map((s, idx) => ({
        name: s.title || s.name,
        type: 'bar',
        stack: chart.stacked ? 'total' : undefined,
        barMaxWidth: 16,
        itemStyle: {
          color: TIMELINE_PALETTE[idx % TIMELINE_PALETTE.length],
        },
        data: (s.data ?? []).map((v) => (v === null ? 0 : Number(v.toFixed(3)))),
      })),
    }
  }, [chart.stacked, series, timestamps])

  const activateBrushCursor = useCallback((instance: EChartsType) => {
    instance.dispatchAction({
      type: 'takeGlobalCursor',
      key: 'brush',
      brushOption: {
        brushType: 'lineX',
        brushMode: 'single',
      },
    })
  }, [])

  const handleReady = useCallback(
    (instance: EChartsType) => {
      chartRef.current = instance
      activateBrushCursor(instance)
    },
    [activateBrushCursor],
  )

  // EChart setOption(..., { notMerge: true }) 后重新激活横向框选游标
  useEffect(() => {
    if (chartRef.current) {
      activateBrushCursor(chartRef.current)
    }
  }, [option, activateBrushCursor])

  // 点击「清除选区」后同步清空 ECharts 画布上的残留选框
  useEffect(() => {
    if (!hasSelection && chartRef.current) {
      chartRef.current.dispatchAction({
        type: 'brush',
        areas: [],
      })
      activateBrushCursor(chartRef.current)
    }
  }, [hasSelection, activateBrushCursor])

  const events = useMemo(
    () => ({
      brushEnd: (raw: unknown) => {
        const p = raw as {
          areas?: Array<{ coordRange?: [number, number] }>
        }
        const range = p?.areas?.[0]?.coordRange
        if (!range || timestamps.length === 0) {
          onBrushSelect(null)
          return
        }
        const i0 = Math.max(0, Math.min(timestamps.length - 1, Math.floor(Math.min(range[0], range[1]))))
        const i1 = Math.max(0, Math.min(timestamps.length - 1, Math.ceil(Math.max(range[0], range[1]))))
        const stepMs =
          timestamps.length >= 2
            ? Math.max(1000, timestamps[1] - timestamps[0])
            : 60_000
        onBrushSelect({
          fromMs: timestamps[i0],
          toMs: timestamps[i1] + stepMs,
        })
      },
    }),
    [onBrushSelect, timestamps],
  )

  if (timestamps.length === 0 || series.length === 0) return null

  return (
    <div
      style={{
        marginBottom: 12,
        padding: '8px 10px 4px',
        borderRadius: 'var(--cds-radius)',
        background: 'var(--cds-surface-2)',
      }}
    >
      <div className="mb-1 flex flex-wrap items-center justify-between gap-2">
        <span style={{ fontSize: 11, fontWeight: 600, color: 'var(--cds-text-secondary)' }}>
          {chart.title || '实例采样分布时序'}（横向拖拽框选可放大时段或对比前后周期火焰图）
        </span>
      </div>
      <EChart option={option} height={150} onReady={handleReady} onEvents={events} />
    </div>
  )
}

function ProfileFlamegraph({
  root,
  profileType,
  diffMode,
  searchQuery,
}: {
  root: CorootProfileFrame
  profileType: string
  diffMode: boolean
  searchQuery: string
}) {
  const [path, setPath] = useState<string[]>([])
  const [hovered, setHovered] = useState<{
    frame: CorootProfileFrame
    x: number
    y: number
  } | null>(null)

  const focus = useMemo(() => resolveProfileFocus(root, path), [root, path])
  const rows = useMemo(() => buildProfileFlameRows(focus.frame), [focus.frame])
  const searchSummary = useMemo(
    () => summarizeFlameSearch(focus.frame, searchQuery),
    [focus.frame, searchQuery],
  )
  const hasSearch = searchQuery.trim().length > 0

  const baseRootTotal = root.base ?? 0
  const compRootTotal = root.comp ?? 0

  return (
    <div style={{ position: 'relative' }}>
      <div className="cds-profile-focus flex flex-wrap items-center justify-between gap-2.5">
        <div className="flex min-w-0 flex-wrap items-center gap-2.5">
          <span className="cds-profile-focus-name">
            <Mono title={focus.frame.name}>{focus.frame.name || '全部调用栈 (all)'}</Mono>
          </span>
          <span className="tabular-nums">
            累计 <Mono>{formatWeight(focus.frame.total, profileType)}</Mono>
          </span>
          <span className="tabular-nums">
            自身 <Mono>{formatWeight(focus.frame.self, profileType)}</Mono>
          </span>
          <span className="tabular-nums">
            占全局 <Mono>{((focus.frame.total / root.total) * 100).toFixed(1)}%</Mono>
          </span>
          {hasSearch && (
            <Badge tone="warning">
              匹配 {searchSummary.matchedCount} 栈帧 · 占比 {searchSummary.matchedPct.toFixed(1)}%
            </Badge>
          )}
          {diffMode && (
            <div className="flex items-center gap-2" style={{ fontSize: 11 }}>
              <span style={{ color: 'var(--cds-error)', fontWeight: 600 }}>■ 红色 = 选区上涨退化</span>
              <span style={{ color: 'var(--cds-success)', fontWeight: 600 }}>■ 绿色 = 选区下降改善</span>
            </div>
          )}
        </div>

        {focus.path.length > 0 && (
          <div className="flex items-center gap-1.5">
            <CdsButton size="sm" variant="secondary" onClick={() => setPath(focus.path.slice(0, -1))}>
              上一级
            </CdsButton>
            <CdsButton size="sm" variant="secondary" onClick={() => setPath([])}>
              重置根栈帧
            </CdsButton>
          </div>
        )}
      </div>

      <div
        className="cds-profile-flamegraph"
        role="group"
        aria-label="调用栈火焰图"
        onMouseLeave={() => setHovered(null)}
      >
        {rows.map((row, depth) => (
          <div key={depth} className="cds-profile-flame-row">
            {row.map(({ frame, path: framePath, left, width }) => {
              const name = frame.name || 'all'
              const matched = hasSearch && isFlameFrameMatch(frame, searchQuery)
              const dimmed = hasSearch && !matched && framePath.length > 0
              const bg = resolveFlameFrameBackground(frame, {
                diffMode,
                baseRootTotal,
                compRootTotal,
                matched,
                isRoot: framePath.length === 0,
              })

              return (
                <button
                  key={JSON.stringify(framePath)}
                  type="button"
                  className="cds-profile-flame-frame"
                  style={{
                    insetInlineStart: `${left}%`,
                    width: `${width}%`,
                    background: bg,
                    opacity: dimmed ? 0.32 : 1,
                  }}
                  aria-label={name}
                  disabled={framePath.length === 0}
                  onMouseEnter={(e) =>
                    setHovered({
                      frame,
                      x: e.nativeEvent.clientX,
                      y: e.nativeEvent.clientY,
                    })
                  }
                  onMouseMove={(e) =>
                    setHovered({
                      frame,
                      x: e.nativeEvent.clientX,
                      y: e.nativeEvent.clientY,
                    })
                  }
                  onClick={() => setPath([...focus.path, ...framePath])}
                >
                  <span>{name}</span>
                </button>
              )
            })}
          </div>
        ))}
      </div>

      {/* 单例浮动栈帧详情卡片（不产生成百上千个 Tooltip 实例） */}
      {hovered && (
        <FlameHoverTooltip
          frame={hovered.frame}
          x={hovered.x}
          y={hovered.y}
          rootTotal={root.total}
          profileType={profileType}
          diffMode={diffMode}
          baseRootTotal={baseRootTotal}
          compRootTotal={compRootTotal}
        />
      )}
    </div>
  )
}

function FlameHoverTooltip({
  frame,
  x,
  y,
  rootTotal,
  profileType,
  diffMode,
  baseRootTotal,
  compRootTotal,
}: {
  frame: CorootProfileFrame
  x: number
  y: number
  rootTotal: number
  profileType: string
  diffMode: boolean
  baseRootTotal: number
  compRootTotal: number
}) {
  const totalPct = rootTotal > 0 ? ((frame.total / rootTotal) * 100).toFixed(2) : '0.00'
  const selfPct = rootTotal > 0 ? ((frame.self / rootTotal) * 100).toFixed(2) : '0.00'
  const diff = diffMode ? computeFrameDiffPercent(frame, baseRootTotal, compRootTotal) : null

  const left = Math.min(window.innerWidth - 360, Math.max(12, x + 14))
  const top = Math.max(12, y - 84)

  return (
    <div
      style={{
        position: 'fixed',
        left,
        top,
        zIndex: 1100,
        pointerEvents: 'none',
        maxWidth: 348,
        padding: '8px 11px',
        borderRadius: 'var(--cds-radius)',
        background: 'var(--cds-surface-3)',
        boxShadow: 'var(--cds-shadow-popover)',
        fontSize: 11,
        color: 'var(--cds-text-primary)',
        display: 'flex',
        flexDirection: 'column',
        gap: 4,
      }}
    >
      <Mono
        style={{
          fontSize: 11,
          fontWeight: 600,
          wordBreak: 'break-all',
          color: 'var(--cds-text-primary)',
        }}
      >
        {frame.name || 'all'}
      </Mono>
      <div className="tabular-nums flex items-center justify-between gap-3">
        <span style={{ color: 'var(--cds-text-secondary)' }}>
          累计: <Mono>{formatWeight(frame.total, profileType)}</Mono> ({totalPct}%)
        </span>
        <span style={{ color: 'var(--cds-text-secondary)' }}>
          自身: <Mono>{formatWeight(frame.self, profileType)}</Mono> ({selfPct}%)
        </span>
      </div>
      {diff && (
        <div
          className="tabular-nums"
          style={{
            paddingTop: 3,
            borderTop: '1px solid var(--cds-border)',
            color:
              diff.deltaPct > 0.2
                ? 'var(--cds-error)'
                : diff.deltaPct < -0.2
                  ? 'var(--cds-success)'
                  : 'var(--cds-text-secondary)',
            fontWeight: 600,
          }}
        >
          基线 {diff.basePct.toFixed(2)}% → 选区 {diff.compPct.toFixed(2)}% (
          {diff.deltaPct >= 0 ? '+' : ''}
          {diff.deltaPct.toFixed(2)}%)
        </div>
      )}
    </div>
  )
}

export function AppProfilingPanel({
  appId,
  corootFrom,
  refreshRevision,
  active,
}: {
  appId: string
  corootFrom: string
  refreshRevision: number
  active: boolean
}) {
  const { cluster, refreshToken } = useApp()

  const [profileType, setProfileType] = useState('')
  const [instance, setInstance] = useState('')
  const [searchQuery, setSearchQuery] = useState('')
  const [pendingBrush, setPendingBrush] = useState<{ fromMs: number; toMs: number } | null>(null)
  const [appliedWindow, setAppliedWindow] = useState<{
    fromMs: number
    toMs: number
    diff: boolean
  } | null>(null)

  const scopeKey = `${cluster}|${appId}|${corootFrom}`
  const [prevScopeKey, setPrevScopeKey] = useState(scopeKey)
  if (prevScopeKey !== scopeKey) {
    setPrevScopeKey(scopeKey)
    setPendingBrush(null)
    setAppliedWindow(null)
  }

  const queryKey = JSON.stringify([
    corootFrom,
    profileType,
    instance,
    appliedWindow?.fromMs ?? 0,
    appliedWindow?.toMs ?? 0,
    appliedWindow?.diff ?? false,
  ])

  const profileApi = useApi(
    async () => ({
      queryKey,
      response: await getCorootApplicationProfile({
        cluster,
        appId,
        from: corootFrom,
        type: profileType,
        instance,
        zoomFrom: appliedWindow?.fromMs,
        zoomTo: appliedWindow?.toMs,
        diff: appliedWindow?.diff,
      }),
    }),
    [cluster, appId, queryKey, refreshToken, refreshRevision],
    { enabled: active, resetKey: `${cluster}/${appId}` },
  )

  if (!active) return null

  const response = profileApi.data?.response
  const current = profileApi.data?.queryKey === queryKey
  const graph = current ? response?.flamegraph : undefined
  const options = (response?.profiles ?? []).map(({ type, name }) => ({
    value: type,
    label: name || type,
  }))
  const instances = (response?.instances ?? []).map((value) => ({ value, label: value }))
  const selectedType = profileType || response?.profileType || ''
  const isDiffActive = Boolean(response?.diff || appliedWindow?.diff)

  if (!profileApi.loading && response && response.clickhouseReady === false) {
    return (
      <CorootDisconnectedCard
        status={{
          cluster,
          connected: false,
          metricsReady: true,
          clickhouseReady: false,
          profileIngestUrl: 'http://kubea-service.default.svc:19191/v1/profiles',
          nodeAgentNodes: 0,
          applicationsCount: 0,
          projects: [],
        }}
        onRetry={profileApi.retry}
      />
    )
  }

  const activeSelectionRange = pendingBrush ?? (appliedWindow ? { fromMs: appliedWindow.fromMs, toMs: appliedWindow.toMs } : null)

  return (
    <div className="flex flex-col gap-3">
      <Card>
        <CardTitle>eBPF 持续性能剖析与差分火焰图 (Continuous Profiling)</CardTitle>

        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <div className="max-w-full min-w-[210px]">
              <Select<string>
                aria-label="剖析指标"
                placeholder="选择剖析类型 (CPU / Memory / Lock)"
                value={selectedType || null}
                options={options}
                disabled={options.length === 0 || undefined}
                onValueChange={(value) => {
                  if (value === null) return
                  setProfileType(value)
                  setInstance('')
                  setPendingBrush(null)
                  setAppliedWindow(null)
                }}
              />
            </div>
            <div className="max-w-full min-w-[190px]">
              <Select<string>
                aria-label="剖析实例"
                value={instance}
                options={[{ value: '', label: '全部实例聚合' }, ...instances]}
                disabled={(instances.length === 0 && !instance) || undefined}
                onValueChange={(val) => setInstance(val ?? '')}
              />
            </div>
            <div className="w-[220px]">
              <Input
                aria-label="搜索调用栈帧"
                allowClear
                prefix={<Search size={14} aria-hidden="true" />}
                placeholder="搜索函数名或包名高亮占比…"
                value={searchQuery}
                onValueChange={setSearchQuery}
                onClear={() => setSearchQuery('')}
              />
            </div>
          </div>

          {activeSelectionRange && (
            <div className="flex flex-wrap items-center gap-1.5">
              <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>
                选区 {formatShortTime(activeSelectionRange.fromMs)} — {formatShortTime(activeSelectionRange.toMs)}
              </Mono>
              <CdsButton
                size="sm"
                variant={appliedWindow && !appliedWindow.diff ? 'primary' : 'secondary'}
                icon={<ZoomIn size="1em" aria-hidden="true" />}
                onClick={() =>
                  setAppliedWindow({
                    fromMs: activeSelectionRange.fromMs,
                    toMs: activeSelectionRange.toMs,
                    diff: false,
                  })
                }
              >
                缩放至选区
              </CdsButton>
              <CdsButton
                size="sm"
                variant={appliedWindow?.diff ? 'primary' : 'secondary'}
                icon={<GitCompare size="1em" aria-hidden="true" />}
                onClick={() =>
                  setAppliedWindow({
                    fromMs: activeSelectionRange.fromMs,
                    toMs: activeSelectionRange.toMs,
                    diff: true,
                  })
                }
              >
                与前一周期 Diff 对比
              </CdsButton>
              <CdsButton
                size="sm"
                variant="secondary"
                icon={<Eraser size="1em" aria-hidden="true" />}
                onClick={() => {
                  setPendingBrush(null)
                  setAppliedWindow(null)
                }}
              >
                清除选区
              </CdsButton>
            </div>
          )}
        </div>

        {response?.timeline && (
          <ProfileTimelineBrushChart
            chart={response.timeline}
            hasSelection={Boolean(activeSelectionRange)}
            onBrushSelect={(next) => setPendingBrush(next)}
          />
        )}

        {profileApi.loading && !current ? (
          <SkeletonBlock rows={6} label="正在聚合 ClickHouse 调用栈样本…" />
        ) : graph && graph.total > 0 ? (
          <ProfileFlamegraph
            key={queryKey}
            root={graph}
            profileType={selectedType}
            diffMode={isDiffActive}
            searchQuery={searchQuery}
          />
        ) : !profileApi.error ? (
          <EmptyState
            variant="workload"
            title="所选时间范围内暂无性能剖析样本"
            hint="请确认节点 coroot-node-agent 已将 profiles-endpoint 指向 KubeZhiwei :19191/v1/profiles（或 :19090/api/v1/profiles）。"
          />
        ) : null}
      </Card>

      {profileApi.error && (
        <ErrorState
          message={profileApi.error}
          retry={profileApi.retry}
          retryingInSec={profileApi.retryingInSec}
          retryAttempt={profileApi.retryAttempt}
        />
      )}
    </div>
  )
}
