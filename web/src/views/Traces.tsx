import { useCallback, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { Eraser, RefreshCw, Search } from 'lucide-react'
import {
  getCorootTracesList,
  getCorootTracesOverview,
} from '../api/coroot'
import type {
  ApmTraceAttrDiff,
  ApmTraceChannel,
  ApmTraceSort,
  CorootTraceListItem,
  CorootTraceQueryParams,
  CorootTraceRouteStat,
  ApmTraceErrorCause,
} from '../api/coroot'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { useDebouncedValue } from '../hooks/useDebouncedValue'
import { paginateClient } from '../lib/clientPaging'
import { ListCard, NAME_MIN_WIDTH } from '../components/list'
import { Card, CdsButton, EmptyState, ErrorState, Mono, PageHeader, SegmentedControl } from '../components/ui'
import { Badge } from '../components/ui/badge'
import { Combobox } from '../components/ui/combobox'
import { DataTable } from '../components/ui/data-table'
import { Input, SearchInput } from '../components/ui/input'
import { Select } from '../components/ui/select'
import { Switch } from '../components/ui/switch'
import '../styles/apm.css'
import {
  formatTraceServiceOptionLabel,
  parseApmTimePreset,
  presetToCorootFrom,
} from './apm/apmModel'
import type { ApmTimePreset } from './apm/apmModel'
import {
  ApmTimeRangeBar,
  CorootDisconnectedCard,
} from './apm/ApmToolbarExtras'
import { ApmPagerFooter } from './apm/ApmPagerFooter'
import { EbpfRequestsTable } from './apm/EbpfRequestsTable'
import { buildErrorCauseColumns, buildOtelTraceColumns, routeColumns } from './apm/traceColumns'
import { TraceHeatmapCard } from './apm/TraceHeatmapCard'
import type { HeatmapBrushSelection } from './apm/TraceHeatmapCard'
import { TraceWaterfallWorkspace } from './apm/TraceWaterfallWorkspace'

type OtelSubTab = 'traces' | 'routes' | 'errors' | 'diff'

function parseTraceChannel(raw: string | null): ApmTraceChannel {
  return raw === 'ebpf' ? 'ebpf' : 'otel'
}

export function Traces() {
  const [searchParams, setSearchParams] = useSearchParams()
  const { cluster, refreshToken } = useApp()

  const timePreset: ApmTimePreset = parseApmTimePreset(searchParams.get('from'))
  const corootFrom = presetToCorootFrom(timePreset)

  const rawSourceParam = searchParams.get('source')
  const hasExplicitSourceParam = rawSourceParam !== null
  const urlChannel = parseTraceChannel(rawSourceParam)
  const urlService = searchParams.get('service') ?? ''
  const urlSpanName = searchParams.get('span') ?? ''
  const activeTraceId = (searchParams.get('trace_id') ?? '').trim()

  const [channel, setChannel] = useState<ApmTraceChannel>(urlChannel)
  const [autoSwitchedInCluster, setAutoSwitchedInCluster] = useState<boolean>(false)
  const [otelTab, setOtelTab] = useState<OtelSubTab>('traces')
  const [serviceFilter, setServiceFilter] = useState<string>(urlService)
  const [spanNameInput, setSpanNameInput] = useState<string>(urlSpanName)
  const [spanOp, setSpanOp] = useState<'=' | '~'>('~')
  const [spanDraft, setSpanDraft] = useState<string | null>(null)
  const [traceJumpInput, setTraceJumpInput] = useState<string>('')
  const [sortBy, setSortBy] = useState<ApmTraceSort>('timestamp_desc')
  const [onlyErrors, setOnlyErrors] = useState<boolean>(false)
  const [excludeAux, setExcludeAux] = useState<boolean>(true)
  const [brushSel, setBrushSel] = useState<HeatmapBrushSelection>({})
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(50)
  const [routePage, setRoutePage] = useState(1)
  const [refreshSeq, setRefreshSeq] = useState(0)

  const [prevCluster, setPrevCluster] = useState(cluster)
  if (prevCluster !== cluster) {
    setPrevCluster(cluster)
    setAutoSwitchedInCluster(false)
  }

  // 渲染期同步对齐集群或 URL 参数变化（必须在 useDebouncedValue / useApi 之前执行）
  const envKey = `${cluster}|${urlChannel}|${urlService}|${urlSpanName}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setChannel(urlChannel)
    setServiceFilter(urlService)
    setSpanNameInput(urlSpanName)
    setBrushSel({})
    setPage(1)
    setRoutePage(1)
  }

  const debouncedSpanName = useDebouncedValue(spanNameInput)

  const effectiveErrors = Boolean(onlyErrors || brushSel.errors)

  const overviewQueryParams = useMemo<CorootTraceQueryParams>(
    () => ({
      cluster,
      source: channel,
      sort: sortBy,
      from: corootFrom,
      errors: onlyErrors,
      excludeAux,
      service: serviceFilter || undefined,
      serviceOp: '=',
      spanName: debouncedSpanName || undefined,
      spanOp,
    }),
    [cluster, channel, sortBy, corootFrom, onlyErrors, excludeAux, serviceFilter, debouncedSpanName, spanOp],
  )

  const overviewSig = JSON.stringify(overviewQueryParams)

  const listQueryParams = useMemo<CorootTraceQueryParams>(
    () => ({
      ...overviewQueryParams,
      tsFrom: brushSel.tsFrom,
      tsTo: brushSel.tsTo,
      durFromMs: brushSel.durFromMs,
      durToMs: brushSel.durToMs,
      errors: effectiveErrors,
      page,
      pageSize,
    }),
    [overviewQueryParams, brushSel.tsFrom, brushSel.tsTo, brushSel.durFromMs, brushSel.durToMs, effectiveErrors, page, pageSize],
  )

  const listSig = JSON.stringify(listQueryParams)
  const needListFetch = !activeTraceId && (channel === 'ebpf' || otelTab === 'traces')

  const overviewApi = useApi(
    () => getCorootTracesOverview(overviewQueryParams),
    [overviewSig, refreshToken, refreshSeq],
    {
      enabled: !activeTraceId,
      resetKey: `${cluster}|${channel}`,
    },
  )

  const listApi = useApi(
    () => getCorootTracesList(listQueryParams),
    [listSig, refreshToken, refreshSeq],
    {
      enabled: needListFetch,
      resetKey: `${cluster}|${channel}`,
    },
  )

  const openTraceDetail = useCallback(
    (traceId: string) => {
      const trimmed = traceId.trim()
      if (!trimmed) return
      const next = new URLSearchParams(searchParams)
      next.set('trace_id', trimmed)
      setSearchParams(next)
    },
    [searchParams, setSearchParams],
  )

  const closeTraceDetail = useCallback(() => {
    const next = new URLSearchParams(searchParams)
    next.delete('trace_id')
    setSearchParams(next)
  }, [searchParams, setSearchParams])

  const handleChannelChange = useCallback(
    (nextChannel: ApmTraceChannel) => {
      setAutoSwitchedInCluster(true)
      setChannel(nextChannel)
      setBrushSel({})
      setPage(1)
      const next = new URLSearchParams(searchParams)
      next.set('source', nextChannel)
      next.delete('trace_id')
      setSearchParams(next, { replace: true })
    },
    [searchParams, setSearchParams],
  )

  const updateTimePreset = useCallback(
    (nextPreset: ApmTimePreset) => {
      const next = new URLSearchParams(searchParams)
      next.set('from', nextPreset)
      setSearchParams(next, { replace: true })
      setBrushSel({})
      setPage(1)
    },
    [searchParams, setSearchParams],
  )

  const handleSelectBrush = useCallback((next: HeatmapBrushSelection) => {
    setBrushSel(next)
    setPage(1)
  }, [])

  const handleClearBrush = useCallback(() => {
    setBrushSel({})
    setPage(1)
  }, [])

  const hasActiveFilters = Boolean(
    serviceFilter ||
      spanNameInput.trim() ||
      onlyErrors ||
      !excludeAux ||
      brushSel.tsFrom != null ||
      brushSel.tsTo != null ||
      brushSel.durFromMs != null ||
      brushSel.durToMs != null ||
      brushSel.errors,
  )

  // 当 URL 未显式传 ?source=、未处于筛选态、且首次探测当前集群无 OTel 数据但存在 eBPF L7 请求时，自动激活 ebpf 通道（每集群最多一次）
  if (
    !hasExplicitSourceParam &&
    !activeTraceId &&
    channel === 'otel' &&
    !autoSwitchedInCluster &&
    !hasActiveFilters &&
    !overviewApi.loading &&
    (!overviewApi.data?.cluster || overviewApi.data.cluster === cluster) &&
    overviewApi.data?.source === 'otel' &&
    overviewApi.data.overall.totalRps === 0 &&
    (overviewApi.data.services?.length ?? 0) === 0 &&
    overviewApi.data.ebpfAvailable === true
  ) {
    setAutoSwitchedInCluster(true)
    setChannel('ebpf')
  }

  const handleResetFilters = () => {
    setServiceFilter('')
    setSpanNameInput('')
    setSpanDraft(null)
    setSpanOp('~')
    setOnlyErrors(false)
    setExcludeAux(true)
    setBrushSel({})
    setPage(1)
    const next = new URLSearchParams()
    next.set('from', timePreset)
    next.set('source', channel)
    setSearchParams(next, { replace: true })
  }

  const availableServices = useMemo(() => {
    const set = new Set<string>()
    for (const s of overviewApi.data?.services ?? []) set.add(s)
    for (const s of listApi.data?.services ?? []) set.add(s)
    return Array.from(set).sort()
  }, [overviewApi.data, listApi.data])

  const traceItems = useMemo(() => listApi.data?.items ?? [], [listApi.data])
  const maxTraceDuration = useMemo(() => {
    let maxVal = 1
    for (const item of traceItems) {
      if (item.durationMs > maxVal) maxVal = item.durationMs
    }
    return maxVal
  }, [traceItems])

  const routeItems = useMemo(() => overviewApi.data?.routes ?? [], [overviewApi.data])
  const pagedRoutes = useMemo(
    () => paginateClient(routeItems, routePage, 25),
    [routeItems, routePage],
  )

  const errorCauseItems = useMemo(
    () => overviewApi.data?.errorCauses ?? [],
    [overviewApi.data],
  )
  const attrDiffItems = useMemo(
    () => overviewApi.data?.attrDiffs ?? [],
    [overviewApi.data],
  )

  const isListInitialLoading = needListFetch && listApi.loading && !listApi.data
  const isOverviewInitialLoading = !activeTraceId && overviewApi.loading && !overviewApi.data

  const clickhouseDisconnected =
    !isOverviewInitialLoading &&
    overviewApi.data !== null &&
    overviewApi.data !== undefined &&
    overviewApi.data.clickhouseReady === false

  const otelTraceColumns = useMemo(
    () => buildOtelTraceColumns(maxTraceDuration, openTraceDetail),
    [maxTraceDuration, openTraceDetail],
  )
  const errorCauseColumns = useMemo(() => buildErrorCauseColumns(openTraceDetail), [openTraceDetail])

  // 原地全宽全高切换为沉浸式瀑布流工作台（不挤压在右侧 50% 小抽屉中）
  if (activeTraceId) {
    return (
      <div
        style={{
          height: 'calc(100vh - 104px)',
          minHeight: 580,
          display: 'flex',
          flexDirection: 'column',
        }}
      >
        <TraceWaterfallWorkspace
          traceId={activeTraceId}
          corootFrom={corootFrom}
          refreshRevision={refreshSeq}
          onBack={closeTraceDetail}
        />
      </div>
    )
  }

  const totalTraces = listApi.data?.total ?? traceItems.length
  const commitSpanName = (v: string) => {
    setSpanNameInput(v)
    setPage(1)
  }

  return (
    <div className="cds-page-enter flex flex-col gap-3">
      <PageHeader
        title="链路追踪"
        right={
          <div className="flex flex-wrap items-center gap-2">
            <SegmentedControl<ApmTraceChannel>
              aria-label="链路通道切换"
              size="sm"
              value={channel}
              onChange={handleChannelChange}
              options={[
                { value: 'otel', label: '分布式调用链 (OTel)' },
                { value: 'ebpf', label: 'eBPF 协议请求 (L7)' },
              ]}
            />
            <ApmTimeRangeBar value={timePreset} onChange={updateTimePreset} />
            <CdsButton
              size="icon"
              variant="secondary"
              aria-label="刷新链路数据"
              loading={overviewApi.loading || listApi.loading}
              icon={<RefreshCw size={14} aria-hidden="true" />}
              onClick={() => setRefreshSeq((n) => n + 1)}
            />
          </div>
        }
      />

      {clickhouseDisconnected ? (
        <CorootDisconnectedCard
          status={{
            cluster,
            connected: false,
            metricsReady: overviewApi.data?.metricsReady ?? true,
            clickhouseReady: false,
            profileIngestUrl: 'http://kubea-service.default.svc:19191/v1/profiles',
            nodeAgentNodes: 0,
            applicationsCount: 0,
            projects: [],
          }}
        />
      ) : (
        <>
          <Card pad="10px 14px">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <div className="w-[220px]">
                  <Combobox
                    size="sm"
                    aria-label="按服务过滤"
                    allowClear
                    placeholder={channel === 'otel' ? '全部服务 (ServiceName)' : '全部捕获容器'}
                    value={serviceFilter || null}
                    options={availableServices.map((s) => ({
                      value: s,
                      label: formatTraceServiceOptionLabel(s, channel),
                    }))}
                    onValueChange={(val) => {
                      setServiceFilter(val == null ? '' : String(val))
                      setPage(1)
                    }}
                  />
                </div>
                <div className="flex items-center gap-1">
                  <div className="w-[88px]">
                    <Select<'=' | '~'>
                      size="sm"
                      aria-label="Span 匹配方式"
                      value={spanOp}
                      options={[
                        { value: '~', label: '包含' },
                        { value: '=', label: '精确' },
                      ]}
                      onValueChange={(op) => {
                        if (!op) return
                        setSpanOp(op)
                        setPage(1)
                      }}
                    />
                  </div>
                  <div className="w-[220px]">
                    {/* 输入法组词期间只改本地草稿，compositionend 才提交（否则每个拼音字母都会触发查询） */}
                    <Input
                      size="sm"
                      aria-label="Span 或协议语句过滤"
                      allowClear
                      prefix={<Search size={14} aria-hidden="true" />}
                      placeholder={channel === 'otel' ? '过滤 Span / URL / SQL 关键字' : '过滤 SQL / URL / Redis 命令'}
                      value={spanDraft ?? spanNameInput}
                      onValueChange={(v) => (spanDraft === null ? commitSpanName(v) : setSpanDraft(v))}
                      onCompositionStart={(e) => setSpanDraft(e.currentTarget.value)}
                      onCompositionEnd={(e) => {
                        setSpanDraft(null)
                        commitSpanName(e.currentTarget.value)
                      }}
                      onBlur={() => setSpanDraft(null)}
                      onClear={() => {
                        setSpanDraft(null)
                        commitSpanName('')
                      }}
                    />
                  </div>
                </div>
                <div className="w-[220px]">
                  <SearchInput
                    size="sm"
                    aria-label="精确跳转 Trace ID"
                    placeholder="输入 Trace ID 直达瀑布流"
                    value={traceJumpInput}
                    onValueChange={setTraceJumpInput}
                    onSearch={(val) => {
                      if (val.trim()) openTraceDetail(val.trim())
                    }}
                  />
                </div>
              </div>

              <div className="flex flex-wrap items-center gap-2.5">
                <div className="w-[150px]">
                  <Select<ApmTraceSort>
                    size="sm"
                    aria-label="链路排序"
                    value={sortBy}
                    options={[
                      { value: 'timestamp_desc', label: '最新发生优先' },
                      { value: 'duration_desc', label: '最慢耗时优先' },
                      { value: 'duration_asc', label: '最快耗时优先' },
                    ]}
                    onValueChange={(val) => {
                      if (!val) return
                      setSortBy(val)
                      setPage(1)
                    }}
                  />
                </div>
                <div className="flex items-center gap-1">
                  <Switch
                    size="sm"
                    aria-label="仅看异常"
                    checked={effectiveErrors}
                    onCheckedChange={(checked) => {
                      setOnlyErrors(checked)
                      if (!checked && brushSel.errors) {
                        setBrushSel((prev) => ({ ...prev, errors: false }))
                      }
                      setPage(1)
                    }}
                  />
                  <span className="text-footnote text-[var(--cds-text-secondary)]">仅看异常</span>
                </div>
                {channel === 'otel' && (
                  <div className="flex items-center gap-1">
                    <Switch
                      size="sm"
                      aria-label="排除探针噪音"
                      checked={excludeAux}
                      onCheckedChange={(checked) => {
                        setExcludeAux(checked)
                        setPage(1)
                      }}
                    />
                    <span className="text-footnote text-[var(--cds-text-secondary)]">排除探针噪音</span>
                  </div>
                )}
                {hasActiveFilters && (
                  <CdsButton size="sm" variant="secondary" icon={<Eraser size="1em" aria-hidden="true" />} onClick={handleResetFilters}>
                    重置筛选
                  </CdsButton>
                )}
              </div>
            </div>
          </Card>

          {(overviewApi.error || listApi.error) && (
            <ErrorState
              message={overviewApi.error || listApi.error || '查询链路失败'}
              retry={() => {
                overviewApi.retry()
                if (needListFetch) listApi.retry()
              }}
            />
          )}

          <TraceHeatmapCard
            heatmap={overviewApi.data?.heatmap ?? listApi.data?.heatmap}
            overall={overviewApi.data?.overall}
            selection={brushSel}
            onSelectRange={handleSelectBrush}
            onClearRange={handleClearBrush}
          />

          {channel === 'ebpf' ? (
            <EbpfRequestsTable
              items={traceItems}
              loading={isListInitialLoading}
              total={totalTraces}
              page={page}
              pageSize={pageSize}
              onOpenTrace={openTraceDetail}
              onPageChange={(nextPage, nextSize) => {
                setPage(nextPage)
                setPageSize(nextSize)
              }}
            />
          ) : (
            <ListCard>
              <div
                className="flex flex-wrap items-center justify-between gap-2"
                style={{
                  padding: '10px 14px',
                  borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
                }}
              >
                <SegmentedControl<OtelSubTab>
                  aria-label="OTel 分析子视图"
                  size="sm"
                  value={otelTab}
                  onChange={setOtelTab}
                  options={[
                    { value: 'traces', label: '调用链列表' },
                    { value: 'routes', label: `接口 RED 排行 (${routeItems.length})` },
                    { value: 'errors', label: `错误根因聚合 (${errorCauseItems.length})` },
                    { value: 'diff', label: '慢调用属性差分' },
                  ]}
                />
                {otelTab === 'traces' && listApi.data && (
                  <Mono style={{ fontSize: 'var(--cds-font-size-footnote)', color: 'var(--cds-text-tertiary)' }}>
                    匹配 {listApi.data.total} 条调用链 · 点击任意行进入全宽甘特图
                  </Mono>
                )}
              </div>

              {otelTab === 'traces' &&
                (isListInitialLoading || traceItems.length > 0 ? (
                  <>
                    <DataTable<CorootTraceListItem>
                      rowKey={(row) => `${row.traceId}:${row.spanId}`}
                      columns={otelTraceColumns}
                      data={traceItems}
                      isInitialLoading={isListInitialLoading}
                      pagination={false}
                      size="small"
                      tableLayout="fixed"
                      scroll={{ x: NAME_MIN_WIDTH + 880 }}
                      onRow={(row) => ({ onClick: () => openTraceDetail(row.traceId), className: 'cursor-pointer' })}
                    />
                    {!isListInitialLoading && totalTraces > 25 && (
                      <ApmPagerFooter
                        current={page}
                        pageSize={pageSize}
                        total={totalTraces}
                        showSizeChanger
                        pageSizeOptions={[25, 50, 100]}
                        onChange={(nextPage, nextSize) => {
                          setPage(nextPage)
                          setPageSize(nextSize)
                        }}
                      />
                    )}
                  </>
                ) : (
                  <EmptyState
                    title="当前条件下未查询到 OpenTelemetry 分布式调用链"
                    hint="若集群应用尚未接入 OTel SDK，可直接切换至 eBPF 协议请求通道查看零侵入捕获的 HTTP / SQL / Redis 调用。"
                    action={
                      <CdsButton size="sm" variant="secondary" onClick={() => handleChannelChange('ebpf')}>
                        切换至 eBPF 协议请求 (L7)
                      </CdsButton>
                    }
                  />
                ))}

              {otelTab === 'routes' &&
                (isOverviewInitialLoading || pagedRoutes.items.length > 0 ? (
                  <>
                    <DataTable<CorootTraceRouteStat>
                      rowKey={(r) => `${r.serviceName}::${r.spanName}`}
                      columns={routeColumns}
                      data={pagedRoutes.items}
                      isInitialLoading={isOverviewInitialLoading}
                      pagination={false}
                      size="small"
                      tableLayout="fixed"
                      scroll={{ x: NAME_MIN_WIDTH + 680 }}
                      skeletonRows={6}
                      onRow={(row) => ({
                        onClick: () => {
                          setServiceFilter(row.serviceName)
                          setSpanNameInput(row.spanName)
                          setSpanOp('=')
                          setPage(1)
                          setOtelTab('traces')
                        },
                        className: 'cursor-pointer',
                      })}
                    />
                    {!isOverviewInitialLoading && routeItems.length > 25 && (
                      <ApmPagerFooter current={routePage} pageSize={25} total={routeItems.length} onChange={(p) => setRoutePage(p)} />
                    )}
                  </>
                ) : (
                  <EmptyState title="当前窗口暂无入口接口 RED 统计" hint="扩大右上角时间窗口或清除筛选条件后重试。" />
                ))}

              {otelTab === 'errors' &&
                (isOverviewInitialLoading || errorCauseItems.length > 0 ? (
                  <DataTable<ApmTraceErrorCause>
                    rowKey={(r) => `${r.serviceName}::${r.spanName}::${r.errorMessage}`}
                    columns={errorCauseColumns}
                    data={errorCauseItems}
                    isInitialLoading={isOverviewInitialLoading}
                    skeletonRows={5}
                    pagination={false}
                    size="small"
                    tableLayout="fixed"
                    scroll={{ x: NAME_MIN_WIDTH + 732 }}
                  />
                ) : (
                  <EmptyState title="当前时间窗口内未检测到异常 Span" hint="所有分布式调用链状态均为正常。" />
                ))}

              {otelTab === 'diff' && (
                <AttrDiffSection items={attrDiffItems} hasBrush={Boolean(brushSel.tsFrom || brushSel.durFromMs || brushSel.errors)} />
              )}
            </ListCard>
          )}
        </>
      )}
    </div>
  )
}

function AttrDiffSection({
  items,
  hasBrush,
}: {
  items: ApmTraceAttrDiff[]
  hasBrush: boolean
}) {
  if (items.length === 0) {
    return (
      <EmptyState
        title={hasBrush ? '选区内未发现显著偏离基线的 Span 属性' : '请在上方延迟热力图中拖拽框选慢调用或异常区间'}
        hint="框选高延迟或异常桶后，系统将自动对比选区 Span 属性（Pod、节点、HTTP 路由、状态码）与全周期基线的分布差异。"
      />
    )
  }

  return (
    <div className="grid gap-3 p-3.5" style={{ gridTemplateColumns: 'repeat(auto-fill, minmax(320px, 1fr))' }}>
      {items.map((attr) => (
        <div key={attr.key} className="flex flex-col gap-2 rounded-cds bg-[var(--cds-surface-3)] p-3">
          <div className="flex items-center justify-between gap-2">
            <Mono style={{ fontSize: 'var(--cds-font-size-footnote)', fontWeight: 600, color: 'var(--cds-text-primary)' }}>{attr.key}</Mono>
            <Badge size="sm" tone="interact" className="rounded-full font-semibold tabular-nums">
              最大偏离 +{attr.maxDelta.toFixed(1)}%
            </Badge>
          </div>
          <div className="flex flex-col gap-1.5">
            {attr.topValues.map((val) => (
              <div key={val.value} className="flex flex-col gap-[3px]">
                <div className="flex items-center justify-between gap-2">
                  <Mono
                    style={{
                      fontSize: 'var(--cds-font-size-caption)',
                      color: 'var(--cds-text-secondary)',
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                      whiteSpace: 'nowrap',
                      maxWidth: 200,
                    }}
                  >
                    {val.value || '(empty)'}
                  </Mono>
                  <Mono style={{ fontSize: 'var(--cds-font-size-caption)', color: 'var(--cds-text-tertiary)' }}>
                    选区 {val.selectionPct.toFixed(1)}% / 基线 {val.baselinePct.toFixed(1)}%
                  </Mono>
                </div>
                <div className="flex h-[5px] overflow-hidden rounded-cds-xs bg-[var(--cds-surface-4)]">
                  <div
                    style={{
                      width: `${Math.min(100, Math.max(2, val.selectionPct))}%`,
                      background: val.deltaPct > 10 ? 'var(--cds-warning)' : 'var(--cds-info)',
                    }}
                  />
                </div>
              </div>
            ))}
          </div>
        </div>
      ))}
    </div>
  )
}
