import { useMemo } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import type { EChartsOption } from 'echarts'
import { EChart } from '../../components/EChart'
import { BentoGrid, BentoInset, BentoTile } from '../../components/motion/BentoGrid'
import { Card, CardTitle, EmptyState, ErrorState, Loading, Mono, ProgressBar, RollingNumber, SegmentedControl, SkeletonSweep } from '../../components/ui'
import { pct } from '../../lib/format'
import { fmtNsCpu, fmtNsMem, QOS_ORDER } from './overviewMetrics'
import type { NsSortKey, QosClass } from './overviewMetrics'

export interface PhaseSegment {
  key: string
  label: string
  value: number
  color: string
}

export interface NsBarItem {
  name: string
  pods: number
  activePods: number
  cpuMilli: number
  memBytes: number
  color: string
}

export interface WorkloadRow {
  label: string
  to: string
  color: string
  count: number
  ready: number
  total: number
}

export interface InventoryCell {
  label: string
  value: string
  to: string
}

export interface PodNamespaceInsightsProps {
  isLight: boolean
  podsLoading: boolean
  podsError: string | null
  podTotal: number
  phaseSegs: readonly PhaseSegment[]
  legendSegs: readonly PhaseSegment[]
  qosCounts: Record<QosClass, number>
  totalRestarts: number
  restartingPods: number
  unboundedPods: number
  nsSort: NsSortKey
  onNsSortChange: (v: NsSortKey) => void
  nsBars: readonly NsBarItem[]
  nsTotalCount: number
  totalNsCpuMilli: number
  totalNsMemBytes: number
  onDrillNamespace: (ns: string) => void
  wlLoaded: boolean
  wlError: string | null
  wlRows: readonly WorkloadRow[]
  wlReady: number
  wlTotal: number
  wlControllerTotal: number
  wlColor: string
  countsLoading: boolean
  inventoryCells: readonly InventoryCell[]
}

export function PodNamespaceInsights({
  isLight,
  podsLoading,
  podsError,
  podTotal,
  phaseSegs,
  legendSegs,
  qosCounts,
  totalRestarts,
  restartingPods,
  unboundedPods,
  nsSort,
  onNsSortChange,
  nsBars,
  nsTotalCount,
  totalNsCpuMilli,
  totalNsMemBytes,
  onDrillNamespace,
  wlLoaded,
  wlError,
  wlRows,
  wlReady,
  wlTotal,
  wlControllerTotal,
  wlColor,
  countsLoading,
  inventoryCells,
}: PodNamespaceInsightsProps) {
  const navigate = useNavigate()

  const qosMeta: Record<QosClass, { label: string; color: string }> = useMemo(
    () => ({
      Guaranteed: { label: 'Guaranteed', color: isLight ? '#15803d' : '#3fb950' },
      Burstable: { label: 'Burstable', color: isLight ? '#2563eb' : '#60a5fa' },
      BestEffort: { label: 'BestEffort', color: isLight ? '#b45309' : '#e39e36' },
    }),
    [isLight],
  )

  const donutOption = useMemo<EChartsOption>(
    () => ({
      series: [
        {
          type: 'pie',
          radius: ['56%', '79%'],
          center: ['50%', '50%'],
          label: { show: false },
          labelLine: { show: false },
          data: (phaseSegs.length
            ? phaseSegs
            : [{ label: '无', value: 1, color: isLight ? 'rgba(20,20,19,0.08)' : 'rgba(255,255,255,0.08)' }]
          ).map((s) => ({
            name: s.label,
            value: s.value,
            itemStyle: { color: s.color },
          })),
        },
      ],
    }),
    [isLight, phaseSegs],
  )

  return (
    <BentoGrid>
      {/* Pod Health & QoS */}
      <BentoTile colSpan={4}>
        <Card className="flex h-full flex-col justify-between rounded-bento">
          <CardTitle
            extra={
              <Link to="/workloads/pods" className="text-footnote font-medium text-[var(--cds-interact-text)] no-underline hover:underline">
                Pods →
              </Link>
            }
          >
            Pod 健康与 QoS 诊断
          </CardTitle>
          {podsLoading ? (
            <Loading />
          ) : podsError ? (
            <ErrorState message={podsError} />
          ) : (
            <div className="flex flex-1 flex-col justify-between gap-3">
              <div className="flex items-center gap-2">
                <div className="relative w-[132px] shrink-0">
                  <EChart option={donutOption} height={132} />
                  <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center">
                    <RollingNumber value={podTotal} className="text-[22px] font-semibold tracking-[-0.03em]" />
                    <span className="text-caption font-normal text-[var(--cds-text-tertiary)]">Pods 总计</span>
                  </div>
                </div>
                <div className="flex min-w-0 flex-1 flex-col gap-1.5">
                  {legendSegs.map((p) => (
                    <div
                      key={p.key}
                      className={`flex items-center gap-2 ${p.value === 0 ? 'opacity-55' : 'opacity-100'}`}
                    >
                      <span
                        aria-hidden="true"
                        style={{ background: p.color }}
                        className="size-[7px] shrink-0 rounded-[2px]"
                      />
                      <span className="flex-1 truncate text-footnote text-[var(--cds-text-secondary)]">
                        {p.label}
                      </span>
                      <Mono className="text-footnote font-semibold text-[var(--cds-text-primary)]">{p.value}</Mono>
                    </div>
                  ))}
                </div>
              </div>

              <BentoInset className="flex flex-col gap-2.5 px-3 py-2.5">
                <div>
                  <div className="mb-1 flex items-center justify-between">
                    <span className="text-footnote font-medium text-[var(--cds-text-secondary)]">QoS 等级分布</span>
                    <Mono className="text-caption text-[var(--cds-text-tertiary)]">
                      Guaranteed {pct(qosCounts.Guaranteed, podTotal)}%
                    </Mono>
                  </div>
                  <div className="flex h-1.5 gap-0.5 overflow-hidden rounded-full bg-[var(--cds-alpha-2)]">
                    {QOS_ORDER.map((q) => {
                      const cnt = qosCounts[q]
                      if (cnt <= 0) return null
                      return (
                        <div
                          key={q}
                          title={`${qosMeta[q].label}: ${cnt} Pods (${pct(cnt, podTotal)}%)`}
                          style={{ flex: cnt, background: qosMeta[q].color }}
                          className="min-w-[6px] rounded-full"
                        />
                      )
                    })}
                  </div>
                  <div className="mt-1.5 flex flex-wrap items-center justify-between gap-1.5 text-caption text-[var(--cds-text-tertiary)] tabular-nums">
                    {QOS_ORDER.map((q) => (
                      <span key={q} className="inline-flex items-center gap-1">
                        <span
                          aria-hidden="true"
                          style={{ background: qosMeta[q].color }}
                          className="size-1.5 rounded-full"
                        />
                        <span>{qosMeta[q].label}</span>
                        <Mono className="font-semibold text-[var(--cds-text-primary)]">{qosCounts[q]}</Mono>
                      </span>
                    ))}
                  </div>
                </div>

                <div className="grid grid-cols-2 gap-2 border-t border-[var(--cds-border-subtle)] pt-2">
                  <button
                    type="button"
                    onClick={() => navigate('/workloads/pods')}
                    title="点击查看工作负载 Pods"
                    className="cursor-pointer border-0 bg-transparent p-0 text-left"
                  >
                    <div className="text-caption text-[var(--cds-text-tertiary)]">累计容器重启</div>
                    <div className="mt-0.5 flex items-baseline gap-1.5">
                      <Mono
                        className={`text-prose font-semibold ${
                          totalRestarts > 0 ? 'text-[var(--cds-warning)]' : 'text-[var(--cds-text-primary)]'
                        }`}
                      >
                        {totalRestarts} 次
                      </Mono>
                      {restartingPods > 0 && (
                        <span className="text-caption text-[var(--cds-text-tertiary)] tabular-nums">
                          ({restartingPods} Pod)
                        </span>
                      )}
                    </div>
                  </button>
                  <button
                    type="button"
                    onClick={() => navigate('/workloads/pods')}
                    title="点击查看工作负载 Pods"
                    className="cursor-pointer border-0 bg-transparent p-0 text-left"
                  >
                    <div className="text-caption text-[var(--cds-text-tertiary)]">未设 Limit 风险</div>
                    <div className="mt-0.5 flex items-baseline gap-1.5">
                      <Mono
                        className={`text-prose font-semibold ${
                          unboundedPods > 0 ? 'text-[var(--cds-warning)]' : 'text-[var(--cds-success)]'
                        }`}
                      >
                        {unboundedPods} Pods
                      </Mono>
                      <span className="text-caption text-[var(--cds-text-tertiary)]">
                        {unboundedPods > 0 ? '待收敛' : '已齐备'}
                      </span>
                    </div>
                  </button>
                </div>
              </BentoInset>
            </div>
          )}
        </Card>
      </BentoTile>

      {/* Namespace Distribution */}
      <BentoTile colSpan={4}>
        <Card className="flex h-full flex-col justify-between rounded-bento">
          <CardTitle
            extra={
              <SegmentedControl<NsSortKey>
                size="sm"
                value={nsSort}
                onChange={onNsSortChange}
                options={[
                  { value: 'pods', label: 'Pod 数' },
                  { value: 'cpu', label: 'CPU' },
                  { value: 'memory', label: '内存' },
                ]}
              />
            }
          >
            命名空间资源分布
          </CardTitle>
          {podsLoading ? (
            <Loading />
          ) : podsError ? (
            <ErrorState message={podsError} />
          ) : nsBars.length === 0 ? (
            <EmptyState title="暂无 Pod 数据" />
          ) : (
            <div className="flex flex-1 flex-col justify-between gap-2.5">
              <div className="flex flex-col gap-1.5">
                {nsBars.map((n) => {
                  const barPct =
                    nsSort === 'cpu'
                      ? pct(n.cpuMilli, totalNsCpuMilli || 1)
                      : nsSort === 'memory'
                        ? pct(n.memBytes, totalNsMemBytes || 1)
                        : pct(n.pods, podTotal || 1)
                  return (
                    <button
                      type="button"
                      key={n.name}
                      onClick={() => onDrillNamespace(n.name)}
                      title={`点击下钻到命名空间 ${n.name} 的 Pods 列表`}
                      className="cds-hover-ghost -mx-1.5 cursor-pointer rounded-cds-sm border-0 bg-transparent px-1.5 py-1 text-left"
                    >
                      <div className="mb-1 flex items-center justify-between gap-2.5">
                        <div className="flex min-w-0 flex-1 items-center gap-2">
                          <span
                            aria-hidden="true"
                            style={{ background: n.color }}
                            className="size-[7px] shrink-0 rounded-[2px]"
                          />
                          <Mono title={n.name} className="truncate text-footnote font-medium text-[var(--cds-text-primary)]">
                            {n.name}
                          </Mono>
                        </div>
                        <Mono className="shrink-0 whitespace-nowrap text-right text-caption text-[var(--cds-text-tertiary)]">
                          <span className={nsSort === 'pods' ? 'font-semibold text-[var(--cds-text-primary)]' : ''}>
                            {n.pods}p
                          </span>
                          {' · '}
                          <span className={nsSort === 'cpu' ? 'font-semibold text-[var(--cds-text-primary)]' : ''}>
                            {fmtNsCpu(n.cpuMilli)}
                          </span>
                          {' · '}
                          <span className={nsSort === 'memory' ? 'font-semibold text-[var(--cds-text-primary)]' : ''}>
                            {fmtNsMem(n.memBytes)}
                          </span>
                        </Mono>
                      </div>
                      <ProgressBar pct={barPct} color={n.color} height={5} />
                    </button>
                  )
                })}
              </div>

              <BentoInset className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-caption text-[var(--cds-text-tertiary)]">
                <span>
                  活跃命名空间 <Mono className="font-semibold text-[var(--cds-text-primary)]">{nsTotalCount}</Mono> 个
                  {nsTotalCount > nsBars.length ? ` · Top ${nsBars.length}` : ''}
                </span>
                <Mono className="text-[var(--cds-text-secondary)]">
                  {fmtNsCpu(totalNsCpuMilli)} · {fmtNsMem(totalNsMemBytes)}
                </Mono>
              </BentoInset>
            </div>
          )}
        </Card>
      </BentoTile>

      {/* Workloads & Inventory */}
      <BentoTile colSpan={4}>
        <Card className="flex h-full flex-col justify-between rounded-bento">
          <CardTitle
            extra={
              wlLoaded ? (
                <span style={{ color: wlColor }} className="text-footnote font-medium tabular-nums">
                  副本就绪 {wlReady}/{wlTotal}
                </span>
              ) : undefined
            }
          >
            工作负载与资源清点
          </CardTitle>
          {!wlLoaded && !wlError ? (
            <Loading />
          ) : !wlLoaded && wlError ? (
            <ErrorState message={wlError} />
          ) : (
            <div className="flex flex-1 flex-col justify-between gap-3">
              {wlControllerTotal === 0 && wlTotal === 0 ? (
                <EmptyState title="暂无工作负载" />
              ) : (
                <div className="flex flex-col gap-1.5">
                  {wlRows.map((r) => {
                    const hasReplicas = r.total > 0
                    const allReady = hasReplicas && r.ready >= r.total
                    const p = !hasReplicas ? 0 : allReady ? 100 : Math.min(99, pct(r.ready, r.total))
                    const rc = !hasReplicas
                      ? 'var(--cds-text-tertiary)'
                      : allReady
                        ? 'var(--cds-success)'
                        : p >= 60
                          ? r.color
                          : 'var(--cds-warning)'
                    return (
                      <button
                        type="button"
                        key={r.label}
                        onClick={() => navigate(r.to)}
                        className="cds-hover-ghost -mx-2 cursor-pointer rounded-cds border-0 bg-transparent px-2 py-1.5 text-left"
                      >
                        <div className="mb-1 flex items-center justify-between gap-2">
                          <span className="inline-flex items-center gap-1.5">
                            <span
                              aria-hidden="true"
                              style={{ background: r.color }}
                              className="size-1.5 shrink-0 rounded-[2px]"
                            />
                            <span className="text-body font-medium text-[var(--cds-text-primary)]">{r.label}</span>
                            <Mono className="text-caption text-[var(--cds-text-tertiary)]">({r.count})</Mono>
                          </span>
                          <span className="inline-flex items-center gap-2 tabular-nums">
                            <Mono className="text-footnote font-medium text-[var(--cds-text-secondary)]">
                              {r.ready}/{r.total}
                            </Mono>
                            <span style={{ color: rc }} className="w-9 text-right text-footnote font-semibold">
                              {hasReplicas ? `${p}%` : '—'}
                            </span>
                          </span>
                        </div>
                        <ProgressBar pct={p} color={hasReplicas ? rc : undefined} height={6} />
                      </button>
                    )
                  })}
                </div>
              )}

              <div className="grid grid-cols-2 gap-2">
                {inventoryCells.map((cell) => (
                  <button
                    type="button"
                    key={cell.label}
                    onClick={() => navigate(cell.to)}
                    className="cds-hover-ghost flex cursor-pointer flex-col gap-0.5 rounded-[10px] border-0 bg-[var(--cds-surface-3)] px-2.5 py-2 text-left"
                  >
                    <div className="flex w-full items-center justify-between text-caption font-medium text-[var(--cds-text-tertiary)]">
                      <span className="truncate">{cell.label}</span>
                      <span className="opacity-70">›</span>
                    </div>
                    <Mono className="text-prose font-semibold leading-tight text-[var(--cds-text-primary)]">
                      {countsLoading ? (
                        <SkeletonSweep width={44} height={14} radius={4} className="mt-0.5" />
                      ) : (
                        cell.value
                      )}
                    </Mono>
                  </button>
                ))}
              </div>
            </div>
          )}
        </Card>
      </BentoTile>
    </BentoGrid>
  )
}
