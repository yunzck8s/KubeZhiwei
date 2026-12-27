import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { Search } from 'lucide-react'
import { applyYaml, deletePod } from '../../api/k8s'
import type { Pod, PodMetric } from '../../api/types'
import { ResourceMeter } from '../../components/ResourceMeter'
import { ACTION_WIDTH, AGE_WIDTH, AgeCell } from '../../components/list'
import { ConfirmationDialog, CopyButton, EmptyState, MiddleEllipsisMono, Mono } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Input } from '../../components/ui/input'
import { Pagination } from '../../components/ui/pagination'
import { Select } from '../../components/ui/select'
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { useMessage } from '../../components/ui/use-message'
import { comparePodMetric, fmtCpu, fmtMemBytes, podResources } from '../../lib/metrics'
import type { MetricSortField, MetricSortOrder } from '../../lib/metrics'
import { podRestartCount, podStatus } from '../../lib/pod'
import { statusTagColor } from '../../lib/status'
import { PodActionMenu } from '../workloads/PodActionMenu'
import {
  PodDumpDrawer,
  PodLogsDrawer,
  PodTerminalDrawer,
  ResourceEventsDrawer,
  YamlEditDrawer,
} from '../workloads/PodRightDrawers'
import { doesDeleteTargetMatchRightPane } from '../workloads/podActionsModel'
import type { RightPaneState } from '../workloads/podActionsModel'
import { INFO_LINK, tagTone } from '../workload-detail/detailShared'

const MONO = "'JetBrains Mono', monospace"

const POD_DRAWER_TITLE: Record<string, string> = {
  logs: '实时日志',
  terminal: '容器终端',
  events: 'Pod 事件',
  yaml: '查看 / 编辑 YAML',
  dump: '触发堆内存转储',
}

export function NodePodsTab({
  cluster,
  pods,
  loading,
  metricByKey,
  cpuCapMilli,
  cpuAllocMilli,
  memCapBytes,
  memAllocBytes,
  onMutated,
}: {
  cluster: string
  pods: Pod[]
  loading: boolean
  metricByKey: ReadonlyMap<string, PodMetric>
  cpuCapMilli?: number
  cpuAllocMilli?: number
  memCapBytes?: number
  memAllocBytes?: number
  onMutated: () => void
}) {
  const message = useMessage()
  const [keyword, setKeyword] = useState('')
  const [nsFilter, setNsFilter] = useState<string>('all')
  const [statusFilter, setStatusFilter] = useState<string>('all')
  const [sortState, setSortState] = useState<{ field: MetricSortField; order: MetricSortOrder } | null>(null)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(10)
  const [podPane, setPodPane] = useState<RightPaneState>(null)
  // 关闭动画期间保留最后一次的面板内容，避免抽屉滑出时先变空白
  const [lastPane, setLastPane] = useState<RightPaneState>(null)
  if (podPane && podPane !== lastPane) setLastPane(podPane)
  const pane = podPane ?? lastPane
  const [delPod, setDelPod] = useState<{ name: string; namespace: string } | null>(null)
  const [busy, setBusy] = useState(false)

  function flash(msg: string, tone: 'ok' | 'err') {
    if (tone === 'ok') message.success(msg)
    else message.error(msg)
  }

  async function confirmYaml(draft: string) {
    if (podPane?.kind !== 'yaml') return
    setBusy(true)
    try {
      const resp = await applyYaml(draft, cluster)
      const first = resp.results?.[0]
      if (!first) throw new Error('后端未返回应用结果')
      if (first.action === 'failed') throw new Error(first.error ?? '应用失败')
      message.success(`已应用 ${podPane.name} 的 YAML`)
      setPodPane(null)
      onMutated()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  async function confirmDeletePod() {
    if (!delPod) return
    const target = delPod
    setBusy(true)
    try {
      await deletePod(target.name, target.namespace, cluster)
      message.success(`已删除 Pod ${target.name}`)
      setDelPod(null)
      if (doesDeleteTargetMatchRightPane(podPane, 'pod', target.name, target.namespace)) {
        setPodPane(null)
      }
      onMutated()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  const nsOptions = useMemo(() => {
    const set = new Set<string>()
    for (const p of pods) {
      if (p.metadata?.namespace) set.add(p.metadata.namespace)
    }
    return [
      { value: 'all', label: `全部命名空间 (${pods.length})` },
      ...Array.from(set)
        .sort()
        .map((ns) => ({ value: ns, label: ns })),
    ]
  }, [pods])

  const statusOptions = useMemo(() => {
    const set = new Set<string>()
    for (const p of pods) set.add(podStatus(p).label)
    return [
      { value: 'all', label: '全部状态' },
      ...Array.from(set).map((s) => ({ value: s, label: s })),
    ]
  }, [pods])

  const filtered = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    return pods.filter((p) => {
      if (nsFilter !== 'all' && p.metadata?.namespace !== nsFilter) return false
      if (statusFilter !== 'all' && podStatus(p).label !== statusFilter) return false
      if (q) {
        const name = (p.metadata?.name ?? '').toLowerCase()
        const ip = (p.status?.podIP ?? '').toLowerCase()
        if (!name.includes(q) && !ip.includes(q)) return false
      }
      return true
    })
  }, [pods, keyword, nsFilter, statusFilter])

  const sortedFiltered = useMemo(() => {
    if (!sortState) return filtered
    return filtered.toSorted((a, b) =>
      comparePodMetric(a, b, metricByKey, sortState.field, sortState.order),
    )
  }, [filtered, metricByKey, sortState])

  if (!loading && pods.length === 0) return <EmptyState title="该节点上暂无 Pod" />

  const maxPage = Math.max(1, Math.ceil(sortedFiltered.length / pageSize))
  const curPage = Math.min(page, maxPage)
  const paged = sortedFiltered.slice((curPage - 1) * pageSize, curPage * pageSize)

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
              <MiddleEllipsisMono text={pName} style={{ fontSize: 13, fontWeight: 600 }} />
            </Link>
            <CopyButton text={pName} size="xxs" iconOnly revealOnHover />
          </span>
        )
      },
    },
    {
      title: '命名空间',
      key: 'namespace',
      width: 150,
      ellipsis: true,
      render: (_, p) => <Mono style={{ color: 'var(--cds-text-tertiary)', fontSize: 12, fontWeight: 600 }}>{p.metadata?.namespace}</Mono>,
    },
    {
      title: '状态',
      key: 'status',
      width: 130,
      render: (_, p) => <Badge tone={tagTone(statusTagColor(podStatus(p).label))}>{podStatus(p).label}</Badge>,
    },
    {
      title: 'CPU',
      key: 'cpu',
      width: 148,
      sorter: true,
      sortDirections: ['descend', 'ascend'],
      sortOrder: sortState?.field === 'cpu' ? sortState.order : null,
      render: (_, p) => {
        const m = metricByKey.get(`${p.metadata?.namespace ?? ''}/${p.metadata?.name ?? ''}`)
        const res = podResources(p)
        return (
          <ResourceMeter
            usage={m?.cpuUsageMilli}
            request={res.reqCpu}
            limit={res.limCpu}
            fmt={fmtCpu}
            showHostShare
            hostCapacity={cpuCapMilli}
            hostAllocatable={cpuAllocMilli}
          />
        )
      },
    },
    {
      title: '内存',
      key: 'memory',
      width: 148,
      sorter: true,
      sortDirections: ['descend', 'ascend'],
      sortOrder: sortState?.field === 'memory' ? sortState.order : null,
      render: (_, p) => {
        const m = metricByKey.get(`${p.metadata?.namespace ?? ''}/${p.metadata?.name ?? ''}`)
        const res = podResources(p)
        return (
          <ResourceMeter
            usage={m?.memUsageBytes}
            request={res.reqMem}
            limit={res.limMem}
            fmt={fmtMemBytes}
            showHostShare
            hostCapacity={memCapBytes}
            hostAllocatable={memAllocBytes}
          />
        )
      },
    },
    {
      title: 'Pod IP',
      key: 'podIP',
      width: 144,
      render: (_, p) =>
        p.status?.podIP ? (
          <span className="cds-copy-trigger" style={{ gap: 4 }}>
            <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{p.status.podIP}</Mono>
            <CopyButton text={p.status.podIP} size="xxs" iconOnly revealOnHover />
          </span>
        ) : (
          <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>—</Mono>
        ),
    },
    {
      title: '重启',
      key: 'restarts',
      width: 80,
      align: 'right',
      render: (_, p) => {
        const restarts = podRestartCount(p)
        return (
          <span className="tabular-nums" style={{ fontFamily: MONO, fontWeight: 500, color: restarts > 0 ? 'var(--cds-error)' : 'var(--cds-text-secondary)' }}>{restarts}</span>
        )
      },
    },
    {
      title: '运行时长',
      key: 'age',
      width: AGE_WIDTH,
      align: 'right',
      render: (_, p) => <AgeCell ts={p.metadata?.creationTimestamp} />,
    },
    {
      title: '操作',
      key: 'ops',
      width: ACTION_WIDTH,
      align: 'center',
      fixed: 'right',
      render: (_, p) => (
        <span onClick={(e) => e.stopPropagation()} style={{ display: 'inline-flex', justifyContent: 'center' }}>
          <PodActionMenu
            pod={p}
            cluster={cluster}
            hideNode
            onOpenPane={setPodPane}
            onDelete={setDelPod}
          />
        </span>
      ),
    },
  ]

  const drawerWidth =
    pane?.kind === 'yaml' || pane?.kind === 'logs' || pane?.kind === 'terminal'
      ? 780
      : pane?.kind === 'events'
        ? 640
        : 480
  // 日志 / 终端抽屉自带内边距与滚动，面板本身不留白（迁移前 Drawer body padding 0）
  const flush = pane?.kind === 'logs' || pane?.kind === 'terminal'

  return (
    <div>
      <div style={{ display: 'flex', alignItems: 'center', gap: 10, marginBottom: 14, flexWrap: 'wrap' }}>
        <Input
          allowClear
          prefix={<Search size="1em" style={{ color: 'var(--cds-text-muted)' }} />}
          placeholder="搜索 Pod 名称 / Pod IP"
          aria-label="搜索 Pod"
          value={keyword}
          onChange={(e) => {
            setKeyword(e.target.value)
            setPage(1)
          }}
          onClear={() => {
            setKeyword('')
            setPage(1)
          }}
          className="w-[240px]"
        />
        <div className="w-[200px]">
          <Select
            aria-label="命名空间筛选"
            value={nsFilter}
            options={nsOptions}
            onValueChange={(v) => {
              if (v) setNsFilter(String(v))
              setPage(1)
            }}
          />
        </div>
        <div className="w-[150px]">
          <Select
            aria-label="状态筛选"
            value={statusFilter}
            options={statusOptions}
            onValueChange={(v) => {
              if (v) setStatusFilter(String(v))
              setPage(1)
            }}
          />
        </div>
      </div>
      <DataTable<Pod>
        tableLayout="fixed"
        columns={columns}
        data={paged}
        rowKey={(p) => `${p.metadata?.namespace}/${p.metadata?.name}`}
        pagination={false}
        manual
        isInitialLoading={loading}
        skeletonRows={6}
        scroll={{ x: 1208 }}
        onChange={({ sorter }) => {
          const colKey = sorter?.key === 'cpu' || sorter?.key === 'memory' ? sorter.key : undefined
          if (colKey && (sorter?.order === 'ascend' || sorter?.order === 'descend')) {
            setSortState({ field: colKey, order: sorter.order })
          } else {
            setSortState(null)
          }
          setPage(1)
        }}
      />
      {!loading && sortedFiltered.length > 0 && (
        <div
          style={{
            borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            paddingTop: 14,
            marginTop: 4,
            display: 'flex',
            justifyContent: 'flex-end',
          }}
        >
          <Pagination
            current={curPage}
            pageSize={pageSize}
            total={sortedFiltered.length}
            showSizeChanger
            pageSizeOptions={[10, 20, 50, 100]}
            showTotal={(t) => `共 ${t} 个 Pod`}
            onChange={(p, ps) => {
              if (ps !== pageSize) {
                setPageSize(ps)
                setPage(1)
              } else {
                setPage(p)
              }
            }}
          />
        </div>
      )}

      <Sheet
        open={podPane !== null}
        onOpenChange={(next) => {
          if (!next) setPodPane(null)
        }}
      >
        <SheetContent width={drawerWidth} className={flush ? 'gap-0 p-0' : undefined}>
          {pane && (
            <>
              <SheetHeader className={flush ? 'px-4 pb-3 pt-4' : undefined}>
                <SheetTitle>{POD_DRAWER_TITLE[pane.kind] ?? 'Pod 操作'}</SheetTitle>
                <SheetDescription>
                  Pod · {pane.namespace}/{pane.name}
                </SheetDescription>
              </SheetHeader>
              <SheetBody className={flush ? 'flex flex-col overflow-hidden' : undefined}>
                {pane.kind === 'logs' ? (
                  <PodLogsDrawer
                    key={`${pane.namespace}/${pane.name}`}
                    name={pane.name}
                    namespace={pane.namespace}
                    cluster={cluster}
                    pod={pane.pod}
                    containers={pane.containers}
                    defaultPrevious={pane.defaultPrevious}
                    triggerKey={pane.triggerKey}
                  />
                ) : pane.kind === 'terminal' ? (
                  <PodTerminalDrawer
                    key={`${pane.namespace}/${pane.name}`}
                    name={pane.name}
                    namespace={pane.namespace}
                    cluster={cluster}
                    pod={pane.pod}
                    containers={pane.containers}
                  />
                ) : pane.kind === 'events' ? (
                  <ResourceEventsDrawer
                    key={`${pane.resourceKind ?? 'pod'}/${pane.namespace}/${pane.name}`}
                    resourceKind={pane.resourceKind ?? 'pod'}
                    name={pane.name}
                    namespace={pane.namespace}
                    cluster={cluster}
                  />
                ) : pane.kind === 'yaml' ? (
                  <YamlEditDrawer
                    key={`${pane.resourceKind}/${pane.namespace}/${pane.name}`}
                    resourceKind={pane.resourceKind}
                    name={pane.name}
                    namespace={pane.namespace}
                    cluster={cluster}
                    raw={pane.raw}
                    busy={busy}
                    onApply={confirmYaml}
                  />
                ) : pane.kind === 'dump' ? (
                  <PodDumpDrawer
                    key={`${pane.namespace}/${pane.name}`}
                    pod={pane.pod}
                    cluster={cluster}
                    onToast={flash}
                  />
                ) : null}
              </SheetBody>
            </>
          )}
        </SheetContent>
      </Sheet>

      {delPod && (
        <ConfirmationDialog
          open
          title="删除 Pod"
          onClose={() => setDelPod(null)}
          confirmLabel="删除"
          cancelLabel="取消"
          variant="danger"
          confirmLoading={busy}
          onConfirm={() => void confirmDeletePod()}
        >
          <div
            className="flex items-center gap-2"
            style={{
              padding: '9px 13px',
              background: 'var(--cds-tint-error)',
              borderRadius: 8,
              marginBottom: 12,
            }}
          >
            <Mono style={{ flex: 1, fontWeight: 600, color: 'var(--cds-error)', wordBreak: 'break-all' }}>{delPod.name}</Mono>
            <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{delPod.namespace}</Mono>
          </div>
          <Alert tone="warning" showIcon title="删除后由控制器重建（如属于某个工作负载）" />
        </ConfirmationDialog>
      )}
    </div>
  )
}
