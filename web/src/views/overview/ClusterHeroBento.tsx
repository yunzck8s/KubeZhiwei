import { Link } from 'react-router-dom'
import { Activity, ArrowUpRight, Box, Server, ShieldAlert, Sparkles } from 'lucide-react'
import { ActivityRibbon } from '../../components/motion/ActivityRibbon'
import type { ActivityRibbonPoint } from '../../components/motion/ActivityRibbon'
import { SpotlightCard } from '../../components/motion/SpotlightCard'
import { Dot, Mono, RollingNumber, SkeletonSweep } from '../../components/ui'
import type { HealthLevel } from '../../lib/health'
import { clockNow } from '../../lib/format'
import { HEALTH_DOT } from './overviewMetrics'

export interface ClusterHeroBentoProps {
  routes: ReadonlySet<string>
  clusterName: string
  k8sVersion?: string | null
  versionLoading: boolean
  nodeTotal: number
  readyNodes: number
  namespaceCount?: number
  healthLevel: HealthLevel
  healthLabel: string
  healthReason?: string
  readinessScore?: number
  cpuSparkline: readonly ActivityRibbonPoint[]
  latestCpu?: number
  latestMem?: number
  vmLoading: boolean
  vmUnavailable: boolean
  customizerSlot?: React.ReactNode
}

const QUICK_LINKS = [
  { label: '节点管理', to: '/nodes', icon: Server },
  { label: 'Pods', to: '/workloads/pods', icon: Box },
  { label: '告警中心', to: '/alerts', icon: ShieldAlert },
  { label: '知微台', to: '/ai-assistant', icon: Sparkles },
] as const

export function ClusterHeroBento({
  routes,
  clusterName,
  k8sVersion,
  versionLoading,
  nodeTotal,
  readyNodes,
  namespaceCount,
  healthLevel,
  healthLabel,
  healthReason,
  readinessScore,
  cpuSparkline,
  latestCpu,
  latestMem,
  vmLoading,
  vmUnavailable,
  customizerSlot,
}: ClusterHeroBentoProps) {
  const toneClass =
    healthLevel === 'bad'
      ? 'text-[var(--cds-error)]'
      : healthLevel === 'warn'
        ? 'text-[var(--cds-warning)]'
        : 'text-[var(--cds-success)]'

  return (
    <SpotlightCard className="h-full p-5">
      <div className="flex h-full flex-col justify-between gap-5">
        {/* Top identity & status line */}
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-2.5 text-footnote text-[var(--cds-text-tertiary)]">
            <span className="inline-flex items-center gap-2 rounded-full bg-[var(--cds-surface-3)] px-2.5 py-1 text-caption font-medium text-[var(--cds-text-primary)]">
              <Dot color={HEALTH_DOT[healthLevel]} pulse={healthLevel !== 'good'} />
              <span>集群健康 · {healthLabel}</span>
            </span>
            <Mono className="text-footnote font-medium text-[var(--cds-text-secondary)]">
              {clusterName}
            </Mono>
            <span aria-hidden="true" className="text-[var(--cds-border-strong)]">
              /
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span>K8s</span>
              {k8sVersion ? (
                <Mono className="text-footnote text-[var(--cds-text-secondary)]">{k8sVersion}</Mono>
              ) : versionLoading ? (
                <SkeletonSweep width={52} height={12} radius={4} className="inline-block" />
              ) : (
                <span>—</span>
              )}
            </span>
          </div>
          <div className="flex items-center gap-2">
            <span className="font-mono text-caption text-[var(--cds-text-muted)] tabular-nums">
              更新于 {clockNow()}
            </span>
            {customizerSlot}
          </div>
        </div>

        {/* Center score + scrubbable CPU ribbon */}
        <div className="grid grid-cols-1 items-end gap-5 lg:grid-cols-12">
          <div className="lg:col-span-5">
            <div className="text-caption font-medium text-[var(--cds-text-muted)]">
              节点就绪指数
            </div>
            <div className="mt-1 flex items-baseline gap-2">
              <span
                className={`font-display-strong text-hero tracking-[-0.035em] tabular-nums ${toneClass}`}
              >
                {readinessScore == null ? '—' : <RollingNumber value={readinessScore} />}
              </span>
              {readinessScore != null && (
                <>
                  <span className="font-mono text-heading text-[var(--cds-text-tertiary)]">%</span>
                  <span className="ml-1 font-mono text-footnote text-[var(--cds-text-secondary)] tabular-nums">
                    {readyNodes}/{nodeTotal} Ready
                  </span>
                </>
              )}
            </div>
            <p className="mt-1.5 m-0 text-footnote text-[var(--cds-text-tertiary)]">
              {healthReason ?? '各项核心指标运行平稳'} ·{' '}
              <span className="tabular-nums">{namespaceCount ?? '—'} 命名空间</span>
            </p>
          </div>

          <div className="rounded-[10px] bg-[var(--cds-surface-3)] px-3.5 pb-2.5 pt-3 lg:col-span-7">
            <div className="mb-2 flex items-center justify-between gap-2 text-caption">
              <span className="inline-flex items-center gap-1.5 font-medium text-[var(--cds-text-secondary)]">
                <Activity size={12} className="text-[var(--cds-interact-text)]" aria-hidden="true" />
                集群 CPU 实时脉搏
              </span>
              <div className="flex items-center gap-3 font-mono tabular-nums text-[var(--cds-text-tertiary)]">
                <span>
                  CPU <strong className="font-semibold text-[var(--cds-text-primary)]">{latestCpu ?? '—'}%</strong>
                </span>
                <span>
                  内存 <strong className="font-semibold text-[var(--cds-text-primary)]">{latestMem ?? '—'}%</strong>
                </span>
              </div>
            </div>
            {vmLoading ? (
              <SkeletonSweep width="100%" height={42} radius={6} />
            ) : vmUnavailable ? (
              <div className="flex h-[42px] items-center justify-center rounded-cds-sm bg-[var(--cds-surface-2)] text-caption text-[var(--cds-text-muted)]">
                VictoriaMetrics 采样暂不可用
              </div>
            ) : (
              <ActivityRibbon
                data={cpuSparkline}
                height={42}
                unit="%"
                color="var(--cds-interact)"
                ariaLabel="集群 CPU 使用率最近采样趋势"
              />
            )}
          </div>
        </div>

        {/* Bottom quick-action strip */}
        <div className="flex flex-wrap items-center gap-2 border-t border-[var(--cds-border-subtle)] pt-3.5">
          {QUICK_LINKS.filter((item) => routes.has(item.to)).map((item) => {
            const Icon = item.icon
            return (
              <Link
                key={item.to}
                to={item.to}
                className="inline-flex h-7 items-center gap-1.5 rounded-[10px] bg-[var(--cds-surface-3)] px-2.5 text-footnote font-medium text-[var(--cds-text-secondary)] no-underline transition-colors duration-150 ease-[var(--ease-out)] hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)]"
              >
                <Icon size={13} className="text-[var(--cds-text-tertiary)]" aria-hidden="true" />
                <span>{item.label}</span>
                <ArrowUpRight size={12} className="opacity-60" aria-hidden="true" />
              </Link>
            )
          })}
        </div>
      </div>
    </SpotlightCard>
  )
}
