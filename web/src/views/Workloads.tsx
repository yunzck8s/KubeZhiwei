import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Navigate, useNavigate, useParams } from 'react-router-dom'
import { useApp } from '../context/AppContext'
import { useOptionalAuth } from '../context/AuthContext'
import { useApi } from '../hooks/useApi'
import { useDebouncedValue } from '../hooks/useDebouncedValue'
import { applyWorkloadYaml, applyYaml, getCronJobs, getDaemonSets, getDeployments, getJobs, getPodMetrics, getPods, getStatefulSets, restartDeployment, restartWorkload, scaleWorkload, suspendCronJob, triggerCronJob, triggerJob, updateDeployImage } from '../api/k8s'
import type { CronJob, DaemonSet, Deployment, Job, Pod, StatefulSet } from '../api/types'
import { EmptyState, ErrorState, SplitWorkbench, useCdsConfirm } from '../components/ui'
import { useMessage } from '../components/ui/use-message'
import { BatchBar, ListCard, ResourceToolbar } from '../components/list'
import type { StatusPillItem } from '../components/list'
import type { ScopeLevel } from '../lib/rbac'
import { paginateClient } from '../lib/clientPaging'
import { isPodTransitioning, isWorkloadTransitioning } from '../lib/status'
import { ControllerActionMenu } from './workloads/ControllerActionMenu'
import { PodActionMenu } from './workloads/PodActionMenu'
import {
  CronJobDetailDrawer,
  JobDetailDrawer,
  PodDumpDrawer,
  PodLogsDrawer,
  PodTerminalDrawer,
  ResourceEventsDrawer,
  YamlEditDrawer,
} from './workloads/PodRightDrawers'
import type { ControllerKind, ControllerResource } from './workloads/controllerActionsModel'
import { doesDeleteTargetMatchRightPane } from './workloads/podActionsModel'
import type { RightPaneState } from './workloads/podActionsModel'
import { DeleteConfirm, ImageModal, ScaleModal } from './workloads/WorkloadDialogs'
import { WorkloadsPager, WorkloadsTable } from './workloads/WorkloadsTable'
import type { PodSort } from './workloads/WorkloadsTable'
import { buildWorkloadRows } from './workloads/workloadRows'
import { useWorkloadsPolling } from './workloads/useWorkloadsPolling'
import {
  CREATE_META,
  DEL_IMPACT,
  DEL_KIND_LABEL,
  DELETE_API,
  DETAIL_KIND,
  LABEL,
  TRAILING_COLS,
  buildStatusPills,
  filterRowsByStatus,
} from './workloads/workloadsListModel'
import type { DelKind, Row, TabKey } from './workloads/workloadsListModel'

export { ImageModal, ScaleModal } from './workloads/WorkloadDialogs'

export function Workloads() {
  const { cluster, namespace, refreshToken } = useApp()
  const auth = useOptionalAuth()
  const navigate = useNavigate()
  const message = useMessage()
  const confirm = useCdsConfirm()
  const hasPermission = useCallback(
    (perm: string | string[], targetNs?: string, scopeLevel: ScopeLevel = 'namespace') =>
      auth?.me ? auth.canAccess(perm, { cluster, namespace: targetNs ?? namespace, scopeLevel }) : false,
    [auth, cluster, namespace],
  )
  // 类型来自路由段；非法值先按默认类型跑完 hooks，再在渲染处重定向（早退会破坏 hooks 顺序，
  // 且 fallback 与重定向目标同为 pods，这一轮拉取不浪费）
  const rawType = useParams().type
  const tab: TabKey = rawType && rawType in LABEL ? (rawType as TabKey) : 'pods'
  const [rightPaneState, setRightPaneState] = useState<RightPaneState>(null)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(15)
  const [keyword, setKeyword] = useState('')
  const [delTarget, setDelTarget] = useState<{ kind: DelKind; name: string; namespace: string } | null>(null)
  const [scaleTarget, setScaleTarget] = useState<{ kind: 'deployment' | 'statefulset'; name: string; namespace: string; replicas: number } | null>(null)
  const [imageTarget, setImageTarget] = useState<{ name: string; namespace: string; image: string } | null>(null)
  const [batchDel, setBatchDel] = useState<{ kind: 'pod' | 'deployment'; list: { name: string; namespace: string }[] } | null>(null)
  // 多选（仅 pods/deployments tab）：键为 namespace/name；翻页/搜索/切 tab/刷新时清空
  const [checked, setChecked] = useState<Set<string>>(new Set())
  const [statusFilter, setStatusFilter] = useState('all')
  const [podSort, setPodSort] = useState<PodSort | null>(null)
  const [busy, setBusy] = useState(false)

  const { localTick, metricsTick, manualSpinTick, bumpLocal, setTransitioning } = useWorkloadsPolling(tab)

  // 类型 / 集群 / 命名空间变化时：在 useDebouncedValue 与 useApi 求值前同步重置筛选与页码，同时收起抽屉
  const envKey = `${tab}/${cluster}/${namespace}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setKeyword('')
    setStatusFilter('all')
    setPodSort(null)
    setPage(1)
    setChecked(new Set())
    setRightPaneState(null)
  }

  const debounced = useDebouncedValue(keyword)
  const ctx = { cluster, namespace }

  function flash(msg: string, tone: 'ok' | 'err') {
    if (tone === 'ok') message.success(msg)
    else message.error(msg)
  }
  // 确认删除：成功后触发局部快档静默刷新，并同步收起指向同一资源的右侧抽屉
  async function confirmDelete() {
    if (!delTarget) return
    setBusy(true)
    try {
      await DELETE_API[delTarget.kind](delTarget.name, delTarget.namespace, cluster)
      flash(`已删除 ${delTarget.name}`, 'ok')
      if (doesDeleteTargetMatchRightPane(rightPaneState, delTarget.kind, delTarget.name, delTarget.namespace)) {
        setRightPaneState(null)
      }
      setDelTarget(null)
      bumpLocal()
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }
  // 扩缩容确认：成功后局部快档跟踪收敛
  async function confirmScale(num: number) {
    if (!scaleTarget) return
    setBusy(true)
    try {
      await scaleWorkload(scaleTarget.kind, scaleTarget.name, num, scaleTarget.namespace, cluster)
      flash(`已调整 ${scaleTarget.name} 副本数为 ${num}`, 'ok')
      setScaleTarget(null)
      bumpLocal()
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }
  // 改镜像确认：imageTag 仅 tag（后端保留镜像名，仅替换 tag）
  async function confirmImage(tag: string) {
    if (!imageTarget) return
    setBusy(true)
    try {
      await updateDeployImage(imageTarget.name, tag, imageTarget.namespace, cluster)
      flash(`已更新 ${imageTarget.name} 镜像 tag 为 ${tag}`, 'ok')
      setImageTarget(null)
      bumpLocal()
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }
  // 批量删除确认：逐条调用，全部完成后汇总成功数并刷新
  async function confirmBatchDelete() {
    if (!batchDel) return
    setBusy(true)
    let ok = 0
    const deleted: { name: string; namespace: string }[] = []
    for (const it of batchDel.list) {
      try {
        await DELETE_API[batchDel.kind](it.name, it.namespace, cluster)
        ok++
        deleted.push(it)
      } catch {
        /* 单条失败不中断，汇总时体现 */
      }
    }
    if (deleted.some((it) => doesDeleteTargetMatchRightPane(rightPaneState, batchDel.kind, it.name, it.namespace))) {
      setRightPaneState(null)
    }
    const totalN = batchDel.list.length
    flash(`批量删除完成：成功 ${ok}/${totalN}`, ok === totalN ? 'ok' : 'err')
    setBatchDel(null)
    setBusy(false)
    bumpLocal()
  }
  // 批量重启（滚动重启）：逐条调用，全部完成后汇总成功数并刷新
  async function batchRestart(list: { name: string; namespace: string }[]) {
    setBusy(true)
    let ok = 0
    for (const it of list) {
      try {
        await restartDeployment(it.name, it.namespace, cluster)
        ok++
      } catch {
        /* 单条失败不中断，汇总时体现 */
      }
    }
    flash(`批量重启完成：成功 ${ok}/${list.length}`, ok === list.length ? 'ok' : 'err')
    setBusy(false)
    bumpLocal()
  }
  // Job 重跑：以该 Job 为模板立即新建 Job，toast 新 Job 名
  async function rerunJob(name: string, ns: string) {
    setBusy(true)
    try {
      const resp = await triggerJob(name, ns, cluster)
      flash(`已触发重跑，新 Job：${resp.name}`, 'ok')
      bumpLocal()
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }
  // CronJob 立即触发一次（按 jobTemplate 新建 Job），toast 新 Job 名
  async function fireCronJob(name: string, ns: string) {
    setBusy(true)
    try {
      const resp = await triggerCronJob(name, ns, cluster)
      flash(`已触发 ${name}，新 Job：${resp.name}`, 'ok')
      bumpLocal()
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }
  // CronJob 暂停/恢复：按当前 suspend 状态取反
  async function toggleCronSuspend(c: CronJob) {
    const name = c.metadata?.name ?? ''
    const ns = c.metadata?.namespace ?? ''
    const next = c.spec?.suspend !== true
    setBusy(true)
    try {
      await suspendCronJob(name, next, ns, cluster)
      flash(next ? `已暂停 ${name}` : `已恢复 ${name}`, 'ok')
      bumpLocal(4_000)
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }
  // 单个工作负载滚动重启（deployment / statefulset / daemonset）：confirm 确认后调用，成功局部快档刷新
  function restartOne(kind: 'deployment' | 'statefulset' | 'daemonset', name: string, ns: string) {
    confirm({
      title: `滚动重启 ${ns}/${name}`,
      description: '确认重启该工作负载？将触发 Pod 滚动重建更新。',
      confirmLabel: '确认重启',
      cancelLabel: '取消',
      onConfirm: async () => {
        setBusy(true)
        try {
          await restartWorkload(kind, name, ns, cluster)
          flash(`已触发 ${name} 滚动重启`, 'ok')
          bumpLocal()
        } catch (e) {
          flash((e as Error).message, 'err')
        } finally {
          setBusy(false)
        }
      },
    })
  }
  // YAML 应用：Deployment/StatefulSet/DaemonSet 走 applyWorkloadYaml，Pod/Job/CronJob 走通用 applyYaml，成功后关闭抽屉并刷新
  async function confirmYaml(draft: string) {
    if (rightPaneState?.kind !== 'yaml') return
    setBusy(true)
    try {
      if (
        rightPaneState.resourceKind === 'deployment' ||
        rightPaneState.resourceKind === 'statefulset' ||
        rightPaneState.resourceKind === 'daemonset'
      ) {
        await applyWorkloadYaml(rightPaneState.resourceKind, rightPaneState.name, rightPaneState.namespace, draft, cluster)
      } else {
        const resp = await applyYaml(draft, cluster)
        const first = resp.results?.[0]
        if (!first) throw new Error('后端未返回应用结果')
        if (first.action === 'failed') throw new Error(first.error ?? '应用失败')
      }
      flash(`已应用 ${rightPaneState.name} 的 YAML`, 'ok')
      setRightPaneState(null)
      bumpLocal()
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }

  const resetKey = `${cluster}/${namespace}`

  // limit<=0：后端返回全量；名称与 Pod 指标排序仍走后端，状态胶囊计数、筛选与分页在前端完成。
  const deploys = useApi(
    () => getDeployments(ctx, debounced, 1, 0),
    [cluster, namespace, refreshToken, localTick, debounced],
    { enabled: tab === 'deployments', resetKey },
  )
  const sts = useApi(
    () => getStatefulSets(ctx, debounced, 1, 0),
    [cluster, namespace, refreshToken, localTick, debounced],
    { enabled: tab === 'statefulsets', resetKey },
  )
  const ds = useApi(
    () => getDaemonSets(ctx, debounced, 1, 0),
    [cluster, namespace, refreshToken, localTick, debounced],
    { enabled: tab === 'daemonsets', resetKey },
  )
  const pods = useApi(
    () =>
      getPods(
        ctx,
        debounced,
        1,
        0,
        podSort ? { sortBy: podSort.field, sortOrder: podSort.order } : undefined,
      ),
    [cluster, namespace, refreshToken, localTick, debounced, podSort?.field, podSort?.order],
    { enabled: tab === 'pods', resetKey },
  )
  const jobs = useApi(
    () => getJobs(ctx, debounced, 1, 0),
    [cluster, namespace, refreshToken, localTick, debounced],
    { enabled: tab === 'jobs', resetKey },
  )
  const cronjobs = useApi(
    () => getCronJobs(ctx, debounced, 1, 0),
    [cluster, namespace, refreshToken, localTick, debounced],
    { enabled: tab === 'cronjobs', resetKey },
  )
  // Pod 实时指标（metrics-server）：仅在稳态 10s 档或手动刷新时拉取，避免 2s 滚动快档高频打 metrics-server
  const podMetrics = useApi(
    () => getPodMetrics(ctx),
    [cluster, namespace, refreshToken, metricsTick, podSort?.field, podSort?.order],
    { enabled: tab === 'pods', resetKey },
  )
  const metricByKey = useMemo(
    () => new Map((podMetrics.data ?? []).map((m) => [`${m.namespace}/${m.name}`, m])),
    [podMetrics.data],
  )

  const active = { deployments: deploys, statefulsets: sts, daemonsets: ds, pods, jobs, cronjobs }[tab]

  const hasTransitioningRow = useMemo(() => {
    if (tab === 'deployments') {
      return ((deploys.data?.items ?? []) as Deployment[]).some((d) => isWorkloadTransitioning('deployment', d))
    }
    if (tab === 'statefulsets') {
      return ((sts.data?.items ?? []) as StatefulSet[]).some((s) => isWorkloadTransitioning('statefulset', s))
    }
    if (tab === 'daemonsets') {
      return ((ds.data?.items ?? []) as DaemonSet[]).some((d) => isWorkloadTransitioning('daemonset', d))
    }
    if (tab === 'pods') {
      return ((pods.data?.items ?? []) as Pod[]).some((p) => isPodTransitioning(p))
    }
    if (tab === 'jobs') {
      return ((jobs.data?.items ?? []) as Job[]).some((j) => (j.status?.active ?? 0) > 0)
    }
    return false
  }, [tab, deploys.data, sts.data, ds.data, pods.data, jobs.data])

  useEffect(() => {
    setTransitioning(hasTransitioningRow)
  }, [hasTransitioningRow, setTransitioning])


  const rows: Row[] = useMemo(
    () => buildWorkloadRows(tab, { deploys: deploys.data, sts: sts.data, ds: ds.data, pods: pods.data, jobs: jobs.data, cronjobs: cronjobs.data }, metricByKey),
    [tab, deploys.data, sts.data, ds.data, pods.data, jobs.data, cronjobs.data, metricByKey],
  )

  const statusPills: StatusPillItem[] = useMemo(() => buildStatusPills(rows, tab), [rows, tab])
  const filteredRows = useMemo(() => filterRowsByStatus(rows, statusFilter, tab), [rows, statusFilter, tab])

  const paged = paginateClient(filteredRows, page, pageSize)
  if (!active.loading && paged.page !== page) {
    setPage(paged.page)
  }
  const total = paged.total

  // ===== 多选（仅 pods / deployments tab 展示多选列）=====
  // 多选列只服务于批量写操作（重启 / 删除），按 RBAC 细粒度权限控制
  const batchPerm = tab === 'pods' ? 'pod.write' : 'workload.write'
  const selectable = (tab === 'pods' || tab === 'deployments') && hasPermission(batchPerm, namespace, 'namespace')
  const rowKey = (r: Row) => `${r.namespace}/${r.name}`
  const checkedRows = paged.items.filter((r) => checked.has(rowKey(r)))

  const rightOpen = Boolean(rightPaneState)
  const listPaneRef = useRef<HTMLDivElement | null>(null)
  const [compactPane, setCompactPane] = useState(false)
  useEffect(() => {
    const el = listPaneRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const update = (w: number) => setCompactPane(w > 0 && w <= 680)
    update(el.getBoundingClientRect().width)
    const ro = new ResizeObserver((entries) => {
      const entry = entries[0]
      if (entry) update(entry.contentRect.width)
    })
    ro.observe(el)
    return () => ro.disconnect()
  }, [tab])

  // 当前 tab 的详情页 kind 与删除 kind（六类资源均有「操作」列）
  const detailKind = DETAIL_KIND[tab]
  const delKind: DelKind = (detailKind ?? (tab === 'jobs' ? 'job' : 'cronjob')) as DelKind
  const trailing = TRAILING_COLS[tab]
  // 仅当右侧检视面板开启且左栏被压缩至 <= 680px 时，在 JS 层同步剔除「镜像 / 运行时长」次要列；
  // 严禁在 tableLayout="fixed" 表格上使用 CSS display:none（会导致 <colgroup> 与 <th>/<td> 错位、操作列宽度畸变）。
  const isCompactSplit = rightOpen && compactPane
  const visibleTrailing = trailing
    .map((c, cellIndex) => ({ ...c, cellIndex }))
    .filter((c) => !isCompactSplit || (c.title !== '运行时长' && c.title !== '镜像'))
  const renderActions = (r: Row) =>
    tab === 'pods' ? (
      <PodActionMenu
        pod={r.raw as Pod}
        cluster={cluster}
        onOpenPane={setRightPaneState}
        onDelete={(target) => setDelTarget({ kind: 'pod', name: target.name, namespace: target.namespace })}
      />
    ) : (
      <ControllerActionMenu
        kind={delKind as ControllerKind}
        resource={r.raw as ControllerResource}
        cluster={cluster}
        busy={busy}
        onOpenPane={setRightPaneState}
        onScale={setScaleTarget}
        onEditImage={setImageTarget}
        onRestart={({ kind: k, name, namespace: ns }) => restartOne(k, name, ns)}
        onTriggerJob={({ name, namespace: ns }) => void rerunJob(name, ns)}
        onTriggerCronJob={({ name, namespace: ns }) => void fireCronJob(name, ns)}
        onToggleCronSuspend={(cj) => void toggleCronSuspend(cj)}
        onDelete={({ kind: k, name, namespace: ns }) => setDelTarget({ kind: k, name, namespace: ns })}
      />
    )

  // 行点击：有详情页的类型进详情页，Jobs 开 Job 抽屉，CronJobs 开简易抽屉
  const openRow = (r: Row) => {
    const kind = DETAIL_KIND[tab]
    if (kind) navigate(`/workloads/${kind}/${encodeURIComponent(r.namespace)}/${encodeURIComponent(r.name)}`)
    else if (tab === 'jobs') setRightPaneState({ kind: 'job', name: r.name, namespace: r.namespace })
    else setRightPaneState({ kind: 'detail', name: r.name, namespace: r.namespace, raw: r.raw })
  }
  const isInitialLoading = active.loading && !active.data
  const createMeta = CREATE_META[tab]

  if (tab !== rawType) return <Navigate to="/workloads/pods" replace />

  const rightTitle = rightPaneState
    ? {
        detail: `CronJob · ${rightPaneState.namespace}/${rightPaneState.name}`,
        job: `Job · ${rightPaneState.namespace}/${rightPaneState.name}`,
        logs: `日志 · ${rightPaneState.namespace}/${rightPaneState.name}`,
        terminal: `终端 · ${rightPaneState.namespace}/${rightPaneState.name}`,
        events: `事件 · ${rightPaneState.namespace}/${rightPaneState.name}`,
        yaml: `编辑 YAML · ${rightPaneState.namespace}/${rightPaneState.name}`,
        dump: `触发堆 Dump · ${rightPaneState.namespace}/${rightPaneState.name}`,
      }[rightPaneState.kind]
    : undefined

  return (
    <div key={tab} className="cds-page-enter">
      <SplitWorkbench
        rightOpen={rightOpen}
        rightBodyPadding={rightPaneState?.kind === 'logs' || rightPaneState?.kind === 'terminal' ? 0 : 16}
        onRightOpenChange={(open) => {
          if (!open) setRightPaneState(null)
        }}
        rightTitle={rightTitle}
        leftPane={
      <div ref={listPaneRef} style={{ minWidth: 0 }}>
      <ListCard>
        <ResourceToolbar
          title={LABEL[tab]}
          search={keyword}
          onSearchChange={(v) => { setKeyword(v); setPage(1); setChecked(new Set()) }}
          searchPlaceholder={`搜索 ${LABEL[tab]} 名称…`}
          statusPills={statusPills}
          statusValue={statusFilter}
          onStatusChange={(v) => { setStatusFilter(v); setPage(1); setChecked(new Set()) }}
          onRefresh={() => bumpLocal(0, true)}
          refreshing={active.loading && (isInitialLoading || manualSpinTick === localTick)}
          createLabel={createMeta.label}
          onCreate={() => navigate(createMeta.to)}
          createPerm={tab === 'deployments' ? 'workload.write' : 'apply.yaml'}
          createScopeLevel="namespace"
          cluster={cluster}
          namespace={namespace}
        />

        {/* 批量操作条：勾选行后浮现（仅 pods / deployments tab 有多选列） */}
        <BatchBar
          count={selectable ? checkedRows.length : 0}
          perm={batchPerm}
          scopeLevel="namespace"
          onClear={() => setChecked(new Set())}
          actions={[
            ...(tab === 'deployments'
              ? [{
                  key: 'restart',
                  label: '批量重启',
                  onClick: () => {
                    const list = checkedRows.map((r) => ({ name: r.name, namespace: r.namespace }))
                    confirm({
                      title: `批量重启 ${list.length} 个 Deployment`,
                      description: '确认对选中的 Deployment 触发滚动重启更新？',
                      confirmLabel: '确认重启',
                      cancelLabel: '取消',
                      onConfirm: () => batchRestart(list),
                    })
                  },
                }]
              : []),
            {
              key: 'delete',
              label: '批量删除',
              danger: true,
              onClick: () => setBatchDel({ kind: tab === 'pods' ? 'pod' : 'deployment', list: checkedRows.map((r) => ({ name: r.name, namespace: r.namespace })) }),
            },
          ]}
        />

        {active.error && !active.data ? (
          <ErrorState message={active.error} />
        ) : !isInitialLoading && filteredRows.length === 0 ? (
          <EmptyState variant={debounced || statusFilter !== 'all' ? 'search' : 'workload'} title={debounced || statusFilter !== 'all' ? '未找到匹配的工作负载' : '该命名空间下暂无此类工作负载'} />
        ) : (
          <WorkloadsTable
            tab={tab}
            rows={paged.items}
            isInitialLoading={isInitialLoading}
            showNs={!namespace}
            trailing={visibleTrailing}
            selectable={selectable && !isInitialLoading}
            checkedKeys={checkedRows.map(rowKey)}
            canSelect={(r) => hasPermission(batchPerm, r.namespace, 'namespace')}
            onCheckedChange={(keys) => setChecked(new Set(keys))}
            podSort={podSort}
            onSort={(sorter) => {
              const field = sorter?.key === 'CPU' ? 'cpu' : sorter?.key === '内存' ? 'memory' : undefined
              if (field && sorter) setPodSort({ field, order: sorter.order === 'ascend' ? 'asc' : 'desc' })
              else setPodSort(null)
              setPage(1)
              setChecked(new Set())
            }}
            onRowOpen={openRow}
            renderActions={renderActions}
          />
        )}

        <WorkloadsPager
          page={page}
          pageSize={pageSize}
          total={total}
          onChange={(p, ps) => {
            if (ps !== pageSize) setPageSize(ps)
            setPage(p)
            setChecked(new Set())
          }}
        />
      </ListCard>
      </div>
        }
        rightPane={
          rightPaneState?.kind === 'detail' ? (
            <CronJobDetailDrawer
              key={`${rightPaneState.namespace}/${rightPaneState.name}`}
              row={rightPaneState}
              cluster={cluster}
              busy={busy}
              onRerunJob={(jName, jNs) => void rerunJob(jName, jNs)}
              onOpenJob={(jName, jNs) => setRightPaneState({ kind: 'job', name: jName, namespace: jNs })}
            />
          ) : rightPaneState?.kind === 'job' ? (
            <JobDetailDrawer
              key={`${rightPaneState.namespace}/${rightPaneState.name}`}
              name={rightPaneState.name}
              namespace={rightPaneState.namespace}
              cluster={cluster}
              onOpenLogs={(pName, pNs, containers, podObj) =>
                setRightPaneState({ kind: 'logs', name: pName, namespace: pNs, pod: podObj, containers })
              }
              onOpenCronJob={(cjName, cjNs) =>
                setRightPaneState({ kind: 'detail', name: cjName, namespace: cjNs })
              }
            />
          ) : rightPaneState?.kind === 'logs' ? (
            <PodLogsDrawer
              key={`${rightPaneState.namespace}/${rightPaneState.name}`}
              name={rightPaneState.name}
              namespace={rightPaneState.namespace}
              cluster={cluster}
              pod={rightPaneState.pod}
              containers={rightPaneState.containers}
              defaultPrevious={rightPaneState.defaultPrevious}
              triggerKey={rightPaneState.triggerKey}
            />
          ) : rightPaneState?.kind === 'terminal' ? (
            <PodTerminalDrawer
              key={`${rightPaneState.namespace}/${rightPaneState.name}`}
              name={rightPaneState.name}
              namespace={rightPaneState.namespace}
              cluster={cluster}
              pod={rightPaneState.pod}
              containers={rightPaneState.containers}
            />
          ) : rightPaneState?.kind === 'events' ? (
            <ResourceEventsDrawer
              key={`${rightPaneState.resourceKind ?? 'pod'}/${rightPaneState.namespace}/${rightPaneState.name}`}
              resourceKind={rightPaneState.resourceKind ?? 'pod'}
              name={rightPaneState.name}
              namespace={rightPaneState.namespace}
              cluster={cluster}
            />
          ) : rightPaneState?.kind === 'yaml' ? (
            <YamlEditDrawer
              key={`${rightPaneState.resourceKind}/${rightPaneState.namespace}/${rightPaneState.name}`}
              resourceKind={rightPaneState.resourceKind}
              name={rightPaneState.name}
              namespace={rightPaneState.namespace}
              cluster={cluster}
              raw={rightPaneState.raw}
              busy={busy}
              onApply={confirmYaml}
            />
          ) : rightPaneState?.kind === 'dump' ? (
            <PodDumpDrawer
              key={`${rightPaneState.namespace}/${rightPaneState.name}`}
              pod={rightPaneState.pod}
              cluster={cluster}
              onToast={flash}
            />
          ) : null
        }
      />

      {delTarget && (
        <DeleteConfirm
          name={delTarget.name}
          namespace={delTarget.namespace}
          kindLabel={DEL_KIND_LABEL[delTarget.kind]}
          impact={DEL_IMPACT[delTarget.kind]}
          busy={busy}
          onCancel={() => setDelTarget(null)}
          onConfirm={confirmDelete}
        />
      )}

      {batchDel && (
        <DeleteConfirm
          name={`${batchDel.list.length} 个 ${DEL_KIND_LABEL[batchDel.kind]}`}
          namespace={namespace || '全部命名空间'}
          kindLabel={DEL_KIND_LABEL[batchDel.kind]}
          impact={batchDel.kind === 'pod' ? '删除后由控制器重建（如属于某个工作负载）' : '将级联删除其下所有 Pod'}
          busy={busy}
          onCancel={() => setBatchDel(null)}
          onConfirm={confirmBatchDelete}
        />
      )}

      {scaleTarget && (
        <ScaleModal
          name={scaleTarget.name}
          namespace={scaleTarget.namespace}
          current={scaleTarget.replicas}
          busy={busy}
          onCancel={() => setScaleTarget(null)}
          onConfirm={confirmScale}
        />
      )}

      {imageTarget && (
        <ImageModal
          name={imageTarget.name}
          namespace={imageTarget.namespace}
          currentImage={imageTarget.image}
          busy={busy}
          onCancel={() => setImageTarget(null)}
          onConfirm={confirmImage}
        />
      )}

    </div>
  )
}
