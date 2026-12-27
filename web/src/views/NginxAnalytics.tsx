import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { ChartColumn, RefreshCw } from 'lucide-react'
import {
  getNginxAnalyticsClients,
  getNginxAnalyticsOptions,
  getNginxAnalyticsOverview,
  getNginxAnalyticsURIs,
  getNginxAnalyticsUpstreams,
} from '../api/nginxAnalytics'
import type {
  NginxAnalyticsFilterQuery,
  NginxAnalyticsPresetRange,
  NginxAnalyticsSortBy,
  NginxAnalyticsUriMode,
} from '../api/nginxAnalytics'
import { CdsButton, Card, EmptyState, ErrorState, Loading, SegmentedControl } from '../components/ui'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { createManualRefreshTracker, type ManualRefreshTracker } from '../lib/manualRefresh'
import { ClientsSection } from './nginx-analytics/ClientsSection'
import { NginxAnalyticsToolbar } from './nginx-analytics/NginxAnalyticsToolbar'
import { OverviewSection } from './nginx-analytics/OverviewSection'
import { UpstreamsSection } from './nginx-analytics/UpstreamsSection'
import { UrisSection } from './nginx-analytics/UrisSection'
import {
  NGINX_EMPTY_DOMAIN_SENTINEL,
  NGINX_SECTIONS,
  buildNginxAnalyticsSearchParams,
  parseNginxAnalyticsUrlState,
  type NginxAnalyticsRange,
  type NginxAnalyticsRefreshSec,
  type NginxAnalyticsSection,
  type NginxAnalyticsStep,
  type NginxAnalyticsUrlState,
} from './nginx-analytics/nginxAnalyticsModel'

export function NginxAnalytics() {
  const { cluster, refreshToken } = useApp()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()

  const urlState = useMemo(() => parseNginxAnalyticsUrlState(searchParams), [searchParams])

  const [section, setSection] = useState<NginxAnalyticsSection>(urlState.section)
  const [rangePreset, setRangePreset] = useState<NginxAnalyticsRange>(urlState.rangePreset)
  const [customRangeMs, setCustomRangeMs] = useState<[number, number] | null>(urlState.customRangeMs)
  const [step, setStep] = useState<NginxAnalyticsStep>(urlState.step)
  const [serverIp, setServerIp] = useState<string>(urlState.serverIp)
  const [domain, setDomain] = useState<string>(urlState.domain)
  const [status, setStatus] = useState<string>(urlState.status)
  const [path, setPath] = useState<string>(urlState.path)
  const [uriMode, setUriMode] = useState<NginxAnalyticsUriMode>(urlState.uriMode)
  const [clientIp, setClientIp] = useState<string>(urlState.clientIp)
  const [groupBy, setGroupBy] = useState<NginxAnalyticsUriMode>(urlState.groupBy)
  const [sortBy, setSortBy] = useState<NginxAnalyticsSortBy>(urlState.sortBy)

  const [refreshSec, setRefreshSec] = useState<NginxAnalyticsRefreshSec>(0)
  const [manualTick, setManualTick] = useState(0)
  const [autoTick, setAutoTick] = useState(0)
  const [reconnectTick, setReconnectTick] = useState(0)
  const [prevRefreshToken, setPrevRefreshToken] = useState(refreshToken)
  if (prevRefreshToken !== refreshToken) {
    setPrevRefreshToken(refreshToken)
    setManualTick((t) => t + 1)
  }
  const refreshTrackerRef = useRef<ManualRefreshTracker | null>(null)
  const consumeNoCache = (key: string): true | undefined => {
    if (!refreshTrackerRef.current) refreshTrackerRef.current = createManualRefreshTracker()
    return refreshTrackerRef.current.consume(key, manualTick) ? true : undefined
  }

  // 渲染期同步外部 URL 查询参数变更（如 ⌘K 跳转、Grafana 互跳、浏览器前进/后退）
  const searchKey = searchParams.toString()
  const [prevSearchKey, setPrevSearchKey] = useState(searchKey)
  if (prevSearchKey !== searchKey) {
    setPrevSearchKey(searchKey)
    setSection(urlState.section)
    setRangePreset(urlState.rangePreset)
    setCustomRangeMs(urlState.customRangeMs)
    setStep(urlState.step)
    setServerIp(urlState.serverIp)
    setDomain(urlState.domain)
    setStatus(urlState.status)
    setPath(urlState.path)
    setUriMode(urlState.uriMode)
    setClientIp(urlState.clientIp)
    setGroupBy(urlState.groupBy)
    setSortBy(urlState.sortBy)
  }

  const syncUrl = useCallback(
    (patch: Partial<NginxAnalyticsUrlState>) => {
      const nextState: NginxAnalyticsUrlState = {
        section: patch.section ?? section,
        rangePreset: patch.rangePreset ?? rangePreset,
        customRangeMs:
          patch.customRangeMs !== undefined ? patch.customRangeMs : customRangeMs,
        step: patch.step ?? step,
        serverIp: patch.serverIp ?? serverIp,
        domain: patch.domain ?? domain,
        status: patch.status ?? status,
        path: patch.path ?? path,
        uriMode: patch.uriMode ?? uriMode,
        clientIp: patch.clientIp ?? clientIp,
        groupBy: patch.groupBy ?? groupBy,
        sortBy: patch.sortBy ?? sortBy,
      }
      const nextParams = buildNginxAnalyticsSearchParams(nextState)
      setSearchParams(nextParams, { replace: true })
    },
    [
      section,
      rangePreset,
      customRangeMs,
      step,
      serverIp,
      domain,
      status,
      path,
      uriMode,
      clientIp,
      groupBy,
      sortBy,
      setSearchParams,
    ],
  )

  // 自动刷新定时器（页签后台隐藏时自动挂起，恢复可见时按需补刷）
  const lastAutoTickRef = useRef<number>(0)
  useEffect(() => {
    lastAutoTickRef.current = Date.now()
    if (refreshSec <= 0) return

    const timer = window.setInterval(() => {
      if (document.visibilityState === 'hidden') return
      lastAutoTickRef.current = Date.now()
      setAutoTick((t) => t + 1)
    }, refreshSec * 1000)

    const handleVisibility = () => {
      if (
        document.visibilityState === 'visible' &&
        Date.now() - lastAutoTickRef.current >= refreshSec * 1000
      ) {
        lastAutoTickRef.current = Date.now()
        setAutoTick((t) => t + 1)
      }
    }
    document.addEventListener('visibilitychange', handleVisibility)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', handleVisibility)
    }
  }, [refreshSec])

  // 时间区间查询参数构造
  const timeQuery = useMemo<Pick<NginxAnalyticsFilterQuery, 'start' | 'end' | 'time_range'>>(() => {
    if (rangePreset === 'custom' && customRangeMs && customRangeMs[1] > customRangeMs[0]) {
      return {
        start: Math.floor(customRangeMs[0] / 1000),
        end: Math.floor(customRangeMs[1] / 1000),
      }
    }
    const preset: NginxAnalyticsPresetRange =
      rangePreset === 'custom' ? '1h' : rangePreset
    return { time_range: preset }
  }, [rangePreset, customRangeMs])

  const commonQuery = useMemo<NginxAnalyticsFilterQuery>(
    () => ({
      ...timeQuery,
      step: step > 0 ? step : undefined,
      server_ip: serverIp || undefined,
      domain: domain || undefined,
      status: status || undefined,
      path: path || undefined,
      uri_mode: path ? uriMode : undefined,
      client_ip: clientIp || undefined,
      limit: 50,
    }),
    [timeQuery, step, serverIp, domain, status, path, uriMode, clientIp],
  )

  const timeKey = `${timeQuery.time_range ?? ''}:${timeQuery.start ?? 0}:${timeQuery.end ?? 0}`
  const commonKey = `${timeKey}:${step}:${serverIp}:${domain}:${status}:${path}:${uriMode}:${clientIp}`
  const refreshTick = manualTick + autoTick

  // 1. 连通性与下拉筛选项探测（正常连接态解耦 autoTick 避免重复跑 4 路 GROUP BY；断开态通过 reconnectTick 触发自动重连探测）
  const optionsApi = useApi(
    () =>
      getNginxAnalyticsOptions({
        ...timeQuery,
        nocache: consumeNoCache('options'),
      }),
    [cluster, timeKey, manualTick, reconnectTick],
    { resetKey: cluster },
  )

  const isDisconnected = Boolean(optionsApi.data && !optionsApi.data.connected)
  const canQuerySection = Boolean(optionsApi.data?.connected)

  // 断开态下响应 autoTick 推进重连探测，同时维持 15s 可见性感知自动重探并在恢复连接后自动停止
  const [prevAutoTick, setPrevAutoTick] = useState(autoTick)
  if (prevAutoTick !== autoTick) {
    setPrevAutoTick(autoTick)
    if (isDisconnected) {
      setReconnectTick((t) => t + 1)
    }
  }

  useEffect(() => {
    if (!isDisconnected) return
    const timer = window.setInterval(() => {
      if (document.visibilityState === 'hidden') return
      setReconnectTick((t) => t + 1)
    }, 15_000)
    const handleVisibility = () => {
      if (document.visibilityState === 'visible') {
        setReconnectTick((t) => t + 1)
      }
    }
    document.addEventListener('visibilitychange', handleVisibility)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', handleVisibility)
    }
  }, [isDisconnected])

  // 2. 四大板块按需加载（非激活板块冻结请求但保留已拉缓存，切回 0ms 瞬开）
  const overviewApi = useApi(
    () =>
      getNginxAnalyticsOverview({
        ...commonQuery,
        nocache: consumeNoCache('overview'),
      }),
    [cluster, commonKey, refreshTick],
    { enabled: canQuerySection && section === 'overview', resetKey: cluster },
  )

  const upstreamsApi = useApi(
    () =>
      getNginxAnalyticsUpstreams({
        ...commonQuery,
        nocache: consumeNoCache('upstreams'),
      }),
    [cluster, commonKey, refreshTick],
    { enabled: canQuerySection && section === 'upstreams', resetKey: cluster },
  )

  const urisApi = useApi(
    () =>
      getNginxAnalyticsURIs({
        ...commonQuery,
        group_by: groupBy,
        sort_by: sortBy,
        nocache: consumeNoCache('uris'),
      }),
    [cluster, commonKey, groupBy, sortBy, refreshTick],
    { enabled: canQuerySection && section === 'uris', resetKey: cluster },
  )

  const clientsApi = useApi(
    () =>
      getNginxAnalyticsClients({
        ...commonQuery,
        nocache: consumeNoCache('clients'),
      }),
    [cluster, commonKey, refreshTick],
    { enabled: canQuerySection && section === 'clients', resetKey: cluster },
  )

  useEffect(() => {
    if (!refreshTrackerRef.current) refreshTrackerRef.current = createManualRefreshTracker()
    refreshTrackerRef.current.acknowledge(manualTick)
  }, [manualTick])

  const isAnyRefreshing =
    optionsApi.loading ||
    (section === 'overview' && overviewApi.loading) ||
    (section === 'upstreams' && upstreamsApi.loading) ||
    (section === 'uris' && urisApi.loading) ||
    (section === 'clients' && clientsApi.loading)

  const effectiveStepSec =
    overviewApi.data?.stepSeconds || upstreamsApi.data?.stepSeconds || (step > 0 ? step : undefined)

  const handleManualRefresh = useCallback(() => {
    setManualTick((t) => t + 1)
  }, [])

  const handleSelectSection = useCallback(
    (next: NginxAnalyticsSection) => {
      setSection(next)
      syncUrl({ section: next })
    },
    [syncUrl],
  )

  const handleChangeRangePreset = useCallback(
    (preset: NginxAnalyticsPresetRange) => {
      setCustomRangeMs(null)
      setRangePreset(preset)
      syncUrl({ rangePreset: preset, customRangeMs: null })
    },
    [syncUrl],
  )

  const handleChangeCustomRange = useCallback(
    (rangeMs: [number, number] | null) => {
      if (rangeMs && rangeMs[1] > rangeMs[0]) {
        setCustomRangeMs(rangeMs)
        setRangePreset('custom')
        syncUrl({ rangePreset: 'custom', customRangeMs: rangeMs })
      } else {
        setCustomRangeMs(null)
        setRangePreset('1h')
        syncUrl({ rangePreset: '1h', customRangeMs: null })
      }
    },
    [syncUrl],
  )

  const handleChangeStep = useCallback(
    (nextStep: NginxAnalyticsStep) => {
      setStep(nextStep)
      syncUrl({ step: nextStep })
    },
    [syncUrl],
  )

  const handleChangeServerIp = useCallback(
    (ip: string) => {
      setServerIp(ip)
      syncUrl({ serverIp: ip })
    },
    [syncUrl],
  )

  const handleChangeDomain = useCallback(
    (nextDomain: string) => {
      setDomain(nextDomain)
      syncUrl({ domain: nextDomain })
    },
    [syncUrl],
  )

  const handleChangeStatus = useCallback(
    (nextStatus: string) => {
      setStatus(nextStatus)
      syncUrl({ status: nextStatus })
    },
    [syncUrl],
  )

  const handleChangePath = useCallback(
    (nextPath: string, nextMode: NginxAnalyticsUriMode = 'path') => {
      const mode: NginxAnalyticsUriMode = nextPath ? nextMode : 'path'
      setPath(nextPath)
      setUriMode(mode)
      syncUrl({ path: nextPath, uriMode: mode })
    },
    [syncUrl],
  )

  const handleChangeClientIp = useCallback(
    (ip: string) => {
      setClientIp(ip)
      syncUrl({ clientIp: ip })
    },
    [syncUrl],
  )

  const handleClearAllFilters = useCallback(() => {
    setServerIp('')
    setDomain('')
    setStatus('')
    setPath('')
    setUriMode('path')
    setClientIp('')
    syncUrl({
      serverIp: '',
      domain: '',
      status: '',
      path: '',
      uriMode: 'path',
      clientIp: '',
    })
  }, [syncUrl])

  const handleJumpSla = useCallback(() => {
    const params = new URLSearchParams()
    if (domain && domain !== NGINX_EMPTY_DOMAIN_SENTINEL) {
      params.set('domain', domain)
    }
    if (path && uriMode === 'path') {
      params.set('scope', 'interface')
      params.set('path', path)
    }
    const qs = params.toString()
    navigate(qs ? `/sla?${qs}` : '/sla')
  }, [domain, path, uriMode, navigate])

  // 首个连接探测加载态
  if (optionsApi.loading && !optionsApi.data) {
    return <Loading label="正在连接 ClickHouse nginxlogs 流量分析引擎…" rows={5} />
  }

  if (optionsApi.error && !optionsApi.data) {
    return (
      <ErrorState
        message={optionsApi.error}
        retry={optionsApi.retry}
        retryingInSec={optionsApi.retryingInSec}
        retryAttempt={optionsApi.retryAttempt}
      />
    )
  }

  return (
    <div className="cds-page-enter">
      <NginxAnalyticsToolbar
        options={optionsApi.data}
        effectiveStepSec={effectiveStepSec}
        rangePreset={rangePreset}
        customRangeMs={customRangeMs}
        step={step}
        refreshSec={refreshSec}
        refreshing={isAnyRefreshing}
        serverIp={serverIp}
        domain={domain}
        status={status}
        path={path}
        uriMode={uriMode}
        clientIp={clientIp}
        onChangeRangePreset={handleChangeRangePreset}
        onChangeCustomRange={handleChangeCustomRange}
        onChangeStep={handleChangeStep}
        onChangeRefreshSec={setRefreshSec}
        onManualRefresh={handleManualRefresh}
        onChangeServerIp={handleChangeServerIp}
        onChangeDomain={handleChangeDomain}
        onChangeStatus={handleChangeStatus}
        onChangePath={handleChangePath}
        onChangeClientIp={handleChangeClientIp}
        onClearAllFilters={handleClearAllFilters}
        onJumpSla={handleJumpSla}
      />

      {isDisconnected ? (
        <Card style={{ padding: '42px 24px' }}>
          <EmptyState
            title="当前环境 ClickHouse (nginxlogs) 暂未连接"
            hint={
              optionsApi.data?.error ||
              '未检测到可用的 ClickHouse nginxlogs.nginx_access 数据源连接，请检查服务端 ClickHouse 配置与网络连通性。'
            }
            action={
              <div style={{ display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 8 }}>
                <CdsButton icon={<RefreshCw size="1em" aria-hidden="true" />} onClick={handleManualRefresh}>
                  重新检测连接
                </CdsButton>
                <CdsButton
                  variant="primary"
                  icon={<ChartColumn size="1em" aria-hidden="true" />}
                  onClick={() => navigate('/grafana')}
                >
                  前往监控大盘 (Grafana)
                </CdsButton>
              </div>
            }
          />
        </Card>
      ) : (
        <>
          {/* 四大分析板块按需切换导航条 */}
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: 12,
              flexWrap: 'wrap',
              marginBottom: 14,
            }}
          >
            <SegmentedControl<NginxAnalyticsSection>
              value={section}
              onChange={handleSelectSection}
              options={NGINX_SECTIONS}
            />

            <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
              直连 ClickHouse 参数化聚合 · 表格行支持一键带入下钻条件
            </span>
          </div>

          {section === 'overview' && (
            <OverviewSection
              data={overviewApi.data}
              loading={overviewApi.loading}
              error={overviewApi.error}
              onRetry={overviewApi.retry}
              onSelectStatus={handleChangeStatus}
              onNavigateSection={handleSelectSection}
            />
          )}

          {section === 'upstreams' && (
            <UpstreamsSection
              data={upstreamsApi.data}
              loading={upstreamsApi.loading}
              error={upstreamsApi.error}
              activeServerIp={serverIp}
              onRetry={upstreamsApi.retry}
              onSelectServerIp={handleChangeServerIp}
            />
          )}

          {section === 'uris' && (
            <UrisSection
              data={urisApi.data}
              loading={urisApi.loading}
              error={urisApi.error}
              groupBy={groupBy}
              sortBy={sortBy}
              activePath={path}
              activeUriMode={uriMode}
              onRetry={urisApi.retry}
              onChangeGroupBy={(nextGroupBy) => {
                setGroupBy(nextGroupBy)
                syncUrl({ groupBy: nextGroupBy })
              }}
              onChangeSortBy={(nextSortBy) => {
                setSortBy(nextSortBy)
                syncUrl({ sortBy: nextSortBy })
              }}
              onSelectUriDrilldown={handleChangePath}
              onSelectDomainDrilldown={handleChangeDomain}
              onSelectClientIpDrilldown={handleChangeClientIp}
              onSelectServerIpDrilldown={handleChangeServerIp}
            />
          )}

          {section === 'clients' && (
            <ClientsSection
              data={clientsApi.data}
              loading={clientsApi.loading}
              error={clientsApi.error}
              activeClientIp={clientIp}
              onRetry={clientsApi.retry}
              onSelectClientIp={handleChangeClientIp}
            />
          )}
        </>
      )}
    </div>
  )
}
