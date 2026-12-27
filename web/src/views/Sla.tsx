import { useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { Bell, Clock, Crosshair, LayoutGrid, LineChart, Network, Settings, TrendingUp } from 'lucide-react'
import type { EChartsOption } from 'echarts'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { createManualRefreshTracker, toNoCacheOption, type ManualRefreshTracker } from '../lib/manualRefresh'
import {
  getMonitorAlertEval,
  getMonitorDomains,
  getMonitorDomainSummaries,
  getMonitorInterfaces,
  getMonitorOverview,
  getMonitorPaths,
  getMonitorServices,
  getMonitorSLASettings,
  getMonitorTop,
  getMonitorTrend,
} from '../api/monitor'
import type {
  DomainSummaryItem,
  InterfaceSLOItem,
  ServiceSLOItem,
  SLARulePosture,
  TimeRange,
  TrendPoint,
} from '../api/monitor'
import { Card, CdsButton, CdsKpiCard, CdsMetaGrid, Dot, EmptyState, ErrorState, Loading, Mono, PageHeader, ProgressBar, SegmentedControl, WriteOnly } from '../components/ui'
import { DirectionalTabPanel } from '../components/motion/DirectionAwareTabs'
import { Alert } from '../components/ui/alert'
import { Badge as Tag } from '../components/ui/badge'
import { Combobox } from '../components/ui/combobox'
import { ListCard, ResourceToolbar } from '../components/list'
import type { StatusPillItem } from '../components/list'
import { EChart } from '../components/EChart'
import { ALL_DOMAINS_KEY, parseSlaSearchParams } from '../lib/slaNav'
import type { SlaDimension } from '../lib/slaNav'
import { slaRuleEmptyDetail, slaRuleThresholdLabel } from '../lib/slaAlertPresentation'
import { DEFAULT_WS_PATHS } from '../lib/slaSettingsModel'
import { budgetColor, burnColor, fmtAvail, fmtLatencyAxisMs, fmtMs, fmtPct, fmtPointTime, fmtReq, QUANTILE_COLOR } from './sla/slaFormat'
import { EllipsisMono } from './sla/SlaParts'
import { SlaInterfaceDrawer } from './sla/SlaInterfaceDrawer'
import { SlaInterfaceTable, SlaServiceTable } from './sla/SlaTables'
import { SlaServiceDrawer } from './sla/SlaServiceDrawer'
import { SlaSettingsDrawer } from './sla/SlaSettingsDrawer'
import { SloConfigDialog } from './sla/SloConfigDialog'

const RANGES: TimeRange[] = ['1h', '6h', '24h', '7d', '30d']
const RANGE_SECONDS: Record<TimeRange, number> = { '1h': 3600, '6h': 21600, '24h': 86400, '7d': 604800, '30d': 2592000 }

type MetricTab = 'latency' | 'qps' | 'avail' | 'traffic'
const METRIC_TABS: { id: MetricTab; label: string }[] = [
  { id: 'latency', label: '延迟线 (Avg / P95 / P99)' },
  { id: 'qps', label: 'QPS 吞吐' },
  { id: 'avail', label: '请求成功率 vs SLO' },
  { id: 'traffic', label: '出入站流量' },
]

type EntranceFilter = 'all' | 'external' | 'internal'

// ===== 局部小组件 =====
function KpiCard({
  label,
  icon,
  iconColor,
  value,
  valueColor,
  sub,
  foot,
}: {
  label: string
  icon: React.ReactNode
  iconColor: string
  value: React.ReactNode
  valueColor?: string
  sub?: React.ReactNode
  foot?: React.ReactNode
}) {
  return (
    <CdsKpiCard
      label={label}
      icon={icon}
      accentColor={iconColor}
      value={value}
      valueColor={valueColor}
      sub={sub}
      foot={foot}
      loading={value === '…'}
    />
  )
}

function CompareFoot({
  momDiff,
  momText,
  yoyDiff,
  yoyText,
  goodWhenDown,
}: {
  momDiff: number
  momText: string
  yoyDiff?: number
  yoyText?: string
  goodWhenDown?: boolean
}) {
  const renderPart = (diff: number, text: string, tag: string) => {
    const up = diff >= 0
    const good = goodWhenDown ? !up : up
    return (
      <span className="tabular-nums" style={{ color: good ? 'var(--cds-success)' : 'var(--cds-error)' }}>
        {up ? '▲ +' : '▼ '}
        {text} {tag}
      </span>
    )
  }
  return (
    <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
      {renderPart(momDiff, momText, '环比')}
      {yoyDiff !== undefined && yoyText !== undefined && (
        <>
          <span style={{ color: 'var(--cds-text-muted)' }}>·</span>
          {renderPart(yoyDiff, yoyText, '同比')}
        </>
      )}
    </span>
  )
}

function RankBar({
  rank,
  path,
  pct,
  color,
  value,
  valueWidth = 74,
}: {
  rank: number
  path: string
  pct: number
  color: string
  value: string
  valueWidth?: number
}) {
  return (
    <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
      <span className="tabular-nums" style={{ width: 18, flex: 'none', fontSize: 12, fontWeight: 600, color: 'var(--cds-text-tertiary)', textAlign: 'center' }}>
        {rank}
      </span>
      <Mono
        title={path}
        style={{
          flex: '1 1 0',
          minWidth: 0,
          fontSize: 12,
          fontWeight: 500,
          lineHeight: 1.4,
          whiteSpace: 'normal',
          overflowWrap: 'anywhere',
          wordBreak: 'break-all',
        }}
      >
        {path}
      </Mono>
      <ProgressBar pct={pct} color={color} height={8} />
      <Mono style={{ width: valueWidth, textAlign: 'right', fontSize: 12, fontWeight: 600, color }}>{value}</Mono>
    </div>
  )
}

// ===== 主页面 =====
export function Sla() {
  const { refreshToken } = useApp()
  const [searchParams] = useSearchParams()
  const initialNav = parseSlaSearchParams(searchParams)
  const [range, setRange] = useState<TimeRange>('24h')
  const [slaDimension, setSlaDimension] = useState<SlaDimension>(initialNav.slaDimension)
  const [selectedDomain, setSelectedDomain] = useState<string>(initialNav.selectedDomain)
  const [path, setPath] = useState<string>(initialNav.path)
  const [entranceFilter, setEntranceFilter] = useState<EntranceFilter>('all')
  const [metricTab, setMetricTab] = useState<MetricTab>('latency')
  const [selectedIface, setSelectedIface] = useState<InterfaceSLOItem | null>(null)
  const [selectedService, setSelectedService] = useState<ServiceSLOItem | null>(null)
  const [pendingAutoService, setPendingAutoService] = useState<string | null>(
    initialNav.targetService || null,
  )
  const [pendingAutoPath, setPendingAutoPath] = useState<string | null>(
    initialNav.path || null,
  )
  const [sloModalOpen, setSloModalOpen] = useState(false)
  const [slaSettingsOpen, setSlaSettingsOpen] = useState(false)
  const [localRefresh, setLocalRefresh] = useState(0)
  const [prevRefreshToken, setPrevRefreshToken] = useState(refreshToken)
  if (prevRefreshToken !== refreshToken) {
    setPrevRefreshToken(refreshToken)
    setLocalRefresh((v) => v + 1)
  }
  const refreshTrackerRef = useRef<ManualRefreshTracker | null>(null)
  const consumeNoCache = (key: string) => {
    if (!refreshTrackerRef.current) refreshTrackerRef.current = createManualRefreshTracker()
    return toNoCacheOption(refreshTrackerRef.current.consume(key, localRefresh))
  }

  // 工具栏筛选状态（渲染期同步随 URL 查询串、维度、域名或精确路径切换对齐，杜绝闪烁与筛选残留）
  const [tableSearch, setTableSearch] = useState<string>(initialNav.tableSearch)
  const [tableStatus, setTableStatus] = useState('all')
  const searchKey = searchParams.toString()
  const [prevSearchKey, setPrevSearchKey] = useState(searchKey)
  const filterEnvKey = `${selectedDomain}|${slaDimension}|${path}`
  const [prevFilterEnvKey, setPrevFilterEnvKey] = useState(filterEnvKey)
  if (prevSearchKey !== searchKey) {
    const nextNav = parseSlaSearchParams(searchParams)
    setPrevSearchKey(searchKey)
    setSlaDimension(nextNav.slaDimension)
    setSelectedDomain(nextNav.selectedDomain)
    setPath(nextNav.path)
    setTableSearch(nextNav.tableSearch)
    setTableStatus('all')
    setPrevFilterEnvKey(`${nextNav.selectedDomain}|${nextNav.slaDimension}|${nextNav.path}`)
    setSelectedIface(null)
    setSelectedService(null)
    setPendingAutoService(nextNav.targetService || null)
    setPendingAutoPath(nextNav.path || null)
  } else if (prevFilterEnvKey !== filterEnvKey) {
    setPrevFilterEnvKey(filterEnvKey)
    setTableSearch(slaDimension === 'interface' ? path : '')
    setTableStatus('all')
    setPendingAutoService(null)
    setPendingAutoPath(null)
  }

  const domains = useApi(() => getMonitorDomains(consumeNoCache('domains')), [refreshToken, localRefresh])
  const domainSummaries = useApi(() => getMonitorDomainSummaries(range, consumeNoCache('domainSummaries')), [range, refreshToken, localRefresh])
  const slaSettings = useApi(() => getMonitorSLASettings(), [refreshToken, localRefresh])

  // 默认及选择 ALL_DOMAINS_KEY 时均表示跨全部入口汇总（传给后端的 domain 为 ''，消除空域名列表死锁与首屏瀑布等待）
  const isAllDomains = selectedDomain === ALL_DOMAINS_KEY
  const rawDomain = isAllDomains ? '' : selectedDomain
  const hasDomainReady = true

  const paths = useApi(() => getMonitorPaths(rawDomain, consumeNoCache('paths')), [rawDomain, refreshToken, localRefresh], {
    enabled: hasDomainReady,
    resetKey: selectedDomain,
  })
  const overview = useApi(
    () => getMonitorOverview(rawDomain, path, range, undefined, consumeNoCache('overview')),
    [rawDomain, path, range, refreshToken, localRefresh],
    { enabled: hasDomainReady, resetKey: `${selectedDomain}|${path}` },
  )
  const trend = useApi(
    () => getMonitorTrend(rawDomain, path, range, undefined, consumeNoCache('trend')),
    [rawDomain, path, range, refreshToken, localRefresh],
    { enabled: hasDomainReady, resetKey: `${selectedDomain}|${path}` },
  )
  const top = useApi(
    () => getMonitorTop(rawDomain, path, range, consumeNoCache('top')),
    [rawDomain, path, range, refreshToken, localRefresh],
    { enabled: hasDomainReady, resetKey: `${selectedDomain}|${path}` },
  )
  const interfaces = useApi(
    () => getMonitorInterfaces(rawDomain, range, undefined, path || undefined, consumeNoCache('interfaces')),
    [rawDomain, path, range, refreshToken, localRefresh],
    { enabled: hasDomainReady, resetKey: `${selectedDomain}|${path}` },
  )
  const services = useApi(
    () => getMonitorServices(rawDomain, range, consumeNoCache('services')),
    [rawDomain, range, refreshToken, localRefresh],
    { enabled: hasDomainReady, resetKey: selectedDomain },
  )
  const alertEval = useApi(
    () => getMonitorAlertEval(rawDomain, consumeNoCache('alertEval')),
    [rawDomain, refreshToken, localRefresh],
    { enabled: hasDomainReady, resetKey: selectedDomain },
  )
  useEffect(() => {
    if (!refreshTrackerRef.current) refreshTrackerRef.current = createManualRefreshTracker()
    refreshTrackerRef.current.acknowledge(localRefresh)
  }, [localRefresh])

  if (pendingAutoService && services.data && !services.loading) {
    const exact = services.data.find((s) => s.service === pendingAutoService) ?? null
    if (exact) {
      setPendingAutoService(null)
      setSelectedService(exact)
    }
  }

  if (pendingAutoPath && interfaces.data && !interfaces.loading) {
    const matched =
      interfaces.data.find((i) => i.path === pendingAutoPath && (!rawDomain || i.domain === rawDomain) && i.breach) ??
      interfaces.data.find((i) => i.path === pendingAutoPath && (!rawDomain || i.domain === rawDomain)) ??
      null
    if (matched) {
      setPendingAutoPath(null)
      setSelectedIface(matched)
    }
  }

  const ov = overview.data
  // 省略号只表示仍在加载；失败或空窗口用破折号，避免把错误读成加载中。
  const ovPlaceholder = overview.loading && !overview.error ? '…' : '—'
  const pts: TrendPoint[] = trend.data ?? []
  const ifaces = useMemo(() => interfaces.data ?? [], [interfaces.data])
  const svcs = useMemo(() => services.data ?? [], [services.data])

  const ifaceBreachCount = ifaces.filter((i) => i.breach).length
  const ifaceLowBudgetCount = ifaces.filter((i) => !i.breach && i.error_budget_remaining < 0.3).length
  const ifaceHealthyCount = ifaces.filter((i) => !i.breach && i.error_budget_remaining >= 0.3).length

  const svcBreachCount = svcs.filter((s) => s.breach).length
  const svcLowBudgetCount = svcs.filter((s) => !s.breach && s.error_budget_remaining < 0.3).length
  const svcHealthyCount = svcs.filter((s) => !s.breach && s.error_budget_remaining >= 0.3).length

  const activeBreachCount = slaDimension === 'service' ? svcBreachCount : ifaceBreachCount

  // 从 domainSummaries 或 interfaces 获取当前域名的 SLO 目标
  const currentDomainSummary = useMemo(
    () => (domainSummaries.data ?? []).find((d) => d.domain === rawDomain),
    [domainSummaries.data, rawDomain],
  )
  const slo = currentDomainSummary?.slo ?? ifaces[0]?.slo ?? svcs[0]?.slo ?? null
  const qps = ov ? ov.total_requests / RANGE_SECONDS[range] : 0
  const availBreach = ov != null && slo != null && (ov.availability < slo || ov.error_budget_remaining < 0)

  // 按入口类型过滤顶部域名健康矩阵
  const filteredDomainCards = useMemo(() => {
    const list = domainSummaries.data ?? []
    if (entranceFilter === 'all') return list
    return list.filter((d) => d.entrance === entranceFilter)
  }, [domainSummaries.data, entranceFilter])

  // 工具栏状态胶囊（随 服务级别 / 接口级别 动态对齐）
  const statusPills: StatusPillItem[] = useMemo(() => {
    if (slaDimension === 'service') {
      return [
        { key: 'all', label: '全部服务', count: svcs.length },
        { key: 'breach', label: '违约服务', count: svcBreachCount, tone: 'err' },
        { key: 'warning', label: '预算告急 (<30%)', count: svcLowBudgetCount, tone: 'warn' },
        { key: 'healthy', label: '达标健康', count: svcHealthyCount, tone: 'ok' },
      ]
    }
    return [
      { key: 'all', label: '全部接口', count: ifaces.length },
      { key: 'breach', label: '违约破线', count: ifaceBreachCount, tone: 'err' },
      { key: 'warning', label: '预算告急 (<30%)', count: ifaceLowBudgetCount, tone: 'warn' },
      { key: 'healthy', label: '达标健康', count: ifaceHealthyCount, tone: 'ok' },
    ]
  }, [
    slaDimension,
    svcs.length,
    svcBreachCount,
    svcLowBudgetCount,
    svcHealthyCount,
    ifaces.length,
    ifaceBreachCount,
    ifaceLowBudgetCount,
    ifaceHealthyCount,
  ])

  const filteredIfaces = useMemo(() => {
    const q = tableSearch.trim().toLowerCase()
    return ifaces.filter((item) => {
      if (tableStatus === 'breach' && !item.breach) return false
      if (tableStatus === 'warning' && (item.breach || item.error_budget_remaining >= 0.3)) return false
      if (tableStatus === 'healthy' && (item.breach || item.error_budget_remaining < 0.3)) return false
      if (
        q &&
        !item.path.toLowerCase().includes(q) &&
        !item.domain.toLowerCase().includes(q) &&
        !(item.service ?? '').toLowerCase().includes(q)
      ) {
        return false
      }
      return true
    })
  }, [ifaces, tableStatus, tableSearch])

  const filteredServices = useMemo(() => {
    const q = tableSearch.trim().toLowerCase()
    return svcs.filter((item) => {
      if (tableStatus === 'breach' && !item.breach) return false
      if (tableStatus === 'warning' && (item.breach || item.error_budget_remaining >= 0.3)) return false
      if (tableStatus === 'healthy' && (item.breach || item.error_budget_remaining < 0.3)) return false
      if (
        q &&
        !item.service.toLowerCase().includes(q) &&
        !(item.deployment ?? '').toLowerCase().includes(q) &&
        !item.entrances.some((e) => e.toLowerCase().includes(q))
      ) {
        return false
      }
      return true
    })
  }, [svcs, tableStatus, tableSearch])

  // 取当前命中的最高优 SLA 告警规则用于横幅提示
  const prioOrder = (p: string) => (p === 'P1' ? 0 : p === 'P2' ? 1 : 2)
  const triggeredRules = (alertEval.data?.rules ?? []).filter((r) => r.enabled !== false && r.triggered_count > 0)
  const worstRule = triggeredRules.reduce<SLARulePosture | null>((acc, r) => {
    if (!acc) return r
    return prioOrder(r.priority) < prioOrder(acc.priority) ? r : acc
  }, null)

  // 趋势图序列与图例（latency tab 含 平均延迟 / P50 / P95 / P99）
  const chartLabels = pts.map((p) => fmtPointTime(p.timestamp, range))
  let trendSeries: { name: string; data: number[]; color: string }[]
  let chartLegend: { label: string; color: string }[]
  let chartFormatY: (v: number) => string
  let chartMin: number | undefined
  let chartMax: number | undefined
  let chartTarget: number | undefined
  if (metricTab === 'qps') {
    trendSeries = [{ name: 'QPS', data: pts.map((p) => p.qps), color: '#2dd4bf' }]
    chartLegend = [{ label: 'QPS', color: '#2dd4bf' }]
    chartFormatY = (v) => `${v < 10 ? v.toFixed(2) : Math.round(v)} QPS`
  } else if (metricTab === 'avail') {
    const availPts = pts.map((p) => p.availability * 100)
    const lows = slo != null ? [...availPts, slo * 100] : availPts
    trendSeries = [{ name: '请求成功率', data: availPts, color: '#3fb950' }]
    chartLegend = [{ label: '请求成功率 (2xx/3xx)', color: '#3fb950' }]
    chartFormatY = (v) => `${v.toFixed(3)}%`
    if (slo != null) {
      chartTarget = slo * 100
      chartLegend.push({ label: 'SLO 目标', color: '#f87171' })
    }
    chartMin = lows.length ? Math.min(...lows) - 0.05 : 99
    chartMax = 100.01
  } else if (metricTab === 'traffic') {
    trendSeries = [
      { name: '入站', data: pts.map((p) => p.ingress_mb), color: '#38bdf8' },
      { name: '出站', data: pts.map((p) => p.egress_mb), color: '#a78bfa' },
    ]
    chartLegend = [
      { label: '入站 MB', color: '#38bdf8' },
      { label: '出站 MB', color: '#a78bfa' },
    ]
    chartFormatY = (v) => (v >= 1024 ? `${(v / 1024).toFixed(2)} GB` : `${v.toFixed(1)} MB`)
  } else {
    trendSeries = [
      { name: 'P99 线', data: pts.map((p) => p.p99 * 1000), color: QUANTILE_COLOR.p99 },
      { name: 'P95 线', data: pts.map((p) => p.p95 * 1000), color: QUANTILE_COLOR.p95 },
      { name: '平均延迟', data: pts.map((p) => (p.avg ?? p.p50) * 1000), color: QUANTILE_COLOR.avg },
      { name: 'P50', data: pts.map((p) => p.p50 * 1000), color: QUANTILE_COLOR.p50 },
    ]
    chartLegend = [
      { label: 'P99 线', color: QUANTILE_COLOR.p99 },
      { label: 'P95 线', color: QUANTILE_COLOR.p95 },
      { label: '平均延迟', color: QUANTILE_COLOR.avg },
      { label: 'P50', color: QUANTILE_COLOR.p50 },
    ]
    chartFormatY = fmtLatencyAxisMs
  }

  const trendOption: EChartsOption = {
    grid: { left: 8, right: 16, top: 16, bottom: 8, containLabel: true },
    tooltip: { trigger: 'axis', valueFormatter: (v) => (v == null || !Number.isFinite(Number(v)) ? '—' : chartFormatY(Number(v))) },
    xAxis: { type: 'category', data: chartLabels },
    yAxis: { type: 'value', min: chartMin, max: chartMax, axisLabel: { formatter: (v: number) => chartFormatY(v) } },
    series: trendSeries.map((s, i) => ({
      name: s.name, type: 'line' as const, smooth: false, showSymbol: false, data: s.data,
      lineStyle: { color: s.color, width: 2 }, itemStyle: { color: s.color },
      areaStyle: metricTab === 'latency' ? (s.name === 'P95 线' ? { color: s.color, opacity: 0.14 } : undefined) : i === 0 ? { color: s.color, opacity: 0.15 } : undefined,
      markLine: i === 0 && chartTarget != null ? {
        silent: true, symbol: 'none', lineStyle: { color: '#f87171', type: 'dashed' as const }, data: [{ yAxis: chartTarget }],
        label: { show: true, position: 'insideEndTop', formatter: `SLO ${Number(chartTarget.toFixed(3))}%`, fontSize: 11, color: '#f87171' },
      } : undefined,
    })),
  }

  const waitingDomain = domains.loading && !hasDomainReady
  const activeDatasetReady =
    hasDomainReady &&
    !waitingDomain &&
    (slaDimension === 'service' ? !services.loading && !services.error : !interfaces.loading && !interfaces.error)

  const pathLabel = path || '全部接口'
  const domainDisplayLabel = isAllDomains ? '全部入口汇总' : rawDomain || '…'
  const allDomains = useMemo(() => domains.data ?? [], [domains.data])
  const domainOptions = useMemo(() => {
    const opts = [
      { value: ALL_DOMAINS_KEY, label: '🌐 全部入口汇总 (All Entrances)' },
      ...allDomains.map((d) => ({ value: d, label: d })),
    ]
    if (rawDomain && !allDomains.includes(rawDomain)) {
      opts.push({ value: rawDomain, label: rawDomain })
    }
    return opts
  }, [allDomains, rawDomain])
  const pathOptions = useMemo(() => {
    const list = paths.data ?? []
    const opts = [{ value: '', label: '全部接口' }, ...list.map((p) => ({ value: p, label: p }))]
    if (path && !list.includes(path)) {
      opts.push({ value: path, label: path })
    }
    return opts
  }, [paths.data, path])

  const isIfaceInitialLoading = (waitingDomain || interfaces.loading) && !interfaces.data
  const isSvcInitialLoading = (waitingDomain || services.loading) && !services.data
  const wsIgnored = slaSettings.data?.ignore_websocket ?? true
  const wsRuleCount = slaSettings.data?.websocket_paths?.length ?? DEFAULT_WS_PATHS.length
  const ignoredPathCount = slaSettings.data?.ignored_paths?.length ?? 0

  return (
    <div className="cds-page-enter">
      <PageHeader
        title="SLA / SLO"
        badge={
          activeDatasetReady ? (
            <Tag tone={activeBreachCount === 0 ? 'success' : 'error'} icon={<Dot color={activeBreachCount === 0 ? 'var(--cds-success)' : 'var(--cds-error)'} pulse />}>
              {activeBreachCount === 0
                ? '全部达标 · 良好'
                : `${activeBreachCount} 个${slaDimension === 'service' ? '服务' : '接口'}违约`}
            </Tag>
          ) : undefined
        }
        meta={
          <>
            <span>{domainDisplayLabel} · {pathLabel}</span>
            {slo != null && <span className="tabular-nums">· SLO {(slo * 100).toFixed(2)}%</span>}
            <span>· <Mono>2xx+3xx</Mono></span>
            {wsIgnored && <span className="tabular-nums">· 忽略 WS ({wsRuleCount})</span>}
            {ignoredPathCount > 0 && <span className="tabular-nums">· 忽略路径 ({ignoredPathCount})</span>}
          </>
        }
        right={
          <div className="flex flex-wrap items-center gap-2.5">
            <WriteOnly>
              <CdsButton icon={<Bell size="1em" />} onClick={() => setSlaSettingsOpen(true)}>
                告警与过滤配置
              </CdsButton>
            </WriteOnly>
            <WriteOnly>
              <CdsButton icon={<Settings size="1em" />} onClick={() => setSloModalOpen(true)}>
                SLO 目标设置
              </CdsButton>
            </WriteOnly>
            <SegmentedControl<TimeRange> options={RANGES.map((r) => ({ value: r, label: r }))} value={range} onChange={(r) => setRange(r)} />
          </div>
        }
      />

      {/* ===== 1. 顶部多域名 / 内外网入口 SLO 健康矩阵条 ===== */}
      <Card pad="12px 16px" style={{ marginBottom: 16 }}>
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 12,
            flexWrap: 'wrap',
            marginBottom: 10,
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
            <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-secondary)' }}>入口域名健康总览</span>
            <SegmentedControl<EntranceFilter>
              size="sm"
              value={entranceFilter}
              onChange={(v) => setEntranceFilter(v)}
              options={[
                { value: 'all', label: '全部入口' },
                { value: 'external', label: '外网域名' },
                { value: 'internal', label: '内网 IP' },
              ]}
            />
          </div>

          {/* 域名下拉与接口精确选择器 */}
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
            <div style={{ width: 260 }}>
              <Combobox
                aria-label="入口域名"
                placeholder="选择域名或汇总"
                loading={domains.loading}
                value={isAllDomains ? ALL_DOMAINS_KEY : rawDomain || null}
                options={domainOptions}
                onValueChange={(d) => {
                  if (d == null) return
                  setSelectedDomain(String(d))
                  setPath('')
                }}
              />
            </div>
            <div style={{ width: 240 }}>
              <Combobox
                aria-label="接口路径"
                loading={paths.loading}
                value={path}
                options={pathOptions}
                onValueChange={(p) => {
                  if (p != null) setPath(String(p))
                }}
              />
            </div>
          </div>
        </div>

        {/* 域名卡片横向矩阵 */}
        <div
          style={{
            display: 'grid',
            gridTemplateColumns: 'repeat(auto-fill, minmax(220px, 1fr))',
            gap: 10,
          }}
        >
          {/* 全部入口汇总卡 */}
          <div
            onClick={() => {
              setSelectedDomain(ALL_DOMAINS_KEY)
              setPath('')
            }}
            style={{
              background: isAllDomains ? 'var(--cds-tint-interact)' : 'var(--cds-surface-3)',
              boxShadow: isAllDomains ? 'inset 0 0 0 1px var(--cds-interact)' : 'none',
              borderRadius: 8,
              padding: '10px 12px',
              cursor: 'pointer',
              transition: 'all 140ms var(--cds-ease-swift)',
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 6 }}>
              <Mono style={{ fontSize: 12, fontWeight: 600, color: isAllDomains ? 'var(--cds-interact-text)' : 'var(--cds-text-primary)' }}>
                全部入口汇总
              </Mono>
              <Tag size="sm">全局</Tag>
            </div>
            <div className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 6 }}>
              {domainSummaries.error && !domainSummaries.data
                ? '入口健康数据不可用'
                : `共 ${(domainSummaries.data ?? []).length} 个活跃入口 · 跨入口服务与接口聚合`}
            </div>
          </div>

          {filteredDomainCards.map((d: DomainSummaryItem) => {
            const activeDom = !isAllDomains && rawDomain === d.domain
            const domBreach = d.breach_count > 0 || d.availability < d.slo || d.error_budget_remaining < 0
            return (
              <div
                key={d.domain}
                onClick={() => {
                  setSelectedDomain(d.domain)
                  setPath('')
                }}
                style={{
                  background: activeDom ? 'var(--cds-tint-interact)' : 'var(--cds-surface-3)',
                  boxShadow: activeDom ? 'inset 0 0 0 1px var(--cds-interact)' : 'none',
                  borderLeft: `3px solid ${domBreach ? 'var(--cds-error)' : d.error_budget_remaining < 0.3 ? 'var(--cds-warning)' : 'var(--cds-success)'}`,
                  borderRadius: 8,
                  padding: '10px 12px',
                  cursor: 'pointer',
                  transition: 'all 140ms var(--cds-ease-swift)',
                }}
              >
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 6 }}>
                  <Mono
                    title={d.domain}
                    style={{
                      fontSize: 12,
                      fontWeight: 600,
                      color: activeDom ? 'var(--cds-interact-text)' : 'var(--cds-text-primary)',
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                      whiteSpace: 'nowrap',
                    }}
                  >
                    {d.domain}
                  </Mono>
                  <div style={{ display: 'inline-flex', alignItems: 'center', gap: 4, flexShrink: 0 }}>
                    {d.breach_count > 0 && (
                      <span
                        className="tabular-nums"
                        style={{
                          fontSize: 11,
                          fontWeight: 600,
                          padding: '0 5px',
                          borderRadius: 4,
                          background: 'var(--cds-tint-error)',
                          color: 'var(--cds-error)',
                        }}
                      >
                        {d.breach_count} 违约
                      </span>
                    )}
                    <span
                      style={{
                        fontSize: 11,
                        padding: '0 5px',
                        borderRadius: 4,
                        background: 'var(--cds-surface-2)',
                        color: 'var(--cds-text-tertiary)',
                      }}
                    >
                      {d.entrance === 'internal' ? '内网' : '外网'}
                    </span>
                  </div>
                </div>
                <div
                  className="tabular-nums"
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    fontSize: 11,
                    marginTop: 6,
                  }}
                >
                  <span style={{ fontWeight: 600, color: domBreach ? 'var(--cds-error)' : 'var(--cds-success)' }}>
                    {(d.availability * 100).toFixed(2)}%
                    <span style={{ color: 'var(--cds-text-muted)', fontWeight: 400 }}> / {(d.slo * 100).toFixed(2)}%</span>
                  </span>
                  <span style={{ color: 'var(--cds-text-tertiary)' }}>
                    预算 {(d.error_budget_remaining * 100).toFixed(0)}% · {Math.round(d.latency_p95 * 1000)}ms
                  </span>
                </div>
              </div>
            )
          })}
        </div>
      </Card>

      {overview.error && (
        <Card style={{ marginBottom: 16 }}>
          <ErrorState message={overview.error} />
        </Card>
      )}

      {/* ===== 2. 核心 KPI 行（请求成功率 2xx/3xx + 预算剩余 + P95/P99/平均延迟 + QPS） ===== */}
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(4,1fr)', gap: 16, marginBottom: 16 }}>
        <KpiCard
          label="请求成功率 (2xx / 3xx)"
          icon={<Crosshair size="1em" />}
          iconColor="var(--cds-interact)"
          value={ov ? fmtAvail(ov.availability) : ovPlaceholder}
          valueColor={ov && availBreach ? 'var(--cds-error)' : undefined}
          sub={
            ov
              ? `错误率 ${fmtPct(ov.error_rate ?? Math.max(0, 1 - ov.availability), 3)}${slo != null ? ` · SLO ${(slo * 100).toFixed(2)}%` : ''}`
              : '2xx 与标准 3xx 计为成功请求'
          }
          foot={
            ov ? (
              <CompareFoot
                momDiff={ov.availability_mom_diff}
                momText={`${Math.abs(ov.availability_mom_diff * 100).toFixed(3)}%`}
                yoyDiff={ov.availability_yoy_diff}
                yoyText={`${Math.abs(ov.availability_yoy_diff * 100).toFixed(3)}%`}
              />
            ) : undefined
          }
        />
        <KpiCard
          label="30d 错误预算剩余"
          icon={<LineChart size="1em" />}
          iconColor="var(--cds-series-purple)"
          value={ov ? `${(ov.error_budget_remaining * 100).toFixed(1)}%` : ovPlaceholder}
          valueColor={ov ? (ov.error_budget_remaining < 0 ? 'var(--cds-error)' : ov.error_budget_remaining < 0.3 ? 'var(--cds-warning)' : undefined) : undefined}
          sub={
            ov
              ? `已消耗 ${fmtReq(ov.budget_consumed_errors ?? 0)} / 允许 ${fmtReq(ov.budget_allowed_errors ?? 0)} 次`
              : '30 天滚动预算窗口'
          }
          foot={
            ov ? (
              <span className="tabular-nums" style={{ color: burnColor(ov.burn_rate), fontWeight: 600 }}>
                30d 燃烧率 {ov.burn_rate.toFixed(2)}x · 剩余配额 {fmtReq(ov.budget_remaining_errors ?? 0)} 次
              </span>
            ) : undefined
          }
        />
        <KpiCard
          label="P95 / P99 / 平均延迟"
          icon={<Clock size="1em" />}
          iconColor="var(--cds-warning)"
          value={ov ? fmtMs(ov.latency_p95) : ovPlaceholder}
          sub={ov ? `平均 ${fmtMs(ov.latency_avg ?? 0)} · P99 ${fmtMs(ov.latency_p99)}` : undefined}
          foot={
            ov ? (
              <CompareFoot
                momDiff={ov.latency_p95_mom_rate}
                momText={`${Math.abs(ov.latency_p95_mom_rate).toFixed(0)}%`}
                yoyDiff={ov.latency_p95_yoy_rate}
                yoyText={`${Math.abs(ov.latency_p95_yoy_rate).toFixed(0)}%`}
                goodWhenDown
              />
            ) : undefined
          }
        />
        <KpiCard
          label="吞吐率 QPS"
          icon={<TrendingUp size="1em" />}
          iconColor="var(--cds-series-cyan)"
          value={ov ? qps.toFixed(qps < 10 ? 2 : 0) : ovPlaceholder}
          sub={ov ? `窗口累计 ${fmtReq(ov.total_requests)} 请求` : undefined}
          foot={
            ov ? (
              <CompareFoot
                momDiff={ov.qps_mom_rate}
                momText={`${Math.abs(ov.qps_mom_rate).toFixed(1)}%`}
                yoyDiff={ov.qps_yoy_rate}
                yoyText={`${Math.abs(ov.qps_yoy_rate).toFixed(1)}%`}
              />
            ) : undefined
          }
        />
      </div>

      {/* ===== 3. 常驻 30d 错误预算请求账本 + 4 类 SLA 实时告警态势矩阵 ===== */}
      <div style={{ display: 'grid', gridTemplateColumns: '380px 1fr', gap: 16, marginBottom: 16 }}>
        {/* 左卡：30d 错误预算具象化账本 */}
        <Card>
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 12 }}>
            <span style={{ fontSize: 13, fontWeight: 600 }}>30 天错误预算账本</span>
            {slo != null && (
              <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                容忍错误率 {((1 - slo) * 100).toFixed(3)}%
              </Mono>
            )}
          </div>
          {ov ? (
            <>
              <div style={{ marginBottom: 12 }}>
                <div style={{ display: 'flex', justifyContent: 'space-between', fontSize: 12, marginBottom: 6 }}>
                  <span style={{ color: 'var(--cds-text-secondary)' }}>剩余可用预算</span>
                  <Mono style={{ fontWeight: 600, color: budgetColor(ov.error_budget_remaining) }}>
                    {(ov.error_budget_remaining * 100).toFixed(1)}%
                  </Mono>
                </div>
                <ProgressBar
                  pct={Math.max(0, Math.min(100, ov.error_budget_remaining * 100))}
                  color={budgetColor(ov.error_budget_remaining)}
                  height={10}
                />
              </div>
              <CdsMetaGrid
                columns={2}
                size="sm"
                items={[
                  { key: 'total', label: '30d 总请求数', value: fmtReq(ov.budget_total_requests ?? 0), mono: true },
                  { key: 'allow', label: '允许非 2xx/3xx', value: `${(ov.budget_allowed_errors ?? 0).toLocaleString()} 次`, mono: true },
                  {
                    key: 'used',
                    label: '已消耗异常请求',
                    value: (
                      <Mono style={{ color: (ov.budget_consumed_errors ?? 0) > 0 ? 'var(--cds-warning)' : 'var(--cds-text-primary)', fontWeight: 600 }}>
                        {(ov.budget_consumed_errors ?? 0).toLocaleString()} 次
                      </Mono>
                    ),
                  },
                  {
                    key: 'rem',
                    label: '剩余错误配额',
                    value: (
                      <Mono style={{ color: (ov.budget_remaining_errors ?? 0) < 0 ? 'var(--cds-error)' : 'var(--cds-success)', fontWeight: 600 }}>
                        {(ov.budget_remaining_errors ?? 0).toLocaleString()} 次
                      </Mono>
                    ),
                  },
                ]}
              />
            </>
          ) : overview.error ? (
            <EmptyState title="错误预算账本不可用" hint={overview.error} />
          ) : overview.loading ? (
            <Loading />
          ) : (
            <EmptyState title="窗口内无数据" />
          )}
        </Card>

        {/* 右卡：4 类 SLA 告警规则实时评估矩阵 */}
        <Card>
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8, flexWrap: 'wrap', marginBottom: 12 }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
              <span style={{ fontSize: 13, fontWeight: 600 }}>SLA 告警规则实时态势</span>
              {alertEval.data && (
                <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                  评估窗 {alertEval.data.eval_window_minutes ?? alertEval.data.short_window_minutes}m / 基线 {alertEval.data.long_window_minutes}m / 昨日 ±{alertEval.data.yesterday_pad_minutes}m
                </Mono>
              )}
            </div>
            <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
              {alertEval.data && (
                <Tag tone={alertEval.data.alert_enabled ? 'info' : 'neutral'}>
                  巡检推送：{alertEval.data.alert_enabled ? '已开启' : '未开启'}
                </Tag>
              )}
              {worstRule ? (
                <Tag
                  tone={worstRule.priority === 'P1' ? 'error' : worstRule.priority === 'P2' ? 'warning' : 'info'}
                  icon={
                    <Dot
                      color={
                        worstRule.priority === 'P1'
                          ? 'var(--cds-error)'
                          : worstRule.priority === 'P2'
                            ? 'var(--cds-warning)'
                            : 'var(--cds-info)'
                      }
                      pulse
                    />
                  }
                >
                  {alertEval.data?.total_triggered ?? 0} 项异常命中
                </Tag>
              ) : alertEval.data ? (
                <Tag
                  tone={alertEval.data.rules.length ? 'success' : 'neutral'}
                  icon={<Dot color={alertEval.data.rules.length ? 'var(--cds-success)' : 'var(--cds-text-muted)'} />}
                >
                  {alertEval.data.rules.length ? '全部规则均达标' : '暂无规则评估结果'}
                </Tag>
              ) : null}
            </div>
          </div>
          {alertEval.error && !alertEval.data ? (
            <EmptyState title="告警规则评估不可用" hint={alertEval.error} />
          ) : alertEval.loading && !alertEval.data ? (
            <Loading />
          ) : (
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(2, 1fr)', gap: 10 }}>
              {(alertEval.data?.rules ?? []).map((r: SLARulePosture) => {
                const disabled = r.enabled === false
                const hit = !disabled && r.triggered_count > 0
                const accent = disabled
                  ? 'var(--cds-text-muted)'
                  : hit
                    ? r.priority === 'P1'
                      ? 'var(--cds-error)'
                      : r.priority === 'P2'
                        ? 'var(--cds-warning)'
                        : 'var(--cds-info)'
                    : 'var(--cds-success)'
                const firstSample = r.samples?.[0]
                return (
                  <div
                    key={r.rule_id}
                    style={{
                      background: 'var(--cds-surface-3)',
                      borderRadius: 8,
                      padding: '10px 12px',
                      borderLeft: `3px solid ${accent}`,
                      opacity: disabled ? 0.72 : 1,
                    }}
                  >
                    <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 4 }}>
                      <span style={{ fontSize: 12, fontWeight: 600 }}>{r.name}</span>
                      <div className="flex items-center gap-1">
                        {disabled && <Tag size="sm">已停用</Tag>}
                        <Tag
                          size="sm"
                          tone={
                            hit
                              ? r.priority === 'P1'
                                ? 'error'
                                : r.priority === 'P2'
                                  ? 'warning'
                                  : 'info'
                              : 'neutral'
                          }
                        >
                          {r.priority} · <span className="tabular-nums">{slaRuleThresholdLabel(r)}</span>
                        </Tag>
                      </div>
                    </div>
                    <div className="tabular-nums" style={{ display: 'flex', justifyContent: 'space-between', fontSize: 11, marginTop: 6 }}>
                      <span style={{ color: 'var(--cds-text-tertiary)' }}>{r.window_desc}</span>
                      <Mono style={{ fontWeight: 600, color: hit ? accent : 'var(--cds-text-secondary)' }}>
                        命中 {r.triggered_count}/{r.evaluated_count}
                      </Mono>
                    </div>
                    {firstSample ? (
                      <div style={{ marginTop: 5 }}>
                        <EllipsisMono
                          text={`${firstSample.target} · ${firstSample.detail}`}
                          title={`${firstSample.target} · ${firstSample.detail}${firstSample.release_info ? ` · ${firstSample.release_info}` : ''}`}
                          style={{ fontSize: 11, color: accent }}
                        />
                      </div>
                    ) : (
                      <div style={{ fontSize: 11, color: 'var(--cds-text-muted)', marginTop: 5 }}>
                        {slaRuleEmptyDetail(r)}
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
          )}
        </Card>
      </div>

      {/* ===== 4. 全分位延迟阶梯（平均延迟 → P50 → P95 线 → P99 线 + Upstream P95 + 错误率拆分） ===== */}
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(6, 1fr)', gap: 12, marginBottom: 16 }}>
        {[
          { label: '平均延迟 (Avg)', value: ov ? fmtMs(ov.latency_avg ?? 0) : ovPlaceholder, color: 'var(--cds-series-cyan)' },
          { label: 'P50 中位延迟', value: ov ? fmtMs(ov.latency_p50) : ovPlaceholder, color: 'var(--cds-text-primary)' },
          { label: 'P95 线延迟', value: ov ? fmtMs(ov.latency_p95) : ovPlaceholder, color: 'var(--cds-info)' },
          { label: 'P99 线延迟', value: ov ? fmtMs(ov.latency_p99) : ovPlaceholder, color: 'var(--cds-warning)' },
          {
            label: 'Upstream P95',
            value: ov ? fmtMs(ov.upstream_latency_p95) : ovPlaceholder,
            color: 'var(--cds-text-primary)',
          },
          {
            label: '5xx / 4xx 占比',
            value: ov ? `${(ov.err_5xx_rate * 100).toFixed(3)}% / ${(ov.err_4xx_rate * 100).toFixed(2)}%` : ovPlaceholder,
            color: ov && (ov.err_5xx_rate + ov.err_4xx_rate) > 0.01 ? 'var(--cds-error)' : 'var(--cds-text-primary)',
          },
        ].map((s) => (
          <Card key={s.label} pad="12px 14px">
            <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', fontWeight: 500 }}>{s.label}</div>
            <Mono style={{ fontSize: 14, fontWeight: 600, color: s.color, marginTop: 4, display: 'block' }}>{s.value}</Mono>
          </Card>
        ))}
      </div>

      {/* SLA 规则触发横幅 */}
      {worstRule && worstRule.samples[0] && (
        <Alert
          tone={worstRule.priority === 'P1' ? 'error' : worstRule.priority === 'P2' ? 'warning' : 'info'}
          showIcon
          style={{ marginBottom: 16 }}
          title={`[${worstRule.priority}] ${worstRule.name}（共命中 ${worstRule.triggered_count} 项）：${worstRule.samples[0].target} · ${worstRule.samples[0].detail}${
            worstRule.samples[0].release_info ? ` · ${worstRule.samples[0].release_info}` : ''
          }`}
        />
      )}

      {/* ===== 5. 趋势图 ===== */}
      <Card style={{ marginBottom: 16 }}>
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 14, flexWrap: 'wrap', gap: 10 }}>
          <SegmentedControl<MetricTab>
            size="sm"
            options={METRIC_TABS.map((t) => ({ value: t.id, label: t.label }))}
            value={metricTab}
            onChange={(t) => setMetricTab(t)}
          />
          <div style={{ display: 'flex', alignItems: 'center', gap: 14, fontSize: 12, fontWeight: 400, color: 'var(--cds-text-tertiary)' }}>
            {chartLegend.map((l) => (
              <span key={l.label} style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                <span style={{ width: 16, height: 3, borderRadius: 2, background: l.color }} />
                {l.label}
              </span>
            ))}
          </div>
        </div>
        {waitingDomain || (trend.loading && !trend.data) ? (
          <Loading />
        ) : trend.error ? (
          <ErrorState message={trend.error} />
        ) : pts.length === 0 ? (
          <EmptyState variant="cluster" title="窗口内无数据" />
        ) : (
          <EChart option={trendOption} height={240} />
        )}
      </Card>

      {/* ===== 6. 服务级别 / 接口级别 SLA 明细表（一体式 ResourceToolbar + 维度切换 + 骨架屏） ===== */}
      <ListCard style={{ marginBottom: 16 }}>
        <ResourceToolbar
          search={tableSearch}
          onSearchChange={(val) => {
            setTableSearch(val)
            if (pendingAutoService) setPendingAutoService(null)
            if (pendingAutoPath) setPendingAutoPath(null)
          }}
          searchPlaceholder={slaDimension === 'service' ? '搜索服务名 / Deployment…' : '搜索接口路径 / 所属服务…'}
          searchWidth={230}
          statusPills={statusPills}
          statusValue={tableStatus}
          onStatusChange={setTableStatus}
          extraLeft={
            <SegmentedControl<SlaDimension>
              size="sm"
              value={slaDimension}
              onChange={(m) => setSlaDimension(m)}
              options={[
                {
                  value: 'service',
                  label: (
                    <span style={{ display: 'inline-flex', alignItems: 'center', gap: 5 }}>
                      <Network size="1em" /> 服务级别
                    </span>
                  ),
                },
                {
                  value: 'interface',
                  label: (
                    <span style={{ display: 'inline-flex', alignItems: 'center', gap: 5 }}>
                      <LayoutGrid size="1em" /> 接口级别
                    </span>
                  ),
                },
              ]}
            />
          }
          extraRight={
            <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
              当前范围：<Mono style={{ fontSize: 12 }}>{domainDisplayLabel}</Mono>
            </span>
          }
          onRefresh={() => setLocalRefresh((v) => v + 1)}
          refreshing={slaDimension === 'service' ? services.loading : interfaces.loading}
        />

        <DirectionalTabPanel activeKey={slaDimension} index={slaDimension === 'service' ? 0 : 1}>
          {slaDimension === 'service' ? (
            services.error ? (
              <ErrorState message={services.error} />
            ) : !isSvcInitialLoading && filteredServices.length === 0 ? (
              <EmptyState variant={svcs.length === 0 ? 'cluster' : 'search'} title={svcs.length === 0 ? '窗口内无微服务请求数据' : '没有符合筛选条件的服务'} />
            ) : (
              <SlaServiceTable rows={filteredServices} isInitialLoading={isSvcInitialLoading} onSelect={setSelectedService} />
            )
          ) : interfaces.error ? (
            <ErrorState message={interfaces.error} />
          ) : !isIfaceInitialLoading && filteredIfaces.length === 0 ? (
            <EmptyState variant={ifaces.length === 0 ? 'cluster' : 'search'} title={ifaces.length === 0 ? '窗口内无接口数据' : '没有符合筛选条件的接口'} />
          ) : (
            <SlaInterfaceTable rows={filteredIfaces} isInitialLoading={isIfaceInitialLoading} showDomain={isAllDomains} onSelect={setSelectedIface} />
          )}
        </DirectionalTabPanel>
      </ListCard>

      {/* ===== 7. Top 慢接口 / Top 错误接口（2xx/3xx 口径） ===== */}
      <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 16 }}>
        <Card>
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 16 }}>
            <div style={{ fontSize: 14, fontWeight: 600 }}>Top 慢接口</div>
            <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 400 }}>按 P95 延迟排序（已排除静态资源与忽略路径）</span>
          </div>
          {waitingDomain || (top.loading && !top.data) ? (
            <Loading />
          ) : top.error ? (
            <ErrorState message={top.error} />
          ) : (top.data?.slow_paths ?? []).length === 0 ? (
            <EmptyState title="窗口内无数据" />
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 13 }}>
              {(top.data?.slow_paths ?? []).slice(0, 6).map((p, i, arr) => {
                const maxP95 = arr[0]?.p95_latency || 1
                const ms = p.p95_latency * 1000
                const color = ms >= 400 ? 'var(--cds-error)' : ms >= 250 ? 'var(--cds-warning)' : 'var(--cds-info)'
                return (
                  <RankBar
                    key={p.path}
                    rank={i + 1}
                    path={p.path}
                    pct={(p.p95_latency / maxP95) * 100}
                    color={color}
                    value={`${Math.round(ms)} ms`}
                    valueWidth={64}
                  />
                )
              })}
            </div>
          )}
        </Card>
        <Card>
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 16 }}>
            <div style={{ fontSize: 14, fontWeight: 600 }}>Top 错误接口</div>
            <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 400 }}>按非 2xx/3xx 错误率排序（已排除静态资源与忽略路径）</span>
          </div>
          {waitingDomain || (top.loading && !top.data) ? (
            <Loading />
          ) : top.error ? (
            <ErrorState message={top.error} />
          ) : (top.data?.error_paths ?? []).length === 0 ? (
            <EmptyState title="窗口内无异常请求" />
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 13 }}>
              {(top.data?.error_paths ?? []).slice(0, 6).map((p, i, arr) => {
                const maxE = arr[0]?.error_rate || 1
                return (
                  <RankBar
                    key={p.path}
                    rank={i + 1}
                    path={p.path}
                    pct={(p.error_rate / maxE) * 100}
                    color="var(--cds-error)"
                    value={`${(p.error_rate * 100).toFixed(2)}%`}
                  />
                )
              })}
            </div>
          )}
        </Card>
      </div>

      {selectedIface && <SlaInterfaceDrawer item={selectedIface} range={range} onClose={() => setSelectedIface(null)} />}
      {selectedService && (
        <SlaServiceDrawer
          item={selectedService}
          domain={rawDomain}
          range={range}
          onClose={() => setSelectedService(null)}
          onSelectInterface={(iface) => {
            setSelectedService(null)
            setSelectedIface(iface)
          }}
        />
      )}
      {sloModalOpen && (
        <SloConfigDialog
          availableDomains={allDomains}
          onClose={() => setSloModalOpen(false)}
          onSaved={() => setLocalRefresh((v) => v + 1)}
        />
      )}
      {slaSettingsOpen && (
        <SlaSettingsDrawer
          onClose={() => setSlaSettingsOpen(false)}
          onSaved={() => setLocalRefresh((v) => v + 1)}
        />
      )}
    </div>
  )
}
