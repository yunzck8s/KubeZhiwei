import { useMemo, useState } from 'react'
import { Navigate, useNavigate, useParams } from 'react-router-dom'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { useDebouncedValue } from '../hooks/useDebouncedValue'
import { deleteConfigMap, deleteSecret, getConfigMaps, getSecrets } from '../api/k8s'
import type { ConfigMap, SecretInfo } from '../api/types'
import { ConfirmationDialog, EmptyState, ErrorState, Mono } from '../components/ui'
import { Badge as Tag } from '../components/ui/badge'
import { DataTable } from '../components/ui/data-table'
import type { DataColumn } from '../components/ui/data-table-model'
import { Paragraph } from '../components/ui/typography'
import { useMessage } from '../components/ui/use-message'
import {
  ACTION_WIDTH,
  AGE_WIDTH,
  AgeCell,
  ListCard,
  NAME_MIN_WIDTH,
  NS_WIDTH,
  ResourceToolbar,
  RowActions,
} from '../components/list'
import type { StatusPillItem } from '../components/list'
import { ListPager, NameCell, TargetChip } from '../components/resource/resourceParts'
import { paginateClient } from '../lib/clientPaging'

type Tab = 'cm' | 'secret'
// URL 复数段（kubectl 官方资源名）→ 组件内既有短 key；同时充当非法值白名单
const TAB_BY_SEG: Record<string, Tab> = { configmaps: 'cm', secrets: 'secret' }
const LABEL: Record<Tab, string> = { cm: 'ConfigMaps', secret: 'Secrets' }

// 列宽：除名称列外全部定宽，富余按比例分配（常量取自 components/list.tsx 单一来源）

export function Config() {
  const navigate = useNavigate()
  const { cluster, namespace, refreshToken, refresh } = useApp()
  const message = useMessage()

  // 类型来自路由段；非法值先按默认类型跑完 hooks，再在渲染处重定向（早退会破坏 hooks 顺序）
  const rawType = useParams().type
  const tab: Tab = TAB_BY_SEG[rawType ?? ''] ?? 'cm'
  const [keyword, setKeyword] = useState('')
  const [statusFilter, setStatusFilter] = useState('all')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(8)

  // 类型 / 集群 / 命名空间变化时：在 useDebouncedValue 与 useApi 求值前清空搜索与状态筛选并回到第 1 页
  const envKey = `${tab}/${cluster}/${namespace}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setKeyword('')
    setStatusFilter('all')
    setPage(1)
  }

  const debounced = useDebouncedValue(keyword)

  const resetKey = `${cluster}/${namespace}`
  // limit<=0：后端返回全量；名称仍走 filter_name。状态筛选、芯片计数和切页都在前端做。
  const cms = useApi(
    () => getConfigMaps({ cluster, namespace }, debounced, 1, 0),
    [cluster, namespace, refreshToken, debounced],
    { enabled: tab === 'cm', resetKey },
  )
  const secrets = useApi(
    () => getSecrets({ cluster, namespace }, debounced, 1, 0),
    [cluster, namespace, refreshToken, debounced],
    { enabled: tab === 'secret', resetKey },
  )

  const cmItems = useMemo(() => (cms.data?.items ?? []) as ConfigMap[], [cms.data])
  const secItems = useMemo(() => (secrets.data?.items ?? []) as SecretInfo[], [secrets.data])
  const active = tab === 'cm' ? cms : secrets
  // 顶栏选定具体命名空间时该列整列同值，剔除以把宽度让给名称列
  const showNs = !namespace

  const statusPills: StatusPillItem[] = useMemo(() => {
    if (tab === 'cm') {
      const nonEmpty = cmItems.filter((cm) => Object.keys(cm.data ?? {}).length > 0).length
      const empty = cmItems.length - nonEmpty
      return [
        { key: 'all', label: '全部', count: cmItems.length },
        { key: 'nonempty', label: '含数据', count: nonEmpty, tone: 'ok' },
        ...(empty > 0 ? [{ key: 'empty', label: '空配置', count: empty, tone: 'muted' as const }] : []),
      ]
    }
    const opaque = secItems.filter((s) => s.type === 'Opaque').length
    const cred = secItems.length - opaque
    return [
      { key: 'all', label: '全部', count: secItems.length },
      { key: 'opaque', label: 'Opaque', count: opaque, tone: 'info' },
      ...(cred > 0 ? [{ key: 'cred', label: 'TLS 与凭据', count: cred, tone: 'ok' as const }] : []),
    ]
  }, [tab, cmItems, secItems])

  const filteredCmItems = useMemo(() => {
    if (statusFilter === 'all') return cmItems
    if (statusFilter === 'nonempty') return cmItems.filter((cm) => Object.keys(cm.data ?? {}).length > 0)
    return cmItems.filter((cm) => Object.keys(cm.data ?? {}).length === 0)
  }, [cmItems, statusFilter])

  const filteredSecItems = useMemo(() => {
    if (statusFilter === 'all') return secItems
    if (statusFilter === 'opaque') return secItems.filter((s) => s.type === 'Opaque')
    return secItems.filter((s) => s.type !== 'Opaque')
  }, [secItems, statusFilter])

  const cmPage = paginateClient(filteredCmItems, page, pageSize)
  const secPage = paginateClient(filteredSecItems, page, pageSize)
  const paged = tab === 'cm' ? cmPage : secPage
  if (!active.loading && paged.page !== page) {
    setPage(paged.page)
  }
  const total = paged.total

  // 行内删除确认目标：kind 区分 ConfigMap / Secret
  const [del, setDel] = useState<{ kind: 'configmap' | 'secret'; name: string; namespace: string } | null>(null)
  const [busy, setBusy] = useState(false)

  // 确认删除：按 kind 调对应接口，成功后刷新列表
  async function confirmDelete() {
    if (!del) return
    setBusy(true)
    try {
      if (del.kind === 'secret') await deleteSecret(del.name, del.namespace, cluster)
      else await deleteConfigMap(del.name, del.namespace, cluster)
      message.success(`已删除 ${del.name}`)
      setDel(null)
      refresh()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  const cmNsColumn: DataColumn<ConfigMap> = {
    key: 'namespace',
    title: '命名空间',
    width: NS_WIDTH,
    render: (_, cm) => <Mono className="font-semibold" style={{ color: 'var(--cds-text-tertiary)' }}>{cm.metadata?.namespace}</Mono>,
  }
  const cmColumns: DataColumn<ConfigMap>[] = [
    {
      key: 'name',
      title: '名称',
      width: 280,
      minWidth: NAME_MIN_WIDTH,
      fixed: 'left',
      render: (_, cm) => <NameCell name={cm.metadata?.name} color="var(--cds-info)" />,
    },
    ...(showNs ? [cmNsColumn] : []),
    {
      key: 'keys',
      title: '键数量',
      minWidth: 110,
      render: (_, cm) => <Tag tone="neutral">{Object.keys(cm.data ?? {}).length} 个键</Tag>,
    },
    {
      key: 'age',
      title: '运行时长',
      width: AGE_WIDTH,
      align: 'right',
      className: 'cds-col-optional',
      render: (_, cm) => <AgeCell ts={cm.metadata?.creationTimestamp} />,
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      fixed: 'right',
      render: (_, cm) => {
        const name = cm.metadata?.name ?? ''
        const ns = cm.metadata?.namespace ?? ''
        return (
          // 阻止冒泡：避免点击 ⋮ 触发行点击跳转详情
          <span onClick={(e) => e.stopPropagation()}>
            <RowActions
              items={[
                {
                  key: 'detail',
                  label: '详情 / 编辑',
                  onClick: () => navigate(`/config/configmap/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`),
                },
                'divider',
                { key: 'delete', label: '删除', danger: true, disabled: busy, onClick: () => setDel({ kind: 'configmap', name, namespace: ns }) },
              ]}
            />
          </span>
        )
      },
    },
  ]

  const secNsColumn: DataColumn<SecretInfo> = {
    key: 'namespace',
    title: '命名空间',
    width: NS_WIDTH,
    render: (_, sec) => <Mono className="font-semibold" style={{ color: 'var(--cds-text-tertiary)' }}>{sec.namespace}</Mono>,
  }
  const secColumns: DataColumn<SecretInfo>[] = [
    {
      key: 'name',
      title: '名称',
      width: 280,
      minWidth: NAME_MIN_WIDTH,
      fixed: 'left',
      render: (_, sec) => <NameCell name={sec.name} color="var(--cds-info)" />,
    },
    ...(showNs ? [secNsColumn] : []),
    {
      key: 'type',
      title: '类型',
      minWidth: 220,
      render: (_, sec) => (
        <span className="block truncate text-[var(--cds-text-secondary)]">
          <Mono style={{ fontSize: 11 }}>{sec.type}</Mono>
        </span>
      ),
    },
    {
      key: 'keys',
      title: '键数量',
      width: 110,
      align: 'center',
      render: (_, sec) => <Tag tone="warning">{sec.keys.length} 个键</Tag>,
    },
    {
      key: 'age',
      title: '运行时长',
      width: AGE_WIDTH,
      align: 'right',
      className: 'cds-col-optional',
      render: (_, sec) => <AgeCell ts={sec.creationTimestamp} />,
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      fixed: 'right',
      render: (_, sec) => (
        // 阻止冒泡：避免点击 ⋮ 触发行点击跳转详情
        <span onClick={(e) => e.stopPropagation()}>
          <RowActions
            items={[
              {
                key: 'detail',
                label: '详情 / 编辑',
                onClick: () => navigate(`/config/secret/${encodeURIComponent(sec.namespace)}/${encodeURIComponent(sec.name)}`),
              },
              'divider',
              { key: 'delete', label: '删除', danger: true, disabled: busy, onClick: () => setDel({ kind: 'secret', name: sec.name, namespace: sec.namespace }) },
            ]}
          />
        </span>
      ),
    },
  ]

  const isInitialLoading = active.loading && !active.data

  if (!TAB_BY_SEG[rawType ?? '']) return <Navigate to="/config/configmaps" replace />

  return (
    <div key={tab} className="cds-page-enter">
      <ListCard>
        <ResourceToolbar
          title={LABEL[tab]}
          search={keyword}
          onSearchChange={(v) => { setKeyword(v); setPage(1) }}
          searchPlaceholder={`搜索 ${LABEL[tab]} 名称…`}
          statusPills={statusPills}
          statusValue={statusFilter}
          onStatusChange={(v) => { setStatusFilter(v); setPage(1) }}
          extraLeft={tab === 'secret' ? <Tag tone="warning">值已脱敏</Tag> : undefined}
          onRefresh={refresh}
          refreshing={active.loading}
          createLabel={tab === 'cm' ? '新建 ConfigMap' : '新建 Secret'}
          onCreate={() => navigate(tab === 'cm' ? '/resources/create?kind=configmap' : '/resources/create?kind=secret')}
        />

        {active.error && !isInitialLoading ? (
          <ErrorState message={active.error} />
        ) : !isInitialLoading && total === 0 ? (
          <EmptyState
            variant={debounced || statusFilter !== 'all' ? 'search' : 'cluster'}
            title={
              debounced || statusFilter !== 'all'
                ? `未找到匹配的 ${tab === 'cm' ? 'ConfigMap' : 'Secret'}`
                : `该命名空间下暂无 ${tab === 'cm' ? 'ConfigMap' : 'Secret'}`
            }
          />
        ) : tab === 'cm' ? (
          <DataTable<ConfigMap>
            columns={cmColumns}
            data={cmPage.items}
            rowKey={(cm) => (cm.metadata ? `${cm.metadata.namespace}/${cm.metadata.name}` : String((cm as { name?: string }).name ?? ''))}
            pagination={false}
            tableLayout="fixed"
            isInitialLoading={isInitialLoading}
            scroll={{ x: NAME_MIN_WIDTH + (showNs ? NS_WIDTH : 0) + 110 + AGE_WIDTH + ACTION_WIDTH }}
            onRow={(cm) => ({
              style: { cursor: 'pointer' },
              onClick: () =>
                navigate(`/config/configmap/${encodeURIComponent(cm.metadata?.namespace ?? '')}/${encodeURIComponent(cm.metadata?.name ?? '')}`),
            })}
          />
        ) : (
          <DataTable<SecretInfo>
            columns={secColumns}
            data={secPage.items}
            rowKey={(sec) => `${sec.namespace}/${sec.name}`}
            pagination={false}
            tableLayout="fixed"
            isInitialLoading={isInitialLoading}
            scroll={{ x: NAME_MIN_WIDTH + (showNs ? NS_WIDTH : 0) + 220 + 110 + AGE_WIDTH + ACTION_WIDTH }}
            onRow={(sec) => ({
              style: { cursor: 'pointer' },
              onClick: () => navigate(`/config/secret/${encodeURIComponent(sec.namespace)}/${encodeURIComponent(sec.name)}`),
            })}
          />
        )}

        <ListPager page={paged.page} pageSize={pageSize} total={total} onPage={setPage} onPageSize={setPageSize} />
      </ListCard>

      {/* 删除确认：与配置详情页同款，展示目标名称与级联影响说明 */}
      <ConfirmationDialog
        open={!!del}
        title={del?.kind === 'secret' ? '删除 Secret' : '删除 ConfigMap'}
        size="sm"
        confirmLabel="删除"
        cancelLabel="取消"
        variant="danger"
        confirmLoading={busy}
        onClose={() => setDel(null)}
        onConfirm={() => void confirmDelete()}
      >
        {del && (
          <>
            <Paragraph type="secondary" className="mb-3">
              此操作不可撤销，引用它的工作负载可能受影响
            </Paragraph>
            <TargetChip name={del.name} namespace={del.namespace} />
          </>
        )}
      </ConfirmationDialog>
    </div>
  )
}
