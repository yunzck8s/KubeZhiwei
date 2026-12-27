// Helm Release 详情抽屉（来自原 Helm.tsx 的 HelmReleaseDrawer，antd 部分直接用 shadcn 重写）。
import { Suspense, lazy, useState } from 'react'
import { Link } from 'react-router-dom'
import * as yaml from 'js-yaml'
import { getHelmReleaseDetail, rollbackHelmRelease } from '../../api/k8s'
import type { HelmControllerRef, HelmReleaseSummary } from '../../api/k8s'
import type { HelmReleaseMarketMatch } from '../../lib/marketModel'
import { useApi } from '../../hooks/useApi'
import { CdsButton, EmptyState, ErrorState, Loading, MiddleEllipsisMono, Mono, SegmentedControl, Spinner, WriteOnly, useCdsConfirm } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { Text } from '../../components/ui/typography'
import { formatDateTime } from '../../lib/format'
import { marketTone, statusTone } from './helmModel'

const YamlEditor = lazy(() => import('../../components/YamlEditor'))

type DrawerTab = 'workloads' | 'values' | 'history' | 'manifest'

export function HelmReleaseDrawer({
  name,
  namespace,
  cluster,
  canMarketRead,
  marketMatch,
  onUpgradeImage,
  onUpgradeChart,
  onAdopt,
  flash,
  onChanged,
  onClose,
}: {
  name: string
  namespace: string
  cluster: string
  canMarketRead: boolean
  marketMatch: HelmReleaseMarketMatch
  onUpgradeImage: (appId: string, rel: HelmReleaseSummary) => void
  onUpgradeChart: (appId: string, rel: HelmReleaseSummary) => void
  onAdopt: (rel: HelmReleaseSummary, suggested?: string) => void
  flash: (msg: string, tone: 'ok' | 'err') => void
  onChanged: () => void
  onClose: () => void
}) {
  const confirm = useCdsConfirm()
  const [tick, setTick] = useState(0)
  const detail = useApi(() => getHelmReleaseDetail(name, namespace, cluster), [name, namespace, cluster, tick], {
    resetKey: `${cluster}/${namespace}/${name}`,
  })
  const [tab, setTab] = useState<DrawerTab>('workloads')
  const [valuesMode, setValuesMode] = useState<'config' | 'values'>('config')
  const [rollingBackRev, setRollingBackRev] = useState<number | null>(null)

  const rel = detail.data ?? null

  function handleRollback(rev: number) {
    confirm({
      title: `回滚 Helm Release · ${namespace}/${name}`,
      description: `确认将 Release ${namespace}/${name} 回滚到历史版本 v${rev}？`,
      confirmLabel: '确认回滚',
      cancelLabel: '取消',
      onConfirm: async () => {
        setRollingBackRev(rev)
        try {
          await rollbackHelmRelease(name, namespace, rev, cluster)
          flash(`已回滚 ${name} 到版本 v${rev}`, 'ok')
          setTick((t) => t + 1)
          onChanged()
        } catch (e) {
          flash((e as Error).message, 'err')
        } finally {
          setRollingBackRev(null)
        }
      },
    })
  }

  let valuesYaml = ''
  if (rel) {
    const src = valuesMode === 'config' ? rel.config : rel.values
    try {
      valuesYaml = src && Object.keys(src).length > 0 ? yaml.dump(src) : '# （空）\n'
    } catch {
      valuesYaml = JSON.stringify(src ?? {}, null, 2)
    }
  }

  const controllerColumns: DataColumn<HelmControllerRef>[] = [
    {
      key: 'kind',
      title: '类型',
      width: 112,
      render: (_, c) => <Tag tone="neutral">{c.kind}</Tag>,
    },
    {
      key: 'name',
      title: '名称',
      width: 170,
      render: (_, c) => {
        const canJump = ['Deployment', 'StatefulSet', 'DaemonSet'].includes(c.kind)
        // 能跳转的是真链接：键盘 Tab 可达、Enter 触发，读屏读作「链接」；点击先关抽屉再随链接跳转
        return canJump ? (
          <Link
            to={`/workloads/${c.kind.toLowerCase()}/${encodeURIComponent(c.namespace)}/${encodeURIComponent(c.name)}`}
            onClick={onClose}
            className="cds-link [--cds-link-color:var(--cds-interact-text)]"
          >
            <Mono className="font-semibold">{c.name}</Mono>
          </Link>
        ) : (
          <span>
            <Mono className="font-semibold">{c.name}</Mono>
          </span>
        )
      },
    },
    {
      key: 'ready',
      title: '就绪状态',
      width: 100,
      render: (_, c) => {
        if (!c.live.exists) return <Tag tone="error">未找到</Tag>
        if (c.kind === 'Job') return <Tag tone="success">已创建</Tag>
        const ready = c.live.readyReplicas ?? 0
        const total = c.live.replicas ?? 0
        return (
          <Tag tone={ready >= total && total > 0 ? 'success' : 'warning'}>
            <Mono>{ready}/{total}</Mono>
          </Tag>
        )
      },
    },
    {
      key: 'image',
      title: '镜像',
      render: (_, c) => (
        <SimpleTooltip title={c.live.image || undefined}>
          <span className="block truncate text-footnote text-[var(--cds-text-secondary)]">
            <Mono>{c.live.image || '—'}</Mono>
          </span>
        </SimpleTooltip>
      ),
    },
  ]

  const historyColumns: DataColumn<HelmReleaseSummary>[] = [
    {
      key: 'revision',
      title: 'Revision',
      width: 90,
      render: (_, h) => <Mono className="font-semibold">v{h.revision}</Mono>,
    },
    {
      key: 'status',
      title: '状态',
      width: 120,
      render: (_, h) => <Tag tone={statusTone(h.status)}>{h.status}</Tag>,
    },
    {
      key: 'chart',
      title: 'Chart 版本',
      width: 160,
      render: (_, h) => (
        <span className="text-footnote">
          <MiddleEllipsisMono text={h.chart ? `${h.chart}-${h.chartVersion}` : '—'} />
        </span>
      ),
    },
    {
      key: 'updated',
      title: '更新时间',
      width: 165,
      render: (_, h) => (
        <span className="text-footnote text-[var(--cds-text-secondary)]">
          <Mono className="whitespace-nowrap">{h.updated ? formatDateTime(h.updated) : '—'}</Mono>
        </span>
      ),
    },
    {
      key: 'description',
      title: '说明',
      width: 160,
      render: (_, h) => (
        <Text type="secondary" size="footnote" className="block truncate">
          {h.description || '—'}
        </Text>
      ),
    },
    {
      key: 'actions',
      title: '操作',
      width: 130,
      align: 'right',
      // 固定在右侧：抽屉只有 470px 宽，表格横向滚动时「回滚到此版本」也始终看得到
      fixed: 'right',
      render: (_, h) =>
        h.revision === rel?.revision ? (
          <Tag tone="success">当前版本</Tag>
        ) : (
          <WriteOnly perm="helm.write" cluster={cluster} namespace={namespace} scopeLevel="namespace">
            <CdsButton
              size="xs"
              loading={rollingBackRev === h.revision}
              disabled={rollingBackRev !== null}
              onClick={() => void handleRollback(h.revision)}
            >
              回滚到此版本
            </CdsButton>
          </WriteOnly>
        ),
    },
  ]

  return (
    <div>
      {detail.loading && !detail.data ? (
        <Loading />
      ) : detail.error && !detail.data ? (
        <ErrorState message={detail.error} />
      ) : !rel ? (
        <EmptyState title="Helm Release 不存在或已被卸载" />
      ) : (
        <>
          <div className="mb-3.5 flex flex-wrap items-center justify-between gap-2">
            <SegmentedControl<DrawerTab>
              value={tab}
              onChange={(k) => setTab(k)}
              options={[
                { value: 'workloads', label: `关联负载 (${rel.controllers.length})` },
                { value: 'values', label: 'Values 配置' },
                { value: 'history', label: `历史版本 (${rel.history.length})` },
                { value: 'manifest', label: 'Manifest YAML' },
              ]}
            />
            <WriteOnly perm="helm.write" cluster={cluster} namespace={namespace} scopeLevel="namespace">
              <div className="flex items-center gap-1.5">
                <Tag tone={marketTone(marketMatch.badge.tagColor)}>{marketMatch.badge.label}</Tag>
                {marketMatch.managed ? (
                  canMarketRead && (
                    <>
                      <CdsButton size="xs" variant="tinted" onClick={() => onUpgradeImage(marketMatch.managed!.app_id, rel)}>
                        升级镜像
                      </CdsButton>
                      <CdsButton size="xs" onClick={() => onUpgradeChart(marketMatch.managed!.app_id, rel)}>
                        升级 Chart
                      </CdsButton>
                    </>
                  )
                ) : (
                  <CdsButton size="xs" variant="tinted" onClick={() => onAdopt(rel, marketMatch.suggestedAppId)}>
                    纳管到应用市场
                  </CdsButton>
                )}
              </div>
            </WriteOnly>
          </div>
          {tab === 'workloads' &&
            (rel.controllers.length === 0 ? (
              <EmptyState title="该 Release Manifest 未包含 Deployment / StatefulSet / DaemonSet / Job" />
            ) : (
              <DataTable<HelmControllerRef>
                size="small"
                tableLayout="fixed"
                scroll={{ x: 560 }}
                rowKey={(c) => `${c.kind}/${c.namespace}/${c.name}`}
                columns={controllerColumns}
                data={rel.controllers}
                pagination={false}
              />
            ))}
          {tab === 'values' && (
            <div>
              <div className="mb-3 flex items-center justify-between">
                <SegmentedControl<'config' | 'values'>
                  value={valuesMode}
                  onChange={(v) => setValuesMode(v)}
                  options={[
                    { value: 'config', label: '用户覆盖 Values (config)' },
                    { value: 'values', label: 'Chart 默认 Values (values)' },
                  ]}
                />
                <Text type="secondary" size="footnote">只读视图</Text>
              </div>
              <div className="overflow-hidden rounded-cds">
                <Suspense fallback={<div className="flex items-center justify-center" style={{ height: 460 }}><Spinner size={26} /></div>}>
                  <YamlEditor value={valuesYaml} readOnly height={460} />
                </Suspense>
              </div>
            </div>
          )}
          {tab === 'history' && (
            <DataTable<HelmReleaseSummary>
              size="small"
              tableLayout="fixed"
              scroll={{ x: 825 }}
              rowKey={(h) => String(h.revision)}
              columns={historyColumns}
              data={rel.history}
              pagination={false}
            />
          )}
          {tab === 'manifest' && (
            <div className="flex flex-col gap-3.5">
              {rel.notes && (
                <Alert
                  tone="info"
                  showIcon
                  title="Release Notes"
                  description={
                    <pre style={{ margin: 0, whiteSpace: 'pre-wrap', fontFamily: "'JetBrains Mono', monospace", fontSize: 12 }}>
                      {rel.notes}
                    </pre>
                  }
                />
              )}
              <div className="overflow-hidden rounded-cds">
                <Suspense fallback={<div className="flex items-center justify-center" style={{ height: 440 }}><Spinner size={26} /></div>}>
                  <YamlEditor value={rel.manifest || '# （无 Manifest 内容）'} readOnly height={440} />
                </Suspense>
              </div>
            </div>
          )}
        </>
      )}
    </div>
  )
}
