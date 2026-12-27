import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Boxes, ChartPie, Gauge, Server } from 'lucide-react'
import { useApp } from '../context/AppContext'
import { useOptionalAuth } from '../context/AuthContext'
import { trackDrain } from '../stores/localOperations'
import { useApi } from '../hooks/useApi'
import { cordonNode, drainNode, getAllNodes, getNodeMetrics, getPods } from '../api/k8s'
import type { NodeDetail, NodeMetric, Pod } from '../api/types'
import { nodeRoles, nodeStatus, splitNodeLabels } from '../lib/node'
import { CdsButton, CdsKpiCard, CopyButton, Dot, EmptyState, ErrorState, MiddleEllipsisMono, Mono, ProgressBar, useCdsConfirm } from '../components/ui'
import { Badge } from '../components/ui/badge'
import { Combobox } from '../components/ui/combobox'
import { DataTable } from '../components/ui/data-table'
import type { DataColumn } from '../components/ui/data-table-model'
import { Select } from '../components/ui/select'
import { SimpleTooltip } from '../components/ui/tooltip'
import { useMessage } from '../components/ui/use-message'
import { notify, notifyLinks } from '../lib/notify'
import {
  ACTION_WIDTH,
  AGE_WIDTH,
  AgeCell,
  ListCard,
  NAME_MIN_WIDTH,
  ResourceToolbar,
} from '../components/list'
import type { StatusPillItem } from '../components/list'
import { NodeLabelsModal, NodeTaintsModal } from '../components/NodeLabelTaintEditor'
import { NodeRetireWizard } from '../components/NodeRetireWizard'
import { levelColor } from '../lib/metrics'
import { NodeActionMenu } from './nodes/NodeActionMenu'
import { NodeEventsDrawer, NodeYamlDrawer } from './nodes/NodeSideDrawers'
import { tagTone } from './workload-detail/detailShared'

// 节点状态 → 语义色 / Badge 色（替代旧 lib/node statusColor 的 var() 色值）
type Tone = 'ready' | 'isolated' | 'notready'
const TONE_HEX: Record<Tone, string> = { ready: 'var(--cds-success)', isolated: 'var(--cds-text-tertiary)', notready: 'var(--cds-error)' }
const TONE_TAG: Record<Tone, string> = { ready: 'success', isolated: 'default', notready: 'error' }

const fmtCores = (milli: number) => (milli / 1000).toFixed(1)
const fmtGiB = (bytes: number) => (bytes / 2 ** 30).toFixed(1)

// 列宽：除节点名称外全部定宽，富余按比例分配（共享常量取自 components/list.tsx）
const METER_WIDTH = 190
// 操作列单元格：行点击跳转详情时整格不响应（含 ⋮ 周围空白）
const NODES_ACTIONS_CELL = 'nodes-actions-cell'

/** 节点水位单元格：横条 + 右侧百分比，下方「用量 / 容量」。
 *  无指标时同样画空轨道占位，避免该行比有指标的行矮一截。配色走共享 levelColor，与工作负载页一致。 */
function NodeMeter({ pct, foot }: { pct?: number; foot: string }) {
  return (
    <div>
      <span style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
        <ProgressBar pct={pct ?? 0} color={pct != null ? levelColor(pct, true) : 'var(--cds-border)'} height={7} />
        <span
          style={{
            width: 34,
            textAlign: 'right',
            fontSize: 12,
            fontWeight: 600,
            color: pct != null ? undefined : 'var(--cds-text-muted)',
          }}
        >
          {pct != null ? `${pct}%` : '—'}
        </span>
      </span>
      <Mono style={{ display: 'block', fontSize: 11, color: 'var(--cds-text-tertiary)', fontWeight: 400, marginTop: 3 }}>{foot}</Mono>
    </div>
  )
}

// 摘要卡片 —— 图标方块 + 大数字 + foot
function StatCard({
  label,
  icon,
  iconColor,
  valueColor,
  value,
  sub,
  bar,
  foot,
}: {
  label: string
  icon: React.ReactNode
  iconColor: string
  iconBg?: string
  valueColor?: string
  value: React.ReactNode
  sub?: React.ReactNode
  bar?: React.ReactNode
  foot?: React.ReactNode
}) {
  return (
    <CdsKpiCard
      label={label}
      icon={icon}
      accentColor={iconColor}
      valueColor={valueColor}
      value={value}
      sub={sub}
      loading={value === '…'}
      foot={
        <>
          {bar && <div style={{ display: 'flex', marginBottom: 6 }}>{bar}</div>}
          {foot}
        </>
      }
    />
  )
}

export function Nodes() {
  const owner = useOptionalAuth()?.me?.user.id ?? ''
  const { cluster, refreshToken, refresh } = useApp()
  const message = useMessage()
  const navigate = useNavigate()
  const confirm = useCdsConfirm()
  // 行内操作：标签 / 污点 / 事件 / YAML / 退役弹窗与抽屉目标
  const [labelNode, setLabelNode] = useState<NodeDetail | null>(null)
  const [taintNode, setTaintNode] = useState<NodeDetail | null>(null)
  const [eventsNode, setEventsNode] = useState<NodeDetail | null>(null)
  const [yamlNode, setYamlNode] = useState<NodeDetail | null>(null)
  const [retireNode, setRetireNode] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  // 顶部筛选栏状态：名称/IP 搜索、状态胶囊、标签筛选、污点筛选
  const [nameFilter, setNameFilter] = useState('')
  const [statusFilter, setStatusFilter] = useState<string>('all')
  const [labelFilter, setLabelFilter] = useState<string | undefined>(undefined)
  const [taintFilter, setTaintFilter] = useState<string>('all')

  const [prevCluster, setPrevCluster] = useState(cluster)
  if (prevCluster !== cluster) {
    setPrevCluster(cluster)
    setNameFilter('')
    setStatusFilter('all')
    setLabelFilter(undefined)
    setTaintFilter('all')
    setLabelNode(null)
    setTaintNode(null)
    setEventsNode(null)
    setYamlNode(null)
    setRetireNode(null)
  }

  const nodes = useApi(() => getAllNodes(cluster), [cluster, refreshToken], { resetKey: cluster })
  const metrics = useApi(() => getNodeMetrics(cluster), [cluster, refreshToken], { resetKey: cluster })
  // 全命名空间 Pod，用于统计每个节点上的 Pod 数（namespace 留空 = 所有命名空间）
  const pods = useApi(() => getPods({ cluster }), [cluster, refreshToken], { resetKey: cluster })
  // 隔离 / 解除隔离：与节点详情页一致，直接切换 spec.unschedulable
  async function toggleCordon(n: NodeDetail) {
    const name = n.metadata?.name ?? ''
    const unschedulable = n.spec?.unschedulable === true
    setBusy(true)
    try {
      await cordonNode(name, !unschedulable, cluster)
      message.success(unschedulable ? '已恢复调度' : '已隔离节点')
      refresh()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  function confirmDrain(n: NodeDetail) {
    const name = n.metadata?.name ?? ''
    if (!name) return
    confirm({
      title: `节点排水 Drain · ${name}`,
      description: `确认对节点 ${name} 执行排水（隔离并驱逐其上所有非 DaemonSet Pod）？请长按 2 秒确认。`,
      variant: 'danger',
      confirmMode: 'hold',
      confirmLabel: '长按确认排水',
      cancelLabel: '取消',
      onConfirm: async () => {
        setBusy(true)
        try {
          const promise = trackDrain(owner, cluster, name, drainNode(name, cluster))
          notify.k8sMutation(promise, {
            action: 'drain',
            cluster,
            name,
            loading: `正在排水节点 ${name}…`,
            success: (res) => ({
              message: `节点 ${name} 排水完成`,
              description: `已驱逐 ${res.evicted} 个 Pod，跳过 ${res.skipped} 个`,
              action: notifyLinks.events(() => navigate('/events')),
            }),
            links: { events: () => navigate('/events') },
          })
          await promise
          refresh()
        } catch {
          /* notify.k8sMutation 已展示失败原因 */
        } finally {
          setBusy(false)
        }
      },
    })
  }

  const list = useMemo(() => (nodes.data?.items ?? []) as NodeDetail[], [nodes.data])
  const metricList = (metrics.data ?? []) as NodeMetric[]
  const metricByName = useMemo(() => {
    const m = new Map<string, NodeMetric>()
    for (const nm of (metrics.data ?? []) as NodeMetric[]) m.set(nm.name, nm)
    return m
  }, [metrics.data])
  const podCountByNode = useMemo(() => {
    const m = new Map<string, number>()
    for (const p of (pods.data?.items ?? []) as Pod[]) {
      const node = p.spec?.nodeName
      if (node) m.set(node, (m.get(node) ?? 0) + 1)
    }
    return m
  }, [pods.data])
  const metricsUnavailable = !metrics.loading && (metrics.error || metricList.length === 0)

  const ctrlCount = list.filter((n) => /control-plane|master/.test(nodeRoles(n))).length
  // 就绪以 Ready condition 为准；已隔离（cordon/污点，如控制平面 NoSchedule）不等于未就绪
  const readyCount = list.filter(
    (n) => (n.status?.conditions ?? []).find((c) => c.type === 'Ready')?.status === 'True',
  ).length
  const readySchedulableCount = list.filter((n) => nodeStatus(n).tone === 'ready').length
  const isolatedCount = list.filter((n) => nodeStatus(n).tone === 'isolated').length
  const notReadyCount = list.filter((n) => nodeStatus(n).tone === 'notready').length
  const version =
    (list[0]?.status as { nodeInfo?: { kubeletVersion?: string } } | undefined)?.nodeInfo
      ?.kubeletVersion ?? '—'

  // 集群级汇总：平均 CPU / 内存、峰值节点、Pod 总数
  const avgCpu = metricList.length ? Math.round(metricList.reduce((s, n) => s + n.cpuPercent, 0) / metricList.length) : 0
  const avgMem = metricList.length ? Math.round(metricList.reduce((s, n) => s + n.memPercent, 0) / metricList.length) : 0
  const hotCpu = metricList.length ? metricList.reduce((a, b) => (b.cpuPercent > a.cpuPercent ? b : a)) : null
  const hotMem = metricList.length ? metricList.reduce((a, b) => (b.memPercent > a.memPercent ? b : a)) : null
  const totalPods = useMemo(() => [...podCountByNode.values()].reduce((s, n) => s + n, 0), [podCountByNode])
  const avgPods = list.length ? Math.round(totalPods / list.length) : 0

  const healthLoaded = !nodes.loading && !nodes.error && list.length > 0

  const statusPills: StatusPillItem[] = useMemo(
    () => [
      { key: 'all', label: '全部', count: list.length },
      { key: 'ready', label: 'Ready', count: readySchedulableCount, tone: 'ok' },
      { key: 'isolated', label: '已隔离', count: isolatedCount, tone: 'warn' },
      { key: 'notready', label: '未就绪', count: notReadyCount, tone: 'err' },
    ],
    [list.length, readySchedulableCount, isolatedCount, notReadyCount],
  )

  // 汇总所有节点的角色与自定义标签供下拉筛选
  const labelOptions = useMemo(() => {
    const seen = new Set<string>()
    const opts: { value: string; label: string }[] = []
    for (const n of list) {
      const { editable } = splitNodeLabels(n.metadata?.labels)
      for (const { k, v } of editable) {
        const expr = v ? `${k}=${v}` : k
        if (!seen.has(expr)) {
          seen.add(expr)
          opts.push({ value: expr, label: expr })
        }
      }
    }
    return opts
  }, [list])

  const filteredList = useMemo(() => {
    const q = nameFilter.trim().toLowerCase()
    return list.filter((n) => {
      if (statusFilter !== 'all' && nodeStatus(n).tone !== statusFilter) return false
      if (q) {
        const name = (n.metadata?.name ?? '').toLowerCase()
        const ip = ((n.status?.addresses ?? []).find((a) => a.type === 'InternalIP')?.address ?? '').toLowerCase()
        if (!name.includes(q) && !ip.includes(q)) return false
      }
      if (labelFilter) {
        const labels = n.metadata?.labels ?? {}
        const eqIdx = labelFilter.indexOf('=')
        if (eqIdx >= 0) {
          const k = labelFilter.slice(0, eqIdx)
          const v = labelFilter.slice(eqIdx + 1)
          if (labels[k] !== v) return false
        } else if (!(labelFilter in labels)) {
          return false
        }
      }
      const taints = n.spec?.taints ?? []
      if (taintFilter === 'untainted' && taints.length > 0) return false
      if (taintFilter === 'tainted' && taints.length === 0) return false
      if (
        (taintFilter === 'NoSchedule' || taintFilter === 'PreferNoSchedule' || taintFilter === 'NoExecute') &&
        !taints.some((t) => t.effect === taintFilter)
      ) {
        return false
      }
      return true
    })
  }, [list, statusFilter, nameFilter, labelFilter, taintFilter])

  const hasActiveFilter = nameFilter.trim() !== '' || statusFilter !== 'all' || Boolean(labelFilter) || taintFilter !== 'all'
  const columns: DataColumn<NodeDetail>[] = [
    {
      key: 'name',
      title: '节点名称',
      width: 240,
      minWidth: NAME_MIN_WIDTH,
      fixed: 'left',
      render: (_, n) => {
        const name = n.metadata?.name ?? ''
        const st = nodeStatus(n)
        const ip = (n.status?.addresses ?? []).find((a) => a.type === 'InternalIP')?.address
        return (
          <span style={{ display: 'flex', alignItems: 'center', gap: 9 }}>
            <Dot color={TONE_HEX[st.tone]} />
            <span className="min-w-0">
              <MiddleEllipsisMono text={name} copyable style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-info)' }} />
              {ip && (
                <span className="cds-copy-trigger" style={{ gap: 4, marginTop: 1 }}>
                  <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>
                    {ip}
                  </Mono>
                  <CopyButton text={ip} size="xxs" iconOnly revealOnHover />
                </span>
              )}
            </span>
          </span>
        )
      },
    },
    {
      key: 'roles',
      title: '角色',
      width: 130,
      render: (_, n) => <Badge>{nodeRoles(n)}</Badge>,
    },
    {
      key: 'status',
      title: '状态',
      width: 110,
      render: (_, n) => {
        const st = nodeStatus(n)
        return (
          <Badge tone={tagTone(TONE_TAG[st.tone])} icon={<Dot color="currentColor" />}>
            {st.label}
          </Badge>
        )
      },
    },
    {
      key: 'labels',
      title: '标签与污点',
      minWidth: 220,
      render: (_, n) => {
        const taints = n.spec?.taints ?? []
        const { custom } = splitNodeLabels(n.metadata?.labels)
        if (taints.length === 0 && custom.length === 0) {
          return <span style={{ color: 'var(--cds-text-muted)', fontSize: 12 }}>—</span>
        }
        const monoStyle: React.CSSProperties = { fontFamily: "'JetBrains Mono', monospace", maxWidth: 192 }
        const chip = (text: string) => <span className="truncate">{text}</span>
        const firstTaintText = taints.length
          ? `${taints[0].key}${taints[0].value ? `=${taints[0].value}` : ''}:${taints[0].effect}`
          : ''
        return (
          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 4 }}>
            {taints.length > 0 && (
              <>
                <SimpleTooltip title={firstTaintText}>
                  <span className="inline-flex">
                    <Badge size="sm" tone={taints[0].effect === 'NoExecute' ? 'error' : 'warning'} style={monoStyle}>
                      {chip(firstTaintText)}
                    </Badge>
                  </span>
                </SimpleTooltip>
                {taints.length > 1 && (
                  <SimpleTooltip
                    title={taints.map((t) => `${t.key}${t.value ? `=${t.value}` : ''}:${t.effect}`).join(', ')}
                  >
                    <span className="inline-flex">
                      <Badge size="sm" tone="warning" style={monoStyle}>
                        {chip(`+${taints.length - 1} 污点`)}
                      </Badge>
                    </span>
                  </SimpleTooltip>
                )}
              </>
            )}
            {custom.slice(0, 2).map(({ k, v }) => {
              const labelText = `${k}${v ? `=${v}` : ''}`
              return (
                <SimpleTooltip key={k} title={labelText}>
                  <span className="inline-flex">
                    <Badge size="sm" tone="info" style={monoStyle}>
                      {chip(labelText)}
                    </Badge>
                  </span>
                </SimpleTooltip>
              )
            })}
            {custom.length > 2 && (
              <SimpleTooltip title={custom.map(({ k, v }) => `${k}${v ? `=${v}` : ''}`).join(', ')}>
                <span className="inline-flex">
                  <Badge size="sm" tone="info" style={monoStyle}>
                    {chip(`+${custom.length - 2}`)}
                  </Badge>
                </span>
              </SimpleTooltip>
            )}
          </div>
        )
      },
    },
    {
      key: 'version',
      title: '版本',
      width: 110,
      render: (_, n) => {
        const ver =
          (n.status as { nodeInfo?: { kubeletVersion?: string } } | undefined)?.nodeInfo
            ?.kubeletVersion ?? '—'
        return <Mono style={{ fontSize: 12 }}>{ver}</Mono>
      },
    },
    {
      key: 'cpu',
      title: 'CPU',
      width: METER_WIDTH,
      render: (_, n) => {
        const m = metricByName.get(n.metadata?.name ?? '')
        return (
          <NodeMeter
            pct={m?.cpuPercent}
            foot={m ? `${fmtCores(m.cpuUsageMilli)} / ${fmtCores(m.cpuCapMilli)} cores` : metricsUnavailable ? '指标待提供' : '—'}
          />
        )
      },
    },
    {
      key: 'memory',
      title: '内存',
      width: METER_WIDTH,
      render: (_, n) => {
        const m = metricByName.get(n.metadata?.name ?? '')
        return (
          <NodeMeter
            pct={m?.memPercent}
            foot={m ? `${fmtGiB(m.memUsageBytes)} / ${fmtGiB(m.memCapBytes)} GiB` : metricsUnavailable ? '指标待提供' : '—'}
          />
        )
      },
    },
    {
      key: 'pods',
      title: 'Pods',
      width: 96,
      align: 'right',
      render: (_, n) => {
        const name = n.metadata?.name ?? ''
        const podCount = podCountByNode.get(name)
        const capPods = n.status?.capacity?.pods
        return (
          <Mono style={{ fontSize: 12, fontWeight: 500 }}>
            {podCount != null ? `${podCount}${capPods ? ` / ${capPods}` : ''}` : pods.loading ? '…' : '—'}
          </Mono>
        )
      },
    },
    {
      key: 'age',
      title: '运行时长',
      width: AGE_WIDTH,
      align: 'right',
      className: 'cds-col-optional',
      render: (_, n) => <AgeCell ts={n.metadata?.creationTimestamp} />,
    },
    {
      key: 'ops',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      fixed: 'right',
      className: NODES_ACTIONS_CELL,
      render: (_, n) => {
        const nodeName = n.metadata?.name ?? ''
        return (
          // 阻止冒泡：避免点击 ⋮ 触发行点击跳转详情
          <span onClick={(e) => e.stopPropagation()}>
            <NodeActionMenu
              node={n}
              cluster={cluster}
              metric={metricByName.get(nodeName)}
              podCount={podCountByNode.get(nodeName)}
              busy={busy}
              onOpenEvents={setEventsNode}
              onOpenYaml={setYamlNode}
              onToggleCordon={(target) => void toggleCordon(target)}
              onEditLabels={setLabelNode}
              onEditTaints={setTaintNode}
              onDrain={confirmDrain}
              onRetire={(target) => {
                const targetName = target.metadata?.name ?? ''
                if (targetName) setRetireNode(targetName)
              }}
            />
          </span>
        )
      },
    },
  ]

  const isInitialLoading = nodes.loading && list.length === 0
  const healthBadge =
    healthLoaded || (list.length > 0 && version !== '—') ? (
      <div className="flex items-center gap-1.5">
        {list.length > 0 && version !== '—' && (
          <Badge size="sm" style={{ fontFamily: 'var(--font-anthropic-mono)' }}>
            {version}
          </Badge>
        )}
        {healthLoaded &&
          (notReadyCount > 0 ? (
            <Badge tone="error" icon={<Dot color="currentColor" pulse />}>
              {notReadyCount} 节点未就绪
            </Badge>
          ) : isolatedCount > 0 ? (
            <Badge tone="warning" icon={<Dot color="currentColor" pulse />}>
              {isolatedCount} 节点已隔离
            </Badge>
          ) : (
            <Badge tone="success" icon={<Dot color="currentColor" pulse />}>
              全部就绪
            </Badge>
          ))}
      </div>
    ) : undefined

  return (
    <div className="cds-page-enter">
      {/* KPI 摘要行 */}
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(200px, 1fr))', gap: 12, marginBottom: 12 }}>
        <StatCard
          label="节点"
          iconColor="var(--cds-info)"
          iconBg="var(--cds-surface-3)"
          icon={<Server size="1em" />}
          valueColor={notReadyCount > 0 ? 'var(--cds-error)' : undefined}
          value={isInitialLoading ? '…' : list.length}
          foot={
            <>
              <span style={{ color: notReadyCount > 0 ? 'var(--cds-error)' : 'var(--cds-success)' }}>● {readyCount} Ready</span>
              <span> · {ctrlCount} 控制平面 · {list.length - ctrlCount} 工作节点</span>
            </>
          }
        />
        <StatCard
          label="平均 CPU"
          iconColor="var(--cds-interact)"
          iconBg="var(--cds-surface-3)"
          icon={<Gauge size="1em" />}
          valueColor={!metricsUnavailable && avgCpu >= 90 ? 'var(--cds-error)' : !metricsUnavailable && avgCpu >= 70 ? 'var(--cds-warning)' : undefined}
          value={metrics.loading && !metrics.data ? '…' : metricsUnavailable ? '—' : `${avgCpu}%`}
          bar={!metricsUnavailable && metricList.length > 0 ? <ProgressBar pct={avgCpu} color={levelColor(avgCpu, true)} height={7} /> : undefined}
          foot={
            metricsUnavailable ? (
              '指标待提供'
            ) : hotCpu ? (
              <>
                峰值 <Mono style={{ color: hotCpu.cpuPercent >= 90 ? 'var(--cds-error)' : hotCpu.cpuPercent >= 70 ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)' }}>{hotCpu.name} {hotCpu.cpuPercent}%</Mono>
              </>
            ) : undefined
          }
        />
        <StatCard
          label="平均内存"
          iconColor="var(--cds-series-purple)"
          iconBg="var(--cds-surface-3)"
          icon={<ChartPie size="1em" />}
          valueColor={!metricsUnavailable && avgMem >= 90 ? 'var(--cds-error)' : !metricsUnavailable && avgMem >= 70 ? 'var(--cds-warning)' : undefined}
          value={metrics.loading && !metrics.data ? '…' : metricsUnavailable ? '—' : `${avgMem}%`}
          bar={!metricsUnavailable && metricList.length > 0 ? <ProgressBar pct={avgMem} color={levelColor(avgMem, true)} height={7} /> : undefined}
          foot={
            metricsUnavailable ? (
              '指标待提供'
            ) : hotMem ? (
              <>
                峰值 <Mono style={{ color: hotMem.memPercent >= 90 ? 'var(--cds-error)' : hotMem.memPercent >= 70 ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)' }}>{hotMem.name} {hotMem.memPercent}%</Mono>
              </>
            ) : undefined
          }
        />
        <StatCard
          label="Pods"
          iconColor="var(--cds-success)"
          iconBg="var(--cds-surface-3)"
          icon={<Boxes size="1em" />}
          value={pods.loading && !pods.data ? '…' : totalPods}
          foot={<span>平均每节点 {avgPods} 个</span>}
        />
      </div>

      <ListCard>
        <ResourceToolbar
          title="节点"
          badge={healthBadge}
          search={nameFilter}
          onSearchChange={setNameFilter}
          searchPlaceholder="搜索节点名称 / 内网 IP"
          statusPills={statusPills}
          statusValue={statusFilter}
          onStatusChange={setStatusFilter}
          extraLeft={
            <>
              <div className="w-[210px]">
                <Combobox
                  allowClear
                  aria-label="按角色 / 自定义标签筛选"
                  placeholder="按角色 / 自定义标签筛选"
                  value={labelFilter ?? null}
                  onValueChange={(v) => setLabelFilter(v === null || v === '' ? undefined : String(v))}
                  options={labelOptions}
                />
              </div>
              <div className="w-[156px]">
                <Select
                  aria-label="污点筛选"
                  value={taintFilter}
                  onValueChange={(v) => {
                    if (v) setTaintFilter(v)
                  }}
                  options={[
                    { value: 'all', label: '全部污点' },
                    { value: 'untainted', label: '无污点（可调度）' },
                    { value: 'tainted', label: '有污点' },
                    { value: 'NoSchedule', label: '含 NoSchedule' },
                    { value: 'PreferNoSchedule', label: '含 PreferNoSchedule' },
                    { value: 'NoExecute', label: '含 NoExecute' },
                  ]}
                />
              </div>
            </>
          }
          extraRight={
            hasActiveFilter ? (
              <div className="flex items-center gap-2">
                <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 500 }}>
                  匹配 {filteredList.length} / {list.length}
                </span>
                <CdsButton
                  size="sm"
                  onClick={() => {
                    setNameFilter('')
                    setStatusFilter('all')
                    setLabelFilter(undefined)
                    setTaintFilter('all')
                  }}
                >
                  重置
                </CdsButton>
              </div>
            ) : undefined
          }
          onRefresh={refresh}
          refreshing={nodes.loading}
        />

        {nodes.error && !isInitialLoading ? (
          <ErrorState message={nodes.error} />
        ) : !isInitialLoading && filteredList.length === 0 ? (
          <EmptyState
            variant={hasActiveFilter ? 'search' : 'cluster'}
            title={hasActiveFilter ? '未找到匹配的节点' : '暂无节点'}
          />
        ) : (
          <DataTable<NodeDetail>
            tableLayout="fixed"
            columns={columns}
            data={filteredList}
            rowKey={(n) => n.metadata?.name ?? String((n as { name?: string }).name ?? '')}
            pagination={false}
            isInitialLoading={isInitialLoading}
            skeletonRows={6}
            scroll={{ x: NAME_MIN_WIDTH + 130 + 110 + 220 + 110 + METER_WIDTH * 2 + 96 + 88 + ACTION_WIDTH }}
            onRow={
              isInitialLoading
                ? undefined
                : (n) => ({
                    className: 'cursor-pointer',
                    onClick: (e) => {
                      // 操作列整格（含 ⋮ 周围空白）不触发跳转
                      if ((e.target as HTMLElement).closest('td')?.classList.contains(NODES_ACTIONS_CELL)) return
                      navigate(`/nodes/${encodeURIComponent(n.metadata?.name ?? '')}`)
                    },
                  })
            }
          />
        )}
      </ListCard>

      {labelNode && <NodeLabelsModal node={labelNode} onClose={() => setLabelNode(null)} />}
      {taintNode && (
        <NodeTaintsModal
          node={taintNode}
          nodePods={((pods.data?.items ?? []) as Pod[]).filter(
            (p) => p.spec?.nodeName === taintNode.metadata?.name,
          )}
          onClose={() => setTaintNode(null)}
        />
      )}
      {eventsNode?.metadata?.name && (
        <NodeEventsDrawer
          key={`${cluster}/${eventsNode.metadata.name}`}
          nodeName={eventsNode.metadata.name}
          cluster={cluster}
          onClose={() => setEventsNode(null)}
        />
      )}
      {yamlNode?.metadata?.name && (
        <NodeYamlDrawer
          key={`${cluster}/${yamlNode.metadata.name}`}
          node={yamlNode}
          cluster={cluster}
          onClose={() => setYamlNode(null)}
          onApplied={refresh}
        />
      )}
      {retireNode && (
        <NodeRetireWizard
          key={`${cluster}/${retireNode}`}
          nodeName={retireNode}
          cluster={cluster}
          open
          onClose={() => setRetireNode(null)}
          onDone={refresh}
        />
      )}
    </div>
  )
}
