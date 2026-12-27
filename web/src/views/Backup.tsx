// Velero 备份管理 —— 备份策略（Schedule）/ 备份记录（Backup）/ 恢复（Restore）三合一页面。
// CR 位于 KUBEA_VELERO_NAMESPACE（默认 middle），后端走 dynamic client 操作 velero.io/v1。
import { useEffect, useState } from 'react'
import { Plus, RefreshCw } from 'lucide-react'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { getVeleroBackups, getVeleroLocations, getVeleroRestores, getVeleroSchedules } from '../api/k8s'
import {
  Card,
  CardTitle,
  CdsButton,
  EmptyState,
  ErrorState,
  Loading,
  Mono,
  PageHeader,
  SegmentedControl,
  SplitWorkbench,
  WriteOnly,
} from '../components/ui'
import { Badge, CountBadge } from '../components/ui/badge'
import { useMessage } from '../components/ui/use-message'
import { fmtTime } from '../lib/format'
import { TABS } from './backup/backupModel'
import type { TabKey } from './backup/backupModel'
import { BackupDetail } from './backup/BackupDetail'
import { BackupFormSheet, RestoreFormSheet, ScheduleFormSheet } from './backup/BackupForms'
import { BackupsTab, RestoresTab, SchedulesTab } from './backup/BackupTabs'
import { PhaseBadge } from './backup/backupParts'

// ===== 主页面 =====
export function Backup() {
  const { cluster, refreshToken } = useApp()
  const message = useMessage()
  const [tab, setTab] = useState<TabKey>('schedules')
  const [tick, setTick] = useState(0)
  const [manualTick, setManualTick] = useState(0)

  // 弹层状态
  const [scheduleFormOpen, setScheduleFormOpen] = useState(false)
  const [backupForm, setBackupForm] = useState<{ open: boolean; presetNs: string; presetFs: boolean }>({
    open: false,
    presetNs: '*',
    presetFs: false,
  })
  const [restoreForm, setRestoreForm] = useState<{ open: boolean; presetBackup: string }>({ open: false, presetBackup: '' })
  const [detailName, setDetailName] = useState('')

  const flash = (msg: string, tone: 'ok' | 'err') => {
    if (tone === 'ok') message.success(msg)
    else message.error(msg)
  }
  const refresh = () => {
    setTick((t) => t + 1)
    setManualTick((t) => t + 1)
  }

  // 页面打开且前台可见期间每 30s 静默刷新任务状态；静态 BSL 配置不随自动轮询重拉
  useEffect(() => {
    const t = setInterval(() => {
      if (document.hidden) return
      setTick((x) => x + 1)
    }, 30_000)
    return () => clearInterval(t)
  }, [])

  const locations = useApi(() => getVeleroLocations(cluster), [cluster, refreshToken, manualTick], { resetKey: cluster })
  const schedules = useApi(() => getVeleroSchedules(cluster), [cluster, refreshToken, tick], { resetKey: cluster })
  const backups = useApi(() => getVeleroBackups(cluster), [cluster, refreshToken, tick], { resetKey: cluster })
  const restores = useApi(() => getVeleroRestores(cluster), [cluster, refreshToken, tick], { resetKey: cluster })

  const openRestore = (backupName: string) => {
    setTab('restores')
    setRestoreForm({ open: true, presetBackup: backupName })
  }

  const bslList = locations.data ?? []
  const tabCount: Record<TabKey, number> = {
    schedules: schedules.data?.length ?? 0,
    backups: backups.data?.length ?? 0,
    restores: restores.data?.length ?? 0,
  }

  return (
    <div className="cds-page-enter">
      <PageHeader
        title="备份管理"
        meta="Velero"
        right={
          <CdsButton icon={<RefreshCw size="1em" />} onClick={refresh}>
            刷新
          </CdsButton>
        }
      />

      {/* BSL 状态卡 */}
      <Card style={{ marginBottom: 18 }}>
        <CardTitle>备份存储位置（BSL）</CardTitle>
        {locations.loading && !locations.data ? (
          <Loading />
        ) : locations.error && !locations.data ? (
          <ErrorState message={locations.error} />
        ) : bslList.length === 0 ? (
          <EmptyState variant="cluster" title="未配置备份存储位置" hint="Velero 需要一个可用的 BackupStorageLocation 才能执行备份。" />
        ) : (
          <div className="grid gap-3" style={{ gridTemplateColumns: `repeat(${Math.min(bslList.length, 3)},1fr)` }}>
            {bslList.map((l) => (
              <div key={l.name} className="rounded-cds bg-[var(--cds-surface-3)] px-[15px] py-[13px]">
                <div className="mb-2 flex flex-wrap items-center gap-2">
                  <Mono style={{ fontSize: 13, fontWeight: 600 }}>{l.name}</Mono>
                  <PhaseBadge phase={l.phase} />
                  {l.is_default && <Badge tone="info">默认</Badge>}
                </div>
                <div className="text-footnote leading-[1.7] text-[var(--cds-text-tertiary)]">
                  <div>
                    提供商 <Mono>{l.provider || '—'}</Mono> · 存储桶 <Mono>{l.bucket || '—'}</Mono>
                  </div>
                  <div>最近校验 {fmtTime(l.last_validated)}</div>
                </div>
              </div>
            ))}
          </div>
        )}
      </Card>

      {/* Tab 栏 + 当前 Tab 的新建入口 */}
      <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
        <SegmentedControl<TabKey>
          value={tab}
          onChange={(k) => setTab(k)}
          options={TABS.map((t) => ({
            value: t.key,
            label: (
              <span className="inline-flex items-center gap-1.5">
                {t.label}
                <CountBadge size="small" showZero count={tabCount[t.key]} />
              </span>
            ),
          }))}
        />
        <WriteOnly>
          {tab === 'schedules' ? (
            <CdsButton variant="primary" icon={<Plus size="1em" />} onClick={() => setScheduleFormOpen(true)}>
              新建策略
            </CdsButton>
          ) : tab === 'backups' ? (
            <CdsButton variant="primary" icon={<Plus size="1em" />} onClick={() => setBackupForm({ open: true, presetNs: '*', presetFs: false })}>
              手动备份
            </CdsButton>
          ) : (
            <CdsButton variant="primary" icon={<Plus size="1em" />} onClick={() => setRestoreForm({ open: true, presetBackup: '' })}>
              新建恢复
            </CdsButton>
          )}
        </WriteOnly>
      </div>

      <SplitWorkbench
        rightOpen={Boolean(detailName)}
        onRightOpenChange={(open) => {
          if (!open) setDetailName('')
        }}
        rightTitle={detailName ? `Velero 备份详情 · ${detailName}` : undefined}
        leftPane={
          <div>
            {tab === 'schedules' && (
              <SchedulesTab
                state={schedules}
                cluster={cluster}
                flash={flash}
                refresh={refresh}
                onBackupNow={(s) => {
                  setBackupForm({
                    open: true,
                    presetNs: s.included_namespaces?.join(', ') || '*',
                    presetFs: s.fs_backup,
                  })
                }}
              />
            )}
            {tab === 'backups' && (
              <BackupsTab state={backups} cluster={cluster} flash={flash} refresh={refresh} onDetail={setDetailName} onRestore={openRestore} />
            )}
            {tab === 'restores' && <RestoresTab state={restores} cluster={cluster} flash={flash} refresh={refresh} />}
          </div>
        }
        rightPane={
          detailName ? (
            <BackupDetail
              cluster={cluster}
              name={detailName}
              refreshSeed={refreshToken + manualTick}
              onRestore={(b) => {
                setDetailName('')
                openRestore(b)
              }}
            />
          ) : null
        }
      />
      {/* 新建策略 */}
      {scheduleFormOpen && (
        <ScheduleFormSheet
          cluster={cluster}
          onClose={() => setScheduleFormOpen(false)}
          onDone={(msg) => {
            setScheduleFormOpen(false)
            flash(msg, 'ok')
            refresh()
          }}
          onError={(msg) => flash(msg, 'err')}
        />
      )}

      {/* 手动备份 */}
      {backupForm.open && (
        <BackupFormSheet
          cluster={cluster}
          presetNs={backupForm.presetNs}
          presetFs={backupForm.presetFs}
          onClose={() => setBackupForm({ ...backupForm, open: false })}
          onDone={(msg) => {
            setBackupForm({ ...backupForm, open: false })
            flash(msg, 'ok')
            setTab('backups')
            refresh()
          }}
          onError={(msg) => flash(msg, 'err')}
        />
      )}

      {/* 新建恢复 */}
      {restoreForm.open && (
        <RestoreFormSheet
          cluster={cluster}
          backups={backups.data ?? []}
          presetBackup={restoreForm.presetBackup}
          onClose={() => setRestoreForm({ open: false, presetBackup: '' })}
          onDone={(msg) => {
            setRestoreForm({ open: false, presetBackup: '' })
            flash(msg, 'ok')
            refresh()
          }}
          onError={(msg) => flash(msg, 'err')}
        />
      )}
    </div>
  )
}
