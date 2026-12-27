import { useId, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Link2, Network, Rocket, Trash2 } from 'lucide-react'
import { adoptMarketRelease } from '../../api/market'
import type {
  AdoptableHelmRelease,
  MarketAppSummary,
  MarketReleaseItem,
} from '../../api/market'
import { uninstallMarketStack } from '../../api/marketStack'
import type { MarketStackInstanceView } from '../../api/marketStack'
import {
  ACTION_WIDTH,
  ListCard,
  NAME_MIN_WIDTH,
  NS_WIDTH,
  ResourceToolbar,
  RowActions,
} from '../../components/list'
import type { RowAction, StatusPillItem } from '../../components/list'
import {
  CdsButton,
  ConfirmationDialog,
  EmptyState,
  ErrorState,
  MiddleEllipsisMono,
  Mono,
  StatusDot,
  WriteOnly,
} from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Combobox } from '../../components/ui/combobox'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Input } from '../../components/ui/input'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { Text } from '../../components/ui/typography'
import { useMessage } from '../../components/ui/use-message'
import { formatDateTime } from '../../lib/format'
import { classifyMarketUpdate } from '../../lib/marketModel'
import { STACK_INSTANCE_STATUS_META, summarizeStackStepProgress } from '../../lib/marketStackModel'
import { tagColorToTone } from './marketTagTone'

export interface MarketInstancesViewProps {
  cluster: string
  canMarketRead: boolean
  canHelmRead: boolean
  apps: MarketAppSummary[]
  stackInstances: MarketStackInstanceView[]
  stacksLoading: boolean
  stacksError: string | null
  releases: MarketReleaseItem[]
  adoptable: AdoptableHelmRelease[]
  releasesLoading: boolean
  releasesError: string | null
  onRefresh: () => void
  onUpgradeRelease: (rel: MarketReleaseItem, mode: 'upgrade_image' | 'upgrade_chart') => void
  onInspectStack: (inst: MarketStackInstanceView) => void
  onUpgradeStack: (inst: MarketStackInstanceView) => void
  onUninstallStack?: (inst: MarketStackInstanceView) => Promise<void>
}

type StackStatusFilter = 'all' | 'deployed' | 'running' | 'failed'
type ReleaseFilter = 'all' | 'updatable' | 'stack_owned'

function classifyStackFilterBucket(status?: string): StackStatusFilter {
  const s = (status ?? '').trim().toLowerCase()
  if (s === 'deployed') return 'deployed'
  if (s === 'failed') return 'failed'
  if (s === 'installing' || s === 'upgrading' || s === 'rolling_back' || s === 'uninstalling') {
    return 'running'
  }
  return 'all'
}

export function MarketInstancesView({
  cluster,
  canMarketRead,
  canHelmRead,
  apps,
  stackInstances,
  stacksLoading,
  stacksError,
  releases,
  adoptable,
  releasesLoading,
  releasesError,
  onRefresh,
  onUpgradeRelease,
  onInspectStack,
  onUpgradeStack,
  onUninstallStack,
}: MarketInstancesViewProps) {
  const navigate = useNavigate()
  const message = useMessage()
  const adoptLabelId = useId()

  const [stackSearch, setStackSearch] = useState('')
  const [stackStatus, setStackStatus] = useState<string>('all')
  const [uninstallTarget, setUninstallTarget] = useState<MarketStackInstanceView | null>(null)
  const [uninstalling, setUninstalling] = useState(false)

  const [releaseSearch, setReleaseSearch] = useState('')
  const [releaseStatus, setReleaseStatus] = useState<string>('all')

  const [adoptSearch, setAdoptSearch] = useState('')
  const [adoptTarget, setAdoptTarget] = useState<AdoptableHelmRelease | null>(null)
  const [adoptAppId, setAdoptAppId] = useState('')
  const [adopting, setAdopting] = useState(false)

  const showClusterCol = !cluster

  const stackSearchFiltered = useMemo(() => {
    const q = stackSearch.trim().toLowerCase()
    if (!q) return stackInstances
    return stackInstances.filter((s) =>
      `${s.cluster} ${s.namespace} ${s.instance_name} ${s.app_id} ${s.display_name ?? ''} ${s.chart_version}`
        .toLowerCase()
        .includes(q),
    )
  }, [stackInstances, stackSearch])

  const stackPills: StatusPillItem[] = useMemo(() => {
    let deployed = 0
    let running = 0
    let failed = 0
    for (const s of stackSearchFiltered) {
      const bucket = classifyStackFilterBucket(s.status)
      if (bucket === 'deployed') deployed += 1
      else if (bucket === 'running') running += 1
      else if (bucket === 'failed') failed += 1
    }
    return [
      { key: 'all', label: '全部', count: stackSearchFiltered.length },
      { key: 'deployed', label: '已部署', count: deployed, tone: 'ok' },
      { key: 'running', label: '执行中', count: running, tone: 'info' },
      { key: 'failed', label: '异常', count: failed, tone: 'err' },
    ]
  }, [stackSearchFiltered])

  const filteredStacks = useMemo(() => {
    if (stackStatus === 'all') return stackSearchFiltered
    return stackSearchFiltered.filter((s) => classifyStackFilterBucket(s.status) === stackStatus)
  }, [stackSearchFiltered, stackStatus])

  const releaseSearchFiltered = useMemo(() => {
    const q = releaseSearch.trim().toLowerCase()
    if (!q) return releases
    return releases.filter((r) =>
      `${r.cluster} ${r.release_name} ${r.namespace} ${r.app_id} ${r.app_display_name ?? ''} ${r.chart_version} ${r.owner_stack_name ?? ''}`
        .toLowerCase()
        .includes(q),
    )
  }, [releases, releaseSearch])

  const releasePills: StatusPillItem[] = useMemo(() => {
    let updatable = 0
    let stackOwned = 0
    for (const r of releaseSearchFiltered) {
      if (r.has_chart_update || r.has_image_update) updatable += 1
      if (r.owner_stack_name || r.owner_stack_instance_id) stackOwned += 1
    }
    return [
      { key: 'all', label: '全部', count: releaseSearchFiltered.length },
      { key: 'updatable', label: '有可用更新', count: updatable, tone: 'info' },
      { key: 'stack_owned', label: 'Stack 托管', count: stackOwned, tone: 'muted' },
    ]
  }, [releaseSearchFiltered])

  const filteredReleases = useMemo(() => {
    const mode = releaseStatus as ReleaseFilter
    if (mode === 'updatable') {
      return releaseSearchFiltered.filter((r) => Boolean(r.has_chart_update || r.has_image_update))
    }
    if (mode === 'stack_owned') {
      return releaseSearchFiltered.filter((r) =>
        Boolean(r.owner_stack_name || r.owner_stack_instance_id),
      )
    }
    return releaseSearchFiltered
  }, [releaseSearchFiltered, releaseStatus])

  const filteredAdoptable = useMemo(() => {
    const q = adoptSearch.trim().toLowerCase()
    if (!q) return adoptable
    return adoptable.filter((r) =>
      `${r.cluster} ${r.release_name} ${r.namespace} ${r.chart} ${r.chart_version}`
        .toLowerCase()
        .includes(q),
    )
  }, [adoptable, adoptSearch])

  async function handleConfirmUninstallStack() {
    if (!uninstallTarget) return
    setUninstalling(true)
    try {
      if (onUninstallStack) {
        await onUninstallStack(uninstallTarget)
      } else {
        await uninstallMarketStack(uninstallTarget.id)
        message.success(`Stack 实例 ${uninstallTarget.instance_name} 已开始逆序卸载`)
        onRefresh()
      }
      setUninstallTarget(null)
    } catch (e) {
      message.error((e as Error).message || '卸载 Stack 实例失败')
    } finally {
      setUninstalling(false)
    }
  }

  async function handleConfirmAdopt() {
    if (!adoptTarget || !adoptAppId.trim()) {
      message.warning('请选择要关联的应用市场应用 ID')
      return
    }
    setAdopting(true)
    try {
      await adoptMarketRelease({
        cluster: adoptTarget.cluster || cluster || undefined,
        namespace: adoptTarget.namespace,
        release_name: adoptTarget.release_name,
        app_id: adoptAppId.trim(),
      })
      message.success(`Release ${adoptTarget.release_name} 已纳管到应用市场`)
      setAdoptTarget(null)
      onRefresh()
    } catch (e) {
      message.error((e as Error).message || '纳管失败')
    } finally {
      setAdopting(false)
    }
  }

  function handleGoToStack(rel: MarketReleaseItem) {
    const matched = stackInstances.find(
      (s) =>
        (rel.owner_stack_instance_id && s.id === rel.owner_stack_instance_id) ||
        (rel.owner_stack_name &&
          s.instance_name === rel.owner_stack_name &&
          (!rel.cluster || s.cluster === rel.cluster)),
    )
    if (matched) {
      onInspectStack(matched)
      return
    }
    if (rel.app_id && canMarketRead) {
      navigate(`/market/${encodeURIComponent(rel.app_id)}`)
      return
    }
    setStackSearch(rel.owner_stack_name || '')
    message.info(`已在上方 Stack 实例列表定位 ${rel.owner_stack_name || '所属套装'}`)
  }

  if (!canHelmRead) {
    return (
      <ErrorState message="当前账号缺少当前作用域的 Helm 查看权限 (helm.read)，无法查看已部署应用实例。" />
    )
  }

  const appLink = (appId: string, text: string) => (
    <a
      href={`/market/${encodeURIComponent(appId)}`}
      onClick={(e) => {
        e.preventDefault()
        navigate(`/market/${encodeURIComponent(appId)}`)
      }}
      className="cds-link block font-semibold [--cds-link-color:var(--cds-interact-text)]"
    >
      <MiddleEllipsisMono text={text} />
    </a>
  )
  const clusterColumn = <R extends { cluster: string }>(): DataColumn<R>[] =>
    showClusterCol
      ? [{ key: 'cluster', title: '集群', width: 110, render: (_, r) => <Mono>{r.cluster || '—'}</Mono> }]
      : []
  const updatedColumn = <R extends { updated_at?: string }>(): DataColumn<R> => ({
    key: 'updated',
    title: '更新时间',
    width: 160,
    align: 'right',
    render: (_, r) => (
      <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{formatDateTime(r.updated_at)}</Mono>
    ),
  })

  const stackColumns: DataColumn<MarketStackInstanceView>[] = [
    {
      key: 'name',
      title: '实例名称',
      minWidth: NAME_MIN_WIDTH,
      render: (_, r) => (
        <div className="min-w-0">
          {canMarketRead ? (
            appLink(r.app_id, r.instance_name)
          ) : (
            <MiddleEllipsisMono text={r.instance_name} className="font-semibold" />
          )}
          <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
            {r.display_name || r.app_slug || r.app_id}
          </Mono>
        </div>
      ),
    },
    ...clusterColumn<MarketStackInstanceView>(),
    { key: 'namespace', title: '命名空间', width: NS_WIDTH, render: (_, r) => <MiddleEllipsisMono text={r.namespace} /> },
    {
      key: 'version',
      title: '套装版本',
      width: 110,
      render: (_, r) => <Mono style={{ fontSize: 12 }}>{r.chart_version || '—'}</Mono>,
    },
    {
      key: 'status',
      title: '状态 / 步骤进度',
      width: 220,
      render: (_, r) => {
        const meta = STACK_INSTANCE_STATUS_META[r.status] ?? {
          label: r.status,
          dotKind: 'unknown' as const,
          tagColor: 'default',
        }
        const progress = summarizeStackStepProgress(r.steps, r.status)
        return (
          <div className="tabular-nums flex flex-wrap items-center gap-1.5">
            <StatusDot kind={meta.dotKind} />
            <Tag tone={tagColorToTone(meta.tagColor)}>{meta.label}</Tag>
            <SimpleTooltip title={progress.detailText}>
              <span>
                <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{progress.shortText}</Mono>
              </span>
            </SimpleTooltip>
          </div>
        )
      },
    },
    updatedColumn<MarketStackInstanceView>(),
    {
      key: 'actions',
      title: '操作',
      width: 160,
      align: 'center',
      render: (_, r) => {
        const actions: RowAction[] = [
          {
            key: 'upgrade',
            label: '升级套装',
            icon: <Rocket size={14} aria-hidden="true" />,
            perm: 'helm.write',
            scopeLevel: 'namespace',
            onClick: () => onUpgradeStack(r),
          },
          'divider',
          {
            key: 'uninstall',
            label: '逆序卸载',
            icon: <Trash2 size={14} aria-hidden="true" />,
            danger: true,
            perm: 'helm.write',
            scopeLevel: 'namespace',
            onClick: () => setUninstallTarget(r),
          },
        ]
        return (
          <div className="flex items-center justify-center gap-1">
            <CdsButton size="xs" variant="tinted" onClick={() => onInspectStack(r)}>
              {r.status === 'failed' ? '断点续装' : '查看进度'}
            </CdsButton>
            <RowActions items={actions} cluster={r.cluster || cluster} namespace={r.namespace} />
          </div>
        )
      },
    },
  ]

  const releaseColumns: DataColumn<MarketReleaseItem>[] = [
    {
      key: 'name',
      title: 'Release',
      minWidth: NAME_MIN_WIDTH,
      render: (_, r) => (
        <div className="min-w-0">
          {canMarketRead ? (
            appLink(r.app_id, r.release_name)
          ) : (
            <MiddleEllipsisMono text={r.release_name} className="font-semibold" />
          )}
          <div className="mt-0.5 flex flex-wrap items-center gap-1.5">
            <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
              {r.app_display_name || r.app_id}
            </Mono>
            {(r.owner_stack_name || r.owner_stack_instance_id) && (
              <Tag tone="info" size="sm">
                归属 Stack: {r.owner_stack_name || r.owner_stack_instance_id}
              </Tag>
            )}
          </div>
        </div>
      ),
    },
    ...clusterColumn<MarketReleaseItem>(),
    { key: 'namespace', title: '命名空间', width: NS_WIDTH, render: (_, r) => <MiddleEllipsisMono text={r.namespace} /> },
    {
      key: 'version',
      title: '当前版本',
      width: 165,
      render: (_, r) => (
        <Mono style={{ fontSize: 12 }}>
          {r.chart_version} / {r.app_version || '—'}
        </Mono>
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
          latestChartVersion: r.latest_chart_version,
          latestAppVersion: r.latest_app_version,
          hasChartUpdate: r.has_chart_update,
          hasImageUpdate: r.has_image_update,
        })
        return <Tag tone={tagColorToTone(badge.tagColor)}>{badge.label}</Tag>
      },
    },
    updatedColumn<MarketReleaseItem>(),
    {
      key: 'actions',
      title: '操作',
      width: 160,
      align: 'center',
      render: (_, r) => {
        if (r.owner_stack_name || r.owner_stack_instance_id) {
          return (
            <CdsButton
              size="xs"
              variant="tinted"
              icon={<Network size={14} aria-hidden="true" />}
              onClick={() => handleGoToStack(r)}
            >
              前往 Stack 管理
            </CdsButton>
          )
        }
        if (!canMarketRead) return null
        const rowActions: RowAction[] = [
          {
            key: 'upgrade_chart',
            label: '升级 Chart',
            perm: 'helm.write',
            scopeLevel: 'namespace',
            onClick: () => onUpgradeRelease(r, 'upgrade_chart'),
          },
          {
            key: 'detail',
            label: '查看应用详情',
            onClick: () => navigate(`/market/${encodeURIComponent(r.app_id)}`),
          },
        ]
        return (
          <div className="flex items-center justify-center gap-1">
            <WriteOnly perm="helm.write" cluster={r.cluster || cluster} namespace={r.namespace} scopeLevel="namespace">
              <CdsButton size="xs" variant="tinted" onClick={() => onUpgradeRelease(r, 'upgrade_image')}>
                升级镜像
              </CdsButton>
            </WriteOnly>
            <RowActions items={rowActions} cluster={r.cluster || cluster} namespace={r.namespace} />
          </div>
        )
      },
    },
  ]

  const adoptActionWidth = Math.max(150, ACTION_WIDTH + 90)
  const adoptOptions = apps.map((a) => ({ value: a.id, label: `${a.display_name || a.id} (${a.id})` }))
  const adoptColumns: DataColumn<AdoptableHelmRelease>[] = [
    {
      key: 'name',
      title: 'Helm Release',
      minWidth: NAME_MIN_WIDTH,
      render: (_, r) => <MiddleEllipsisMono text={r.release_name} className="font-semibold" />,
    },
    ...clusterColumn<AdoptableHelmRelease>(),
    { key: 'namespace', title: '命名空间', width: NS_WIDTH, render: (_, r) => <MiddleEllipsisMono text={r.namespace} /> },
    {
      key: 'chart',
      title: 'Chart',
      width: 210,
      render: (_, r) => (
        <Mono style={{ fontSize: 12 }}>
          {r.chart}-{r.chart_version}
        </Mono>
      ),
    },
    {
      key: 'app_version',
      title: 'App 版本',
      width: 120,
      render: (_, r) => <Mono style={{ fontSize: 12 }}>{r.app_version || '—'}</Mono>,
    },
    {
      key: 'actions',
      title: '操作',
      width: adoptActionWidth,
      align: 'center',
      render: (_, r) => (
        <WriteOnly perm="helm.write" cluster={r.cluster || cluster} namespace={r.namespace} scopeLevel="namespace">
          {/* 单行格里放 xs 按钮：自己包 1lh 容器，避免撑高行（手册 §12.2） */}
          <span className="inline-flex h-[1lh] items-center align-top">
            <CdsButton
              size="xs"
              variant="tinted"
              icon={<Link2 size={14} aria-hidden="true" />}
              onClick={() => {
                setAdoptTarget(r)
                setAdoptAppId(r.suggested_app_id || r.chart || '')
              }}
            >
              纳管到应用市场
            </CdsButton>
          </span>
        </WriteOnly>
      ),
    },
  ]

  const isInitialStacksLoading = stacksLoading && stackInstances.length === 0
  const isInitialReleasesLoading = releasesLoading && releases.length === 0
  const clusterW = showClusterCol ? 110 : 0

  return (
    <div className="flex flex-col gap-3">
      {/* Block A: Stack 套装实例 */}
      <ListCard>
        <ResourceToolbar
          title="Stack 套装实例"
          badge={<Tag tone="info">{stackInstances.length} 项</Tag>}
          search={stackSearch}
          onSearchChange={setStackSearch}
          searchPlaceholder="搜索实例名称、套装或命名空间…"
          statusPills={stackPills}
          statusValue={stackStatus}
          onStatusChange={setStackStatus}
          onRefresh={onRefresh}
          refreshing={stacksLoading}
        />
        {stacksError && stackInstances.length === 0 ? (
          <div style={{ padding: 16 }}>
            <ErrorState message={stacksError} retry={onRefresh} />
          </div>
        ) : filteredStacks.length === 0 && !isInitialStacksLoading ? (
          <div style={{ padding: 16 }}>
            <EmptyState title="当前筛选条件下暂无已部署的 Stack 套装实例" />
          </div>
        ) : (
          <DataTable<MarketStackInstanceView>
            size="small"
            tableLayout="fixed"
            rowKey={(r) => r.id || `${r.cluster}/${r.namespace}/${r.instance_name}`}
            columns={stackColumns}
            data={filteredStacks}
            isInitialLoading={isInitialStacksLoading}
            skeletonRows={5}
            scroll={{ x: NAME_MIN_WIDTH + clusterW + NS_WIDTH + 110 + 220 + 160 + 160 }}
            pagination={false}
          />
        )}
      </ListCard>

      {/* Block B: 单应用 Helm 实例 */}
      <ListCard>
        <ResourceToolbar
          title="单应用 Helm 实例"
          badge={<Tag>{releases.length} 项</Tag>}
          search={releaseSearch}
          onSearchChange={setReleaseSearch}
          searchPlaceholder="搜索 Release、应用或命名空间…"
          statusPills={releasePills}
          statusValue={releaseStatus}
          onStatusChange={setReleaseStatus}
          onRefresh={onRefresh}
          refreshing={releasesLoading}
        />
        {releasesError && releases.length === 0 ? (
          <div style={{ padding: 16 }}>
            <ErrorState message={releasesError} retry={onRefresh} />
          </div>
        ) : filteredReleases.length === 0 && !isInitialReleasesLoading ? (
          <div style={{ padding: 16 }}>
            <EmptyState title="当前筛选条件下暂无已纳管的单应用 Helm 实例" />
          </div>
        ) : (
          <DataTable<MarketReleaseItem>
            size="small"
            tableLayout="fixed"
            rowKey={(r) => `${r.cluster}/${r.namespace}/${r.release_name}`}
            columns={releaseColumns}
            data={filteredReleases}
            isInitialLoading={isInitialReleasesLoading}
            skeletonRows={6}
            scroll={{ x: NAME_MIN_WIDTH + clusterW + NS_WIDTH + 165 + 120 + 160 + 160 }}
            pagination={false}
          />
        )}
      </ListCard>

      {/* Block C: 待纳管 Helm Release（仅在存在待纳管项时渲染） */}
      {adoptable.length > 0 && (
        <ListCard>
          <ResourceToolbar
            title="集群内待纳管 Helm Release"
            badge={<Tag tone="info">{adoptable.length} 项</Tag>}
            search={adoptSearch}
            onSearchChange={setAdoptSearch}
            searchPlaceholder="搜索待纳管 Release 或 Chart…"
          />
          {filteredAdoptable.length === 0 ? (
            <div style={{ padding: 16 }}>
              <EmptyState title="未找到匹配的待纳管 Helm Release" />
            </div>
          ) : (
            <DataTable<AdoptableHelmRelease>
              size="small"
              tableLayout="fixed"
              rowKey={(r) => `${r.cluster}/${r.namespace}/${r.release_name}`}
              columns={adoptColumns}
              data={filteredAdoptable}
              scroll={{ x: NAME_MIN_WIDTH + clusterW + NS_WIDTH + 210 + 120 + adoptActionWidth }}
              pagination={false}
            />
          )}
        </ListCard>
      )}

      <ConfirmationDialog
        open={Boolean(uninstallTarget)}
        onClose={() => setUninstallTarget(null)}
        onConfirm={() => void handleConfirmUninstallStack()}
        variant="danger"
        confirmLoading={uninstalling}
        icon={<Trash2 size={16} aria-hidden="true" />}
        title={`逆序卸载 Stack 实例 · ${uninstallTarget?.instance_name || ''}`}
        confirmLabel="确认逆序卸载"
      >
        {uninstallTarget && (
          <div className="flex flex-col gap-2">
            <Alert tone="warning" showIcon title="将按拓扑逆序卸载该套装下发的全部 Helm Release 与 Kustomize/Manifest 资源，操作不可撤销。" />
            <div style={{ padding: '8px 12px', borderRadius: 6, background: 'var(--cds-surface-3)' }}>
              <Mono>{uninstallTarget.cluster}/{uninstallTarget.namespace}/{uninstallTarget.instance_name} ({uninstallTarget.chart_version})</Mono>
            </div>
          </div>
        )}
      </ConfirmationDialog>

      <ConfirmationDialog
        open={Boolean(adoptTarget)}
        onClose={() => setAdoptTarget(null)}
        onConfirm={() => void handleConfirmAdopt()}
        confirmLoading={adopting}
        title="纳管 Helm Release 到应用市场"
        confirmLabel="确认纳管"
      >
        {adoptTarget && (
          <div className="flex flex-col gap-2.5">
            <div style={{ padding: '8px 12px', borderRadius: 6, background: 'var(--cds-surface-3)' }}>
              <Mono>{adoptTarget.namespace}/{adoptTarget.release_name} ({adoptTarget.chart}-{adoptTarget.chart_version})</Mono>
            </div>
            <div>
              <Text id={adoptLabelId} type="secondary" size="footnote">关联到应用市场 App ID</Text>
              <div className="mt-1">
                {canMarketRead ? (
                  <Combobox
                    aria-labelledby={adoptLabelId}
                    value={adoptAppId || null}
                    onValueChange={(v) => setAdoptAppId(v == null ? '' : String(v))}
                    options={adoptOptions}
                    emptyText="暂无数据"
                  />
                ) : (
                  <Input
                    aria-labelledby={adoptLabelId}
                    value={adoptAppId}
                    onChange={(e) => setAdoptAppId(e.target.value)}
                    placeholder="输入应用市场 App ID 或 Slug"
                  />
                )}
              </div>
            </div>
          </div>
        )}
      </ConfirmationDialog>
    </div>
  )
}
