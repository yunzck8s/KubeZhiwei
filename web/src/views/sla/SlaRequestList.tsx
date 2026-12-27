// 单请求明细（服务 / 接口详情抽屉共用）。来自 Sla.tsx 原 RequestList 与 reqColumns（原 721-902 行），Table 换 DataTable。
import { useState } from 'react'
import { getMonitorRequests } from '../../api/monitor'
import type { RequestLogItem, TimeRange } from '../../api/monitor'
import { EmptyState, ErrorState, Loading, Mono, SegmentedControl } from '../../components/ui'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useApi } from '../../hooks/useApi'
import { fmtBytes, fmtDur, fmtReq, fmtReqTime, isSuccessStatus } from './slaFormat'

const REQ_PAGE_SIZE = 20

const muted = (text: string) => <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{text}</Mono>

const reqColumns: DataColumn<RequestLogItem>[] = [
  { key: 'timestamp', title: '时间', width: 108, render: (_, r) => muted(fmtReqTime(r.timestamp)) },
  { key: 'method', title: '方法', width: 64, render: (_, r) => <Mono style={{ fontSize: 12, fontWeight: 600 }}>{r.method}</Mono> },
  {
    key: 'status',
    title: '状态',
    width: 60,
    render: (_, r) => (
      <Mono style={{ fontSize: 12, fontWeight: 600, color: isSuccessStatus(r.status) ? 'var(--cds-success)' : r.status >= 500 ? 'var(--cds-error)' : 'var(--cds-warning)' }}>
        {r.status}
      </Mono>
    ),
  },
  {
    key: 'path',
    title: '路径',
    minWidth: 160,
    render: (_, r) => {
      const fullPath = r.query ? `${r.path}?${r.query}` : r.path
      return (
        <SimpleTooltip title={fullPath}>
          <span className="block truncate">
            <Mono style={{ fontSize: 12, fontWeight: 500 }}>{fullPath}</Mono>
          </span>
        </SimpleTooltip>
      )
    },
  },
  { key: 'response_time', title: '响应时间', width: 84, align: 'right', render: (_, r) => muted(fmtDur(r.response_time)) },
  { key: 'upstream_time', title: '上游时间', width: 84, align: 'right', render: (_, r) => muted(fmtDur(r.upstream_time)) },
  { key: 'request_length', title: '请求体', width: 76, align: 'right', render: (_, r) => muted(fmtBytes(r.request_length)) },
  { key: 'response_length', title: '响应体', width: 76, align: 'right', render: (_, r) => muted(fmtBytes(r.response_length)) },
  { key: 'client_ip', title: '客户端 IP', width: 112, render: (_, r) => muted(r.client_ip) },
]

export function RequestList({
  domain,
  path,
  service,
  range,
}: {
  domain: string
  path: string
  service?: string
  range: TimeRange
}) {
  const [errorsOnly, setErrorsOnly] = useState(false)
  const [page, setPage] = useState(1)
  const resp = useApi(
    () => getMonitorRequests(domain, path, range, errorsOnly, page, REQ_PAGE_SIZE, service),
    [domain, path, service, range, errorsOnly, page],
    { resetKey: `${domain}|${path}|${service ?? ''}|${range}|${errorsOnly}` },
  )
  const total = resp.data?.total ?? 0
  const items = resp.data?.items ?? []
  return (
    <div>
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 10 }}>
        <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-tertiary)' }}>
          单请求明细（已排除 WebSocket）
          {!resp.loading && !resp.error && (
            <span className="tabular-nums" style={{ color: 'var(--cds-text-muted)', fontWeight: 400 }}> · 共 {fmtReq(total)} 条</span>
          )}
        </span>
        <SegmentedControl<'all' | 'err'>
          size="sm"
          options={[
            { value: 'all', label: '全部请求' },
            { value: 'err', label: '只看异常 (非 2xx/3xx)' },
          ]}
          value={errorsOnly ? 'err' : 'all'}
          onChange={(id) => {
            setErrorsOnly(id === 'err')
            setPage(1)
          }}
        />
      </div>
      {resp.loading && !resp.data ? (
        <Loading />
      ) : resp.error ? (
        <ErrorState message={resp.error} />
      ) : items.length === 0 ? (
        <EmptyState title={errorsOnly ? '窗口内无非 2xx/3xx 异常请求' : '窗口内无请求记录'} />
      ) : (
        <DataTable<RequestLogItem>
          size="small"
          tableLayout="fixed"
          scroll={{ x: 840 }}
          columns={reqColumns}
          data={items}
          pagination={{ current: page, pageSize: REQ_PAGE_SIZE, total, showSizeChanger: false }}
          onChange={(c) => setPage(c.pagination.current)}
        />
      )}
    </div>
  )
}
