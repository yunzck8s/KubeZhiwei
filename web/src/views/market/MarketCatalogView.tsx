import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { CloudUpload, Database, HardDrive, LayoutGrid, Rocket, Table2 } from 'lucide-react'
import type {
  AdoptableHelmRelease,
  MarketAppSummary,
  MarketReleaseItem,
  MarketStatus,
} from '../../api/market'
import type { MarketStackInstanceView } from '../../api/marketStack'
import type { MarketStorageOverview } from '../../api/marketStorage'
import {
  ListCard,
  NAME_MIN_WIDTH,
  ResourceToolbar,
  RowActions,
} from '../../components/list'
import type { StatusPillItem } from '../../components/list'
import {
  CdsButton,
  Card,
  EmptyState,
  ErrorState,
  MiddleEllipsisMono,
  Mono,
  PageHeader,
  SegmentedControl,
  SkeletonBlock,
  StatusDot,
  WriteOnly,
} from '../../components/ui'
import type { StatusDotKind } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import type { BadgeProps } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Select } from '../../components/ui/select'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { formatBytes } from '../../lib/format'
import { getRuntimeTypeMeta } from '../../lib/marketModel'
import {
  filterDeployableMarketApps,
  filterSupportAssetApps,
  formatImageRetentionBadge,
  isStackAppSummary,
} from '../../lib/marketStorageModel'
import { MarketAssetsView } from './MarketAssetsView'
import { MarketInstancesView } from './MarketInstancesView'
import { BentoGrid, BentoTile } from '../../components/motion/BentoGrid'
import { SpotlightCard } from '../../components/motion/SpotlightCard'
import { GlareHover } from '../../components/motion/GlareHover'
import { PlaceholdersAndVanishInput } from '../../components/motion/PlaceholdersAndVanishInput'
import {
  MorphingDialog,
  MorphingDialogClose,
  MorphingDialogContent,
  MorphingDialogSubtitle,
  MorphingDialogTitle,
  MorphingDialogTrigger,
} from '../../components/motion/MorphingDialog'

export type MarketTab = 'catalog' | 'releases' | 'assets'
type CatalogViewMode = 'card' | 'list'

const VIEW_MODE_STORAGE_KEY = 'kubea_market_view_mode'

function readInitialViewMode(): CatalogViewMode {
  try {
    return localStorage.getItem(VIEW_MODE_STORAGE_KEY) === 'list' ? 'list' : 'card'
  } catch {
    return 'card'
  }
}

function getAppRetentionStatus(app: MarketAppSummary, retentionDays: number) {
  if ((app.evicted_image_count ?? 0) > 0) {
    return formatImageRetentionBadge({ tar_status: 'evicted' }, retentionDays)
  }
  if (
    (app.pinned_archive_count ?? 0) > 0 &&
    (app.pinned_archive_count ?? 0) >= (app.image_archive_count ?? 1)
  ) {
    return formatImageRetentionBadge({ tar_status: 'pinned' }, retentionDays)
  }
  return formatImageRetentionBadge(
    { tar_status: 'stored', expires_at: app.soonest_expire_at },
    retentionDays,
  )
}

function toDotKind(k: 'ready' | 'warning' | 'info' | 'muted'): StatusDotKind {
  return k === 'info' ? 'running' : k
}

export interface MarketCatalogViewProps {
  cluster: string
  canMarketRead: boolean
  canHelmRead: boolean
  status: MarketStatus | null
  storageOverview: MarketStorageOverview | null
  apps: MarketAppSummary[]
  appsLoading: boolean
  appsError: string | null
  stackInstances: MarketStackInstanceView[]
  stacksLoading: boolean
  stacksError: string | null
  releases: MarketReleaseItem[]
  adoptable: AdoptableHelmRelease[]
  releasesLoading: boolean
  releasesError: string | null
  activeTab: MarketTab
  onTabChange: (t: MarketTab) => void
  keyword: string
  onKeywordChange: (v: string) => void
  category: string
  onCategoryChange: (v: string) => void
  runtimeType?: string
  onRuntimeTypeChange?: (v: string) => void
  onRefresh: () => void
  onOpenUpload: () => void
  onOpenRegistry: () => void
  onOpenStorage: () => void
  onDeployApp: (appId: string) => void
  onUpgradeRelease: (rel: MarketReleaseItem, mode: 'upgrade_image' | 'upgrade_chart') => void
  onInspectStack: (inst: MarketStackInstanceView) => void
  onUpgradeStack: (inst: MarketStackInstanceView) => void
  onUninstallStack?: (inst: MarketStackInstanceView) => Promise<void>
}

export function MarketCatalogView({
  cluster,
  canMarketRead,
  canHelmRead,
  status,
  storageOverview,
  apps,
  appsLoading,
  appsError,
  stackInstances,
  stacksLoading,
  stacksError,
  releases,
  adoptable,
  releasesLoading,
  releasesError,
  activeTab,
  onTabChange,
  keyword,
  onKeywordChange,
  category,
  onCategoryChange,
  runtimeType = '',
  onRuntimeTypeChange,
  onRefresh,
  onOpenUpload,
  onOpenRegistry,
  onOpenStorage,
  onDeployApp,
  onUpgradeRelease,
  onInspectStack,
  onUpgradeStack,
  onUninstallStack,
}: MarketCatalogViewProps) {
  const navigate = useNavigate()
  const [viewMode, setViewMode] = useState<CatalogViewMode>(readInitialViewMode)

  const handleViewModeChange = (next: CatalogViewMode) => {
    setViewMode(next)
    try {
      localStorage.setItem(VIEW_MODE_STORAGE_KEY, next)
    } catch {
      // 忽略浏览器隐私模式存储限制
    }
  }

  const allDeployableApps = useMemo(() => filterDeployableMarketApps(apps), [apps])
  const allSupportApps = useMemo(() => filterSupportAssetApps(apps), [apps])

  const categories = useMemo(() => {
    const set = new Set<string>(['gateway', 'middleware', 'observability', 'business', 'infra'])
    for (const a of allDeployableApps) {
      if (a.category) set.add(a.category)
    }
    return Array.from(set).toSorted()
  }, [allDeployableApps])

  const baseDeployableApps = useMemo(
    () => filterDeployableMarketApps(apps, { keyword, category }),
    [apps, category, keyword],
  )

  const appTypePills: StatusPillItem[] = useMemo(() => {
    let singleCount = 0
    let stackCount = 0
    for (const a of baseDeployableApps) {
      if (isStackAppSummary(a)) stackCount += 1
      else singleCount += 1
    }
    return [
      { key: 'all', label: '全部', count: baseDeployableApps.length },
      { key: 'single', label: '单应用', count: singleCount, tone: 'info' },
      { key: 'stack', label: 'Stack 套装', count: stackCount, tone: 'ok' },
    ]
  }, [baseDeployableApps])

  const filteredApps = useMemo(() => {
    if (!runtimeType || runtimeType === 'all') return baseDeployableApps
    if (runtimeType === 'single') {
      return baseDeployableApps.filter((a) => !isStackAppSummary(a))
    }
    return filterDeployableMarketApps(apps, { keyword, category, runtimeType })
  }, [apps, baseDeployableApps, category, keyword, runtimeType])

  const totalBytes =
    storageOverview?.total_bytes ?? storageOverview?.breakdown?.total_bytes ?? 0
  const retentionDays = storageOverview?.settings?.image_retention_days ?? 7
  const overWarnQuota = Boolean(storageOverview?.over_warn_quota)
  const watermarkKind: StatusDotKind =
    status && !status.ready ? 'warning' : overWarnQuota ? 'warning' : 'ready'
  const watermarkLabel = storageOverview
    ? `${formatBytes(totalBytes)} · ${retentionDays === 0 ? '永久留存' : `${retentionDays}天留存`}`
    : status?.ready
      ? `存储就绪 (${status.bucket})`
      : '存储未就绪'

  const isInitialAppsLoading = canMarketRead && appsLoading && apps.length === 0

  // 形态标签（卡片与列表共用）：Stack 套装 / 多变体 / 宿主机二进制。antd geekblue → info，cyan → interact，purple → neutral
  const primaryTagOf = (app: MarketAppSummary): { label: string; tone: NonNullable<BadgeProps['tone']> } | null => {
    const rtMeta = getRuntimeTypeMeta(app.runtime_type)
    if (isStackAppSummary(app)) return { label: 'Stack 套装', tone: 'info' }
    if ((app.variant_count ?? 0) > 1) return { label: '多变体', tone: 'interact' }
    if (rtMeta.runtimeType === 'binary') return { label: rtMeta.label, tone: 'neutral' }
    return null
  }

  const catalogColumns: DataColumn<MarketAppSummary>[] = [
    {
      key: 'name',
      title: '应用名称',
      minWidth: NAME_MIN_WIDTH,
      render: (_, app) => {
        const name = app.display_name || app.id
        const kinds = [primaryTagOf(app)?.label, app.category].filter(Boolean).join(' / ')
        // 名称与 id 各占一行不折行：名称与 id 中间省略；链接是键盘可聚焦的，提示挂在链接上，聚焦与悬停都能看到全名、id 与形态 / 分类
        return (
          <div className="min-w-0">
            <SimpleTooltip
              title={
                <span className="break-all">
                  {name}
                  <br />
                  {app.id}
                  {kinds ? <><br />{kinds}</> : null}
                </span>
              }
            >
              <a
                href={`/market/${encodeURIComponent(app.id)}`}
                onClick={(e) => {
                  e.preventDefault()
                  navigate(`/market/${encodeURIComponent(app.id)}`)
                }}
                className="cds-link block font-semibold [--cds-link-color:var(--cds-interact-text)]"
              >
                <MiddleEllipsisMono text={name} tooltip={false} />
              </a>
            </SimpleTooltip>
            <MiddleEllipsisMono
              text={app.id}
              style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}
            />
          </div>
        )
      },
    },
    {
      key: 'kind',
      title: '形态 / 分类',
      width: 175,
      render: (_, app) => {
        const primaryTag = primaryTagOf(app)
        // 一行放不下时分类标签尾部省略，全文在悬浮提示里（也在名称链接的提示里）
        return (
          <div className="flex min-w-0 flex-nowrap gap-1">
            {primaryTag && <Tag tone={primaryTag.tone}>{primaryTag.label}</Tag>}
            {app.category && (
              <SimpleTooltip title={app.category}>
                <span className="inline-flex min-w-0 shrink">
                  <Tag className="min-w-0 shrink">
                    <span className="truncate">{app.category}</span>
                  </Tag>
                </span>
              </SimpleTooltip>
            )}
          </div>
        )
      },
    },
    {
      key: 'version',
      title: '最新版本',
      width: 155,
      render: (_, app) => (
        <Mono style={{ fontSize: 12 }}>
          {app.latest_chart_version || app.latest_version || '—'} / {app.latest_app_version || '—'}
        </Mono>
      ),
    },
    {
      key: 'spec',
      title: '规格 / 实例',
      width: 175,
      render: (_, app) => {
        const isStack = isStackAppSummary(app)
        const archives = app.image_archive_count ?? app.image_count ?? 0
        const instances = isStack
          ? (app.stack_instance_count ?? app.release_count ?? 0)
          : (app.release_count ?? 0)
        return (
          <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
            {isStack && app.step_count ? `${app.step_count} 步 · ` : ''}
            {archives} 归档 · {instances} 实例
          </Mono>
        )
      },
    },
    {
      key: 'retention',
      title: '归档留存',
      width: 135,
      render: (_, app) => {
        const ret = getAppRetentionStatus(app, retentionDays)
        return (
          <SimpleTooltip title={ret.tooltip}>
            <span>
              <StatusDot kind={toDotKind(ret.dotKind)} pulse={false} label={ret.label} />
            </span>
          </SimpleTooltip>
        )
      },
    },
    {
      key: 'actions',
      title: '操作',
      width: 145,
      align: 'center',
      render: (_, app) => {
        const rtMeta = getRuntimeTypeMeta(app.runtime_type)
        return (
          <div className="flex items-center justify-center gap-1">
            {rtMeta.runtimeType !== 'binary' && (
              <WriteOnly perm="helm.write" scopeLevel="namespace">
                <CdsButton
                  size="xs"
                  variant="tinted"
                  icon={<Rocket size={14} aria-hidden="true" />}
                  onClick={() => onDeployApp(app.id)}
                >
                  部署
                </CdsButton>
              </WriteOnly>
            )}
            <RowActions
              items={[
                {
                  key: 'detail',
                  label: '详情',
                  onClick: () => navigate(`/market/${encodeURIComponent(app.id)}`),
                },
              ]}
            />
          </div>
        )
      },
    },
  ]

  const emptyTitle =
    keyword || category || runtimeType ? '未找到匹配的可部署应用' : '应用市场暂无可部署应用包'
  const emptyHint = '点击右上角「上传应用包」导入离线包、Stack 套装或 Helm Chart'

  return (
    <div className="flex flex-col gap-3">
      <PageHeader
        title="应用市场"
        badge={
          canMarketRead && (status || storageOverview) ? (
            <SimpleTooltip
              title={
                overWarnQuota
                  ? '存储占用已达告警阈值，点击管理留存策略与清理'
                  : '点击查看 S3 存储水位、留存策略与清理预检'
              }
            >
              <button
                type="button"
                onClick={onOpenStorage}
                style={{
                  display: 'inline-flex',
                  alignItems: 'center',
                  gap: 6,
                  height: 24,
                  padding: '0 10px',
                  borderRadius: 999,
                  border: 'none',
                  background: overWarnQuota ? 'var(--cds-tint-warning)' : 'var(--cds-surface-3)',
                  color: overWarnQuota ? 'var(--cds-warning)' : 'var(--cds-text-secondary)',
                  cursor: 'pointer',
                  fontSize: 12,
                }}
              >
                <StatusDot kind={watermarkKind} />
                <Mono style={{ fontSize: 12, color: 'inherit' }}>{watermarkLabel}</Mono>
              </button>
            </SimpleTooltip>
          ) : undefined
        }
        center={
          <SegmentedControl<MarketTab>
            value={activeTab}
            onChange={onTabChange}
            options={[
              {
                value: 'catalog',
                label: '应用商店',
                badge: canMarketRead ? allDeployableApps.length : undefined,
              },
              {
                value: 'releases',
                label: '已部署实例',
                badge: canHelmRead ? releases.length + stackInstances.length : undefined,
              },
              {
                value: 'assets',
                label: '支撑资产',
                badge: canMarketRead ? allSupportApps.length : undefined,
              },
            ]}
          />
        }
        right={
          <div className="flex flex-wrap items-center gap-2">
            {canMarketRead && (
              <>
                <CdsButton icon={<HardDrive size={14} aria-hidden="true" />} onClick={onOpenStorage}>
                  存储策略
                </CdsButton>
                <CdsButton icon={<Database size={14} aria-hidden="true" />} onClick={onOpenRegistry}>
                  镜像仓库配置
                </CdsButton>
              </>
            )}
            <WriteOnly perm="market.write" scopeLevel="platform">
              <CdsButton variant="primary" icon={<CloudUpload size={14} aria-hidden="true" />} onClick={onOpenUpload}>
                上传应用包
              </CdsButton>
            </WriteOnly>
          </div>
        }
      />

      {canMarketRead && status && !status.ready && (
        <Alert
          tone="warning"
          showIcon
          title="应用市场基础设施未就绪"
          description={
            <span>
              PostgreSQL: {status.postgres_ready ? '就绪' : '未配置'} · S3 (
              {status.bucket || 'kubea-app-market'}): {status.s3_ready ? '就绪' : '未配置'}
              {status.reason ? ` — ${status.reason}` : ''}
            </span>
          }
        />
      )}

      {activeTab === 'catalog' ? (
        !canMarketRead ? (
          <ErrorState message="当前账号缺少应用市场目录查看权限 (market.read)，可切换至「已部署实例」查看授权命名空间下的 Helm 实例。" />
        ) : (
          <div className="flex flex-col gap-3">
            <ListCard>
              <div className="border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border-subtle)] px-3.5 py-2.5">
                <PlaceholdersAndVanishInput
                  value={keyword}
                  onChange={onKeywordChange}
                  onSubmit={() => {}}
                  placeholders={[
                    '搜索离线应用包、Helm Chart 或 Stack 套装…',
                    '试试搜索 nginx、redis 或 mysql',
                    '按应用 ID、描述或组件关键词筛选…',
                  ]}
                  className="max-w-[520px] rounded-cds bg-[var(--cds-surface-3)] px-3 py-1.5"
                />
              </div>
              <ResourceToolbar
                search={keyword}
                onSearchChange={onKeywordChange}
                searchPlaceholder="搜索应用名称、ID 或描述…"
                statusPills={appTypePills}
                statusValue={runtimeType || 'all'}
                onStatusChange={(next) =>
                  onRuntimeTypeChange?.(next === 'all' ? '' : next)
                }
                extraLeft={
                  <div style={{ width: 140 }}>
                    <Select
                      allowClear
                      aria-label="按分类筛选"
                      placeholder="全部分类"
                      value={category || null}
                      onValueChange={(v) => onCategoryChange(v ?? '')}
                      options={categories.map((c) => ({ value: c, label: c }))}
                    />
                  </div>
                }
                extraRight={
                  <SegmentedControl<CatalogViewMode>
                    size="sm"
                    value={viewMode}
                    onChange={handleViewModeChange}
                    options={[
                      { value: 'card', label: '卡片', icon: <LayoutGrid size={14} aria-hidden="true" /> },
                      { value: 'list', label: '列表', icon: <Table2 size={14} aria-hidden="true" /> },
                    ]}
                  />
                }
                onRefresh={onRefresh}
                refreshing={appsLoading}
              />
              {viewMode === 'list' && (
                appsError && apps.length === 0 ? (
                  <div style={{ padding: 16 }}>
                    <ErrorState message={appsError} retry={onRefresh} />
                  </div>
                ) : filteredApps.length === 0 && !isInitialAppsLoading ? (
                  <div style={{ padding: 16 }}>
                    <EmptyState variant={keyword || category ? 'search' : 'market'} title={emptyTitle} hint={emptyHint} />
                  </div>
                ) : (
                  <DataTable<MarketAppSummary>
                    size="small"
                    tableLayout="fixed"
                    rowKey={(r) => r.id}
                    columns={catalogColumns}
                    data={filteredApps}
                    isInitialLoading={isInitialAppsLoading}
                    skeletonRows={8}
                    scroll={{ x: NAME_MIN_WIDTH + 175 + 155 + 175 + 135 + 145 }}
                    pagination={false}
                  />
                )
              )}
            </ListCard>

            {viewMode === 'card' && (
              isInitialAppsLoading ? (
                <Card>
                  <SkeletonBlock rows={5} label="正在加载应用目录…" />
                </Card>
              ) : appsError && apps.length === 0 ? (
                <ErrorState message={appsError} retry={onRefresh} />
              ) : filteredApps.length === 0 ? (
                <Card>
                  <EmptyState variant={keyword || category ? 'search' : 'market'} title={emptyTitle} hint={emptyHint} />
                </Card>
              ) : (
                <BentoGrid>
                  {filteredApps.map((app, idx) => {
                    const chartVer = app.latest_chart_version || app.latest_version || '—'
                    const appVer = app.latest_app_version || '—'
                    const rtMeta = getRuntimeTypeMeta(app.runtime_type)
                    const isStack = isStackAppSummary(app)
                    const archives = app.image_archive_count ?? app.image_count ?? 0
                    const instances = isStack
                      ? (app.stack_instance_count ?? app.release_count ?? 0)
                      : (app.release_count ?? 0)
                    const ret = getAppRetentionStatus(app, retentionDays)
                    const primaryTag = primaryTagOf(app)
                    const span = idx === 0 && filteredApps.length >= 3 ? 6 : 4

                    return (
                      <BentoTile key={app.id} colSpan={span}>
                        <SpotlightCard
                          onClick={() => navigate(`/market/${encodeURIComponent(app.id)}`)}
                          className="flex h-full cursor-pointer flex-col gap-2.5 p-4 transition-shadow duration-200 hover:shadow-[var(--cds-panel-shadow-hover)]"
                        >
                          <div className="flex items-start justify-between gap-2">
                            <div className="flex min-w-0 items-center gap-2.5">
                              <span
                                style={{
                                  width: 34,
                                  height: 34,
                                  borderRadius: 10,
                                  background: 'var(--cds-tint-interact)',
                                  color: 'var(--cds-interact-text)',
                                  display: 'inline-flex',
                                  alignItems: 'center',
                                  justifyContent: 'center',
                                  flexShrink: 0,
                                  fontSize: 16,
                                }}
                              >
                                <LayoutGrid size={16} aria-hidden="true" />
                              </span>
                              <div style={{ minWidth: 0 }}>
                                <div style={{ fontSize: 14, color: 'var(--cds-text-primary)' }} className="line-clamp-1 font-semibold">
                                  {app.display_name || app.id}
                                </div>
                                <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{app.id}</Mono>
                              </div>
                            </div>
                            <div className="flex shrink-0 flex-wrap justify-end gap-1">
                              {primaryTag && <Tag tone={primaryTag.tone}>{primaryTag.label}</Tag>}
                              {app.category && <Tag>{app.category}</Tag>}
                            </div>
                          </div>

                          <div className="line-clamp-2 flex-1" style={{ fontSize: 12, color: 'var(--cds-text-secondary)', minHeight: 36, lineHeight: 1.5 }}>
                            {app.description ||
                              (isStack
                                ? '多组件 DAG 编排 Stack 套装与离线镜像集群交付'
                                : rtMeta.runtimeType === 'binary'
                                  ? '宿主机二进制中间件描述符'
                                  : '离线 Helm Chart 与容器镜像托管应用')}
                          </div>

                          <div className="tabular-nums flex flex-wrap items-center justify-between gap-2" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                            <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>
                              {isStack && app.step_count ? `${app.step_count} 步 · ` : ''}
                              {archives} 归档 · {instances} 实例{app.storage_bytes ? ` · ${formatBytes(app.storage_bytes)}` : ''}
                            </Mono>
                            <SimpleTooltip title={ret.tooltip}>
                              <span><StatusDot kind={toDotKind(ret.dotKind)} pulse={false} label={ret.label} /></span>
                            </SimpleTooltip>
                          </div>

                          <div className="flex flex-wrap items-center justify-between gap-2" style={{ paddingTop: 6, borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
                            <div className="flex gap-2.5" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                              <span>Chart <Mono style={{ color: 'var(--cds-text-primary)' }}>{chartVer}</Mono></span>
                              <span>App <Mono style={{ color: 'var(--cds-text-primary)' }}>{appVer}</Mono></span>
                            </div>
                            <div className="flex items-center gap-1.5" onClick={(e) => e.stopPropagation()}>
                              <MorphingDialog>
                                <MorphingDialogTrigger className="inline-flex h-[var(--cds-h-control--xs)] items-center rounded-cds-sm bg-[var(--cds-surface-3)] px-2 text-caption font-medium text-[var(--cds-text-secondary)] hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)]">
                                  速览
                                </MorphingDialogTrigger>
                                <MorphingDialogContent className="p-5">
                                  <MorphingDialogClose />
                                  <MorphingDialogTitle className="text-heading font-semibold text-[var(--cds-text-primary)]">
                                    {app.display_name || app.id}
                                  </MorphingDialogTitle>
                                  <MorphingDialogSubtitle className="mt-1 font-mono text-caption text-[var(--cds-text-tertiary)]">
                                    {app.id} · Chart {chartVer} · App {appVer}
                                  </MorphingDialogSubtitle>
                                  <p className="mt-3 text-body leading-relaxed text-[var(--cds-text-secondary)]">
                                    {app.description || '离线 Helm Chart 与容器镜像托管应用'}
                                  </p>
                                  <div className="mt-4 flex justify-end gap-2">
                                    <CdsButton size="sm" variant="secondary" onClick={() => navigate(`/market/${encodeURIComponent(app.id)}`)}>
                                      打开详情页
                                    </CdsButton>
                                  </div>
                                </MorphingDialogContent>
                              </MorphingDialog>
                              {rtMeta.runtimeType !== 'binary' && (
                                <WriteOnly perm="helm.write" scopeLevel="namespace">
                                  <GlareHover className="rounded-cds-sm">
                                    <CdsButton size="xs" variant="tinted" icon={<Rocket size={14} aria-hidden="true" />} onClick={() => onDeployApp(app.id)}>
                                      部署
                                    </CdsButton>
                                  </GlareHover>
                                </WriteOnly>
                              )}
                            </div>
                          </div>
                        </SpotlightCard>
                      </BentoTile>
                    )
                  })}
                </BentoGrid>
              )
            )}
          </div>
        )
      ) : activeTab === 'releases' ? (
        <MarketInstancesView
          cluster={cluster}
          canMarketRead={canMarketRead}
          canHelmRead={canHelmRead}
          apps={apps}
          stackInstances={stackInstances}
          stacksLoading={stacksLoading}
          stacksError={stacksError}
          releases={releases}
          adoptable={adoptable}
          releasesLoading={releasesLoading}
          releasesError={releasesError}
          onRefresh={onRefresh}
          onUpgradeRelease={onUpgradeRelease}
          onInspectStack={onInspectStack}
          onUpgradeStack={onUpgradeStack}
          onUninstallStack={onUninstallStack}
        />
      ) : (
        <MarketAssetsView
          cluster={cluster}
          canMarketRead={canMarketRead}
          apps={apps}
          appsLoading={appsLoading}
          appsError={appsError}
          storageOverview={storageOverview}
          onRefresh={onRefresh}
        />
      )}
    </div>
  )
}
