// 统一日志探索器 —— 多维分组统计分析视图（Timeseries / Top List / Table + 下钻过滤）
import { useMemo, useState } from 'react'
import type { EChartsOption } from 'echarts'
import type {
  LogAnalyticsChartType,
  LogAnalyticsMetric,
  LogAnalyticsRow,
  UnifiedAnalyticsResponse,
} from '../../api/logsTypes'
import { EChart } from '../../components/EChart'
import { CDS_DARK_SERIES_PALETTE, CDS_LIGHT_SERIES_PALETTE } from '../../components/echartTheme'
import { CdsButton, EmptyState, ErrorState, Mono, SegmentedControl, SkeletonBlock } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { AutoComplete } from '../../components/ui/auto-complete'
import { Combobox } from '../../components/ui/combobox'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Select } from '../../components/ui/select'
import { useApp } from '../../context/AppContext'

export interface LogAnalyticsViewProps {
  data: UnifiedAnalyticsResponse | null
  loading: boolean
  error?: string | null
  chartType: LogAnalyticsChartType
  groupBy: string[]
  metric: LogAnalyticsMetric
  metricField: string
  limit: number
  onParamsChange: (next: {
    chart_type?: LogAnalyticsChartType
    group_by?: string[]
    metric?: LogAnalyticsMetric
    metric_field?: string
    limit?: number
  }) => void
  onDrillDown: (dimensions: Record<string, string>) => void
}

const BASE_DIMENSIONS = [
  'service',
  'status',
  'source',
  'host',
  'namespace',
  'pod',
  'container',
] as const

const MAX_GROUP_BY = 4

interface DimensionOption {
  value: string
  label: string
}

/**
 * 去重字段输入框（替代 antd AutoComplete）：自由输入 + 候选下拉，候选不按输入过滤（与迁移前一致）。
 * 提交时机与迁移前相同：点选候选、回车、失焦；回车时没有高亮候选则取第一个包含输入文字的候选，无匹配提交 trim 后的原文；与已提交值相同则不提交。
 * 外观与键盘骨架来自 components/ui/auto-complete。
 */
function MetricFieldInput({
  draft,
  committed,
  options,
  onDraft,
  onCommit,
}: {
  draft: string
  committed: string
  options: DimensionOption[]
  onDraft: (v: string) => void
  onCommit: (v: string) => void
}) {
  const commitDraft = () => {
    const next = draft.trim()
    if (next !== draft) onDraft(next)
    if (next !== committed) onCommit(next)
  }
  return (
    <AutoComplete
      size="sm"
      className="w-[140px]"
      items={options}
      inputValue={draft}
      onInputValueChange={(v, reason) => {
        if (reason === 'input-change' || reason === 'item-press') onDraft(v)
      }}
      onValueChange={(o) => {
        onDraft(o.value)
        onCommit(o.value)
      }}
      inputProps={{
        'aria-label': '去重字段',
        placeholder: '去重字段 (如 pod)',
        onBlur: commitDraft,
        onKeyDown: (e) => {
          if (e.key !== 'Enter' || e.nativeEvent.isComposing || e.keyCode === 229) return
          // 有高亮候选时回车由 Base UI 选中并走 onValueChange，这里不重复提交
          if (e.currentTarget.getAttribute('aria-activedescendant')) return
          // 与 antd AutoComplete 一致：没有高亮时，回车选中第一个「包含输入文字」（大小写不敏感）的候选；无匹配则提交原文
          const t = draft.trim().toLowerCase()
          const hit = t ? options.find((o) => o.value.toLowerCase().includes(t)) : undefined
          if (hit) {
            onDraft(hit.value)
            if (hit.value !== committed) onCommit(hit.value)
            return
          }
          commitDraft()
        },
      }}
    />
  )
}

function formatDimensionLabel(dims: Record<string, string>, fallbackKey: string): string {
  const entries = Object.entries(dims)
  if (entries.length === 0) return fallbackKey || '(全部)'
  if (entries.length === 1) return entries[0][1] || '(空)'
  return entries.map(([k, v]) => `${k}=${v || '-'}`).join(' · ')
}

export function LogAnalyticsView({
  data,
  loading,
  error,
  chartType,
  groupBy,
  metric,
  metricField,
  limit,
  onParamsChange,
  onDrillDown,
}: LogAnalyticsViewProps) {
  const { resolvedTheme } = useApp()
  const palette = resolvedTheme === 'light' ? CDS_LIGHT_SERIES_PALETTE : CDS_DARK_SERIES_PALETTE

  const [fieldDraft, setFieldDraft] = useState(metricField)
  const [prevMetricField, setPrevMetricField] = useState(metricField)
  if (prevMetricField !== metricField) {
    setPrevMetricField(metricField)
    setFieldDraft(metricField)
  }

  const dimensionOptions = useMemo(() => {
    const seen = new Set<string>()
    const out: DimensionOption[] = []
    for (const d of [...BASE_DIMENSIONS, ...(data?.supported_dimensions ?? []), ...groupBy]) {
      if (!d || seen.has(d)) continue
      seen.add(d)
      out.push({ value: d, label: d })
    }
    return out
  }, [data?.supported_dimensions, groupBy])

  const seriesList = useMemo(() => data?.series ?? [], [data?.series])
  const rowsList = useMemo(() => data?.rows ?? [], [data?.rows])

  const timeseriesOption = useMemo<EChartsOption>(() => {
    if (chartType !== 'timeseries' || seriesList.length === 0) return {}
    return {
      color: [...palette],
      grid: { top: 20, left: 16, right: 16, bottom: seriesList.length > 1 ? 38 : 14, containLabel: true },
      tooltip: {
        trigger: 'axis',
        confine: true,
        order: 'valueDesc',
      },
      legend:
        seriesList.length > 1
          ? { type: 'scroll', bottom: 0, textStyle: { fontSize: 11 } }
          : { show: false },
      xAxis: {
        type: 'time',
      },
      yAxis: {
        type: 'value',
        minInterval: 1,
      },
      series: seriesList.map((s, idx) => ({
        name: formatDimensionLabel(s.labels, s.key),
        type: 'line',
        smooth: false,
        connectNulls: false,
        showSymbol: false,
        symbolSize: 6,
        lineStyle: { width: 2 },
        itemStyle: { color: palette[idx % palette.length] },
        data: s.points.map((pt) => [Date.parse(pt.timestamp), pt.value]),
      })),
    }
  }, [chartType, palette, seriesList])

  const sortedTopRows = useMemo(
    () => rowsList.toSorted((a, b) => b.value - a.value).slice(0, limit),
    [limit, rowsList],
  )

  const toplistOption = useMemo<EChartsOption>(() => {
    if (chartType !== 'toplist' || sortedTopRows.length === 0) return {}
    const labels = sortedTopRows.map((r) => formatDimensionLabel(r.dimensions, r.key))
    return {
      grid: { top: 12, left: 16, right: 32, bottom: 16, containLabel: true },
      tooltip: {
        trigger: 'axis',
        axisPointer: { type: 'shadow' },
        confine: true,
        order: 'valueDesc',
      },
      xAxis: {
        type: 'value',
        minInterval: 1,
      },
      yAxis: {
        type: 'category',
        inverse: true,
        data: labels,
        axisLabel: {
          width: 180,
          overflow: 'truncate',
        },
      },
      series: [
        {
          name: metric === 'uniq' ? `uniq(${metricField || 'field'})` : 'count',
          type: 'bar',
          barMaxWidth: 22,
          data: sortedTopRows.map((r, idx) => ({
            value: r.value,
            itemStyle: {
              color: palette[idx % palette.length],
              borderRadius: [0, 4, 4, 0],
            },
          })),
        },
      ],
    }
  }, [chartType, metric, metricField, palette, sortedTopRows])

  const chartEvents = useMemo<Record<string, (params: unknown) => void>>(
    () => ({
      click: (raw: unknown) => {
        const p = raw as { seriesIndex?: number; dataIndex?: number }
        if (chartType === 'timeseries' && typeof p.seriesIndex === 'number') {
          const target = seriesList[p.seriesIndex]
          if (target && Object.keys(target.labels).length > 0) {
            onDrillDown(target.labels)
          }
          return
        }
        if (chartType === 'toplist' && typeof p.dataIndex === 'number') {
          const row = sortedTopRows[p.dataIndex]
          if (row && Object.keys(row.dimensions).length > 0) {
            onDrillDown(row.dimensions)
          }
        }
      },
    }),
    [chartType, onDrillDown, seriesList, sortedTopRows],
  )

  const dataGroupBy = data?.group_by
  const tableColumns = useMemo<DataColumn<LogAnalyticsRow>[]>(() => {
    const dimKeys =
      dataGroupBy && dataGroupBy.length > 0
        ? dataGroupBy
        : Object.keys(rowsList[0]?.dimensions ?? {})
    const cols: DataColumn<LogAnalyticsRow>[] = dimKeys.map((dim) => ({
      title: dim,
      key: `dim-${dim}`,
      sorter: (a: LogAnalyticsRow, b: LogAnalyticsRow) => (a.dimensions[dim] ?? '').localeCompare(b.dimensions[dim] ?? ''),
      render: (_: unknown, row: LogAnalyticsRow) => (
        <Mono style={{ fontSize: 12, color: 'var(--cds-text-primary)' }}>
          {row.dimensions[dim] || '—'}
        </Mono>
      ),
    }))
    cols.push(
      {
        title: metric === 'uniq' ? `去重数 (${metricField || 'field'})` : '日志命中数',
        key: 'value',
        align: 'right',
        width: 136,
        defaultSortOrder: 'descend',
        sorter: (a, b) => a.value - b.value,
        render: (_: unknown, row: LogAnalyticsRow) => (
          <span className="tabular-nums" style={{ fontWeight: 600, color: 'var(--cds-text-primary)' }}>
            {row.value.toLocaleString()}
          </span>
        ),
      },
      {
        title: '占比',
        key: 'ratio',
        width: 190,
        sorter: (a, b) => a.ratio - b.ratio,
        render: (_: unknown, row: LogAnalyticsRow) => {
          const pct = Math.min(100, Math.max(0, row.ratio * 100))
          return (
            <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
              <div style={{ flex: 1, height: 6, borderRadius: 999, background: 'var(--cds-alpha-2)', overflow: 'hidden' }}>
                <div style={{ width: `${pct}%`, height: '100%', borderRadius: 999, background: 'var(--cds-interact)' }} />
              </div>
              <span className="tabular-nums" style={{ width: 46, textAlign: 'right', fontSize: 12, color: 'var(--cds-text-secondary)' }}>
                {pct.toFixed(1)}%
              </span>
            </div>
          )
        },
      },
      {
        title: '操作',
        key: 'drill',
        align: 'center',
        width: 78,
        render: (_: unknown, row: LogAnalyticsRow) => (
          <CdsButton
            variant="tinted"
            size="xs"
            onClick={(e) => {
              e.stopPropagation()
              onDrillDown(row.dimensions)
            }}
          >
            过滤
          </CdsButton>
        ),
      },
    )
    return cols
  }, [dataGroupBy, metric, metricField, onDrillDown, rowsList])

  const supportsDynamicFields = useMemo(
    () => (data?.supported_dimensions ?? []).some((d) => d.startsWith('@')),
    [data?.supported_dimensions],
  )

  return (
    <div style={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0 }}>
      {/* 聚合分析控制栏 */}
      <div
        className="cds-toolbar-container"
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: 10,
          padding: '10px 14px',
          background: 'var(--cds-surface-3)',
          borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          flexShrink: 0,
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
          <SegmentedControl<LogAnalyticsChartType>
            size="sm"
            value={chartType}
            onChange={(v) => onParamsChange({ chart_type: v })}
            options={[
              { value: 'timeseries', label: 'Timeseries' },
              { value: 'toplist', label: 'Top List' },
              { value: 'table', label: 'Table' },
            ]}
          />

          <div style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
            <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', whiteSpace: 'nowrap' }}>Group By</span>
            <div style={{ width: 280, flex: 'none' }}>
                <Combobox
                  multiple
                  size="sm"
                  allowCreate={supportsDynamicFields}
                  aria-label="分组维度"
                  placeholder="选择分组维度"
                  value={groupBy}
                  onValueChange={(vals) => {
                    // antd maxCount={4}：最多 4 个维度；达到上限后其余候选置灰，创建新标签也不超过上限
                    if (vals.length > MAX_GROUP_BY) return
                    onParamsChange({ group_by: vals.map(String) })
                  }}
                  options={dimensionOptions.map((o) => ({
                    ...o,
                    disabled: groupBy.length >= MAX_GROUP_BY && !groupBy.includes(o.value),
                  }))}
                />
            </div>
          </div>
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
          <SegmentedControl<LogAnalyticsMetric>
            size="sm"
            value={metric}
            onChange={(v) => onParamsChange({ metric: v })}
            options={[
              { value: 'count', label: 'count' },
              { value: 'uniq', label: 'uniq' },
            ]}
          />

          {metric === 'uniq' && (
            <MetricFieldInput
              draft={fieldDraft}
              committed={metricField}
              options={dimensionOptions}
              onDraft={setFieldDraft}
              onCommit={(v) => onParamsChange({ metric_field: v })}
            />
          )}

          <div style={{ width: 92, flex: 'none' }}>
              <Select<number>
                size="sm"
                aria-label="Top 分组条数上限"
                value={limit}
                onValueChange={(v) => {
                  if (v !== null) onParamsChange({ limit: v })
                }}
                options={[
                  { value: 10, label: 'Top 10' },
                  { value: 20, label: 'Top 20' },
                  { value: 50, label: 'Top 50' },
                ]}
              />
          </div>
        </div>
      </div>

      {/* 主画布区 */}
      <div
        className="cds-scroll-mask-y"
        style={{ flex: 1, minHeight: 0, overflowY: 'auto', padding: 14, display: 'flex', flexDirection: 'column', gap: 12 }}
      >
        {error && data && (
          <Alert tone="error" showIcon title={error} style={{ marginBottom: 10 }} />
        )}

        {data?.limited && (
          <Alert
            tone="warning"
            showIcon
            title={data.limitation_reason || '当前后端对聚合分析维度存在限制'}
            description={
              data.supported_dimensions?.length
                ? `支持维度：${data.supported_dimensions.join(', ')}`
                : undefined
            }
          />
        )}

        {error && !data ? (
          <ErrorState message={error} />
        ) : loading && !data ? (
          <SkeletonBlock rows={6} label="正在计算多维统计聚合…" />
        ) : chartType === 'timeseries' ? (
          seriesList.length === 0 ? (
            <EmptyState variant="logs" title="暂无时序聚合数据" hint="尝试切换分组维度或扩大时间窗口" />
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
              <EChart option={timeseriesOption} height={300} onEvents={chartEvents} />
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>
                {seriesList.map((s, idx) => (
                  <button
                    key={s.key}
                    type="button"
                    onClick={() => Object.keys(s.labels).length > 0 && onDrillDown(s.labels)}
                    className="cds-hover-ghost"
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      gap: 6,
                      padding: '4px 10px',
                      borderRadius: 'var(--radius-md)',
                      border: 'none',
                      background: 'var(--cds-surface-3)',
                      color: 'var(--cds-text-secondary)',
                      fontSize: 12,
                      cursor: Object.keys(s.labels).length > 0 ? 'pointer' : 'default',
                    }}
                  >
                    <span
                      style={{
                        width: 8,
                        height: 8,
                        borderRadius: 999,
                        background: palette[idx % palette.length],
                        flexShrink: 0,
                      }}
                    />
                    <span>{formatDimensionLabel(s.labels, s.key)}</span>
                    <span className="tabular-nums" style={{ fontWeight: 600, color: 'var(--cds-text-primary)' }}>
                      {s.total.toLocaleString()}
                    </span>
                  </button>
                ))}
              </div>
            </div>
          )
        ) : chartType === 'toplist' ? (
          sortedTopRows.length === 0 ? (
            <EmptyState variant="logs" title="暂无 Top List 排行数据" hint="尝试调整 Group By 维度或过滤条件" />
          ) : (
            <EChart
              option={toplistOption}
              height={Math.max(240, sortedTopRows.length * 30 + 48)}
              onEvents={chartEvents}
            />
          )
        ) : rowsList.length === 0 ? (
          <EmptyState variant="logs" title="暂无聚合表格数据" hint="尝试调整 Group By 维度或时间窗口" />
        ) : (
          <DataTable<LogAnalyticsRow>
            rowKey="key"
            size="small"
            columns={tableColumns}
            data={rowsList}
            pagination={rowsList.length > 20 ? { pageSize: 20, showSizeChanger: false } : false}
            scroll={{ x: 'max-content' }}
            onRow={(row) => ({
              style: { cursor: Object.keys(row.dimensions).length > 0 ? 'pointer' : 'default' },
              onClick: () => {
                if (Object.keys(row.dimensions).length > 0) onDrillDown(row.dimensions)
              },
            })}
          />
        )}
      </div>
    </div>
  )
}
