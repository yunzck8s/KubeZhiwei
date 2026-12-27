import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { RefreshCw } from 'lucide-react'
import { syncAllMarketAppImages } from '../../api/market'
import type { MarketAppSummary } from '../../api/market'
import type { MarketStorageOverview } from '../../api/marketStorage'
import {
  ListCard,
  NAME_MIN_WIDTH,
  ResourceToolbar,
  RowActions,
} from '../../components/list'
import {
  CdsButton,
  EmptyState,
  ErrorState,
  MiddleEllipsisMono,
  Mono,
  StatusDot,
  WriteOnly,
} from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useMessage } from '../../components/ui/use-message'
import { formatBytes, formatDateTime } from '../../lib/format'
import { getRuntimeTypeMeta } from '../../lib/marketModel'
import { filterSupportAssetApps, formatImageRetentionBadge } from '../../lib/marketStorageModel'
export interface MarketAssetsViewProps {
  cluster: string
  canMarketRead: boolean
  apps: MarketAppSummary[]
  appsLoading: boolean
  appsError: string | null
  storageOverview: MarketStorageOverview | null
  onRefresh: () => void
}

function summarizeAppRetention(
  app: MarketAppSummary,
  retentionDays: number,
  protectToolImages: boolean,
) {
  if ((app.evicted_image_count ?? 0) > 0) {
    return formatImageRetentionBadge({ tar_status: 'evicted' }, retentionDays)
  }
  if (
    protectToolImages ||
    ((app.pinned_archive_count ?? 0) > 0 &&
      (app.pinned_archive_count ?? 0) >= (app.image_archive_count ?? 1))
  ) {
    return formatImageRetentionBadge({ tar_status: 'pinned' }, retentionDays)
  }
  return formatImageRetentionBadge(
    { tar_status: 'stored', expires_at: app.soonest_expire_at },
    retentionDays,
  )
}

export function MarketAssetsView({
  cluster,
  canMarketRead,
  apps,
  appsLoading,
  appsError,
  storageOverview,
  onRefresh,
}: MarketAssetsViewProps) {
  const navigate = useNavigate()
  const message = useMessage()
  const [toolSearch, setToolSearch] = useState('')
  const [binarySearch, setBinarySearch] = useState('')
  const [syncingAppId, setSyncingAppId] = useState<string | null>(null)

  const retentionDays = storageOverview?.settings?.image_retention_days ?? 7
  const protectToolImages = storageOverview?.settings?.protect_tool_images ?? true

  const allToolApps = useMemo(() => filterSupportAssetApps(apps), [apps])
  const filteredToolApps = useMemo(
    () => filterSupportAssetApps(apps, { keyword: toolSearch }),
    [apps, toolSearch],
  )

  const allBinaryApps = useMemo(
    () => apps.filter((a) => getRuntimeTypeMeta(a.runtime_type).runtimeType === 'binary'),
    [apps],
  )
  const filteredBinaryApps = useMemo(() => {
    const q = binarySearch.trim().toLowerCase()
    if (!q) return allBinaryApps
    return allBinaryApps.filter((a) =>
      `${a.id} ${a.display_name} ${a.description ?? ''} ${a.category ?? ''}`
        .toLowerCase()
        .includes(q),
    )
  }, [allBinaryApps, binarySearch])

  async function handleSyncToolApp(targetAppId: string) {
    setSyncingAppId(targetAppId)
    try {
      const res = await syncAllMarketAppImages(targetAppId, { cluster: cluster || undefined })
      if (res.failed > 0) {
        message.warning(`同步完成：成功 ${res.synced}/${res.total}，失败 ${res.failed}`)
      } else {
        message.success(`已同步 ${res.synced}/${res.total} 个工具镜像至当前集群仓库`)
      }
      onRefresh()
    } catch (e) {
      message.error((e as Error).message || '同步镜像失败')
    } finally {
      setSyncingAppId(null)
    }
  }

  if (!canMarketRead) {
    return (
      <ErrorState message="当前账号缺少应用市场查看权限 (market.read)，无法查看支撑资产。" />
    )
  }

  const nameLink = (r: MarketAppSummary) => (
    <div className="min-w-0">
      <a
        href={`/market/${encodeURIComponent(r.id)}`}
        onClick={(e) => {
          e.preventDefault()
          navigate(`/market/${encodeURIComponent(r.id)}`)
        }}
        className="cds-link block font-semibold [--cds-link-color:var(--cds-interact-text)]"
      >
        <MiddleEllipsisMono text={r.display_name || r.id} />
      </a>
      <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{r.id}</Mono>
    </div>
  )
  const updatedCell = (r: MarketAppSummary) => (
    <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{formatDateTime(r.updated_at)}</Mono>
  )
  const detailAction = (r: MarketAppSummary) => (
    <RowActions
      items={[
        {
          key: 'detail',
          label: '查看详情',
          onClick: () => navigate(`/market/${encodeURIComponent(r.id)}`),
        },
      ]}
    />
  )

  const toolColumns: DataColumn<MarketAppSummary>[] = [
    { key: 'name', title: '工具镜像名称', minWidth: NAME_MIN_WIDTH, render: (_, r) => nameLink(r) },
    {
      key: 'category',
      title: '分类',
      width: 110,
      render: (_, r) => <Tag>{r.category || 'infra'}</Tag>,
    },
    {
      key: 'version',
      title: '版本 / 占用',
      width: 165,
      render: (_, r) => (
        <Mono style={{ fontSize: 12 }}>
          {r.latest_app_version || r.latest_chart_version || '—'} · {formatBytes(r.storage_bytes)}
        </Mono>
      ),
    },
    {
      key: 'retention',
      title: '留存状态',
      width: 145,
      render: (_, r) => {
        const isTool =
          (r.runtime_type ?? '').trim().toLowerCase() === 'tool_image' ||
          (r.app_type ?? '').trim().toLowerCase() === 'tool_image'
        const badge = summarizeAppRetention(r, retentionDays, protectToolImages && isTool)
        return (
          <SimpleTooltip title={badge.tooltip}>
            <span>
              <StatusDot
                kind={badge.dotKind === 'info' ? 'running' : badge.dotKind}
                pulse={false}
                label={isTool && protectToolImages ? '豁免淘汰' : badge.label}
              />
            </span>
          </SimpleTooltip>
        )
      },
    },
    { key: 'updated', title: '更新时间', width: 160, align: 'right', render: (_, r) => updatedCell(r) },
    {
      key: 'actions',
      title: '操作',
      width: 165,
      align: 'center',
      render: (_, r) => (
        <div className="flex items-center justify-center gap-1">
          <WriteOnly perm="market.write" scopeLevel="platform">
            <CdsButton
              size="xs"
              variant="tinted"
              icon={<RefreshCw size={14} aria-hidden="true" />}
              loading={syncingAppId === r.id}
              onClick={() => void handleSyncToolApp(r.id)}
            >
              同步镜像
            </CdsButton>
          </WriteOnly>
          {detailAction(r)}
        </div>
      ),
    },
  ]

  const binaryColumns: DataColumn<MarketAppSummary>[] = [
    { key: 'name', title: '二进制中间件描述符', minWidth: NAME_MIN_WIDTH, render: (_, r) => nameLink(r) },
    {
      key: 'category',
      title: '分类',
      width: 120,
      render: (_, r) => <Tag>{r.category || 'middleware'}</Tag>,
    },
    {
      key: 'version',
      title: '版本',
      width: 150,
      render: (_, r) => (
        <Mono style={{ fontSize: 12 }}>{r.latest_app_version || r.latest_chart_version || '—'}</Mono>
      ),
    },
    { key: 'updated', title: '更新时间', width: 160, align: 'right', render: (_, r) => updatedCell(r) },
    {
      key: 'actions',
      title: '操作',
      width: 165,
      align: 'center',
      render: (_, r) => detailAction(r),
    },
  ]

  const isInitialLoading = appsLoading && apps.length === 0

  return (
    <div className="flex flex-col gap-3">
      {/* Section 1: 独立工具镜像 (tool_image) */}
      <ListCard>
        <ResourceToolbar
          title="独立工具镜像制品"
          badge={<Tag tone="interact">{allToolApps.length} 项</Tag>}
          search={toolSearch}
          onSearchChange={setToolSearch}
          searchPlaceholder="搜索工具镜像名称或 ID…"
          onRefresh={onRefresh}
          refreshing={appsLoading}
        />
        <div
          style={{
            padding: '8px 14px',
            background: 'var(--cds-surface-3)',
            borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          }}
        >
          <StatusDot
            kind={protectToolImages ? 'running' : 'warning'}
            pulse={false}
            label={
              protectToolImages
                ? '已启用工具镜像保护 (protect_tool_images)：Flyway 等前置工具镜像默认豁免存储 GC 自动淘汰，可一键同步至目标集群 Harbor/Zot。'
                : '当前未启用工具镜像保护 (protect_tool_images=false)：工具镜像将按全局留存天数参与存储 GC 淘汰，请在存储策略中按需开启。'
            }
          />
        </div>
        {appsError && apps.length === 0 ? (
          <div style={{ padding: 16 }}>
            <ErrorState message={appsError} retry={onRefresh} />
          </div>
        ) : filteredToolApps.length === 0 && !isInitialLoading ? (
          <div style={{ padding: 16 }}>
            <EmptyState
              title="暂无独立工具镜像制品"
              hint="可上传 Flyway 迁移工具或诊断基础镜像离线包，供 Stack 编排或集群运维按需同步"
            />
          </div>
        ) : (
          <DataTable<MarketAppSummary>
            size="small"
            tableLayout="fixed"
            rowKey={(r) => r.id}
            columns={toolColumns}
            data={filteredToolApps}
            isInitialLoading={isInitialLoading}
            skeletonRows={4}
            scroll={{ x: NAME_MIN_WIDTH + 110 + 165 + 145 + 160 + 165 }}
            pagination={false}
          />
        )}
      </ListCard>

      {/* Section 2: 宿主机二进制中间件描述符 (binary) */}
      <ListCard>
        <ResourceToolbar
          title="宿主机二进制中间件描述符"
          badge={<Tag>{allBinaryApps.length} 项</Tag>}
          search={binarySearch}
          onSearchChange={setBinarySearch}
          searchPlaceholder="搜索宿主机二进制中间件…"
          onRefresh={onRefresh}
          refreshing={appsLoading}
        />
        {filteredBinaryApps.length === 0 && !isInitialLoading ? (
          <div style={{ padding: 16 }}>
            <EmptyState
              title="暂无宿主机二进制中间件描述符"
              hint="上传宿主机 systemd 中间件描述符包后会列在这里"
            />
          </div>
        ) : (
          <DataTable<MarketAppSummary>
            size="small"
            tableLayout="fixed"
            rowKey={(r) => r.id}
            columns={binaryColumns}
            data={filteredBinaryApps}
            isInitialLoading={isInitialLoading}
            skeletonRows={3}
            scroll={{ x: NAME_MIN_WIDTH + 120 + 150 + 160 + 165 }}
            pagination={false}
          />
        )}
      </ListCard>
    </div>
  )
}