import { useMemo, useState } from 'react'
import { Crosshair, Search } from 'lucide-react'
import type { EChartsOption } from 'echarts'
import type {
  ClientRankItem,
  DimensionItem,
  NginxAnalyticsClients,
} from '../../api/nginxAnalytics'
import { EChart } from '../../components/EChart'
import {
  CdsButton,
  Card,
  CardTitle,
  EmptyState,
  ErrorState,
  Mono,
  SkeletonBlock,
} from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Input } from '../../components/ui/input'
import {
  NGINX_SERIES_PALETTE,
  formatBytes,
  formatCompactCount,
  formatLatencySec,
  formatPct,
  formatQps,
  isDrillableDimensionValue,
} from './nginxAnalyticsModel'

export interface ClientsSectionProps {
  data: NginxAnalyticsClients | null
  loading: boolean
  error: string | null
  activeClientIp: string
  onRetry: () => void
  onSelectClientIp: (ip: string) => void
}

function DimensionRankList({
  items,
  barColor,
  maxItems = 10,
}: {
  items: DimensionItem[]
  barColor: string
  maxItems?: number
}) {
  if (items.length === 0) {
    return <EmptyState variant="logs" title="暂无分布数据" />
  }
  const sliced = items.slice(0, maxItems)
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
      {sliced.map((item, idx) => {
        const pct = Math.min(100, Math.max(0, item.ratioPct || 0))
        return (
          <div key={`${item.name}-${idx}`} style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 8,
                fontSize: 12,
              }}
            >
              <span
                title={item.name}
                style={{
                  color: 'var(--cds-text-primary)',
                  fontWeight: 500,
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                  minWidth: 0,
                  flex: 1,
                }}
              >
                <span
                  className="tabular-nums"
                  style={{ color: 'var(--cds-text-tertiary)', marginRight: 6, fontSize: 11 }}
                >
                  #{idx + 1}
                </span>
                {item.name || '(未知)'}
              </span>
              <span className="tabular-nums" style={{ flexShrink: 0, color: 'var(--cds-text-secondary)' }}>
                <span style={{ fontWeight: 600, color: 'var(--cds-text-primary)' }}>
                  {formatPct(item.ratioPct, 1)}
                </span>
                <span style={{ color: 'var(--cds-text-tertiary)', marginLeft: 6 }}>
                  ({formatCompactCount(item.count)})
                </span>
              </span>
            </div>
            <div
              style={{
                height: 7,
                borderRadius: 999,
                background: 'var(--cds-alpha-2)',
                overflow: 'hidden',
              }}
            >
              <div
                style={{
                  width: `${pct}%`,
                  height: '100%',
                  borderRadius: 999,
                  background: barColor,
                }}
              />
            </div>
          </div>
        )
      })}
    </div>
  )
}

function DimensionDonutCard({
  title,
  items,
}: {
  title: string
  items: DimensionItem[]
}) {
  const option = useMemo<EChartsOption>(() => {
    if (items.length === 0) return {}
    return {
      tooltip: {
        trigger: 'item',
        formatter: '{b}: {c} ({d}%)',
      },
      series: [
        {
          type: 'pie',
          radius: ['46%', '74%'],
          center: ['50%', '50%'],
          label: { show: false },
          data: items.slice(0, 8).map((item, idx) => ({
            name: item.name || '(未知)',
            value: item.count,
            itemStyle: { color: NGINX_SERIES_PALETTE[idx % NGINX_SERIES_PALETTE.length] },
          })),
        },
      ],
    }
  }, [items])

  return (
    <Card>
      <CardTitle>{title}</CardTitle>
      {items.length === 0 ? (
        <EmptyState variant="logs" title="暂无终端画像数据" />
      ) : (
        <div
          style={{
            display: 'grid',
            gridTemplateColumns: '140px 1fr',
            alignItems: 'center',
            gap: 12,
          }}
        >
          <EChart option={option} height={156} />
          <div style={{ display: 'flex', flexDirection: 'column', gap: 6, minWidth: 0 }}>
            {items.slice(0, 6).map((item, idx) => (
              <div
                key={`${item.name}-${idx}`}
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'space-between',
                  gap: 8,
                  fontSize: 12,
                }}
              >
                <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
                  <span
                    style={{
                      width: 8,
                      height: 8,
                      borderRadius: 999,
                      background: NGINX_SERIES_PALETTE[idx % NGINX_SERIES_PALETTE.length],
                      flexShrink: 0,
                    }}
                  />
                  <span
                    title={item.name}
                    style={{
                      color: 'var(--cds-text-primary)',
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                      whiteSpace: 'nowrap',
                    }}
                  >
                    {item.name || '(未知)'}
                  </span>
                </div>
                <span className="tabular-nums" style={{ flexShrink: 0, fontWeight: 600 }}>
                  {formatPct(item.ratioPct, 1)}
                </span>
              </div>
            ))}
          </div>
        </div>
      )}
    </Card>
  )
}

export function ClientsSection({
  data,
  loading,
  error,
  activeClientIp,
  onRetry,
  onSelectClientIp,
}: ClientsSectionProps) {
  const [ipFilter, setIpFilter] = useState('')

  const filteredClients = useMemo(() => {
    const raw = data?.clients ?? []
    const q = ipFilter.trim().toLowerCase()
    if (!q) return raw
    return raw.filter(
      (c) =>
        c.clientIp.toLowerCase().includes(q) ||
        (c.region ?? '').toLowerCase().includes(q) ||
        (c.city ?? '').toLowerCase().includes(q),
    )
  }, [data?.clients, ipFilter])

  const clientColumns = useMemo<DataColumn<ClientRankItem>[]>(
    () => [
      {
        title: '访客客户端 IP (client_ip)',
        key: 'clientIp',
        width: 210,
        render: (_, row) => {
          const isSelected = activeClientIp === row.clientIp
          return (
            <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
              <Mono className="font-semibold" style={{ fontSize: 12 }}>{row.clientIp}</Mono>
              {isSelected && (
                <Tag tone="warning" size="sm">
                  当前下钻
                </Tag>
              )}
            </div>
          )
        },
      },
      {
        title: '归属省 / 市',
        key: 'geo',
        width: 170,
        render: (_, row) => {
          const geo = [row.region, row.city]
            .filter((s) => s && s !== '(未知)')
            .join(' · ')
          return (
            <span className="block truncate" style={{ fontSize: 12, color: geo ? 'var(--cds-text-secondary)' : 'var(--cds-text-tertiary)' }}>
              {geo || '(内网 / 未知)'}
            </span>
          )
        },
      },
      {
        title: '请求量 (PV)',
        key: 'pv',
        align: 'right',
        width: 110,
        render: (_, row) => <span className="tabular-nums font-medium">{formatCompactCount(row.pv)}</span>,
      },
      {
        title: '均值 QPS',
        key: 'qps',
        align: 'right',
        width: 96,
        render: (_, row) => <span className="tabular-nums">{formatQps(row.qps)}</span>,
      },
      {
        title: '入站请求流量',
        key: 'totalReqBytes',
        align: 'right',
        width: 118,
        render: (_, row) => <span className="tabular-nums">{formatBytes(row.totalReqBytes)}</span>,
      },
      {
        title: '出站响应流量',
        key: 'totalRespBytes',
        align: 'right',
        width: 118,
        render: (_, row) => <span className="tabular-nums">{formatBytes(row.totalRespBytes)}</span>,
      },
      {
        title: '平均响应耗时',
        key: 'avgLatencySec',
        align: 'right',
        width: 116,
        render: (_, row) => <span className="tabular-nums">{formatLatencySec(row.avgLatencySec)}</span>,
      },
      {
        title: '4xx',
        key: 'count4xx',
        align: 'right',
        width: 82,
        render: (_, row) => (
          <span className="tabular-nums" style={{ color: row.count4xx > 0 ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)' }}>
            {formatCompactCount(row.count4xx)}
          </span>
        ),
      },
      {
        title: '5xx',
        key: 'count5xx',
        align: 'right',
        width: 82,
        render: (_, row) => (
          <span className="tabular-nums" style={{ color: row.count5xx > 0 ? 'var(--cds-error)' : 'var(--cds-text-tertiary)' }}>
            {formatCompactCount(row.count5xx)}
          </span>
        ),
      },
      {
        title: '错误率',
        key: 'errorRatePct',
        align: 'right',
        width: 96,
        render: (_, row) => (
          <span
            className={row.errorRatePct > 0 ? 'tabular-nums font-semibold' : 'tabular-nums'}
            style={{
              color: row.errorRatePct >= 5 ? 'var(--cds-error)' : row.errorRatePct > 0 ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)',
            }}
          >
            {formatPct(row.errorRatePct, 2)}
          </span>
        ),
      },
      {
        title: '下钻',
        key: 'action',
        align: 'right',
        width: 90,
        render: (_, row) => {
          if (!isDrillableDimensionValue(row.clientIp)) {
            return <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>—</span>
          }
          const isSelected = activeClientIp === row.clientIp
          return (
            // xs 按钮（24px）高于一行正文：放进 1lh 高的容器，上下各溢出 2px 而不撑高表格行
            <span className="inline-flex h-[1lh] items-center align-top">
              <CdsButton
                size="xs"
                variant={isSelected ? 'primary' : 'ghost'}
                icon={<Crosshair size="1em" aria-hidden="true" />}
                aria-label={`下钻访客 IP ${row.clientIp}`}
                onClick={(e) => {
                  e.stopPropagation()
                  onSelectClientIp(isSelected ? '' : row.clientIp)
                }}
              />
            </span>
          )
        },
      },
    ],
    [activeClientIp, onSelectClientIp],
  )
  if (error && !data) {
    return <ErrorState message={error} retry={onRetry} />
  }

  if (loading && !data) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
        <Card style={{ height: 300 }}>
          <SkeletonBlock rows={6} />
        </Card>
        <Card style={{ height: 240 }}>
          <SkeletonBlock rows={5} />
        </Card>
      </div>
    )
  }

  const regions = data?.regions ?? []
  const cities = data?.cities ?? []
  const referers = data?.referers ?? []
  const browsers = data?.browsers ?? []
  const osList = data?.osList ?? []
  const devices = data?.devices ?? []

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
      {/* Top 客户端 IP 排行表 */}
      <Card>
        <CardTitle
          extra={
            <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
              <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                点击行可按指定访客 IP 下钻全盘数据
              </span>
              <Input
                allowClear
                size="sm"
                aria-label="过滤 IP 或归属地"
                prefix={<Search size={14} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />}
                placeholder="过滤 IP 或归属地…"
                value={ipFilter}
                onValueChange={setIpFilter}
                onClear={() => setIpFilter('')}
                className="w-[196px]"
              />
            </div>
          }
        >
          Top 访客客户端 IP 排行 ({filteredClients.length})
        </CardTitle>

        {filteredClients.length === 0 ? (
          <EmptyState variant="logs" title="当前筛选区间暂无客户端 IP 排行" />
        ) : (
          <DataTable<ClientRankItem>
            rowKey="clientIp"
            size="small"
            tableLayout="fixed"
            scroll={{ x: clientColumns.reduce((s, c) => s + (c.width ?? 0), 0) }}
            columns={clientColumns}
            data={filteredClients}
            pagination={filteredClients.length > 20 ? { pageSize: 20, showSizeChanger: false } : false}
            onRow={(record) => {
              const drillable = isDrillableDimensionValue(record.clientIp)
              return {
                style: drillable ? { cursor: 'pointer' } : undefined,
                onClick: drillable
                  ? () =>
                      onSelectClientIp(
                        activeClientIp === record.clientIp ? '' : record.clientIp,
                      )
                  : undefined,
              }
            }}
          />
        )}
      </Card>

      {/* 省 / 市双维度地域流量分布（替代内网离线白屏 GeoMap） + Top Referer */}
      <div
        style={{
          display: 'grid',
          gridTemplateColumns: 'repeat(auto-fit, minmax(min(100%, 340px), 1fr))',
          gap: 14,
        }}
      >
        <Card>
          <CardTitle
            extra={
              <span style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                client_region
              </span>
            }
          >
            来源省份 / 地区 Top 分布
          </CardTitle>
          <DimensionRankList items={regions} barColor="var(--cds-interact)" maxItems={10} />
        </Card>

        <Card>
          <CardTitle
            extra={
              <span style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                client_city
              </span>
            }
          >
            来源城市 Top 分布
          </CardTitle>
          <DimensionRankList items={cities} barColor="var(--cds-info)" maxItems={10} />
        </Card>

        <Card>
          <CardTitle
            extra={
              <span style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                空值归一为 (直接访问)
              </span>
            }
          >
            Top 来源 Referer
          </CardTitle>
          <DimensionRankList items={referers} barColor="var(--cds-success)" maxItems={10} />
        </Card>
      </div>

      {/* 终端 UA 三维画像（浏览器 / 操作系统 / 设备品牌） */}
      <div
        style={{
          display: 'grid',
          gridTemplateColumns: 'repeat(auto-fit, minmax(min(100%, 340px), 1fr))',
          gap: 14,
        }}
      >
        <DimensionDonutCard title="浏览器分布 (Browser)" items={browsers} />
        <DimensionDonutCard title="操作系统分布 (OS)" items={osList} />
        <DimensionDonutCard title="终端设备品牌 (Device)" items={devices} />
      </div>
    </div>
  )
}
