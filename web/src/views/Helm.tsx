import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useApp } from '../context/AppContext'
import { useAuth } from '../context/AuthContext'
import { useApi } from '../hooks/useApi'
import { useDebouncedValue } from '../hooks/useDebouncedValue'
import { getHelmReleases, uninstallHelmRelease } from '../api/k8s'
import type { HelmReleaseSummary } from '../api/k8s'
import { adoptMarketRelease, getMarketApps, getMarketReleases } from '../api/market'
import { matchHelmReleaseToMarket } from '../lib/marketModel'
import type { HelmReleaseMarketMatch } from '../lib/marketModel'
import {
  ACTION_WIDTH,
  AgeCell,
  ListCard,
  NAME_MIN_WIDTH,
  NS_WIDTH,
  ResourceToolbar,
  RowActions,
} from '../components/list'
import type { StatusPillItem } from '../components/list'
import { ConfirmationDialog, EmptyState, ErrorState, MiddleEllipsisMono, Mono, SplitWorkbench } from '../components/ui'
import { MultiStepLoader } from '../components/motion/MultiStepLoader'
import { notify, notifyLinks } from '../lib/notify'
import { SimpleTooltip } from '../components/ui/tooltip'
import { Alert } from '../components/ui/alert'
import { Badge as Tag } from '../components/ui/badge'
import { Combobox } from '../components/ui/combobox'
import { DataTable } from '../components/ui/data-table'
import type { DataColumn } from '../components/ui/data-table-model'
import { Input } from '../components/ui/input'
import { Pagination } from '../components/ui/pagination'
import { Text } from '../components/ui/typography'
import { useMessage } from '../components/ui/use-message'
import { NameCell, TargetChip } from '../components/resource/resourceParts'
import { HelmReleaseDrawer } from './helm/HelmReleaseDrawer'
import { marketTone, statusTone } from './helm/helmModel'

// 「更新时间」列（非「运行时长」，故不复用共享 AGE_WIDTH=88）
const UPDATED_WIDTH = 110

export function Helm() {
  const navigate = useNavigate()
  const { cluster, namespace, refreshToken, refresh } = useApp()
  const auth = useAuth()
  const message = useMessage()

  const canMarketRead = auth.me ? auth.canAccess('market.read', { scopeLevel: 'platform' }) : false
  const canHelmRead = auth.me
    ? auth.canAccess('helm.read', { cluster, namespace, scopeLevel: 'namespace' })
    : false
  const canHelmWriteInNs = (ns: string) =>
    auth.me ? auth.canAccess('helm.write', { cluster, namespace: ns, scopeLevel: 'namespace' }) : true
  const [keyword, setKeyword] = useState('')
  const [statusFilter, setStatusFilter] = useState('all')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(10)
  const [busy, setBusy] = useState(false)

  const [detailTarget, setDetailTarget] = useState<{ name: string; namespace: string } | null>(null)
  const [uninstallTarget, setUninstallTarget] = useState<{ name: string; namespace: string } | null>(null)
  const [adoptTarget, setAdoptTarget] = useState<{
    name: string
    namespace: string
    chart: string
    chartVersion: string
  } | null>(null)
  const [adoptAppId, setAdoptAppId] = useState('')
  const [adopting, setAdopting] = useState(false)

  const envKey = `${cluster}/${namespace}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setKeyword('')
    setStatusFilter('all')
    setPage(1)
    setDetailTarget(null)
    setAdoptTarget(null)
  }

  const debounced = useDebouncedValue(keyword)

  function flash(msg: string, tone: 'ok' | 'err') {
    if (tone === 'ok') message.success(msg)
    else message.error(msg)
  }

  const releases = useApi(
    () => getHelmReleases({ cluster, namespace }, debounced),
    [cluster, namespace, refreshToken, debounced],
    { enabled: canHelmRead, resetKey: `${cluster}/${namespace}` },
  )
  const marketReleasesApi = useApi(
    () =>
      getMarketReleases({ cluster: cluster || undefined, namespace: namespace || undefined }).catch(() => ({
        items: [],
        adoptable: [],
        total: 0,
      })),
    [cluster, namespace, refreshToken],
    { enabled: canHelmRead, resetKey: `${cluster}/${namespace}` },
  )
  const marketAppsApi = useApi(
    () => getMarketApps().catch(() => ({ items: [], total: 0 })),
    [refreshToken],
    { enabled: canMarketRead, resetKey: 'helm-market-apps' },
  )

  const marketApps = useMemo(() => marketAppsApi.data?.items ?? [], [marketAppsApi.data])
  const marketManaged = useMemo(() => marketReleasesApi.data?.items ?? [], [marketReleasesApi.data])
  const marketAdoptable = useMemo(() => marketReleasesApi.data?.adoptable ?? [], [marketReleasesApi.data])

  function getMarketMatch(r: HelmReleaseSummary): HelmReleaseMarketMatch {
    return matchHelmReleaseToMarket({ ...r, cluster }, marketManaged, marketAdoptable, marketApps)
  }

  function openUpgradeWizard(appId: string, mode: 'upgrade_image' | 'upgrade_chart', r: HelmReleaseSummary) {
    const qs = new URLSearchParams({
      deploy: '1',
      mode,
      ...(cluster ? { cluster } : {}),
      ns: r.namespace,
      release: r.name,
      ...(mode === 'upgrade_image' && r.chartVersion ? { chart: r.chartVersion } : {}),
    })
    navigate(`/market/${encodeURIComponent(appId)}?${qs.toString()}`)
  }

  async function confirmAdopt() {
    if (!adoptTarget || !adoptAppId.trim()) {
      flash('请选择要关联的应用市场 App ID', 'err')
      return
    }
    setAdopting(true)
    try {
      await adoptMarketRelease({
        cluster: cluster || undefined,
        namespace: adoptTarget.namespace,
        release_name: adoptTarget.name,
        app_id: adoptAppId.trim(),
      })
      flash(`已将 ${adoptTarget.name} 纳管到应用市场 (${adoptAppId.trim()})`, 'ok')
      setAdoptTarget(null)
      refresh()
    } catch (e) {
      flash((e as Error).message, 'err')
    } finally {
      setAdopting(false)
    }
  }

  async function confirmUninstall() {
    if (!uninstallTarget) return
    setBusy(true)
    try {
      const promise = uninstallHelmRelease(uninstallTarget.name, uninstallTarget.namespace, cluster)
      notify.k8sMutation(promise, {
        action: 'helm-uninstall',
        cluster,
        namespace: uninstallTarget.namespace,
        name: uninstallTarget.name,
        loading: `正在卸载 Helm Release ${uninstallTarget.name}…`,
        success: (resp) => ({
          message: `已卸载 ${uninstallTarget.name}`,
          description: `清理 ${resp.removed ?? 0} 项资源/记录`,
          action: notifyLinks.events(() => navigate('/events')),
        }),
        links: { events: () => navigate('/events') },
      })
      await promise
      setUninstallTarget(null)
      refresh()
    } catch {
      /* notify.k8sMutation 已呈现错误 */
    } finally {
      setBusy(false)
    }
  }

  const allItems = useMemo(() => releases.data?.items ?? [], [releases.data])
  const statusPills: StatusPillItem[] = useMemo(() => {
    const deployed = allItems.filter((r) => (r.status ?? '').toLowerCase() === 'deployed').length
    const other = allItems.length - deployed
    return [
      { key: 'all', label: '全部', count: allItems.length },
      { key: 'deployed', label: 'deployed', count: deployed, tone: 'ok' },
      ...(other > 0 ? [{ key: 'other', label: '其他状态', count: other, tone: 'warn' as const }] : []),
    ]
  }, [allItems])

  const filteredItems = useMemo(() => {
    if (statusFilter === 'all') return allItems
    if (statusFilter === 'deployed') return allItems.filter((r) => (r.status ?? '').toLowerCase() === 'deployed')
    return allItems.filter((r) => (r.status ?? '').toLowerCase() !== 'deployed')
  }, [allItems, statusFilter])

  const total = filteredItems.length
  const pageCount = Math.max(1, Math.ceil(total / pageSize))
  const curPage = Math.min(page, pageCount)
  const pagedItems = filteredItems.slice((curPage - 1) * pageSize, curPage * pageSize)
  const showNs = !namespace

  const nsColumn: DataColumn<HelmReleaseSummary> = {
    key: 'namespace',
    title: '命名空间',
    width: NS_WIDTH,
    render: (_, r) => (
      <span className="text-footnote">
        <MiddleEllipsisMono text={r.namespace} style={{ fontWeight: 600, color: 'var(--cds-text-secondary)' }} />
      </span>
    ),
  }
  const columns: DataColumn<HelmReleaseSummary>[] = [
    {
      key: 'name',
      title: 'Release 名称',
      width: 260,
      minWidth: NAME_MIN_WIDTH,
      fixed: 'left',
      render: (_, r) => <NameCell name={r.name} color="var(--cds-interact)" />,
    },
    ...(showNs ? [nsColumn] : []),
    {
      key: 'chart',
      title: 'Chart',
      minWidth: 210,
      render: (_, r) => (
        <span className="text-footnote">
          <MiddleEllipsisMono text={r.chart ? `${r.chart}${r.chartVersion ? `-${r.chartVersion}` : ''}` : '—'} />
        </span>
      ),
    },
    {
      key: 'appVersion',
      title: 'App 版本',
      width: 120,
      render: (_, r) => (
        <SimpleTooltip title={r.appVersion || undefined}>
          <span className="block truncate whitespace-nowrap text-footnote text-[var(--cds-text-secondary)]">
            <Mono>{r.appVersion || '—'}</Mono>
          </span>
        </SimpleTooltip>
      ),
    },
    {
      key: 'revision',
      title: 'Revision',
      width: 95,
      align: 'center',
      render: (_, r) => <Tag tone="info"><Mono>v{r.revision}</Mono></Tag>,
    },
    {
      key: 'status',
      title: '状态',
      width: 125,
      render: (_, r) => <Tag tone={statusTone(r.status)}>{r.status || 'unknown'}</Tag>,
    },
    {
      key: 'market',
      title: '应用市场',
      width: 115,
      render: (_, r) => {
        const m = getMarketMatch(r)
        const clickable = Boolean(m.managed && canMarketRead)
        return (
          <Tag
            tone={marketTone(m.badge.tagColor)}
            onClick={
              clickable
                ? (e) => {
                    e.stopPropagation()
                    navigate(`/market/${encodeURIComponent(m.managed!.app_id)}`)
                  }
                : undefined
            }
          >
            {m.badge.label}
          </Tag>
        )
      },
    },
    {
      key: 'updated',
      title: '更新时间',
      width: UPDATED_WIDTH,
      align: 'right',
      className: 'cds-col-optional',
      render: (_, r) => <AgeCell ts={r.updated} />,
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      fixed: 'right',
      render: (_, r) => {
        const m = getMarketMatch(r)
        const rowCanWrite = canHelmWriteInNs(r.namespace)
        return (
          <span onClick={(e) => e.stopPropagation()}>
            <RowActions
              items={[
                {
                  key: 'detail',
                  label: '详情',
                  onClick: () => setDetailTarget({ name: r.name, namespace: r.namespace }),
                },
                ...(rowCanWrite
                  ? [
                      ...(m.managed
                        ? canMarketRead
                          ? [
                              {
                                key: 'upgrade-image',
                                label: '升级镜像',
                                perm: 'helm.write',
                                scopeLevel: 'namespace' as const,
                                onClick: () => openUpgradeWizard(m.managed!.app_id, 'upgrade_image', r),
                              },
                              {
                                key: 'upgrade-chart',
                                label: '升级 Chart',
                                perm: 'helm.write',
                                scopeLevel: 'namespace' as const,
                                onClick: () => openUpgradeWizard(m.managed!.app_id, 'upgrade_chart', r),
                              },
                            ]
                          : []
                        : [
                            {
                              key: 'adopt',
                              label: '纳管到应用市场',
                              perm: 'helm.write',
                              scopeLevel: 'namespace' as const,
                              onClick: () => {
                                setAdoptTarget({
                                  name: r.name,
                                  namespace: r.namespace,
                                  chart: r.chart,
                                  chartVersion: r.chartVersion,
                                })
                                setAdoptAppId(m.suggestedAppId || r.chart || '')
                              },
                            },
                          ]),
                      'divider' as const,
                      {
                        key: 'uninstall',
                        label: '卸载',
                        danger: true,
                        disabled: busy,
                        perm: 'helm.write',
                        scopeLevel: 'namespace' as const,
                        onClick: () => setUninstallTarget({ name: r.name, namespace: r.namespace }),
                      },
                    ]
                  : []),
              ]}
            />
          </span>
        )
      },
    },
  ]

  const scrollX = 260 + (showNs ? NS_WIDTH : 0) + 210 + 120 + 95 + 125 + 115 + UPDATED_WIDTH + ACTION_WIDTH
  const isInitialLoading = releases.loading && !releases.data

  return (
    <div className="cds-page-enter">
      <SplitWorkbench
        rightOpen={Boolean(detailTarget)}
        onRightOpenChange={(open) => {
          if (!open) setDetailTarget(null)
        }}
        rightTitle={detailTarget ? `Helm Release · ${detailTarget.namespace}/${detailTarget.name}` : undefined}
        leftPane={
          <ListCard>
            <ResourceToolbar
              title="Helm 应用"
              search={keyword}
              onSearchChange={(v) => { setKeyword(v); setPage(1) }}
              searchPlaceholder="搜索 Release 名称…"
              statusPills={statusPills}
              statusValue={statusFilter}
              onStatusChange={(v) => { setStatusFilter(v); setPage(1) }}
              onRefresh={refresh}
              refreshing={releases.loading}
            />

            {releases.error && !isInitialLoading ? (
              <ErrorState message={releases.error} />
            ) : !isInitialLoading && pagedItems.length === 0 ? (
              <div className="p-4">
                <EmptyState variant={debounced || statusFilter !== 'all' ? 'search' : 'market'} title={debounced || statusFilter !== 'all' ? '未找到匹配的 Helm Release' : '当前命名空间下暂无 Helm Release'} />
              </div>
            ) : (
              <DataTable<HelmReleaseSummary>
                rowKey={(r) => `${r.namespace}/${r.name}`}
                columns={columns}
                data={pagedItems}
                pagination={false}
                tableLayout="fixed"
                isInitialLoading={isInitialLoading}
                scroll={{ x: scrollX }}
                onRow={(r) => ({
                  onClick: () => setDetailTarget({ name: r.name, namespace: r.namespace }),
                  style: { cursor: 'pointer' },
                })}
              />
            )}

            {total > 0 && (
              <div className="flex justify-end px-5 py-3" style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
                <Pagination
                  current={curPage}
                  pageSize={pageSize}
                  total={total}
                  showSizeChanger
                  pageSizeOptions={[10, 20, 50]}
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
        }
        rightPane={
          detailTarget ? (
            <HelmReleaseDrawer
              key={`${detailTarget.namespace}/${detailTarget.name}`}
              name={detailTarget.name}
              namespace={detailTarget.namespace}
              cluster={cluster}
              canMarketRead={canMarketRead}
              marketMatch={getMarketMatch(
                allItems.find((x) => x.name === detailTarget.name && x.namespace === detailTarget.namespace) ?? {
                  name: detailTarget.name,
                  namespace: detailTarget.namespace,
                  revision: 0,
                  status: '',
                  chart: '',
                  chartVersion: '',
                  appVersion: '',
                  updated: '',
                  description: '',
                },
              )}
              onUpgradeImage={(appId, r) => openUpgradeWizard(appId, 'upgrade_image', r)}
              onUpgradeChart={(appId, r) => openUpgradeWizard(appId, 'upgrade_chart', r)}
              onAdopt={(r, suggested) => {
                setAdoptTarget({
                  name: r.name,
                  namespace: r.namespace,
                  chart: r.chart,
                  chartVersion: r.chartVersion,
                })
                setAdoptAppId(suggested || r.chart || '')
              }}
              flash={flash}
              onChanged={refresh}
              onClose={() => setDetailTarget(null)}
            />
          ) : null
        }
      />
      <ConfirmationDialog
        open={Boolean(adoptTarget)}
        title="纳管到应用市场"
        confirmLabel="确认纳管"
        cancelLabel="取消"
        confirmLoading={adopting}
        onClose={() => setAdoptTarget(null)}
        onConfirm={() => void confirmAdopt()}
      >
        {adoptTarget && (
          <div className="flex flex-col gap-2.5">
            <div className="rounded-cds bg-[var(--cds-surface-3)] px-3 py-2">
              <Mono style={{ fontSize: 12 }}>
                {adoptTarget.namespace}/{adoptTarget.name} ({adoptTarget.chart}-{adoptTarget.chartVersion})
              </Mono>
            </div>
            <div className="flex flex-col gap-1">
              <Text type="secondary" size="footnote">关联到应用市场 App ID</Text>
              {canMarketRead ? (
                <Combobox
                  aria-label="关联到应用市场 App ID"
                  value={adoptAppId || null}
                  onValueChange={(v) => setAdoptAppId(v == null ? '' : String(v))}
                  options={marketApps.map((a) => ({ value: a.id, label: `${a.display_name || a.id} (${a.id})` }))}
                />
              ) : (
                <Input
                  aria-label="关联到应用市场 App ID"
                  value={adoptAppId}
                  onValueChange={setAdoptAppId}
                  placeholder="输入应用市场 App ID 或 Slug"
                />
              )}
            </div>
          </div>
        )}
      </ConfirmationDialog>
      <ConfirmationDialog
        open={!!uninstallTarget}
        title="卸载 Helm Release"
        confirmLabel="长按确认卸载"
        cancelLabel="取消"
        variant="danger"
        confirmMode="hold"
        confirmLoading={busy}
        onClose={() => setUninstallTarget(null)}
        onConfirm={() => void confirmUninstall()}
      >
        {uninstallTarget && (
          <div className="flex flex-col gap-2.5">
            <Alert
              tone="warning"
              showIcon
              title="将级联删除该 Release Manifest 声明的 K8s 资源及全部 Helm 版本历史 Secret，操作不可恢复"
            />
            <TargetChip name={uninstallTarget.name} namespace={uninstallTarget.namespace} />
            {busy && (
              <MultiStepLoader
                inline
                loading
                title={`正在卸载 ${uninstallTarget.name}`}
                currentStep={1}
                steps={[
                  '校验权限与 Release Manifest',
                  '级联删除关联 K8s 资源与历史 Secret',
                  '刷新 Release 列表',
                ]}
              />
            )}
          </div>
        )}
      </ConfirmationDialog>
    </div>
  )
}
