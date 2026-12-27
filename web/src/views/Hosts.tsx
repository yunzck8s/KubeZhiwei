import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { ClipboardList, KeyRound, Monitor, Network, ShieldCheck, SquareTerminal } from 'lucide-react'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { useDebouncedValue } from '../hooks/useDebouncedValue'
import { useVisibilityPoll } from '../hooks/useVisibilityPoll'
import { listHostAudit, listHostCredentials, listHosts } from '../api/hosts'
import type { HostAsset, HostCredential } from '../api/hosts'
import { CdsKpiCard, Mono, PageHeader, SegmentedControl } from '../components/ui'
import { Badge } from '../components/ui/badge'
import type { HostModalMode } from '../lib/hostClone'
import { HostTerminalWorkbench } from '../components/hosts/HostTerminalWorkbench'
import { AuditTab } from './hosts/AuditTab'
import type { AuditFilters } from './hosts/AuditTab'
import { CredentialDialog } from './hosts/CredentialDialog'
import { CredentialsTab } from './hosts/CredentialsTab'
import { HostAssetsTab } from './hosts/HostAssetsTab'
import { HostDetailDialog } from './hosts/HostDetailDialog'
import { HostFormDialog } from './hosts/HostFormDialog'
import { ImportK8sDialog } from './hosts/ImportK8sDialog'

type HostViewTab = 'assets' | 'terminal' | 'credentials' | 'audit'

export function Hosts() {
  const { refreshToken } = useApp()
  const [searchParams] = useSearchParams()
  const connectSeqRef = useRef<number>(0)

  const initialTab = searchParams.get('tab')
  const initialSessionId = searchParams.get('session_id') ?? ''
  const [activeTab, setActiveTab] = useState<HostViewTab>(
    initialTab === 'audit' || initialTab === 'terminal' || initialTab === 'credentials' ? initialTab : 'assets',
  )
  const [localRefresh, setLocalRefresh] = useState<number>(0)
  const triggerRefresh = useCallback(() => setLocalRefresh((n) => n + 1), [])

  // 终端跳转控制：从资产表点击「终端」或「SFTP」自动切换到终端 Tab 并打开会话
  const [pendingConnectHost, setPendingConnectHost] = useState<{
    host: HostAsset
    seq: number
    openSftp?: boolean
  } | null>(null)
  const [detailHost, setDetailHost] = useState<HostAsset | null>(null)

  // 命令审计筛选状态
  const [auditFilters, setAuditFilters] = useState<AuditFilters>({
    search: '',
    risk: 'all',
    actor: '',
    source: 'all',
    host: '',
    session_id: initialSessionId,
  })
  const patchAuditFilters = useCallback((patch: Partial<AuditFilters>) => setAuditFilters((f) => ({ ...f, ...patch })), [])
  const debouncedAuditSearch = useDebouncedValue(auditFilters.search)
  const debouncedAuditActor = useDebouncedValue(auditFilters.actor)
  const debouncedAuditSession = useDebouncedValue(auditFilters.session_id)

  // 弹窗：每次打开换 seq（key），表单草稿从当前对象重新初始化
  const [hostForm, setHostForm] = useState<{ open: boolean; mode: HostModalMode; host?: HostAsset; seq: number }>({
    open: false,
    mode: 'create',
    seq: 0,
  })
  const [importOpen, setImportOpen] = useState<boolean>(false)
  const [credForm, setCredForm] = useState<{ open: boolean; cred: HostCredential | null; seq: number }>({
    open: false,
    cred: null,
    seq: 0,
  })

  // 数据请求（遵循 useApi 零闪烁契约，使用 enabled + resetKey）
  const hostsQuery = useApi(() => listHosts(), [refreshToken, localRefresh], { resetKey: 'hosts' })
  useVisibilityPoll(() => {
    if (!hostsQuery.loading && !hostsQuery.circuitBroken && hostsQuery.retryingInSec === 0) hostsQuery.retry()
  }, 30_000, { enabled: activeTab === 'assets' })
  const credsQuery = useApi(() => listHostCredentials(), [refreshToken, localRefresh], { resetKey: 'creds' })
  const auditQuery = useApi(
    () => {
      const cleanActor = debouncedAuditActor.trim()
      return listHostAudit({
        keyword: debouncedAuditSearch.trim() || undefined,
        risk_level: auditFilters.risk === 'all' ? undefined : auditFilters.risk,
        actor: cleanActor && cleanActor !== 'all' ? cleanActor : undefined,
        source: auditFilters.source === 'all' ? undefined : auditFilters.source,
        session_id: debouncedAuditSession.trim() || undefined,
        host_id: auditFilters.host || undefined,
        page: 1,
        page_size: 100,
      })
    },
    [
      refreshToken,
      localRefresh,
      debouncedAuditSearch,
      auditFilters.risk,
      debouncedAuditActor,
      auditFilters.source,
      debouncedAuditSession,
      auditFilters.host,
    ],
    { enabled: activeTab === 'audit' || activeTab === 'assets', resetKey: 'host-audit' },
  )

  const allHosts = useMemo(() => hostsQuery.data?.items ?? [], [hostsQuery.data])
  const activeSessionsCount = hostsQuery.data?.active_sessions ?? 0
  const allCreds = useMemo(() => credsQuery.data?.items ?? [], [credsQuery.data])
  const allAudits = useMemo(() => auditQuery.data?.items ?? [], [auditQuery.data])

  // KPI 指标统计
  const kpiStats = useMemo(() => {
    const total = allHosts.length
    const k8sLinked = allHosts.filter((h) => Boolean(h.k8s_node_name)).length
    const online = allHosts.filter((h) => h.status === 'online').length
    const failed = allHosts.filter((h) => h.status === 'offline' || h.status === 'auth_failed').length
    const blockedCount = allAudits.filter(
      (a) => a.risk_level === 'high_risk_blocked' || a.risk_level === 'high_risk_confirmed',
    ).length
    return { total, k8sLinked, online, failed, blockedCount }
  }, [allAudits, allHosts])

  const connectHost = useCallback((host: HostAsset, openSftp?: boolean) => {
    connectSeqRef.current += 1
    setPendingConnectHost({ host, seq: connectSeqRef.current, openSftp })
    setActiveTab('terminal')
  }, [])

  const openHostForm = useCallback((host?: HostAsset, mode: HostModalMode = host ? 'edit' : 'create') => {
    setHostForm((f) => ({ open: true, mode, host, seq: f.seq + 1 }))
  }, [])
  const openCredForm = useCallback((cred?: HostCredential) => {
    setCredForm((f) => ({ open: true, cred: cred ?? null, seq: f.seq + 1 }))
  }, [])

  const hostsInitialLoading = hostsQuery.loading && !hostsQuery.data
  const credsInitialLoading = credsQuery.loading && !credsQuery.data
  const auditInitialLoading = auditQuery.loading && !auditQuery.data

  // 终端工作台处于激活态时，通知外层布局锁定视口高度并隐藏底部 60px 占位块，消除外层滚动条
  useEffect(() => {
    if (activeTab === 'terminal') {
      document.documentElement.setAttribute('data-terminal-workbench', 'true')
    } else {
      document.documentElement.removeAttribute('data-terminal-workbench')
    }
    return () => {
      document.documentElement.removeAttribute('data-terminal-workbench')
    }
  }, [activeTab])

  const tabSwitcher = (
    <SegmentedControl<HostViewTab>
      value={activeTab}
      onChange={(tab) => setActiveTab(tab)}
      options={[
        { value: 'assets', label: '主机资产', icon: <Monitor size={14} aria-hidden="true" />, badge: allHosts.length },
        {
          value: 'terminal',
          label: 'Web 终端工作台',
          icon: <SquareTerminal size={14} aria-hidden="true" />,
          badge: activeSessionsCount > 0 ? activeSessionsCount : undefined,
        },
        { value: 'credentials', label: '凭据库', icon: <KeyRound size={14} aria-hidden="true" />, badge: allCreds.length },
        { value: 'audit', label: '命令审计', icon: <ClipboardList size={14} aria-hidden="true" /> },
      ]}
    />
  )

  return (
    <div
      className="cds-page-enter"
      style={
        activeTab === 'terminal'
          ? { flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column' }
          : undefined
      }
    >
      <PageHeader
        title="主机管理"
        badge={
          <Badge size="sm">
            SSH 在线 <Mono>{kpiStats.online}/{kpiStats.total}</Mono> 台
          </Badge>
        }
        meta={activeTab === 'terminal' ? '选中即复制 · 右键即粘贴' : undefined}
        right={tabSwitcher}
      />

      {/* 顶部 4 张 KPI 态势卡（终端全幅工作台模式下收起以释放纵向空间） */}
      {activeTab !== 'terminal' && (
        <div
          style={{
            display: 'grid',
            gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))',
            gap: 12,
            marginBottom: 14,
          }}
        >
          <CdsKpiCard
            label="纳管主机资产"
            icon={<Monitor size={16} aria-hidden="true" />}
            accentColor="var(--cds-info)"
            value={<Mono>{kpiStats.total}</Mono>}
            sub={
              <span>
                K8s 集群节点 <Mono>{kpiStats.k8sLinked}</Mono> 台
              </span>
            }
            foot="支持物理机、虚拟机与 K8s 节点直连纳管"
          />
          <CdsKpiCard
            label="SSH 在线可达"
            icon={<Network size={16} aria-hidden="true" />}
            accentColor="var(--cds-success)"
            value={<Mono>{kpiStats.online}</Mono>}
            sub={
              kpiStats.failed > 0 ? (
                <span style={{ color: 'var(--cds-error)' }}>
                  离线/异常 <Mono>{kpiStats.failed}</Mono> 台
                </span>
              ) : (
                <span>全部已探测主机正常</span>
              )
            }
            foot="自动采集 OS、内核、CPU、内存与磁盘水位"
          />
          <CdsKpiCard
            label="加密托管凭据"
            icon={<KeyRound size={16} aria-hidden="true" />}
            accentColor="var(--cds-info)"
            value={<Mono>{allCreds.length}</Mono>}
            sub="AES-256-GCM 密文存储"
            foot="知微工作台免密调用 host_exec，全程零明文暴露"
          />
          <CdsKpiCard
            label="活跃终端 / 高危拦截"
            icon={<ShieldCheck size={16} aria-hidden="true" />}
            accentColor="var(--cds-warning)" valueColor={kpiStats.blockedCount > 0 ? 'var(--cds-warning)' : undefined}
            value={<Mono>{activeSessionsCount}</Mono>}
            sub={
              <span>
                累计拦截高危命令 <Mono>{kpiStats.blockedCount}</Mono> 次
              </span>
            }
            foot="实时命令行缓冲解析与高危操作二次确认"
          />
        </div>
      )}

      {/* Tab 1: 主机资产列表 */}
      {activeTab === 'assets' && (
        <HostAssetsTab
          hosts={allHosts}
          loading={hostsQuery.loading}
          initialLoading={hostsInitialLoading}
          error={hostsQuery.error}
          onRetry={() => hostsQuery.retry()}
          onRefresh={triggerRefresh}
          onConnect={connectHost}
          onDetail={setDetailHost}
          onOpenHostForm={openHostForm}
          onOpenImport={() => setImportOpen(true)}
        />
      )}

      {/* Tab 2: Web 终端工作台（常驻挂载，切换 Tab 不丢连接） */}
      <div
        style={{
          display: activeTab === 'terminal' ? 'flex' : 'none',
          flex: 1,
          minHeight: 0,
          flexDirection: 'column',
        }}
      >
        <HostTerminalWorkbench
          hosts={allHosts}
          pendingConnectHost={pendingConnectHost}
          visible={activeTab === 'terminal'}
        />
      </div>

      {/* Tab 3: 托管凭据库 */}
      {activeTab === 'credentials' && (
        <CredentialsTab
          creds={allCreds}
          loading={credsQuery.loading}
          initialLoading={credsInitialLoading}
          error={credsQuery.error}
          onRetry={() => credsQuery.retry()}
          onRefresh={triggerRefresh}
          onOpenCredForm={openCredForm}
        />
      )}

      {/* Tab 4: 主机命令与文件操作审计 */}
      {activeTab === 'audit' && (
        <AuditTab
          audits={allAudits}
          total={auditQuery.data?.total}
          hosts={allHosts}
          filters={auditFilters}
          onFiltersChange={patchAuditFilters}
          loading={auditQuery.loading}
          initialLoading={auditInitialLoading}
          error={auditQuery.error}
          onRetry={() => auditQuery.retry()}
        />
      )}

      {/* 新增 / 编辑 / 复制主机弹窗 */}
      <HostFormDialog
        key={`host-${hostForm.seq}`}
        open={hostForm.open}
        mode={hostForm.mode}
        host={hostForm.host}
        creds={allCreds}
        onClose={() => setHostForm((f) => ({ ...f, open: false }))}
        onChanged={triggerRefresh}
      />

      {/* 从 K8s 节点一键同步导入主机弹窗 */}
      <ImportK8sDialog open={importOpen} creds={allCreds} onClose={() => setImportOpen(false)} onChanged={triggerRefresh} />

      {/* 新增 / 编辑凭据弹窗 */}
      <CredentialDialog
        key={`cred-${credForm.seq}`}
        open={credForm.open}
        cred={credForm.cred}
        onClose={() => setCredForm((f) => ({ ...f, open: false }))}
        onChanged={triggerRefresh}
      />

      {/* 主机详情与系统指纹弹窗（使用 CdsMetaGrid 无框键值矩阵） */}
      <HostDetailDialog host={allHosts.find((host) => host.id === detailHost?.id) ?? null} onClose={() => setDetailHost(null)} onOpenTerminal={connectHost} />
    </div>
  )
}
