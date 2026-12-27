import { useEffect, useMemo, useState } from 'react'
import { Navigate, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { useDebouncedValue } from '../hooks/useDebouncedValue'
import { deleteIngress, deleteService, getIngresses, getServices } from '../api/k8s'
import type { Ingress, Service } from '../api/types'
import { ConfirmationDialog, EmptyState, ErrorState, SplitWorkbench } from '../components/ui'
import { ListCard, ResourceToolbar } from '../components/list'
import type { StatusPillItem } from '../components/list'
import { Paragraph, Text } from '../components/ui/typography'
import { useMessage } from '../components/ui/use-message'
import { paginateClient } from '../lib/clientPaging'
import { LABEL, TAB_BY_SEG } from './services/serviceModel'
import type { Tab } from './services/serviceModel'
import { IngressDetailDrawer } from './services/IngressDetailDrawer'
import { IngressGrid } from './services/IngressGrid'
import { ServiceDetailDrawer } from './services/ServiceDetailDrawer'
import { ServicesTable } from './services/ServicesTable'
import { ListPager, TargetChip } from '../components/resource/resourceParts'

export function Services() {
  const { cluster, namespace, refreshToken, refresh } = useApp()
  const navigate = useNavigate()
  const message = useMessage()
  const ctx = { cluster, namespace }

  // 类型来自路由段；非法值先按默认类型跑完 hooks，再在渲染处重定向（早退会破坏 hooks 顺序）
  const rawType = useParams().type
  const tab: Tab = TAB_BY_SEG[rawType ?? ''] ?? 'svc'
  const [searchParams, setSearchParams] = useSearchParams()
  const qParam = searchParams.get('q')
  const [keyword, setKeyword] = useState(qParam ?? '')
  const [statusFilter, setStatusFilter] = useState('all')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(8)
  // Service / Ingress 详情抽屉 / 删除确认
  const [svcDetail, setSvcDetail] = useState<{ name: string; namespace: string } | null>(null)
  const [svcDel, setSvcDel] = useState<{ name: string; namespace: string } | null>(null)
  const [ingDetail, setIngDetail] = useState<{ name: string; namespace: string; defaultTab?: 'detail' | 'yaml' } | null>(null)
  const [ingDel, setIngDel] = useState<{ name: string; namespace: string } | null>(null)
  const [busy, setBusy] = useState(false)

  // 类型 / 集群 / 命名空间变化时：在 useDebouncedValue 与 useApi 求值前清空搜索与状态筛选并回到第 1 页
  const envKey = `${tab}/${cluster}/${namespace}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setKeyword(qParam ?? '')
    setStatusFilter('all')
    setPage(1)
    setSvcDetail(null)
    setIngDetail(null)
  }

  // 命令面板跳转带 ?q=<name>：灌入搜索框后从 URL 消费掉（已在本页时也能生效，且不残留到后续手动搜索）
  useEffect(() => {
    if (qParam === null) return
    // eslint-disable-next-line react-hooks/set-state-in-effect
    setKeyword(qParam)
    setPage(1)
    const next = new URLSearchParams(searchParams)
    next.delete('q')
    setSearchParams(next, { replace: true })
  }, [qParam, searchParams, setSearchParams])
  const debounced = useDebouncedValue(keyword)

  function flash(msg: string, tone: 'ok' | 'err') {
    if (tone === 'ok') message.success(msg)
    else message.error(msg)
  }
  // 确认删除 Service：成功后刷新列表
  async function confirmSvcDelete() {
    if (!svcDel) return
    setBusy(true)
    try {
      await deleteService(svcDel.name, svcDel.namespace, cluster)
      flash(`已删除 ${svcDel.name}`, 'ok')
      setSvcDel(null)
      refresh()
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }
  // 确认删除 Ingress：成功后刷新列表
  async function confirmIngDelete() {
    if (!ingDel) return
    setBusy(true)
    try {
      await deleteIngress(ingDel.name, ingDel.namespace, cluster)
      flash(`已删除 ${ingDel.name}`, 'ok')
      setIngDel(null)
      refresh()
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }

  const resetKey = `${cluster}/${namespace}`
  // limit<=0：后端返回全量；名称仍走 filter_name。状态筛选、芯片计数和切页都在前端做。
  const services = useApi(
    () => getServices(ctx, debounced, 1, 0),
    [cluster, namespace, refreshToken, debounced],
    { enabled: tab === 'svc', resetKey },
  )
  const ingresses = useApi(
    () => getIngresses(ctx, debounced, 1, 0),
    [cluster, namespace, refreshToken, debounced],
    { enabled: tab === 'ing', resetKey },
  )

  const svcItems = useMemo(() => (services.data?.items ?? []) as Service[], [services.data])
  const ingItems = useMemo(() => (ingresses.data?.items ?? []) as Ingress[], [ingresses.data])
  const active = tab === 'svc' ? services : ingresses
  // 顶栏选定具体命名空间时该列整列同值，剔除以把宽度让给名称列
  const showNs = !namespace

  const statusPills: StatusPillItem[] = useMemo(() => {
    if (tab === 'svc') {
      const clusterIpCount = svcItems.filter((s) => (s.spec?.type ?? 'ClusterIP') === 'ClusterIP').length
      const nodePortCount = svcItems.filter((s) => s.spec?.type === 'NodePort').length
      const lbCount = svcItems.filter((s) => s.spec?.type === 'LoadBalancer').length
      return [
        { key: 'all', label: '全部', count: svcItems.length },
        { key: 'ClusterIP', label: 'ClusterIP', count: clusterIpCount, tone: 'info' },
        { key: 'NodePort', label: 'NodePort', count: nodePortCount, tone: 'warn' },
        ...(lbCount > 0 ? [{ key: 'LoadBalancer', label: 'LoadBalancer', count: lbCount, tone: 'ok' as const }] : []),
      ]
    }
    const tlsCount = ingItems.filter((i) => (i.spec?.tls ?? []).length > 0).length
    return [
      { key: 'all', label: '全部', count: ingItems.length },
      { key: 'tls', label: 'HTTPS / TLS', count: tlsCount, tone: 'ok' },
      { key: 'http', label: '仅 HTTP', count: ingItems.length - tlsCount, tone: 'info' },
    ]
  }, [tab, svcItems, ingItems])

  const filteredSvcItems = useMemo(() => {
    if (statusFilter === 'all') return svcItems
    return svcItems.filter((s) => (s.spec?.type ?? 'ClusterIP') === statusFilter)
  }, [svcItems, statusFilter])

  const filteredIngItems = useMemo(() => {
    if (statusFilter === 'all') return ingItems
    if (statusFilter === 'tls') return ingItems.filter((i) => (i.spec?.tls ?? []).length > 0)
    return ingItems.filter((i) => (i.spec?.tls ?? []).length === 0)
  }, [ingItems, statusFilter])

  const svcPage = paginateClient(filteredSvcItems, page, pageSize)
  const ingPage = paginateClient(filteredIngItems, page, pageSize)
  const paged = tab === 'svc' ? svcPage : ingPage
  if (!active.loading && paged.page !== page) {
    setPage(paged.page)
  }
  const total = paged.total

  const isInitialLoading = active.loading && !active.data
  const filtered = debounced || statusFilter !== 'all'
  const kindName = tab === 'svc' ? 'Service' : 'Ingress'

  if (!TAB_BY_SEG[rawType ?? '']) return <Navigate to="/services/services" replace />

  return (
    <div key={tab} className="cds-page-enter">
      <SplitWorkbench
        rightOpen={Boolean(svcDetail || ingDetail)}
        onRightOpenChange={(open) => {
          if (!open) {
            setSvcDetail(null)
            setIngDetail(null)
          }
        }}
        rightTitle={
          svcDetail
            ? `Service · ${svcDetail.namespace}/${svcDetail.name}`
            : ingDetail
              ? `Ingress · ${ingDetail.namespace}/${ingDetail.name}`
              : undefined
        }
        leftPane={
          <ListCard>
            <ResourceToolbar
              title={LABEL[tab]}
              search={keyword}
              onSearchChange={(v) => { setKeyword(v); setPage(1) }}
              searchPlaceholder={tab === 'svc' ? '搜索 Service 名称…' : '搜索 Ingress 名称…'}
              statusPills={statusPills}
              statusValue={statusFilter}
              onStatusChange={(v) => { setStatusFilter(v); setPage(1) }}
              onRefresh={refresh}
              refreshing={active.loading}
              createLabel={tab === 'svc' ? '新建 Service' : '新建 Ingress'}
              onCreate={() => navigate(tab === 'svc' ? '/services/create' : '/resources/create?kind=ingress')}
            />
            {active.error && !isInitialLoading ? (
              <ErrorState message={active.error} />
            ) : !isInitialLoading && total === 0 ? (
              <EmptyState variant={filtered ? 'search' : 'cluster'} title={filtered ? `未找到匹配的 ${kindName}` : `该命名空间下暂无 ${kindName}`} />
            ) : tab === 'ing' ? (
              <IngressGrid
                items={ingPage.items}
                isInitialLoading={isInitialLoading}
                busy={busy}
                onOpen={(t, defaultTab) => setIngDetail({ ...t, defaultTab })}
                onDelete={setIngDel}
              />
            ) : (
              <ServicesTable
                rows={svcPage.items}
                isInitialLoading={isInitialLoading}
                showNs={showNs}
                busy={busy}
                onDetail={setSvcDetail}
                onDelete={setSvcDel}
              />
            )}
            <ListPager page={paged.page} pageSize={pageSize} total={total} onPage={setPage} onPageSize={setPageSize} />
          </ListCard>
        }
        rightPane={
          svcDetail ? (
            <ServiceDetailDrawer
              key={`${svcDetail.namespace}/${svcDetail.name}`}
              name={svcDetail.name}
              namespace={svcDetail.namespace}
              cluster={cluster}
              onSaved={refresh}
            />
          ) : ingDetail ? (
            <IngressDetailDrawer
              key={`${ingDetail.namespace}/${ingDetail.name}/${ingDetail.defaultTab ?? 'detail'}`}
              name={ingDetail.name}
              namespace={ingDetail.namespace}
              defaultTab={ingDetail.defaultTab}
              cluster={cluster}
              onSaved={refresh}
            />
          ) : null
        }
      />

      {/* 删除确认：展示目标 Service 与级联影响说明 */}
      <ConfirmationDialog
        open={!!svcDel}
        title="删除 Service"
        confirmLabel="删除"
        cancelLabel="取消"
        variant="danger"
        confirmLoading={busy}
        onClose={() => setSvcDel(null)}
        onConfirm={confirmSvcDelete}
      >
        {svcDel && (
          <>
            <Paragraph type="secondary" className="mb-3">
              此操作不可撤销，引用它的工作负载可能受影响
            </Paragraph>
            <TargetChip name={svcDel.name} namespace={svcDel.namespace} className="mb-2.5" />
            <Text type="warning" size="footnote">
              其 Endpoints 将一并移除，引用该 Service 的 Ingress 可能失效
            </Text>
          </>
        )}
      </ConfirmationDialog>

      <ConfirmationDialog
        open={!!ingDel}
        title="删除 Ingress"
        confirmLabel="删除"
        cancelLabel="取消"
        variant="danger"
        confirmLoading={busy}
        onClose={() => setIngDel(null)}
        onConfirm={confirmIngDelete}
      >
        {ingDel && (
          <>
            <Paragraph type="secondary" className="mb-3">
              此操作不可撤销，删除后相关域名与路径转发规则将立即失效
            </Paragraph>
            <TargetChip name={ingDel.name} namespace={ingDel.namespace} className="mb-2.5" />
          </>
        )}
      </ConfirmationDialog>
    </div>
  )
}
