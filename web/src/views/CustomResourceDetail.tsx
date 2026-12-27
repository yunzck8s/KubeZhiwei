import { Suspense, lazy, useMemo, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import * as yaml from 'js-yaml'
import { GitCompare, Minus, Pencil, Plus, RotateCw, Star, Trash2, Undo2 } from 'lucide-react'
import { useApp } from '../context/AppContext'
import { useOptionalAuth } from '../context/AuthContext'
import { hasNamespacePerm } from '../lib/rbac'
import { useApi } from '../hooks/useApi'
import {
  deleteCrItem,
  getCrdDetail,
  getCrItemDetail,
  getEvents,
  updateCrItem,
  updateCrItemMetadata,
} from '../api/k8s'
import type { CrConditionItem, CrItemDetail, EventItem } from '../api/types'
import { age, formatDateTime } from '../lib/format'
import {
  CLUSTER_SCOPE_SENTINEL,
  crStatusDotProps,
  decodeCrNsScope,
  resolveCrdSummaryBrand,
} from '../lib/crdBrand'
import { toCrdFavoriteItem, useCrdFavorites } from '../lib/crdFavorites'
import { CrdBrandLogo } from '../components/CrdBrandLogo'
import { CrdSchemaExplorer } from '../components/CrdSchemaExplorer'
import { YamlDiffModal } from '../components/YamlDiffModal'
import { isReadonly } from '../api/auth'
import {
  Card,
  CardTitle,
  CdsButton,
  CdsMetaGrid,
  ConfirmationDialog,
  CopyButton,
  EmptyState,
  ErrorState,
  Loading,
  Mono,
  ReadonlyDisabled,
  SegmentedControl,
  SkeletonBlock,
  StatusDot,
} from '../components/ui'
import { Alert } from '../components/ui/alert'
import { Badge } from '../components/ui/badge'
import { DataTable } from '../components/ui/data-table'
import type { DataColumn } from '../components/ui/data-table-model'
import { DialogModal } from '../components/ui/dialog'
import { Input } from '../components/ui/input'
import { useMessage } from '../components/ui/use-message'
const YamlEditor = lazy(() => import('../components/YamlEditor'))

type Tab = 'overview' | 'yaml' | 'schema' | 'events'
type YamlViewMode = 'clean' | 'raw'

interface KvRow {
  k: string
  v: string
}

export function CustomResourceDetail() {
  const { crd: rawCrd = '', nsScope = CLUSTER_SCOPE_SENTINEL, name: rawName = '' } = useParams()
  const crdName = decodeURIComponent(rawCrd)
  const actualNs = decodeCrNsScope(nsScope)
  const itemName = decodeURIComponent(rawName)
  const navigate = useNavigate()
  const message = useMessage()
  const { cluster, refreshToken, refresh } = useApp()
  const auth = useOptionalAuth()
  const canWriteCr = auth?.me
    ? auth.canAccess('cluster.crd.write', { cluster, scopeLevel: 'cluster' }) ||
      (actualNs ? hasNamespacePerm(auth.me, cluster, actualNs, 'apply.yaml') : false)
    : !isReadonly()
  const { isFavorite, toggleFavorite } = useCrdFavorites()

  const [tab, setTab] = useState<Tab>('overview')
  const [yamlMode, setYamlMode] = useState<YamlViewMode>('clean')
  const [yamlDraft, setYamlDraft] = useState('')
  const [diffOpen, setDiffOpen] = useState(false)
  const [saveBusy, setSaveBusy] = useState(false)
  const [conflictErr, setConflictErr] = useState<string | null>(null)
  const [deleteOpen, setDeleteOpen] = useState(false)
  const [deleteBusy, setDeleteBusy] = useState(false)

  const [metaModalOpen, setMetaModalOpen] = useState(false)
  const [labelRows, setLabelRows] = useState<KvRow[]>([])
  const [annoRows, setAnnoRows] = useState<KvRow[]>([])
  const [metaBusy, setMetaBusy] = useState(false)

  const resetKey = `${cluster}/${crdName}/${actualNs || CLUSTER_SCOPE_SENTINEL}/${itemName}`
  const [prevReset, setPrevReset] = useState(resetKey)
  if (prevReset !== resetKey) {
    setPrevReset(resetKey)
    setTab('overview')
    setConflictErr(null)
    setDiffOpen(false)
    setDeleteOpen(false)
    setMetaModalOpen(false)
  }

  const itemState = useApi(
    () => getCrItemDetail(crdName, itemName, actualNs, cluster),
    [crdName, itemName, actualNs, cluster, refreshToken],
    { enabled: Boolean(crdName && itemName), resetKey },
  )

  const crdDetailState = useApi(
    () => getCrdDetail(crdName, cluster),
    [crdName, cluster],
    { enabled: Boolean(crdName), resetKey: `${cluster}/${crdName}` },
  )

  const eventsState = useApi(
    () => getEvents({ cluster, namespace: actualNs }, 120),
    [cluster, actualNs, refreshToken],
    { enabled: tab === 'events' && Boolean(crdName && itemName), resetKey: `${cluster}/${actualNs || '_all'}` },
  )

  const detail = itemState.data
  const crdMeta = crdDetailState.data ?? detail?.crd

  const [prevDetail, setPrevDetail] = useState<CrItemDetail | null>(null)
  const [prevYamlMode, setPrevYamlMode] = useState<YamlViewMode>(yamlMode)
  if (detail && (detail !== prevDetail || yamlMode !== prevYamlMode)) {
    setPrevDetail(detail)
    setPrevYamlMode(yamlMode)
    setYamlDraft(yamlMode === 'raw' ? detail.raw_yaml : detail.clean_yaml)
    if (detail !== prevDetail) setConflictErr(null)
  }

  const baseYaml = detail ? (yamlMode === 'raw' ? detail.raw_yaml : detail.clean_yaml) : ''

  const crdSchema = useMemo(() => {
    if (!crdDetailState.data) return undefined
    const d = crdDetailState.data
    return {
      crdName: d.name,
      schema: d.open_api_v3_schema,
      group: d.group,
      version: d.storage_version,
      kind: d.kind,
    }
  }, [crdDetailState.data])

  const brand = useMemo(
    () => resolveCrdSummaryBrand(crdMeta, crdName),
    [crdMeta, crdName],
  )

  const relatedEvents = useMemo<EventItem[]>(() => {
    const items = eventsState.data?.items ?? []
    return items.filter((ev) => ev.object?.includes(itemName))
  }, [eventsState.data, itemName])

  const listHref = `/crds/${encodeURIComponent(crdName)}`
  const starred = isFavorite(crdName)

  function openDiffReview() {
    try {
      const parsed = yaml.load(yamlDraft)
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
        message.error('YAML 内容无效：必须是单个对象文档')
        return
      }
    } catch (e) {
      message.error(`YAML 解析失败：${(e as Error).message}`)
      return
    }
    setDiffOpen(true)
  }

  async function confirmYamlUpdate() {
    if (!detail) return
    setSaveBusy(true)
    setConflictErr(null)
    try {
      await updateCrItem({
        crd: crdName,
        namespace: actualNs,
        name: itemName,
        yaml: yamlDraft,
        base_generation: detail.generation,
        base_resource_version: detail.resource_version,
        cluster,
      })
      message.success(`已保存 ${detail.kind} ${detail.name}`)
      setDiffOpen(false)
      refresh()
    } catch (e) {
      const err = e as Error & { status?: number }
      const msg = err.message || '更新失败'
      setDiffOpen(false)
      if (err.status === 409 || msg.includes('generation') || msg.includes('并发')) {
        setConflictErr(msg)
      }
      message.error(msg)
    } finally {
      setSaveBusy(false)
    }
  }

  function openMetaEditor() {
    if (!detail) return
    setLabelRows(Object.entries(detail.labels ?? {}).map(([k, v]) => ({ k, v })))
    setAnnoRows(Object.entries(detail.annotations ?? {}).map(([k, v]) => ({ k, v })))
    setMetaModalOpen(true)
  }

  async function saveMetadata() {
    if (!detail) return
    const labels: Record<string, string> = {}
    for (const r of labelRows) {
      if (r.k.trim()) labels[r.k.trim()] = r.v
    }
    const annotations: Record<string, string> = {}
    for (const r of annoRows) {
      if (r.k.trim()) annotations[r.k.trim()] = r.v
    }
    setMetaBusy(true)
    try {
      await updateCrItemMetadata({
        crd: crdName,
        namespace: actualNs,
        name: itemName,
        labels,
        annotations,
        cluster,
      })
      message.success('元数据（Labels / Annotations）已更新')
      setMetaModalOpen(false)
      refresh()
    } catch (e) {
      message.error((e as Error).message || '更新元数据失败')
    } finally {
      setMetaBusy(false)
    }
  }

  async function confirmDelete() {
    setDeleteBusy(true)
    try {
      await deleteCrItem(crdName, itemName, actualNs, cluster)
      message.success(`已删除 ${itemName}`)
      setDeleteOpen(false)
      navigate(listHref)
    } catch (e) {
      message.error((e as Error).message || '删除失败')
    } finally {
      setDeleteBusy(false)
    }
  }

  const tabs: { value: Tab; label: string }[] = [
    { value: 'overview', label: '概览与元数据' },
    { value: 'yaml', label: canWriteCr ? 'YAML 编辑' : 'YAML 查看' },
    { value: 'schema', label: 'Schema 字段字典' },
    { value: 'events', label: '关联事件' },
  ]

  const condCols: DataColumn<CrConditionItem>[] = [
    { key: 'type', title: '类型', width: 160, render: (_, r) => <Mono style={{ fontSize: 12, fontWeight: 600 }}>{r.type}</Mono> },
    {
      key: 'status',
      title: '状态',
      width: 90,
      render: (_, r) => <Badge tone={r.status === 'True' ? 'success' : r.status === 'False' ? 'error' : 'neutral'}>{r.status}</Badge>,
    },
    { key: 'reason', title: '原因', width: 180, render: (_, r) => <Mono style={{ fontSize: 12 }}>{r.reason || '—'}</Mono> },
    { key: 'ts', title: '变更时间', width: 170, render: (_, r) => <Mono style={{ fontSize: 12 }}>{r.last_transition_time ? formatDateTime(r.last_transition_time) : '—'}</Mono> },
    { key: 'message', title: '消息', render: (_, r) => <span style={{ fontSize: 12 }}>{r.message || '—'}</span> },
  ]

  const eventCols: DataColumn<EventItem>[] = [
    { key: 'type', title: '级别', width: 90, render: (_, r) => <Badge tone={r.type === 'Warning' ? 'warning' : 'neutral'}>{r.type}</Badge> },
    { key: 'reason', title: '原因', width: 160, render: (_, r) => <Mono style={{ fontSize: 12 }}>{r.reason}</Mono> },
    { key: 'object', title: '对象', width: 220, render: (_, r) => <Mono style={{ fontSize: 12 }}>{r.object}</Mono> },
    { key: 'count', title: '次数', width: 70, align: 'right', render: (_, r) => <Mono style={{ fontSize: 12 }}>{r.count}</Mono> },
    { key: 'message', title: '消息', render: (_, r) => r.message },
    { key: 'lastTimestamp', title: '最近发生', width: 150, render: (_, r) => <Mono style={{ fontSize: 12 }}>{age(r.lastTimestamp)}前</Mono> },
  ]

  const metaItems = detail
    ? [
        { key: 'apiVersion', label: 'API Version', value: detail.api_version, mono: true },
        { key: 'kind', label: 'Kind', value: detail.kind, mono: true },
        { key: 'crd', label: 'CRD 定义', value: crdName, mono: true },
        { key: 'scope', label: '作用域 / 命名空间', value: detail.namespace ? `Namespaced (${detail.namespace})` : 'Cluster 全局', mono: true },
        {
          key: 'status',
          label: '当前状态',
          value: (
            <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
              <StatusDot {...crStatusDotProps(detail.status?.tone)} />
              <span>{detail.status?.label || 'Active'}</span>
              {detail.status?.reason && <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>({detail.status.reason})</Mono>}
            </span>
          ),
        },
        { key: 'generation', label: 'Generation', value: String(detail.generation), mono: true },
        { key: 'rv', label: 'ResourceVersion', value: detail.resource_version || '—', mono: true },
        { key: 'uid', label: 'UID', value: detail.uid || '—', mono: true },
        { key: 'created', label: '创建时间', value: `${formatDateTime(detail.creation_timestamp)}（${age(detail.creation_timestamp)}前）`, mono: true },
        ...Object.entries(detail.columns ?? {}).map(([k, v]) => ({
          key: `col_${k}`,
          label: k,
          value: v || '—',
          mono: true,
        })),
      ]
    : []

  const crumbLink = 'cds-link [--cds-link-color:var(--cds-interact-text)] [--cds-link-hover-color:var(--cds-interact-hover)]'
  const labelCount = Object.keys(detail?.labels ?? {}).length
  const annoCount = Object.keys(detail?.annotations ?? {}).length

  return (
    <div className="cds-page-enter">
      <div className="mb-3 flex items-center gap-2 font-semibold text-[var(--cds-text-tertiary)]" style={{ fontSize: 13 }}>
        <Link to="/crds" className={crumbLink}>
          自定义资源
        </Link>
        <span>/</span>
        <Link to={listHref} className={crumbLink}>
          {crdMeta?.kind || crdName}
        </Link>
        <span>/</span>
        <Mono style={{ fontSize: 12 }}>{itemName}</Mono>
      </div>

      <Card style={{ marginBottom: 14 }}>
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div style={{ minWidth: 0 }}>
            <div className="flex flex-wrap items-center gap-2.5">
              {crdMeta && (
                <CrdBrandLogo
                  group={crdMeta.group}
                  kind={crdMeta.kind}
                  categories={crdMeta.categories}
                  brandKey={crdMeta.brand_key}
                  ecosystem={crdMeta.ecosystem}
                  size={28}
                />
              )}
              <Badge>{brand.brandLabel}</Badge>
              <h1 style={{ margin: 0, fontSize: 20, fontWeight: 600, letterSpacing: '-0.02em', wordBreak: 'break-all' }}>
                <Mono style={{ fontSize: 20 }}>{itemName}</Mono>
              </h1>
              <CopyButton text={itemName} size="xs" />
            </div>
            <div className="mt-2.5 flex flex-wrap items-center gap-2">
              <Badge>{actualNs ? `命名空间: ${actualNs}` : 'Cluster 全局'}</Badge>
              {detail?.api_version && <Badge>{detail.api_version}</Badge>}
              {detail && (
                <span className="inline-flex items-center gap-1.5 text-[var(--cds-text-secondary)]" style={{ fontSize: 12 }}>
                  <StatusDot {...crStatusDotProps(detail.status?.tone)} />
                  <span>{detail.status?.label || 'Active'}</span>
                </span>
              )}
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {crdMeta && (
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
                onClick={() => toggleFavorite(toCrdFavoriteItem(crdMeta))}
              >
                {starred ? '已固定到侧栏' : '收藏到侧栏'}
              </CdsButton>
            )}
            <CdsButton variant="secondary" icon={<RotateCw size={14} aria-hidden="true" />} loading={itemState.loading} onClick={refresh}>
              刷新
            </CdsButton>
            {canWriteCr && (
              <CdsButton variant="danger" icon={<Trash2 size={14} aria-hidden="true" />} onClick={() => setDeleteOpen(true)}>
                删除实例
              </CdsButton>
            )}
          </div>
        </div>

        <div style={{ marginTop: 16 }}>
          <SegmentedControl<Tab> value={tab} onChange={(v) => setTab(v)} options={tabs} />
        </div>
      </Card>

      {itemState.loading && !detail ? (
        <Card>
          <SkeletonBlock rows={7} />
        </Card>
      ) : itemState.error && !detail ? (
        <ErrorState message={itemState.error} retry={itemState.retry} />
      ) : !detail ? (
        <Card>
          <EmptyState title="自定义资源实例不存在或已被删除" />
        </Card>
      ) : (
        <>
          {tab === 'overview' && (
            <div className="flex flex-col gap-3.5">
              <Card>
                <div style={{ marginBottom: 12 }}>
                  <CardTitle>基础信息与 Printer Columns</CardTitle>
                </div>
                <CdsMetaGrid columns={2} size="sm" items={metaItems} />
              </Card>

              {detail.conditions.length > 0 && (
                <Card>
                  <div style={{ marginBottom: 12 }}>
                    <CardTitle>{`Conditions 状态条件 (${detail.conditions.length})`}</CardTitle>
                  </div>
                  <DataTable<CrConditionItem>
                    rowKey={(r) => `${r.type}-${r.last_transition_time || ''}`}
                    size="small"
                    pagination={false}
                    columns={condCols}
                    data={detail.conditions}
                  />
                </Card>
              )}

              <Card>
                <div className="mb-3 flex items-center justify-between">
                  <CardTitle>标签 (Labels) 与注解 (Annotations)</CardTitle>
                  {canWriteCr && (
                    <CdsButton size="sm" variant="secondary" icon={<Pencil size={14} aria-hidden="true" />} onClick={openMetaEditor}>
                      编辑元数据
                    </CdsButton>
                  )}
                </div>
                <div className="flex flex-col gap-3.5">
                  <div>
                    <div className="mb-2 font-semibold text-[var(--cds-text-tertiary)]" style={{ fontSize: 12 }}>
                      Labels ({labelCount})
                    </div>
                    <div className="flex flex-wrap gap-1.5">
                      {Object.entries(detail.labels ?? {}).map(([k, v]) => (
                        <Badge key={k} tone="info">
                          <Mono style={{ fontSize: 12 }}>{`${k}=${v}`}</Mono>
                        </Badge>
                      ))}
                      {labelCount === 0 && <span className="text-[var(--cds-text-muted)]" style={{ fontSize: 12 }}>无标签</span>}
                    </div>
                  </div>

                  <div>
                    <div className="mb-2 font-semibold text-[var(--cds-text-tertiary)]" style={{ fontSize: 12 }}>
                      Annotations ({annoCount})
                    </div>
                    <div className="flex flex-col gap-1.5">
                      {Object.entries(detail.annotations ?? {}).map(([k, v]) => (
                        <div
                          key={k}
                          className="flex gap-3"
                          style={{ padding: '8px 12px', borderRadius: 8, background: 'var(--cds-surface-3)' }}
                        >
                          <Mono style={{ fontSize: 12, color: 'var(--cds-info)', flexShrink: 0, maxWidth: 320, wordBreak: 'break-all' }}>
                            {k}
                          </Mono>
                          <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)', wordBreak: 'break-all' }}>
                            {v}
                          </Mono>
                        </div>
                      ))}
                      {annoCount === 0 && <span className="text-[var(--cds-text-muted)]" style={{ fontSize: 12 }}>无注解</span>}
                    </div>
                  </div>
                </div>
              </Card>
            </div>
          )}

          {tab === 'yaml' && (
            <Card>
              {conflictErr && (
                <Alert
                  tone="warning"
                  showIcon
                  className="mb-3"
                  title="检测到并发修改（乐观锁冲突）"
                  description={conflictErr}
                  action={
                    <CdsButton size="sm" variant="primary" onClick={refresh}>
                      重新加载线上最新版本
                    </CdsButton>
                  }
                />
              )}
              <div className="mb-3 flex flex-wrap items-center justify-between gap-2.5">
                <SegmentedControl<YamlViewMode>
                  value={yamlMode}
                  onChange={(v) => setYamlMode(v)}
                  options={[
                    { value: 'clean', label: '精简视图（隐藏 managedFields）' },
                    { value: 'raw', label: '完整原始视图' },
                  ]}
                />

                {canWriteCr && (
                  <div className="flex items-center gap-2">
                    <CdsButton
                      variant="secondary"
                      icon={<Undo2 size={14} aria-hidden="true" />}
                      disabled={yamlDraft === baseYaml || undefined}
                      onClick={() => {
                        setYamlDraft(baseYaml)
                        setConflictErr(null)
                      }}
                    >
                      还原改动
                    </CdsButton>
                    <CdsButton
                      variant="primary"
                      icon={<GitCompare size={14} aria-hidden="true" />}
                      disabled={yamlDraft === baseYaml || undefined}
                      onClick={openDiffReview}
                    >
                      审查差异并保存
                    </CdsButton>
                  </div>
                )}
              </div>

              <ReadonlyDisabled
                perm={actualNs ? ['cluster.crd.write', 'apply.yaml'] : 'cluster.crd.write'}
                cluster={cluster}
                namespace={actualNs}
                scopeLevel={actualNs ? undefined : 'cluster'}
              >
                <Suspense fallback={<Loading label="正在加载 YAML 编辑器…" rows={6} />}>
                  <YamlEditor
                    value={yamlDraft}
                    originalValue={baseYaml}
                    filename={`${detail.name}.yaml`}
                    crdSchema={crdSchema}
                    readOnly={!canWriteCr}
                    onChange={setYamlDraft}
                    height={560}
                  />
                </Suspense>
              </ReadonlyDisabled>
            </Card>
          )}

          {tab === 'schema' && (
            <Card>
              <div style={{ marginBottom: 12 }}>
                <CardTitle>OpenAPI v3 Schema 字段字典</CardTitle>
              </div>
              {crdDetailState.loading && !crdDetailState.data ? (
                <SkeletonBlock rows={6} />
              ) : (
                <CrdSchemaExplorer schema={crdDetailState.data?.open_api_v3_schema} />
              )}
            </Card>
          )}

          {tab === 'events' && (
            <Card>
              <div style={{ marginBottom: 12 }}>
                <CardTitle>{`关联 K8s 事件 (${relatedEvents.length})`}</CardTitle>
              </div>
              {eventsState.loading && !eventsState.data ? (
                <SkeletonBlock rows={5} />
              ) : relatedEvents.length === 0 ? (
                <EmptyState title={`暂无与 ${itemName} 相关的近期事件`} />
              ) : (
                <DataTable<EventItem>
                  rowKey={(r) => `${r.lastTimestamp}-${r.reason}-${r.message}`}
                  size="small"
                  pagination={false}
                  data={relatedEvents}
                  columns={eventCols}
                />
              )}
            </Card>
          )}
        </>
      )}

      <YamlDiffModal
        open={diffOpen}
        title={`审查 ${detail?.kind || 'CR'} 变更并保存`}
        filename={`${itemName}.yaml`}
        oldYaml={baseYaml}
        newYaml={yamlDraft}
        confirmLabel="确认提交更新"
        confirmLoading={saveBusy}
        onClose={() => setDiffOpen(false)}
        onConfirm={() => void confirmYamlUpdate()}
      />

      <DialogModal
        title={`编辑元数据 · ${itemName}`}
        open={metaModalOpen}
        onOpenChange={setMetaModalOpen}
        onOk={() => void saveMetadata()}
        confirmLoading={metaBusy}
        okText="保存元数据"
        cancelText="取消"
        width={680}
      >
        <div className="mt-2 flex flex-col gap-4">
          <KvEditor
            title="Labels"
            addLabel="添加 Label"
            rowName="标签"
            rows={labelRows}
            setRows={setLabelRows}
            removeAria="删除标签行"
          />
          <KvEditor
            title="Annotations"
            addLabel="添加 Annotation"
            rowName="注解"
            rows={annoRows}
            setRows={setAnnoRows}
            removeAria="删除注解行"
          />
        </div>
      </DialogModal>

      <ConfirmationDialog
        open={deleteOpen}
        title={`删除 ${detail?.kind || '自定义资源'} 实例`}
        size="sm"
        variant="danger"
        confirmLabel="确认删除"
        cancelLabel="取消"
        confirmLoading={deleteBusy}
        onClose={() => setDeleteOpen(false)}
        onConfirm={() => void confirmDelete()}
      >
        <div style={{ fontSize: 13, color: 'var(--cds-text-secondary)', marginBottom: 10 }}>
          删除后无法恢复，相关联的 Operator 状态将同步受影响。
        </div>
        <div style={{ padding: '10px 12px', borderRadius: 8, background: 'var(--cds-tint-error)' }}>
          <Mono style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-error)' }}>
            {actualNs ? `${actualNs}/${itemName}` : itemName}
          </Mono>
        </div>
      </ConfirmationDialog>
    </div>
  )
}

// 元数据弹窗里的一组键值行（Labels / Annotations 共用）；行为与迁移前一致：行内改 key / value、加行、删行
// 导出只为渲染测试直接挂载（r11-fix-b.test.tsx）；页面内仍只由本文件使用
export function KvEditor({
  title,
  addLabel,
  rowName,
  rows,
  setRows,
  removeAria,
}: {
  title: string
  addLabel: string
  rowName: string
  rows: KvRow[]
  setRows: (updater: (rows: KvRow[]) => KvRow[]) => void
  removeAria: string
}) {
  return (
    <div>
      <div className="mb-2 flex items-center justify-between">
        <span style={{ fontSize: 13, fontWeight: 600 }}>{title}</span>
        <CdsButton size="sm" variant="secondary" icon={<Plus size={14} aria-hidden="true" />} onClick={() => setRows((rs) => [...rs, { k: '', v: '' }])}>
          {addLabel}
        </CdsButton>
      </div>
      <div className="flex flex-col gap-2">
        {rows.map((row, idx) => (
          <div key={`${title}_${idx}`} className="flex items-center gap-2">
            <Input
              placeholder="Key"
              aria-label={`${rowName}键 ${idx + 1}`}
              value={row.k}
              onValueChange={(v) => setRows((rs) => rs.map((r, i) => (i === idx ? { ...r, k: v } : r)))}
            />
            <Input
              placeholder="Value"
              aria-label={`${rowName}值 ${idx + 1}`}
              value={row.v}
              onValueChange={(v) => setRows((rs) => rs.map((r, i) => (i === idx ? { ...r, v } : r)))}
            />
            <CdsButton
              variant="secondary"
              size="icon"
              aria-label={`${removeAria} ${idx + 1}`}
              style={{ width: 'var(--cds-h-control)', height: 'var(--cds-h-control)', flex: 'none' }}
              icon={<Minus size={14} aria-hidden="true" />}
              onClick={() => setRows((rs) => rs.filter((_, i) => i !== idx))}
            />
          </div>
        ))}
      </div>
    </div>
  )
}
