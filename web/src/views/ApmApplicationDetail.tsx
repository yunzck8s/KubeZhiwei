import { useCallback, useMemo, useRef, useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { ArrowLeft, Boxes, FileSearch, Network, RefreshCw, Waypoints } from 'lucide-react'
import { getCorootApplicationDetail } from '../api/coroot'
import type { CorootMapEdge, CorootMapNode, CorootStatusLevel } from '../api/coroot'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { consumeOneShotNoCache, type ManualRefreshTracker } from '../lib/manualRefresh'
import {
  Card,
  CdsButton,
  CopyButton,
  Dot,
  EmptyState,
  ErrorState,
  Mono,
  SegmentedControl,
  SkeletonBlock,
} from '../components/ui'
import { DirectionalTabPanel } from '../components/motion/DirectionAwareTabs'
import { Badge } from '../components/ui/badge'
import { Breadcrumb } from '../components/ui/breadcrumb'
import { SimpleTooltip } from '../components/ui/tooltip'
import {
  buildWorkloadLogsHref,
  parseApmTimePreset,
  presetToCorootFrom,
} from './apm/apmModel'
import type { ApmTimePreset } from './apm/apmModel'
import { AppMicroTopologyCard } from './apm/AppMicroTopologyCard'
import { AppProfilingPanel } from './apm/AppProfilingPanel'
import { AppTracingPanel } from './apm/AppTracingPanel'
import { AuditChecksGrid, ReportWidgetsSection } from './apm/AppReportWidgets'
import {
  ApmTimeRangeBar,
  CorootDisconnectedCard,
} from './apm/ApmToolbarExtras'
import { corootStatusDotKind, corootStatusLabel } from './apm/apmStatus'
import { TechIconBadge } from './apm/TechIconBadge'

function parseFallbackAppLabel(appId: string): { namespace: string; kind: string; name: string } {
  const parts = appId.split(':')
  if (parts.length >= 4) {
    return {
      namespace: parts[1] === '_' ? '' : parts[1],
      kind: parts[2],
      name: parts.slice(3).join(':'),
    }
  }
  return { namespace: '', kind: '', name: appId }
}

export function ApmApplicationDetail() {
  const navigate = useNavigate()
  const params = useParams<{ appId: string }>()
  const [searchParams, setSearchParams] = useSearchParams()
  const { cluster, refreshToken } = useApp()

  const decodedAppId = decodeURIComponent(params.appId ?? '')
  const fallbackMeta = parseFallbackAppLabel(decodedAppId)
  const timePreset: ApmTimePreset = parseApmTimePreset(searchParams.get('from'))
  const corootFrom = presetToCorootFrom(timePreset)
  const urlReport = (searchParams.get('report') ?? '').trim()

  const [refreshRevision, setRefreshRevision] = useState(0)
  const manualRefreshRef = useRef<ManualRefreshTracker | null>(null)

  const routeKey = `${cluster}/${decodedAppId}`

  const detailApi = useApi(
    () =>
      getCorootApplicationDetail({
        cluster,
        appId: decodedAppId,
        from: corootFrom,
        refresh: consumeOneShotNoCache(manualRefreshRef, 'detail', refreshRevision),
      }),
    [cluster, decodedAppId, corootFrom, refreshToken, refreshRevision],
    {
      enabled: Boolean(decodedAppId),
      resetKey: routeKey,
    },
  )

  const isInitialLoading = detailApi.loading && !detailApi.data
  const metricsDisconnected =
    !isInitialLoading &&
    detailApi.data !== null &&
    detailApi.data !== undefined &&
    detailApi.data.metricsReady === false &&
    !detailApi.data.application?.name

  const appNode = detailApi.data?.application
  const displayName = appNode?.name || fallbackMeta.name || '应用详情'
  const displayNs = appNode?.namespace ?? fallbackMeta.namespace
  const displayKind = appNode?.kind || fallbackMeta.kind

  const reports = useMemo(() => detailApi.data?.reports ?? [], [detailApi.data])
  const reportTabs = useMemo(() => {
    const tabs = reports.map((report) => ({
      value: report.name,
      label: report.name,
      icon: <Dot kind={corootStatusDotKind(report.status)} />,
    }))
    if (detailApi.data) {
      const telemetryTabs: Array<{ name: string; status?: CorootStatusLevel }> = [
        { name: 'Tracing', status: detailApi.data.tracingStatus },
        { name: 'Profiling', status: detailApi.data.profilingStatus },
      ]
      for (const { name, status } of telemetryTabs) {
        if (!tabs.some((tab) => tab.value.toLowerCase() === name.toLowerCase())) {
          const hasActiveTelemetry = status !== undefined && status !== 'unknown'
          tabs.push({
            value: name,
            label: name,
            icon: hasActiveTelemetry ? (
              <Dot kind={corootStatusDotKind(status)} />
            ) : (
              <Dot color="var(--cds-text-muted)" />
            ),
          })
        }
      }
    }
    return tabs
  }, [reports, detailApi.data])

  const defaultReportName = useMemo(() => {
    if (reportTabs.length === 0) return ''
    const sloReport = reports.find((r) => r.name.toLowerCase() === 'slo')
    const instTab = reportTabs.find((t) => t.value.toLowerCase() === 'instances')
    // 若当前应用无 HTTP/RPC 入口流量导致 SLO 为 unknown，优先默认落到 Instances 页签展示真实水位
    if (sloReport && sloReport.status === 'unknown' && instTab) {
      return instTab.value
    }
    return reportTabs[0].value
  }, [reportTabs, reports])

  const selectedReportName = useMemo(() => {
    if (urlReport) {
      const matched = reportTabs.find((t) => t.value.toLowerCase() === urlReport.toLowerCase())
      if (matched) return matched.value
    }
    return defaultReportName
  }, [urlReport, reportTabs, defaultReportName])

  const selectedReport = reports.find((report) => report.name === selectedReportName)
  const isProfiling = selectedReportName?.toLowerCase() === 'profiling'
  const isTracing = selectedReportName?.toLowerCase() === 'tracing'

  const selectReportTab = useCallback(
    (tabName: string) => {
      const next = new URLSearchParams(searchParams)
      next.set('report', tabName)
      setSearchParams(next, { replace: true })
    },
    [searchParams, setSearchParams],
  )

  const { upstreams, downstreams } = useMemo(() => {
    const nodesById = new Map<string, CorootMapNode>()
    for (const n of detailApi.data?.nodes ?? []) nodesById.set(n.id, n)

    const up: Array<{ node: CorootMapNode; edge: CorootMapEdge }> = []
    const down: Array<{ node: CorootMapNode; edge: CorootMapEdge }> = []
    for (const e of detailApi.data?.edges ?? []) {
      if (e.target === decodedAppId) {
        const src = nodesById.get(e.source)
        if (src) up.push({ node: src, edge: e })
      } else if (e.source === decodedAppId) {
        const dst = nodesById.get(e.target)
        if (dst) down.push({ node: dst, edge: e })
      }
    }
    return { upstreams: up, downstreams: down }
  }, [detailApi.data, decodedAppId])

  const handleTimeChange = (next: ApmTimePreset) => {
    const nextParams = new URLSearchParams(searchParams)
    nextParams.set('from', next)
    setSearchParams(nextParams, { replace: true })
  }

  const handleReload = () => {
    setRefreshRevision((revision) => revision + 1)
  }

  const navigatePeerApp = (peerAppId: string) => {
    navigate(`/apm/applications/${encodeURIComponent(peerAppId)}?from=${encodeURIComponent(timePreset)}`)
  }

  return (
    <div className="cds-page-enter" key={decodedAppId}>
      <Breadcrumb
        className="mb-2.5"
        items={[
          {
            key: 'apps',
            label: '应用全景',
            render: (label) => (
              <Link className="cds-link" to={`/apm/applications?from=${encodeURIComponent(timePreset)}`}>
                {label}
              </Link>
            ),
          },
          ...(displayNs ? [{ key: 'ns', label: displayNs }] : []),
          { key: 'app', label: displayName },
        ]}
      />

      {/* 壳体恒定头部卡（加载与刷新期间常驻不卸载） */}
      <Card style={{ marginBottom: 14 }}>
        <div className="flex flex-wrap items-start justify-between gap-3.5">
          <div className="flex min-w-0 items-center gap-3">
            <CdsButton
              size="icon"
              variant="secondary"
              icon={<ArrowLeft size="1em" aria-hidden="true" />}
              aria-label="返回应用全景"
              onClick={() => navigate(`/apm/applications?from=${encodeURIComponent(timePreset)}`)}
            />
            <TechIconBadge
              icon={appNode?.icon}
              techName={appNode?.tech_name}
              runtimeKind={appNode?.runtime_kind}
              name={displayName}
              kind={displayKind}
              external={appNode?.external}
              size={34}
            />
            <div style={{ minWidth: 0 }}>
              <div className="flex flex-wrap items-center gap-2">
                <h1
                  style={{
                    margin: 0,
                    fontSize: 18,
                    fontWeight: 600,
                    color: 'var(--cds-text-primary)',
                    letterSpacing: '-0.01em',
                    overflowWrap: 'anywhere',
                  }}
                >
                  {displayName}
                </h1>
                <CopyButton text={displayName} size="xs" />
                {appNode && (
                  <Badge
                    tone={
                      appNode.status === 'critical'
                        ? 'error'
                        : appNode.status === 'warning'
                          ? 'warning'
                          : appNode.status === 'ok'
                            ? 'success'
                            : 'neutral'
                    }
                  >
                    {corootStatusLabel(appNode.status)}
                  </Badge>
                )}
              </div>
              <div
                className="flex flex-wrap items-center gap-1.5"
                style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: 3 }}
              >
                <span>
                  {[
                    displayNs ? `命名空间 ${displayNs}` : '集群级 / 外部服务',
                    displayKind ? `类型 ${displayKind}` : '',
                    detailApi.data ? `实例数 ${(detailApi.data.instances ?? []).length}` : '',
                  ]
                    .filter(Boolean)
                    .join(' · ')}
                </span>
                {appNode?.primaryEndpoint && (
                  <span
                    className="cds-copy-trigger"
                    style={{ display: 'inline-flex', alignItems: 'center', gap: 4 }}
                  >
                    <span>· 端点</span>
                    <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
                      {appNode.primaryEndpoint}
                    </Mono>
                    <CopyButton
                      text={appNode.primaryEndpoint}
                      iconOnly
                      revealOnHover
                      size="xxs"
                    />
                  </span>
                )}
              </div>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <ApmTimeRangeBar value={timePreset} onChange={handleTimeChange} />
            <CdsButton
              size="sm"
              variant="secondary"
              icon={<Waypoints size="1em" aria-hidden="true" />}
              onClick={() =>
                selectReportTab(
                  reportTabs.find((tab) => tab.value.toLowerCase() === 'tracing')?.value ?? 'Tracing',
                )
              }
            >
              调用链
            </CdsButton>
            <CdsButton
              size="sm"
              variant="secondary"
              icon={<Network size="1em" aria-hidden="true" />}
              onClick={() =>
                navigate(
                  `/apm/service-map?focus=${encodeURIComponent(decodedAppId)}&from=${encodeURIComponent(timePreset)}`,
                )
              }
            >
              定位服务地图
            </CdsButton>
            {appNode?.kubeaRef?.route && (
              <CdsButton
                size="sm"
                variant="secondary"
                icon={<Boxes size="1em" aria-hidden="true" />}
                onClick={() => navigate(appNode.kubeaRef!.route)}
              >
                K8s {appNode.kubeaRef.kind}
              </CdsButton>
            )}
            {!appNode?.external && displayNs && displayNs !== '_' && (
              <CdsButton
                size="sm"
                variant="secondary"
                icon={<FileSearch size="1em" aria-hidden="true" />}
                onClick={() => {
                  const href = buildWorkloadLogsHref({
                    namespace: displayNs,
                    app: displayName,
                  })
                  if (href) navigate(href)
                }}
              >
                容器日志
              </CdsButton>
            )}
            <SimpleTooltip title="刷新诊断数据">
              <CdsButton
                size="icon"
                variant="secondary"
                icon={<RefreshCw size="1em" aria-hidden="true" className={detailApi.loading ? 'animate-spin motion-reduce:animate-none' : undefined} />}
                aria-label="刷新应用诊断详情"
                onClick={handleReload}
              />
            </SimpleTooltip>
          </div>
        </div>

        {selectedReportName && (
          <div style={{ marginTop: 14, overflowX: 'auto' }}>
            <SegmentedControl<string>
              size="md"
              value={selectedReportName}
              onChange={selectReportTab}
              options={reportTabs}
            />
          </div>
        )}
      </Card>

      {metricsDisconnected ? (
        <CorootDisconnectedCard
          status={{
            cluster,
            connected: false,
            metricsReady: false,
            clickhouseReady: detailApi.data?.clickhouseReady ?? false,
            profileIngestUrl: 'http://kubea-service.default.svc:19191/v1/profiles',
            nodeAgentNodes: 0,
            applicationsCount: 0,
            projects: [],
          }}
          onRetry={handleReload}
        />
      ) : isInitialLoading ? (
        <Card>
          <SkeletonBlock rows={7} label="正在合成应用依赖微拓扑、实例健康矩阵与巡检报告…" />
        </Card>
      ) : detailApi.error && !detailApi.data ? (
        <ErrorState message={detailApi.error} retry={handleReload} />
      ) : !detailApi.data ? (
        <Card>
          <EmptyState variant="cluster" title="未找到该应用的诊断数据" />
        </Card>
      ) : (
        <>
          {/* 三列连线微拓扑：Clients ──▶ 当前应用 & 实例健康矩阵 ──▶ Dependencies */}
          <AppMicroTopologyCard
            appId={decodedAppId}
            application={detailApi.data.application}
            instances={detailApi.data.instances ?? []}
            upstreams={upstreams}
            downstreams={downstreams}
            timePreset={timePreset}
            onSelectPeer={navigatePeerApp}
          />

          <DirectionalTabPanel
            activeKey={selectedReportName || 'default'}
            index={Math.max(0, reportTabs.findIndex((t) => t.value === selectedReportName))}
          >
            {selectedReport && <AuditChecksGrid checks={selectedReport.checks ?? []} />}
          </DirectionalTabPanel>
          <AppProfilingPanel
            key={`${routeKey}/profiling`}
            appId={decodedAppId}
            corootFrom={corootFrom}
            refreshRevision={refreshRevision}
            active={isProfiling}
          />
          <AppTracingPanel
            key={`${routeKey}/tracing`}
            appId={decodedAppId}
            corootFrom={corootFrom}
            refreshRevision={refreshRevision}
            active={isTracing}
          />
          {!isProfiling && !isTracing && selectedReport && (
            <ReportWidgetsSection
              widgets={selectedReport.widgets ?? []}
              reportName={selectedReport.name}
              namespace={displayNs}
              appName={displayName}
              timePreset={timePreset}
            />
          )}
        </>
      )}
    </div>
  )
}
