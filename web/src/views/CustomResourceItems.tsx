import { useMemo, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { BookOpen, Plus, Star } from 'lucide-react'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { useDebouncedValue } from '../hooks/useDebouncedValue'
import { useMessage } from '../components/ui/use-message'
import { deleteCrItem, getCrdDetail, getCrds, getCrItems } from '../api/k8s'
import type { CrItemSummary, CrdPrinterColumn, CrdSummary } from '../api/types'
import {
  buildCrDetailPath,
  crStatusDotProps,
  encodeCrNsScope,
  resolveCrdSummaryBrand,
} from '../lib/crdBrand'
import { toCrdFavoriteItem, useCrdFavorites } from '../lib/crdFavorites'
import { CrdBrandLogo } from '../components/CrdBrandLogo'
import { CrdSchemaExplorer } from '../components/CrdSchemaExplorer'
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
import {
  CdsButton,
  ConfirmationDialog,
  EmptyState,
  ErrorState,
  Mono,
  PageHeader,
  StatusDot,
  WriteOnly,
} from '../components/ui'
import { Badge } from '../components/ui/badge'
import { DataTable } from '../components/ui/data-table'
import type { DataColumn } from '../components/ui/data-table-model'
import { Pagination } from '../components/ui/pagination'
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from '../components/ui/sheet'
import { SimpleTooltip } from '../components/ui/tooltip'

type StatusFilter = 'all' | 'ok' | 'warn' | 'err' | 'other'

const CRUMB_LINK =
  'cds-link [--cds-link-color:var(--cds-interact-text)] [--cds-link-hover-color:var(--cds-interact-hover)]'
const PRINTER_COL_WIDTH = 150
const STATUS_WIDTH = 140

export function CustomResourceItems() {
  const { crd: rawCrd = '' } = useParams()
  const crdName = decodeURIComponent(rawCrd)
  const navigate = useNavigate()
  const message = useMessage()
  const { cluster, namespace, refreshToken, refresh } = useApp()
  const { isFavorite, toggleFavorite } = useCrdFavorites()

  const [keyword, setKeyword] = useState('')
  const [statusFilter, setStatusFilter] = useState<StatusFilter>('all')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const [schemaOpen, setSchemaOpen] = useState(false)
  const [deleting, setDeleting] = useState<CrItemSummary | null>(null)
  const [deleteBusy, setDeleteBusy] = useState(false)

  // 同步复位：切换 CRD / 集群 / 命名空间时在首帧渲染前归零分页与搜索，避免跨资源污染
  const envKey = `${cluster}/${namespace}/${crdName}`
  const [prevEnv, setPrevEnv] = useState(envKey)
  if (prevEnv !== envKey) {
    setPrevEnv(envKey)
    setPage(1)
    setKeyword('')
    setStatusFilter('all')
    setSchemaOpen(false)
  }

  const debouncedKw = useDebouncedValue(keyword, 220)

  const catalogState = useApi(
    () => getCrds(cluster, ''),
    [cluster, refreshToken],
    { resetKey: cluster },
  )

  const crdMetaFromCatalog = useMemo<CrdSummary | undefined>(
    () => (catalogState.data ?? []).find((it) => it.name === crdName),
    [catalogState.data, crdName],
  )

  const siblingCrds = useMemo(() => {
    const grp = crdMetaFromCatalog?.group
    if (!grp) return []
    return (catalogState.data ?? []).filter((it) => it.group === grp)
  }, [catalogState.data, crdMetaFromCatalog])

  const itemsState = useApi(
    () =>
      getCrItems({
        crd: crdName,
        cluster,
        namespace,
        keyword: debouncedKw,
        status: statusFilter === 'all' ? '' : statusFilter,
        page,
        limit: pageSize,
      }),
    [cluster, crdName, namespace, debouncedKw, statusFilter, page, pageSize, refreshToken],
    { enabled: Boolean(crdName), resetKey: envKey },
  )

  const detailSchemaState = useApi(
    () => getCrdDetail(crdName, cluster),
    [crdName, cluster],
    { enabled: Boolean(crdName) && schemaOpen, resetKey: `${cluster}/${crdName}` },
  )

  const crdMeta = itemsState.data?.crd ?? crdMetaFromCatalog
  const isClusterScoped = crdMeta?.scope === 'Cluster'
  const showNs = !isClusterScoped && !namespace

  const brand = useMemo(
    () => resolveCrdSummaryBrand(crdMeta, crdName),
    [crdMeta, crdName],
  )

  const visiblePrinterCols = useMemo<CrdPrinterColumn[]>(() => {
    const cols = crdMeta?.printer_columns ?? []
    return cols
      .filter((col) => col.priority === 0 && col.name.toLowerCase() !== 'age')
      .slice(0, 4)
  }, [crdMeta])

  const statusPills: StatusPillItem[] = useMemo(() => {
    const counts = itemsState.data?.status_counts
    if (!counts) return []
    const list: StatusPillItem[] = [
      { key: 'all', label: '全部', count: counts.all },
      { key: 'ok', label: '正常', count: counts.ok, tone: 'ok' },
    ]
    if (counts.warn > 0) list.push({ key: 'warn', label: '关注', count: counts.warn, tone: 'warn' })
    if (counts.err > 0) list.push({ key: 'err', label: '异常', count: counts.err, tone: 'err' })
    if (counts.other > 0) list.push({ key: 'other', label: '其他', count: counts.other, tone: 'muted' })
    return list
  }, [itemsState.data])

  const isInitialLoading = itemsState.loading && !itemsState.data
  const rawItems = itemsState.data?.items ?? []
  const total = itemsState.data?.total ?? 0
  const starred = isFavorite(crdName)

  const detailHref = (item: CrItemSummary) => buildCrDetailPath(crdName, item.namespace, item.name)

  const nsColumn: DataColumn<CrItemSummary> = {
    key: 'namespace',
    title: '命名空间',
    width: NS_WIDTH,
    render: (_, row) => <Mono style={{ fontSize: 12 }}>{row.namespace || '—'}</Mono>,
  }
  const columns: DataColumn<CrItemSummary>[] = [
    {
      key: 'name',
      title: '名称',
      width: 260,
      minWidth: NAME_MIN_WIDTH,
      render: (_, row) => (
        <SimpleTooltip title={row.name}>
          <Link to={detailHref(row)} className={`${CRUMB_LINK} block min-w-0 truncate font-medium`}>
            <Mono style={{ fontSize: 13 }}>{row.name}</Mono>
          </Link>
        </SimpleTooltip>
      ),
    },
    ...(showNs ? [nsColumn] : []),
    {
      key: 'status',
      title: '状态',
      width: STATUS_WIDTH,
      render: (_, row) => (
        <SimpleTooltip title={row.status?.message || row.status?.reason || undefined}>
          <span className="inline-flex items-center gap-1.5">
            <StatusDot {...crStatusDotProps(row.status?.tone)} />
            <span style={{ fontSize: 13 }}>{row.status?.label || 'Active'}</span>
          </span>
        </SimpleTooltip>
      ),
    },
    ...visiblePrinterCols.map<DataColumn<CrItemSummary>>((col) => ({
      key: `col_${col.name}`,
      title: col.name,
      width: PRINTER_COL_WIDTH,
      render: (_, row) => (
        <Mono className="block truncate text-[var(--cds-text-secondary)]" style={{ fontSize: 12 }}>
          {row.columns?.[col.name] || '—'}
        </Mono>
      ),
    })),
    {
      key: 'age',
      title: '运行时长',
      width: AGE_WIDTH,
      align: 'right',
      render: (_, row) => <AgeCell ts={row.creation_timestamp} />,
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      render: (_, row) => (
        <RowActions
          items={[
            {
              key: 'detail',
              label: '详情 / 编辑 YAML',
              onClick: () => navigate(detailHref(row)),
            },
            'divider',
            {
              key: 'del',
              label: '删除实例',
              danger: true,
              onClick: () => setDeleting(row),
            },
          ]}
        />
      ),
    },
  ]
  const scrollX =
    260 + (showNs ? NS_WIDTH : 0) + STATUS_WIDTH + visiblePrinterCols.length * PRINTER_COL_WIDTH + AGE_WIDTH + ACTION_WIDTH

  async function confirmDelete() {
    if (!deleting) return
    setDeleteBusy(true)
    try {
      await deleteCrItem(crdName, deleting.name, deleting.namespace, cluster)
      message.success(`已删除 ${deleting.name}`)
      setDeleting(null)
      refresh()
    } catch (e) {
      message.error((e as Error).message || '删除失败')
    } finally {
      setDeleteBusy(false)
    }
  }

  return (
    <div key={crdName} className="cds-page-enter">
      <div className="mb-2.5 flex items-center gap-2 font-semibold text-[var(--cds-text-tertiary)]" style={{ fontSize: 13 }}>
        <Link to="/crds" className={CRUMB_LINK}>
          自定义资源
        </Link>
        <span>/</span>
        <Mono style={{ fontSize: 12 }}>{crdName}</Mono>
      </div>

      <PageHeader
        title={crdMeta?.kind || crdName}
        badge={
          <div className="flex flex-wrap items-center gap-2">
            {crdMeta && (
              <CrdBrandLogo
                group={crdMeta.group}
                kind={crdMeta.kind}
                categories={crdMeta.categories}
                brandKey={crdMeta.brand_key}
                ecosystem={crdMeta.ecosystem}
                size={26}
              />
            )}
            <Badge>{brand.brandLabel}</Badge>
            {crdMeta?.storage_version && <Badge>{crdMeta.storage_version}</Badge>}
            {crdMeta?.scope && (
              <Badge tone={isClusterScoped ? 'interact' : 'neutral'}>
                {isClusterScoped ? 'Cluster 全局（不按命名空间隔离）' : 'Namespaced'}
              </Badge>
            )}
          </div>
        }
        meta={
          <Mono style={{ fontSize: 12 }}>
            {crdMeta ? `${crdMeta.plural}.${crdMeta.group || 'core'}` : crdName}
          </Mono>
        }
        right={
          <div className="flex flex-wrap items-center gap-2">
            <CdsButton
              variant="secondary"
              icon={
                <Star
                  size={14}
                  aria-hidden="true"
                  fill={starred ? 'var(--cds-warning)' : 'none'}
                  style={starred ? { color: 'var(--cds-warning)' } : undefined}
                />
              }
              onClick={() => {
                if (!crdMeta) return
                toggleFavorite(toCrdFavoriteItem(crdMeta))
              }}
            >
              {starred ? '已固定到侧栏' : '收藏到侧栏'}
            </CdsButton>
            <CdsButton variant="secondary" icon={<BookOpen size={14} aria-hidden="true" />} onClick={() => setSchemaOpen(true)}>
              Schema 字段字典
            </CdsButton>
          </div>
        }
      />

      {siblingCrds.length > 1 && (
        <div
          className="mb-3 flex flex-wrap items-center gap-1.5"
          style={{
            padding: '8px 12px',
            borderRadius: 'var(--radius-card)',
            background: 'var(--cds-surface-2)',
            boxShadow: 'var(--cds-panel-shadow)',
          }}
        >
          <span className="mr-1 text-[var(--cds-text-tertiary)]" style={{ fontSize: 12 }}>
            同组资源 ({crdMeta?.group})：
          </span>
          {siblingCrds.map((sib) => {
            const active = sib.name === crdName
            return (
              <button
                key={sib.name}
                type="button"
                data-slot="crd-sibling"
                aria-current={active ? 'page' : undefined}
                onClick={() => navigate(`/crds/${encodeURIComponent(sib.name)}`)}
                className="data-[active=true]:[box-shadow:var(--cds-sandbox-shadow)]"
                data-active={active}
                style={{
                  border: 'none',
                  borderRadius: 999,
                  padding: '3px 10px',
                  fontSize: 12,
                  fontWeight: active ? 600 : 400,
                  cursor: 'pointer',
                  background: active ? 'var(--cds-surface-3)' : 'transparent',
                  color: active ? 'var(--cds-text-primary)' : 'var(--cds-text-secondary)',
                  display: 'inline-flex',
                  alignItems: 'center',
                  gap: 6,
                }}
              >
                <span>{sib.kind}</span>
                <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>
                  {sib.authorized === false || sib.instance_count < 0 ? '—' : sib.instance_count}
                </span>
              </button>
            )
          })}
        </div>
      )}

      {itemsState.error && !itemsState.data ? (
        <ErrorState
          message={itemsState.error}
          retry={itemsState.retry}
          retryingInSec={itemsState.retryingInSec}
          retryAttempt={itemsState.retryAttempt}
        />
      ) : (
        <ListCard>
          <ResourceToolbar
            search={keyword}
            onSearchChange={(v) => {
              setKeyword(v)
              setPage(1)
            }}
            searchPlaceholder={`按 ${crdMeta?.kind || 'CR'} 名称搜索…`}
            statusPills={statusPills}
            statusValue={statusFilter}
            onStatusChange={(k) => {
              setStatusFilter(k as StatusFilter)
              setPage(1)
            }}
            onRefresh={refresh}
            refreshing={itemsState.loading}
            createLabel={crdMeta?.authorized !== false ? `新建 ${crdMeta?.kind || '实例'}` : undefined}
            onCreate={
              crdMeta?.authorized !== false
                ? () => navigate(`/crds/${encodeURIComponent(crdName)}/create`)
                : undefined
            }
          />
          {!isInitialLoading && rawItems.length === 0 ? (
            <EmptyState
              title={`当前筛选下暂无 ${crdMeta?.kind || '自定义资源'} 实例`}
              hint={
                !isClusterScoped && namespace
                  ? `当前限定在命名空间「${namespace}」，可尝试切换全局命名空间或新建实例。`
                  : undefined
              }
              action={
                crdMeta?.authorized !== false ? (
                  <WriteOnly>
                    <CdsButton
                      variant="primary"
                      icon={<Plus size={14} aria-hidden="true" />}
                      onClick={() => navigate(`/crds/${encodeURIComponent(crdName)}/create`)}
                    >
                      新建 {crdMeta?.kind || '实例'}
                    </CdsButton>
                  </WriteOnly>
                ) : undefined
              }
            />
          ) : (
            <DataTable<CrItemSummary>
              rowKey={(r) => `${encodeCrNsScope(r.namespace)}/${r.name}`}
              columns={columns}
              data={rawItems}
              pagination={false}
              tableLayout="fixed"
              isInitialLoading={isInitialLoading}
              scroll={{ x: scrollX }}
            />
          )}
          {total > 0 && (
            <div className="flex justify-end px-5 py-3" style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
              <Pagination
                current={page}
                pageSize={pageSize}
                total={total}
                showSizeChanger
                pageSizeOptions={[10, 20, 50, 100]}
                showTotal={(t) => `共 ${t} 条`}
                // 改每页条数后的页码由 Pagination 原语算好后作为 p 传出（停在原来那一页第一条所在的页）
                onChange={(p, ps) => {
                  if (ps !== pageSize) setPageSize(ps)
                  setPage(p)
                }}
              />
            </div>
          )}
        </ListCard>
      )}

      <Sheet open={schemaOpen} onOpenChange={setSchemaOpen}>
        <SheetContent width={760}>
          <SheetHeader>
            <SheetTitle className="flex items-center gap-2">
              <span>{crdMeta?.kind || crdName} · OpenAPI v3 字段字典</span>
              {crdMeta?.storage_version && <Badge>{crdMeta.storage_version}</Badge>}
            </SheetTitle>
          </SheetHeader>
          <SheetBody>
            {detailSchemaState.loading && !detailSchemaState.data ? (
              <EmptyState title="正在读取 CRD OpenAPI v3 Schema…" />
            ) : detailSchemaState.error && !detailSchemaState.data ? (
              <ErrorState message={detailSchemaState.error} retry={detailSchemaState.retry} />
            ) : (
              <CrdSchemaExplorer schema={detailSchemaState.data?.open_api_v3_schema} />
            )}
          </SheetBody>
        </SheetContent>
      </Sheet>

      <ConfirmationDialog
        open={Boolean(deleting)}
        title={`删除 ${crdMeta?.kind || '自定义资源'} 实例`}
        size="sm"
        variant="danger"
        confirmLabel="确认删除"
        cancelLabel="取消"
        confirmLoading={deleteBusy}
        onClose={() => setDeleting(null)}
        onConfirm={() => void confirmDelete()}
      >
        <div className="mb-2.5 text-[var(--cds-text-secondary)]" style={{ fontSize: 13 }}>
          此操作将从集群永久移除该自定义资源实例（Operator 控制的下游工作负载可能随之变更）。
        </div>
        {deleting && (
          <div style={{ padding: '10px 12px', borderRadius: 8, background: 'var(--cds-tint-error)' }}>
            <Mono style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-error)' }}>
              {deleting.namespace ? `${deleting.namespace}/${deleting.name}` : deleting.name}
            </Mono>
          </div>
        )}
      </ConfirmationDialog>
    </div>
  )
}
