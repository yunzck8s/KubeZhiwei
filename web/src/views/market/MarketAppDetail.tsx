import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import * as yaml from 'js-yaml'
import { CloudUpload, Rocket, Trash2 } from 'lucide-react'
import { deleteMarketApp, getMarketChartDetail, syncAllMarketAppImages } from '../../api/market'
import type { MarketAppDetailResp, MarketChartVersion, MarketReleaseItem } from '../../api/market'
import { deleteMarketChartVersion } from '../../api/marketStorage'
import { listMarketStacks, uninstallMarketStack } from '../../api/marketStack'
import type { MarketStackInstanceView, MarketStackSpec, MarketStackStepSpec } from '../../api/marketStack'
import { useApp } from '../../context/AppContext'
import { useApi } from '../../hooks/useApi'
import { Markdown } from '../../components/Markdown'
import { RowActions } from '../../components/list'
import {
  Card, CdsButton, CdsMetaGrid, ConfirmationDialog, CopyButton, EmptyState, ErrorState,
  Mono, SegmentedControl, SkeletonBlock, StatusDot, StreamingDiffViewer, WriteOnly,
} from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Breadcrumb } from '../../components/ui/breadcrumb'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Select } from '../../components/ui/select'
import { Text } from '../../components/ui/typography'
import { useMessage } from '../../components/ui/use-message'
import { formatBytes, formatDateTime } from '../../lib/format'
import {
  STACK_INSTANCE_STATUS_META, classifyMarketUpdate, getPackageFormatLabel,
  getRuntimeTypeMeta, getVariantLabel, isStackApp, pickImageSyncRecord,
} from '../../lib/marketModel'
import { groupImageArtifactsByArchive, sumDeduplicatedArchiveBytes } from '../../lib/marketStorageModel'
import { MarketImageArtifactsTab } from './MarketImageArtifactsTab'
import { MarketStackSpecPanels } from './MarketStackSpecPanels'
import { tagColorToTone } from './marketTagTone'

export interface MarketAppDetailProps {
  appId: string
  canMarketRead: boolean
  detail: MarketAppDetailResp | null
  loading: boolean
  error: string | null
  onRetry: () => void
  onRefresh: () => void
  onOpenUpload: (presetAppId: string) => void
  onOpenDeploy: (opts: {
    mode: 'install' | 'upgrade_image' | 'upgrade_chart'
    chartVersion?: string
    variant?: string
    release?: MarketReleaseItem | null
  }) => void
  onOpenStackWizard?: (opts: {
    mode: 'install' | 'upgrade' | 'inspect'
    chartVersion?: string
    instance?: MarketStackInstanceView | null
  }) => void
}

// === Pure Helpers ===
function computeTopoLayers(steps?: MarketStackStepSpec[] | null): MarketStackStepSpec[][] {
  if (!Array.isArray(steps) || steps.length === 0) return []
  const byId = new Map<string, MarketStackStepSpec>()
  for (const s of steps) {
    if (s?.id) byId.set(s.id, s)
  }
  const memo = new Map<string, number>()
  const visiting = new Set<string>()
  const depthOf = (id: string): number => {
    const cached = memo.get(id)
    if (cached !== undefined) return cached
    if (visiting.has(id) || !byId.has(id)) return 0
    visiting.add(id)
    let maxParent = -1
    for (const dep of byId.get(id)!.depends_on ?? []) {
      if (dep && dep !== id && byId.has(dep)) maxParent = Math.max(maxParent, depthOf(dep))
    }
    visiting.delete(id)
    const depth = maxParent + 1
    memo.set(id, depth)
    return depth
  }
  const buckets = new Map<number, MarketStackStepSpec[]>()
  for (const s of steps) {
    const d = s?.id ? depthOf(s.id) : 0
    const arr = buckets.get(d) ?? []
    arr.push(s)
    buckets.set(d, arr)
  }
  return Array.from(buckets.keys()).toSorted((a, b) => a - b).map((k) => buckets.get(k)!)
}

function serializeStackSpecYaml(spec?: MarketStackSpec | null): string {
  return spec ? yaml.dump(spec, { noRefs: true, lineWidth: 120, sortKeys: false }) : ''
}

function isChartVersionInUse(
  chart: Pick<MarketChartVersion, 'id' | 'version' | 'variant'>,
  releases: Array<Pick<MarketReleaseItem, 'chart_version' | 'variant'>>,
  stackInstances: Array<Pick<MarketStackInstanceView, 'chart_version_id' | 'chart_version' | 'status'>>,
): string | null {
  const cVar = (chart.variant || 'default').trim() || 'default'
  const relHits = releases.filter((r) => r.chart_version === chart.version && ((r.variant || 'default').trim() || 'default') === cVar).length
  const stackHits = stackInstances.filter((inst) => {
    if ((inst.status ?? '').trim().toLowerCase() === 'uninstalled') return false
    return chart.id && inst.chart_version_id ? inst.chart_version_id === chart.id : inst.chart_version === chart.version
  }).length
  if (relHits === 0 && stackHits === 0) return null
  const refs: string[] = []
  if (relHits > 0) refs.push(`${relHits} 个 Release`)
  if (stackHits > 0) refs.push(`${stackHits} 个 Stack 实例`)
  return `当前仍被 ${refs.join('、')} 引用，请先升级或卸载实例后再删除版本`
}
// === End Pure Helpers ===

function chartOptionKey(c: Pick<MarketChartVersion, 'version' | 'variant'>): string {
  return `${c.version}::${c.variant || 'default'}`
}

function parseChartOptionKey(key: string): { version: string; variant?: string } {
  const idx = key.lastIndexOf('::')
  if (idx < 0) return { version: key }
  const variant = key.slice(idx + 2)
  return { version: key.slice(0, idx), variant: variant && variant !== 'default' ? variant : undefined }
}

type DetailTab = 'overview' | 'charts' | 'images' | 'releases'

// 表格单元格里放 xs 按钮：包一层 1lh 高的容器，不撑高行（手册 §12.2）
const CELL_ACTIONS = 'inline-flex h-[1lh] items-center justify-center gap-1.5 align-top'
const sectionTitle = 'text-body font-semibold text-[var(--cds-text-primary)]'
const confirmChip = 'px-3 py-2 rounded-md bg-[var(--cds-surface-3)]'

export function MarketAppDetail({
  appId, canMarketRead, detail, loading, error, onRetry, onRefresh, onOpenUpload, onOpenDeploy, onOpenStackWizard,
}: MarketAppDetailProps) {
  const navigate = useNavigate()
  const { cluster, refreshToken } = useApp()
  const message = useMessage()

  const [prevAppId, setPrevAppId] = useState(appId)
  const [tab, setTab] = useState<DetailTab>('overview')
  const [deleteOpen, setDeleteOpen] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const [deleteChartTarget, setDeleteChartTarget] = useState<MarketChartVersion | null>(null)
  const [deletingChart, setDeletingChart] = useState(false)
  const [uninstallTarget, setUninstallTarget] = useState<MarketStackInstanceView | null>(null)
  const [uninstalling, setUninstalling] = useState(false)
  const [syncingAll, setSyncingAll] = useState(false)
  const [diffBaseKey, setDiffBaseKey] = useState('')
  const [diffTargetKey, setDiffTargetKey] = useState('')

  if (prevAppId !== appId) {
    setPrevAppId(appId)
    setTab('overview')
    setDeleteOpen(false)
    setDeleteChartTarget(null)
    setUninstallTarget(null)
    setDiffBaseKey('')
    setDiffTargetKey('')
  }

  const charts = useMemo(() => detail?.charts ?? [], [detail?.charts])
  const images = useMemo(() => detail?.images ?? [], [detail?.images])
  const allReleases = useMemo(() => detail?.releases ?? [], [detail?.releases])
  const releases = useMemo(() => (cluster ? allReleases.filter((r) => r.cluster === cluster) : allReleases), [allReleases, cluster])
  const showClusterCol = !cluster

  const app = detail?.app
  const runtimeMeta = getRuntimeTypeMeta(app?.runtime_type)
  const stackApp = isStackApp(app, charts)
  const activeStackSpec = useMemo(() => charts.find((c) => c.stack_spec)?.stack_spec ?? null, [charts])
  const topoLayers = useMemo(() => computeTopoLayers(activeStackSpec?.steps), [activeStackSpec?.steps])
  const isBinaryApp = runtimeMeta.runtimeType === 'binary'
  const isToolImageApp = runtimeMeta.runtimeType === 'tool_image'

  const dedupGroups = useMemo(() => groupImageArtifactsByArchive(images), [images])
  const dedupBytes = useMemo(() => sumDeduplicatedArchiveBytes(dedupGroups), [dedupGroups])
  const retentionSummary = useMemo(() => {
    if (images.length === 0) return '无离线镜像归档'
    const pinned = app?.pinned_archive_count ?? dedupGroups.filter((g) => g.tar_status === 'pinned').length
    const evicted = app?.evicted_image_count ?? images.filter((i) => i.tar_status === 'evicted').length
    const parts: string[] = []
    if (pinned > 0) parts.push(`${pinned} 归档固定`)
    if (evicted > 0) parts.push(`${evicted} 镜像已淘汰`)
    if (app?.soonest_expire_at) parts.push(`最近过期 ${formatDateTime(app.soonest_expire_at)}`)
    return parts.length > 0 ? parts.join(' · ') : '按系统留存策略滑动续期'
  }, [images, dedupGroups, app])

  const stackAppId = app?.id || appId
  const stacksApi = useApi(
    () => listMarketStacks({ app_id: stackAppId, cluster: cluster || undefined }),
    [stackAppId, cluster, refreshToken],
    { enabled: canMarketRead && stackApp, resetKey: `${stackAppId}/${cluster || 'all'}` },
  )
  const stackInstances = useMemo(() => stacksApi.data?.items ?? [], [stacksApi.data?.items])

  const effTargetKey = diffTargetKey || (charts[0] ? chartOptionKey(charts[0]) : '')
  const effBaseKey = diffBaseKey || (charts[1] ? chartOptionKey(charts[1]) : charts[0] ? chartOptionKey(charts[0]) : '')
  const targetParsed = parseChartOptionKey(effTargetKey)
  const baseParsed = parseChartOptionKey(effBaseKey)

  const diffApi = useApi(
    async () => {
      const baseRes = await getMarketChartDetail(appId, baseParsed.version, baseParsed.variant).catch(() => null)
      const targetRes = effTargetKey === effBaseKey
        ? baseRes
        : await getMarketChartDetail(appId, targetParsed.version, targetParsed.variant).catch(() => null)
      if (stackApp) {
        const baseFallback = charts.find((c) => chartOptionKey(c) === effBaseKey)?.stack_spec
        const targetFallback = charts.find((c) => chartOptionKey(c) === effTargetKey)?.stack_spec
        return {
          baseYaml: serializeStackSpecYaml(baseRes?.chart?.stack_spec ?? baseFallback),
          targetYaml: serializeStackSpecYaml(targetRes?.chart?.stack_spec ?? targetFallback),
        }
      }
      return { baseYaml: baseRes?.default_values_yaml ?? '', targetYaml: targetRes?.default_values_yaml ?? '' }
    },
    [appId, effBaseKey, effTargetKey, stackApp],
    { enabled: canMarketRead && tab === 'charts' && Boolean(appId && targetParsed.version), resetKey: `${appId}/${effBaseKey}/${effTargetKey}/${stackApp ? 'stack' : 'helm'}` },
  )
  const diffLoading = diffApi.loading && !diffApi.data

  async function handleSyncAllImages() {
    setSyncingAll(true)
    try {
      const res = await syncAllMarketAppImages(appId, { cluster: cluster || undefined })
      if (res.failed > 0) message.warning(`批量同步完成：成功 ${res.synced}/${res.total}，失败 ${res.failed}`)
      else message.success(`已同步全部 ${res.synced}/${res.total} 个镜像至当前集群仓库`)
      onRefresh()
    } catch (e) {
      message.error((e as Error).message || '批量同步镜像失败')
    } finally {
      setSyncingAll(false)
    }
  }

  async function handleDeleteApp() {
    setDeleting(true)
    try {
      await deleteMarketApp(appId, allReleases.length > 0 || stackInstances.length > 0)
      message.success(`应用 ${appId} 已移除`)
      setDeleteOpen(false)
      navigate('/market')
    } catch (e) {
      message.error((e as Error).message || '删除应用失败')
    } finally {
      setDeleting(false)
    }
  }

  async function handleDeleteChartVersion() {
    if (!deleteChartTarget) return
    setDeletingChart(true)
    try {
      const res = await deleteMarketChartVersion(appId, deleteChartTarget.version, deleteChartTarget.variant)
      const extra = res.deleted_images ? `（同步清理 ${res.deleted_images} 个孤立镜像制品）` : ''
      message.success(`版本 ${deleteChartTarget.version} 已删除${extra}`)
      setDeleteChartTarget(null)
      onRefresh()
    } catch (e) {
      message.error((e as Error).message || '删除 Chart 版本失败')
    } finally {
      setDeletingChart(false)
    }
  }

  async function handleUninstallStack() {
    if (!uninstallTarget) return
    setUninstalling(true)
    try {
      await uninstallMarketStack(uninstallTarget.id)
      message.success(`Stack 实例 ${uninstallTarget.instance_name} 已开始卸载`)
      setUninstallTarget(null)
      onRefresh()
    } catch (e) {
      message.error((e as Error).message || '卸载 Stack 实例失败')
    } finally {
      setUninstalling(false)
    }
  }

  const monoSub = { fontSize: 12, color: 'var(--cds-text-tertiary)' } as const
  const clusterCol = <T extends { cluster?: string }>(width: number): DataColumn<T> => ({ key: 'cluster', title: '集群', width, render: (_, r) => <Mono>{r.cluster || '—'}</Mono> })

  const chartColumns: DataColumn<MarketChartVersion>[] = [
    { key: 'version', title: 'Chart 版本', width: 120, render: (_, r) => <Mono className="font-semibold">{r.version}</Mono> },
    {
      key: 'variant',
      title: '变体 / 包形态',
      width: 195,
      render: (_, r) => (
        <div className="flex flex-wrap gap-1">
          <Tag tone={tagColorToTone(r.variant && r.variant !== 'default' ? 'blue' : 'default')}>
            {getVariantLabel(r.variant, r.variant_label)}
          </Tag>
          {r.package_format && <Tag>{getPackageFormatLabel(r.package_format)}</Tag>}
        </div>
      ),
    },
    { key: 'app_version', title: 'App 版本', width: 115, render: (_, r) => <Mono style={{ color: 'var(--cds-text-secondary)' }}>{r.app_version || '—'}</Mono> },
    { key: 'status', title: '状态', width: 85, render: (_, r) => <Tag tone={tagColorToTone(r.status === 'deprecated' ? 'default' : 'success')}>{r.status === 'deprecated' ? '已弃用' : '可用'}</Tag> },
    { key: 'size', title: '体积', width: 85, align: 'right', render: (_, r) => <Mono style={{ fontSize: 12 }}>{formatBytes(r.chart_size)}</Mono> },
    { key: 'created', title: '入库时间', width: 155, render: (_, r) => <Mono style={monoSub}>{formatDateTime(r.created_at)}</Mono> },
    { key: 'note', title: '说明', minWidth: 120, ellipsis: true, render: (_, r) => <Text type="secondary" size="footnote" ellipsis>{r.changelog || r.description || '—'}</Text> },
    {
      key: 'actions',
      title: '操作',
      width: 195,
      align: 'center',
      render: (_, r) => {
        const inUseReason = isChartVersionInUse(r, allReleases, stackInstances)
        return (
          <span className={CELL_ACTIONS}>
            <CdsButton size="xs" onClick={() => setDiffTargetKey(chartOptionKey(r))}>{stackApp ? '对比编排' : '对比 Values'}</CdsButton>
            {!isBinaryApp && !isToolImageApp && (
              <WriteOnly perm="helm.write" scopeLevel="namespace">
                <CdsButton
                  size="xs"
                  variant="tinted"
                  onClick={() =>
                    stackApp && onOpenStackWizard
                      ? onOpenStackWizard({ mode: 'install', chartVersion: r.version })
                      : onOpenDeploy({ mode: 'install', chartVersion: r.version, variant: r.variant })
                  }
                >
                  部署
                </CdsButton>
              </WriteOnly>
            )}
            <RowActions
              items={[
                {
                  key: 'delete_version',
                  label: '删除版本',
                  tooltip: inUseReason ?? undefined,
                  icon: <Trash2 size={14} aria-hidden="true" />,
                  danger: true,
                  disabled: Boolean(inUseReason),
                  perm: 'market.write',
                  scopeLevel: 'platform',
                  onClick: () => setDeleteChartTarget(r),
                },
              ]}
            />
          </span>
        )
      },
    },
  ]

  const releaseColumns: DataColumn<MarketReleaseItem>[] = [
    { key: 'release', title: 'Release', minWidth: 160, render: (_, r) => <Mono className="font-semibold">{r.release_name}</Mono> },
    ...(showClusterCol ? [clusterCol<MarketReleaseItem>(120)] : []),
    { key: 'namespace', title: '命名空间', width: 140, render: (_, r) => <Mono>{r.namespace}</Mono> },
    {
      key: 'versions',
      title: 'Chart / App 版本',
      width: 210,
      render: (_, r) => (
        <div className="flex flex-wrap items-center gap-1.5">
          <Mono style={{ fontSize: 12 }}>{r.chart_version} / {r.app_version || '—'}</Mono>
          {r.variant && r.variant !== 'default' && <Tag tone={tagColorToTone('blue')}>{getVariantLabel(r.variant)}</Tag>}
        </div>
      ),
    },
    {
      key: 'update',
      title: '更新状态',
      width: 120,
      render: (_, r) => {
        const badge = classifyMarketUpdate({
          managed: true,
          currentChartVersion: r.chart_version,
          currentAppVersion: r.app_version,
          latestChartVersion: r.latest_chart_version ?? charts[0]?.version,
          latestAppVersion: r.latest_app_version ?? charts[0]?.app_version,
          hasChartUpdate: r.has_chart_update,
          hasImageUpdate: r.has_image_update,
        })
        return <Tag tone={tagColorToTone(badge.tagColor)}>{badge.label}</Tag>
      },
    },
    {
      key: 'actions',
      title: '操作',
      width: 145,
      align: 'center',
      render: (_, r) => (
        <span className={CELL_ACTIONS}>
          <WriteOnly perm="helm.write" cluster={r.cluster || cluster} namespace={r.namespace} scopeLevel="namespace">
            <CdsButton size="xs" variant="tinted" onClick={() => onOpenDeploy({ mode: 'upgrade_image', release: r, variant: r.variant })}>升级镜像</CdsButton>
          </WriteOnly>
          <RowActions
            cluster={r.cluster || cluster}
            namespace={r.namespace}
            items={[
              {
                key: 'upgrade_chart',
                label: '升级 Chart',
                perm: 'helm.write',
                scopeLevel: 'namespace',
                onClick: () => onOpenDeploy({ mode: 'upgrade_chart', release: r, variant: r.variant }),
              },
            ]}
          />
        </span>
      ),
    },
  ]

  const stackInstanceColumns: DataColumn<MarketStackInstanceView>[] = [
    { key: 'instance', title: '实例名称', minWidth: 160, render: (_, r) => <Mono className="font-semibold">{r.instance_name}</Mono> },
    ...(showClusterCol ? [clusterCol<MarketStackInstanceView>(110)] : []),
    { key: 'namespace', title: '命名空间', width: 130, render: (_, r) => <Mono>{r.namespace}</Mono> },
    { key: 'version', title: '套装版本', width: 110, render: (_, r) => <Mono>{r.chart_version}</Mono> },
    {
      key: 'status',
      title: '状态 / 当前步骤',
      width: 210,
      render: (_, r) => {
        const meta = STACK_INSTANCE_STATUS_META[r.status] ?? { label: r.status, dotKind: 'unknown' as const, tagColor: 'default' }
        return (
          <div className="flex flex-wrap items-center gap-1.5">
            <StatusDot kind={meta.dotKind} />
            <Tag tone={tagColorToTone(meta.tagColor)}>{meta.label}</Tag>
            {r.current_step && <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{r.current_step}</Mono>}
          </div>
        )
      },
    },
    { key: 'updated', title: '更新时间', width: 160, align: 'right', render: (_, r) => <Mono style={monoSub}>{formatDateTime(r.updated_at)}</Mono> },
    {
      key: 'actions',
      title: '操作',
      width: 155,
      align: 'center',
      render: (_, r) => (
        <span className={CELL_ACTIONS}>
          <CdsButton size="xs" variant="tinted" onClick={() => onOpenStackWizard?.({ mode: 'inspect', instance: r })}>
            {r.status === 'failed' ? '续装 / 进度' : '查看进度'}
          </CdsButton>
          <RowActions
            cluster={r.cluster || cluster}
            namespace={r.namespace}
            items={[
              {
                key: 'upgrade',
                label: '升级',
                perm: 'helm.write',
                scopeLevel: 'namespace',
                onClick: () => onOpenStackWizard?.({ mode: 'upgrade', chartVersion: r.chart_version, instance: r }),
              },
              'divider',
              {
                key: 'uninstall',
                label: '卸载',
                icon: <Trash2 size={14} aria-hidden="true" />,
                danger: true,
                perm: 'helm.write',
                scopeLevel: 'namespace',
                onClick: () => setUninstallTarget(r),
              },
            ]}
          />
        </span>
      ),
    },
  ]

  return (
    <div className="flex flex-col gap-3">
      <Breadcrumb
        items={[
          {
            key: 'market',
            label: '应用市场',
            render: (label) => (
              <a href="/market" className="cds-link" onClick={(e) => { e.preventDefault(); navigate('/market') }}>{label}</a>
            ),
          },
          { key: 'app', label: app?.display_name || appId },
        ]}
      />

      <Card>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex min-w-0 flex-col gap-1">
            <div className="flex flex-wrap items-center gap-2">
              <span style={{ fontSize: 16, color: 'var(--cds-text-primary)' }} className="font-semibold">{app?.display_name || appId}</span>
              <span className="cds-copy-trigger" style={{ gap: 4 }}>
                <Tag><Mono>{appId}</Mono></Tag>
                <CopyButton text={appId} size="xxs" iconOnly revealOnHover />
              </span>
              <Tag tone={tagColorToTone(runtimeMeta.tagColor)}>{runtimeMeta.label}</Tag>
              {stackApp && <Tag tone={tagColorToTone('geekblue')}>Stack 套装</Tag>}
              {app?.category && <Tag tone={tagColorToTone('blue')}>{app.category}</Tag>}
              {app?.latest_chart_version && <Tag tone={tagColorToTone('cyan')}>Chart {app.latest_chart_version}</Tag>}
              {app?.latest_app_version && <Tag tone={tagColorToTone('geekblue')}>App {app.latest_app_version}</Tag>}
            </div>
            {app?.description && <Text type="secondary" size="footnote">{app.description}</Text>}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <WriteOnly perm="market.write" scopeLevel="platform">
              <CdsButton icon={<CloudUpload size={14} aria-hidden="true" />} onClick={() => onOpenUpload(appId)}>上传新版本</CdsButton>
              <CdsButton variant="danger" size="icon" aria-label="删除应用" icon={<Trash2 size={14} aria-hidden="true" />} onClick={() => setDeleteOpen(true)} />
            </WriteOnly>
            {!isBinaryApp && !isToolImageApp ? (
              <WriteOnly perm="helm.write" scopeLevel="namespace">
                <CdsButton
                  variant="primary"
                  icon={<Rocket size={14} aria-hidden="true" />}
                  disabled={!detail}
                  onClick={() =>
                    stackApp && onOpenStackWizard
                      ? onOpenStackWizard({ mode: 'install', chartVersion: charts[0]?.version })
                      : onOpenDeploy({ mode: 'install', chartVersion: charts[0]?.version, variant: charts[0]?.variant })
                  }
                >
                  {stackApp ? '部署 Stack 套装' : '部署应用'}
                </CdsButton>
              </WriteOnly>
            ) : null}
          </div>
        </div>
      </Card>

      <div className="flex flex-wrap items-center justify-between gap-2">
        <SegmentedControl<DetailTab>
          value={tab}
          onChange={setTab}
          options={[
            { value: 'overview', label: '概览 README' },
            { value: 'charts', label: 'Chart 版本库', badge: charts.length },
            { value: 'images', label: '镜像制品库', badge: images.length },
            { value: 'releases', label: '已部署实例', badge: stackApp ? stackInstances.length : releases.length },
          ]}
        />
      </div>

      {!canMarketRead ? (
        <ErrorState message="当前账号缺少应用市场查看权限 (market.read)，无法查看应用详情与制品清单。" />
      ) : loading && !detail ? (
        <Card><SkeletonBlock rows={6} label="正在加载应用详情与制品清单…" /></Card>
      ) : error && !detail ? (
        <ErrorState message={error} retry={onRetry} />
      ) : !detail ? (
        <EmptyState title="未找到该应用或已被删除" />
      ) : (
        <>
          {tab === 'overview' && (
            <div className="flex flex-col gap-3">
              <Card>
                <CdsMetaGrid
                  size="sm"
                  columns={3}
                  items={[
                    { key: 'id', label: '应用 ID', value: app?.id || appId, mono: true, copyText: app?.id || appId },
                    { key: 'cat', label: '分类 / 运行形态', value: `${app?.category || '—'} / ${runtimeMeta.label}` },
                    { key: 'ns', label: '默认命名空间', value: app?.default_namespace || 'default', mono: true },
                    { key: 'chart', label: '最新 Chart 版本', value: app?.latest_chart_version || charts[0]?.version || '—', mono: true },
                    { key: 'app_ver', label: '最新 App 版本', value: app?.latest_app_version || charts[0]?.app_version || '—', mono: true },
                    { key: 'updated', label: '最近更新时间', value: formatDateTime(app?.updated_at), mono: true },
                    { key: 'storage', label: 'S3 去重实占', value: dedupGroups.length > 0 ? `${formatBytes(dedupBytes)} (${dedupGroups.length} 个归档)` : formatBytes(app?.storage_bytes), mono: true },
                    { key: 'retention', label: '留存策略', value: retentionSummary },
                  ]}
                />
              </Card>
              <Card>
                {detail.readme_md ? <Markdown text={detail.readme_md} embeddedSurface /> : <EmptyState title="该应用未附带 README.md 文档" />}
              </Card>
              {stackApp && activeStackSpec && <MarketStackSpecPanels spec={activeStackSpec} topoLayers={topoLayers} />}
            </div>
          )}

          {tab === 'charts' && (
            <div className="flex flex-col gap-3">
              <Card>
                <DataTable<MarketChartVersion> size="small" tableLayout="fixed" rowKey={(r) => r.id || chartOptionKey(r)} columns={chartColumns} data={charts} scroll={{ x: 120 + 195 + 115 + 85 + 85 + 155 + 120 + 195 }} pagination={false} />
              </Card>
              {charts.length > 0 && (
                <Card>
                  <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                    <span className={sectionTitle}>
                      {stackApp ? 'Stack 编排清单 (bundle.yaml) 版本差异对比' : 'Default Values 版本差异对比'}
                    </span>
                    <div className="flex items-center gap-2">
                      <div className="w-[220px]">
                        <Select size="sm" aria-label="对比基线版本" value={effBaseKey} onValueChange={(v) => setDiffBaseKey(v ?? '')} options={charts.map((c) => ({ value: chartOptionKey(c), label: `基线: ${c.version} (${getVariantLabel(c.variant, c.variant_label)})` }))} />
                      </div>
                      <span className="text-[var(--cds-text-tertiary)]">→</span>
                      <div className="w-[220px]">
                        <Select size="sm" aria-label="对比目标版本" value={effTargetKey} onValueChange={(v) => setDiffTargetKey(v ?? '')} options={charts.map((c) => ({ value: chartOptionKey(c), label: `目标: ${c.version} (${getVariantLabel(c.variant, c.variant_label)})` }))} />
                      </div>
                    </div>
                  </div>
                  {diffLoading ? (
                    <SkeletonBlock rows={5} />
                  ) : (
                    <StreamingDiffViewer
                      filename={`${stackApp ? 'bundle.yaml' : 'values.yaml'} (${baseParsed.version} -> ${targetParsed.version})`}
                      oldText={diffApi.data?.baseYaml ?? ''}
                      newText={diffApi.data?.targetYaml ?? ''}
                      maxHeight={420}
                    />
                  )}
                </Card>
              )}
            </div>
          )}

          {tab === 'images' && (
            <MarketImageArtifactsTab
              appId={appId}
              canMarketRead={canMarketRead}
              images={images}
              charts={charts}
              cluster={cluster}
              syncingAll={syncingAll}
              onSyncAllImages={() => void handleSyncAllImages()}
              onRefresh={onRefresh}
              onOpenUpload={() => onOpenUpload(appId)}
              pickSyncRecord={pickImageSyncRecord}
            />
          )}

          {tab === 'releases' && (
            <Card>
              {stackApp ? (
                stacksApi.loading && stackInstances.length === 0 ? (
                  <SkeletonBlock rows={4} label="正在加载 Stack 实例…" />
                ) : stackInstances.length === 0 ? (
                  <EmptyState title={cluster ? `当前集群 (${cluster}) 下尚未部署该 Stack 套装` : '尚未在任何集群部署该 Stack 套装'} />
                ) : (
                  <DataTable<MarketStackInstanceView> size="small" tableLayout="fixed" rowKey={(r) => r.id || `${r.cluster}/${r.namespace}/${r.instance_name}`} columns={stackInstanceColumns} data={stackInstances} scroll={{ x: 160 + (showClusterCol ? 110 : 0) + 130 + 110 + 210 + 160 + 155 }} pagination={false} />
                )
              ) : releases.length === 0 ? (
                <EmptyState title={cluster ? `当前集群 (${cluster}) 下尚未部署该应用实例` : '尚未在任何集群部署该应用实例'} />
              ) : (
                <DataTable<MarketReleaseItem> size="small" tableLayout="fixed" rowKey={(r) => `${r.cluster}/${r.namespace}/${r.release_name}`} columns={releaseColumns} data={releases} scroll={{ x: 160 + (showClusterCol ? 120 : 0) + 140 + 210 + 120 + 145 }} pagination={false} />
              )}
            </Card>
          )}
        </>
      )}

      <ConfirmationDialog open={deleteOpen} onClose={() => setDeleteOpen(false)} onConfirm={() => void handleDeleteApp()} variant="danger" confirmLoading={deleting} title={`删除应用 · ${app?.display_name || appId}`} confirmLabel="确认删除">
        <div className="flex flex-col gap-2">
          {allReleases.length > 0 && <Alert tone="warning" showIcon title={`当前仍有 ${allReleases.length} 个关联已部署 Release，删除将解绑市场记录（不会卸载 K8s 线上工作负载）`} />}
          {stackInstances.length > 0 && <Alert tone="warning" showIcon title={`当前仍有 ${stackInstances.length} 个关联 Stack 套装实例，删除将清理市场记录（建议先在「已部署实例」中卸载 Stack 实例）`} />}
          <div className={confirmChip}><Mono>{appId}</Mono></div>
        </div>
      </ConfirmationDialog>

      <ConfirmationDialog open={Boolean(deleteChartTarget)} onClose={() => setDeleteChartTarget(null)} onConfirm={() => void handleDeleteChartVersion()} variant="danger" confirmLoading={deletingChart} title={`删除 Chart 版本 · ${deleteChartTarget?.version || ''}`} confirmLabel="确认删除">
        {deleteChartTarget && (
          <div className="flex flex-col gap-2">
            <Alert tone="warning" showIcon title="将从应用市场与对象存储永久移除该版本 Chart、关联 Stack 编排清单及未被其他版本共享的离线镜像归档。" />
            <div className={confirmChip}>
              <Mono>{appId} · v{deleteChartTarget.version} ({getVariantLabel(deleteChartTarget.variant, deleteChartTarget.variant_label)})</Mono>
            </div>
          </div>
        )}
      </ConfirmationDialog>

      <ConfirmationDialog open={Boolean(uninstallTarget)} onClose={() => setUninstallTarget(null)} onConfirm={() => void handleUninstallStack()} variant="danger" confirmLoading={uninstalling} title={`卸载 Stack 实例 · ${uninstallTarget?.instance_name || ''}`} confirmLabel="确认卸载">
        {uninstallTarget && (
          <div className="flex flex-col gap-2">
            <Alert tone="warning" showIcon title="将按拓扑逆序卸载该套装下发的全部 Helm Release 与 Kustomize/Manifest 资源" />
            <div className={confirmChip}>
              <Mono>{uninstallTarget.cluster}/{uninstallTarget.namespace}/{uninstallTarget.instance_name} ({uninstallTarget.chart_version})</Mono>
            </div>
          </div>
        )}
      </ConfirmationDialog>
    </div>
  )
}
