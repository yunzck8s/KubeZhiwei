// 审计日志 —— 双 Tab 审计中心：
// Tab 1「平台操作审计」（默认激活）：全平台人工写操作（POST/PUT/DELETE）及敏感读取（Pod 终端、Secret 明文）统一留痕
// Tab 2「AI 工具审计」：知微工作台工具调用的确认决策与执行记录
import { useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { ExternalLink, Search } from 'lucide-react'
import { useApi } from '../hooks/useApi'
import { useDebouncedValue } from '../hooks/useDebouncedValue'
import { fetchAuditLogs } from '../api/ai'
import type { AuditEntry } from '../api/ai'
import { fetchPlatformAuditLogs } from '../api/k8s'
import type { PlatformAuditEntry } from '../api/k8s'
import {
  AUDIT_SOURCE_OPTIONS,
  buildAuditCrossNavUrl,
  formatPlatformAuditActor,
  type AuditSourceFilter,
} from '../lib/auditAttribution'
import { ListCard } from '../components/list'
import { CdsButton, EmptyState, ErrorState, MiddleEllipsisMono, Mono, PageHeader, SegmentedControl } from '../components/ui'
import { TimelineBeam } from '../components/motion/TimelineBeam'
import { ListPager } from '../components/resource/resourceParts'
import { Badge } from '../components/ui/badge'
import { DataTable } from '../components/ui/data-table'
import type { DataColumn } from '../components/ui/data-table-model'
import { Input } from '../components/ui/input'
import { Select } from '../components/ui/select'
import { SimpleTooltip } from '../components/ui/tooltip'
import { Text } from '../components/ui/typography'
import { formatDateTime } from '../lib/format'

const KIND_OPTIONS = [
  { v: '', label: '全部' },
  { v: 'confirm', label: '确认决策' },
  { v: 'exec', label: '执行记录' },
]
const DECISION_OPTIONS = [
  { v: 'confirm', label: '全部决策' },
  { v: 'allow', label: '允许一次' },
  { v: 'allow_always', label: '总是允许' },
  { v: 'deny', label: '拒绝' },
  { v: 'timeout', label: '超时拒绝' },
]

const METHOD_OPTIONS = [
  { v: '', label: '全部' },
  { v: 'POST', label: 'POST' },
  { v: 'PUT', label: 'PUT' },
  { v: 'DELETE', label: 'DELETE' },
  { v: 'GET', label: '敏感读取' },
]

// Base UI 的 Select 把空字符串当「无值」显示成占位灰字，所以「全部」用哨兵值，接口参数仍是空（不传）
const ALL_KINDS = '__all__'
const RESOURCE_KIND_OPTIONS = [
  { value: ALL_KINDS, label: '全部资源类型' },
  { value: 'Pod', label: 'Pod' },
  { value: 'Deployment', label: 'Deployment' },
  { value: 'StatefulSet', label: 'StatefulSet' },
  { value: 'DaemonSet', label: 'DaemonSet' },
  { value: 'Service', label: 'Service' },
  { value: 'Ingress', label: 'Ingress' },
  { value: 'ConfigMap', label: 'ConfigMap' },
  { value: 'Secret', label: 'Secret' },
  { value: 'PVC', label: 'PVC' },
  { value: 'PV', label: 'PV' },
  { value: 'StorageClass', label: 'StorageClass' },
  { value: 'Node', label: 'Node' },
  { value: 'Namespace', label: 'Namespace' },
  { value: 'HelmRelease', label: 'HelmRelease' },
]

// antd Tag blue / orange / red / purple → info / warning / error / neutral（手册 §3.3）
const METHOD_TAG_TONE: Record<string, 'info' | 'warning' | 'error' | 'neutral'> = {
  POST: 'info',
  PUT: 'warning',
  DELETE: 'error',
  GET: 'neutral',
}

const FILTER_BAR_CLASS = 'flex flex-wrap items-center px-3.5 py-2.5'
const FILTER_BAR_STYLE = { borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }
const MONO_FAMILY = 'var(--font-anthropic-mono)'

function Seg<T extends string>({
  label,
  value,
  options,
  onChange,
}: {
  label: string
  value: T
  options: { v: T; label: string }[]
  onChange: (v: T) => void
}) {
  return (
    <div className="flex items-center gap-2">
      <Text type="secondary" size="footnote">
        {label}
      </Text>
      <SegmentedControl<T>
        value={value}
        options={options.map((o) => ({ value: o.v, label: o.label }))}
        onChange={(v) => onChange(v)}
      />
    </div>
  )
}

function FilterInput({ value, onChange, placeholder, widthClass }: { value: string; onChange: (v: string) => void; placeholder: string; widthClass: string }) {
  return (
    <Input
      allowClear
      prefix={<Search size={14} />}
      value={value}
      onChange={(e) => onChange(e.target.value)}
      onClear={() => onChange('')}
      placeholder={placeholder}
      aria-label={placeholder.replace(/…$/, '')}
      className={`shrink-0 ${widthClass}`}
    />
  )
}

function DecisionBadge({ entry }: { entry: AuditEntry }) {
  if (!entry.decision) return <Badge>执行</Badge>
  switch (entry.decision) {
    case 'allow':
      return <Badge tone="success">允许一次</Badge>
    case 'allow_always':
      return <Badge tone="info">总是允许</Badge>
    case 'deny':
      return <Badge tone="error">拒绝</Badge>
    case 'timeout':
      return <Badge tone="warning">超时拒绝</Badge>
    default:
      return <Badge>{entry.decision}</Badge>
  }
}

function ActorCell({
  e,
}: {
  e: { actor?: string; user_id?: string; actor_type?: string; via_agent?: boolean }
}) {
  const disp = formatPlatformAuditActor(e)
  const isMuted = disp.kind === 'unknown'
  const inner = (
    <span className="inline-flex max-w-full items-center gap-1">
      <span className={`truncate font-medium ${isMuted ? 'text-[var(--cds-text-muted)]' : 'text-[var(--cds-text-primary)]'}`}>
        {disp.kind === 'legacy_unattributed' ? (e.actor || 'anonymous') : disp.text}
      </span>
      {disp.badge && (
        <Badge size="sm" tone={disp.badgeTone ?? 'neutral'}>
          {disp.badge}
        </Badge>
      )}
    </span>
  )
  return disp.tooltip ? <SimpleTooltip title={disp.tooltip}>{inner}</SimpleTooltip> : inner
}

type PlatformRow = PlatformAuditEntry & { rowId: string }
type AiRow = AuditEntry & { rowId: string }

const aiRowKey = (e: AuditEntry) => `${e.ts}|${e.session_id}|${e.tool_name}|${e.decision ?? ''}`
const platformRowKey = (e: PlatformAuditEntry, idx?: number) => `${e.ts}|${e.method}|${e.path}|${e.name ?? ''}|${idx ?? 0}`

const platformColumns: DataColumn<PlatformRow>[] = [
  { key: 'ts', title: '时间', width: 160, render: (_, e) => formatDateTime(e.ts) },
  { key: 'actor', title: '操作人', width: 155, render: (_, e) => <ActorCell e={e} /> },
  {
    key: 'cluster',
    title: '集群',
    width: 80,
    render: (_, e) => (
      <span className={`block truncate ${e.cluster ? 'text-[var(--cds-text-secondary)]' : 'text-[var(--cds-text-muted)]'}`}>{e.cluster || '-'}</span>
    ),
  },
  {
    key: 'action',
    title: '动作摘要',
    minWidth: 170,
    render: (_, e) => (
      <span className="flex items-center gap-2">
        <Badge tone={METHOD_TAG_TONE[e.method] ?? 'neutral'} style={{ fontFamily: MONO_FAMILY }}>
          {e.method}
        </Badge>
        <span className="min-w-0 truncate font-semibold">{e.action}</span>
      </span>
    ),
  },
  {
    key: 'target',
    title: '目标资源',
    minWidth: 180,
    render: (_, e) => {
      const targetText = e.namespace && e.name ? `${e.namespace}/${e.name}` : e.name || e.namespace || '—'
      return (
        <span className="flex min-w-0 items-center gap-1.5">
          {e.kind && <Badge>{e.kind}</Badge>}
          <MiddleEllipsisMono text={targetText} style={{ fontWeight: 600 }} />
        </span>
      )
    },
  },
  {
    key: 'client_ip',
    title: '来源 IP',
    width: 120,
    render: (_, e) => <Mono style={{ color: 'var(--cds-text-tertiary)' }}>{e.client_ip || '—'}</Mono>,
  },
  {
    key: 'status',
    title: '状态码',
    width: 80,
    align: 'center',
    render: (_, e) => (
      <Badge tone={e.status >= 200 && e.status < 400 ? 'success' : 'error'}>
        <Mono>{e.status}</Mono>
      </Badge>
    ),
  },
  {
    key: 'duration_ms',
    title: '耗时',
    align: 'right',
    width: 80,
    render: (_, e) => (e.duration_ms != null ? <Mono>{e.duration_ms}ms</Mono> : '-'),
  },
]

const aiColumns: DataColumn<AiRow>[] = [
  { key: 'ts', title: '时间', width: 160, render: (_, e) => formatDateTime(e.ts) },
  { key: 'actor', title: '操作人', width: 155, render: (_, e) => <ActorCell e={e} /> },
  {
    key: 'session_id',
    title: '会话',
    width: 200,
    render: (_, e) => (
      <SimpleTooltip title={e.session_id || undefined}>
        <span className="block max-w-[180px]">
          <Mono className="block truncate" style={{ color: 'var(--cds-text-tertiary)' }}>
            {e.session_id || '-'}
          </Mono>
        </span>
      </SimpleTooltip>
    ),
  },
  { key: 'tool_name', title: '工具', width: 140, render: (_, e) => <Mono style={{ fontWeight: 600 }}>{e.tool_name}</Mono> },
  {
    key: 'decision',
    title: '类型 / 决策',
    minWidth: 220,
    render: (_, e) => (
      <>
        <DecisionBadge entry={e} />
        {e.reason && (
          <Text type="secondary" size="footnote" className="ml-2">
            {e.reason}
          </Text>
        )}
      </>
    ),
  },
  {
    key: 'duration_ms',
    title: '耗时',
    align: 'right',
    width: 100,
    render: (_, e) => (e.duration_ms != null ? <Mono>{e.duration_ms}ms</Mono> : '-'),
  },
]

export function AuditLog() {
  const [searchParams, setSearchParams] = useSearchParams()
  const rawTab = searchParams.get('tab')
  const [activeTab, setActiveTab] = useState<'platform' | 'ai'>(rawTab === 'ai' ? 'ai' : 'platform')
  const sharedSessionId = searchParams.get('session_id') ?? ''

  const switchTab = (next: 'platform' | 'ai', sessionIdOverride?: string) => {
    setActiveTab(next)
    const params = new URLSearchParams(searchParams)
    params.set('tab', next)
    if (sessionIdOverride !== undefined) {
      if (sessionIdOverride) params.set('session_id', sessionIdOverride)
      else params.delete('session_id')
    }
    setSearchParams(params, { replace: true })
  }

  return (
    <div className="cds-page-enter">
      <PageHeader
        title="审计日志"
        center={
          <SegmentedControl<'platform' | 'ai'>
            size="sm"
            value={activeTab}
            onChange={(k) => switchTab(k)}
            options={[
              { value: 'platform', label: '平台操作审计' },
              { value: 'ai', label: 'AI 工具审计' },
            ]}
          />
        }
      />
      {activeTab === 'platform' ? (
        <PlatformAuditPane
          initialSessionId={sharedSessionId}
          onJumpToAi={(sid) => switchTab('ai', sid)}
        />
      ) : (
        <AiAuditPane
          initialSessionId={sharedSessionId}
          onJumpToPlatform={(sid) => switchTab('platform', sid)}
        />
      )}
    </div>
  )
}

function PlatformAuditPane({
  initialSessionId,
  onJumpToAi,
}: {
  initialSessionId: string
  onJumpToAi: (sessionId: string) => void
}) {
  const navigate = useNavigate()
  const [method, setMethod] = useState('')
  const [resKind, setResKind] = useState('')
  const [source, setSource] = useState<AuditSourceFilter>('all')
  const [sessionID, setSessionID] = useState(initialSessionId)
  const [keyword, setKeyword] = useState('')
  const [actor, setActor] = useState('')
  const [clusterFilter, setClusterFilter] = useState('')
  const debouncedKw = useDebouncedValue(keyword)
  const debouncedActor = useDebouncedValue(actor)
  const debouncedCluster = useDebouncedValue(clusterFilter)
  const debouncedSession = useDebouncedValue(sessionID)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(15)
  const [viewMode, setViewMode] = useState<'table' | 'timeline'>('table')

  const [prevInitSid, setPrevInitSid] = useState(initialSessionId)
  if (prevInitSid !== initialSessionId) {
    setPrevInitSid(initialSessionId)
    setSessionID(initialSessionId)
  }

  const filterKey = `${method}/${resKind}/${source}/${debouncedKw}/${debouncedActor}/${debouncedCluster}/${debouncedSession}`
  const [prevFilterKey, setPrevFilterKey] = useState(filterKey)
  if (prevFilterKey !== filterKey) {
    setPrevFilterKey(filterKey)
    setPage(1)
  }

  const audit = useApi(
    () =>
      fetchPlatformAuditLogs({
        method: method || undefined,
        kind: resKind || undefined,
        source: source === 'all' ? undefined : source,
        session_id: debouncedSession || undefined,
        keyword: debouncedKw || undefined,
        actor: debouncedActor || undefined,
        cluster: debouncedCluster || undefined,
        page,
        page_size: pageSize,
      }),
    [method, resKind, source, debouncedSession, debouncedKw, debouncedActor, debouncedCluster, page, pageSize],
  )
  const items = audit.data?.items ?? []
  const total = audit.data?.total ?? 0
  const isInitialLoading = audit.loading && items.length === 0
  const rows: PlatformRow[] = items.map((e, i) => ({ ...e, rowId: platformRowKey(e, i) }))
  const hasFilter = Boolean(method || resKind || source !== 'all' || debouncedSession || debouncedKw || debouncedActor || debouncedCluster)
  const methodLabel = METHOD_OPTIONS.find((o) => o.v === method)?.label ?? method
  const kindLabel = RESOURCE_KIND_OPTIONS.find((o) => o.value === (resKind || ALL_KINDS))?.label ?? resKind

  return (
    <ListCard>
      <div className={`${FILTER_BAR_CLASS} gap-3`} style={FILTER_BAR_STYLE}>
        <Seg label="方法" value={method} options={METHOD_OPTIONS} onChange={setMethod} />
        <div className="w-[130px]">
          <Select<AuditSourceFilter>
            aria-label="来源筛选"
            value={source}
            onValueChange={(v) => v && setSource(v)}
            options={AUDIT_SOURCE_OPTIONS.map((o) => ({ value: o.value, label: o.label }))}
          />
        </div>
        <div className="w-[150px]">
          <Select aria-label="资源类型" value={resKind || ALL_KINDS} onValueChange={(v) => setResKind(!v || v === ALL_KINDS ? '' : v)} options={RESOURCE_KIND_OPTIONS} />
        </div>
        <FilterInput value={actor} onChange={setActor} placeholder="按操作人筛选…" widthClass="w-[150px]" />
        <FilterInput value={clusterFilter} onChange={setClusterFilter} placeholder="按集群筛选…" widthClass="w-[140px]" />
        <FilterInput value={sessionID} onChange={setSessionID} placeholder="按会话 ID…" widthClass="w-[160px]" />
        <FilterInput value={keyword} onChange={setKeyword} placeholder="搜索资源名 / 命名空间 / 路径 / IP…" widthClass="w-[220px]" />
        <div className="ml-auto">
          <SegmentedControl<'table' | 'timeline'>
            size="sm"
            aria-label="审计视图切换"
            value={viewMode}
            onChange={setViewMode}
            options={[
              { value: 'table', label: '表格' },
              { value: 'timeline', label: '时间轴' },
            ]}
          />
        </div>
      </div>

      {audit.error && !audit.data ? (
        <ErrorState message={audit.error} />
      ) : viewMode === 'timeline' && rows.length > 0 ? (
        <div className="p-4">
          <TimelineBeam
            compact
            items={rows.map((e) => ({
              id: e.rowId,
              tone: e.method === 'DELETE' ? 'error' : e.method === 'PUT' ? 'warning' : e.method === 'POST' ? 'info' : 'default',
              time: formatDateTime(e.ts),
              title: `${e.method} ${e.kind || e.path}${e.name ? ` · ${e.name}` : ''}`,
              description: `${e.actor}${e.via_agent ? ' (via AI)' : ''}${e.namespace ? ` · ${e.namespace}` : ''}${e.cluster ? ` · ${e.cluster}` : ''}`,
            }))}
          />
        </div>
      ) : (
        <DataTable<PlatformRow>
          rowKey="rowId"
          columns={platformColumns}
          data={rows}
          pagination={false}
          tableLayout="fixed"
          scroll={{ x: 1055 }}
          isInitialLoading={isInitialLoading}
          emptyText={
            hasFilter ? (
              <EmptyState
                variant="search"
                title="没有符合筛选条件的审计记录"
                hint={`方法 ${methodLabel} · 资源类型 ${kindLabel} · 操作人 ${debouncedActor || '全部'} · 集群 ${debouncedCluster || '全部'} · 关键词 ${debouncedKw || '无'}`}
                action={
                  <CdsButton
                    size="sm"
                    variant="secondary"
                    onClick={() => {
                      setMethod('')
                      setResKind('')
                      setSource('all')
                      setSessionID('')
                      setKeyword('')
                      setActor('')
                      setClusterFilter('')
                    }}
                  >
                    清除筛选
                  </CdsButton>
                }
              />
            ) : (
              <EmptyState variant="logs" title="暂无平台操作审计记录" hint="在控制台执行写操作（扩缩容、重启、删除、YAML 应用）或查看 Secret 明文后将自动记录" />
            )
          }
          expandable={
            isInitialLoading
              ? undefined
              : {
                  expandedRowRender: (e) => (
                    <div className="flex flex-wrap items-center gap-x-5 gap-y-2 text-footnote">
                      <span>
                        <Text type="secondary">请求路径：</Text>
                        <Mono>{e.method} {e.path}</Mono>
                      </span>
                      <span>
                        <Text type="secondary">操作主体：</Text>
                        <Mono>{e.actor}{e.actor_type ? ` (${e.actor_type})` : ''}</Mono>
                      </span>
                      {e.cluster && (
                        <span>
                          <Text type="secondary">集群：</Text>
                          <Mono>{e.cluster}</Mono>
                        </span>
                      )}
                      {(e.namespace || e.name) && (
                        <span>
                          <Text type="secondary">目标：</Text>
                          <Mono>{e.namespace && e.name ? `${e.namespace}/${e.name}` : e.name || e.namespace}</Mono>
                        </span>
                      )}
                      {e.tool_name && (
                        <span>
                          <Text type="secondary">工具名：</Text>
                          <Mono>{e.tool_name}</Mono>
                        </span>
                      )}
                      {e.turn_id && (
                        <span>
                          <Text type="secondary">Turn ID：</Text>
                          <Mono>{e.turn_id}</Mono>
                        </span>
                      )}
                      {e.tool_use_id && (
                        <span>
                          <Text type="secondary">Tool Use ID：</Text>
                          <Mono>{e.tool_use_id}</Mono>
                        </span>
                      )}
                      {e.session_id && (
                        <span className="inline-flex flex-wrap items-center gap-1.5">
                          <Text type="secondary">会话 ID：</Text>
                          <Mono>{e.session_id}</Mono>
                          <CdsButton
                            size="xxs"
                            variant="tinted"
                            icon={<ExternalLink size={11} aria-hidden="true" />}
                            onClick={() => onJumpToAi(e.session_id!)}
                          >
                            AI 工具审计
                          </CdsButton>
                          <CdsButton
                            size="xxs"
                            variant="secondary"
                            icon={<ExternalLink size={11} aria-hidden="true" />}
                            onClick={() => navigate(buildAuditCrossNavUrl('host', e.session_id!))}
                          >
                            主机审计
                          </CdsButton>
                        </span>
                      )}
                    </div>
                  ),
                }
          }
        />
      )}

      <ListPager page={page} pageSize={pageSize} total={total} onPage={setPage} onPageSize={setPageSize} />
    </ListCard>
  )
}

function AiAuditPane({
  initialSessionId,
  onJumpToPlatform,
}: {
  initialSessionId: string
  onJumpToPlatform: (sessionId: string) => void
}) {
  const navigate = useNavigate()
  const [kind, setKind] = useState('')
  const [decision, setDecision] = useState('confirm')
  const [source, setSource] = useState<AuditSourceFilter>('all')
  const [toolName, setToolName] = useState('')
  const [sessionID, setSessionID] = useState(initialSessionId)
  const [actor, setActor] = useState('')
  const debouncedTool = useDebouncedValue(toolName)
  const debouncedSession = useDebouncedValue(sessionID)
  const debouncedActor = useDebouncedValue(actor)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(15)
  const [viewMode, setViewMode] = useState<'table' | 'timeline'>('table')

  const [prevInitSid, setPrevInitSid] = useState(initialSessionId)
  if (prevInitSid !== initialSessionId) {
    setPrevInitSid(initialSessionId)
    setSessionID(initialSessionId)
  }

  const decisionParam = kind === 'confirm' ? decision : kind
  const filterKey = `${source}/${debouncedTool}/${debouncedSession}/${debouncedActor}/${decisionParam}`
  const [prevFilterKey, setPrevFilterKey] = useState(filterKey)
  if (prevFilterKey !== filterKey) {
    setPrevFilterKey(filterKey)
    setPage(1)
  }

  const audit = useApi(
    () =>
      fetchAuditLogs({
        source: source === 'all' ? undefined : source,
        tool_name: debouncedTool || undefined,
        session_id: debouncedSession || undefined,
        actor: debouncedActor || undefined,
        decision: decisionParam || undefined,
        page,
        page_size: pageSize,
      }),
    [source, debouncedTool, debouncedSession, debouncedActor, decisionParam, page, pageSize],
  )
  const items = audit.data?.items ?? []
  const total = audit.data?.total ?? 0
  const isInitialLoading = audit.loading && items.length === 0
  const rows: AiRow[] = items.map((e) => ({ ...e, rowId: aiRowKey(e) }))
  const hasFilter = Boolean(source !== 'all' || debouncedTool || debouncedSession || debouncedActor || decisionParam)
  const sourceLabel = AUDIT_SOURCE_OPTIONS.find((o) => o.value === source)?.label ?? source
  const decisionLabel =
    DECISION_OPTIONS.find((o) => o.v === decisionParam)?.label ??
    KIND_OPTIONS.find((o) => o.v === decisionParam)?.label ??
    (decisionParam || '全部')

  return (
    <ListCard>
      <div className={`${FILTER_BAR_CLASS} gap-[18px]`} style={FILTER_BAR_STYLE}>
        <Seg label="类型" value={kind} options={KIND_OPTIONS} onChange={setKind} />
        {kind === 'confirm' && <Seg label="决策" value={decision} options={DECISION_OPTIONS} onChange={setDecision} />}
        <div className="w-[130px]">
          <Select<AuditSourceFilter>
            aria-label="来源筛选"
            value={source}
            onValueChange={(v) => v && setSource(v)}
            options={AUDIT_SOURCE_OPTIONS.map((o) => ({ value: o.value, label: o.label }))}
          />
        </div>
        <FilterInput value={actor} onChange={setActor} placeholder="按操作人筛选…" widthClass="w-[170px]" />
        <FilterInput value={toolName} onChange={setToolName} placeholder="按工具名筛选，如 Bash…" widthClass="w-[200px]" />
        <FilterInput value={sessionID} onChange={setSessionID} placeholder="按会话 ID 筛选，如 s-xxx…" widthClass="w-[200px]" />
        <div className="ml-auto">
          <SegmentedControl<'table' | 'timeline'>
            size="sm"
            aria-label="AI 审计视图切换"
            value={viewMode}
            onChange={setViewMode}
            options={[
              { value: 'table', label: '表格' },
              { value: 'timeline', label: '时间轴' },
            ]}
          />
        </div>
      </div>

      {audit.error && !audit.data ? (
        <ErrorState message={audit.error} />
      ) : viewMode === 'timeline' && rows.length > 0 ? (
        <div className="p-4">
          <TimelineBeam
            compact
            items={rows.map((e) => ({
              id: e.rowId,
              tone: e.decision === 'deny' || e.decision === 'timeout' ? 'error' : e.decision === 'allow' || e.decision === 'allow_always' ? 'success' : 'info',
              time: formatDateTime(e.ts),
              title: `${e.tool_name || 'AI 工具'} · ${e.decision || '执行'}`,
              description: `${e.actor || '—'}${e.session_id ? ` · 会话 ${e.session_id}` : ''}`,
            }))}
          />
        </div>
      ) : (
        <DataTable<AiRow>
          rowKey="rowId"
          columns={aiColumns}
          data={rows}
          pagination={false}
          tableLayout="fixed"
          scroll={{ x: 1055 }}
          isInitialLoading={isInitialLoading}
          emptyText={
            hasFilter ? (
              <EmptyState
                variant="search"
                title="没有符合筛选条件的审计记录"
                hint={`来源 ${sourceLabel} · 工具 ${debouncedTool || '全部'} · 会话 ${debouncedSession || '全部'} · 操作人 ${debouncedActor || '全部'} · 决策 ${decisionLabel}`}
                action={
                  <CdsButton
                    size="sm"
                    variant="secondary"
                    onClick={() => {
                      setSource('all')
                      setToolName('')
                      setSessionID('')
                      setActor('')
                      setKind('')
                      setDecision('confirm')
                    }}
                  >
                    清除筛选
                  </CdsButton>
                }
              />
            ) : (
              <EmptyState variant="ai" title="暂无审计记录" hint="知微工作台执行工具调用或你确认工具操作后，记录会出现在这里" />
            )
          }
          expandable={
            isInitialLoading
              ? undefined
              : {
                  expandedRowRender: (e) => (
                    <div className="flex flex-col gap-2">
                      <div className="flex flex-wrap items-center gap-x-5 gap-y-2 text-footnote">
                        {e.cluster && (
                          <span>
                            <Text type="secondary">集群：</Text>
                            <Mono>{e.cluster}</Mono>
                          </span>
                        )}
                        {(e.target_kind || e.target_namespace || e.target_name) && (
                          <span>
                            <Text type="secondary">目标：</Text>
                            <Mono>
                              {[e.target_kind, e.target_namespace && e.target_name ? `${e.target_namespace}/${e.target_name}` : e.target_name || e.target_namespace]
                                .filter(Boolean)
                                .join(' · ')}
                            </Mono>
                          </span>
                        )}
                        {e.turn_id && (
                          <span>
                            <Text type="secondary">Turn ID：</Text>
                            <Mono>{e.turn_id}</Mono>
                          </span>
                        )}
                        {e.tool_use_id && (
                          <span>
                            <Text type="secondary">Tool Use ID：</Text>
                            <Mono>{e.tool_use_id}</Mono>
                          </span>
                        )}
                        {e.source_ip && (
                          <span>
                            <Text type="secondary">来源 IP：</Text>
                            <Mono>{e.source_ip}</Mono>
                          </span>
                        )}
                        {e.session_id && (
                          <span className="inline-flex flex-wrap items-center gap-1.5">
                            <CdsButton
                              size="xxs"
                              variant="tinted"
                              icon={<ExternalLink size={11} aria-hidden="true" />}
                              onClick={() => onJumpToPlatform(e.session_id)}
                            >
                              平台操作审计
                            </CdsButton>
                            <CdsButton
                              size="xxs"
                              variant="secondary"
                              icon={<ExternalLink size={11} aria-hidden="true" />}
                              onClick={() => navigate(buildAuditCrossNavUrl('host', e.session_id))}
                            >
                              主机审计
                            </CdsButton>
                          </span>
                        )}
                      </div>
                      <pre className="m-0 whitespace-pre-wrap break-all rounded-cds bg-[var(--cds-surface-3)] px-3.5 py-3 text-footnote leading-[1.6] text-[var(--cds-text-secondary)]" style={{ fontFamily: MONO_FAMILY }}>
                        {e.tool_input != null ? JSON.stringify(e.tool_input, null, 2) : '（无工具入参）'}
                      </pre>
                    </div>
                  ),
                }
          }
        />
      )}

      <ListPager page={page} pageSize={pageSize} total={total} onPage={setPage} onPageSize={setPageSize} />
    </ListCard>
  )
}
