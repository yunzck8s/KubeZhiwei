// Backup 页三张表：备份策略 / 备份记录 / 恢复记录。写入口只走 RowActions（只读账号菜单项被锁）或 WriteOnly。
import { useState } from 'react'
import { isReadonly } from '../../api/auth'
import { useOptionalAuth } from '../../context/AuthContext'
import { deleteVeleroBackup, deleteVeleroRestore, deleteVeleroSchedule, pauseVeleroSchedule } from '../../api/k8s'
import type { VeleroBackupSummary, VeleroRestoreSummary, VeleroScheduleSummary } from '../../api/types'
import { ACTION_WIDTH, ListCard, NAME_MIN_WIDTH, RowActions } from '../../components/list'
import { CdsButton, EmptyState, ErrorState, Mono, WriteOnly, useCdsConfirm } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { cronLocalHint } from '../../lib/backupTime'
import { browserOffsetMin, tzTimeTitle } from './backupModel'
import { BackupNameCell, LocalTimeCell, PhaseBadge } from './backupParts'
import { notify } from '../../lib/notify'

type Flash = (msg: string, tone: 'ok' | 'err') => void
type TabState<T> = { data: T[] | null; loading: boolean; error: string | null }

const NAME_WIDTH = 240
const mono12 = (text?: string) => <Mono style={{ fontSize: 12 }}>{text || '—'}</Mono>

function useCanWriteVelero(cluster: string): boolean {
  const auth = useOptionalAuth()
  return auth?.me ? auth.canAccess('velero.write', { cluster, scopeLevel: 'namespace' }) : !isReadonly()
}

// ===== 策略 Tab =====
export function SchedulesTab({
  state,
  cluster,
  flash,
  refresh,
  onBackupNow,
}: {
  state: TabState<VeleroScheduleSummary>
  cluster: string
  flash: Flash
  refresh: () => void
  onBackupNow: (s: VeleroScheduleSummary) => void
}) {
  const confirm = useCdsConfirm()
  const canWrite = useCanWriteVelero(cluster)
  const [busy, setBusy] = useState('')

  const run = async (name: string, fn: () => Promise<unknown>, okMsg: string) => {
    setBusy(name)
    try {
      await fn()
      flash(okMsg, 'ok')
      refresh()
    } catch (e) {
      flash(`操作失败：${(e as Error).message}`, 'err')
    } finally {
      setBusy('')
    }
  }

  const items = state.data ?? []

  const columns: DataColumn<VeleroScheduleSummary>[] = [
    {
      key: 'name',
      title: '名称',
      width: 280,
      minWidth: NAME_MIN_WIDTH,
      render: (_, s) => <BackupNameCell name={s.name} suffix={s.paused ? <Badge tone="warning">已暂停</Badge> : undefined} />,
    },
    {
      key: 'schedule',
      title: '调度（cron · UTC）',
      width: 160,
      render: (_, s) => {
        const hint = cronLocalHint(s.schedule || '', browserOffsetMin())
        return (
          <span>
            <Mono>{s.schedule}</Mono>
            {hint ? <span className="mt-0.5 block text-caption leading-[1.4] tabular-nums text-[var(--cds-text-tertiary)]">{hint}</span> : null}
          </span>
        )
      },
    },
    { key: 'ns', title: '命名空间', width: 120, render: (_, s) => mono12(s.included_namespaces?.join(', ')) },
    { key: 'ttl', title: 'TTL', width: 90, render: (_, s) => mono12(s.ttl) },
    { key: 'last_backup', title: tzTimeTitle('上次备份'), width: 160, render: (_, s) => <LocalTimeCell iso={s.last_backup} /> },
    { key: 'phase', title: '状态', width: 140, render: (_, s) => <PhaseBadge phase={s.phase} /> },
    {
      key: 'op',
      title: '操作',
      align: 'right',
      width: ACTION_WIDTH,
      render: (_, s) => (
        <RowActions
          cluster={cluster}
          items={[
            { key: 'run', label: '立即备份', perm: 'velero.write', scopeLevel: 'namespace', disabled: busy === s.name, onClick: () => onBackupNow(s) },
            {
              key: 'pause',
              label: s.paused ? '恢复调度' : '暂停',
              perm: 'velero.write',
              scopeLevel: 'namespace',
              disabled: busy === s.name,
              onClick: () => run(s.name, () => pauseVeleroSchedule(s.name, !s.paused, cluster), s.paused ? '策略已恢复调度' : '策略已暂停'),
            },
            'divider',
            {
              key: 'del',
              label: '删除',
              danger: true,
              perm: 'velero.write',
              scopeLevel: 'namespace',
              disabled: busy === s.name,
              onClick: () =>
                confirm({
                  title: `删除策略 ${s.name}？`,
                  description: '已产生的备份不会被删除。请长按 2 秒确认。',
                  confirmLabel: '长按确认删除',
                  confirmMode: 'hold',
                  variant: 'danger',
                  cancelLabel: '取消',
                  onConfirm: () => run(s.name, () => deleteVeleroSchedule(s.name, cluster), '策略已删除'),
                }),
            },
          ]}
        />
      ),
    },
  ]

  const isInitialLoading = state.loading && !state.data

  return (
    <ListCard>
      {state.error && !state.data ? (
        <ErrorState message={state.error} />
      ) : !isInitialLoading && items.length === 0 ? (
        <EmptyState variant="cluster" title="暂无备份策略" hint={canWrite ? '点击右上角「新建策略」创建定时备份。' : undefined} />
      ) : (
        <DataTable<VeleroScheduleSummary>
          rowKey="name"
          size="small"
          tableLayout="fixed"
          columns={columns}
          data={items}
          pagination={false}
          isInitialLoading={isInitialLoading}
          skeletonRows={6}
          scroll={{ x: 1010 }}
        />
      )}
    </ListCard>
  )
}

// ===== 备份 Tab =====
export function BackupsTab({
  state,
  cluster,
  refresh,
  onDetail,
  onRestore,
}: {
  state: TabState<VeleroBackupSummary>
  cluster: string
  flash: Flash
  refresh: () => void
  onDetail: (name: string) => void
  onRestore: (backupName: string) => void
}) {
  const confirm = useCdsConfirm()
  const canWrite = useCanWriteVelero(cluster)
  const [busy, setBusy] = useState('')
  const items = state.data ?? []

  const columns: DataColumn<VeleroBackupSummary>[] = [
    { key: 'name', title: '名称', width: 280, minWidth: NAME_MIN_WIDTH, render: (_, b) => <BackupNameCell name={b.name} onOpen={onDetail} /> },
    { key: 'schedule_name', title: '来源策略', width: 150, render: (_, b) => mono12(b.schedule_name || '手动') },
    { key: 'phase', title: '状态', width: 140, render: (_, b) => <PhaseBadge phase={b.phase} /> },
    {
      key: 'errors',
      title: '错误/警告',
      width: 90,
      render: (_, b) => (
        <span className="tabular-nums">
          <span style={{ color: b.errors > 0 ? 'var(--cds-error)' : 'var(--cds-text-tertiary)' }}>{b.errors}</span>
          {' / '}
          <span style={{ color: b.warnings > 0 ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)' }}>{b.warnings}</span>
        </span>
      ),
    },
    { key: 'started', title: tzTimeTitle('开始时间'), width: 160, render: (_, b) => <LocalTimeCell iso={b.started_at || b.created_at} /> },
    { key: 'expires_at', title: tzTimeTitle('过期时间'), width: 160, render: (_, b) => <LocalTimeCell iso={b.expires_at} /> },
    {
      key: 'op',
      title: '操作',
      align: 'right',
      width: ACTION_WIDTH,
      render: (_, b) => (
        <RowActions
          cluster={cluster}
          items={[
            { key: 'detail', label: '详情', disabled: busy === b.name, onClick: () => onDetail(b.name) },
            {
              key: 'restore',
              label: b.phase !== 'Completed' ? '恢复（仅 Completed 可用）' : '恢复',
              perm: 'velero.write',
              scopeLevel: 'namespace',
              disabled: busy === b.name || b.phase !== 'Completed',
              onClick: () => onRestore(b.name),
            },
            'divider',
            {
              key: 'del',
              label: '删除',
              danger: true,
              perm: 'velero.write',
              scopeLevel: 'namespace',
              disabled: busy === b.name,
              onClick: () =>
                confirm({
                  title: `删除备份 ${b.name}？`,
                  description: '对象存储中的备份数据会被异步清理，不可恢复。请长按 2 秒确认。',
                  confirmLabel: '长按确认删除',
                  confirmMode: 'hold',
                  variant: 'danger',
                  cancelLabel: '取消',
                  onConfirm: async () => {
                    setBusy(b.name)
                    try {
                      const promise = deleteVeleroBackup(b.name, cluster)
                      notify.k8sMutation(promise, {
                        action: 'velero-delete-backup',
                        cluster,
                        name: b.name,
                        loading: `正在提交删除备份 ${b.name}…`,
                        success: '删除请求已提交，存储数据由 Velero 异步清理',
                      })
                      await promise
                      refresh()
                    } catch {
                      /* notify.k8sMutation 已呈现错误 */
                    } finally {
                      setBusy('')
                    }
                  },
                }),
            },
          ]}
        />
      ),
    },
  ]

  const isInitialLoading = state.loading && !state.data

  return (
    <ListCard>
      {state.error && !state.data ? (
        <ErrorState message={state.error} />
      ) : !isInitialLoading && items.length === 0 ? (
        <EmptyState variant="cluster" title="暂无备份记录" hint={canWrite ? '点击右上角「手动备份」，或由备份策略定时产生。' : '由备份策略定时产生。'} />
      ) : (
        <DataTable<VeleroBackupSummary>
          rowKey="name"
          size="small"
          tableLayout="fixed"
          columns={columns}
          data={items}
          pagination={false}
          isInitialLoading={isInitialLoading}
          skeletonRows={6}
          scroll={{ x: 1010 }}
        />
      )}
    </ListCard>
  )
}

// ===== 恢复 Tab =====
export function RestoresTab({
  state,
  cluster,
  refresh,
}: {
  state: TabState<VeleroRestoreSummary>
  cluster: string
  flash: Flash
  refresh: () => void
}) {
  const confirm = useCdsConfirm()
  const canWrite = useCanWriteVelero(cluster)
  const [busy, setBusy] = useState('')
  const items = state.data ?? []

  const columns: DataColumn<VeleroRestoreSummary>[] = [
    { key: 'name', title: '名称', width: NAME_WIDTH, minWidth: NAME_MIN_WIDTH, render: (_, r) => <BackupNameCell name={r.name} /> },
    { key: 'backup_name', title: '来源备份', width: 180, render: (_, r) => mono12(r.backup_name) },
    { key: 'phase', title: '状态', width: 130, render: (_, r) => <PhaseBadge phase={r.phase} /> },
    {
      key: 'warnings',
      title: '警告/错误',
      width: 90,
      render: (_, r) => (
        <span className="tabular-nums">
          <span style={{ color: r.warnings > 0 ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)' }}>{r.warnings}</span>
          {' / '}
          <span style={{ color: r.errors > 0 ? 'var(--cds-error)' : 'var(--cds-text-tertiary)' }}>{r.errors}</span>
        </span>
      ),
    },
    {
      key: 'namespace_mapping',
      title: '命名空间映射',
      width: 150,
      render: (_, r) => {
        const v = r.namespace_mapping
        return v && Object.keys(v).length > 0 ? (
          <Mono style={{ fontSize: 12 }}>
            {Object.entries(v)
              .map(([k, val]) => `${k}→${val}`)
              .join(', ')}
          </Mono>
        ) : (
          <span className="text-[var(--cds-text-muted)]">原位恢复</span>
        )
      },
    },
    { key: 'created_at', title: tzTimeTitle('创建时间'), width: 160, render: (_, r) => <LocalTimeCell iso={r.created_at} /> },
    {
      key: 'op',
      title: '操作',
      align: 'right',
      width: 80,
      render: (_, r) => (
        <WriteOnly perm="velero.write" cluster={cluster} scopeLevel="namespace">
          <CdsButton
            size="xs"
            variant="danger"
            disabled={busy === r.name}
            onClick={() =>
              confirm({
                title: `删除恢复记录 ${r.name}？`,
                description: '仅删除记录，不影响已恢复的资源。请长按 2 秒确认。',
                confirmLabel: '长按确认删除',
                confirmMode: 'hold',
                variant: 'danger',
                cancelLabel: '取消',
                onConfirm: async () => {
                  setBusy(r.name)
                  try {
                    const promise = deleteVeleroRestore(r.name, cluster)
                    notify.k8sMutation(promise, {
                      action: 'velero-delete-restore',
                      cluster,
                      name: r.name,
                      loading: `正在删除恢复记录 ${r.name}…`,
                      success: '恢复记录已删除',
                    })
                    await promise
                    refresh()
                  } catch {
                    /* notify.k8sMutation 已呈现错误 */
                  } finally {
                    setBusy('')
                  }
                },
              })
            }
          >
            删除
          </CdsButton>
        </WriteOnly>
      ),
    },
  ]

  const visibleCols = canWrite ? columns : columns.filter((c) => c.key !== 'op')
  const isInitialLoading = state.loading && !state.data

  return (
    <ListCard>
      {state.error && !state.data ? (
        <ErrorState message={state.error} />
      ) : !isInitialLoading && items.length === 0 ? (
        <EmptyState variant="cluster" title="暂无恢复记录" hint={canWrite ? '从备份记录发起恢复，或点击右上角「新建恢复」。' : undefined} />
      ) : (
        <DataTable<VeleroRestoreSummary>
          rowKey="name"
          size="small"
          tableLayout="fixed"
          columns={visibleCols}
          data={items}
          pagination={false}
          isInitialLoading={isInitialLoading}
          skeletonRows={6}
          scroll={{ x: canWrite ? 1030 : 950 }}
        />
      )}
    </ListCard>
  )
}
