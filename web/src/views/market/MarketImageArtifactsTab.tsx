import { useMemo, useState } from 'react'
import { CloudUpload, Pin, RefreshCw } from 'lucide-react'
import { syncMarketImage } from '../../api/market'
import type { MarketChartVersion, MarketImageArtifact, MarketImageSyncRecord } from '../../api/market'
import { getMarketStorageSettings, setMarketImagePin } from '../../api/marketStorage'
import { useApi } from '../../hooks/useApi'
import {
  Card,
  CdsButton,
  CdsMetaGrid,
  CopyButton,
  EmptyState,
  Mono,
  SegmentedControl,
  StatusDot,
  WriteOnly,
} from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Select } from '../../components/ui/select'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useMessage } from '../../components/ui/use-message'
import { formatBytes, formatDateTime } from '../../lib/format'
import {
  formatImageRetentionBadge,
  groupImageArtifactsByArchive,
  sumDeduplicatedArchiveBytes,
} from '../../lib/marketStorageModel'
import type { ImageRetentionBadge, MarketImageArchiveGroup } from '../../lib/marketStorageModel'
import { tagColorToTone } from './marketTagTone'

export interface MarketImageArtifactsTabProps {
  appId: string
  canMarketRead: boolean
  images: MarketImageArtifact[]
  charts: MarketChartVersion[]
  cluster: string
  syncingAll: boolean
  onSyncAllImages: () => void
  onRefresh: () => void
  onOpenUpload: () => void
  pickSyncRecord?: (img: MarketImageArtifact, cluster?: string) => MarketImageSyncRecord | null
}

type RetentionFilter = 'all' | 'stored' | 'pinned' | 'evicted'
type ViewMode = 'grouped' | 'flat'

const RETENTION_OPTIONS = [
  { value: 'all', label: '全部留存状态' },
  { value: 'stored', label: '在库可淘汰 (stored)' },
  { value: 'pinned', label: '永久固定 (pinned)' },
  { value: 'evicted', label: '已淘汰 (evicted)' },
] as const

function renderRetentionDot(badge: ImageRetentionBadge) {
  return (
    <SimpleTooltip title={badge.tooltip}>
      <span className="inline-flex items-center">
        <StatusDot
          kind={badge.dotKind === 'info' ? 'ready' : badge.dotKind}
          color={badge.dotKind === 'info' ? 'var(--cds-info)' : undefined}
          pulse={false}
          label={badge.label}
        />
      </span>
    </SimpleTooltip>
  )
}

const imageRowKey = (r: MarketImageArtifact) => r.id || `${r.image_name}:${r.image_tag}:${r.arch}`

export function MarketImageArtifactsTab({
  appId,
  canMarketRead,
  images,
  charts,
  cluster,
  syncingAll,
  onSyncAllImages,
  onRefresh,
  onOpenUpload,
  pickSyncRecord,
}: MarketImageArtifactsTabProps) {
  const message = useMessage()
  const [prevAppId, setPrevAppId] = useState(appId)
  const [versionFilter, setVersionFilter] = useState<string>('all')
  const [retentionFilter, setRetentionFilter] = useState<RetentionFilter>('all')
  const [viewMode, setViewMode] = useState<ViewMode>('grouped')
  const [syncingId, setSyncingId] = useState<string | null>(null)
  const [pinningKey, setPinningKey] = useState<string | null>(null)

  if (prevAppId !== appId) {
    setPrevAppId(appId)
    setVersionFilter('all')
    setRetentionFilter('all')
  }

  const storageApi = useApi(() => getMarketStorageSettings(), [appId], {
    enabled: canMarketRead,
    resetKey: appId,
  })
  const retentionDays = storageApi.data?.settings?.image_retention_days ?? 7

  const chartVersionById = useMemo(() => {
    const map = new Map<string, string>()
    for (const c of charts) {
      if (c.id) map.set(c.id, c.version)
    }
    return map
  }, [charts])

  const versionOptions = useMemo(() => {
    const seen = new Set<string>()
    for (const c of charts) {
      if (c.version) seen.add(c.version)
    }
    for (const img of images) {
      const ver = img.chart_version || (img.chart_version_id ? chartVersionById.get(img.chart_version_id) : '')
      if (ver) seen.add(ver)
    }
    return [
      { value: 'all', label: '全部 Chart 版本' },
      ...Array.from(seen).map((v) => ({ value: v, label: `v${v}` })),
    ]
  }, [charts, images, chartVersionById])

  const allGroups = useMemo(() => groupImageArtifactsByArchive(images), [images])
  const dedupBytes = useMemo(() => sumDeduplicatedArchiveBytes(allGroups), [allGroups])
  const evictedCount = useMemo(
    () => images.filter((im) => (im.tar_status ?? '').trim().toLowerCase() === 'evicted').length,
    [images],
  )

  const filteredImages = useMemo(() => {
    return images.filter((im) => {
      const ver = im.chart_version || (im.chart_version_id ? chartVersionById.get(im.chart_version_id) : '') || ''
      if (versionFilter !== 'all' && ver !== versionFilter) return false
      const st = (im.tar_status ?? '').trim().toLowerCase() || 'stored'
      if (retentionFilter !== 'all' && st !== retentionFilter) return false
      return true
    })
  }, [images, chartVersionById, versionFilter, retentionFilter])

  const filteredGroups = useMemo(() => groupImageArtifactsByArchive(filteredImages), [filteredImages])

  async function handleSyncImage(img: MarketImageArtifact) {
    setSyncingId(img.id)
    try {
      const rec = await syncMarketImage(img.id, cluster || undefined)
      message.success(`镜像同步已提交：${rec.target_image} (${rec.status})`)
      onRefresh()
    } catch (e) {
      message.error((e as Error).message || '触发镜像同步失败')
    } finally {
      setSyncingId(null)
    }
  }

  async function handleTogglePin(group: MarketImageArchiveGroup) {
    const rep = group.images[0]
    if (!rep) return
    const nextPinned = group.tar_status !== 'pinned'
    setPinningKey(group.group_key)
    try {
      await setMarketImagePin(rep.id, nextPinned)
      message.success(nextPinned ? `归档 ${group.archive_name} 已永久固定` : `已取消固定归档 ${group.archive_name}`)
      onRefresh()
    } catch (e) {
      message.error((e as Error).message || '更新归档固定状态失败')
    } finally {
      setPinningKey(null)
    }
  }

  function renderSyncPills(r: MarketImageArtifact) {
    const records = r.sync_records ?? []
    if (records.length === 0) return <StatusDot kind="unknown" label="未同步" />
    const primary = pickSyncRecord?.(r, cluster)
    const ordered = records.toSorted((a, b) => {
      if (primary && a.cluster === primary.cluster) return -1
      if (primary && b.cluster === primary.cluster) return 1
      return (a.cluster || '').localeCompare(b.cluster || '')
    })
    return (
      <div className="flex flex-wrap items-center gap-1.5">
        {ordered.map((rec, idx) => (
          <SimpleTooltip
            key={`${rec.cluster}-${idx}`}
            title={
              <div>
                <div>集群：{rec.cluster || '默认'}</div>
                <div>目标镜像：{rec.target_image || '—'}</div>
                {rec.synced_at && <div>同步时间：{formatDateTime(rec.synced_at)}</div>}
                {rec.error_text && <div>错误信息：{rec.error_text}</div>}
              </div>
            }
          >
            <span
              className="inline-flex items-center gap-[5px] rounded-full px-2 py-0.5 text-caption"
              style={{ background: cluster && rec.cluster === cluster ? 'var(--cds-tint-interact)' : 'var(--cds-surface-3)' }}
            >
              <StatusDot kind={rec.status === 'synced' ? 'ready' : rec.status === 'failed' ? 'error' : 'running'} />
              <Mono style={{ fontSize: 11 }}>{rec.cluster || 'default'}</Mono>
            </span>
          </SimpleTooltip>
        ))}
      </div>
    )
  }

  // 分组表不换行（镜像名一行显示，与迁移前一致）；平铺表列多，名称允许在 - 处换行，避免横向滚动
  const artifactColumn = (nowrap: boolean): DataColumn<MarketImageArtifact> => ({
    key: 'artifact',
    title: '镜像制品',
    minWidth: 220,
    render: (_, r) => {
      const ver = r.chart_version || (r.chart_version_id ? chartVersionById.get(r.chart_version_id) : '')
      return (
        <div className="flex flex-wrap items-center gap-1.5">
          <Mono className={nowrap ? 'font-semibold whitespace-nowrap' : 'font-semibold'}>{r.image_name}:{r.image_tag}</Mono>
          {ver && <Tag>v{ver}</Tag>}
        </div>
      )
    },
  })
  const platformColumn: DataColumn<MarketImageArtifact> = {
    key: 'platform',
    title: '平台架构',
    width: 115,
    render: (_, r) => <Tag>{r.os || 'linux'}/{r.arch || 'amd64'}</Tag>,
  }
  const digestColumn: DataColumn<MarketImageArtifact> = {
    key: 'digest',
    title: 'Digest',
    width: 175,
    render: (_, r) => (
      <span className="cds-copy-trigger" style={{ gap: 6 }}>
        <SimpleTooltip title={r.digest}>
          <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
            {r.digest ? `${r.digest.slice(0, 20)}…` : '—'}
          </Mono>
        </SimpleTooltip>
        {r.digest && <CopyButton text={r.digest} size="xxs" iconOnly revealOnHover />}
      </span>
    ),
  }
  const syncStateColumn: DataColumn<MarketImageArtifact> = {
    key: 'sync',
    title: '跨集群同步状态',
    minWidth: 200,
    render: (_, r) => renderSyncPills(r),
  }
  const actionColumn: DataColumn<MarketImageArtifact> = {
    key: 'actions',
    title: '操作',
    width: 155,
    align: 'center',
    render: (_, r) => (
      <WriteOnly perm="market.write" scopeLevel="platform">
        <span className="inline-flex h-[1lh] items-center align-top">
          <CdsButton
            size="xs"
            variant="tinted"
            icon={<RefreshCw size={14} aria-hidden="true" />}
            loading={syncingId === r.id}
            onClick={() => void handleSyncImage(r)}
          >
            {cluster ? `同步至 ${cluster}` : '同步到仓库'}
          </CdsButton>
        </span>
      </WriteOnly>
    ),
  }
  const tarColumn: DataColumn<MarketImageArtifact> = {
    key: 'tar',
    title: '归档 Tar',
    width: 150,
    render: (_, r) => (
      <SimpleTooltip title={r.tar_object_key || '—'}>
        <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>
          {r.tar_object_key ? r.tar_object_key.split('/').pop() : '—'}
        </Mono>
      </SimpleTooltip>
    ),
  }
  const retentionColumn: DataColumn<MarketImageArtifact> = {
    key: 'retention',
    title: '留存状态',
    width: 140,
    render: (_, r) => <span className="whitespace-nowrap">{renderRetentionDot(formatImageRetentionBadge(r, retentionDays))}</span>,
  }

  const baseChildColumns = [artifactColumn(true), platformColumn, digestColumn, syncStateColumn, actionColumn]
  const flatColumns = [
    { ...artifactColumn(false), minWidth: 270 },
    platformColumn,
    { ...digestColumn, width: 140 },
    { ...tarColumn, width: 140 },
    retentionColumn,
    { ...syncStateColumn, minWidth: 180 },
    actionColumn,
  ]

  return (
    <div className="flex flex-col gap-3">
      <Card>
        <div className="flex flex-col gap-3">
          <div className="flex flex-wrap items-center justify-between gap-2.5">
            <div className="flex flex-wrap items-center gap-2">
              <SegmentedControl<ViewMode>
                size="sm"
                value={viewMode}
                onChange={setViewMode}
                options={[
                  { value: 'grouped', label: '按归档去重分组' },
                  { value: 'flat', label: '平铺' },
                ]}
              />
              <div className="w-[170px]">
                <Select
                  size="sm"
                  aria-label="按 Chart 版本筛选"
                  value={versionFilter}
                  onValueChange={(v) => setVersionFilter(v ?? 'all')}
                  options={versionOptions}
                />
              </div>
              <div className="w-[170px]">
                <Select<RetentionFilter>
                  size="sm"
                  aria-label="按留存状态筛选"
                  value={retentionFilter}
                  onValueChange={(v) => setRetentionFilter(v ?? 'all')}
                  options={RETENTION_OPTIONS}
                />
              </div>
            </div>
            {images.length > 0 && (
              <WriteOnly perm="market.write" scopeLevel="platform">
                <CdsButton
                  size="xs"
                  variant="tinted"
                  icon={<RefreshCw size={14} aria-hidden="true" />}
                  loading={syncingAll}
                  onClick={onSyncAllImages}
                >
                  全部同步至当前集群
                </CdsButton>
              </WriteOnly>
            )}
          </div>

          <CdsMetaGrid
            size="sm"
            columns={2}
            items={[
              { key: 'total', label: '镜像总数', value: `${images.length} 个`, mono: true },
              { key: 'archives', label: '唯一归档包', value: `${allGroups.length} 个`, mono: true },
              { key: 'dedup_size', label: 'S3 去重实占', value: formatBytes(dedupBytes), mono: true },
              { key: 'evicted', label: '已淘汰镜像', value: `${evictedCount} 个`, mono: true },
            ]}
          />

          {evictedCount > 0 && (
            <Alert
              tone="warning"
              showIcon
              title={`检测到 ${evictedCount} 个镜像制品的 S3 离线归档已按留存策略淘汰`}
              description="若集群仓库中尚存该镜像，系统仍支持跨集群接力同步；若均无缓存，请补传原离线包以恢复 S3 归档并重置留存期。"
              action={
                <WriteOnly perm="market.write" scopeLevel="platform">
                  <CdsButton
                    size="xs"
                    variant="tinted"
                    icon={<CloudUpload size={14} aria-hidden="true" />}
                    onClick={onOpenUpload}
                  >
                    补传离线包恢复
                  </CdsButton>
                </WriteOnly>
              }
            />
          )}

          {filteredImages.length === 0 ? (
            <EmptyState
              title={images.length === 0 ? '当前应用暂无离线/OCI 镜像制品' : '当前筛选条件下无匹配镜像制品'}
            />
          ) : viewMode === 'flat' ? (
            <DataTable<MarketImageArtifact>
              size="small"
              rowKey={imageRowKey}
              columns={flatColumns}
              data={filteredImages}
              scroll={{ x: 270 + 115 + 140 + 140 + 140 + 180 + 155 }}
              pagination={false}
            />
          ) : (
            <div className="flex flex-col gap-3">
              {filteredGroups.map((group) => {
                const badge = formatImageRetentionBadge(group, retentionDays)
                const rep = group.images[0]
                const isPinned = group.tar_status === 'pinned'
                const isEvicted = group.tar_status === 'evicted'
                return (
                  <div
                    key={group.group_key}
                    className="px-3 py-2.5"
                    style={{ borderRadius: 'var(--cds-radius)', background: 'var(--cds-surface-3)' }}
                  >
                    <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-2">
                        <SimpleTooltip title={group.tar_object_key || group.archive_name}>
                          <span className="cds-copy-trigger" style={{ gap: 4 }}>
                            <Mono className="font-semibold" style={{ fontSize: 12, color: 'var(--cds-text-primary)' }}>
                              {group.archive_name}
                            </Mono>
                            {group.tar_object_key && (
                              <CopyButton text={group.tar_object_key} size="xxs" iconOnly revealOnHover />
                            )}
                          </span>
                        </SimpleTooltip>
                        <Tag>
                          <Mono>{formatBytes(group.tar_size)}</Mono>
                        </Tag>
                        <Tag tone={tagColorToTone('blue')}>
                          共享 <Mono>{group.shared_count}</Mono> 镜像
                        </Tag>
                        {renderRetentionDot(badge)}
                      </div>

                      {rep && (
                        <WriteOnly perm="market.write" scopeLevel="platform">
                          <SimpleTooltip
                            title={
                              isEvicted
                                ? '归档已淘汰，需先补传恢复后再固定'
                                : isPinned
                                  ? '取消 Pin 后将按留存策略参与自动清理'
                                  : 'Pin 固定后存储 GC 不会淘汰该归档'
                            }
                          >
                            <span className="inline-block">
                              <CdsButton
                                size="xs"
                                variant={isPinned ? 'secondary' : 'tinted'}
                                icon={<Pin size={14} aria-hidden="true" />}
                                loading={pinningKey === group.group_key}
                                disabled={isEvicted}
                                onClick={() => void handleTogglePin(group)}
                              >
                                {isPinned ? '取消固定' : 'Pin 固定'}
                              </CdsButton>
                            </span>
                          </SimpleTooltip>
                        </WriteOnly>
                      )}
                    </div>

                    <DataTable<MarketImageArtifact>
                      size="small"
                      rowKey={imageRowKey}
                      columns={baseChildColumns}
                      data={group.images}
                      scroll={{ x: 220 + 115 + 175 + 200 + 155 }}
                      pagination={false}
                    />
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </Card>
    </div>
  )
}
