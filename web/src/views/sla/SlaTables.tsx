// 服务级别 / 接口级别 SLA 明细表。来自 Sla.tsx 原 serviceColumns / ifaceColumns 与两处 antd Table（原 1294-1470 行附近），换 DataTable。
// 列宽纪律照旧：名称与状态固定宽，中间描述列只写 minWidth 吸收富余宽度；两张表的单元格都是「主文字 + 次要信息」两行，内容高 2lh + 2px，行高固定 67 / 55（见 DESIGN 行高例外清单）。
import { useMemo } from 'react'
import type { InterfaceSLOItem, ServiceSLOItem } from '../../api/monitor'
import { Mono, ProgressBar } from '../../components/ui'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { budgetColor, fmtAvail, fmtMs, fmtPct, fmtReq, SOURCE_LABELS } from './slaFormat'
import { EllipsisMono, VerdictTag } from './SlaParts'
import { openRowProps } from './slaRow'

const PAGE_SIZE = 25

// 服务表与接口表共用的指标列（成功率 / 错误率以外的数字列在两张表里完全相同）
const latencyColumns = <T extends { latency_p95: number; latency_p99: number }>(): DataColumn<T>[] => [
  {
    key: 'latency_p95',
    title: 'P95 线',
    width: 100,
    align: 'right',
    sorter: (a, b) => a.latency_p95 - b.latency_p95,
    render: (_, s) => <Mono style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-primary)' }}>{fmtMs(s.latency_p95)}</Mono>,
  },
  {
    key: 'latency_p99',
    title: 'P99 线',
    width: 100,
    align: 'right',
    sorter: (a, b) => a.latency_p99 - b.latency_p99,
    render: (_, s) => <Mono style={{ fontSize: 12, color: 'var(--cds-warning)' }}>{fmtMs(s.latency_p99)}</Mono>,
  },
]

type Budgeted = {
  error_budget_remaining: number
  budget_consumed_errors?: number
  budget_allowed_errors?: number
  total_requests: number
  breach: boolean
}

const budgetColumn = <T extends Budgeted>(): DataColumn<T> => ({
  key: 'error_budget_remaining',
  title: '30d 错误预算剩余',
  minWidth: 190,
  sorter: (a, b) => a.error_budget_remaining - b.error_budget_remaining,
  render: (_, s) => {
    const v = s.error_budget_remaining
    return (
      <div>
        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <ProgressBar pct={Math.max(0, Math.min(100, v * 100))} color={budgetColor(v)} height={8} />
          <span className="tabular-nums" style={{ width: 44, textAlign: 'right', fontSize: 12, fontWeight: 600, color: budgetColor(v) }}>
            {(v * 100).toFixed(0)}%
          </span>
        </div>
        <div className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-muted)', marginTop: 2 }}>
          已耗 {fmtReq(s.budget_consumed_errors ?? 0)} / 配额 {fmtReq(s.budget_allowed_errors ?? 0)}
        </div>
      </div>
    )
  },
})

const tailColumns = <T extends Budgeted>(): DataColumn<T>[] => [
  {
    key: 'total_requests',
    title: '请求数',
    width: 95,
    align: 'right',
    sorter: (a, b) => a.total_requests - b.total_requests,
    render: (_, s) => <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{fmtReq(s.total_requests)}</Mono>,
  },
  { key: 'status', title: '状态', width: 88, render: (_, s) => <VerdictTag breach={s.breach} /> },
]

const availabilityColumn = <T extends { availability: number; breach: boolean }>(): DataColumn<T> => ({
  key: 'availability',
  title: '请求成功率',
  width: 115,
  align: 'right',
  sorter: (a, b) => a.availability - b.availability,
  render: (_, s) => (
    <Mono style={{ fontSize: 13, fontWeight: 600, color: s.breach ? 'var(--cds-error)' : 'var(--cds-success)' }}>{fmtAvail(s.availability)}</Mono>
  ),
})

const errorRateCell = (er: number) => (
  <Mono style={{ fontSize: 12, color: er > 0.01 ? 'var(--cds-error)' : 'var(--cds-text-tertiary)' }}>{fmtPct(er, 3)}</Mono>
)

const serviceColumns: DataColumn<ServiceSLOItem>[] = [
  {
    key: 'service',
    title: '微服务名称',
    width: 240,
    render: (_, s) => (
      <div>
        <EllipsisMono text={s.service} style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-interact)' }} />
        <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 2 }}>{SOURCE_LABELS[s.source] ?? s.source}</div>
      </div>
    ),
  },
  {
    key: 'workload',
    title: '关联 Deployment / 入口',
    minWidth: 210,
    render: (_, s) => (
      <div>
        {s.deployment ? (
          <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
            {s.namespace ? `${s.namespace}/` : ''}{s.deployment}
          </Mono>
        ) : (
          <span style={{ fontSize: 12, color: 'var(--cds-text-muted)' }}>未关联工作负载</span>
        )}
        <div className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-muted)', marginTop: 2 }}>
          {s.entrances.length > 0 ? `${s.entrances.length} 个入口` : '默认入口'} · {s.interface_count} 个接口
        </div>
      </div>
    ),
  },
  availabilityColumn<ServiceSLOItem>(),
  {
    key: 'error_rate',
    title: '错误率',
    width: 100,
    align: 'right',
    sorter: (a, b) => a.error_rate - b.error_rate,
    render: (_, s) => errorRateCell(s.error_rate),
  },
  {
    key: 'latency_avg',
    title: '平均延迟',
    width: 100,
    align: 'right',
    sorter: (a, b) => a.latency_avg - b.latency_avg,
    render: (_, s) => <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{fmtMs(s.latency_avg)}</Mono>,
  },
  ...latencyColumns<ServiceSLOItem>(),
  budgetColumn<ServiceSLOItem>(),
  ...tailColumns<ServiceSLOItem>(),
]

const SERVICE_SCROLL_X = 240 + 210 + 115 + 100 * 4 + 190 + 95 + 88

export function SlaServiceTable({
  rows,
  isInitialLoading,
  onSelect,
}: {
  rows: ServiceSLOItem[]
  isInitialLoading: boolean
  onSelect: (s: ServiceSLOItem) => void
}) {
  return (
    <DataTable<ServiceSLOItem>
      rowKey="service"
      columns={serviceColumns}
      data={rows}
      isInitialLoading={isInitialLoading}
      skeletonRows={6}
      tableLayout="fixed"
      scroll={{ x: SERVICE_SCROLL_X }}
      pagination={rows.length > PAGE_SIZE ? { pageSize: PAGE_SIZE, showSizeChanger: false } : false}
      onRow={(s) => openRowProps(() => onSelect(s))}
    />
  )
}

/** showDomain：跨入口汇总时，接口路径下面多一行所属域名 */
const ifaceColumns = (showDomain: boolean): DataColumn<InterfaceSLOItem>[] => [
  {
    key: 'path',
    title: '接口路径',
    width: 260,
    render: (_, s) => (
      <div>
        <EllipsisMono
          text={s.path}
          title={s.domain ? `${s.domain}${s.path}` : s.path}
          style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-interact)' }}
        />
        {showDomain && (
          <Mono style={{ display: 'block', fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 2 }}>{s.domain || '默认入口'}</Mono>
        )}
      </div>
    ),
  },
  {
    key: 'service',
    title: '所属服务',
    minWidth: 150,
    render: (_, s) =>
      s.service ? (
        <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{s.service}</Mono>
      ) : (
        <span style={{ fontSize: 12, color: 'var(--cds-text-muted)' }}>-</span>
      ),
  },
  availabilityColumn<InterfaceSLOItem>(),
  {
    key: 'error_rate',
    title: '错误率',
    width: 100,
    align: 'right',
    sorter: (a, b) => (a.error_rate ?? 1 - a.availability) - (b.error_rate ?? 1 - b.availability),
    render: (_, s) => errorRateCell(s.error_rate ?? Math.max(0, 1 - s.availability)),
  },
  {
    key: 'latency_avg',
    title: '平均延迟',
    width: 100,
    align: 'right',
    sorter: (a, b) => (a.latency_avg ?? 0) - (b.latency_avg ?? 0),
    render: (_, s) => <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{fmtMs(s.latency_avg ?? 0)}</Mono>,
  },
  ...latencyColumns<InterfaceSLOItem>(),
  budgetColumn<InterfaceSLOItem>(),
  ...tailColumns<InterfaceSLOItem>(),
]

const IFACE_SCROLL_X = 260 + 150 + 115 + 100 * 4 + 190 + 95 + 88

export function SlaInterfaceTable({
  rows,
  isInitialLoading,
  showDomain,
  onSelect,
}: {
  rows: InterfaceSLOItem[]
  isInitialLoading: boolean
  showDomain: boolean
  onSelect: (s: InterfaceSLOItem) => void
}) {
  const columns = useMemo(() => ifaceColumns(showDomain), [showDomain])
  return (
    <DataTable<InterfaceSLOItem>
      rowKey={(r) => `${r.domain ?? ''}|${r.path}`}
      columns={columns}
      data={rows}
      isInitialLoading={isInitialLoading}
      skeletonRows={6}
      tableLayout="fixed"
      scroll={{ x: IFACE_SCROLL_X }}
      pagination={rows.length > PAGE_SIZE ? { pageSize: PAGE_SIZE, showSizeChanger: false } : false}
      onRow={(s) => openRowProps(() => onSelect(s))}
    />
  )
}
