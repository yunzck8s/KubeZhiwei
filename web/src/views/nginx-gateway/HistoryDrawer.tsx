import { useState } from 'react'
import { History, RefreshCw, Undo2 } from 'lucide-react'
import { getNginxGatewayHistory, rollbackNginxGateway } from '../../api/nginxGateway'
import type { NginxGatewayApplyResponse } from '../../api/nginxGateway'
import type { HelmReleaseSummary } from '../../api/k8s'
import { useApi } from '../../hooks/useApi'
import { ACTION_WIDTH } from '../../components/list'
import { CdsButton, CdsMetaGrid, ConfirmationDialog, EmptyState, ErrorState, Mono, StatusDot, WriteOnly } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useMessage } from '../../components/ui/use-message'
import { formatDateTime } from '../../lib/format'

export interface HistoryDrawerProps {
  open: boolean
  onClose: () => void
  cluster: string
  namespace: string
  releaseName: string
  currentRevision?: number
  onRolledBack: (res: NginxGatewayApplyResponse) => void
}

function revisionDotKind(status?: string): 'ready' | 'warning' | 'error' | 'muted' {
  const s = (status ?? '').toLowerCase()
  if (s === 'deployed') return 'ready'
  if (s === 'failed') return 'error'
  if (s === 'superseded') return 'muted'
  return 'warning'
}

export function HistoryDrawer({ open, onClose, cluster, namespace, releaseName, currentRevision, onRolledBack }: HistoryDrawerProps) {
  const message = useMessage()
  const [tick, setTick] = useState(0)
  const [rollbackTarget, setRollbackTarget] = useState<HelmReleaseSummary | null>(null)
  const [rollingBack, setRollingBack] = useState(false)

  const envKey = `${cluster}/${namespace}/${releaseName}/${open ? '1' : '0'}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setRollbackTarget(null)
  }

  const historyApi = useApi(
    () => getNginxGatewayHistory({ cluster: cluster || undefined, namespace, release_name: releaseName }),
    [cluster, namespace, releaseName, tick],
    { enabled: open && Boolean(namespace && releaseName), resetKey: `${cluster}/${namespace}/${releaseName}` },
  )

  const rows = (historyApi.data ?? []).toSorted((a, b) => b.revision - a.revision)
  const isInitialLoading = historyApi.loading && !historyApi.data

  async function handleConfirmRollback() {
    if (!rollbackTarget) return
    setRollingBack(true)
    try {
      const res = await rollbackNginxGateway({
        cluster: cluster || undefined,
        namespace,
        release_name: releaseName,
        revision: rollbackTarget.revision,
        expected_revision: currentRevision,
      })
      message.success(`已回滚至 Revision #${rollbackTarget.revision}（当前生效 #${res.revision}）`)
      setRollbackTarget(null)
      onClose()
      onRolledBack(res)
    } catch (e) {
      message.error((e as Error).message || '回滚失败')
    } finally {
      setRollingBack(false)
    }
  }

  const columns: DataColumn<HelmReleaseSummary>[] = [
    {
      key: 'revision',
      title: '版本',
      dataIndex: 'revision',
      width: 84,
      render: (rev) => (
        <div className="flex items-center gap-1.5">
          <Mono>#{rev as number}</Mono>
          {rev === currentRevision && <Badge tone="info">当前</Badge>}
        </div>
      ),
    },
    {
      key: 'status',
      title: '状态',
      dataIndex: 'status',
      width: 112,
      render: (st) => <StatusDot kind={revisionDotKind(st as string)} label={(st as string) || 'unknown'} />,
    },
    {
      key: 'chart',
      title: 'Chart / App',
      width: 150,
      render: (_, r) => <Mono style={{ fontSize: 'var(--cds-font-size-footnote)', color: 'var(--cds-text-secondary)' }}>{r.chartVersion || r.chart}{r.appVersion ? ` (${r.appVersion})` : ''}</Mono>,
    },
    {
      key: 'updated',
      title: '更新时间',
      dataIndex: 'updated',
      width: 164,
      render: (ts) => <span className="text-footnote tabular-nums text-ink-secondary">{formatDateTime(ts as string)}</span>,
    },
    {
      key: 'description',
      title: '变更说明',
      dataIndex: 'description',
      ellipsis: true,
      className: 'text-footnote text-ink-tertiary',
      render: (desc) => (desc as string) || '—',
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      render: (_, r) => {
        const isCurrent = r.revision === currentRevision
        return (
          <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
            <SimpleTooltip title={isCurrent ? '当前运行版本' : `回滚至 #${r.revision}`}>
              <span className="inline-flex">
                <CdsButton variant="ghost" size="icon" icon={<Undo2 size="1em" />} aria-label={`回滚至 #${r.revision}`} disabled={isCurrent || undefined} onClick={() => setRollbackTarget(r)} />
              </span>
            </SimpleTooltip>
          </WriteOnly>
        )
      },
    },
  ]

  return (
    <>
      <Sheet open={open} onOpenChange={(next) => { if (!next) onClose() }}>
        <SheetContent width={760}>
          <SheetHeader
            extra={
              <CdsButton
                size="icon"
                icon={<RefreshCw size="1em" className={historyApi.loading ? 'animate-spin motion-reduce:animate-none' : undefined} />}
                aria-label="刷新历史"
                onClick={() => setTick((t) => t + 1)}
              />
            }
          >
            <SheetTitle className="flex items-center gap-2">
              <History size="1em" className="text-interact" />
              <span>Helm 修订历史</span>
              <Mono style={{ fontSize: 'var(--cds-font-size-footnote)', color: 'var(--cds-text-tertiary)' }}>{namespace}/{releaseName}</Mono>
            </SheetTitle>
          </SheetHeader>
          <SheetBody>
            {historyApi.error && !historyApi.data ? (
              <ErrorState message={historyApi.error} retry={historyApi.retry} />
            ) : !isInitialLoading && rows.length === 0 ? (
              <EmptyState variant="cluster" title="暂无历史修订记录" hint="当前 Helm Release 未检索到可回滚的历史 Secret。" />
            ) : (
              <DataTable<HelmReleaseSummary>
                rowKey="revision"
                size="small"
                columns={columns}
                data={rows}
                pagination={false}
                isInitialLoading={isInitialLoading}
                skeletonRows={5}
                tableLayout="fixed"
                scroll={{ x: 680 }}
              />
            )}
          </SheetBody>
        </SheetContent>
      </Sheet>

      <ConfirmationDialog
        open={Boolean(rollbackTarget)}
        onClose={() => !rollingBack && setRollbackTarget(null)}
        onConfirm={handleConfirmRollback}
        variant="danger"
        size="sm"
        title="确认回滚 Nginx 网关配置"
        description="回滚将使用目标历史修订版本的 Values 重新渲染 Nginx 配置并触发 DaemonSet 滚动更新。"
        confirmLabel="确认回滚"
        confirmLoading={rollingBack}
      >
        {rollbackTarget && (
          <CdsMetaGrid
            columns={1}
            items={[
              { key: 'rel', label: '目标 Release', value: `${namespace}/${releaseName}`, mono: true },
              { key: 'rev', label: '目标修订版本', value: `Revision #${rollbackTarget.revision}`, mono: true },
              { key: 'ts', label: '版本时间', value: formatDateTime(rollbackTarget.updated), mono: true },
            ]}
          />
        )}
      </ConfirmationDialog>
    </>
  )
}
