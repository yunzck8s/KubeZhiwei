import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { ArrowRight, Code, FileSearch, Network } from 'lucide-react'
import type { CorootTraceListItem } from '../../api/coroot'
import { ListCard, NAME_MIN_WIDTH } from '../../components/list'
import {
  CdsButton,
  CdsMetaGrid,
  CodeBlock,
  Dot,
  EmptyState,
  MiddleEllipsisMono,
  Mono,
  SplitWorkbench,
} from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { ApmPagerFooter } from './ApmPagerFooter'
import { buildPodLogsContextHref, formatDurationMs } from './apmModel'
import { formatTraceTimestamp } from './traceColumns'
import { resolveTraceSpanCount } from './traceHeatmapModel'

const FOOTNOTE = 'var(--cds-font-size-footnote)'

type BadgeTone = 'neutral' | 'interact' | 'info' | 'warning' | 'high'

// antd Tag color → Badge tone（手册 §3.3）：blue→info、gold→warning、volcano→high、cyan→interact、purple→neutral
function protocolTone(proto?: string): BadgeTone {
  switch ((proto ?? '').toLowerCase()) {
    case 'http':
      return 'info'
    case 'mysql':
    case 'postgres':
    case 'clickhouse':
    case 'mongodb':
      return 'warning'
    case 'redis':
    case 'memcached':
      return 'high'
    case 'grpc':
      return 'interact'
    default:
      return 'neutral'
  }
}

const sectionLabel = 'text-footnote font-semibold text-[var(--cds-text-secondary)]'

export function EbpfRequestsTable({
  items,
  loading,
  total,
  page,
  pageSize,
  onPageChange,
  onOpenTrace,
}: {
  items: CorootTraceListItem[]
  loading: boolean
  total: number
  page: number
  pageSize: number
  onPageChange?: (page: number, pageSize: number) => void
  onOpenTrace?: (traceId: string) => void
}) {
  const navigate = useNavigate()
  const [selectedRow, setSelectedRow] = useState<CorootTraceListItem | null>(null)

  const toggleSelected = (row: CorootTraceListItem) =>
    setSelectedRow((prev) => (prev && prev.spanId === row.spanId && prev.traceId === row.traceId ? null : row))

  const columns: DataColumn<CorootTraceListItem>[] = [
    {
      key: 'timestampMs',
      title: '发生时间',
      width: 136,
      render: (_, row) => (
        <Mono style={{ fontSize: FOOTNOTE, color: 'var(--cds-text-secondary)' }}>{formatTraceTimestamp(row.timestampMs)}</Mono>
      ),
    },
    {
      key: 'traceId',
      title: 'Trace ID',
      width: 176,
      render: (_, row) =>
        row.traceId ? (
          <div
            className="inline-flex min-w-0 items-center"
            onClick={(e) => {
              if (onOpenTrace) e.stopPropagation()
            }}
          >
            <MiddleEllipsisMono
              text={row.traceId}
              copyable
              style={{
                fontSize: FOOTNOTE,
                maxWidth: 132,
                color: onOpenTrace ? 'var(--cds-interact-text)' : 'var(--cds-text-secondary)',
              }}
              onClick={
                onOpenTrace
                  ? (e) => {
                      e.stopPropagation()
                      onOpenTrace(row.traceId)
                    }
                  : undefined
              }
            />
          </div>
        ) : (
          <Mono style={{ fontSize: FOOTNOTE, color: 'var(--cds-text-muted)' }}>—</Mono>
        ),
    },
    {
      key: 'flow',
      title: '主被调流向 (Caller ──▶ Target)',
      width: 230,
      ellipsis: true,
      render: (_, row) => {
        const caller = row.client || row.k8sPod || row.service || 'unknown'
        const target = row.targetService || row.service || 'unknown'
        return (
          <div className="flex min-w-0 items-center gap-1.5">
            <Mono
              title={caller}
              style={{
                fontSize: FOOTNOTE,
                color: 'var(--cds-text-primary)',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              {caller}
            </Mono>
            <ArrowRight size={11} aria-hidden="true" className="shrink-0 text-[var(--cds-text-muted)]" />
            <Mono
              title={target}
              style={{
                fontSize: FOOTNOTE,
                fontWeight: 500,
                color: 'var(--cds-interact-text)',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              {target}
            </Mono>
          </div>
        )
      },
    },
    {
      key: 'protocol',
      title: '协议',
      width: 92,
      render: (_, row) => {
        const label = (row.protocol || row.dbSystem || (row.httpMethod ? 'HTTP' : 'L7')).toUpperCase()
        return (
          <Badge size="sm" tone={protocolTone(label)}>
            {label}
          </Badge>
        )
      },
    },
    {
      key: 'status',
      title: '状态',
      width: 88,
      render: (_, row) => (
        <div className="flex items-center gap-1.5">
          <Dot kind={row.error ? 'error' : 'ready'} />
          <Mono style={{ fontSize: FOOTNOTE, color: row.error ? 'var(--cds-error)' : 'var(--cds-text-secondary)' }}>
            {row.httpStatusCode || (row.error ? 'ERR' : 'OK')}
          </Mono>
        </div>
      ),
    },
    {
      key: 'spanCount',
      title: 'Span 数',
      width: 78,
      align: 'right',
      render: (_, row) => {
        const spanCount = resolveTraceSpanCount(row)
        return (
          <Mono
            style={{
              fontSize: FOOTNOTE,
              fontWeight: spanCount > 1 ? 600 : 400,
              color: spanCount > 1 ? 'var(--cds-text-primary)' : 'var(--cds-text-secondary)',
            }}
          >
            {spanCount}
          </Mono>
        )
      },
    },
    {
      key: 'durationMs',
      title: '响应耗时',
      width: 92,
      align: 'right',
      render: (_, row) => {
        const dur = row.durationMs
        return (
          <Mono
            style={{
              fontSize: FOOTNOTE,
              fontWeight: dur >= 500 || row.error ? 600 : 400,
              color: row.error ? 'var(--cds-error)' : dur >= 500 ? 'var(--cds-warning)' : 'var(--cds-text-primary)',
            }}
          >
            {formatDurationMs(dur)}
          </Mono>
        )
      },
    },
    {
      key: 'statement',
      title: '请求 URL / SQL 语句摘要',
      minWidth: NAME_MIN_WIDTH,
      ellipsis: true,
      render: (_, row) => {
        const stmt = row.dbStatement || (row.httpMethod ? `${row.httpMethod} ${row.httpUrl || row.name}` : '') || row.name
        return (
          <div className="min-w-0 truncate" style={{ minWidth: NAME_MIN_WIDTH }}>
            <Mono title={stmt} style={{ fontSize: FOOTNOTE, color: 'var(--cds-text-primary)' }}>
              {stmt}
            </Mono>
          </div>
        )
      },
    },
    {
      key: 'inspect',
      title: '报文',
      width: 60,
      align: 'center',
      render: (_, row) => (
        // 24px 的按钮高于一行正文：放进 1lh 高的容器，上下各溢出而不撑高表格行（与 RowActions 同写法）
        <span className="inline-flex h-[1lh] items-center align-top">
          <SimpleTooltip title="查看单 Span 报文详情">
            <CdsButton
              size="xs"
              variant="ghost"
              aria-label="查看单 Span 报文详情"
              style={{ width: 'var(--cds-h-control--xs, 24px)', paddingInline: 0, verticalAlign: 'middle' }}
              icon={<Code size={14} aria-hidden="true" />}
              onClick={(e) => {
                e.stopPropagation()
                toggleSelected(row)
              }}
            />
          </SimpleTooltip>
        </span>
      ),
    },
  ]

  const initialLoading = loading && items.length === 0
  const selectedHasK8sNs = Boolean(selectedRow?.k8sNamespace && selectedRow.k8sNamespace !== '_')
  const podLogsHref = selectedRow
    ? buildPodLogsContextHref({
        namespace: selectedRow.k8sNamespace,
        app: selectedHasK8sNs && !selectedRow.k8sPod ? selectedRow.service || undefined : undefined,
        pod: selectedRow.k8sPod,
        timestampMs: selectedRow.timestampMs,
        durationMs: selectedRow.durationMs,
      })
    : null
  const canOpenSelectedTrace = Boolean(onOpenTrace && selectedRow?.traceId)

  return (
    <SplitWorkbench
      storageKey="kubea_apm_ebpf_req_split"
      defaultRightRatio={0.38}
      minLeftWidth={460}
      minRightWidth={320}
      rightOpen={Boolean(selectedRow)}
      onRightOpenChange={(open) => {
        if (!open) setSelectedRow(null)
      }}
      rightTitle={
        selectedRow
          ? `${(selectedRow.protocol || selectedRow.dbSystem || 'L7').toUpperCase()} 请求报文详情`
          : '请求详情'
      }
      leftPane={
        <ListCard>
          {initialLoading || items.length > 0 ? (
            <>
              <DataTable<CorootTraceListItem>
                rowKey={(r) => `${r.traceId}:${r.spanId}:${r.timestampMs}`}
                columns={columns}
                data={items}
                isInitialLoading={initialLoading}
                pagination={false}
                size="small"
                tableLayout="fixed"
                scroll={{ x: NAME_MIN_WIDTH + 952 }}
                onRow={(row) => ({
                  onClick: () => {
                    if (onOpenTrace && row.traceId) {
                      onOpenTrace(row.traceId)
                      return
                    }
                    toggleSelected(row)
                  },
                  className:
                    selectedRow && selectedRow.spanId === row.spanId && selectedRow.traceId === row.traceId
                      ? 'cursor-pointer bg-[var(--cds-tint-interact)]'
                      : 'cursor-pointer',
                })}
              />
              {!initialLoading && total > 0 && (
                <ApmPagerFooter
                  current={page}
                  pageSize={pageSize}
                  total={total}
                  showSizeChanger
                  pageSizeOptions={[20, 50, 100]}
                  onChange={(nextPage, nextSize) => onPageChange?.(nextPage, nextSize)}
                />
              )}
            </>
          ) : (
            <EmptyState
              variant="workload"
              title="所选条件下暂无 eBPF L7 协议请求样本"
              hint="coroot-node-agent 会自动捕获慢请求与异常协议报文，可尝试扩大时间窗口或清除过滤条件。"
            />
          )}
        </ListCard>
      }
      rightPane={
        selectedRow ? (
          <div className="flex flex-col gap-3">
            {(canOpenSelectedTrace || podLogsHref) && (
              <div className="flex flex-wrap items-center gap-2">
                {canOpenSelectedTrace && (
                  <CdsButton
                    size="sm"
                    variant="primary"
                    icon={<Network size="1em" aria-hidden="true" />}
                    onClick={() => onOpenTrace?.(selectedRow.traceId)}
                  >
                    查看完整调用链
                  </CdsButton>
                )}
                {podLogsHref && (
                  <CdsButton
                    size="sm"
                    variant={canOpenSelectedTrace ? 'tinted' : 'primary'}
                    icon={<FileSearch size="1em" aria-hidden="true" />}
                    onClick={() => navigate(podLogsHref)}
                  >
                    {selectedRow.k8sPod ? '查看该时刻 Pod 上下文日志' : '查看该时刻容器上下文日志'}
                  </CdsButton>
                )}
              </div>
            )}

            <CdsMetaGrid
              size="sm"
              columns={2}
              items={[
                {
                  key: 'traceId',
                  label: 'Trace ID',
                  mono: true,
                  copyText: selectedRow.traceId || undefined,
                  value: selectedRow.traceId ? <MiddleEllipsisMono text={selectedRow.traceId} /> : '—',
                },
                {
                  key: 'spanId',
                  label: 'Span ID',
                  mono: true,
                  copyText: selectedRow.spanId || undefined,
                  value: selectedRow.spanId ? <MiddleEllipsisMono text={selectedRow.spanId} /> : '—',
                },
                {
                  key: 'caller',
                  label: '发起方 (Caller)',
                  mono: true,
                  value: selectedRow.client || selectedRow.k8sPod || '—',
                },
                {
                  key: 'target',
                  label: '目标服务 (Target)',
                  mono: true,
                  value: selectedRow.targetService || selectedRow.service || '—',
                },
                {
                  key: 'dur',
                  label: '请求耗时',
                  mono: true,
                  value: formatDurationMs(selectedRow.durationMs),
                },
                {
                  key: 'spanCount',
                  label: 'Span 数',
                  mono: true,
                  value: String(resolveTraceSpanCount(selectedRow)),
                },
                {
                  key: 'status',
                  label: '响应状态',
                  mono: true,
                  value: selectedRow.httpStatusCode || selectedRow.statusMessage || (selectedRow.error ? 'ERROR' : 'OK'),
                },
                {
                  key: 'pod',
                  label: 'K8s 命名空间 / Pod',
                  mono: true,
                  value: selectedRow.k8sPod
                    ? `${selectedRow.k8sNamespace ? `${selectedRow.k8sNamespace}/` : ''}${selectedRow.k8sPod}`
                    : '—',
                },
                {
                  key: 'ts',
                  label: '精确时间',
                  mono: true,
                  span: 2,
                  value: new Date(selectedRow.timestampMs).toISOString(),
                },
              ]}
            />

            {(selectedRow.dbStatement || selectedRow.httpUrl || selectedRow.name) && (
              <div>
                <div className={`mb-1 ${sectionLabel}`}>完整协议载荷 (SQL / URL / Command)</div>
                <CodeBlock
                  language={selectedRow.dbStatement ? 'sql' : 'http'}
                  showLineNumbers={false}
                  maxHeight={260}
                  code={
                    selectedRow.dbStatement ||
                    (selectedRow.httpMethod
                      ? `${selectedRow.httpMethod} ${selectedRow.httpUrl || selectedRow.name}`
                      : selectedRow.name)
                  }
                />
              </div>
            )}

            {Object.keys(selectedRow.attributes ?? {}).length > 0 && (
              <div>
                <div className={`mb-1.5 ${sectionLabel}`}>采集原始属性 ({Object.keys(selectedRow.attributes).length})</div>
                <CdsMetaGrid
                  size="sm"
                  columns={1}
                  items={Object.entries(selectedRow.attributes).map(([k, v]) => ({
                    key: k,
                    label: k,
                    mono: true,
                    copyText: v,
                    value: v,
                  }))}
                />
              </div>
            )}
          </div>
        ) : null
      }
    />
  )
}
