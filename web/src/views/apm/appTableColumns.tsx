import { AppWindow, Boxes, FileSearch, Flame, Waypoints } from 'lucide-react'
import type { CorootApplicationItem, ServiceTierHint } from '../../api/coroot'
import { ACTION_WIDTH, NAME_MIN_WIDTH, RowActions } from '../../components/list'
import type { RowAction } from '../../components/list'
import { CopyButton, Dot, MiddleEllipsisMono, Mono } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import type { DataColumn } from '../../components/ui/data-table-model'
import { buildWorkloadLogsHref, resolveApplicationTier } from './apmModel'
import { formatCategoryLabel } from './apmApplicationsRows'
import { corootStatusDotKind } from './apmStatus'
import { MetricValueCell } from './MetricValueCell'
import { TechIconBadge } from './TechIconBadge'

type BadgeTone = 'neutral' | 'info' | 'interact' | 'warning'

// antd Tag color → Badge tone（手册 §3.3：blue→info、cyan→interact、purple→neutral、gold→warning）
const TIER_META: Record<ServiceTierHint, { label: string; tone: BadgeTone }> = {
  ingress: { label: '入口网关', tone: 'info' },
  application: { label: '业务应用', tone: 'neutral' },
  datastore: { label: '数据存储', tone: 'interact' },
  messaging: { label: '消息队列', tone: 'neutral' },
  external: { label: '外部依赖', tone: 'warning' },
  infra: { label: '基础设施', tone: 'neutral' },
}

/** 名称列之外 10 列的宽度合计 + 操作列，供表格 scroll.x 求和（名称列只给 minWidth）。 */
export const APP_TABLE_MIN_WIDTH = NAME_MIN_WIDTH + 92 + 106 + 104 + 108 + 116 + 100 + 108 + 104 + 106 + 98 + ACTION_WIDTH

export interface AppColumnsContext {
  cluster: string
  timePreset: string
  openAppDetail: (item: CorootApplicationItem, reportTab?: string) => void
  navigate: (to: string) => void
}

export function buildAppColumns({ cluster, timePreset, openAppDetail, navigate }: AppColumnsContext): DataColumn<CorootApplicationItem>[] {
  return [
    {
      key: 'name',
      title: '应用与工作负载',
      minWidth: NAME_MIN_WIDTH,
      render: (_, app) => (
        <div
          className="cds-copy-trigger cursor-pointer items-center gap-2.5"
          onClick={() => openAppDetail(app)}
          style={{ minWidth: NAME_MIN_WIDTH, display: 'flex' }}
        >
          <TechIconBadge
            icon={app.techType.icon}
            techName={app.techType.name}
            name={app.name}
            kind={app.kind}
            external={app.external}
            size={26}
          />
          <div className="min-w-0 flex-1">
            <div className="flex min-w-0 items-center gap-1.5">
              <Dot kind={corootStatusDotKind(app.status)} pulse={app.status === 'critical'} />
              <MiddleEllipsisMono
                text={app.name}
                style={{ fontSize: 'var(--cds-font-size-body)', fontWeight: 'var(--cds-wght-semibold)', color: 'var(--cds-text-primary)' }}
              />
              <CopyButton text={app.name} iconOnly revealOnHover size="xxs" />
              {app.needsIntegration && (
                <Badge tone="info" size="sm">
                  待接入遥测
                </Badge>
              )}
            </div>
            <div className="mt-0.5 line-clamp-1 text-caption text-[var(--cds-text-tertiary)]">
              {[
                app.namespace || (app.external ? '外部网络' : '宿主机 / 集群级'),
                app.kind,
                app.techType.name || formatCategoryLabel(app.category),
              ]
                .filter(Boolean)
                .join(' · ')}
              {app.primaryEndpoint ? (
                <>
                  {' · '}
                  <Mono style={{ fontSize: 'var(--cds-font-size-caption)', color: 'var(--cds-text-secondary)' }}>{app.primaryEndpoint}</Mono>
                </>
              ) : null}
            </div>
          </div>
        </div>
      ),
    },
    {
      key: 'tier',
      title: '分层',
      width: 92,
      align: 'center',
      render: (_, app) => {
        const meta = TIER_META[resolveApplicationTier(app)]
        return (
          <Badge tone={meta.tone} size="sm">
            {meta.label}
          </Badge>
        )
      },
    },
    {
      key: 'instances',
      title: '实例 / 重启',
      width: 106,
      align: 'right',
      render: (_, app) => (
        <MetricValueCell
          cell={app.metrics.instances}
          secondaryCell={
            app.metrics.restarts.value && app.metrics.restarts.value !== '0'
              ? { ...app.metrics.restarts, value: `重启 ${app.metrics.restarts.value}` }
              : undefined
          }
          tooltip="点击查看 Instances 实例与重启巡检"
          onClick={() => openAppDetail(app, 'Instances')}
        />
      ),
    },
    {
      key: 'errors',
      title: '错误率',
      width: 104,
      align: 'right',
      render: (_, app) => (
        <MetricValueCell cell={app.metrics.errors} tooltip="点击查看 SLO 可用性与异常巡检" onClick={() => openAppDetail(app, 'SLO')} />
      ),
    },
    {
      key: 'latency',
      title: 'P95 延迟',
      width: 108,
      align: 'right',
      render: (_, app) => (
        <MetricValueCell cell={app.metrics.latency} tooltip="点击查看 SLO 响应延迟分布" onClick={() => openAppDetail(app, 'SLO')} />
      ),
    },
    {
      key: 'upstreams',
      title: '下游依赖健康',
      width: 116,
      align: 'right',
      render: (_, app) => {
        const hasCounts = app.upstream_count !== undefined || app.downstream_count !== undefined
        const upCnt = app.upstream_count ?? 0
        const downCnt = app.downstream_count ?? 0
        return (
          <MetricValueCell
            cell={app.metrics.upstreams}
            secondaryCell={hasCounts ? { value: `↑${upCnt} / ↓${downCnt}`, status: 'unknown', chart: [] } : undefined}
            tooltip={
              hasCounts
                ? `下游被调依赖健康（↑上游调用方 ${upCnt} · ↓下游被调依赖 ${downCnt}），点击查看详情`
                : '点击查看下游依赖健康与调用拓扑'
            }
            onClick={() => openAppDetail(app, 'SLO')}
          />
        )
      },
    },
    {
      key: 'cpu',
      title: 'CPU',
      width: 100,
      align: 'right',
      render: (_, app) => (
        <MetricValueCell cell={app.metrics.cpu} tooltip="点击查看 CPU 使用与限流 (Throttling) 报告" onClick={() => openAppDetail(app, 'CPU')} />
      ),
    },
    {
      key: 'memory',
      title: '内存',
      width: 108,
      align: 'right',
      render: (_, app) => (
        <MetricValueCell cell={app.metrics.memory} tooltip="点击查看内存水位与 OOM 审计报告" onClick={() => openAppDetail(app, 'Memory')} />
      ),
    },
    {
      key: 'storage',
      title: '存储 / I/O',
      width: 104,
      align: 'right',
      render: (_, app) => (
        <MetricValueCell
          cell={app.metrics.diskUsage.value && app.metrics.diskUsage.value !== '—' ? app.metrics.diskUsage : app.metrics.diskIoLoad}
          tooltip="点击查看磁盘容量与 I/O 延迟报告"
          onClick={() => openAppDetail(app, 'Storage')}
        />
      ),
    },
    {
      key: 'network',
      title: '网络 / DNS',
      width: 106,
      align: 'right',
      render: (_, app) => (
        <MetricValueCell
          cell={app.metrics.network}
          secondaryCell={app.metrics.dns.status === 'critical' || app.metrics.dns.status === 'warning' ? app.metrics.dns : undefined}
          tooltip="点击查看网络 RTT、重传与 DNS 解析报告"
          onClick={() => openAppDetail(app, 'Network & DNS')}
        />
      ),
    },
    {
      key: 'logs',
      title: '异常日志',
      width: 98,
      align: 'right',
      render: (_, app) => {
        const logsHref = !app.external ? buildWorkloadLogsHref({ namespace: app.namespace, app: app.name }) : null
        const canJumpLogs = Boolean(app.namespace && app.namespace !== '_' && logsHref)
        return (
          <MetricValueCell
            cell={app.metrics.logs}
            tooltip={canJumpLogs ? '点击跳转实时容器日志检索' : '点击查看应用详情'}
            onClick={() => (canJumpLogs && logsHref ? navigate(logsHref) : openAppDetail(app, 'Instances'))}
          />
        )
      },
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      fixed: 'right',
      render: (_, app) => {
        const actions: RowAction[] = [
          { key: 'detail', label: '应用巡检与微拓扑详情', icon: <AppWindow size={14} aria-hidden="true" />, onClick: () => openAppDetail(app) },
          {
            key: 'profiling',
            label: 'eBPF 持续剖析火焰图',
            icon: <Flame size={14} aria-hidden="true" />,
            perm: ['monitor.observability.read', 'workload.read'],
            onClick: () => openAppDetail(app, 'Profiling'),
          },
          {
            key: 'traces',
            label: '查看分布式链路',
            icon: <Waypoints size={14} aria-hidden="true" />,
            onClick: () => navigate(`/apm/traces?service=${encodeURIComponent(app.name)}&from=${encodeURIComponent(timePreset)}`),
          },
        ]
        if (app.kubeaRef?.route) {
          actions.push({
            key: 'workload',
            label: `K8s ${app.kubeaRef.kind} 详情`,
            icon: <Boxes size={14} aria-hidden="true" />,
            onClick: () => navigate(app.kubeaRef!.route),
          })
        }
        if (!app.external && app.namespace && app.namespace !== '_') {
          const logsHref = buildWorkloadLogsHref({ namespace: app.namespace, app: app.name })
          if (logsHref) {
            actions.push({ key: 'logs', label: '实时容器日志', icon: <FileSearch size={14} aria-hidden="true" />, onClick: () => navigate(logsHref) })
          }
        }
        return <RowActions items={actions} cluster={cluster} namespace={app.namespace} />
      },
    },
  ]
}
