import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { RefreshCw, Search } from 'lucide-react'
import { CdsButton, CopyButton, Dot, EmptyState, ErrorState, MiddleEllipsisMono, Mono } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Input } from '../../components/ui/input'
import { ACTION_WIDTH, AgeCell, StatusFilterPills } from '../../components/list'
import type { StatusPillItem } from '../../components/list'
import { useApi } from '../../hooks/useApi'
import { getAllNodes, getPVCs } from '../../api/k8s'
import type { NodeDetail, PersistentVolumeClaim, Pod, PodMetric } from '../../api/types'
import { ResourceMeter } from '../../components/ResourceMeter'
import { comparePodMetric, fmtCpu, fmtMemBytes, podResources } from '../../lib/metrics'
import type { MetricSortField, MetricSortOrder } from '../../lib/metrics'
import { statusTagColor } from '../../lib/status'
import {
  extractVolumesDiag,
  podReadyCounts,
  podRestartCount,
  podStatus,
} from '../../lib/pod'
import { PodActionMenu } from '../workloads/PodActionMenu'
import { SectionTitle } from './SectionTitle'
import { INFO_LINK, tagTone } from './detailShared'
import {
  VOL_TYPE_COLOR,
  diagnoseUnscheduledNode,
  escapeRegExp,
  evalNodeState,
  podSpecOf,
} from './workloadDetailModel'
import type { Kind, WL } from './workloadDetailModel'

// ============================ Pods 子表 Tab ============================
export function WlPodsTab({
  cluster,
  namespace,
  pods,
  loading,
  refreshing,
  onRefresh,
  metricByKey,
  onOpenLog,
  onOpenExec,
  onOpenDump,
  onDelete,
}: {
  cluster?: string
  namespace?: string
  pods: Pod[]
  loading: boolean
  refreshing?: boolean
  onRefresh?: () => void
  metricByKey: Map<string, PodMetric>
  onOpenLog: (podName: string, container?: string, previous?: boolean) => void
  onOpenExec: (podName: string, container?: string) => void
  onOpenDump?: (podName: string) => void
  onDelete?: (podName: string) => void
}) {
  const [keyword, setKeyword] = useState('')
  const [statusFilter, setStatusFilter] = useState('all')
  const [sortState, setSortState] = useState<{ field: MetricSortField; order: MetricSortOrder } | null>(null)

  const classifyPod = (p: Pod): 'ok' | 'warn' | 'err' => {
    const st = podStatus(p)
    if (st.ok) return 'ok'
    if (statusTagColor(st.label) === 'error') return 'err'
    return 'warn'
  }

  const pills: StatusPillItem[] = useMemo(() => {
    let ok = 0, warn = 0, err = 0
    for (const p of pods) {
      const b = classifyPod(p)
      if (b === 'ok') ok++
      else if (b === 'err') err++
      else warn++
    }
    return [
      { key: 'all', label: '全部', count: pods.length },
      { key: 'ok', label: 'Running', count: ok, tone: 'ok' },
      { key: 'warn', label: '待就绪', count: warn, tone: 'warn' },
      { key: 'err', label: '异常', count: err, tone: 'err' },
    ]
  }, [pods])

  const filtered = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    const base = pods.filter((p) => {
      if (statusFilter !== 'all' && classifyPod(p) !== statusFilter) return false
      if (q) {
        const name = (p.metadata?.name ?? '').toLowerCase()
        const ip = (p.status?.podIP ?? '').toLowerCase()
        const node = (p.spec?.nodeName ?? '').toLowerCase()
        if (!name.includes(q) && !ip.includes(q) && !node.includes(q)) return false
      }
      return true
    })
    if (!sortState) return base
    return base.toSorted((a, b) => comparePodMetric(a, b, metricByKey, sortState.field, sortState.order))
  }, [pods, keyword, statusFilter, sortState, metricByKey])

  const columns: DataColumn<Pod>[] = [
    {
      title: 'Pod 名称',
      key: 'name',
      minWidth: 260,
      render: (_, p) => {
        const pName = p.metadata?.name ?? ''
        const pNs = p.metadata?.namespace ?? ''
        return (
          <span className="cds-copy-trigger" style={{ maxWidth: '100%' }}>
            <Link
              to={`/workloads/pod/${encodeURIComponent(pNs)}/${encodeURIComponent(pName)}`}
              className={`${INFO_LINK} inline-flex min-w-0 max-w-full`}
            >
              <MiddleEllipsisMono text={pName} style={{ fontWeight: 600 }} />
            </Link>
            <CopyButton text={pName} size="xxs" iconOnly revealOnHover />
          </span>
        )
      },
    },
    {
      title: '状态',
      key: 'status',
      width: 168,
      render: (_, p) => {
        const st = podStatus(p)
        const { ready: readyN, total: totalN } = podReadyCounts(p)
        return (
          <div className="flex items-center gap-1.5">
            <Badge tone={tagTone(statusTagColor(st.label))} icon={<Dot color="currentColor" />}>{st.label}</Badge>
            <Mono
              style={{
                fontSize: 12,
                fontWeight: 600,
                color: readyN < totalN ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)',
              }}
            >
              {readyN}/{totalN}
            </Mono>
          </div>
        )
      },
    },
    {
      title: '重启',
      key: 'restarts',
      width: 60,
      align: 'right',
      render: (_, p) => {
        const restarts = podRestartCount(p)
        return (
          <Mono style={{ fontWeight: 600, color: restarts > 0 ? 'var(--cds-error)' : 'var(--cds-text-secondary)' }}>
            {restarts}
          </Mono>
        )
      },
    },
    {
      title: 'Pod IP',
      key: 'podIP',
      width: 136,
      render: (_, p) =>
        p.status?.podIP ? (
          <span className="cds-copy-trigger" style={{ gap: 4 }}>
            <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{p.status.podIP}</Mono>
            <CopyButton text={p.status.podIP} size="xxs" iconOnly revealOnHover />
          </span>
        ) : (
          <Mono style={{ color: 'var(--cds-text-tertiary)' }}>—</Mono>
        ),
    },
    {
      title: '所在节点',
      key: 'node',
      width: 140,
      ellipsis: true,
      render: (_, p) =>
        p.spec?.nodeName ? (
          <Link to={`/nodes/${encodeURIComponent(p.spec.nodeName)}`} className={INFO_LINK}>
            <Mono style={{ fontSize: 12 }}>{p.spec.nodeName}</Mono>
          </Link>
        ) : (
          <Mono style={{ color: 'var(--cds-text-tertiary)' }}>—</Mono>
        ),
    },
    {
      title: 'CPU',
      key: 'cpu',
      width: 120,
      sorter: true,
      sortDirections: ['descend', 'ascend'],
      sortOrder: sortState?.field === 'cpu' ? sortState.order : null,
      render: (_, p) => {
        const m = metricByKey.get(`${p.metadata?.namespace ?? ''}/${p.metadata?.name ?? ''}`)
        const res = podResources(p)
        return <ResourceMeter usage={m?.cpuUsageMilli} request={res.reqCpu} limit={res.limCpu} fmt={fmtCpu} trackBg="var(--cds-surface-3)" />
      },
    },
    {
      title: '内存',
      key: 'memory',
      width: 120,
      sorter: true,
      sortDirections: ['descend', 'ascend'],
      sortOrder: sortState?.field === 'memory' ? sortState.order : null,
      render: (_, p) => {
        const m = metricByKey.get(`${p.metadata?.namespace ?? ''}/${p.metadata?.name ?? ''}`)
        const res = podResources(p)
        return <ResourceMeter usage={m?.memUsageBytes} request={res.reqMem} limit={res.limMem} fmt={fmtMemBytes} trackBg="var(--cds-surface-3)" />
      },
    },
    {
      title: '运行时长',
      key: 'age',
      width: 76,
      align: 'right',
      render: (_, p) => <AgeCell ts={p.metadata?.creationTimestamp} />,
    },
    {
      title: '操作',
      key: 'ops',
      width: ACTION_WIDTH,
      align: 'center',
      render: (_, p) => (
        <span onClick={(e) => e.stopPropagation()} style={{ display: 'inline-flex', justifyContent: 'center' }}>
          <PodActionMenu
            pod={p}
            cluster={cluster ?? ''}
            namespaceFallback={namespace}
            hideOwner
            onOpenLog={onOpenLog}
            onOpenExec={onOpenExec}
            onOpenDump={onOpenDump}
            onDelete={onDelete ? ({ name }) => onDelete(name) : undefined}
          />
        </span>
      ),
    },
  ]

  return (
    <div>
      <div className="flex items-center justify-between gap-2.5 flex-wrap" style={{ marginBottom: 14 }}>
        <div className="flex items-center gap-2 flex-wrap">
          <Input
            allowClear
            prefix={<Search size="1em" style={{ color: 'var(--cds-text-tertiary)' }} />}
            placeholder="搜索 Pod 名称 / IP / 节点…"
            aria-label="搜索 Pod"
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            onClear={() => setKeyword('')}
            className="w-[240px]"
          />
          <StatusFilterPills items={pills} value={statusFilter} onChange={setStatusFilter} />
        </div>
        <div className="flex items-center gap-2.5">
          <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
            共 {filtered.length} / {pods.length} 个 Pod
          </span>
          {onRefresh && (
            <CdsButton size="sm" icon={<RefreshCw size="1em" className={refreshing ? 'animate-spin' : undefined} />} onClick={onRefresh}>
              刷新
            </CdsButton>
          )}
        </div>
      </div>

      {!loading && filtered.length === 0 ? (
        <EmptyState title={keyword || statusFilter !== 'all' ? '未找到匹配的 Pod' : '该工作负载暂无关联 Pod'} />
      ) : (
        <DataTable<Pod>
          tableLayout="fixed"
          data={filtered}
          columns={columns}
          rowKey={(p) => p.metadata?.name ?? ''}
          pagination={false}
          manual
          isInitialLoading={loading}
          skeletonRows={5}
          scroll={{ x: 1140 }}
          onChange={({ sorter }) => {
            const colKey = sorter?.key === 'cpu' || sorter?.key === 'memory' ? sorter.key : undefined
            if (colKey && (sorter?.order === 'ascend' || sorter?.order === 'descend')) {
              setSortState({ field: colKey, order: sorter.order })
            } else {
              setSortState(null)
            }
          }}
        />
      )}
    </div>
  )
}

// ============================ 存储卷 Tab（全类型卷映射 + 关联 PVC 表） ============================
export function StorageTab({
  wl,
  kind,
  name,
  namespace,
  cluster,
  tick,
  refreshToken,
}: {
  wl: WL
  kind: Kind
  name: string
  namespace: string
  cluster: string
  tick: number
  refreshToken: number
}) {
  const pvcs = useApi(
    () => getPVCs({ cluster, namespace }),
    [cluster, namespace, tick, refreshToken],
    { resetKey: `${cluster}/${namespace}` },
  )

  const pSpec = podSpecOf(wl, kind)
  const volumeDiags = useMemo(
    () => extractVolumesDiag(pSpec, namespace, kind === 'statefulset' ? wl.spec?.volumeClaimTemplates : undefined),
    [pSpec, namespace, kind, wl.spec?.volumeClaimTemplates],
  )

  const claimNames = useMemo(() => {
    const s = new Set<string>()
    for (const v of pSpec?.volumes ?? []) {
      if (v.persistentVolumeClaim?.claimName) s.add(v.persistentVolumeClaim.claimName)
    }
    return s
  }, [pSpec])

  const stsPrefixes = useMemo(
    () =>
      kind === 'statefulset'
        ? (wl.spec?.volumeClaimTemplates ?? []).map((t: { metadata?: { name?: string } }) => t.metadata?.name).filter(Boolean)
        : [],
    [kind, wl.spec?.volumeClaimTemplates],
  )

  const matchedPvcs = useMemo(
    () =>
      ((pvcs.data?.items ?? []) as PersistentVolumeClaim[]).filter((p) => {
        const n = p.metadata?.name ?? ''
        if (claimNames.has(n)) return true
        return stsPrefixes.some((pre) => new RegExp(`^${escapeRegExp(`${pre}-${name}`)}-\\d+$`).test(n))
      }),
    [pvcs.data, claimNames, stsPrefixes, name],
  )

  const pvcColumns: DataColumn<PersistentVolumeClaim>[] = [
    {
      title: 'PVC 名称',
      key: 'name',
      width: 240,
      render: (_, p) => (
        <Link to="/storage/persistentvolumeclaims" className={INFO_LINK}>
          <Mono style={{ fontWeight: 600 }}>{p.metadata?.name}</Mono>
        </Link>
      ),
    },
    {
      title: '状态',
      key: 'status',
      width: 120,
      render: (_, p) => (
        <Badge tone={p.status?.phase === 'Bound' ? 'success' : 'warning'} icon={<Dot color="currentColor" />}>
          {p.status?.phase ?? '—'}
        </Badge>
      ),
    },
    {
      title: '绑定 PV',
      key: 'volumeName',
      minWidth: 180,
      render: (_, p) => <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{p.spec?.volumeName || '—'}</Mono>,
    },
    {
      title: '容量',
      key: 'capacity',
      width: 110,
      render: (_, p) => (
        <Mono style={{ fontWeight: 600 }}>
          {p.status?.capacity?.storage ?? p.spec?.resources?.requests?.storage ?? '—'}
        </Mono>
      ),
    },
    {
      title: '访问模式',
      key: 'accessModes',
      width: 140,
      render: (_, p) => <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{(p.spec?.accessModes ?? []).join(', ') || '—'}</Mono>,
    },
    {
      title: '存储类 (StorageClass)',
      key: 'storageClass',
      width: 160,
      render: (_, p) => <Mono style={{ color: 'var(--cds-text-tertiary)' }}>{p.spec?.storageClassName ?? '—'}</Mono>,
    },
    {
      title: '运行时长',
      key: 'age',
      width: 88,
      align: 'right',
      render: (_, p) => <AgeCell ts={p.metadata?.creationTimestamp} />,
    },
  ]

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 22 }}>
      {/* 区块 A：全类型卷声明与容器挂载路径拓扑 */}
      <div>
        <SectionTitle
          extra={
            <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
              共 {volumeDiags.length} 个卷声明
            </span>
          }
        >
          卷与容器挂载映射 (Volumes & Container Mounts)
        </SectionTitle>
        {volumeDiags.length === 0 ? (
          <EmptyState title="未声明任何存储卷或挂载点" />
        ) : (
          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(340px, 1fr))', gap: 12 }}>
            {volumeDiags.map((v) => (
              <div key={v.name} className="cds-subcard" style={{ padding: '13px 15px' }}>
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <div className="flex items-center gap-2">
                    <Badge size="sm" tone={tagTone(VOL_TYPE_COLOR[v.type])}>{v.type}</Badge>
                    <Mono style={{ fontSize: 13, fontWeight: 600 }}>{v.name}</Mono>
                  </div>
                  {v.detail && <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{v.detail}</Mono>}
                </div>

                <div style={{ marginTop: 6, fontSize: 12 }}>
                  <span style={{ color: 'var(--cds-text-tertiary)' }}>来源：</span>
                  {v.linkTo ? (
                    <Link to={v.linkTo} className={INFO_LINK}>
                      <Mono style={{ fontWeight: 600 }}>{v.source}</Mono>
                    </Link>
                  ) : (
                    <Mono style={{ color: 'var(--cds-text-secondary)' }}>{v.source}</Mono>
                  )}
                </div>

                <div
                  style={{
                    marginTop: 10,
                    padding: '8px 10px',
                    borderRadius: 6,
                    background: 'var(--cds-surface-1)',
                  }}
                >
                  {v.mounts.length === 0 ? (
                    <span style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>未被任何容器挂载</span>
                  ) : (
                    <div className="flex flex-col gap-1">
                      {v.mounts.map((m, idx) => (
                        <div key={idx} className="flex items-center justify-between gap-2 flex-wrap">
                          <div className="flex items-center gap-1.5">
                            <Badge size="sm" tone={m.readOnly ? 'warning' : 'success'}>
                              {m.readOnly ? 'RO' : 'RW'}
                            </Badge>
                            <Mono style={{ fontSize: 12, color: 'var(--cds-text-primary)' }}>{m.mountPath}</Mono>
                            {m.subPath && <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>(subPath: {m.subPath})</Mono>}
                          </div>
                          <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                            {m.isInit ? `[Init] ${m.container}` : m.container}
                          </Mono>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              </div>
            ))}
          </div>
        )}
      </div>

      {/* 区块 B：关联持久卷声明 (PVC) 状态表 */}
      <div>
        <SectionTitle
          extra={
            <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
              匹配 {matchedPvcs.length} 个 PVC
            </span>
          }
        >
          关联持久卷声明 (PersistentVolumeClaims)
        </SectionTitle>
        {pvcs.error && !pvcs.data ? (
          <ErrorState message={pvcs.error} />
        ) : !(pvcs.loading && !pvcs.data) && matchedPvcs.length === 0 ? (
          <div className="cds-subcard" style={{ padding: '14px 16px', fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
            该资源未绑定 PersistentVolumeClaim（仅使用 ConfigMap / Secret / emptyDir / hostPath 等非 PVC 卷）
          </div>
        ) : (
          <DataTable<PersistentVolumeClaim>
            data={matchedPvcs}
            columns={pvcColumns}
            rowKey={(p) => p.metadata?.name ?? ''}
            pagination={false}
            isInitialLoading={pvcs.loading && !pvcs.data}
            skeletonRows={3}
            scroll={{ x: 960 }}
          />
        )}
      </div>
    </div>
  )
}

// ============================ DaemonSet 节点覆盖与未调度原因自动诊断 Tab ============================
export function CoverageTab({
  wl,
  pods,
  namespace,
  cluster,
  tick,
  refreshToken,
}: {
  wl: WL
  pods: Pod[]
  namespace: string
  cluster: string
  tick: number
  refreshToken: number
}) {
  const nodes = useApi(() => getAllNodes(cluster), [cluster, tick, refreshToken], { resetKey: cluster })
  const list = useMemo(() => (nodes.data?.items ?? []) as NodeDetail[], [nodes.data])
  const [keyword, setKeyword] = useState('')
  const [statusFilter, setStatusFilter] = useState('all')

  const podByNode = useMemo(() => {
    const m = new Map<string, Pod>()
    for (const p of pods) {
      const n = p.spec?.nodeName
      if (n) m.set(n, p)
    }
    return m
  }, [pods])

  const pills: StatusPillItem[] = useMemo(() => {
    let ready = 0, notready = 0, unscheduled = 0
    for (const n of list) {
      const s = evalNodeState(n, podByNode)
      if (s.bucket === 'ready') ready++
      else if (s.bucket === 'notready') notready++
      else unscheduled++
    }
    return [
      { key: 'all', label: '全部节点', count: list.length },
      { key: 'ready', label: '已就绪', count: ready, tone: 'ok' },
      { key: 'notready', label: '未就绪', count: notready, tone: 'warn' },
      { key: 'unscheduled', label: '未调度', count: unscheduled, tone: 'muted' },
    ]
  }, [list, podByNode])

  const filtered = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    return list.filter((n) => {
      const s = evalNodeState(n, podByNode)
      if (statusFilter !== 'all' && s.bucket !== statusFilter) return false
      if (q) {
        const nName = (n.metadata?.name ?? '').toLowerCase()
        const pName = (s.pod?.metadata?.name ?? '').toLowerCase()
        if (!nName.includes(q) && !pName.includes(q)) return false
      }
      return true
    })
  }, [list, keyword, statusFilter, podByNode])

  if (nodes.error && !nodes.data) return <ErrorState message={nodes.error} />

  const columns: DataColumn<NodeDetail>[] = [
    {
      title: '节点名称',
      key: 'node',
      width: 220,
      ellipsis: true,
      render: (_, n) => {
        const nName = n.metadata?.name ?? ''
        return (
          <Link to={`/nodes/${encodeURIComponent(nName)}`} className={INFO_LINK}>
            <Mono style={{ fontWeight: 600 }}>{nName}</Mono>
          </Link>
        )
      },
    },
    {
      title: '调度状态',
      key: 'scheduled',
      width: 120,
      render: (_, n) => {
        const s = evalNodeState(n, podByNode)
        return (
          <Badge tone={tagTone(s.status)} icon={<Dot color="currentColor" />}>
            {s.scheduled ? (s.ready ? '已就绪' : '未就绪') : '未调度'}
          </Badge>
        )
      },
    },
    {
      title: '关联 Pod',
      key: 'pod',
      minWidth: 280,
      render: (_, n) => {
        const pod = evalNodeState(n, podByNode).pod
        const pName = pod?.metadata?.name
        return pName ? (
          <span className="cds-copy-trigger" style={{ maxWidth: '100%' }}>
            <Link
              to={`/workloads/pod/${encodeURIComponent(namespace)}/${encodeURIComponent(pName)}`}
              className={`${INFO_LINK} inline-flex min-w-0 max-w-full`}
            >
              <MiddleEllipsisMono text={pName} style={{ fontWeight: 600 }} />
            </Link>
            <CopyButton text={pName} size="xxs" iconOnly revealOnHover />
          </span>
        ) : (
          <Mono style={{ color: 'var(--cds-text-tertiary)' }}>—</Mono>
        )
      },
    },
    {
      title: '诊断说明 / 未调度原因',
      key: 'diag',
      width: 340,
      render: (_, n) => {
        const s = evalNodeState(n, podByNode)
        if (s.scheduled && s.pod) {
          const ps = podStatus(s.pod)
          return (
            <div className="flex items-center gap-2">
              <Badge tone={tagTone(statusTagColor(ps.label))}>{ps.label}</Badge>
              <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                IP: {s.pod.status?.podIP ?? '—'}
              </Mono>
            </div>
          )
        }
        const diag = diagnoseUnscheduledNode(n, wl)
        return (
          <div className="flex items-center gap-2 flex-wrap">
            <Badge tone={tagTone(diag.tone)}>{diag.reason}</Badge>
            <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{diag.detail}</Mono>
          </div>
        )
      },
    },
  ]

  return (
    <div>
      <div className="flex items-center justify-between gap-2.5 flex-wrap" style={{ marginBottom: 14 }}>
        <div className="flex items-center gap-2 flex-wrap">
          <Input
            allowClear
            prefix={<Search size="1em" style={{ color: 'var(--cds-text-tertiary)' }} />}
            placeholder="搜索节点或 Pod 名称…"
            aria-label="搜索节点或 Pod"
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            onClear={() => setKeyword('')}
            className="w-[220px]"
          />
          <StatusFilterPills items={pills} value={statusFilter} onChange={setStatusFilter} />
        </div>
      </div>
      <DataTable<NodeDetail>
        tableLayout="fixed"
        data={filtered}
        columns={columns}
        rowKey={(n) => n.metadata?.name ?? ''}
        pagination={false}
        isInitialLoading={nodes.loading && !nodes.data}
        skeletonRows={6}
        scroll={{ x: 960 }}
      />
    </div>
  )
}
