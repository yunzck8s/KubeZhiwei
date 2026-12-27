import { useMemo, useState } from 'react'
import { Navigate, useNavigate, useParams } from 'react-router-dom'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { useDebouncedValue } from '../hooks/useDebouncedValue'
import { deletePV, deletePVC, getPVCDetail, getPVCs, getPVs, getStorageClasses, setDefaultStorageClass } from '../api/k8s'
import type { PersistentVolume, PersistentVolumeClaim } from '../api/types'
import { ConfirmationDialog, EmptyState, ErrorState, SplitWorkbench } from '../components/ui'
import { ListCard, ResourceToolbar } from '../components/list'
import type { StatusPillItem } from '../components/list'
import { Alert } from '../components/ui/alert'
import { Paragraph } from '../components/ui/typography'
import { useMessage } from '../components/ui/use-message'
import { paginateClient } from '../lib/clientPaging'
import { CREATE_META, EMPTY_KIND, LABEL, TAB_BY_SEG } from './storage/storageModel'
import type { Tab } from './storage/storageModel'
import { PvDetailDrawer } from './storage/PvDetailDrawer'
import { PvTable } from './storage/PvTable'
import { PvcDetailDrawer } from './storage/PvcDetailDrawer'
import { PvcExpandDialog } from './storage/PvcExpandDialog'
import { PvcTable } from './storage/PvcTable'
import { ScTable } from './storage/ScTable'
import { ListPager, TargetChip } from '../components/resource/resourceParts'

export function Storage() {
  const { cluster, namespace, refreshToken, refresh } = useApp()
  const navigate = useNavigate()
  const message = useMessage()
  const rawType = useParams().type
  const tab: Tab = TAB_BY_SEG[rawType ?? ''] ?? 'pv'
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(8)
  const [keyword, setKeyword] = useState('')
  const [statusFilter, setStatusFilter] = useState('all')
  const [busy, setBusy] = useState(false)

  // PVC 详情 / 扩容 / 删除状态
  const [pvcDetail, setPvcDetail] = useState<{ name: string; namespace: string } | null>(null)
  const [pvcExpand, setPvcExpand] = useState<{ name: string; namespace: string; currentStorage: string } | null>(null)
  const [pvcDel, setPvcDel] = useState<{ name: string; namespace: string; mountedPods: string[]; checking: boolean; checkFailed: boolean } | null>(null)

  // PV 详情 / 删除状态
  const [pvDetail, setPvDetail] = useState<string | null>(null)
  const [pvDel, setPvDel] = useState<string | null>(null)

  const envKey = `${tab}/${cluster}/${namespace}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setKeyword('')
    setStatusFilter('all')
    setPage(1)
    setPvcDetail(null)
    setPvDetail(null)
  }

  const debounced = useDebouncedValue(keyword)

  function flash(msg: string, tone: 'ok' | 'err') {
    if (tone === 'ok') message.success(msg)
    else message.error(msg)
  }

  const scs = useApi(
    () => getStorageClasses(cluster),
    [cluster, refreshToken],
    { enabled: tab === 'sc', resetKey: cluster },
  )
  // limit<=0：后端返回全量；名称仍走 filter_name。状态筛选、芯片计数和切页都在前端做。
  const pvs = useApi(
    () => getPVs(cluster, debounced, 1, 0),
    [cluster, refreshToken, debounced],
    { enabled: tab === 'pv', resetKey: cluster },
  )
  const pvcs = useApi(
    () => getPVCs({ cluster, namespace }, debounced, 1, 0),
    [cluster, namespace, refreshToken, debounced],
    { enabled: tab === 'pvc', resetKey: `${cluster}/${namespace}` },
  )

  // 打开 PVC 删除确认前反查挂载 Pod
  async function openPvcDeleteModal(name: string, ns: string) {
    setPvcDel({ name, namespace: ns, mountedPods: [], checking: true, checkFailed: false })
    try {
      const d = await getPVCDetail(name, ns, cluster)
      setPvcDel({ name, namespace: ns, mountedPods: d.mountedPods ?? [], checking: false, checkFailed: false })
    } catch {
      // 反查失败不挡删除，但弹窗要明示「没查到」，不能和「无 Pod 挂载」看起来一样
      setPvcDel({ name, namespace: ns, mountedPods: [], checking: false, checkFailed: true })
    }
  }

  async function confirmPvcDelete() {
    if (!pvcDel) return
    setBusy(true)
    try {
      await deletePVC(pvcDel.name, pvcDel.namespace, cluster)
      flash(`已删除 PVC ${pvcDel.name}`, 'ok')
      setPvcDel(null)
      refresh()
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }

  async function confirmPvDelete() {
    if (!pvDel) return
    setBusy(true)
    try {
      await deletePV(pvDel, cluster)
      flash(`已删除 PV ${pvDel}`, 'ok')
      setPvDel(null)
      refresh()
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }

  async function handleSetDefaultSc(name: string) {
    setBusy(true)
    try {
      await setDefaultStorageClass(name, cluster)
      flash(`已将 ${name} 设为默认 StorageClass`, 'ok')
      refresh()
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }

  const scItems = useMemo(() => scs.data ?? [], [scs.data])
  const pvItems = useMemo(() => (pvs.data?.items ?? []) as PersistentVolume[], [pvs.data])
  const pvcItems = useMemo(() => (pvcs.data?.items ?? []) as PersistentVolumeClaim[], [pvcs.data])

  const scByName = useMemo(
    () => (debounced ? scItems.filter((sc) => sc.name.includes(debounced)) : scItems),
    [scItems, debounced],
  )

  const statusPills: StatusPillItem[] = useMemo(() => {
    if (tab === 'pv') {
      const bound = pvItems.filter((p) => p.status?.phase === 'Bound').length
      const avail = pvItems.filter((p) => p.status?.phase === 'Available').length
      const other = pvItems.length - bound - avail
      return [
        { key: 'all', label: '全部', count: pvItems.length },
        { key: 'Bound', label: 'Bound', count: bound, tone: 'ok' },
        { key: 'Available', label: 'Available', count: avail, tone: 'info' },
        ...(other > 0 ? [{ key: 'other', label: '其他', count: other, tone: 'warn' as const }] : []),
      ]
    }
    if (tab === 'pvc') {
      const bound = pvcItems.filter((p) => p.status?.phase === 'Bound').length
      const pending = pvcItems.filter((p) => p.status?.phase === 'Pending').length
      const lost = pvcItems.length - bound - pending
      return [
        { key: 'all', label: '全部', count: pvcItems.length },
        { key: 'Bound', label: 'Bound', count: bound, tone: 'ok' },
        { key: 'Pending', label: 'Pending', count: pending, tone: 'warn' },
        ...(lost > 0 ? [{ key: 'Lost', label: 'Lost', count: lost, tone: 'err' as const }] : []),
      ]
    }
    const retain = scByName.filter((s) => s.reclaim_policy === 'Retain').length
    const del = scByName.filter((s) => s.reclaim_policy === 'Delete').length
    return [
      { key: 'all', label: '全部', count: scByName.length },
      { key: 'Retain', label: 'Retain', count: retain, tone: 'ok' },
      { key: 'Delete', label: 'Delete', count: del, tone: 'warn' },
    ]
  }, [tab, pvItems, pvcItems, scByName])

  const filteredPvItems = useMemo(() => {
    if (statusFilter === 'all') return pvItems
    if (statusFilter === 'other') return pvItems.filter((p) => p.status?.phase !== 'Bound' && p.status?.phase !== 'Available')
    return pvItems.filter((p) => p.status?.phase === statusFilter)
  }, [pvItems, statusFilter])

  const filteredPvcItems = useMemo(() => {
    if (statusFilter === 'all') return pvcItems
    return pvcItems.filter((p) => p.status?.phase === statusFilter)
  }, [pvcItems, statusFilter])

  const scFiltered = useMemo(() => {
    if (statusFilter === 'all') return scByName
    return scByName.filter((s) => s.reclaim_policy === statusFilter)
  }, [scByName, statusFilter])

  const pvPage = paginateClient(filteredPvItems, page, pageSize)
  const pvcPage = paginateClient(filteredPvcItems, page, pageSize)
  const scPage = paginateClient(scFiltered, page, pageSize)

  const showNs = !namespace
  const active = tab === 'pv' ? pvs : tab === 'pvc' ? pvcs : scs
  const paged = tab === 'pv' ? pvPage : tab === 'pvc' ? pvcPage : scPage
  if (!active.loading && paged.page !== page) {
    setPage(paged.page)
  }
  const total = paged.total

  const isInitialLoading = active.loading && !active.data
  const filtered = debounced || statusFilter !== 'all'
  const emptyTitle = filtered
    ? `未找到匹配的 ${EMPTY_KIND[tab]}`
    : tab === 'pvc'
      ? '该命名空间下暂无 PVC'
      : `暂无 ${EMPTY_KIND[tab]}`
  const createMeta = CREATE_META[tab]

  if (!TAB_BY_SEG[rawType ?? '']) return <Navigate to="/storage/persistentvolumes" replace />

  return (
    <div key={tab} className="cds-page-enter">
      <SplitWorkbench
        rightOpen={Boolean(pvcDetail || pvDetail)}
        onRightOpenChange={(open) => {
          if (!open) {
            setPvcDetail(null)
            setPvDetail(null)
          }
        }}
        rightTitle={
          pvcDetail
            ? `PVC · ${pvcDetail.namespace}/${pvcDetail.name}`
            : pvDetail
              ? `PV · ${pvDetail}`
              : undefined
        }
        leftPane={
          <ListCard>
            <ResourceToolbar
              title={LABEL[tab]}
              search={keyword}
              onSearchChange={(v) => { setKeyword(v); setPage(1) }}
              searchPlaceholder={`搜索 ${LABEL[tab]} 名称…`}
              statusPills={statusPills}
              statusValue={statusFilter}
              onStatusChange={(v) => { setStatusFilter(v); setPage(1) }}
              onRefresh={refresh}
              refreshing={active.loading}
              createLabel={createMeta.label}
              onCreate={() => navigate(createMeta.to)}
            />

            {active.error && !isInitialLoading ? (
              <ErrorState message={active.error} />
            ) : !isInitialLoading && total === 0 ? (
              <EmptyState variant={emptyTitle.includes('匹配') ? 'search' : 'cluster'} title={emptyTitle} />
            ) : tab === 'pv' ? (
              <PvTable
                rows={pvPage.items}
                isInitialLoading={isInitialLoading}
                busy={busy}
                onDetail={setPvDetail}
                onDelete={setPvDel}
              />
            ) : tab === 'pvc' ? (
              <PvcTable
                rows={pvcPage.items}
                isInitialLoading={isInitialLoading}
                showNs={showNs}
                busy={busy}
                onDetail={setPvcDetail}
                onExpand={setPvcExpand}
                onDelete={(t) => void openPvcDeleteModal(t.name, t.namespace)}
              />
            ) : (
              <ScTable
                rows={scPage.items}
                isInitialLoading={isInitialLoading}
                busy={busy}
                onSetDefault={(n) => void handleSetDefaultSc(n)}
              />
            )}
            <ListPager page={paged.page} pageSize={pageSize} total={total} onPage={setPage} onPageSize={setPageSize} />
          </ListCard>
        }
        rightPane={
          pvcDetail ? (
            <PvcDetailDrawer
              key={`${pvcDetail.namespace}/${pvcDetail.name}`}
              name={pvcDetail.name}
              namespace={pvcDetail.namespace}
              cluster={cluster}
              onNavigatePod={(podName) => navigate(`/workloads/pod/${pvcDetail.namespace}/${encodeURIComponent(podName)}`)}
              onSaved={refresh}
            />
          ) : pvDetail ? (
            <PvDetailDrawer key={pvDetail} name={pvDetail} cluster={cluster} onSaved={refresh} />
          ) : null
        }
      />

      {pvcExpand && (
        <PvcExpandDialog
          name={pvcExpand.name}
          namespace={pvcExpand.namespace}
          currentStorage={pvcExpand.currentStorage}
          cluster={cluster}
          onSuccess={() => {
            setPvcExpand(null)
            refresh()
          }}
          onCancel={() => setPvcExpand(null)}
        />
      )}

      <ConfirmationDialog
        open={!!pvcDel}
        title="删除 PVC"
        confirmLabel="删除"
        cancelLabel="取消"
        variant="danger"
        confirmLoading={busy || pvcDel?.checking}
        onClose={() => setPvcDel(null)}
        onConfirm={() => void confirmPvcDelete()}
      >
        {pvcDel && (
          <>
            <Paragraph type="secondary" className="mb-3">
              此操作不可撤销，删除后持久卷声明将被释放
            </Paragraph>
            <TargetChip name={pvcDel.name} namespace={pvcDel.namespace} className="mb-2.5" />
            {pvcDel.checkFailed && <Alert tone="warning" showIcon title="未能确认是否有 Pod 正在挂载此 PVC" />}
            {pvcDel.mountedPods.length > 0 && (
              <Alert
                tone="warning"
                showIcon
                title={`当前有 ${pvcDel.mountedPods.length} 个 Pod 正在挂载此 PVC：${pvcDel.mountedPods.join(', ')}`}
                description="在挂载 Pod 终止前，Kubernetes 将阻塞该 PVC 的最终销毁（处于 Terminating 状态）。"
              />
            )}
          </>
        )}
      </ConfirmationDialog>

      <ConfirmationDialog
        open={!!pvDel}
        title="删除 PV"
        confirmLabel="删除"
        cancelLabel="取消"
        variant="danger"
        confirmLoading={busy}
        onClose={() => setPvDel(null)}
        onConfirm={() => void confirmPvDelete()}
      >
        {pvDel && (
          <>
            <Paragraph type="secondary" className="mb-3">
              确认删除未绑定的 PersistentVolume？
            </Paragraph>
            <TargetChip name={pvDel} />
          </>
        )}
      </ConfirmationDialog>
    </div>
  )
}
