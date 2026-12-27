import { useCallback, useMemo, useState } from 'react'
import { ArrowRight } from 'lucide-react'
import { getCorootAppTracing } from '../../api/coroot'
import type {
  ApmTraceSort,
  CorootAppTracingSource,
  CorootTraceListItem,
} from '../../api/coroot'
import { ListCard, NAME_MIN_WIDTH } from '../../components/list'
import {
  Dot,
  EmptyState,
  ErrorState,
  MiddleEllipsisMono,
  Mono,
  SegmentedControl,
} from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Select } from '../../components/ui/select'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useApp } from '../../context/AppContext'
import { useApi } from '../../hooks/useApi'
import { formatDurationMs } from './apmModel'
import { ApmPagerFooter } from './ApmPagerFooter'
import { CorootDisconnectedCard } from './ApmToolbarExtras'
import { EbpfRequestsTable } from './EbpfRequestsTable'
import { TraceHeatmapCard } from './TraceHeatmapCard'
import type { HeatmapBrushSelection } from './TraceHeatmapCard'
import { TraceWaterfallWorkspace } from './TraceWaterfallWorkspace'
import { formatTraceTimestamp } from './traceColumns'

const FOOTNOTE = 'var(--cds-font-size-footnote)'

function normalizeTracingSource(src?: CorootAppTracingSource): 'otel' | 'ebpf' {
  if (src === 'ebpf' || src === 'agent') return 'ebpf'
  return 'otel'
}

export function AppTracingPanel({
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
  const scope = JSON.stringify([cluster, appId, corootFrom])

  const [previousScope, setPreviousScope] = useState(scope)
  const [source, setSource] = useState<CorootAppTracingSource | undefined>(undefined)
  const [sortBy, setSortBy] = useState<ApmTraceSort>('timestamp_desc')
  const [selection, setSelection] = useState<HeatmapBrushSelection>({})
  const [selectedTraceId, setSelectedTraceId] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(25)

  if (scope !== previousScope) {
    setPreviousScope(scope)
    setSource(undefined)
    setSelection({})
    setSelectedTraceId('')
    setPage(1)
  }

  const queryKey = JSON.stringify([
    scope,
    source,
    sortBy,
    selection,
    page,
    pageSize,
  ])

  const tracing = useApi(
    () =>
      getCorootAppTracing({
        cluster,
        appId,
        source,
        sort: sortBy,
        page,
        pageSize,
        from: corootFrom,
        tsFrom: selection.tsFrom,
        tsTo: selection.tsTo,
        durFromMs: selection.durFromMs,
        durToMs: selection.durToMs,
        errors: selection.errors,
      }),
    [queryKey, refreshToken, refreshRevision],
    { enabled: active && !selectedTraceId, resetKey: scope },
  )

  const sources = tracing.data?.sources ?? []
  const loadedSource = sources.find((item) => item.selected)?.type
  const activeChannel = normalizeTracingSource(source ?? loadedSource)
  const current = tracing.data
  const initialLoading = tracing.loading && !current

  const selectRange = useCallback((range: HeatmapBrushSelection) => {
    setSelection(range)
    setSelectedTraceId('')
    setPage(1)
  }, [])

  const clearRange = useCallback(() => {
    setSelection({})
    setPage(1)
  }, [])

  const columns = useMemo<DataColumn<CorootTraceListItem>[]>(() => [
    {
      key: 'name',
      title: '操作',
      minWidth: NAME_MIN_WIDTH,
      render: (_, row) => (
        <div className="flex items-center gap-1.5" style={{ minWidth: NAME_MIN_WIDTH }}>
          <Dot kind={row.error ? 'error' : 'ready'} />
          <span className="shrink-0 text-footnote font-semibold text-[var(--cds-text-primary)]">{row.service || 'service'}</span>
          <span className="min-w-0 truncate text-footnote text-[var(--cds-text-secondary)]" title={row.name}>
            {row.name || '调用链'}
          </span>
        </div>
      ),
    },
    {
      key: 'traceId',
      title: 'Trace ID',
      width: 176,
      render: (_, row) =>
        row.traceId ? (
          <div className="inline-flex min-w-0 items-center" onClick={(e) => e.stopPropagation()}>
            <MiddleEllipsisMono
              text={row.traceId}
              copyable
              style={{ fontSize: FOOTNOTE, maxWidth: 132, color: 'var(--cds-interact-text)' }}
              onClick={(e) => {
                e.stopPropagation()
                setSelectedTraceId(row.traceId)
              }}
            />
          </div>
        ) : (
          <Mono style={{ fontSize: FOOTNOTE, color: 'var(--cds-text-muted)' }}>—</Mono>
        ),
    },
    {
      key: 'services',
      title: '途经服务流向',
      width: 260,
      render: (_, row) => {
        const svcs = row.services && row.services.length > 0 ? row.services : [row.service].filter(Boolean)
        const visible = svcs.slice(0, 3)
        const overflow = svcs.length - visible.length
        return (
          <div className="flex flex-wrap items-center gap-1">
            {visible.map((svc, idx) => (
              <div key={`${svc}-${idx}`} className="flex items-center gap-1">
                {idx > 0 && <ArrowRight size={11} aria-hidden="true" className="text-[var(--cds-text-tertiary)]" />}
                <Badge size="sm" className="max-w-[100px]" title={svc}>
                  <span className="truncate">{svc}</span>
                </Badge>
              </div>
            ))}
            {overflow > 0 && (
              <SimpleTooltip title={svcs.join(' → ')}>
                <span
                  tabIndex={0}
                  aria-label={`另有 ${overflow} 个服务：${svcs.join(' → ')}`}
                  className="rounded-cds-xs bg-[var(--cds-surface-3)] px-[5px] py-px text-caption tabular-nums text-[var(--cds-text-tertiary)]"
                >
                  +{overflow}
                </span>
              </SimpleTooltip>
            )}
          </div>
        )
      },
    },
    {
      key: 'spans',
      title: 'Span 数',
      width: 96,
      align: 'right',
      render: (_, row) => <Mono style={{ fontSize: FOOTNOTE }}>{row.spanCount ?? 1}</Mono>,
    },
    {
      key: 'durationMs',
      title: '耗时',
      width: 104,
      align: 'right',
      render: (_, row) => (
        <Mono
          style={{
            fontSize: FOOTNOTE,
            fontWeight: 600,
            color: row.error ? 'var(--cds-error)' : 'var(--cds-text-primary)',
          }}
        >
          {formatDurationMs(row.durationMs)}
        </Mono>
      ),
    },
    {
      key: 'timestampMs',
      title: '发生时间',
      width: 136,
      render: (_, row) => (
        <Mono style={{ fontSize: FOOTNOTE, color: 'var(--cds-text-secondary)' }}>{formatTraceTimestamp(row.timestampMs)}</Mono>
      ),
    },
  ], [])
  if (!active) return null

  if (selectedTraceId) {
    return (
      <section aria-label="应用调用链瀑布详情" style={{ height: 640, minHeight: 540 }}>
        <TraceWaterfallWorkspace
          traceId={selectedTraceId}
          corootFrom={corootFrom}
          refreshRevision={refreshRevision}
          appTracing={{ appId, source: activeChannel }}
          onBack={() => setSelectedTraceId('')}
        />
      </section>
    )
  }

  if (!initialLoading && current && current.clickhouseReady === false) {
    return (
      <section aria-label="应用调用链">
        <CorootDisconnectedCard
          status={{
            cluster,
            connected: false,
            metricsReady: current.metricsReady,
            clickhouseReady: false,
            profileIngestUrl: 'http://kubea-service.default.svc:19191/v1/profiles',
            nodeAgentNodes: 0,
            applicationsCount: 0,
            projects: [],
          }}
        />
      </section>
    )
  }

  const items = current?.items ?? []

  return (
    <section aria-label="应用调用链" style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      {tracing.error && <ErrorState message={tracing.error} retry={tracing.retry} />}

      <div className="flex flex-wrap items-center justify-between gap-2">
        <SegmentedControl<'otel' | 'ebpf'>
          aria-label="应用链路通道"
          size="sm"
          value={activeChannel}
          onChange={(next) => {
            setSource(next)
            setSelection({})
            setPage(1)
          }}
          options={[
            { value: 'otel', label: '分布式调用链 (OTel)' },
            { value: 'ebpf', label: 'eBPF 协议请求 (L7)' },
          ]}
        />
        <div className="w-[150px]">
          <Select<ApmTraceSort>
            aria-label="应用链路排序"
            size="sm"
            value={sortBy}
            options={[
              { value: 'timestamp_desc', label: '最新发生优先' },
              { value: 'duration_desc', label: '最慢耗时优先' },
              { value: 'duration_asc', label: '最快耗时优先' },
            ]}
            onValueChange={(next) => {
              if (!next) return
              setSortBy(next)
              setPage(1)
            }}
          />
        </div>
      </div>

      {current?.heatmap && (
        <TraceHeatmapCard
          heatmap={current.heatmap}
          selection={selection}
          onSelectRange={selectRange}
          onClearRange={clearRange}
        />
      )}

      {activeChannel === 'ebpf' ? (
        <EbpfRequestsTable
          items={current?.items ?? []}
          loading={initialLoading}
          total={current?.total ?? (current?.items ?? []).length}
          page={page}
          pageSize={pageSize}
          onOpenTrace={setSelectedTraceId}
          onPageChange={(nextPage, nextSize) => {
            setPage(nextPage)
            setPageSize(nextSize)
          }}
        />
      ) : (
        <ListCard>
          <div
            className="flex flex-wrap items-center justify-between gap-2"
            style={{ padding: '10px 14px', borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}
          >
            <div className="flex items-center gap-2">
              <strong style={{ fontWeight: 600, fontSize: 13 }}>应用分布式调用链</strong>
              {current && (
                <Mono style={{ fontSize: FOOTNOTE, color: 'var(--cds-text-tertiary)' }}>
                  共 {current.total} 条 · 点击进入全宽瀑布图
                </Mono>
              )}
            </div>
          </div>
          {initialLoading || items.length > 0 ? (
            <>
              <DataTable<CorootTraceListItem>
                rowKey={(row) => `${row.traceId}:${row.spanId}`}
                columns={columns}
                data={items}
                isInitialLoading={initialLoading}
                skeletonRows={6}
                pagination={false}
                size="small"
                tableLayout="fixed"
                scroll={{ x: NAME_MIN_WIDTH + 772 }}
                onRow={(row) => ({ onClick: () => setSelectedTraceId(row.traceId), className: 'cursor-pointer' })}
              />
              {!initialLoading && (current?.total ?? 0) > 25 && (
                <ApmPagerFooter
                  current={page}
                  pageSize={pageSize}
                  total={current?.total ?? 0}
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
              variant="workload"
              title="当前条件下暂无 OpenTelemetry 分布式调用链"
              hint="可切换至上方「eBPF 协议请求 (L7)」查看零侵入捕获的 HTTP / SQL / Redis 调用。"
            />
          )}
        </ListCard>
      )}
    </section>
  )
}
