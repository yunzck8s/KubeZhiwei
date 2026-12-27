// 服务级详情抽屉（含近 24h 发布变更核查 + 下属接口列表 + 错误请求抽样）。
// 来自 Sla.tsx 原 ServiceDrawer（原 565-757 行），antd Drawer / Tag / Table / Button 换 Sheet / Badge / DataTable / CdsButton。
import { FileSearch } from 'lucide-react'
import { useNavigate } from 'react-router-dom'
import { getMonitorInterfaces, getMonitorServiceRelease, getMonitorTrend } from '../../api/monitor'
import type { InterfaceSLOItem, ServiceSLOItem, TimeRange, TrendPoint } from '../../api/monitor'
import { CdsButton, EmptyState, Loading, Mono } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { useApi } from '../../hooks/useApi'
import { resolveReleaseBannerState, formatReleaseRecordLine } from '../slaReleaseBanner'
import { fmtAvail, fmtMs, fmtPct, fmtReq, SOURCE_LABELS } from './slaFormat'
import { EllipsisMono, LatencyMiniChart, StatGrid } from './SlaParts'
import { openRowProps } from './slaRow'
import { RequestList } from './SlaRequestList'

export function SlaServiceDrawer({
  item,
  domain,
  range,
  onClose,
  onSelectInterface,
}: {
  item: ServiceSLOItem
  domain: string
  range: TimeRange
  onClose: () => void
  onSelectInterface: (iface: InterfaceSLOItem) => void
}) {
  const navigate = useNavigate()
  const trend = useApi(
    () => getMonitorTrend(domain, '', range, item.service),
    [domain, item.service, range],
    { resetKey: `${domain}|${item.service}|${range}` },
  )
  const release = useApi(
    () => getMonitorServiceRelease(item.service, undefined, item.namespace, item.deployment),
    [item.service, item.namespace, item.deployment],
    { resetKey: `${item.service}|${item.namespace ?? ''}|${item.deployment ?? ''}` },
  )
  const subIfaces = useApi(
    () => getMonitorInterfaces(domain, range, item.service),
    [domain, item.service, range],
    { resetKey: `${domain}|${item.service}|${range}` },
  )

  const pts: TrendPoint[] = trend.data ?? []
  const rel = release.data
  const banner = resolveReleaseBannerState(rel, release.loading)
  const subRows = subIfaces.data ?? []

  const stats = [
    { label: '服务请求成功率 (2xx/3xx)', value: fmtAvail(item.availability), color: item.breach ? 'var(--cds-error)' : 'var(--cds-success)' },
    { label: '服务总错误率 (非 2xx/3xx)', value: fmtPct(item.error_rate, 3), color: item.error_rate > 0.01 ? 'var(--cds-error)' : 'var(--cds-text-primary)' },
    {
      label: '关联 K8s 工作负载',
      value: item.deployment ? `${item.namespace ? `${item.namespace}/` : ''}${item.deployment}` : '未关联 Deployment',
      color: 'var(--cds-text-primary)',
    },
    { label: '平均延迟 (Avg)', value: fmtMs(item.latency_avg), color: 'var(--cds-text-primary)' },
    { label: 'P95 线延迟', value: fmtMs(item.latency_p95), color: 'var(--cds-info)' },
    { label: 'P99 线延迟', value: fmtMs(item.latency_p99), color: 'var(--cds-warning)' },
  ]

  const columns: DataColumn<InterfaceSLOItem>[] = [
    {
      key: 'addr',
      title: '接口地址',
      minWidth: 240,
      render: (_, r) => (
        <div className="flex min-w-0 items-center gap-1.5">
          <div className="min-w-0">
            <EllipsisMono text={r.domain ? `${r.domain}${r.path}` : r.path} style={{ fontSize: 12, color: 'var(--cds-interact)', fontWeight: 600 }} />
          </div>
          {!domain && !r.domain && <span className="shrink-0" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>默认入口</span>}
        </div>
      ),
    },
    {
      key: 'availability',
      title: '成功率',
      width: 95,
      align: 'right',
      render: (_, r) => (
        <Mono style={{ fontSize: 12, fontWeight: 600, color: r.breach ? 'var(--cds-error)' : 'var(--cds-success)' }}>{fmtAvail(r.availability)}</Mono>
      ),
    },
    { key: 'latency_avg', title: '平均延迟', width: 90, align: 'right', render: (_, r) => <Mono style={{ fontSize: 12 }}>{fmtMs(r.latency_avg ?? 0)}</Mono> },
    { key: 'latency_p95', title: 'P95 线', width: 90, align: 'right', render: (_, r) => <Mono style={{ fontSize: 12, fontWeight: 600 }}>{fmtMs(r.latency_p95)}</Mono> },
    { key: 'latency_p99', title: 'P99 线', width: 90, align: 'right', render: (_, r) => <Mono style={{ fontSize: 12 }}>{fmtMs(r.latency_p99)}</Mono> },
    {
      key: 'total_requests',
      title: '请求数',
      width: 85,
      align: 'right',
      render: (_, r) => <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{fmtReq(r.total_requests)}</Mono>,
    },
  ]

  return (
    <Sheet open onOpenChange={(next) => { if (!next) onClose() }}>
      <SheetContent width={940}>
        <SheetHeader
          extra={
            <CdsButton
              size="xs"
              icon={<FileSearch size="1em" />}
              onClick={() => navigate(`/logs?tab=k8s&keyword=${encodeURIComponent(item.deployment || item.service)}`)}
            >
              前往日志查询排查
            </CdsButton>
          }
        >
          <SheetTitle style={{ fontFamily: "'JetBrains Mono', monospace", wordBreak: 'break-all' }}>{item.service}</SheetTitle>
          <SheetDescription>
            归属来源：{SOURCE_LABELS[item.source] ?? item.source} ·{' '}
            {item.entrances.length > 0 ? `覆盖 ${item.entrances.length} 个入口` : '默认入口'} · {item.interface_count} 个活跃接口
          </SheetDescription>
        </SheetHeader>
        <SheetBody>
          {/* 24h 发布变更核查横幅 */}
          <div
            style={{
              background: 'var(--cds-surface-3)',
              borderRadius: 8,
              padding: '12px 14px',
              marginBottom: 16,
              borderLeft: `3px solid ${banner.borderColor}`,
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
              <span style={{ fontSize: 12, fontWeight: 600 }}>近 {rel?.lookback_hours ?? 24} 小时发布变更核查</span>
              <Tag tone={banner.tagColor ?? 'neutral'}>{banner.tagLabel}</Tag>
            </div>
            <div style={{ fontSize: 12, color: 'var(--cds-text-secondary)', marginTop: 6 }}>{banner.bodyText}</div>
            {(rel?.records ?? []).length > 0 && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 4, marginTop: 8 }}>
                {(rel?.records ?? []).slice(0, 3).map((rec, idx) => (
                  <Mono key={idx} style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                    {formatReleaseRecordLine(rec)}
                  </Mono>
                ))}
              </div>
            )}
          </div>

          {trend.loading && !trend.data ? <Loading /> : <LatencyMiniChart pts={pts} range={range} />}

          <StatGrid stats={stats} />

          {/* 下属接口列表 */}
          <div style={{ marginBottom: 20 }}>
            <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-tertiary)', marginBottom: 8 }}>
              服务下属接口明细（点击可切换至单接口详情）
            </div>
            {subIfaces.loading && !subIfaces.data ? (
              <Loading />
            ) : subRows.length === 0 ? (
              <EmptyState title="暂无下属接口统计" />
            ) : (
              <DataTable<InterfaceSLOItem>
                rowKey={(r) => `${r.domain}|${r.path}`}
                size="small"
                tableLayout="fixed"
                scroll={{ x: 700 }}
                columns={columns}
                data={subRows}
                pagination={subRows.length > 8 ? { pageSize: 8, showSizeChanger: false } : false}
                onRow={(row) => openRowProps(() => onSelectInterface(row))}
              />
            )}
          </div>

          <RequestList key={`svc|${domain}|${item.service}|${range}`} domain={domain} path="" service={item.service} range={range} />
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}
