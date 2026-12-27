import { useMemo, useState } from 'react'
import { Crosshair, Eye, Search } from 'lucide-react'
import type {
  NginxAnalyticsSortBy,
  NginxAnalyticsURIs,
  NginxAnalyticsUriMode,
  NginxSampleLog,
  UriRankItem,
} from '../../api/nginxAnalytics'
import {
  CdsButton,
  Card,
  CardTitle,
  CdsMetaGrid,
  CodeBlock,
  EmptyState,
  ErrorState,
  Mono,
  SegmentedControl,
  SkeletonBlock,
} from '../../components/ui'
import type { CdsMetaItem } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Input } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import {
  NGINX_SORT_OPTIONS,
  formatBytes,
  formatCompactCount,
  formatLatencySec,
  formatPct,
  formatQps,
  formatSampleTimestamp,
  resolveStatusSemanticColor,
  toLogDomainBadge,
} from './nginxAnalyticsModel'

export interface UrisSectionProps {
  data: NginxAnalyticsURIs | null
  loading: boolean
  error: string | null
  groupBy: NginxAnalyticsUriMode
  sortBy: NginxAnalyticsSortBy
  activePath: string
  activeUriMode: NginxAnalyticsUriMode
  onRetry: () => void
  onChangeGroupBy: (next: NginxAnalyticsUriMode) => void
  onChangeSortBy: (next: NginxAnalyticsSortBy) => void
  onSelectUriDrilldown: (uri: string, mode: NginxAnalyticsUriMode) => void
  onSelectDomainDrilldown: (domainFilter: string) => void
  onSelectClientIpDrilldown: (ip: string) => void
  onSelectServerIpDrilldown: (ip: string) => void
}

interface SampleRowWithKey extends NginxSampleLog {
  __key: string
}

const sumWidth = (cols: readonly { width?: number }[]) => cols.reduce((s, c) => s + (c.width ?? 0), 0)

export function UrisSection({
  data,
  loading,
  error,
  groupBy,
  sortBy,
  activePath,
  activeUriMode,
  onRetry,
  onChangeGroupBy,
  onChangeSortBy,
  onSelectUriDrilldown,
  onSelectDomainDrilldown,
  onSelectClientIpDrilldown,
  onSelectServerIpDrilldown,
}: UrisSectionProps) {
  const [uriSearch, setUriSearch] = useState('')
  const [inspectSample, setInspectSample] = useState<NginxSampleLog | null>(null)

  const filteredItems = useMemo(() => {
    const raw = data?.items ?? []
    const q = uriSearch.trim().toLowerCase()
    if (!q) return raw
    return raw.filter((item) => item.uri.toLowerCase().includes(q))
  }, [data?.items, uriSearch])

  const sampleRows = useMemo<SampleRowWithKey[]>(
    () =>
      (data?.slowOrErrorSamples ?? []).map((item, idx) => ({
        ...item,
        __key: `${item.timestamp}-${item.clientIp}-${item.path}-${idx}`,
      })),
    [data?.slowOrErrorSamples],
  )

  const uriColumns = useMemo<DataColumn<UriRankItem>[]>(
    () => [
      {
        title: groupBy === 'top_path' ? '聚合接口前缀 (top_path)' : '接口路径 (path)',
        key: 'uri',
        fixed: 'left',
        width: 280,
        render: (_, row) => {
          const isSelected = activePath === row.uri && activeUriMode === groupBy
          return (
            <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
              <Mono
                title={row.uri}
                className="font-medium"
                style={{
                  fontSize: 12,
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                }}
              >
                {row.uri || '/'}
              </Mono>
              {isSelected && (
                <Tag tone="warning" size="sm" className="shrink-0">
                  当前下钻
                </Tag>
              )}
            </div>
          )
        },
      },
      {
        title: 'PV',
        key: 'pv',
        align: 'right',
        width: 96,
        render: (_, row) => <span className="tabular-nums font-medium">{formatCompactCount(row.pv)}</span>,
      },
      {
        title: 'UV',
        key: 'uv',
        align: 'right',
        width: 86,
        render: (_, row) => <span className="tabular-nums">{formatCompactCount(row.uv)}</span>,
      },
      {
        title: 'QPS',
        key: 'qps',
        align: 'right',
        width: 86,
        render: (_, row) => <span className="tabular-nums">{formatQps(row.qps)}</span>,
      },
      {
        title: 'Avg 耗时',
        key: 'avgLatencySec',
        align: 'right',
        width: 96,
        render: (_, row) => <span className="tabular-nums">{formatLatencySec(row.avgLatencySec)}</span>,
      },
      {
        title: 'P50',
        key: 'p50LatencySec',
        align: 'right',
        width: 88,
        render: (_, row) => <span className="tabular-nums" style={{ color: 'var(--cds-text-secondary)' }}>{formatLatencySec(row.p50LatencySec)}</span>,
      },
      {
        title: 'P95 耗时',
        key: 'p95LatencySec',
        align: 'right',
        width: 98,
        render: (_, row) => (
          <span
            className="tabular-nums font-semibold"
            style={{
              color: row.p95LatencySec >= 1 ? 'var(--cds-error)' : row.p95LatencySec >= 0.5 ? 'var(--cds-warning)' : undefined,
            }}
          >
            {formatLatencySec(row.p95LatencySec)}
          </span>
        ),
      },
      {
        title: 'P99 耗时',
        key: 'p99LatencySec',
        align: 'right',
        width: 98,
        render: (_, row) => (
          <span
            className="tabular-nums"
            style={{
              color: row.p99LatencySec >= 1 ? 'var(--cds-error)' : row.p99LatencySec >= 0.5 ? 'var(--cds-warning)' : 'var(--cds-text-secondary)',
            }}
          >
            {formatLatencySec(row.p99LatencySec)}
          </span>
        ),
      },
      {
        title: 'Max 峰值',
        key: 'maxLatencySec',
        align: 'right',
        width: 96,
        render: (_, row) => <span className="tabular-nums">{formatLatencySec(row.maxLatencySec)}</span>,
      },
      {
        title: '平均响应',
        key: 'avgRespBytes',
        align: 'right',
        width: 102,
        render: (_, row) => <span className="tabular-nums">{formatBytes(row.avgRespBytes)}</span>,
      },
      {
        title: '响应总流量',
        key: 'totalRespBytes',
        align: 'right',
        width: 112,
        render: (_, row) => <span className="tabular-nums">{formatBytes(row.totalRespBytes)}</span>,
      },
      {
        title: '>500ms 慢',
        key: 'slowCount500ms',
        align: 'right',
        width: 96,
        render: (_, row) => (
          <span
            className="tabular-nums"
            style={{ color: row.slowCount500ms > 0 ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)' }}
          >
            {formatCompactCount(row.slowCount500ms)}
          </span>
        ),
      },
      {
        title: '4xx',
        key: 'count4xx',
        align: 'right',
        width: 78,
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
        width: 78,
        render: (_, row) => (
          <span className="tabular-nums" style={{ color: row.count5xx > 0 ? 'var(--cds-error)' : 'var(--cds-text-tertiary)' }}>
            {formatCompactCount(row.count5xx)}
          </span>
        ),
      },
      {
        title: '5xx 率',
        key: 'error5xxPct',
        align: 'right',
        width: 88,
        render: (_, row) => (
          <span
            className={row.error5xxPct > 0 ? 'tabular-nums font-semibold' : 'tabular-nums'}
            style={{
              color: row.error5xxPct >= 1 ? 'var(--cds-error)' : row.error5xxPct > 0 ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)',
            }}
          >
            {formatPct(row.error5xxPct, 2)}
          </span>
        ),
      },
      {
        title: '总错误率',
        key: 'errorRatePct',
        align: 'right',
        width: 92,
        render: (_, row) => (
          <span className="tabular-nums" style={{ color: row.errorRatePct >= 5 ? 'var(--cds-warning)' : 'var(--cds-text-secondary)' }}>
            {formatPct(row.errorRatePct, 2)}
          </span>
        ),
      },
      {
        title: '下钻',
        key: 'action',
        align: 'right',
        width: 86,
        render: (_, row) => {
          const isSelected = activePath === row.uri && activeUriMode === groupBy
          return (
            // xs 按钮（24px）高于一行正文：放进 1lh 高的容器，上下各溢出 2px 而不撑高表格行
            <span className="inline-flex h-[1lh] items-center align-top">
              <CdsButton
                size="xs"
                variant={isSelected ? 'primary' : 'ghost'}
                icon={<Crosshair size="1em" aria-hidden="true" />}
                aria-label={`下钻接口 ${row.uri}`}
                onClick={(e) => {
                  e.stopPropagation()
                  onSelectUriDrilldown(isSelected ? '' : row.uri, groupBy)
                }}
              />
            </span>
          )
        },
      },
    ],
    [groupBy, activePath, activeUriMode, onSelectUriDrilldown],
  )

  const sampleColumns = useMemo<DataColumn<SampleRowWithKey>[]>(
    () => [
      {
        title: '时间',
        key: 'timestamp',
        width: 146,
        render: (_, row) => (
          <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
            {formatSampleTimestamp(row.timestamp)}
          </Mono>
        ),
      },
      {
        title: '状态',
        key: 'status',
        width: 78,
        render: (_, row) => (
          <span
            className="tabular-nums font-semibold"
            style={{ color: resolveStatusSemanticColor(row.status) }}
          >
            {row.status}
          </span>
        ),
      },
      {
        title: '方法',
        key: 'method',
        width: 74,
        render: (_, row) => <Mono style={{ fontSize: 11 }}>{row.method || 'GET'}</Mono>,
      },
      {
        title: '访问域名',
        key: 'domain',
        width: 180,
        render: (_, row) => {
          const badge = toLogDomainBadge(row.domain)
          return (
            <span
              title={badge.text}
              className="block truncate"
              style={{
                fontSize: 12,
                color: badge.isEmpty ? 'var(--cds-text-tertiary)' : 'var(--cds-text-primary)',
                fontStyle: badge.isEmpty ? 'italic' : 'normal',
              }}
            >
              {badge.text}
            </span>
          )
        },
      },
      {
        title: '接口路径',
        key: 'path',
        width: 260,
        render: (_, row) => {
          const full = row.query ? `${row.path}?${row.query}` : row.path
          return (
            <Mono title={full} className="block truncate" style={{ fontSize: 12 }}>
              {full}
            </Mono>
          )
        },
      },
      {
        title: '总耗时',
        key: 'responseTimeSec',
        align: 'right',
        width: 98,
        render: (_, row) => (
          <span
            className="tabular-nums font-semibold"
            style={{
              color: row.responseTimeSec >= 1 ? 'var(--cds-error)' : row.responseTimeSec >= 0.5 ? 'var(--cds-warning)' : undefined,
            }}
          >
            {formatLatencySec(row.responseTimeSec)}
          </span>
        ),
      },
      {
        title: '上游耗时',
        key: 'upstreamTimeSec',
        align: 'right',
        width: 98,
        render: (_, row) => <span className="tabular-nums">{formatLatencySec(row.upstreamTimeSec)}</span>,
      },
      {
        title: 'Upstream 实例',
        key: 'upstreamHost',
        width: 168,
        render: (_, row) => (
          <Mono className="block truncate" style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
            {row.upstreamHost || '(本地直响)'}
          </Mono>
        ),
      },
      {
        title: '响应大小',
        key: 'responseBytes',
        align: 'right',
        width: 98,
        render: (_, row) => <span className="tabular-nums">{formatBytes(row.responseBytes)}</span>,
      },
      {
        title: '访客 IP',
        key: 'clientIp',
        width: 138,
        render: (_, row) => <Mono style={{ fontSize: 12 }}>{row.clientIp || '—'}</Mono>,
      },
      {
        title: '地域',
        key: 'region',
        width: 110,
        render: (_, row) => (
          <span className="block truncate" style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{row.region || '—'}</span>
        ),
      },
      {
        title: '详情',
        key: 'inspect',
        align: 'right',
        width: 72,
        render: (_, row) => (
          <span className="inline-flex h-[1lh] items-center align-top">
            <CdsButton
              size="xs"
              variant="ghost"
              aria-label="查看请求样本详情"
              icon={<Eye size="1em" aria-hidden="true" />}
              onClick={(e) => {
                e.stopPropagation()
                setInspectSample(row)
              }}
            />
          </span>
        ),
      },
    ],
    [],
  )

  const drawerMetaItems = useMemo<CdsMetaItem[]>(() => {
    if (!inspectSample) return []
    const domainBadge = toLogDomainBadge(inspectSample.domain)
    return [
      {
        key: 'time',
        label: '请求发生时间',
        value: formatSampleTimestamp(inspectSample.timestamp),
        mono: true,
      },
      {
        key: 'status',
        label: 'HTTP 状态码与方法',
        value: (
          <span className="font-semibold" style={{ color: resolveStatusSemanticColor(inspectSample.status) }}>
            {inspectSample.method || 'GET'} · HTTP {inspectSample.status}
          </span>
        ),
        mono: true,
      },
      {
        key: 'domain',
        label: '访问域名 (domain)',
        value: domainBadge.text,
        copyText: inspectSample.domain || undefined,
        mono: true,
      },
      {
        key: 'serverIp',
        label: '接入网关节点 (server_ip)',
        value: inspectSample.serverIp || '—',
        copyText: inspectSample.serverIp || undefined,
        mono: true,
      },
      {
        key: 'latency',
        label: '总响应耗时 / 上游耗时',
        value: `${formatLatencySec(inspectSample.responseTimeSec)} / 上游 ${formatLatencySec(inspectSample.upstreamTimeSec)}`,
        mono: true,
      },
      {
        key: 'upstream',
        label: '后端上游实例 (upstreamhost)',
        value: inspectSample.upstreamHost || '(本地直响)',
        copyText: inspectSample.upstreamHost || undefined,
        mono: true,
      },
      {
        key: 'clientIp',
        label: '访客客户端 IP 与地域',
        value: `${inspectSample.clientIp || '—'}${inspectSample.region ? ` (${inspectSample.region})` : ''}`,
        copyText: inspectSample.clientIp || undefined,
        mono: true,
      },
      {
        key: 'bytes',
        label: '响应体大小',
        value: formatBytes(inspectSample.responseBytes),
        mono: true,
      },
    ]
  }, [inspectSample])

  if (error && !data) {
    return <ErrorState message={error} retry={onRetry} />
  }

  if (loading && !data) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
        <Card style={{ height: 320 }}>
          <SkeletonBlock rows={6} />
        </Card>
        <Card style={{ height: 260 }}>
          <SkeletonBlock rows={5} />
        </Card>
      </div>
    )
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
      {/* 单次聚合接口全景表 */}
      <Card>
        <CardTitle
          extra={
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
              <Input
                allowClear
                size="sm"
                aria-label="表内过滤 URI"
                prefix={<Search size={14} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />}
                placeholder="表内过滤 URI…"
                value={uriSearch}
                onValueChange={setUriSearch}
                onClear={() => setUriSearch('')}
                className="w-[196px]"
              />
              <SegmentedControl<NginxAnalyticsUriMode>
                size="sm"
                value={groupBy}
                onChange={onChangeGroupBy}
                options={[
                  { value: 'path', label: '完整路径 (path)' },
                  { value: 'top_path', label: '聚合路径 (top_path)' },
                ]}
              />
              <div className="w-[168px]">
                <Select<NginxAnalyticsSortBy>
                  size="sm"
                  aria-label="排序方式"
                  value={sortBy}
                  onValueChange={(v) => {
                    if (v !== null) onChangeSortBy(v)
                  }}
                  options={NGINX_SORT_OPTIONS}
                  popupMatchWidth={false}
                />
              </div>
            </div>
          }
        >
          接口全景聚合排行 ({filteredItems.length})
        </CardTitle>

        {filteredItems.length === 0 ? (
          <EmptyState variant="logs" title="当前筛选条件下暂无接口排行数据" />
        ) : (
          <DataTable<UriRankItem>
            rowKey="uri"
            size="small"
            tableLayout="fixed"
            scroll={{ x: sumWidth(uriColumns) }}
            columns={uriColumns}
            data={filteredItems}
            pagination={filteredItems.length > 25 ? { pageSize: 25, showSizeChanger: false } : false}
            onRow={(record) => ({
              style: { cursor: 'pointer' },
              onClick: () => {
                const isSelected = activePath === record.uri && activeUriMode === groupBy
                onSelectUriDrilldown(isSelected ? '' : record.uri, groupBy)
              },
            })}
          />
        )}
      </Card>

      {/* 最近 50 条慢请求 (>=500ms) 或异常状态 (>=400) 抽样明细 */}
      <Card>
        <CardTitle
          extra={
            <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
              最近 {sampleRows.length} 条慢请求 (&gt;=500ms) 或 HTTP &gt;=400 样本 · 点击行检视完整报文元数据
            </span>
          }
        >
          慢请求与异常状态实时样本抽样
        </CardTitle>

        {sampleRows.length === 0 ? (
          <EmptyState variant="logs" title="当前区间未捕获到 >=500ms 慢请求或 HTTP >=400 错误样本" />
        ) : (
          <DataTable<SampleRowWithKey>
            rowKey="__key"
            size="small"
            tableLayout="fixed"
            scroll={{ x: sumWidth(sampleColumns) }}
            columns={sampleColumns}
            data={sampleRows}
            pagination={sampleRows.length > 20 ? { pageSize: 20, showSizeChanger: false } : false}
            onRow={(record) => ({
              style: { cursor: 'pointer' },
              onClick: () => setInspectSample(record),
            })}
          />
        )}
      </Card>

      {/* 异常请求完整元数据检视抽屉 */}
      <Sheet open={Boolean(inspectSample)} onOpenChange={(open) => { if (!open) setInspectSample(null) }}>
        <SheetContent width={620}>
          <SheetHeader
            extra={
              inspectSample && (
                <div style={{ display: 'flex', flexWrap: 'wrap', justifyContent: 'flex-end', gap: 6 }}>
                  {inspectSample.path && (
                    <CdsButton
                      size="xs"
                      onClick={() => {
                        onSelectUriDrilldown(inspectSample.path, 'path')
                        setInspectSample(null)
                      }}
                    >
                      下钻此接口
                    </CdsButton>
                  )}
                  {inspectSample.clientIp && (
                    <CdsButton
                      size="xs"
                      onClick={() => {
                        onSelectClientIpDrilldown(inspectSample.clientIp)
                        setInspectSample(null)
                      }}
                    >
                      下钻此访客 IP
                    </CdsButton>
                  )}
                  <CdsButton
                    size="xs"
                    onClick={() => {
                      const badge = toLogDomainBadge(inspectSample.domain)
                      onSelectDomainDrilldown(badge.filterValue)
                      setInspectSample(null)
                    }}
                  >
                    下钻此域名
                  </CdsButton>
                  {inspectSample.serverIp && (
                    <CdsButton
                      size="xs"
                      onClick={() => {
                        onSelectServerIpDrilldown(inspectSample.serverIp)
                        setInspectSample(null)
                      }}
                    >
                      下钻此网关
                    </CdsButton>
                  )}
                </div>
              )
            }
          >
            <SheetTitle>异常 / 慢请求原始日志检视</SheetTitle>
          </SheetHeader>
          <SheetBody>
            {inspectSample && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
                <CdsMetaGrid items={drawerMetaItems} columns={2} />

                <div>
                  <div
                    style={{
                      fontSize: 12,
                      fontWeight: 600,
                      color: 'var(--cds-text-secondary)',
                      marginBottom: 6,
                    }}
                  >
                    请求路径与查询串 (Path & Query)
                  </div>
                  <CodeBlock
                    code={
                      inspectSample.query
                        ? `${inspectSample.method || 'GET'} ${inspectSample.path}?${inspectSample.query}`
                        : `${inspectSample.method || 'GET'} ${inspectSample.path}`
                    }
                    language="http"
                    showLineNumbers={false}
                    maxHeight={140}
                  />
                </div>

                <div>
                  <div
                    style={{
                      fontSize: 12,
                      fontWeight: 600,
                      color: 'var(--cds-text-secondary)',
                      marginBottom: 6,
                    }}
                  >
                    客户端 User-Agent
                  </div>
                  <CodeBlock
                    code={inspectSample.userAgent || '(未携带 User-Agent)'}
                    language="text"
                    showLineNumbers={false}
                    maxHeight={120}
                  />
                </div>
              </div>
            )}
          </SheetBody>
        </SheetContent>
      </Sheet>
    </div>
  )
}
