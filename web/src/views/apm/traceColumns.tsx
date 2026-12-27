import { ArrowRight } from 'lucide-react'
import type { ApmTraceErrorCause, CorootTraceListItem, CorootTraceRouteStat } from '../../api/coroot'
import { NAME_MIN_WIDTH } from '../../components/list'
import { CdsButton, Dot, MiddleEllipsisMono, Mono } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import type { DataColumn } from '../../components/ui/data-table-model'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { formatDurationMs, formatRps } from './apmModel'

const FOOTNOTE = 'var(--cds-font-size-footnote)'
const CAPTION = 'var(--cds-font-size-caption)'

/** 「发生时间」列的文本：MM/DD HH:mm:ss（与 eBPF 表共用）。 */
export function formatTraceTimestamp(ts: number): string {
  return ts > 0
    ? new Date(ts).toLocaleString('zh-CN', {
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
        hour12: false,
      })
    : '—'
}

export function buildOtelTraceColumns(
  maxTraceDuration: number,
  openTraceDetail: (traceId: string) => void,
): DataColumn<CorootTraceListItem>[] {
  return [
    {
      key: 'operation',
      title: '入口操作',
      minWidth: NAME_MIN_WIDTH,
      render: (_, row) => (
        <div className="flex flex-col gap-[3px]" style={{ minWidth: NAME_MIN_WIDTH }}>
          <div className="flex min-w-0 items-center gap-1.5">
            <Dot kind={row.error ? 'error' : 'ready'} />
            <span className="shrink-0 text-footnote font-semibold text-[var(--cds-text-primary)]">{row.service || 'unknown'}</span>
            <span className="min-w-0 truncate text-footnote text-[var(--cds-text-secondary)]" title={row.name}>
              {row.name || '—'}
            </span>
          </div>
          {(row.httpStatusCode || (row.statusMessage && row.error)) && (
            <div className="flex min-w-0 items-center gap-1.5 pl-3.5">
              {row.httpStatusCode && (
                <Badge size="sm" tone={row.error ? 'error' : 'neutral'}>
                  HTTP {row.httpStatusCode}
                </Badge>
              )}
              {row.statusMessage && row.error && (
                <span className="max-w-[260px] truncate text-caption text-[var(--cds-error)]" title={row.statusMessage}>
                  {row.statusMessage}
                </span>
              )}
            </div>
          )}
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
                openTraceDetail(row.traceId)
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
      width: 300,
      render: (_, row) => {
        const svcs = row.services && row.services.length > 0 ? row.services : [row.service].filter(Boolean)
        const visible = svcs.slice(0, 3)
        const overflow = svcs.length - visible.length
        return (
          <div className="flex flex-wrap items-center gap-1">
            {visible.map((svc, idx) => (
              <div key={`${svc}-${idx}`} className="flex items-center gap-1">
                {idx > 0 && <ArrowRight size={11} aria-hidden="true" className="text-[var(--cds-text-tertiary)]" />}
                <Badge size="sm" className="max-w-[112px]" title={svc}>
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
      width: 116,
      align: 'right',
      render: (_, row) => {
        const totalSpans = row.spanCount ?? 1
        const errSpans = row.errorSpanCount ?? (row.error ? 1 : 0)
        return (
          <div className="flex items-center justify-end gap-[5px]">
            <Mono style={{ fontSize: FOOTNOTE, color: 'var(--cds-text-primary)' }}>{totalSpans}</Mono>
            {errSpans > 0 && (
              <Badge size="sm" tone="error" className="rounded-full font-semibold tabular-nums">
                {errSpans} 错
              </Badge>
            )}
          </div>
        )
      },
    },
    {
      key: 'durationMs',
      title: '总耗时',
      dataIndex: 'durationMs',
      width: 152,
      align: 'right',
      render: (_, row) => {
        const dur = row.durationMs
        const pct = Math.max(4, Math.min(100, (dur / maxTraceDuration) * 100))
        return (
          <div className="flex flex-col items-end gap-[3px]">
            <Mono
              style={{
                fontSize: FOOTNOTE,
                fontWeight: 600,
                color: row.error ? 'var(--cds-error)' : dur >= 1000 ? 'var(--cds-warning)' : 'var(--cds-text-primary)',
              }}
            >
              {formatDurationMs(dur)}
            </Mono>
            <div className="h-1 w-[68px] overflow-hidden rounded-cds-xs bg-[var(--cds-surface-3)]">
              <div
                className="h-full rounded-cds-xs"
                style={{ width: `${pct}%`, background: row.error ? 'var(--cds-error)' : 'var(--cds-interact)' }}
              />
            </div>
          </div>
        )
      },
    },
    {
      key: 'timestampMs',
      title: '发生时间',
      dataIndex: 'timestampMs',
      width: 136,
      render: (_, row) => (
        <Mono style={{ fontSize: FOOTNOTE, color: 'var(--cds-text-secondary)' }}>{formatTraceTimestamp(row.timestampMs)}</Mono>
      ),
    },
  ]
}

export const routeColumns: DataColumn<CorootTraceRouteStat>[] = [
  {
    key: 'serviceName',
    title: '服务名称',
    width: 180,
    render: (_, row) => <span className="text-footnote font-semibold text-[var(--cds-text-primary)]">{row.serviceName}</span>,
  },
  {
    key: 'spanName',
    title: '入口 Span / 接口路由',
    minWidth: NAME_MIN_WIDTH,
    render: (_, row) => (
      <div style={{ minWidth: NAME_MIN_WIDTH }}>
        <Mono style={{ fontSize: FOOTNOTE, color: 'var(--cds-text-primary)' }}>{row.spanName}</Mono>
      </div>
    ),
  },
  {
    key: 'totalRps',
    title: '吞吐率',
    width: 112,
    align: 'right',
    render: (_, row) => <Mono style={{ fontSize: FOOTNOTE }}>{formatRps(row.totalRps)}</Mono>,
  },
  {
    key: 'errorRatePct',
    title: '错误率',
    width: 100,
    align: 'right',
    render: (_, row) => {
      const errPct = row.errorRatePct
      return (
        <Mono
          style={{
            fontSize: FOOTNOTE,
            fontWeight: errPct > 0 ? 600 : 400,
            color: errPct > 1 ? 'var(--cds-error)' : errPct > 0 ? 'var(--cds-warning)' : 'var(--cds-text-secondary)',
          }}
        >
          {errPct > 0 ? `${errPct.toFixed(2)}%` : '0%'}
        </Mono>
      )
    },
  },
  {
    key: 'p50Ms',
    title: 'P50',
    width: 96,
    align: 'right',
    render: (_, row) => (
      <Mono style={{ fontSize: FOOTNOTE, color: 'var(--cds-text-secondary)' }}>{formatDurationMs(row.p50Ms)}</Mono>
    ),
  },
  {
    key: 'p95Ms',
    title: 'P95',
    width: 96,
    align: 'right',
    render: (_, row) => <Mono style={{ fontSize: FOOTNOTE, fontWeight: 600 }}>{formatDurationMs(row.p95Ms)}</Mono>,
  },
  {
    key: 'p99Ms',
    title: 'P99',
    width: 96,
    align: 'right',
    render: (_, row) => (
      <Mono style={{ fontSize: FOOTNOTE, color: row.p99Ms >= 1000 ? 'var(--cds-warning)' : 'var(--cds-text-secondary)' }}>
        {formatDurationMs(row.p99Ms)}
      </Mono>
    ),
  },
]

export function buildErrorCauseColumns(openTraceDetail: (traceId: string) => void): DataColumn<ApmTraceErrorCause>[] {
  return [
    {
      key: 'svc',
      title: '异常服务与 Span',
      width: 240,
      render: (_, row) => (
        <div className="flex flex-col gap-0.5">
          <span className="text-footnote font-semibold text-[var(--cds-text-primary)]">{row.serviceName}</span>
          <Mono style={{ fontSize: CAPTION, color: 'var(--cds-text-tertiary)' }}>{row.spanName}</Mono>
        </div>
      ),
    },
    {
      key: 'errorMessage',
      title: '根因异常摘要 (StatusMessage / Exception)',
      minWidth: NAME_MIN_WIDTH,
      render: (_, row) => (
        <div style={{ minWidth: NAME_MIN_WIDTH }}>
          <Mono style={{ fontSize: FOOTNOTE, color: 'var(--cds-error)' }}>{row.errorMessage || 'Span StatusError'}</Mono>
        </div>
      ),
    },
    {
      key: 'count',
      title: '出现次数',
      width: 108,
      align: 'right',
      render: (_, row) => <Mono style={{ fontSize: FOOTNOTE, fontWeight: 600 }}>{row.count}</Mono>,
    },
    {
      key: 'sharePct',
      title: '占总异常比',
      width: 116,
      align: 'right',
      render: (_, row) => (
        <Mono style={{ fontSize: FOOTNOTE, color: 'var(--cds-text-secondary)' }}>{row.sharePct.toFixed(1)}%</Mono>
      ),
    },
    {
      key: 'sample',
      title: '样本链路 (Trace ID)',
      width: 268,
      render: (_, row) =>
        row.sampleTraceId ? (
          <div className="flex min-w-0 items-center justify-between gap-2">
            <MiddleEllipsisMono
              text={row.sampleTraceId}
              copyable
              style={{ fontSize: FOOTNOTE, maxWidth: 132, color: 'var(--cds-interact-text)' }}
              onClick={() => openTraceDetail(row.sampleTraceId)}
            />
            <CdsButton size="xs" variant="tinted" className="shrink-0" onClick={() => openTraceDetail(row.sampleTraceId)}>
              打开完整链路
            </CdsButton>
          </div>
        ) : (
          '—'
        ),
    },
  ]
}
