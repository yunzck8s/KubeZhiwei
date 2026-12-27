import { Suspense, lazy, useMemo, useState } from 'react'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import * as yaml from 'js-yaml'
import { ChartColumn } from 'lucide-react'
import { Alert } from '../components/ui/alert'
import { Badge } from '../components/ui/badge'
import { useMessage } from '../components/ui/use-message'
import { buildNodeGrafanaHref } from './grafana/grafanaModel'
import { isReadonly } from '../api/auth'
import { useApp } from '../context/AppContext'
import { useOptionalAuth } from '../context/AuthContext'
import { trackDrain } from '../stores/localOperations'
import { useApi } from '../hooks/useApi'
import {
  applyNodeYaml,
  cordonNode,
  drainNode,
  getEvents,
  getNodeDetail,
  getNodeMetrics,
  getPodMetrics,
  getPods,
  getRetireNodeStatus,
  updateNodeLabels,
  updateNodeTaints,
} from '../api/k8s'
import type { RetireStatus } from '../api/k8s'
import type { EventItem, NodeDetail as NodeT, NodeMetric, Pod, PodMetric } from '../api/types'
import { age } from '../lib/format'
import { Card, CdsButton, CdsMetaGrid, CopyButton, Dot, EmptyState, ErrorState, Mono, ProgressBar, ReadonlyDisabled, SegmentedControl, SkeletonBlock, Spinner, WriteOnly, useCdsConfirm } from '../components/ui'
import { DirectionalTabPanel } from '../components/motion/DirectionAwareTabs'
import { NodeRetireWizard } from '../components/NodeRetireWizard'
import {
  confirmSaveNodeTaints,
  LabelEditorSection,
  TaintEditorSection,
} from '../components/NodeLabelTaintEditor'
import {
  levelColor,
  parseCpuMilli,
  parseMemBytes,
} from '../lib/metrics'
import { nodeRoles, nodeStatus, splitNodeLabels, splitNodeTaints, validateLabelRows } from '../lib/node'
import { EventsTab } from './workload-detail/RuntimeDiagTabs'
import { normalizeResourceForYaml } from './workloads/podActionsModel'
import { matchNodeEvent, resolveNodeTabParam } from './nodes/nodeActionsModel'
import type { NodeTab } from './nodes/nodeActionsModel'
import { NodePodsTab } from './nodes/NodePodsTab'
import { tagTone } from './workload-detail/detailShared'

// monaco 体积大，编辑器按需加载（独立 chunk，不拖累首屏与其他页面）
const YamlEditor = lazy(() => import('../components/YamlEditor'))

const MONO = "'JetBrains Mono', monospace"

const TABS: { key: NodeTab; label: string }[] = [
  { key: 'overview', label: '概览' },
  { key: 'labels', label: '标签与污点' },
  { key: 'pods', label: 'Pods' },
  { key: 'events', label: '事件' },
  { key: 'yaml', label: 'YAML' },
]

// 节点状态 → Badge 色（替代旧 lib/node statusColor 的 var() 色值）
type Tone = 'ready' | 'isolated' | 'notready'
const TONE_TAG: Record<Tone, string> = { ready: 'success', isolated: 'default', notready: 'error' }

export function NodeDetailPage() {
  const { name = '' } = useParams()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const { cluster, refresh, refreshToken } = useApp()
  const auth = useOptionalAuth()
  const message = useMessage()
  const [tick, setTick] = useState(0)
  const confirm = useCdsConfirm()
  const urlTabParam = searchParams.get('tab')
  const [tab, setTab] = useState<NodeTab>(() => resolveNodeTabParam(urlTabParam))
  const [busy, setBusy] = useState(false)
  const [retireOpen, setRetireOpen] = useState(false)

  const routeKey = `${cluster}/${name}`
  const [prevRouteKey, setPrevRouteKey] = useState(routeKey)
  const [prevUrlTabParam, setPrevUrlTabParam] = useState(urlTabParam)
  if (prevRouteKey !== routeKey) {
    setPrevRouteKey(routeKey)
    setPrevUrlTabParam(urlTabParam)
    setTab(resolveNodeTabParam(urlTabParam))
    setRetireOpen(false)
  } else if (urlTabParam !== prevUrlTabParam) {
    setPrevUrlTabParam(urlTabParam)
    setTab(resolveNodeTabParam(urlTabParam))
  }

  function selectTab(nextTab: NodeTab) {
    setTab(nextTab)
    const nextParams = new URLSearchParams(searchParams)
    if (nextTab === 'overview') {
      nextParams.delete('tab')
    } else {
      nextParams.set('tab', nextTab)
    }
    setPrevUrlTabParam(nextParams.get('tab'))
    setSearchParams(nextParams, { replace: true })
  }

  const canWriteNode = auth?.me
    ? auth.canAccess('cluster.node.write', { cluster, scopeLevel: 'cluster' })
    : !isReadonly()

  const detail = useApi(() => getNodeDetail(name, cluster), [name, cluster, tick, refreshToken], { resetKey: routeKey })
  const metrics = useApi(() => getNodeMetrics(cluster), [cluster, tick, refreshToken], { resetKey: cluster })
  const pods = useApi(
    () => getPods({ cluster }, '', 1, 0, { nodeName: name }),
    [name, cluster, tick, refreshToken],
    { enabled: Boolean(name), resetKey: routeKey },
  )
  const podMetrics = useApi(
    () => getPodMetrics({ cluster }),
    [cluster, tick, refreshToken],
    { enabled: tab === 'pods', resetKey: cluster },
  )
  const events = useApi(() => getEvents({ cluster }, 200), [cluster, tick, refreshToken], { resetKey: cluster })

  const node = detail.data as NodeT | null
  const retired = (node?.spec?.taints ?? []).some((t) => t.key === 'kubea.io/retired')
  const retireStatus = useApi<RetireStatus>(
    () => getRetireNodeStatus(name, cluster),
    [name, cluster, tick, retired],
    { enabled: retired, resetKey: `${routeKey}/${retired}` },
  )

  // 可编辑状态：标签 / 污点 / YAML —— 节点数据变化时在渲染期间重置
  const [labelRows, setLabelRows] = useState<{ k: string; v: string }[]>([])
  const [taintRows, setTaintRows] = useState<{ key: string; value: string; effect: string }[]>([])
  const [yamlDraft, setYamlDraft] = useState('')
  const baselineYaml = useMemo(() => {
    if (!node) return ''
    const normalized = normalizeResourceForYaml(node, { apiVersion: 'v1', kind: 'Node' })
    try {
      return yaml.dump(normalized)
    } catch {
      return JSON.stringify(normalized, null, 2)
    }
  }, [node])
  const [nodeSrc, setNodeSrc] = useState(node)
  if (node !== nodeSrc) {
    setNodeSrc(node)
    setLabelRows(splitNodeLabels(node?.metadata?.labels).editable)
    setTaintRows(splitNodeTaints(node?.spec?.taints).editable)
    if (!node) {
      setYamlDraft('')
    } else {
      const normalized = normalizeResourceForYaml(node, { apiVersion: 'v1', kind: 'Node' })
      try {
        setYamlDraft(yaml.dump(normalized))
      } catch {
        setYamlDraft(JSON.stringify(normalized, null, 2))
      }
    }
  }

  async function run(action: () => Promise<unknown>, okMsg: string) {
    setBusy(true)
    try {
      await action()
      message.success(okMsg)
      setTick((t) => t + 1)
      refresh()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  const metric = useMemo(
    () => ((metrics.data ?? []) as NodeMetric[]).find((m) => m.name === name),
    [metrics.data, name],
  )
  const podMetricByKey = useMemo(
    () => new Map(((podMetrics.data ?? []) as PodMetric[]).map((m) => [`${m.namespace}/${m.name}`, m])),
    [podMetrics.data],
  )
  const nodePods = useMemo(
    () => ((pods.data?.items ?? []) as Pod[]).filter((p) => p.spec?.nodeName === name),
    [pods.data, name],
  )
  const nodeEvents = useMemo(
    () => ((events.data?.items ?? []) as EventItem[]).filter((e) => matchNodeEvent(e, name)),
    [events.data, name],
  )

  if (detail.loading && !detail.data) {
    return (
      <div className="cds-page-enter">
        <div
          onClick={() => navigate('/nodes')}
          style={{ display: 'inline-flex', alignItems: 'center', gap: 7, fontSize: 13, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginBottom: 14, cursor: 'pointer' }}
        >
          ‹ 节点列表
        </div>
        <Card>
          <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
            <h1 style={{ margin: 0, fontSize: 20, fontWeight: 600, fontFamily: MONO, letterSpacing: '-0.02em' }}>{name}</h1>
            <CopyButton text={name} size="xs" />
          </div>
          <div style={{ marginTop: 18 }}>
            <SegmentedControl<NodeTab>
              value={tab}
              onChange={selectTab}
              options={TABS.map((t) => ({ value: t.key, label: t.label }))}
            />
          </div>
        </Card>
        <div style={{ height: 16 }} />
        <Card>
          <SkeletonBlock rows={6} />
        </Card>
      </div>
    )
  }
  if (detail.error && !detail.data) return <ErrorState message={detail.error} />
  if (!node) return <EmptyState title="节点不存在" />

  const st = nodeStatus(node)
  const unschedulable = node.spec?.unschedulable === true
  const ver = node.status?.nodeInfo?.kubeletVersion ?? '—'
  const internalIp = node.status?.addresses?.find((a) => a.type === 'InternalIP')?.address ?? '—'

  return (
    <div className="cds-page-enter">
      {/* 面包屑返回 */}
      <div
        onClick={() => navigate('/nodes')}
        style={{ display: 'inline-flex', alignItems: 'center', gap: 7, fontSize: 13, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginBottom: 14, cursor: 'pointer' }}
      >
        ‹ 节点列表
      </div>

      {/* 头部卡片 */}
      <Card>
        <div style={{ display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between', gap: 16, flexWrap: 'wrap' }}>
          <div style={{ minWidth: 0 }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
              <h1 style={{ margin: 0, fontSize: 20, fontWeight: 600, fontFamily: MONO, letterSpacing: '-0.02em' }}>{name}</h1>
              <CopyButton text={name} size="xs" />
              <Badge tone={tagTone(TONE_TAG[st.tone])} icon={<Dot color="currentColor" />}>
                {st.label}
              </Badge>
              {retired && <Badge tone="warning">退役中</Badge>}
            </div>
            <div style={{ fontSize: 13, color: 'var(--cds-text-tertiary)', fontWeight: 400, marginTop: 4 }}>{nodeRoles(node)} 节点 · Kubernetes {ver}</div>
            <div style={{ display: 'flex', alignItems: 'center', gap: 18, flexWrap: 'wrap', marginTop: 16 }}>
              <Chip k="内网 IP" v={internalIp} />
              <Chip k="操作系统" v={node.status?.nodeInfo?.osImage ?? '—'} />
              <Chip k="容器运行时" v={node.status?.nodeInfo?.containerRuntimeVersion ?? '—'} />
              <Chip k="创建时间" v={age(node.metadata?.creationTimestamp)} />
            </div>
          </div>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flex: 'none', flexWrap: 'wrap' }}>
            <CdsButton
              icon={<ChartColumn size="1em" />}
              onClick={() => navigate(buildNodeGrafanaHref({ nodeName: name, internalIp }))}
            >
              监控大盘 ↗
            </CdsButton>
            <WriteOnly perm="cluster.node.write" cluster={cluster} scopeLevel="cluster">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flex: 'none' }}>
            <CdsButton
              disabled={busy}
              onClick={() => run(() => cordonNode(name, !unschedulable, cluster), unschedulable ? '已恢复调度' : '已隔离节点')}
            >
              {unschedulable ? '恢复调度' : '隔离 Cordon'}
            </CdsButton>
            <CdsButton
              variant="primary"
              disabled={busy}
              onClick={() =>
                confirm({
                  title: `节点排水 Drain · ${name}`,
                  description: `确认对节点 ${name} 执行排水（隔离并驱逐其上所有非 DaemonSet Pod）？请长按 2 秒确认。`,
                  variant: 'danger',
                  confirmMode: 'hold',
                  confirmLabel: '长按确认排水',
                  cancelLabel: '取消',
                  onConfirm: () => run(() => trackDrain(auth?.me?.user.id ?? '', cluster, name, drainNode(name, cluster)), '排水完成'),
                })
              }
            >
              排水 Drain
            </CdsButton>
            <CdsButton variant="danger" disabled={busy} onClick={() => setRetireOpen(true)}>
              节点退役
            </CdsButton>
          </div>
            </WriteOnly>
          </div>
        </div>

        {/* Tabs */}
        <div style={{ marginTop: 18 }}>
          <SegmentedControl<NodeTab>
            value={tab}
            onChange={selectTab}
            options={TABS.map((t) => ({ value: t.key, label: t.label }))}
          />
        </div>
      </Card>

      {/* 退役状态条：污点在位时实时派生残留业务 Pod 与钉死负载容忍覆盖度 */}
      {retired && (
        <>
          <div style={{ height: 16 }} />
          <Card>
            <Alert
              tone="warning"
              showIcon
              title="节点退役中（kubea.io/retired 污点在位，业务不再调度上来；节点本体保留，未被删除）"
              description={
                retireStatus.loading && !retireStatus.data ? (
                  '退役状态加载中…'
                ) : retireStatus.data ? (
                  <RetireStatusText status={retireStatus.data} />
                ) : (
                  retireStatus.error ?? '退役状态获取失败'
                )
              }
            />
          </Card>
        </>
      )}

      <div style={{ height: 16 }} />

      <Card>
        <DirectionalTabPanel activeKey={tab} index={Math.max(0, TABS.findIndex((t) => t.key === tab))}>
        {tab === 'overview' && <Overview node={node} metric={metric} podCount={nodePods.length} />}
        {tab === 'labels' && (
          <ReadonlyDisabled perm="cluster.node.write" cluster={cluster} scopeLevel="cluster">
            <LabelsTaints
              cluster={cluster}
              node={node}
              labelRows={labelRows}
              setLabelRows={setLabelRows}
              taintRows={taintRows}
              setTaintRows={setTaintRows}
              busy={busy}
              onResetLabels={() => setLabelRows(splitNodeLabels(node.metadata?.labels).editable)}
              onResetTaints={() => setTaintRows(splitNodeTaints(node.spec?.taints).editable)}
              onSaveLabels={() => {
                const err = validateLabelRows(labelRows)
                if (err) {
                  message.error(err)
                  return
                }
                const { system } = splitNodeLabels(node.metadata?.labels)
                const labels: Record<string, string> = {}
                for (const s of system) labels[s.k] = s.v
                for (const r of labelRows) {
                  const k = r.k.trim()
                  if (k) labels[k] = r.v.trim()
                }
                void run(() => updateNodeLabels(name, labels, cluster), '节点标签已保存')
              }}
              onSaveTaints={() => {
                void confirmSaveNodeTaints({
                  node,
                  nextRows: taintRows,
                  nodePods,
                  onConfirm: () => {
                    const { protectedTaints } = splitNodeTaints(node.spec?.taints)
                    const merged = [
                      ...protectedTaints,
                      ...taintRows
                        .map((r) => ({ key: r.key.trim(), value: r.value.trim(), effect: r.effect.trim() }))
                        .filter((r) => r.key !== ''),
                    ]
                    return run(() => updateNodeTaints(name, merged, cluster), '节点污点已保存')
                  },
                }).catch((e) => message.error((e as Error).message))
              }}
            />
          </ReadonlyDisabled>
        )}
        {tab === 'pods' && (
          <NodePodsTab
            key={routeKey}
            cluster={cluster}
            pods={nodePods}
            loading={pods.loading && !pods.data}
            metricByKey={podMetricByKey}
            cpuCapMilli={parseCpuMilli(node.status?.capacity?.cpu) ?? metric?.cpuCapMilli}
            cpuAllocMilli={parseCpuMilli(node.status?.allocatable?.cpu)}
            memCapBytes={parseMemBytes(node.status?.capacity?.memory) ?? metric?.memCapBytes}
            memAllocBytes={parseMemBytes(node.status?.allocatable?.memory)}
            onMutated={() => {
              setTick((t) => t + 1)
              refresh()
            }}
          />
        )}
        {tab === 'events' && <EventsTab key={routeKey} events={nodeEvents} loading={events.loading && !events.data} />}
        {tab === 'yaml' && (
          <YamlTab
            cluster={cluster}
            draft={yamlDraft}
            baseline={baselineYaml}
            filename={`${name}.yaml`}
            readOnly={!canWriteNode}
            setDraft={setYamlDraft}
            busy={busy}
            onReset={() => setYamlDraft(baselineYaml)}
            onApply={() => run(() => applyNodeYaml(name, yamlDraft, cluster), '已应用 YAML')}
          />
        )}
        </DirectionalTabPanel>
      </Card>

      <NodeRetireWizard
        nodeName={name}
        cluster={cluster}
        open={retireOpen}
        onClose={() => setRetireOpen(false)}
        onDone={() => {
          setTick((t) => t + 1)
          refresh()
        }}
      />

    </div>
  )
}

/* ---------- 退役状态文案 ---------- */
function RetireStatusText({ status }: { status: RetireStatus }) {
  const remaining = status.remaining_evictable?.length ?? 0
  const pinned = status.pinned ?? []
  const tolerated = pinned.filter((p) => p.toleration_present).length
  const manual = status.manual?.length ?? 0
  return (
    <span>
      残留业务 Pod <b>{remaining}</b> 个（重启后离开模式会随 Pod 自然重建收敛到 0）· 钉死负载容忍覆盖{' '}
      <b>
        {tolerated}/{pinned.length}
      </b>
      {manual > 0 && (
        <>
          {' '}
          · <b style={{ color: 'var(--cds-error)' }}>需人工处理 {manual} 个</b>
        </>
      )}
    </span>
  )
}

/* ---------- K8s 资源量格式化 ---------- */
function parseK8sBytes(raw?: string): number | null {
  if (!raw) return null
  const s = raw.trim()
  const m = /^([0-9.]+)\s*(Ki|Mi|Gi|Ti|Pi|Ei|K|M|G|T|P|E)?$/i.exec(s)
  if (!m) return null
  const n = Number(m[1])
  if (Number.isNaN(n)) return null
  const unit = m[2] ?? ''
  const bin: Record<string, number> = {
    Ki: 1024,
    Mi: 1024 ** 2,
    Gi: 1024 ** 3,
    Ti: 1024 ** 4,
    Pi: 1024 ** 5,
  }
  const dec: Record<string, number> = {
    K: 1e3,
    M: 1e6,
    G: 1e9,
    T: 1e12,
    P: 1e15,
  }
  if (unit in bin) return n * bin[unit]
  if (unit.toUpperCase() in dec) return n * dec[unit.toUpperCase()]
  return n
}

function formatK8sBytes(raw?: string): string {
  const bytes = parseK8sBytes(raw)
  if (bytes == null) return raw ?? '—'
  const gib = bytes / 1024 ** 3
  if (gib >= 1024) return `${(gib / 1024).toFixed(2)} TiB`
  if (gib >= 1) return `${gib.toFixed(1)} GiB`
  const mib = bytes / 1024 ** 2
  return `${mib.toFixed(0)} MiB`
}

function formatK8sCpu(raw?: string): string {
  if (!raw) return '—'
  const s = raw.trim()
  if (s.endsWith('m')) {
    const cores = Number(s.slice(0, -1)) / 1000
    return Number.isNaN(cores) ? s : `${cores % 1 === 0 ? cores.toFixed(0) : cores.toFixed(2)} 核`
  }
  const n = Number(s)
  return Number.isNaN(n) ? s : `${n} 核`
}

const CORE_CONDITION_ORDER: Record<string, number> = {
  Ready: 1,
  MemoryPressure: 2,
  DiskPressure: 3,
  PIDPressure: 4,
  NetworkUnavailable: 5,
}

/* ---------- 概览 ---------- */
function Overview({ node, metric, podCount }: { node: NodeT; metric?: NodeMetric; podCount: number }) {
  const podCap = Number(node.status?.capacity?.pods ?? 0)
  const podPct = podCap > 0 ? Math.round((podCount / podCap) * 100) : 0
  const internalIp = node.status?.addresses?.find((a) => a.type === 'InternalIP')?.address ?? '—'
  const hostname = node.status?.addresses?.find((a) => a.type === 'Hostname')?.address ?? node.metadata?.name ?? '—'
  const osType = node.status?.nodeInfo?.operatingSystem ?? 'linux'
  const arch = node.status?.nodeInfo?.architecture ?? '—'

  const stats = [
    {
      label: 'CPU 利用率',
      value: metric ? `${metric.cpuPercent}%` : '—',
      color: metric ? levelColor(metric.cpuPercent, true) : 'var(--cds-info)',
      pct: metric?.cpuPercent,
      foot: metric
        ? `${(metric.cpuUsageMilli / 1000).toFixed(1)} / ${(metric.cpuCapMilli / 1000).toFixed(1)} 核`
        : `容量 ${formatK8sCpu(node.status?.capacity?.cpu)}`,
    },
    {
      label: '内存利用率',
      value: metric ? `${metric.memPercent}%` : '—',
      color: metric ? levelColor(metric.memPercent, true) : 'var(--cds-series-purple)',
      pct: metric?.memPercent,
      foot: metric
        ? `${(metric.memUsageBytes / 1024 ** 3).toFixed(1)} / ${(metric.memCapBytes / 1024 ** 3).toFixed(1)} GiB`
        : `容量 ${formatK8sBytes(node.status?.capacity?.memory)}`,
    },
    {
      label: 'Pod 密度',
      value: podCap > 0 ? `${podCount} / ${podCap}` : String(podCount),
      color: podCap > 0 ? levelColor(podPct, true) : 'var(--cds-success)',
      pct: podCap > 0 ? podPct : undefined,
      foot: podCap > 0 ? `已调度 ${podPct}% · 剩余可调度 ${Math.max(0, podCap - podCount)} 个` : `当前运行 ${podCount} 个 Pod`,
    },
    {
      label: '临时存储容量',
      value: formatK8sBytes(node.status?.capacity?.['ephemeral-storage']),
      color: 'var(--cds-text-primary)',
      pct: undefined,
      foot: `可分配 ${formatK8sBytes(node.status?.allocatable?.['ephemeral-storage'])}`,
    },
  ]

  const sysRows: { label: string; value: string; sub?: string }[] = [
    { label: '操作系统', value: node.status?.nodeInfo?.osImage ?? '—' },
    { label: '内核版本', value: node.status?.nodeInfo?.kernelVersion ?? '—' },
    { label: '容器运行时', value: node.status?.nodeInfo?.containerRuntimeVersion ?? '—' },
    { label: 'Kubelet 版本', value: node.status?.nodeInfo?.kubeletVersion ?? '—' },
    { label: '系统架构', value: `${osType} / ${arch}` },
    { label: '节点地址', value: internalIp, sub: hostname !== internalIp ? `主机名 ${hostname}` : undefined },
    { label: 'Pod 网段 (CIDR)', value: node.spec?.podCIDR || '—' },
  ]

  const capRows: { label: string; allocatable: string; capacity: string; raw?: string }[] = [
    {
      label: 'CPU',
      allocatable: formatK8sCpu(node.status?.allocatable?.cpu),
      capacity: formatK8sCpu(node.status?.capacity?.cpu),
    },
    {
      label: '内存',
      allocatable: formatK8sBytes(node.status?.allocatable?.memory),
      capacity: formatK8sBytes(node.status?.capacity?.memory),
      raw: node.status?.capacity?.memory,
    },
    {
      label: '临时存储',
      allocatable: formatK8sBytes(node.status?.allocatable?.['ephemeral-storage']),
      capacity: formatK8sBytes(node.status?.capacity?.['ephemeral-storage']),
    },
    {
      label: '最大 Pod 数',
      allocatable: node.status?.allocatable?.pods ? `${node.status.allocatable.pods} 个` : '—',
      capacity: node.status?.capacity?.pods ? `${node.status.capacity.pods} 个` : '—',
    },
  ]

  const conditions = (node.status?.conditions ?? []).toSorted((a, b) => {
    const aGood = a.type === 'Ready' ? a.status === 'True' : a.status === 'False'
    const bGood = b.type === 'Ready' ? b.status === 'True' : b.status === 'False'
    if (aGood !== bGood) return aGood ? 1 : -1
    const ao = CORE_CONDITION_ORDER[a.type ?? ''] ?? 99
    const bo = CORE_CONDITION_ORDER[b.type ?? ''] ?? 99
    return ao - bo
  })
  const { editable: editableLabels, system: systemLabels } = splitNodeLabels(node.metadata?.labels)
  const taints = node.spec?.taints ?? []

  return (
    <div>
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(4,1fr)', gap: 14, marginBottom: 22 }}>
        {stats.map((s) => (
          <div
            key={s.label}
            style={{
              background: 'var(--cds-surface-3)',
              borderRadius: 8,
              padding: '15px 18px',
              display: 'flex',
              flexDirection: 'column',
              justifyContent: 'space-between',
            }}
          >
            <div>
              <div style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginBottom: 8 }}>{s.label}</div>
              <div className="tabular-nums" style={{ fontSize: 24, fontWeight: 600, letterSpacing: '-0.02em', color: s.color, fontFamily: MONO }}>{s.value}</div>
            </div>
            <div style={{ marginTop: 10 }}>
              {s.pct != null && (
                <div style={{ marginBottom: 6 }}>
                  <ProgressBar pct={s.pct} color={s.color} height={5} />
                </div>
              )}
              <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>{s.foot}</Mono>
            </div>
          </div>
        ))}
      </div>

      <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 22, alignItems: 'start' }}>
        {/* 左栏：系统信息 + 资源容量与可分配 */}
        <div>
          <SectionTitle>系统信息</SectionTitle>
          <CdsMetaGrid
            columns={1}
            size="sm"
            items={sysRows.map((row) => ({
              key: row.label,
              label: row.label,
              value: row.sub ? `${row.value} (${row.sub})` : row.value,
              mono: true,
            }))}
          />

          <SectionTitle style={{ marginTop: 20 }}>资源容量与可分配 (可分配 / 总容量)</SectionTitle>
          <CdsMetaGrid
            columns={2}
            size="sm"
            items={capRows.map((r) => ({
              key: r.label,
              label: r.label,
              value: `${r.allocatable} / ${r.capacity}${r.raw ? ` (${r.raw})` : ''}`,
              mono: true,
            }))}
          />
        </div>

        {/* 右栏：节点条件 + 标签 + 污点 */}
        <div>
          <SectionTitle>节点条件 Conditions</SectionTitle>
          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(2, minmax(0, 1fr))', gap: 8 }}>
            {conditions.map((c, i) => {
              const good = c.type === 'Ready' ? c.status === 'True' : c.status === 'False'
              return (
                <div
                  key={i}
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    gap: 10,
                    padding: '10px 12px',
                    background: 'var(--cds-surface-3)',
                    borderRadius: 8,
                  }}
                >
                  <div style={{ minWidth: 0 }}>
                    <div style={{ fontSize: 13, fontWeight: 600, whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis' }}>
                      {c.type}
                    </div>
                    <div
                      title={c.message || c.reason}
                      style={{
                        fontSize: 11,
                        color: 'var(--cds-text-tertiary)',
                        fontWeight: 600,
                        fontFamily: MONO,
                        whiteSpace: 'nowrap',
                        overflow: 'hidden',
                        textOverflow: 'ellipsis',
                      }}
                    >
                      {c.reason ?? '—'}
                    </div>
                  </div>
                  <Badge tone={good ? 'success' : 'error'} style={{ flex: 'none' }}>
                    {c.status}
                  </Badge>
                </div>
              )
            })}
          </div>
          <SectionTitle style={{ marginTop: 20 }}>标签 Labels</SectionTitle>
          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 7 }}>
            {editableLabels.map(({ k, v }) => (
              <Badge key={k} tone="info" className="h-auto min-h-6 whitespace-normal text-left" style={{ fontFamily: MONO, wordBreak: 'break-all' }}>
                {k}
                {v ? `=${v}` : ''}
              </Badge>
            ))}
            {systemLabels.map(({ k, v }) => (
              <Badge key={k} className="h-auto min-h-6 whitespace-normal text-left" style={{ fontFamily: MONO, wordBreak: 'break-all' }}>
                {k}
                {v ? `=${v}` : ''}
              </Badge>
            ))}
          </div>
          <SectionTitle style={{ marginTop: 20 }}>污点 Taints</SectionTitle>
          {taints.length === 0 ? (
            <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>无污点 · 接受所有调度</div>
          ) : (
            <div style={{ display: 'flex', flexWrap: 'wrap', gap: 7 }}>
              {taints.map((t, i) => (
                <Badge key={i} tone="warning" className="h-auto min-h-6 whitespace-normal text-left" style={{ fontFamily: MONO, wordBreak: 'break-all' }}>
                  {t.key}{t.value ? `=${t.value}` : ''}:{t.effect}
                </Badge>
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  )
}

/* ---------- 标签与污点编辑 ---------- */
function LabelsTaints({
  cluster,
  node,
  labelRows,
  setLabelRows,
  taintRows,
  setTaintRows,
  busy,
  onResetLabels,
  onResetTaints,
  onSaveLabels,
  onSaveTaints,
}: {
  cluster: string
  node: NodeT
  labelRows: { k: string; v: string }[]
  setLabelRows: (r: { k: string; v: string }[]) => void
  taintRows: { key: string; value: string; effect: string }[]
  setTaintRows: (r: { key: string; value: string; effect: string }[]) => void
  busy: boolean
  onResetLabels: () => void
  onResetTaints: () => void
  onSaveLabels: () => void
  onSaveTaints: () => void
}) {
  return (
    <div>
      <div style={{ marginBottom: 18, paddingBottom: 14, borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
        <div style={{ fontSize: 14, fontWeight: 600 }}>标签与污点</div>
        <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 400, marginTop: 2 }}>
          分别管理节点标签（Labels）与污点（Taints），系统内置标签与退役受保护污点在保存时自动锁定保留
        </div>
      </div>
      <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 24, alignItems: 'start' }}>
        {/* 左栏：标签 Labels */}
        <div style={{ background: 'var(--cds-surface-1)', borderRadius: 10, padding: '16px 18px' }}>
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: 12,
              marginBottom: 14,
              paddingBottom: 10,
              borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            }}
          >
            <div>
              <div style={{ fontSize: 13, fontWeight: 600 }}>标签 Labels</div>
              <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: 2 }}>
                支持自定义业务标签与 node-role.kubernetes.io/* 节点角色
              </div>
            </div>
            <WriteOnly perm="cluster.node.write" cluster={cluster} scopeLevel="cluster">
              <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                <CdsButton size="sm" disabled={busy} onClick={onResetLabels}>
                  重置
                </CdsButton>
                <CdsButton size="sm" variant="primary" disabled={busy} onClick={onSaveLabels}>
                  保存标签
                </CdsButton>
              </div>
            </WriteOnly>
          </div>
          <LabelEditorSection node={node} rows={labelRows} onChange={setLabelRows} />
        </div>

        {/* 右栏：污点 Taints */}
        <div style={{ background: 'var(--cds-surface-1)', borderRadius: 10, padding: '16px 18px' }}>
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: 12,
              marginBottom: 14,
              paddingBottom: 10,
              borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            }}
          >
            <div>
              <div style={{ fontSize: 13, fontWeight: 600 }}>污点 Taints</div>
              <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: 2 }}>
                支持 NoSchedule / PreferNoSchedule / NoExecute（含驱逐预览）
              </div>
            </div>
            <WriteOnly perm="cluster.node.write" cluster={cluster} scopeLevel="cluster">
              <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                <CdsButton size="sm" disabled={busy} onClick={onResetTaints}>
                  重置
                </CdsButton>
                <CdsButton size="sm" variant="primary" disabled={busy} onClick={onSaveTaints}>
                  保存污点
                </CdsButton>
              </div>
            </WriteOnly>
          </div>
          <TaintEditorSection node={node} rows={taintRows} onChange={setTaintRows} />
        </div>
      </div>
    </div>
  )
}

/* ---------- YAML ---------- */
function YamlTab({
  cluster,
  draft,
  baseline,
  filename,
  readOnly,
  setDraft,
  busy,
  onReset,
  onApply,
}: {
  cluster: string
  draft: string
  baseline: string
  filename: string
  readOnly: boolean
  setDraft: (s: string) => void
  busy: boolean
  onReset: () => void
  onApply: () => void
}) {
  return (
    <div>
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 12, gap: 12, flexWrap: 'wrap' }}>
        <Mono style={{ fontSize: 13, color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>kubectl edit node</Mono>
        <WriteOnly perm="cluster.node.write" cluster={cluster} scopeLevel="cluster">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <CdsButton onClick={onReset}>重置</CdsButton>
            <CdsButton variant="primary" disabled={busy} onClick={onApply}>应用变更</CdsButton>
          </div>
        </WriteOnly>
      </div>
      <div style={{ borderRadius: 8, overflow: 'hidden' }}>
        <Suspense fallback={<EditorFallback height={440} />}>
          <YamlEditor value={draft} originalValue={baseline} filename={filename} readOnly={readOnly} onChange={setDraft} height={440} />
        </Suspense>
      </div>
    </div>
  )
}

// 编辑器异步加载期间的占位（与同高 Spinner）
function EditorFallback({ height }: { height: number }) {
  return (
    <div style={{ height, display: 'flex', alignItems: 'center', justifyContent: 'center', background: 'var(--cds-surface-3)' }}>
      <Spinner size={26} />
    </div>
  )
}

/* ---------- 小组件 ---------- */
function Chip({ k, v }: { k: string; v: string }) {
  return (
    <div style={{ lineHeight: 1.3 }}>
      <div style={{ fontSize: 11, fontWeight: 500, color: 'var(--cds-text-tertiary)', letterSpacing: '0.03em' }}>{k}</div>
      <Mono style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-text-secondary)' }}>{v}</Mono>
    </div>
  )
}
function SectionTitle({ children, style }: { children: React.ReactNode; style?: React.CSSProperties }) {
  return <div style={{ fontSize: 13, fontWeight: 600, marginBottom: 12, ...style }}>{children}</div>
}
