// 统一日志探索器工作台 —— 跨引擎 K8s 日志检索、Facets 钻取、时序缩放、AI NLQ/摘要、Patterns/Analytics 与 Live Tail
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useApp } from '../context/AppContext'
import { SplitWorkbench } from '../components/ui'
import { useMessage } from '../components/ui/use-message'
import {
  askLogsNlq, buildLogsTailWsUrl, createLogSavedView, deleteLogSavedView, downloadLogsExport, getLogSavedViews, getLogsMeta,
  getUnifiedLogsAnalytics, getUnifiedLogsFacets, getUnifiedLogsFields, getUnifiedLogsHistogram,
  getUnifiedLogsPatterns, queryUnifiedLogs, summarizeUnifiedLogs, updateLogSavedView,
} from '../api/logs'
import { queryLogContext } from '../api/k8s'
import type {
  LogPatternItem,
  LogSavedView, LogSavedViewInput, LogTailFrame,
  LogTimePreset, LogViewMode, UnifiedFacetValue, UnifiedLogEntry, UnifiedLogMeta,
} from '../api/logsTypes'
import {
  formatFreeTextTerm, legacyParamsToUnifiedQuery, parseLogQueryDsl, serializeChipsAndText,
} from '../lib/logQueryDsl'
import { compareRfc3339Nano } from '../lib/keywordExpr'
import { copyTextToClipboard } from '../lib/clipboard'
import { LogSavedViewsMenu } from './logs/LogSavedViewsMenu'
import type { LogAiExportConfirmPayload } from './logs/LogAiActionCard'
import { LogTopBar } from './logs/LogTopBar'
import { LogNlqBanner } from './logs/LogNlqBanner'
import { LogFacetsSidebar } from './logs/LogFacetsSidebar'
import { LogHistogramChart } from './logs/LogHistogramChart'
import { DEFAULT_LOG_COLUMNS, getLogEntryKey, type LogLineMode, LogTableView } from './logs/LogTableView'
import { LogSideInspector } from './logs/LogSideInspector'
import { LogPatternInspector, LogPatternsView } from './logs/LogPatternsView'
import { LogAnalyticsView } from './logs/LogAnalyticsView'
import { useInlineContextMap } from './logs/useInlineContextMap'
import {
  BUILTIN_COLS, VALID_PRESETS,
  buildSearchMatchers, buildUrlSearchParams, computeRangeBounds,
  createAiState, createDefaultAnalytics, createDefaultNav, createExploreState, createTailState,
  getUnifiedStreamKey, mapContextEntries, mergeFieldValueHits, mergeLogEntries, mutateFacetInDsl, negateDslExpr,
  type AiState, type AnalyticsCfg, type ExploreState, type NavState, type NlqSnapshot, type TailState, type ZoomRestore,
} from './logs/logExplorerModel'

const HISTOGRAM_VISIBLE_KEY = 'kubea_logs_histogram_visible'
const LINE_MODE_KEY = 'kubea_logs_line_mode'

function readHistogramVisible(): boolean {
  try {
    return localStorage.getItem(HISTOGRAM_VISIBLE_KEY) !== 'false'
  } catch {
    return true
  }
}

function readLineMode(): LogLineMode {
  try {
    const raw = localStorage.getItem(LINE_MODE_KEY)
    if (raw === 'single' || raw === 'clamp3' || raw === 'wrap') return raw
  } catch {
    /* ignore */
  }
  return 'single'
}

export function Logs() {
  const { cluster } = useApp()
  const message = useMessage()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const [initialParsed] = useState(() => legacyParamsToUnifiedQuery(searchParams))

  const [query, setQuery] = useState(initialParsed.query)
  const [committedQuery, setCommittedQuery] = useState(initialParsed.query)
  const [nav, setNav] = useState<NavState>(() => ({
    range: initialParsed.range, start: initialParsed.start, end: initialParsed.end, zoom: null,
    viewMode: initialParsed.viewMode, columns: initialParsed.columns.length > 0 ? initialParsed.columns : DEFAULT_LOG_COLUMNS,
    limit: initialParsed.limit, ctxSize: initialParsed.inlineContextSize, sortAsc: false,
  }))
  const [queryRunId, setQueryRunId] = useState(0)
  const [meta, setMeta] = useState<UnifiedLogMeta | null>(null)
  const [savedViews, setSavedViews] = useState<LogSavedView[]>([])
  const [savedViewsLoading, setSavedViewsLoading] = useState(false)
  const [viewsWarning, setViewsWarning] = useState<string | undefined>(undefined)
  const [activeViewId, setActiveViewId] = useState<string | undefined>(undefined)
  const [facetsCollapsed, setFacetsCollapsed] = useState(false)
  const [histogramVisible, setHistogramVisible] = useState<boolean>(readHistogramVisible)
  const [lineMode, setLineMode] = useState<LogLineMode>(readLineMode)
  const [explore, setExplore] = useState<ExploreState>(() => createExploreState(initialParsed.viewMode))
  const [tail, setTail] = useState<TailState>(createTailState)
  const [ai, setAi] = useState<AiState>(createAiState)
  const [aiExporting, setAiExporting] = useState(false)
  const [analyticsCfg, setAnalyticsCfg] = useState<AnalyticsCfg>(createDefaultAnalytics)
  const [selectedEntry, setSelectedEntry] = useState<UnifiedLogEntry | null>(null)
  const [selectedPattern, setSelectedPattern] = useState<LogPatternItem | null>(null)
  const [inspectorMaximized, setInspectorMaximized] = useState(false)

  // ===== 渲染期同步重置集群级状态（杜绝跨集群切入残留旧日志或旧上下文） =====
  const [prevCluster, setPrevCluster] = useState(cluster)
  if (prevCluster !== cluster) {
    setPrevCluster(cluster); setQuery(''); setCommittedQuery(''); setNav(createDefaultNav())
    setMeta(null); setActiveViewId(undefined); setAnalyticsCfg(createDefaultAnalytics())
    setExplore(createExploreState('list')); setTail(createTailState()); setAi(createAiState())
    setSelectedEntry(null); setSelectedPattern(null); setInspectorMaximized(false); setQueryRunId((n) => n + 1)
  }

  const requestSeqRef = useRef(0), viewSeqRef = useRef(0), tailPausedRef = useRef(false)
  const lastBoundsRef = useRef<{ start?: string; end?: string }>({})
  const tailBufferRef = useRef<UnifiedLogEntry[]>([])
  const limitRef = useRef(nav.limit)
  const initialClusterRef = useRef<string | null>(cluster)
  const preTailSortAscRef = useRef(false)
  useEffect(() => { limitRef.current = nav.limit }, [nav.limit])

  const sortedEntries = useMemo(
    () => explore.entries.toSorted((a, b) => (nav.sortAsc ? compareRfc3339Nano(a.timestamp, b.timestamp) : compareRfc3339Nano(b.timestamp, a.timestamp))),
    [explore.entries, nav.sortAsc],
  )
  const sortedHits = useMemo(() => sortedEntries.map((entry, idx) => ({ key: `${getLogEntryKey(entry)}#${idx}`, entry })), [sortedEntries])

  const fetchInlineContext = useCallback(async (entry: UnifiedLogEntry, count: number, occurrence?: number) => {
    const common = { anchor_ts: entry.timestamp, anchor_msg: entry.message, anchor_occurrence: occurrence, before: count, after: count }
    if (!entry.namespace || !entry.pod) return { entries: [], anchor_index: -1 }
    const res = await queryLogContext({ cluster }, { namespace: entry.namespace, pod: entry.pod, container: entry.container || undefined, ...common })
    return { anchor_index: res.anchor_index ?? -1, entries: mapContextEntries(entry, res.entries ?? []) }
  }, [cluster])

  const inlineCtx = useInlineContextMap<UnifiedLogEntry>({
    enabled: nav.viewMode === 'list' && nav.ctxSize > 0, contextSize: nav.ctxSize,
    sortedHits, sortAsc: nav.sortAsc, resetToken: `${cluster}-${queryRunId}`, getStreamKey: getUnifiedStreamKey, fetchContext: fetchInlineContext,
  })

  const searchMatchers = useMemo(() => buildSearchMatchers(committedQuery), [committedQuery])
  const availableColumns = useMemo(() => {
    const seen = new Set<string>(), out: string[] = []
    for (const f of explore.fields) {
      const norm = f.name === 'ns' ? 'namespace' : f.name
      const col = BUILTIN_COLS.has(norm) || norm.startsWith('@') ? norm : `@${norm}`
      if (!seen.has(col)) { seen.add(col); out.push(col) }
    }
    return out
  }, [explore.fields])

  const syncUrl = useCallback((qOv?: string, navOv?: Partial<NavState>) => {
    const next = buildUrlSearchParams(qOv ?? query, navOv ? { ...nav, ...navOv } : nav)
    setSearchParams(next, { replace: true })
    return next
  }, [nav, query, setSearchParams])

  const fetchSubView = useCallback(async (targetView: LogViewMode, qVal: string, bounds: { start?: string; end?: string }, aCfg: AnalyticsCfg) => {
    if (targetView === 'list') return
    if (targetView === 'analytics' && aCfg.metric === 'uniq' && !aCfg.metricField.trim()) { setExplore((p) => ({ ...p, analyticsLoading: false })); return }
    const vSeq = ++viewSeqRef.current, isPat = targetView === 'patterns'
    setExplore((p) => (isPat ? { ...p, patternsLoading: true, patternsError: null } : { ...p, analyticsLoading: true, analyticsError: null }))
    try {
      if (isPat) {
        const res = await getUnifiedLogsPatterns({ cluster, q: qVal || undefined, start: bounds.start, end: bounds.end })
        if (vSeq === viewSeqRef.current) setExplore((p) => ({ ...p, patterns: res, patternsLoading: false }))
      } else {
        const res = await getUnifiedLogsAnalytics({
          cluster, q: qVal || undefined, start: bounds.start, end: bounds.end, chart_type: aCfg.chartType,
          group_by: aCfg.groupBy, metric: aCfg.metric, metric_field: aCfg.metric === 'uniq' ? aCfg.metricField.trim() || undefined : undefined, limit: aCfg.limit,
        })
        if (vSeq === viewSeqRef.current) setExplore((p) => ({ ...p, analytics: res, analyticsLoading: false }))
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : (isPat ? '模式聚类查询失败' : '统计聚合查询失败')
      if (vSeq === viewSeqRef.current) setExplore((p) => (isPat ? { ...p, patternsLoading: false, patternsError: msg } : { ...p, analyticsLoading: false, analyticsError: msg }))
    }
  }, [cluster])

  const runExplorerQuery = useCallback(async (opts?: {
    query?: string; range?: LogTimePreset; start?: string; end?: string; limit?: number
    viewMode?: LogViewMode; analytics?: AnalyticsCfg; skipPreLoading?: boolean
  }) => {
    const qVal = (opts?.query ?? query).trim(), lVal = opts?.limit ?? nav.limit, vVal = opts?.viewMode ?? nav.viewMode, aVal = opts?.analytics ?? analyticsCfg
    const bounds = computeRangeBounds(opts?.range ?? nav.range, opts?.start ?? nav.start, opts?.end ?? nav.end)
    lastBoundsRef.current = bounds
    const seq = ++requestSeqRef.current
    const base = { cluster, q: qVal || undefined, start: bounds.start, end: bounds.end }
    if (!opts?.skipPreLoading) {
      setCommittedQuery(qVal); setQueryRunId((n) => n + 1)
      setExplore((p) => ({
        ...p, loading: true, histLoading: true, facetsLoading: true, queryError: null, fieldValuesCache: {},
        patternsLoading: vVal === 'patterns' ? true : p.patternsLoading, patternsError: vVal === 'patterns' ? null : p.patternsError,
        analyticsLoading: vVal === 'analytics' ? true : p.analyticsLoading, analyticsError: vVal === 'analytics' ? null : p.analyticsError,
      }))
      if (tail.active) { tailBufferRef.current = []; setTail((p) => ({ ...p, bufferedCount: 0, connected: false })) }
    }
    const [qRes, hRes, fRes, fdRes, pRes, aRes] = await Promise.allSettled([
      queryUnifiedLogs({ ...base, limit: lVal }),
      getUnifiedLogsHistogram({ ...base, buckets: 30 }),
      getUnifiedLogsFacets({ ...base, limit: 10 }),
      getUnifiedLogsFields({ ...base, limit: 50 }),
      vVal === 'patterns' ? getUnifiedLogsPatterns(base) : Promise.resolve(null),
      vVal === 'analytics' && !(aVal.metric === 'uniq' && !aVal.metricField.trim()) ? getUnifiedLogsAnalytics({
        ...base, chart_type: aVal.chartType, group_by: aVal.groupBy, metric: aVal.metric,
        metric_field: aVal.metric === 'uniq' ? aVal.metricField.trim() || undefined : undefined, limit: aVal.limit,
      }) : Promise.resolve(null),
    ])
    if (seq !== requestSeqRef.current) return
    const qOk = qRes.status === 'fulfilled' ? qRes.value : null, hOk = hRes.status === 'fulfilled' ? hRes.value : null
    const fOk = fRes.status === 'fulfilled' ? fRes.value : null, fdOk = fdRes.status === 'fulfilled' ? fdRes.value : null
    const pOk = pRes.status === 'fulfilled' ? pRes.value : null, aOk = aRes.status === 'fulfilled' ? aRes.value : null
    setExplore((prev) => ({
      ...prev,
      entries: qOk?.entries ?? [], hasMore: Boolean(qOk?.has_more), nextCursor: qOk?.next_cursor ?? '',
      tookMs: qOk ? qOk.took_ms : prev.tookMs, backend: qOk?.backend ?? prev.backend, warnings: qOk?.warnings ?? prev.warnings,
      queryError: qRes.status === 'rejected' ? (qRes.reason instanceof Error ? qRes.reason.message : '统一日志查询失败') : null,
      loading: false, histLoading: false, facetsLoading: false,
      buckets: hOk?.buckets ?? prev.buckets, histTotal: hOk?.total ?? prev.histTotal, histAccuracy: hOk?.accuracy ?? prev.histAccuracy,
      facets: fOk?.facets ?? prev.facets, outliers: fOk?.outliers ?? prev.outliers,
      facetsAccuracy: fOk?.accuracy ?? prev.facetsAccuracy, facetsSampleSize: fOk?.sample_size ?? prev.facetsSampleSize,
      fields: fdOk?.fields ?? prev.fields,
      patterns: vVal === 'patterns' && pOk ? pOk : prev.patterns,
      patternsError: vVal === 'patterns' && pRes.status === 'rejected' ? (pRes.reason instanceof Error ? pRes.reason.message : '模式聚类查询失败') : (vVal === 'patterns' ? null : prev.patternsError),
      patternsLoading: vVal === 'patterns' ? false : prev.patternsLoading,
      analytics: vVal === 'analytics' && aOk ? aOk : prev.analytics,
      analyticsError: vVal === 'analytics' && aRes.status === 'rejected' ? (aRes.reason instanceof Error ? aRes.reason.message : '统计聚合查询失败') : (vVal === 'analytics' ? null : prev.analyticsError),
      analyticsLoading: vVal === 'analytics' ? false : prev.analyticsLoading,
    }))
  }, [analyticsCfg, cluster, nav.end, nav.limit, nav.range, nav.start, nav.viewMode, query, tail.active])

  useEffect(() => {
    let cancelled = false
    const isInitial = cluster === initialClusterRef.current
    if (!isInitial) initialClusterRef.current = null
    const initNav: NavState = isInitial
      ? { range: initialParsed.range, start: initialParsed.start, end: initialParsed.end, zoom: null, viewMode: initialParsed.viewMode, columns: initialParsed.columns.length > 0 ? initialParsed.columns : DEFAULT_LOG_COLUMNS, limit: initialParsed.limit, ctxSize: initialParsed.inlineContextSize, sortAsc: false }
      : createDefaultNav()
    const initQ = isInitial ? initialParsed.query : ''
    const boot = async () => {
      const [metaRes, viewsRes] = await Promise.allSettled([getLogsMeta(cluster), getLogSavedViews()])
      if (cancelled) return
      if (metaRes.status === 'fulfilled') setMeta(metaRes.value)
      if (viewsRes.status === 'fulfilled') { setSavedViews(viewsRes.value.views ?? []); setViewsWarning(viewsRes.value.persistence_warning) }
      if (isInitial && initialParsed.hasDeepLink) setSearchParams(buildUrlSearchParams(initQ, initNav), { replace: true })
      else if (!isInitial) setSearchParams({}, { replace: true })
      await runExplorerQuery({ query: initQ, range: initNav.range, start: initNav.start, end: initNav.end, limit: initNav.limit, viewMode: initNav.viewMode, skipPreLoading: true })
    }
    void boot()
    return () => { cancelled = true }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [cluster])

  useEffect(() => {
    if (!tail.active) return
    let closed = false
    let ws: WebSocket | null = null
    void buildLogsTailWsUrl({ cluster, q: committedQuery, tail_lines: 100 })
      .then((wsUrl) => {
        if (closed) return
        ws = new WebSocket(wsUrl)
        ws.onopen = () => { if (!closed) setTail((p) => ({ ...p, connected: true })) }
        ws.onmessage = (ev) => {
          if (closed) return
          try {
            const frame = JSON.parse(String(ev.data)) as LogTailFrame
            if (frame.type === 'status') setTail((p) => ({ ...p, mode: frame.mode ?? p.mode, connected: true }))
            else if (frame.type === 'entries' && frame.entries?.length) {
              if (tailPausedRef.current) {
                tailBufferRef.current = [...tailBufferRef.current, ...frame.entries].slice(-1000)
                setTail((p) => ({ ...p, bufferedCount: tailBufferRef.current.length }))
              } else {
                const incoming = frame.entries
                setExplore((p) => ({ ...p, entries: mergeLogEntries(p.entries, incoming, Math.max(limitRef.current, 1000)) }))
              }
            } else if (frame.type === 'error' && frame.message) message.warning(frame.message)
          } catch { /* ignore malformed WS frame */ }
        }
        ws.onerror = () => { if (!closed) setTail((p) => ({ ...p, connected: false })) }
        ws.onclose = () => { if (!closed) setTail((p) => ({ ...p, connected: false })) }
      })
      .catch((err) => {
        if (closed) return
        setTail((p) => ({ ...p, connected: false }))
        message.error((err as Error).message || '实时日志鉴权失败')
      })
    return () => { closed = true; ws?.close() }
  }, [cluster, committedQuery, message, tail.active])

  const applyQueryAndRun = (nextQ: string, nextView?: LogViewMode) => {
    const v = nextView ?? nav.viewMode
    setQuery(nextQ); if (nextView) setNav((p) => ({ ...p, viewMode: nextView }))
    setSelectedPattern(null); syncUrl(nextQ, { viewMode: v }); void runExplorerQuery({ query: nextQ, viewMode: v })
  }

  const applyRangeAndRun = (range: LogTimePreset, start: string, end: string, zoom: ZoomRestore | null) => {
    setNav((p) => ({ ...p, range, start, end, zoom })); syncUrl(undefined, { range, start, end }); void runExplorerQuery({ range, start, end })
  }

  const runSummarizeWithParams = async (qVal: string, bounds: { start?: string; end?: string }) => {
    setAi((p) => ({ ...p, summarizeLoading: true }))
    try {
      const res = await summarizeUnifiedLogs({ cluster, q: qVal, start: bounds.start, end: bounds.end })
      setAi((p) => ({ ...p, summarizeLoading: false, summaryResult: res }))
    } catch (err) {
      setAi((p) => ({ ...p, summarizeLoading: false })); message.error(err instanceof Error ? err.message : 'AI 报错摘要生成失败')
    }
  }

  const handleAskAi = async (prompt: string) => {
    const snapshot: NlqSnapshot = { query, range: nav.range, start: nav.start, end: nav.end, viewMode: nav.viewMode }
    setAi((p) => ({ ...p, nlqLoading: true }))
    try {
      const res = await askLogsNlq({ cluster, prompt, current_query: query, current_range: nav.range, current_view: nav.viewMode })
      const tr = res.time_range, p = tr?.preset as LogTimePreset | undefined
      const isCustom = Boolean(tr && (p === 'custom' || (!p && tr.start && tr.end)))
      const nextRange = tr ? (isCustom ? 'custom' : p && VALID_PRESETS.has(p) ? p : snapshot.range) : snapshot.range
      const nextStart = tr ? (isCustom ? (tr.start ?? '') : '') : snapshot.start, nextEnd = tr ? (isCustom ? (tr.end ?? '') : '') : snapshot.end
      const action = res.action ?? 'query'
      const nextView: LogViewMode = action === 'query' ? (res.view_mode ?? snapshot.viewMode) : 'list'
      const nextAna: AnalyticsCfg = res.analytics ? {
        chartType: res.analytics.chart_type ?? analyticsCfg.chartType, groupBy: res.analytics.group_by?.length ? res.analytics.group_by : analyticsCfg.groupBy,
        metric: res.analytics.metric ?? analyticsCfg.metric, metricField: res.analytics.metric_field ?? analyticsCfg.metricField, limit: analyticsCfg.limit,
      } : analyticsCfg
      setAi((p0) => ({ ...p0, nlqLoading: false, nlqPrevious: snapshot, nlqResult: res }))
      setQuery(res.query ?? ''); setNav((p0) => ({ ...p0, range: nextRange, start: nextStart, end: nextEnd, zoom: tr ? null : p0.zoom, viewMode: nextView }))
      if (res.analytics) setAnalyticsCfg(nextAna)
      setSelectedEntry(null); setSelectedPattern(null); setInspectorMaximized(false)
      syncUrl(res.query ?? '', { range: nextRange, start: nextStart, end: nextEnd, viewMode: nextView })
      void runExplorerQuery({ query: res.query ?? '', range: nextRange, start: nextStart, end: nextEnd, viewMode: nextView, analytics: nextAna })
      if (action === 'summarize') {
        void runSummarizeWithParams(res.query ?? '', computeRangeBounds(nextRange, nextStart, nextEnd))
      }
    } catch (err) {
      setAi((p0) => ({ ...p0, nlqLoading: false })); message.error(err instanceof Error ? err.message : 'AI 查询转换失败')
    }
  }

  const handleConfirmAiExport = async (payload: LogAiExportConfirmPayload) => {
    if (aiExporting) return
    setAiExporting(true)
    try {
      const b = lastBoundsRef.current.start && lastBoundsRef.current.end ? lastBoundsRef.current : computeRangeBounds(nav.range, nav.start, nav.end)
      await downloadLogsExport({ cluster, q: committedQuery || undefined, start: b.start, end: b.end, format: payload.format, order: payload.order, limit: payload.limit, filename: payload.filename })
      message.success(`已开始流式导出日志 (.${payload.format})`)
    } catch (err) {
      message.error(err instanceof Error ? err.message : '日志导出失败')
    } finally { setAiExporting(false) }
  }

  const handleUndoNlq = () => {
    if (!ai.nlqPrevious) return
    const s = ai.nlqPrevious
    setAi((p) => ({ ...p, nlqResult: null, nlqPrevious: null }))
    setQuery(s.query); setNav((p) => ({ ...p, range: s.range, start: s.start, end: s.end, viewMode: s.viewMode }))
    syncUrl(s.query, { range: s.range, start: s.start, end: s.end, viewMode: s.viewMode })
    void runExplorerQuery({ query: s.query, range: s.range, start: s.start, end: s.end, viewMode: s.viewMode })
  }

  const handleSummarizeErrors = async () => {
    const b = lastBoundsRef.current.start && lastBoundsRef.current.end ? lastBoundsRef.current : computeRangeBounds(nav.range, nav.start, nav.end)
    await runSummarizeWithParams(committedQuery, b)
  }

  const mutateSavedView = async (fn: () => Promise<{ warning?: string }>) => {
    setSavedViewsLoading(true)
    try { const { warning } = await fn(); if (warning) { setViewsWarning(warning); message.warning(warning) } }
    finally { setSavedViewsLoading(false) }
  }

  const handleToggleLiveTail = () => {
    if (tail.active) { tailPausedRef.current = false; tailBufferRef.current = []; setTail(createTailState()); setNav((p) => ({ ...p, sortAsc: preTailSortAscRef.current })); return }
    const qVal = query.trim(); setCommittedQuery(qVal); preTailSortAscRef.current = nav.sortAsc
    if (nav.viewMode !== 'list') { setSelectedPattern(null); syncUrl(qVal, { viewMode: 'list' }) }
    setNav((p) => ({ ...p, viewMode: 'list', sortAsc: true }))
    tailPausedRef.current = false; tailBufferRef.current = []
    setTail({ active: true, paused: false, mode: undefined, connected: false, bufferedCount: 0 })
  }

  const handleToggleLivePause = () => {
    if (tail.paused) {
      tailPausedRef.current = false
      const buffered = tailBufferRef.current; tailBufferRef.current = []
      setTail((p) => ({ ...p, paused: false, bufferedCount: 0 }))
      if (buffered.length > 0) setExplore((p) => ({ ...p, entries: mergeLogEntries(p.entries, buffered, Math.max(nav.limit, 1000)) }))
      return
    }
    tailPausedRef.current = true; setTail((p) => ({ ...p, paused: true }))
  }

  const handleLoadMore = async () => {
    if (explore.loadingMore || !explore.hasMore || !explore.nextCursor) return
    const seq = requestSeqRef.current
    setExplore((p) => ({ ...p, loadingMore: true }))
    try {
      const b = lastBoundsRef.current
      const resp = await queryUnifiedLogs({ cluster, q: committedQuery || undefined, start: b.start, end: b.end, limit: nav.limit, cursor: explore.nextCursor })
      if (seq !== requestSeqRef.current) return
      setExplore((p) => ({ ...p, entries: mergeLogEntries(p.entries, resp.entries ?? []), hasMore: Boolean(resp.has_more), nextCursor: resp.next_cursor ?? '', loadingMore: false }))
    } catch (err) {
      if (seq === requestSeqRef.current) { setExplore((p) => ({ ...p, loadingMore: false })); message.error(err instanceof Error ? err.message : '加载更早日志失败') }
    }
  }

  const facetScopeKey = `${cluster}|${committedQuery}|${nav.range}|${nav.start}|${nav.end}|${queryRunId}`

  const handleRequestFieldValues = useCallback(async (field: string, search?: string) => {
    const seq = requestSeqRef.current
    try {
      const b = lastBoundsRef.current.start && lastBoundsRef.current.end ? lastBoundsRef.current : computeRangeBounds(nav.range, nav.start, nav.end)
      const resp = await getUnifiedLogsFields({ cluster, field, search: search || undefined, q: committedQuery || undefined, start: b.start, end: b.end, limit: 30 })
      if (seq !== requestSeqRef.current) return
      setExplore((p) => ({ ...p, fieldValuesCache: { ...p.fieldValuesCache, [field]: mergeFieldValueHits(p.fieldValuesCache[field], resp.values ?? []) } }))
    } catch { /* non-fatal autocomplete fetch */ }
  }, [cluster, committedQuery, nav.end, nav.range, nav.start])

  const handleSearchFacetValues = useCallback(async (search: string, fields: string[]) => {
    const b = lastBoundsRef.current.start && lastBoundsRef.current.end ? lastBoundsRef.current : computeRangeBounds(nav.range, nav.start, nav.end)
    const results = await Promise.allSettled(fields.map((field) => getUnifiedLogsFields({ cluster, field, search, q: committedQuery || undefined, start: b.start, end: b.end, limit: 20 })))
    const out: Record<string, UnifiedFacetValue[]> = {}
    fields.forEach((field, i) => {
      const r = results[i]
      if (r.status === 'fulfilled' && r.value.values?.length) out[field] = r.value.values.map((v) => ({ value: v.value, count: v.hits }))
    })
    return out
  }, [cluster, committedQuery, nav.end, nav.range, nav.start])

  const handleLoadMoreFacet = useCallback(async (groupKey: string) => {
    const b = lastBoundsRef.current.start && lastBoundsRef.current.end ? lastBoundsRef.current : computeRangeBounds(nav.range, nav.start, nav.end)
    const resp = await getUnifiedLogsFields({ cluster, field: groupKey, q: committedQuery || undefined, start: b.start, end: b.end, limit: 50 })
    return (resp.values ?? []).map((v) => ({ value: v.value, count: v.hits }))
  }, [cluster, committedQuery, nav.end, nav.range, nav.start])

  const handleToggleColumn = (colKey: string) => {
    const next = nav.columns.includes(colKey)
      ? (nav.columns.length > 1 ? nav.columns.filter((c) => c !== colKey) : nav.columns)
      : (() => { const idx = nav.columns.indexOf('message'); return idx >= 0 ? [...nav.columns.slice(0, idx), colKey, ...nav.columns.slice(idx)] : [...nav.columns, colKey] })()
    setNav((p) => ({ ...p, columns: next })); syncUrl(undefined, { columns: next })
  }

  const handleToggleHistogram = (next?: boolean) => {
    setHistogramVisible((prev) => {
      const val = typeof next === 'boolean' ? next : !prev
      try { localStorage.setItem(HISTOGRAM_VISIBLE_KEY, String(val)) } catch { /* ignore */ }
      return val
    })
  }
  const handleLineModeChange = (mode: LogLineMode) => {
    setLineMode(mode)
    try { localStorage.setItem(LINE_MODE_KEY, mode) } catch { /* ignore */ }
  }

  const handleOnlyPattern = (p: LogPatternItem) => applyQueryAndRun(serializeChipsAndText(parseLogQueryDsl(query).chips, (p.filter_expr || p.template).trim()), 'list')
  const handleExcludePattern = (p: LogPatternItem) => { const neg = negateDslExpr((p.filter_expr || p.template).trim()); if (neg) applyQueryAndRun(query.trim() ? `${query.trim()} ${neg}` : neg) }
  const activeWarnings = useMemo(() => Array.from(new Set((!meta?.primary_backend && meta?.message ? [meta.message, ...explore.warnings] : explore.warnings).filter(Boolean))), [explore.warnings, meta])
  const rightOpen = Boolean(selectedEntry || (nav.viewMode === 'patterns' && selectedPattern))
  const inspectorNode = selectedEntry ? (
    <LogSideInspector
      entry={selectedEntry} cluster={cluster} pinnedColumns={nav.columns} mainMatchers={searchMatchers}
      maximized={inspectorMaximized} onToggleMaximized={() => setInspectorMaximized((v) => !v)}
      onClose={() => { setSelectedEntry(null); setInspectorMaximized(false) }}
      onAddFilter={(k, v, neg) => applyQueryAndRun(mutateFacetInDsl(query, neg ? 'exclude' : 'only', k, v))} onToggleColumn={handleToggleColumn}
    />
  ) : nav.viewMode === 'patterns' && selectedPattern ? (
    <LogPatternInspector
      pattern={selectedPattern}
      onFilterSlotValue={(val) => { const v = val.trim(); if (v) { const t = formatFreeTextTerm(v); applyQueryAndRun(query.trim() ? `${query.trim()} ${t}` : t, 'list') } }}
      onOnlyPattern={handleOnlyPattern} onExcludePattern={handleExcludePattern} onClose={() => setSelectedPattern(null)}
    />
  ) : null

  const nlqBannerShared = {
    nlqResult: ai.nlqResult,
    nlqPreviousQuery: ai.nlqPrevious ? ai.nlqPrevious.query : null,
    nlqRefining: ai.nlqLoading,
    onUndoNlq: handleUndoNlq,
    onRefineNlq: handleAskAi,
    onDismissNlq: () => setAi((p) => ({ ...p, nlqResult: null })),
    outliers: explore.outliers,
    onDrillOutlier: (dim: string, val: string) => applyQueryAndRun(mutateFacetInDsl(query, 'toggle', dim, val)),
    summarizeLoading: ai.summarizeLoading,
    summaryResult: ai.summaryResult,
    onSummarizeErrors: handleSummarizeErrors,
    onDismissSummary: () => setAi((p) => ({ ...p, summaryResult: null })),
    onOpenAiAssistant: (prompt: string) => navigate(`/ai-assistant?new=1&prompt=${encodeURIComponent(prompt)}`),
    previewCount: explore.entries.length,
    previewHasMore: explore.hasMore,
    previewTotal: explore.histTotal,
    previewLoading: explore.loading,
    exporting: aiExporting,
    liveTailActive: tail.active,
    onConfirmAiExport: handleConfirmAiExport,
    onTriggerAiLiveTail: handleToggleLiveTail,
  }

  return (
    <div className="cds-page-enter logs-explorer-shell">
      <LogTopBar
        leftExtra={
          <LogSavedViewsMenu
            views={savedViews} loading={savedViewsLoading} persistenceWarning={viewsWarning} activeViewId={activeViewId}
            currentState={{ query, time_range: nav.range === 'custom' ? (nav.zoom && nav.zoom.range !== 'custom' ? nav.zoom.range : '15m') : nav.range, view_mode: nav.viewMode, columns: nav.columns }}
            onApplyView={(view) => {
              const r = VALID_PRESETS.has(view.time_range as LogTimePreset) && view.time_range !== 'custom' ? (view.time_range as LogTimePreset) : '15m'
              const vm = view.view_mode || 'list', cols = view.columns?.length ? view.columns : DEFAULT_LOG_COLUMNS
              setActiveViewId(view.id); setQuery(view.query); setNav((p) => ({ ...p, range: r, start: '', end: '', zoom: null, viewMode: vm, columns: cols }))
              setSelectedEntry(null); setSelectedPattern(null); setInspectorMaximized(false)
              syncUrl(view.query, { range: r, start: '', end: '', viewMode: vm, columns: cols })
              void runExplorerQuery({ query: view.query, range: r, start: '', end: '', viewMode: vm })
            }}
            onCreateView={(input: LogSavedViewInput) => mutateSavedView(async () => { const r = await createLogSavedView(input); setSavedViews((p) => [...p, r.view]); setActiveViewId(r.view.id); return { warning: r.persistence_warning } })}
            onUpdateView={(id, input) => mutateSavedView(async () => { const r = await updateLogSavedView(id, input); setSavedViews((p) => p.map((v) => (v.id === id ? r.view : v))); return { warning: r.persistence_warning } })}
            onDeleteView={(id) => mutateSavedView(async () => { const r = await deleteLogSavedView(id); setSavedViews((p) => p.filter((v) => v.id !== id)); if (activeViewId === id) setActiveViewId(undefined); return { warning: r.persistence_warning } })}
          />
        }
        query={query} onQueryChange={setQuery} onSubmit={(qOv) => applyQueryAndRun((qOv ?? query).trim())}
        rangePreset={nav.range} customStart={nav.start} customEnd={nav.end}
        onRangeChange={(preset, s, e) => applyRangeAndRun(preset, preset === 'custom' ? (s ?? '') : '', preset === 'custom' ? (e ?? '') : '', null)}
        loading={explore.loading} liveTail={tail.active} onToggleLiveTail={handleToggleLiveTail}
        aiAvailable={meta ? meta.capabilities.ai_nlq_available : false} nlqLoading={ai.nlqLoading} onAskAi={handleAskAi}
        knownFields={explore.fields} fieldValuesCache={explore.fieldValuesCache} fieldCacheScopeKey={facetScopeKey} onRequestFieldValues={handleRequestFieldValues}
      />
      <LogNlqBanner section="top" {...nlqBannerShared} />
      {histogramVisible && (
        <LogHistogramChart
          buckets={explore.buckets} accuracy={explore.histAccuracy} total={explore.histTotal}
          loading={explore.histLoading} isZoomed={Boolean(nav.zoom)}
          onSelectRange={(sIso, eIso) => applyRangeAndRun('custom', sIso, eIso, nav.zoom ?? { range: nav.range, start: nav.start, end: nav.end })}
          onResetZoom={() => { if (nav.zoom) applyRangeAndRun(nav.zoom.range, nav.zoom.start, nav.zoom.end, null) }}
          onCollapse={() => handleToggleHistogram(false)}
        />
      )}
      {inspectorMaximized && inspectorNode ? (
        <div style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>{inspectorNode}</div>
      ) : (
        <div className="logs-explorer-workspace">
          <LogFacetsSidebar
            facets={explore.facets} accuracy={explore.facetsAccuracy} sampleSize={explore.facetsSampleSize}
            loading={explore.facetsLoading} collapsed={facetsCollapsed} onToggleCollapse={() => setFacetsCollapsed((c) => !c)} query={query}
            resetKey={facetScopeKey} onSearchFacetValues={handleSearchFacetValues} onLoadMoreFacet={handleLoadMoreFacet}
            onToggleFacet={(k, v) => applyQueryAndRun(mutateFacetInDsl(query, 'toggle', k, v))}
            onOnlyFacet={(k, v) => applyQueryAndRun(mutateFacetInDsl(query, 'only', k, v))}
            onExcludeFacet={(k, v) => applyQueryAndRun(mutateFacetInDsl(query, 'exclude', k, v))}
          />
          <div className="logs-main-column">
            <SplitWorkbench
              storageKey="kubea_logs_context_split_ratio" defaultRightRatio={0.46} minLeftWidth={400} minRightWidth={340}
              rightBodyPadding={0} seamless={false} fullHeight rightOpen={rightOpen}
              onRightOpenChange={(open) => { if (!open) { setSelectedEntry(null); setSelectedPattern(null); setInspectorMaximized(false) } }}
              style={{ flex: 1, minHeight: 0 }}
              leftPane={
                <LogTableView
                  viewMode={nav.viewMode}
                  onViewModeChange={(nv) => {
                    setNav((p) => ({ ...p, viewMode: nv })); setSelectedEntry(null); setSelectedPattern(null); setInspectorMaximized(false); syncUrl(undefined, { viewMode: nv })
                    if (nv !== 'list') {
                      const b = lastBoundsRef.current.start && lastBoundsRef.current.end ? lastBoundsRef.current : computeRangeBounds(nav.range, nav.start, nav.end)
                      void fetchSubView(nv, committedQuery, b, analyticsCfg)
                    }
                  }}
                  entries={sortedEntries} loading={explore.loading} error={explore.queryError}
                  tookMs={explore.tookMs} backend={explore.backend || meta?.primary_backend} warnings={activeWarnings}
                  hasMore={explore.hasMore} loadingMore={explore.loadingMore} onLoadMore={() => void handleLoadMore()}
                  selectedKey={selectedEntry ? getLogEntryKey(selectedEntry) : null}
                  onSelectEntry={(entry) => { setSelectedPattern(null); setSelectedEntry(entry) }}
                  columns={nav.columns} onColumnsChange={(cols) => { setNav((p) => ({ ...p, columns: cols })); syncUrl(undefined, { columns: cols }) }}
                  availableColumns={availableColumns} limit={nav.limit}
                  onLimitChange={(n) => { setNav((p) => ({ ...p, limit: n })); syncUrl(undefined, { limit: n }); void runExplorerQuery({ limit: n }) }}
                  inlineContextSize={nav.ctxSize} onInlineContextSizeChange={(sz) => { setNav((p) => ({ ...p, ctxSize: sz })); syncUrl(undefined, { ctxSize: sz }) }}
                  inlineDisplayItems={inlineCtx.displayItems} onBindInlineHitRef={inlineCtx.bindHitRef}
                  onCopyShareLink={() => {
                    const qs = syncUrl().toString()
                    void copyTextToClipboard(`${window.location.origin}${window.location.pathname}${qs ? `?${qs}` : ''}`).then(
                      (ok) => (ok ? message.success('已复制当前日志探索深链') : message.error('复制深链失败')),
                    )
                  }}
                  liveTail={tail.active} liveTailPaused={tail.paused} liveTailMode={tail.mode} liveTailConnected={tail.connected} bufferedCount={tail.bufferedCount}
                  onToggleLivePause={handleToggleLivePause}
                  onClearLiveEntries={() => { setExplore((p) => ({ ...p, entries: [] })); tailBufferRef.current = []; setTail((p) => ({ ...p, bufferedCount: 0 })); setSelectedEntry(null) }}
                  sortAsc={nav.sortAsc} onToggleSort={() => setNav((p) => ({ ...p, sortAsc: !p.sortAsc }))} searchMatchers={searchMatchers}
                  lineMode={lineMode} onLineModeChange={handleLineModeChange}
                  histogramVisible={histogramVisible} onToggleHistogram={() => handleToggleHistogram()}
                  exportContext={{ cluster, query: committedQuery, range: nav.range, customStart: nav.start, customEnd: nav.end }}
                  outlierSlot={<LogNlqBanner section="outliers" {...nlqBannerShared} />}
                >
                  {nav.viewMode === 'patterns' ? (
                    <LogPatternsView
                      data={explore.patterns} loading={explore.patternsLoading} error={explore.patternsError}
                      selectedPatternId={selectedPattern?.pattern_id} onSelectPattern={(p) => { setSelectedEntry(null); setSelectedPattern(p) }}
                      onOnlyPattern={handleOnlyPattern} onExcludePattern={handleExcludePattern}
                    />
                  ) : nav.viewMode === 'analytics' ? (
                    <LogAnalyticsView
                      data={explore.analytics} loading={explore.analyticsLoading} error={explore.analyticsError}
                      chartType={analyticsCfg.chartType} groupBy={analyticsCfg.groupBy} metric={analyticsCfg.metric} metricField={analyticsCfg.metricField} limit={analyticsCfg.limit}
                      onParamsChange={(next) => {
                        const updated: AnalyticsCfg = {
                          chartType: next.chart_type ?? analyticsCfg.chartType, groupBy: next.group_by ?? analyticsCfg.groupBy,
                          metric: next.metric ?? analyticsCfg.metric, metricField: next.metric_field ?? analyticsCfg.metricField, limit: next.limit ?? analyticsCfg.limit,
                        }
                        setAnalyticsCfg(updated)
                        if (updated.metric === 'uniq' && !updated.metricField.trim()) return
                        const b = lastBoundsRef.current.start && lastBoundsRef.current.end ? lastBoundsRef.current : computeRangeBounds(nav.range, nav.start, nav.end)
                        void fetchSubView('analytics', committedQuery, b, updated)
                      }}
                      onDrillDown={(dims) => {
                        let nextQ = query
                        for (const [dim, val] of Object.entries(dims)) { if (val) nextQ = mutateFacetInDsl(nextQ, 'only', dim, val) }
                        setSelectedEntry(null); applyQueryAndRun(nextQ, 'list')
                      }}
                    />
                  ) : null}
                </LogTableView>
              }
              rightPane={inspectorNode}
            />
          </div>
        </div>
      )}
    </div>
  )
}
