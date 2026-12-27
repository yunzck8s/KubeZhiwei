import { useCallback, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { ArrowLeft, Plus, RefreshCw } from 'lucide-react'
import {
  deleteAlertReport,
  deleteAlertReports,
  deleteSilence,
  getActiveAlerts,
  getAlertReports,
  getSilences,
  resolveAlert,
  resolveAlerts,
} from '../api/alerts'
import type {
  ActiveAlert,
  AlertReportSummary,
  MatchedAlertSummary,
  Silence,
} from '../api/alerts'
import { ListCard } from '../components/list'
import {
  CdsButton,
  PageHeader,
  SegmentedControl,
  SplitWorkbench,
  WriteOnly,
  useCdsConfirm,
} from '../components/ui'
import { Select } from '../components/ui/select'
import { SimpleTooltip } from '../components/ui/tooltip'
import { useMessage } from '../components/ui/use-message'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { useVisibilityPoll } from '../hooks/useVisibilityPoll'
import { ActiveAlertsPanel } from './alerts/ActiveAlertsPanel'
import { AlertInspector } from './alerts/AlertInspector'
import { AlertPostureStrip } from './alerts/AlertPostureStrip'
import { ReportInspector } from './alerts/ReportInspector'
import { ReportsPanel } from './alerts/ReportsPanel'
import type { ReportStatusFilter } from './alerts/ReportsPanel'
import { SilenceModal } from './alerts/SilenceModal'
import { groupServiceSeed } from './alerts/serviceSilenceModel'
import type { SilenceModalState } from './alerts/SilenceModal'
import { SilencesPanel } from './alerts/SilencesPanel'
import {
  buildAffectedServices,
  buildSilenceMatchersFromAlert,
  buildSilenceMatchersFromGroup,
  computeAlertCounts,
  computeHeadlineFinding,
  filterActiveAlerts,
  fmtClock,
  matcherOp,
  reportKey,
  targetOf,
} from './alerts/alertModel'
import type {
  AlertGroup,
  AlertTab,
  AlertViewMode,
  KpiFilter,
  LabelChipFilter,
  RefreshInterval,
  SilenceStatusFilter,
} from './alerts/alertModel'

function normalizeTab(raw: string | null): AlertTab {
  if (raw === 'silence' || raw === 'reports') return raw
  return 'active'
}

export function Alerts() {
  const { cluster, refreshToken } = useApp()
  const message = useMessage()
  const confirm = useCdsConfirm()
  const [searchParams, setSearchParams] = useSearchParams()

  const initialTab = normalizeTab(searchParams.get('tab'))
  const initialService = searchParams.get('service') ?? ''
  const initialReport = searchParams.get('report')

  const [tab, setTabState] = useState<AlertTab>(initialTab)
  const [viewMode, setViewMode] = useState<AlertViewMode>('service')
  const [autoRefreshMs, setAutoRefreshMs] = useState<RefreshInterval>(15000)
  const [pollTick, setPollTick] = useState(0)
  const [reportBump, setReportBump] = useState(0)
  const [lastRefreshedAt, setLastRefreshedAt] = useState<number>(() => Date.now())

  // 触发中过滤状态
  const [kpiFilter, setKpiFilter] = useState<KpiFilter>('all')
  const [serviceFilter, setServiceFilterState] = useState<string>(initialService)
  const [labelFilters, setLabelFilters] = useState<LabelChipFilter[]>([])
  const [activeSearch, setActiveSearch] = useState('')

  // 静默与分诊过滤状态
  const [silenceStatusFilter, setSilenceStatusFilter] =
    useState<SilenceStatusFilter>('all')
  const [silenceSearch, setSilenceSearch] = useState('')
  const [reportStatusFilter, setReportStatusFilter] =
    useState<ReportStatusFilter>('all')
  const [reportSearch, setReportSearch] = useState('')

  // 跨集群环境同步重置过滤条件
  const [prevCluster, setPrevCluster] = useState(cluster)
  if (prevCluster !== cluster) {
    setPrevCluster(cluster)
    setKpiFilter('all')
    setServiceFilterState('')
    setLabelFilters([])
    setActiveSearch('')
    setSilenceSearch('')
    setReportSearch('')
  }

  // 右栏检视器选中态（支持外部恢复快照保留与跨抽屉返回）
  const [selectedFingerprint, setSelectedFingerprint] = useState<string | null>(
    () => searchParams.get('alert'),
  )
  const [lastAlertSnapshot, setLastAlertSnapshot] = useState<ActiveAlert | null>(null)
  const [selectedReportId, setSelectedReportIdState] = useState<string | null>(
    initialReport,
  )

  // 外部深度链接 / 浏览器前进后退导致的 searchParams 变化，在渲染期同步到本页状态
  const urlSearchKey = searchParams.toString()
  const [prevUrlSearchKey, setPrevUrlSearchKey] = useState(urlSearchKey)
  if (prevUrlSearchKey !== urlSearchKey) {
    setPrevUrlSearchKey(urlSearchKey)
    const nextTab = normalizeTab(searchParams.get('tab'))
    if (nextTab !== tab) setTabState(nextTab)
    const nextRep = searchParams.get('report')
    if (nextRep !== selectedReportId) setSelectedReportIdState(nextRep)
    const nextAlert = searchParams.get('alert')
    if (nextAlert !== null && nextAlert !== selectedFingerprint) {
      setSelectedFingerprint(nextAlert)
    }
  }

  // 操作繁忙态与静默弹窗
  const [resolvingKey, setResolvingKey] = useState<string | null>(null)
  const [deletingSilenceId, setDeletingSilenceId] = useState<string | null>(null)
  const [cleaningReports, setCleaningReports] = useState(false)
  const [silenceModal, setSilenceModal] = useState<SilenceModalState | null>(null)

  const syncUrlParams = useCallback(
    (next: { tab?: AlertTab; service?: string; report?: string | null }) => {
      setSearchParams(
        (prev) => {
          const out = new URLSearchParams(prev)
          const t = next.tab ?? tab
          if (t === 'active') out.delete('tab')
          else out.set('tab', t)

          const svc = next.service ?? serviceFilter
          if (svc) out.set('service', svc)
          else out.delete('service')

          const rep = next.report !== undefined ? next.report : selectedReportId
          if (rep) out.set('report', rep)
          else out.delete('report')

          return out
        },
        { replace: true },
      )
    },
    [selectedReportId, serviceFilter, setSearchParams, tab],
  )

  const setTab = useCallback(
    (nextTab: AlertTab) => {
      setTabState(nextTab)
      if (nextTab === 'silence') {
        setSelectedFingerprint(null)
        setSelectedReportIdState(null)
        syncUrlParams({ tab: nextTab, report: null })
      } else {
        syncUrlParams({ tab: nextTab })
      }
    },
    [syncUrlParams],
  )

  const setServiceFilter = useCallback(
    (svc: string) => {
      setServiceFilterState(svc)
      syncUrlParams({ service: svc })
    },
    [syncUrlParams],
  )

  const setSelectedReportId = useCallback(
    (repId: string | null) => {
      setSelectedReportIdState(repId)
      syncUrlParams({ report: repId })
    },
    [syncUrlParams],
  )

  const active = useApi(
    async () => {
      const res = await getActiveAlerts()
      setLastRefreshedAt(Date.now())
      return res
    },
    [refreshToken, pollTick],
    { resetKey: cluster },
  )
  const silences = useApi(() => getSilences(), [refreshToken, pollTick], {
    resetKey: cluster,
  })
  const reports = useApi(
    () => getAlertReports({ limit: 100 }),
    [refreshToken, pollTick, reportBump],
    { resetKey: cluster },
  )

  // 常规自动轮询（隐藏标签页挂起，切回超期补拉）
  useVisibilityPoll(() => setPollTick((n) => n + 1), autoRefreshMs, {
    enabled: autoRefreshMs > 0,
  })

  // 存在 running 或自愈 executing 状态分诊报告时 5s 加速刷新报告列表
  const hasRunningReports = Boolean(
    reports.data?.items?.some(
      (r) => r.status === 'running' || r.remediation_summary?.status === 'executing',
    ),
  )
  useVisibilityPoll(() => setReportBump((n) => n + 1), 5_000, {
    enabled: hasRunningReports,
  })

  const alertItems = useMemo(() => active.data?.items ?? [], [active.data])
  const silenceItems = useMemo(() => silences.data?.items ?? [], [silences.data])
  const reportItems = useMemo(() => reports.data?.items ?? [], [reports.data])

  const counts = useMemo(() => computeAlertCounts(alertItems), [alertItems])
  const affectedServices = useMemo(
    () => buildAffectedServices(alertItems),
    [alertItems],
  )
  const filteredActiveItems = useMemo(
    () =>
      filterActiveAlerts(alertItems, {
        kpiFilter,
        serviceFilter,
        labelFilters,
        searchQuery: activeSearch,
      }),
    [activeSearch, alertItems, kpiFilter, labelFilters, serviceFilter],
  )

  const activeSilenceCount = useMemo(
    () => silenceItems.filter((s) => s.status === 'active').length,
    [silenceItems],
  )
  const pendingSilenceCount = useMemo(
    () => silenceItems.filter((s) => s.status === 'pending').length,
    [silenceItems],
  )

  const reportStats = useMemo(() => {
    let running = 0
    let done = 0
    let failed = 0
    for (const r of reportItems) {
      if (r.status === 'running') running++
      else if (r.status === 'done') done++
      else failed++
    }
    return { total: reportItems.length, running, done, failed }
  }, [reportItems])

  const { reportByAlertKey, reportByFingerprint } = useMemo(() => {
    const byKey = new Map<string, AlertReportSummary>()
    const byFp = new Map<string, AlertReportSummary>()
    for (const r of reportItems) {
      const k = reportKey(r.fingerprint, r.starts_at)
      if (!byKey.has(k)) byKey.set(k, r)
      if (!byFp.has(r.fingerprint)) byFp.set(r.fingerprint, r)
    }
    return { reportByAlertKey: byKey, reportByFingerprint: byFp }
  }, [reportItems])

  // 实时派生当前选中告警，保留最后一次快照防轮询突兀消失
  const liveSelectedAlert = useMemo(
    () =>
      selectedFingerprint
        ? (alertItems.find((a) => a.fingerprint === selectedFingerprint) ?? null)
        : null,
    [alertItems, selectedFingerprint],
  )

  if (liveSelectedAlert && lastAlertSnapshot !== liveSelectedAlert) {
    setLastAlertSnapshot(liveSelectedAlert)
  }

  const inspectedAlert =
    selectedFingerprint !== null
      ? (liveSelectedAlert ??
        (lastAlertSnapshot?.fingerprint === selectedFingerprint
          ? lastAlertSnapshot
          : null))
      : null

  const isAlertResolvedExternally = Boolean(
    selectedFingerprint && !liveSelectedAlert && inspectedAlert,
  )

  const headlineText = useMemo(
    () => computeHeadlineFinding(alertItems, counts, affectedServices, silenceItems),
    [affectedServices, alertItems, counts, silenceItems],
  )

  const triggerManualRefresh = () => {
    setPollTick((n) => n + 1)
  }

  const handleToggleLabelFilter = useCallback(
    (name: string, value: string, equal: boolean) => {
      setLabelFilters((prev) => {
        const exists = prev.some(
          (f) => f.name === name && f.value === value && f.equal === equal,
        )
        if (exists) {
          return prev.filter(
            (f) => !(f.name === name && f.value === value && f.equal === equal),
          )
        }
        return [
          ...prev.filter((f) => !(f.name === name && f.value === value)),
          { name, value, equal },
        ]
      })
    },
    [],
  )

  const handleSelectAlert = (a: ActiveAlert) => {
    setSelectedFingerprint(a.fingerprint)
    setLastAlertSnapshot(a)
    setSelectedReportId(null)
  }

  const handleOpenReport = (id: string) => {
    setSelectedReportId(id)
  }

  const handleResolveOne = (a: ActiveAlert) => {
    confirm({
      title: `手动标记「${a.labels.alertname || '未命名告警'}」为已恢复？`,
      description: `适用于上游 resolved 通知丢失时的运维兜底清理（对象：${targetOf(a)}，不会外发渠道通知）。`,
      confirmLabel: '标记已恢复',
      onConfirm: async () => {
        setResolvingKey(a.fingerprint)
        try {
          await resolveAlert(a.fingerprint)
          message.success('已将该告警标记为恢复')
          if (selectedFingerprint === a.fingerprint) {
            setSelectedFingerprint(null)
          }
          setPollTick((n) => n + 1)
        } catch (e) {
          message.error((e as Error).message)
        } finally {
          setResolvingKey(null)
        }
      },
    })
  }

  const handleResolveGroup = (group: AlertGroup) => {
    const firingFps = group.alerts
      .filter((a) => a.status === 'firing')
      .map((a) => a.fingerprint)
    if (firingFps.length === 0) return

    confirm({
      title: `批量恢复「${group.displayTitle}」组内 ${firingFps.length} 条触发中告警？`,
      description: '仅在确认故障已解除但上游未推送恢复事件时执行；操作后立即从活跃管道移除。',
      confirmLabel: `恢复 ${firingFps.length} 条告警`,
      onConfirm: async () => {
        setResolvingKey(`group:${group.groupKey}`)
        try {
          const res = await resolveAlerts(firingFps)
          message.success(`已批量恢复 ${res?.resolved ?? firingFps.length} 条告警`)
          if (selectedFingerprint && firingFps.includes(selectedFingerprint)) {
            setSelectedFingerprint(null)
          }
          setPollTick((n) => n + 1)
        } catch (e) {
          message.error((e as Error).message)
        } finally {
          setResolvingKey(null)
        }
      },
    })
  }

  const handleSilenceAlert = (a: ActiveAlert) => {
    setSilenceModal({
      initial: buildSilenceMatchersFromAlert(a),
      comment: `${a.labels.alertname || '告警'} 临时静默`,
    })
  }

  const handleSilenceGroup = (group: AlertGroup) => {
    const initial = buildSilenceMatchersFromGroup(
      group.groupKey,
      group.commonLabels,
      group.alerts[0],
      viewMode,
    )
    const seed = viewMode === 'service' && groupServiceSeed(group.alerts, alertItems)
    if (seed) {
      setSilenceModal({ initial, seed, comment: `${group.displayTitle} 服务维护静默` })
      return
    }
    setSilenceModal({ initial, comment: `${group.displayTitle} 整组维护静默` })
  }

  const handleDeleteSilence = async (s: Silence) => {
    setDeletingSilenceId(s.id)
    try {
      await deleteSilence(s.id)
      message.success(s.status === 'expired' ? '静默记录已删除' : '静默规则已立即解除')
      setPollTick((n) => n + 1)
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setDeletingSilenceId(null)
    }
  }

  const handleJumpFromMatchedAlert = (m: MatchedAlertSummary) => {
    setTab('active')
    setKpiFilter('silenced')
    const found = alertItems.find((a) => a.fingerprint === m.fingerprint)
    if (found) {
      handleSelectAlert(found)
    }
  }

  const handleDeleteReport = async (r: AlertReportSummary) => {
    try {
      await deleteAlertReport(r.id)
      message.success('已删除分诊报告')
      if (selectedReportId === r.id) setSelectedReportId(null)
      setReportBump((n) => n + 1)
    } catch (e) {
      message.error((e as Error).message)
    }
  }

  const handleBatchCleanReports = (scope: 'failed' | 'all') => {
    const count =
      scope === 'failed'
        ? reportStats.failed
        : reportStats.done + reportStats.failed
    if (count <= 0) return

    confirm({
      title: scope === 'failed' ? '清理全部失败的分诊报告？' : '清空全部历史分诊报告？',
      description:
        scope === 'failed'
          ? `将删除 ${count} 份失败状态的诊断记录，此操作不可恢复。`
          : `将删除全部 ${count} 份非运行中的历史分诊报告（正在分析中的任务不受影响）。`,
      confirmLabel: '确认清理',
      variant: 'danger',
      onConfirm: async () => {
        setCleaningReports(true)
        try {
          const res = await deleteAlertReports(
            scope === 'failed' ? 'failed' : undefined,
          )
          message.success(`已清理 ${res?.removed ?? count} 份分诊报告`)
          setSelectedReportId(null)
          setReportBump((n) => n + 1)
        } catch (e) {
          message.error((e as Error).message)
        } finally {
          setCleaningReports(false)
        }
      },
    })
  }

  const showingReportInspector = Boolean(selectedReportId)
  const showingAlertInspector = !showingReportInspector && Boolean(inspectedAlert)
  const rightOpen = showingReportInspector || showingAlertInspector

  const rightTitle = showingReportInspector
    ? 'AI 根因分诊报告'
    : inspectedAlert
      ? `${inspectedAlert.labels.alertname || '未命名告警'}`
      : undefined

  const rightExtra =
    showingReportInspector && inspectedAlert ? (
      <CdsButton
        size="xs"
        variant="ghost"
        icon={<ArrowLeft size={12} aria-hidden="true" />}
        onClick={() => setSelectedReportId(null)}
      >
        返回告警详情
      </CdsButton>
    ) : undefined

  const retentionDays = reports.data?.retention_hours
    ? Math.max(1, Math.round(reports.data.retention_hours / 24))
    : null

  return (
    <div className="cds-page-enter cds-alerts-workbench">
      <PageHeader
        title="告警中心"
        meta={<span className="tabular-nums">{headlineText}</span>}
        right={
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              gap: 8,
              flexWrap: 'wrap',
              flexShrink: 0,
            }}
          >
            <span
              className="tabular-nums cds-col-optional"
              style={{
                fontSize: 12,
                color: 'var(--cds-text-tertiary)',
                marginRight: 2,
              }}
            >
              更新于 {fmtClock(lastRefreshedAt)}
            </span>
            <div style={{ width: 112 }}>
              <Select<RefreshInterval>
                aria-label="自动轮询频率"
                value={autoRefreshMs}
                onValueChange={(v) => {
                  if (v !== null) setAutoRefreshMs(v)
                }}
                options={[
                  { value: 15000, label: '15s 轮询' },
                  { value: 30000, label: '30s 轮询' },
                  { value: 0, label: '暂停轮询' },
                ]}
              />
            </div>
            <SimpleTooltip title="立即刷新管道数据">
              <CdsButton
                size="icon"
                variant="secondary"
                aria-label="立即刷新管道数据"
                icon={
                  <RefreshCw
                    size={14}
                    aria-hidden="true"
                    className={active.loading || silences.loading || reports.loading ? 'animate-spin motion-reduce:animate-none' : undefined}
                  />
                }
                onClick={triggerManualRefresh}
              />
            </SimpleTooltip>
            <WriteOnly>
              <CdsButton
                size="md"
                variant="primary"
                icon={<Plus size={14} aria-hidden="true" />}
                style={{ background: 'var(--cds-text-primary)', color: 'var(--cds-surface-1)' }}
                onClick={() =>
                  setSilenceModal({
                    initial: [{ name: '', op: '=', value: '' }],
                    initialMode: 'service',
                    defaultCluster: cluster,
                  })
                }
              >
                新建静默
              </CdsButton>
            </WriteOnly>
          </div>
        }
      />

      {/* 专属标志性态势与爆炸半径矩阵条 */}
      <AlertPostureStrip
        tab={tab}
        kpiFilter={kpiFilter}
        serviceFilter={serviceFilter}
        counts={counts}
        affectedServices={affectedServices}
        activeSilenceCount={activeSilenceCount}
        pendingSilenceCount={pendingSilenceCount}
        reportStats={reportStats}
        loading={active.loading && !active.data}
        onSelectFiring={() => {
          setTab('active')
          setKpiFilter((prev) => (prev === 'firing' ? 'all' : 'firing'))
        }}
        onSelectBlastRadius={() => {
          setTab('active')
          setViewMode('service')
        }}
        onSelectSilences={() => setTab('silence')}
        onSelectReports={() => setTab('reports')}
        onToggleServiceFilter={(entityKey) => {
          setTab('active')
          setServiceFilter(serviceFilter === entityKey ? '' : entityKey)
        }}
      />

      {/* 主从分栏作战台 */}
      <SplitWorkbench
        storageKey={
          showingReportInspector
            ? 'kubea_alerts_report_split'
            : 'kubea_alerts_detail_split'
        }
        defaultRightRatio={showingReportInspector ? 0.48 : 0.42}
        rightOpen={rightOpen}
        onRightOpenChange={(open) => {
          if (!open) {
            setSelectedFingerprint(null)
            setSelectedReportId(null)
          }
        }}
        rightTitle={rightTitle}
        rightExtra={rightExtra}
        leftPane={
          <ListCard>
            {/* 统一工作台视图切换顶栏 */}
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 10,
                flexWrap: 'wrap',
                padding: '10px 14px',
                borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
              }}
            >
              <SegmentedControl<AlertTab>
                value={tab}
                onChange={setTab}
                options={[
                  {
                    value: 'active',
                    label: '活动告警',
                    badge: counts.firing > 0 ? counts.firing : counts.total,
                  },
                  {
                    value: 'silence',
                    label: '静默规则',
                    badge: activeSilenceCount,
                  },
                  {
                    value: 'reports',
                    label: 'AI 根因分诊',
                    badge: reportStats.total,
                  },
                ]}
              />

              {tab === 'active' && (
                <SegmentedControl<AlertViewMode>
                  size="sm"
                  value={viewMode}
                  onChange={setViewMode}
                  options={[
                    { value: 'service', label: '按服务聚合' },
                    { value: 'karma', label: '按规则聚合' },
                    { value: 'flat', label: '平铺表格' },
                  ]}
                />
              )}

              {tab === 'reports' && (
                <div
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    gap: 8,
                    flexWrap: 'wrap',
                  }}
                >
                  {retentionDays !== null && (
                    <span
                      className="tabular-nums cds-col-optional"
                      style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}
                    >
                      留存 {retentionDays} 天 / 上限 {reports.data?.max_keep ?? 200} 份
                    </span>
                  )}
                  <WriteOnly>
                    <CdsButton
                      size="xs"
                      variant="secondary"
                      loading={cleaningReports}
                      disabled={reportStats.failed === 0}
                      onClick={() => handleBatchCleanReports('failed')}
                    >
                      清理失败
                    </CdsButton>
                    <CdsButton
                      size="xs"
                      variant="danger"
                      loading={cleaningReports}
                      disabled={reportStats.done + reportStats.failed === 0}
                      onClick={() => handleBatchCleanReports('all')}
                    >
                      清空历史
                    </CdsButton>
                  </WriteOnly>
                </div>
              )}
            </div>

            {tab === 'active' && (
              <ActiveAlertsPanel
                items={alertItems}
                filteredItems={filteredActiveItems}
                counts={counts}
                loading={active.loading}
                hasLoadedOnce={active.data !== null}
                error={active.error}
                retryingInSec={active.retryingInSec}
                retryAttempt={active.retryAttempt}
                onRetry={active.retry}
                viewMode={viewMode}
                kpiFilter={kpiFilter}
                onKpiFilterChange={setKpiFilter}
                serviceFilter={serviceFilter}
                onClearServiceFilter={() => setServiceFilter('')}
                labelFilters={labelFilters}
                onToggleLabelFilter={handleToggleLabelFilter}
                onRemoveLabelFilter={(idx) =>
                  setLabelFilters((prev) => prev.filter((_, i) => i !== idx))
                }
                searchQuery={activeSearch}
                onSearchChange={setActiveSearch}
                onClearAllFilters={() => {
                  setKpiFilter('all')
                  setServiceFilter('')
                  setLabelFilters([])
                  setActiveSearch('')
                }}
                selectedFingerprint={selectedFingerprint}
                onSelectAlert={handleSelectAlert}
                reportByAlertKey={reportByAlertKey}
                reportByFingerprint={reportByFingerprint}
                onOpenReport={handleOpenReport}
                onSilenceAlert={handleSilenceAlert}
                onSilenceGroup={handleSilenceGroup}
                onResolveAlert={handleResolveOne}
                onResolveGroup={handleResolveGroup}
                resolvingKey={resolvingKey}
              />
            )}

            {tab === 'silence' && (
              <SilencesPanel
                items={silenceItems}
                loading={silences.loading}
                hasLoadedOnce={silences.data !== null}
                error={silences.error}
                retryingInSec={silences.retryingInSec}
                retryAttempt={silences.retryAttempt}
                onRetry={silences.retry}
                statusFilter={silenceStatusFilter}
                onStatusFilterChange={setSilenceStatusFilter}
                searchQuery={silenceSearch}
                onSearchChange={setSilenceSearch}
                onEditSilence={(s) =>
                  setSilenceModal({
                    silenceToEdit: s,
                    initial: s.matchers.map((m) => ({
                      name: m.name,
                      op: matcherOp(m),
                      value: m.value,
                    })),
                    comment: s.comment,
                    createdBy: s.created_by,
                  })
                }
                onReopenSilence={(s) =>
                  setSilenceModal({
                    initial: s.matchers.map((m) => ({
                      name: m.name,
                      op: matcherOp(m),
                      value: m.value,
                    })),
                    comment: s.comment,
                    createdBy: s.created_by,
                  })
                }
                onDeleteSilence={handleDeleteSilence}
                deletingId={deletingSilenceId}
                onJumpToMatchedAlert={handleJumpFromMatchedAlert}
              />
            )}

            {tab === 'reports' && (
              <ReportsPanel
                items={reportItems}
                loading={reports.loading}
                hasLoadedOnce={reports.data !== null}
                error={reports.error}
                retryingInSec={reports.retryingInSec}
                retryAttempt={reports.retryAttempt}
                onRetry={reports.retry}
                statusFilter={reportStatusFilter}
                onStatusFilterChange={setReportStatusFilter}
                searchQuery={reportSearch}
                onSearchChange={setReportSearch}
                selectedReportId={selectedReportId}
                onSelectReport={handleOpenReport}
                onDeleteReport={handleDeleteReport}
              />
            )}
          </ListCard>
        }
        rightPane={
          showingReportInspector && selectedReportId ? (
            <ReportInspector
              id={selectedReportId}
              onChanged={() => setReportBump((n) => n + 1)}
            />
          ) : showingAlertInspector && inspectedAlert ? (
            <AlertInspector
              alert={inspectedAlert}
              isResolvedExternally={isAlertResolvedExternally}
              resolving={resolvingKey === inspectedAlert.fingerprint}
              onSilence={handleSilenceAlert}
              onResolve={handleResolveOne}
              onReportChanged={() => setReportBump((n) => n + 1)}
              onOpenFullReport={handleOpenReport}
              onToggleLabelFilter={handleToggleLabelFilter}
            />
          ) : null
        }
      />

      {silenceModal && (
        <SilenceModal
          seed={silenceModal.seed}
          initial={silenceModal.initial}
          initialMode={silenceModal.initialMode}
          defaultCluster={silenceModal.defaultCluster ?? cluster}
          silenceToEdit={silenceModal.silenceToEdit}
          initialComment={silenceModal.comment}
          initialCreatedBy={silenceModal.createdBy}
          onClose={() => setSilenceModal(null)}
          onSaved={() => {
            message.success(
              silenceModal.silenceToEdit ? '静默规则已更新' : '静默规则已生效',
            )
            setSilenceModal(null)
            setPollTick((n) => n + 1)
          }}
        />
      )}
    </div>
  )
}
