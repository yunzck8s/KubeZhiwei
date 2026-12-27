import { useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import type { ActiveAlert } from '../../api/alerts'
import type { EventItem, NodeDetail, VmNodeUsage } from '../../api/types'
import { BentoGrid, BentoTile } from '../../components/motion/BentoGrid'
import { Badge, Card, CardTitle, Dot, EmptyState, ErrorState, Loading, Mono, ProgressBar, SegmentedControl } from '../../components/ui'
import { age } from '../../lib/format'
import { nodeRoles, nodeStatus } from '../../lib/node'
import { NODE_TONE_DOT, ringColor, SEV_DOT } from './overviewMetrics'

type FeedTab = 'alerts' | 'events'

export interface ClusterActivityFeedProps {
  isLight: boolean
  nodeList: readonly NodeDetail[]
  topNodes: readonly NodeDetail[]
  readyCount: number
  notReadyCount: number
  nodesLoading: boolean
  nodesError: string | null
  nodeUsageOf: (n: NodeDetail) => VmNodeUsage | undefined
  nodeUsageUnavailable: boolean
  firingList: readonly ActiveAlert[]
  alertsLoading: boolean
  alertsError: string | null
  warnEvents: readonly EventItem[]
  eventsLoading: boolean
  eventsError: string | null
}

export function ClusterActivityFeed({
  isLight,
  nodeList,
  topNodes,
  readyCount,
  notReadyCount,
  nodesLoading,
  nodesError,
  nodeUsageOf,
  nodeUsageUnavailable,
  firingList,
  alertsLoading,
  alertsError,
  warnEvents,
  eventsLoading,
  eventsError,
}: ClusterActivityFeedProps) {
  const navigate = useNavigate()
  const [feedTab, setFeedTab] = useState<FeedTab>('alerts')
  const cpuColor = isLight ? '#0d9488' : '#2dd4bf'
  const memColor = isLight ? '#2563eb' : '#60a5fa'

  return (
    <BentoGrid>
      {/* Top 5 Node Load */}
      <BentoTile colSpan={8}>
        <Card className="h-full rounded-bento">
          <CardTitle
            extra={
              nodeList.length > 0 ? (
                <span
                  className={`text-footnote font-normal tabular-nums ${
                    notReadyCount > 0 ? 'text-[var(--cds-error)]' : 'text-[var(--cds-text-tertiary)]'
                  }`}
                >
                  {readyCount}/{nodeList.length} Ready · 水位 top{topNodes.length}
                </span>
              ) : undefined
            }
          >
            节点负载
          </CardTitle>
          {nodesLoading ? (
            <Loading />
          ) : nodesError ? (
            <ErrorState message={nodesError} />
          ) : (
            <div className="flex flex-col">
              {topNodes.map((n) => {
                const name = n.metadata?.name ?? ''
                const st = nodeStatus(n)
                const m = nodeUsageOf(n)
                return (
                  <button
                    type="button"
                    key={name}
                    onClick={() => navigate(`/nodes/${encodeURIComponent(name)}`)}
                    className="cds-hover-ghost flex w-full cursor-pointer items-center gap-3 rounded-cds border-0 bg-transparent px-2 py-2.5 text-left"
                  >
                    <Dot color={NODE_TONE_DOT[st.tone]} />
                    <Mono className="w-[140px] shrink-0 truncate text-body font-medium text-[var(--cds-text-primary)]">
                      {name}
                    </Mono>
                    <span className="hidden w-[78px] shrink-0 truncate text-caption text-[var(--cds-text-tertiary)] sm:inline">
                      {nodeRoles(n)}
                    </span>
                    {st.tone !== 'ready' && <Badge status={st.tone}>{st.label}</Badge>}
                    {m ? (
                      <>
                        <div className="flex flex-1 items-center gap-2">
                          <span className="w-[26px] text-caption text-[var(--cds-text-tertiary)]">CPU</span>
                          <ProgressBar pct={m.cpuPercent} color={ringColor(m.cpuPercent, cpuColor, isLight)} height={7} />
                          <span className="w-9 text-right text-footnote font-semibold text-[var(--cds-text-primary)] tabular-nums">
                            {Math.round(m.cpuPercent)}%
                          </span>
                        </div>
                        <div className="hidden flex-1 items-center gap-2 md:flex">
                          <span className="w-[26px] text-caption text-[var(--cds-text-tertiary)]">内存</span>
                          <ProgressBar pct={m.memPercent} color={ringColor(m.memPercent, memColor, isLight)} height={7} />
                          <span className="w-9 text-right text-footnote font-semibold text-[var(--cds-text-primary)] tabular-nums">
                            {Math.round(m.memPercent)}%
                          </span>
                        </div>
                      </>
                    ) : (
                      <span className="flex-1 text-right text-footnote text-[var(--cds-text-tertiary)]">
                        {nodeUsageUnavailable ? 'CPU/内存指标待提供' : '—'}
                      </span>
                    )}
                  </button>
                )
              })}
              {nodeList.length === 0 && <EmptyState title="暂无节点" />}
              {nodeList.length > topNodes.length && (
                <div className="px-2 pt-2 text-footnote text-[var(--cds-text-tertiary)]">
                  另有 {nodeList.length - topNodes.length} 个节点，
                  <Link to="/nodes" className="text-[var(--cds-interact-text)] no-underline hover:underline">
                    查看全部
                  </Link>
                </div>
              )}
            </div>
          )}
        </Card>
      </BentoTile>

      {/* Active Alerts & Warning Events Feed */}
      <BentoTile colSpan={4}>
        <Card className="flex h-full flex-col rounded-bento">
          <CardTitle
            extra={
              <SegmentedControl<FeedTab>
                size="sm"
                value={feedTab}
                onChange={setFeedTab}
                options={[
                  { value: 'alerts', label: `告警${firingList.length > 0 ? ` (${firingList.length})` : ''}` },
                  { value: 'events', label: `事件${warnEvents.length > 0 ? ` (${warnEvents.length})` : ''}` },
                ]}
              />
            }
          >
            实时动态
          </CardTitle>

          {feedTab === 'alerts' ? (
            alertsLoading ? (
              <Loading />
            ) : alertsError ? (
              <ErrorState message={alertsError} />
            ) : firingList.length === 0 ? (
              <div className="py-6 text-center">
                <div className="mx-auto mb-2.5 flex size-10 items-center justify-center rounded-full bg-[var(--cds-tint-success)] text-[18px] font-semibold text-[var(--cds-success)]">
                  ✓
                </div>
                <div className="text-body font-semibold text-[var(--cds-success)]">无 firing 告警</div>
                <div className="mt-1 text-footnote text-[var(--cds-text-tertiary)]">
                  当前所有告警规则均未触发
                </div>
              </div>
            ) : (
              <div className="-mx-1.5 flex flex-col gap-0.5">
                {firingList.slice(0, 5).map((a) => (
                  <Link
                    key={a.fingerprint}
                    to="/alerts"
                    className="cds-hover-ghost flex items-center gap-2.5 rounded-cds px-1.5 py-2 text-inherit no-underline"
                  >
                    <span
                      aria-hidden="true"
                      style={{ background: SEV_DOT[a.labels.severity] ?? 'var(--cds-text-muted)' }}
                      className="size-1.5 shrink-0 rounded-full"
                    />
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-body font-medium text-[var(--cds-text-primary)]">
                        {a.labels.alertname || '未命名告警'}
                      </div>
                      <Mono className="mt-0.5 block truncate text-caption text-[var(--cds-text-tertiary)]">
                        {[a.labels.instance, a.labels.path].filter(Boolean).join(' ') || a.labels.alert_type || '—'}
                      </Mono>
                    </div>
                    <span className="shrink-0 text-footnote text-[var(--cds-text-tertiary)] tabular-nums">
                      {age(a.starts_at)}
                    </span>
                  </Link>
                ))}
                {firingList.length > 5 && (
                  <div className="px-1.5 pt-2 text-footnote text-[var(--cds-text-tertiary)]">
                    还有 {firingList.length - 5} 条，
                    <Link to="/alerts" className="text-[var(--cds-interact-text)] no-underline hover:underline">
                      前往告警中心
                    </Link>
                  </div>
                )}
              </div>
            )
          ) : eventsLoading ? (
            <Loading />
          ) : eventsError ? (
            <ErrorState message={eventsError} />
          ) : warnEvents.length === 0 ? (
            <EmptyState title="暂无 Warning 事件" hint="最近采样窗口内未发现异常集群事件。" />
          ) : (
            <div className="-mx-1.5 flex flex-col gap-0.5">
              {warnEvents.slice(0, 5).map((ev, idx) => (
                <Link
                  key={`${ev.namespace}-${ev.object}-${ev.reason}-${idx}`}
                  to="/events"
                  className="cds-hover-ghost flex items-start gap-2.5 rounded-cds px-1.5 py-2 text-inherit no-underline"
                >
                  <span aria-hidden="true" className="mt-1.5 size-1.5 shrink-0 rounded-full bg-[var(--cds-warning)]" />
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-footnote font-medium text-[var(--cds-text-primary)]">
                      {ev.reason || 'Warning'} · {ev.object || '—'}
                    </div>
                    <div className="mt-0.5 truncate text-caption text-[var(--cds-text-tertiary)]">
                      {ev.message || '—'}
                    </div>
                  </div>
                  <span className="shrink-0 text-caption text-[var(--cds-text-tertiary)] tabular-nums">
                    {age(ev.lastTimestamp)}
                  </span>
                </Link>
              ))}
            </div>
          )}
        </Card>
      </BentoTile>
    </BentoGrid>
  )
}
