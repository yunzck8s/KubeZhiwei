import { useCallback, useEffect, useEffectEvent, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { ChartLine, ChevronDown, ChevronRight, RotateCw } from 'lucide-react'
import {
  getGrafanaDashboard,
  getGrafanaDashboards,
  getGrafanaStatus,
  getGrafanaVarValues,
  type GrafanaVarOption,
  type NormalizedDashboard,
  type NormalizedSection,
} from '../api/grafana'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { isTransientError } from '../hooks/useRateLimitBackoff'
import {
  createGrafanaManualPanelWork,
  createManualRefreshTracker,
  isGrafanaPanelVarsReady,
  shouldRunGrafanaAutoRefresh,
  toNoCacheOption,
  type GrafanaManualPanelWork,
  type ManualRefreshTracker,
} from '../lib/manualRefresh'
import { CdsButton, Card, EmptyState, ErrorState, Mono, SkeletonBlock } from '../components/ui'
import { Badge } from '../components/ui/badge'
import { GrafanaCatalogView } from './grafana/GrafanaCatalogView'
import { GrafanaPanelCard } from './grafana/GrafanaPanelCard'
import { computeSectionGridLayout } from './grafana/grafanaOverrides'
import { GrafanaToolbar } from './grafana/GrafanaToolbar'
import {
  ALL_VAR_SENTINEL,
  GRAFANA_RANGE_PRESETS,
  buildExternalUrlWithContext,
  computeGrafanaStep,
  computeInitialVariables,
  createConcurrencyPool,
  getDownstreamVariables,
  interpolateTextVariables,
  parseGrafanaUrlState,
  readFavoriteUids,
  readLastDashboardUid,
  reconcileVariableSelection,
  resolveInitialDashboard,
  toggleFavoriteUid,
  topologicalSortVariables,
  writeLastDashboardUid,
  type GrafanaRangePreset,
  type GrafanaRefreshInterval,
} from './grafana/grafanaModel'
import {
  applyUserChangeDuringVarSweep,
  buildSweepWorkingVars,
  createOrReuseVarSweep,
  recordSweepVarResolved,
  type GrafanaVarSweepState,
} from './grafana/grafanaVarSweep'
import {
  buildGrafanaToNginxAnalyticsHref,
  isClickHouseNginxDashboard,
} from './nginx-analytics/nginxAnalyticsModel'

export function Grafana() {
  const { cluster, namespace: globalNamespace, refreshToken } = useApp()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()

  const urlState = useMemo(
    () => parseGrafanaUrlState(searchParams.toString()),
    [searchParams],
  )

  const [viewMode, setViewMode] = useState<'dashboard' | 'catalog'>(() => urlState.viewMode)
  const [rangePreset, setRangePreset] = useState<GrafanaRangePreset>(() => urlState.rangePreset)
  const [customRangeMs, setCustomRangeMs] = useState<[number, number] | null>(
    () => urlState.customRangeMs,
  )
  const [refreshSec, setRefreshSec] = useState<GrafanaRefreshInterval>(0)
  const [manualTick, setManualTick] = useState(0)
  const [autoTick, setAutoTick] = useState(0)
  const [windowAnchorSec, setWindowAnchorSec] = useState(() => Math.floor(Date.now() / 1000))

  const [prevRefreshToken, setPrevRefreshToken] = useState(refreshToken)
  if (prevRefreshToken !== refreshToken) {
    setPrevRefreshToken(refreshToken)
    setManualTick((t) => t + 1)
  }
  const refreshTick = manualTick + autoTick
  const refreshTrackerRef = useRef<ManualRefreshTracker | null>(null)
  const consumeNoCacheOpt = (key: string) => {
    if (!refreshTrackerRef.current) refreshTrackerRef.current = createManualRefreshTracker()
    return toNoCacheOption(refreshTrackerRef.current.consume(key, manualTick))
  }

  const [favoriteUids, setFavoriteUids] = useState<string[]>(() => readFavoriteUids(cluster))
  const [selectedUidOverride, setSelectedUidOverride] = useState<string>('')

  // 共享 6 路并发查询上限池（防止 100+ 面板看板瞬时耗尽浏览器与后端连接）
  const queryPool = useMemo(() => createConcurrencyPool(6), [])
  const manualPanelWork = useMemo(() => createGrafanaManualPanelWork(), [])

  // 渲染期同步响应集群切换（严格遵循 DESIGN.md §3.3 零闪烁规范）
  const [prevCluster, setPrevCluster] = useState(cluster)
  if (prevCluster !== cluster) {
    setPrevCluster(cluster)
    setFavoriteUids(readFavoriteUids(cluster))
    setSelectedUidOverride('')
  }

  // 当外部路由深链（如 ⌘K 跳 ?view=catalog、侧栏回 /grafana、节点/工作负载跳 ?scene=）变更查询串时，同步对齐视图状态
  const searchKey = searchParams.toString()
  const [prevSearchKey, setPrevSearchKey] = useState(searchKey)
  if (prevSearchKey !== searchKey) {
    setPrevSearchKey(searchKey)
    setViewMode(urlState.viewMode)
    setRangePreset(urlState.rangePreset)
    setCustomRangeMs(urlState.customRangeMs)
    if (urlState.uid || urlState.scene) {
      setSelectedUidOverride(urlState.uid || '')
    }
  }

  // 1. 探测目标集群 Grafana 状态与目录
  const statusApi = useApi(
    () => getGrafanaStatus(cluster, consumeNoCacheOpt('status')),
    [cluster, refreshTick],
    { resetKey: cluster },
  )

  const isGrafanaDisconnected = Boolean(statusApi.data && !statusApi.data.connected)

  const catalogApi = useApi(
    () => getGrafanaDashboards(cluster, consumeNoCacheOpt('catalog')),
    [cluster, refreshTick],
    {
      enabled: !isGrafanaDisconnected,
      resetKey: cluster,
    },
  )

  const dashboards = useMemo(
    () => catalogApi.data?.dashboards ?? [],
    [catalogApi.data],
  )
  const folders = useMemo(
    () => catalogApi.data?.folders ?? [],
    [catalogApi.data],
  )

  // 2. 智能选定当前激活大盘 UID
  const activeUid = useMemo(() => {
    if (selectedUidOverride && dashboards.some((d) => d.uid === selectedUidOverride)) {
      return selectedUidOverride
    }
    if (dashboards.length > 0) {
      return resolveInitialDashboard({
        dashboards,
        urlUid: urlState.uid,
        scene: urlState.scene,
        lastVisitedUid: readLastDashboardUid(cluster),
        favoriteUids,
      })
    }
    return urlState.uid || ''
  }, [selectedUidOverride, dashboards, urlState.uid, urlState.scene, cluster, favoriteUids])

  useEffect(() => {
    if (activeUid) {
      writeLastDashboardUid(activeUid, cluster)
    }
  }, [activeUid, cluster])

  const dashboardEnabled = Boolean(activeUid) && viewMode === 'dashboard' && !isGrafanaDisconnected
  const dashScopeKey = `${cluster}/${activeUid}`
  const [dashboardManualGenSettled, setDashboardManualGenSettled] = useState(0)
  const [prevDashScopeKey, setPrevDashScopeKey] = useState(dashScopeKey)
  const [prevDashboardEnabled, setPrevDashboardEnabled] = useState(dashboardEnabled)
  if (prevDashScopeKey !== dashScopeKey || prevDashboardEnabled !== dashboardEnabled) {
    setPrevDashScopeKey(dashScopeKey)
    setPrevDashboardEnabled(dashboardEnabled)
    if (prevDashScopeKey !== dashScopeKey || !dashboardEnabled) {
      setDashboardManualGenSettled(manualTick)
    }
  } else if (!dashboardEnabled && dashboardManualGenSettled < manualTick) {
    setDashboardManualGenSettled(manualTick)
  }
  const dashboardReqSeqRef = useRef(0)
  const manualDashDataRef = useRef<{ data: NormalizedDashboard; gen: number } | null>(null)
  useEffect(() => {
    return () => {
      dashboardReqSeqRef.current += 1
      manualDashDataRef.current = null
    }
  }, [dashScopeKey, dashboardEnabled])

  // 3. 拉取当前激活大盘归一化结构
  const dashboardApi = useApi(
    () => {
      const capturedManualGen = manualTick
      const opt = toNoCacheOption(capturedManualGen > dashboardManualGenSettled)
      const reqSeq = ++dashboardReqSeqRef.current
      return getGrafanaDashboard(activeUid, cluster, opt).then((res) => {
        if (reqSeq === dashboardReqSeqRef.current) {
          manualDashDataRef.current = opt ? { data: res, gen: capturedManualGen } : null
          setDashboardManualGenSettled((prev) => Math.max(prev, capturedManualGen))
        }
        return res
      })
    },
    [cluster, activeUid, refreshTick],
    {
      enabled: dashboardEnabled,
      resetKey: dashScopeKey,
    },
  )
  useEffect(() => {
    if (!refreshTrackerRef.current) refreshTrackerRef.current = createManualRefreshTracker()
    refreshTrackerRef.current.acknowledge(manualTick)
  }, [manualTick])

  // 计算时间窗（startSec / endSec / stepSec）
  const { startSec, endSec, stepSec } = useMemo(() => {
    if (rangePreset === 'custom' && customRangeMs) {
      const s = Math.floor(customRangeMs[0] / 1000)
      const e = Math.max(s + 60, Math.floor(customRangeMs[1] / 1000))
      return { startSec: s, endSec: e, stepSec: computeGrafanaStep(s, e) }
    }
    const presetCfg =
      GRAFANA_RANGE_PRESETS.find((p) => p.value === rangePreset) ?? GRAFANA_RANGE_PRESETS[1]
    const e = windowAnchorSec
    const s = e - presetCfg.seconds
    return { startSec: s, endSec: e, stepSec: computeGrafanaStep(s, e) }
  }, [rangePreset, customRangeMs, windowAnchorSec])

  // 4. 看板切换时在渲染期同步初始化变量字典与折叠行状态（消灭空态闪烁与陈旧变量请求）
  const dashData = dashboardApi.data
  const [prevDashRef, setPrevDashRef] = useState<NormalizedDashboard | null>(null)
  const [varValues, setVarValues] = useState<Record<string, string[]>>({})
  const [varOptionsMap, setVarOptionsMap] = useState<Record<string, GrafanaVarOption[]>>({})
  const [varLoadingMap, setVarLoadingMap] = useState<Record<string, boolean>>({})
  const [varsReady, setVarsReady] = useState(false)
  const panelVarsReady = isGrafanaPanelVarsReady(
    varsReady,
    dashboardApi.loading,
    manualTick,
    dashboardManualGenSettled,
  )
  const [sectionOpenMap, setSectionOpenMap] = useState<Record<string, boolean>>({})

  if (dashData !== prevDashRef) {
    setPrevDashRef(dashData)
    if (!dashData) {
      setVarValues({})
      setVarOptionsMap({})
      setVarLoadingMap({})
      setVarsReady(false)
      setSectionOpenMap({})
    } else {
      const initOpts: Record<string, GrafanaVarOption[]> = {}
      for (const v of dashData.variables ?? []) {
        initOpts[v.name] = v.options ?? []
      }
      const initVars = computeInitialVariables({
        variables: dashData.variables ?? [],
        urlVars: urlState.urlVars,
        globalNamespace,
        hintNode: urlState.hintNode,
        hintIp: urlState.hintIp,
        hintPod: urlState.hintPod,
        hintKind: urlState.hintKind,
      })
      const initOpen: Record<string, boolean> = {}
      for (const sec of dashData.sections ?? []) {
        initOpen[sec.id] = !sec.collapsed
      }
      const hasQueryVars = (dashData.variables ?? []).some((v) => v.type === 'query')
      setVarOptionsMap(initOpts)
      setVarValues(initVars)
      setVarLoadingMap({})
      setVarsReady(!hasQueryVars)
      setSectionOpenMap(initOpen)
    }
  }

  // 5. 按拓扑依赖顺序求值 query 类型模板变量候选项
  const varEvalSeqRef = useRef(0)
  const [varSweepRevision, setVarSweepRevision] = useState(0)
  const varSweepRef = useRef<GrafanaVarSweepState<NormalizedDashboard> | null>(null)
  useEffect(() => {
    const seqId = ++varEvalSeqRef.current
    if (!dashData) {
      varSweepRef.current = null
      return () => {
        varEvalSeqRef.current += 1
      }
    }
    const queryVars = topologicalSortVariables(dashData.variables ?? []).filter(
      (v) => v.type === 'query',
    )
    if (queryVars.length === 0) {
      return () => {
        varEvalSeqRef.current += 1
      }
    }

    const sweep = createOrReuseVarSweep(
      varSweepRef.current,
      dashData,
      queryVars.map((variable) => variable.name),
    )
    varSweepRef.current = sweep
    const useVarNoCache = manualDashDataRef.current?.data === dashData

    let cancelled = false

    const evaluateAllQueryVars = async () => {
      const workingVars = buildSweepWorkingVars(varValues, sweep)

      for (const qv of queryVars) {
        if (cancelled || varEvalSeqRef.current !== seqId) return
        if (!sweep.remaining.has(qv.name)) continue
        setVarLoadingMap((prev) => ({ ...prev, [qv.name]: true }))
        try {
          const res = await getGrafanaVarValues({
            cluster,
            uid: dashData.uid,
            varName: qv.name,
            start: startSec,
            end: endSec,
            vars: workingVars,
            nocache: useVarNoCache || undefined,
          })
          if (cancelled || varEvalSeqRef.current !== seqId) return
          const opts = res.options ?? []
          const hasExplicitUrlVar = Boolean(urlState.urlVars[qv.name]?.length)
          const reconciled = sweep.selections.get(qv.name) ?? reconcileVariableSelection({
            variable: qv,
            options: opts,
            currentSelected: workingVars[qv.name] ?? [],
            hintNode: urlState.hintNode,
            hintIp: urlState.hintIp,
            hintPod: urlState.hintPod,
            hintKind: urlState.hintKind,
            applyHints: !hasExplicitUrlVar,
          })
          workingVars[qv.name] = reconciled
          recordSweepVarResolved(sweep, qv.name, reconciled)
          setVarOptionsMap((prev) => ({ ...prev, [qv.name]: opts }))
          setVarValues((prev) => ({ ...prev, [qv.name]: reconciled }))
        } catch {
          if (cancelled || varEvalSeqRef.current !== seqId) return
          sweep.remaining.delete(qv.name)
          // 单个变量拉取异常时保留归一化静态兜底 options，不阻塞面板查询
        } finally {
          if (!cancelled && varEvalSeqRef.current === seqId) {
            setVarLoadingMap((prev) => ({ ...prev, [qv.name]: false }))
          }
        }
      }

      if (!cancelled && varEvalSeqRef.current === seqId) {
        setVarsReady(true)
      }
    }

    void evaluateAllQueryVars()
    return () => {
      cancelled = true
      varEvalSeqRef.current += 1
    }
    // 全量求值未完成时，本轮用户选择重排剩余和受影响的变量。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [dashData, cluster, varSweepRevision])

  // 6. 自动刷新定时器（隐藏时挂起，回到前台时补刷）
  const autoRefreshScope = JSON.stringify([dashScopeKey, dashboardEnabled, viewMode, refreshSec])
  const lastAutoTickAtRef = useRef(0)
  const tryAutoRefresh = useEffectEvent((timerScope: string, fromTimer: boolean) => {
    if (timerScope !== autoRefreshScope) return false
    const now = performance.now()
    const rawElapsedMs = now - lastAutoTickAtRef.current
    const elapsedMs = fromTimer ? Math.max(rawElapsedMs, refreshSec * 1000) : rawElapsedMs
    const awaitingDashboard = dashboardApi.loading || !dashboardApi.error ||
      (isTransientError(dashboardApi.error) && !dashboardApi.circuitBroken)
    const manualDash = manualDashDataRef.current
    if (!shouldRunGrafanaAutoRefresh({
      elapsedMs,
      intervalMs: refreshSec * 1000,
      visible: document.visibilityState === 'visible',
      dashboardEnabled,
      manualGen: manualTick,
      settledDashboardManualGen: dashboardManualGenSettled,
      awaitingDashboard,
      manualVarsPending: manualDash?.gen === manualTick && (manualDash.data !== dashData || !varsReady),
      manualPanelsPending: manualPanelWork.hasPending(manualTick),
    })) return false

    lastAutoTickAtRef.current = now
    setWindowAnchorSec(Math.floor(Date.now() / 1000))
    setAutoTick((t) => t + 1)
    return true
  })

  useEffect(() => {
    if (refreshSec <= 0 || viewMode !== 'dashboard') return
    lastAutoTickAtRef.current = performance.now()

    // 暂缓时保留到期时间，由下一次周期或前台补刷合并触发。
    const schedule = () => window.setTimeout(() => {
      tryAutoRefresh(autoRefreshScope, true)
      timer = schedule()
    }, refreshSec * 1000)
    let timer = schedule()
    const onVisibilityChange = () => {
      if (tryAutoRefresh(autoRefreshScope, false)) {
        window.clearTimeout(timer)
        timer = schedule()
      }
    }
    document.addEventListener('visibilitychange', onVisibilityChange)

    return () => {
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', onVisibilityChange)
    }
  }, [refreshSec, viewMode, autoRefreshScope])

  // URL 同步辅助（保持局部更新，绝不触碰 AppContext.setNamespace）
  const syncUrlParams = useCallback(
    (patch: {
      uid?: string
      view?: 'dashboard' | 'catalog'
      range?: GrafanaRangePreset
      customRange?: [number, number] | null
      vars?: Record<string, string[]>
    }) => {
      const next = new URLSearchParams()
      const targetUid = patch.uid ?? activeUid
      if (targetUid) next.set('uid', targetUid)
      const targetView = patch.view ?? viewMode
      if (targetView === 'catalog') next.set('view', 'catalog')
      const targetRange = patch.range ?? rangePreset
      const targetCustom = patch.customRange !== undefined ? patch.customRange : customRangeMs
      if (targetRange === 'custom' && targetCustom) {
        next.set('from', String(targetCustom[0]))
        next.set('to', String(targetCustom[1]))
      } else if (targetRange !== '1h' && targetRange !== 'custom') {
        next.set('range', targetRange)
      }

      const targetVars = patch.vars ?? varValues
      if (dashData) {
        for (const v of dashData.variables ?? []) {
          if (v.hide === 2 || v.type === 'constant') continue
          const vals = targetVars[v.name] ?? []
          if (vals.length === 0) continue
          // 仅将有意义的当前选择写入 URL，支持分享深链与前进后退
          for (const item of vals) {
            next.append(`var-${v.name}`, item)
          }
        }
      }
      setSearchParams(next, { replace: true })
    },
    [activeUid, viewMode, rangePreset, customRangeMs, varValues, dashData, setSearchParams],
  )

  const handleSelectDashboard = useCallback(
    (uid: string) => {
      setSelectedUidOverride(uid)
      setViewMode('dashboard')
      const next = new URLSearchParams()
      next.set('uid', uid)
      if (rangePreset === 'custom' && customRangeMs) {
        next.set('from', String(customRangeMs[0]))
        next.set('to', String(customRangeMs[1]))
      } else if (rangePreset !== '1h' && rangePreset !== 'custom') {
        next.set('range', rangePreset)
      }
      setSearchParams(next, { replace: true })
    },
    [rangePreset, customRangeMs, setSearchParams],
  )

  const handleToggleFavorite = useCallback(
    (uid: string) => {
      setFavoriteUids(toggleFavoriteUid(uid, cluster))
    },
    [cluster],
  )

  const handleChangeVariable = useCallback(
    (varName: string, nextVals: string[]) => {
      const mergedVars = { ...varValues, [varName]: nextVals }
      setVarValues((prev) => ({ ...prev, [varName]: nextVals }))
      syncUrlParams({ vars: mergedVars })

      if (!dashData) return
      const downstreamQueryVars = getDownstreamVariables(dashData.variables ?? [], varName).filter(
        (v) => v.type === 'query',
      )
      if (!varsReady) {
        const sweep = varSweepRef.current
        if (sweep?.dashboard === dashData) {
          const { shouldRestartSweep } = applyUserChangeDuringVarSweep(
            sweep,
            varName,
            nextVals,
            downstreamQueryVars.map((variable) => variable.name),
          )
          if (shouldRestartSweep) {
            ++varEvalSeqRef.current
            setVarLoadingMap({})
            setVarSweepRevision((revision) => revision + 1)
          }
        }
        return
      }
      if (downstreamQueryVars.length === 0) return

      const seqId = ++varEvalSeqRef.current
      void (async () => {
        const working = { ...mergedVars }
        for (const dv of downstreamQueryVars) {
          if (varEvalSeqRef.current !== seqId) return
          setVarLoadingMap((prev) => ({ ...prev, [dv.name]: true }))
          try {
            const res = await getGrafanaVarValues({
              cluster,
              uid: dashData.uid,
              varName: dv.name,
              start: startSec,
              end: endSec,
              vars: working,
            })
            if (varEvalSeqRef.current !== seqId) return
            const opts = res.options ?? []
            const reconciled = reconcileVariableSelection({
              variable: dv,
              options: opts,
              currentSelected: working[dv.name] ?? [],
              applyHints: false,
            })
            working[dv.name] = reconciled
            setVarOptionsMap((prev) => ({ ...prev, [dv.name]: opts }))
            setVarValues((prev) => ({ ...prev, [dv.name]: reconciled }))
          } catch {
            /* 保留原选项 */
          } finally {
            if (varEvalSeqRef.current === seqId) {
              setVarLoadingMap((prev) => ({ ...prev, [dv.name]: false }))
            }
          }
        }
      })()
    },
    [varValues, syncUrlParams, dashData, cluster, startSec, endSec, varsReady],
  )

  const handleManualRefresh = useCallback(() => {
    setWindowAnchorSec(Math.floor(Date.now() / 1000))
    setManualTick((t) => t + 1)
  }, [])

  const externalToolbarUrl = useMemo(() => {
    const base =
      dashData?.externalDashboardUrl ||
      catalogApi.data?.externalUrl ||
      statusApi.data?.externalUrl ||
      ''
    return buildExternalUrlWithContext(base, {
      startSec,
      endSec,
      vars: varValues,
    })
  }, [dashData, catalogApi.data, statusApi.data, startSec, endSec, varValues])

  const initialBootLoading =
    (statusApi.loading && !statusApi.data) ||
    (!isGrafanaDisconnected && catalogApi.loading && !catalogApi.data)

  if (initialBootLoading) {
    return (
      <div className="cds-page-enter" style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
        <Card style={{ padding: '14px 16px' }}>
          <SkeletonBlock rows={2} />
        </Card>
        <div className="grafana-dashboard-grid">
          {Array.from({ length: 6 }).map((_, i) => (
            <div
              key={i}
              className="grafana-grid-item"
              style={{ gridColumn: i < 2 ? 'span 12' : 'span 6' }}
            >
              <Card style={{ height: 180 }}>
                <SkeletonBlock rows={4} />
              </Card>
            </div>
          ))}
        </div>
      </div>
    )
  }

  if (statusApi.error && !statusApi.data) {
    return <ErrorState message={statusApi.error} />
  }

  // 目标集群未部署 Grafana 或连通异常时展示诚实诊断卡（不弹全局报错 Toast）
  if (statusApi.data && !statusApi.data.connected) {
    return (
      <div className="cds-page-enter">
        <Card style={{ padding: '32px 24px' }}>
          <EmptyState
            title="当前集群暂未检测到可用的 Grafana 服务"
            hint={
              statusApi.data.error ||
              '后端已自动扫描 prometheus/prom-grafana、prometheus/vm-grafana 与 vmks/vmks-grafana 服务'
            }
            action={
              <CdsButton icon={<RotateCw size="1em" aria-hidden="true" />} onClick={handleManualRefresh}>
                重新探测
              </CdsButton>
            }
          />
        </Card>
      </div>
    )
  }

  if (catalogApi.error && !catalogApi.data) {
    return <ErrorState message={catalogApi.error} />
  }

  const nginxAnalyticsHref = buildGrafanaToNginxAnalyticsHref(rangePreset, customRangeMs)
  const showNginxAnalyticsBanner =
    viewMode === 'dashboard' &&
    (activeUid.toLowerCase() === 'nginx-starsl' || isClickHouseNginxDashboard(dashData))

  return (
    <div className="cds-page-enter">
      <GrafanaToolbar
        status={statusApi.data}
        folders={folders}
        dashboards={dashboards}
        activeUid={activeUid}
        activeDashboard={dashData}
        favoriteUids={favoriteUids}
        viewMode={viewMode}
        rangePreset={rangePreset}
        customRangeMs={customRangeMs}
        refreshSec={refreshSec}
        refreshing={statusApi.loading || catalogApi.loading || dashboardApi.loading}
        externalUrl={externalToolbarUrl}
        variables={dashData?.variables ?? []}
        varOptionsMap={varOptionsMap}
        varValues={varValues}
        varLoadingMap={varLoadingMap}
        onSelectDashboard={handleSelectDashboard}
        onToggleFavorite={handleToggleFavorite}
        onToggleViewMode={(next) => {
          setViewMode(next)
          syncUrlParams({ view: next })
        }}
        onChangeRangePreset={(preset) => {
          setCustomRangeMs(null)
          setRangePreset(preset)
          setWindowAnchorSec(Math.floor(Date.now() / 1000))
          syncUrlParams({ range: preset, customRange: null })
        }}
        onChangeCustomRange={(rangeMs) => {
          if (rangeMs) {
            setCustomRangeMs(rangeMs)
            setRangePreset('custom')
            syncUrlParams({ range: 'custom', customRange: rangeMs })
          } else {
            setCustomRangeMs(null)
            setRangePreset('1h')
            setWindowAnchorSec(Math.floor(Date.now() / 1000))
            syncUrlParams({ range: '1h', customRange: null })
          }
        }}
        onChangeRefreshSec={setRefreshSec}
        onManualRefresh={handleManualRefresh}
        onChangeVariable={handleChangeVariable}
      />

      {showNginxAnalyticsBanner && (
        <Card
          style={{
            padding: '10px 16px',
            marginBottom: 14,
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 12,
            flexWrap: 'wrap',
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 10, minWidth: 0 }}>
            <span
              style={{
                width: 26,
                height: 26,
                borderRadius: 8,
                background: 'var(--cds-surface-3)',
                color: 'var(--cds-interact)',
                display: 'inline-flex',
                alignItems: 'center',
                justifyContent: 'center',
                fontSize: 13,
                flexShrink: 0,
              }}
            >
              <ChartLine size="1em" aria-hidden="true" />
            </span>
            <span style={{ fontSize: 13, color: 'var(--cds-text-secondary)' }}>
              已内置 KubeZhiwei 原生
              <span style={{ fontWeight: 600, color: 'var(--cds-text-primary)', margin: '0 4px' }}>
                Nginx 流量分析
              </span>
              大盘（直连 ClickHouse <Mono style={{ fontSize: 12 }}>nginxlogs.nginx_access</Mono>，免插件变换且支持网关 / 上游 / 接口 / 访客 IP 一键下钻）
            </span>
          </div>
          <CdsButton
            variant="primary"
            size="xs"
            icon={<ChartLine size="1em" aria-hidden="true" />}
            onClick={() => navigate(nginxAnalyticsHref)}
          >
            前往原生 Nginx 流量分析 ↗
          </CdsButton>
        </Card>
      )}

      {viewMode === 'catalog' || dashboards.length === 0 ? (
        dashboards.length === 0 ? (
          <Card>
            <EmptyState
              title="当前 Grafana 实例中暂无已注册的监控大盘"
              hint={statusApi.data?.service ? `已连接服务：${statusApi.data.service}` : undefined}
            />
          </Card>
        ) : (
          <GrafanaCatalogView
            folders={folders}
            dashboards={dashboards}
            activeUid={activeUid}
            favoriteUids={favoriteUids}
            externalBaseUrl={catalogApi.data?.externalUrl || statusApi.data?.externalUrl || ''}
            onSelectDashboard={handleSelectDashboard}
            onToggleFavorite={handleToggleFavorite}
          />
        )
      ) : dashboardApi.loading && !dashData ? (
        <div className="grafana-dashboard-grid">
          {Array.from({ length: 6 }).map((_, i) => (
            <div
              key={i}
              className="grafana-grid-item"
              style={{ gridColumn: i < 2 ? 'span 12' : 'span 6' }}
            >
              <Card style={{ height: 210 }}>
                <SkeletonBlock rows={5} />
              </Card>
            </div>
          ))}
        </div>
      ) : dashboardApi.error && !dashData ? (
        <ErrorState
          message={dashboardApi.error}
          retry={dashboardApi.retry}
          retryingInSec={dashboardApi.retryingInSec}
          retryAttempt={dashboardApi.retryAttempt}
        />
      ) : !dashData ? (
        <Card>
          <EmptyState title="未找到指定的监控大盘" />
        </Card>
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
          {dashboardApi.error && (
            <ErrorState
              message={`当前显示上次加载的大盘。${dashboardApi.error}`}
              retry={dashboardApi.retry}
              retryingInSec={dashboardApi.retryingInSec}
              retryAttempt={dashboardApi.retryAttempt}
            />
          )}
          {(dashData.sections ?? []).map((sec) => (
            <DashboardSectionBlock
              key={sec.id}
              cluster={cluster}
              dashboardUid={dashData.uid}
              section={sec}
              isOpen={sec.title === '' ? true : (sectionOpenMap[sec.id] ?? !sec.collapsed)}
              onToggle={() =>
                setSectionOpenMap((prev) => ({
                  ...prev,
                  [sec.id]: !(prev[sec.id] ?? !sec.collapsed),
                }))
              }
              varsReady={panelVarsReady}
              vars={varValues}
              startSec={startSec}
              endSec={endSec}
              stepSec={stepSec}
              refreshTick={refreshTick}
              manualGen={manualTick}
              manualPanelWork={manualPanelWork}
              queryPool={queryPool}
              nginxAnalyticsHref={nginxAnalyticsHref}
            />
          ))}
        </div>
      )}
    </div>
  )
}

function DashboardSectionBlock({
  cluster,
  dashboardUid,
  section,
  isOpen,
  onToggle,
  varsReady,
  vars,
  startSec,
  endSec,
  stepSec,
  refreshTick,
  manualGen,
  manualPanelWork,
  queryPool,
  nginxAnalyticsHref,
}: {
  cluster: string
  dashboardUid: string
  section: NormalizedSection
  isOpen: boolean
  onToggle: () => void
  varsReady: boolean
  vars: Record<string, string[]>
  startSec: number
  endSec: number
  stepSec: number
  refreshTick: number
  manualGen: number
  manualPanelWork: GrafanaManualPanelWork
  queryPool: ReturnType<typeof createConcurrencyPool>
  nginxAnalyticsHref: string
}) {
  const connectGroup = `grafana-sync-${cluster || 'default'}-${dashboardUid}`
  const sectionTitle = useMemo(
    () => interpolateTextVariables(section.title || '', vars),
    [section.title, vars],
  )
  const panels = useMemo(() => section.panels ?? [], [section.panels])
  const gridLayout = useMemo(() => computeSectionGridLayout(panels), [panels])

  if (panels.length === 0 && !sectionTitle) {
    return null
  }

  // 首屏未分组面板直接渲染 24 列网格，不套组头
  if (!sectionTitle) {
    return (
      <div className="grafana-dashboard-grid">
        {panels.map((p) => (
          <GrafanaPanelCard
            key={p.id}
            cluster={cluster}
            dashboardUid={dashboardUid}
            connectGroup={connectGroup}
            panel={p}
            placement={gridLayout.get(p.id)}
            sectionOpen
            varsReady={varsReady}
            vars={vars}
            startSec={startSec}
            endSec={endSec}
            stepSec={stepSec}
            refreshTick={refreshTick}
            manualGen={manualGen}
            manualPanelWork={manualPanelWork}
            queryPool={queryPool}
            nginxAnalyticsHref={nginxAnalyticsHref}
          />
        ))}
      </div>
    )
  }

  // 具名 Row 分组：使用 .cds-grid-collapse 无抖动折叠，且折叠态挂起面板网络请求
  const activeVarPreview = Object.entries(vars)
    .filter(([, vals]) => vals.length === 1 && vals[0] !== ALL_VAR_SENTINEL)
    .slice(0, 2)

  return (
    <div>
      <button
        type="button"
        onClick={onToggle}
        style={{
          width: '100%',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 10,
          padding: '8px 12px',
          borderRadius: 8,
          border: 'none',
          background: 'var(--cds-surface-2)',
          color: 'var(--cds-text-primary)',
          boxShadow: 'var(--cds-panel-shadow)',
          cursor: 'pointer',
          marginBottom: isOpen ? 10 : 0,
          textAlign: 'left',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
          {isOpen ? (
            <ChevronDown size={11} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />
          ) : (
            <ChevronRight size={11} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />
          )}
          <span style={{ fontSize: 13, fontWeight: 600 }}>{sectionTitle}</span>
          <Badge size="sm">
            <Mono style={{ fontSize: 11 }}>{panels.length} 面板</Mono>
          </Badge>
        </div>

        {!isOpen && activeVarPreview.length > 0 && (
          <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            {activeVarPreview.map(([k, vals]) => (
              <span key={k} style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                {k}=<Mono style={{ fontSize: 11 }}>{vals[0]}</Mono>
              </span>
            ))}
          </div>
        )}
      </button>

      <div className="cds-grid-collapse" data-open={isOpen ? 'true' : 'false'}>
        <div className="cds-grid-collapse-inner">
          {panels.length > 0 && (
            <div className="grafana-dashboard-grid" style={{ paddingTop: 2 }}>
              {panels.map((p) => (
                <GrafanaPanelCard
                  key={p.id}
                  cluster={cluster}
                  dashboardUid={dashboardUid}
                  connectGroup={connectGroup}
                  panel={p}
                  placement={gridLayout.get(p.id)}
                  sectionOpen={isOpen}
                  varsReady={varsReady}
                  vars={vars}
                  startSec={startSec}
                  endSec={endSec}
                  stepSec={stepSec}
                  refreshTick={refreshTick}
                  manualGen={manualGen}
                  manualPanelWork={manualPanelWork}
                  queryPool={queryPool}
                  nginxAnalyticsHref={nginxAnalyticsHref}
                />
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
