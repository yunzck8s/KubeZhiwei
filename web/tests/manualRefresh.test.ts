import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  consumeOneShotNoCache,
  createGrafanaManualPanelWork,
  createManualRefreshTracker,
  isGrafanaPanelVarsReady,
  shouldRunGrafanaAutoRefresh,
  toNoCacheOption,
  type ManualRefreshTracker,
} from '../src/lib/manualRefresh.ts'
import { createConcurrencyPool } from '../src/views/grafana/grafanaModel.ts'
import {
  applyUserChangeDuringVarSweep,
  buildSweepWorkingVars,
  createOrReuseVarSweep,
  recordSweepVarResolved,
} from '../src/views/grafana/grafanaVarSweep.ts'

const __dirname = dirname(fileURLToPath(import.meta.url))
const WEB_ROOT = resolve(__dirname, '..')

function readWebFile(relPath: string): string {
  return readFileSync(resolve(WEB_ROOT, relPath), 'utf8')
}

describe('manualRefresh tracker & one-shot nocache latch', () => {
  it('returns false on initial mount and ignores non-incrementing ticks', () => {
    const tracker = createManualRefreshTracker()
    assert.equal(tracker.acknowledgedGen, 0)
    assert.equal(tracker.consume('overview', 0), false)
    assert.equal(tracker.consume('trend', 0), false)
    tracker.acknowledge(0)
    assert.equal(tracker.acknowledgedGen, 0)
    assert.equal(toNoCacheOption(false), undefined)
  })

  it('respects non-zero initialGen for lazy-mounted panels so they do not send stale nocache=1', () => {
    const tracker = createManualRefreshTracker(3)
    assert.equal(tracker.acknowledgedGen, 3)
    assert.equal(tracker.consume('panel', 3), false)
    tracker.acknowledge(3)

    assert.equal(tracker.consume('panel', 4), true)
    assert.deepEqual(toNoCacheOption(true), { nocache: true })
    tracker.acknowledge(4)
    assert.equal(tracker.consume('panel', 4), false)
  })

  it('consumes once per active endpoint on manual refresh and clears for subsequent auto-ticks or tab switches', () => {
    const tracker = createManualRefreshTracker()

    // 第一次手动刷新：仅当前激活端点（options, overview）发出 nocache=1
    assert.equal(tracker.consume('options', 1), true)
    assert.equal(tracker.consume('overview', 1), true)
    // 同代次重复调用不会重复触发
    assert.equal(tracker.consume('overview', 1), false)

    // 提交末尾 acknowledge(1)：未激活的 uris 端点未参与此次刷新
    tracker.acknowledge(1)
    assert.equal(tracker.acknowledgedGen, 1)

    // 后续切换到 uris Tab 或触发 autoTick / 筛选变更（manualGen 仍为 1）：全部走缓存
    assert.equal(tracker.consume('uris', 1), false)
    assert.equal(tracker.consume('overview', 1), false)

    // 第二次手动刷新（manualGen = 2）：激活端点再次发出 nocache=1
    assert.equal(tracker.consume('options', 2), true)
    assert.equal(tracker.consume('uris', 2), true)
    tracker.acknowledge(2)
    assert.equal(tracker.acknowledgedGen, 2)
    assert.equal(tracker.consume('uris', 2), false)
  })

  it('reset restores acknowledgedGen to initialGen and clears per-endpoint memory', () => {
    const tracker = createManualRefreshTracker(2)
    assert.equal(tracker.consume('overview', 3), true)
    tracker.acknowledge(3)
    assert.equal(tracker.acknowledgedGen, 3)

    tracker.reset()
    assert.equal(tracker.acknowledgedGen, 2)
    assert.equal(tracker.consume('overview', 3), true)
  })

  it('consumeOneShotNoCache initializes at current manualGen and triggers only on increments', () => {
    const box: { current: ManualRefreshTracker | null } = { current: null }
    assert.equal(consumeOneShotNoCache(box, 'panel', 5), false)
    assert.equal(consumeOneShotNoCache(box, 'panel', 5), false)
    assert.equal(consumeOneShotNoCache(box, 'panel', 6), true)
    assert.equal(consumeOneShotNoCache(box, 'panel', 6), false)
  })

  it('deferred acknowledgement retains nocache=1 on abort or !varsReady and clears only on completion', () => {
    // 模拟 GrafanaPanelCard 的延迟确认流程：初始挂载 manualGen=2
    let manualGen = 2
    const tracker = createManualRefreshTracker(manualGen)
    assert.equal(tracker.acknowledgedGen, 2)

    // 用户点击手动刷新 -> manualGen 升至 3，但此时变量尚未就绪 (!varsReady)
    manualGen = 3
    const varsReadyBefore = false
    if (varsReadyBefore) {
      tracker.acknowledge(manualGen)
    }
    assert.equal(tracker.acknowledgedGen, 2, 'must not acknowledge while !varsReady')

    // 变量就绪，请求入池并被激活，但随后因 dashData 更新被 AbortController 中止
    const abortCtrl1 = new AbortController()
    const isManual1 = manualGen > tracker.acknowledgedGen
    assert.equal(isManual1, true)
    abortCtrl1.abort()
    // 中止后回调检查 aborted，不调用 tracker.acknowledge(manualGen)
    if (!abortCtrl1.signal.aborted) {
      tracker.acknowledge(manualGen)
    }
    assert.equal(tracker.acknowledgedGen, 2, 'must not acknowledge when request was aborted')

    // 变量再次就绪后重发请求：仍保留 nocache=1 (3 > 2)
    const abortCtrl2 = new AbortController()
    const isManual2 = manualGen > tracker.acknowledgedGen
    assert.equal(isManual2, true, 'post-abort retry must still send nocache=1')
    assert.deepEqual(toNoCacheOption(isManual2), { nocache: true })

    // 请求正常 settle（未中止）-> 此时才确认代次 3
    if (!abortCtrl2.signal.aborted) {
      tracker.acknowledge(manualGen)
    }
    assert.equal(tracker.acknowledgedGen, 3)

    // 后续 autoTick（manualGen 仍为 3）不再携带 nocache=1
    assert.equal(manualGen > tracker.acknowledgedGen, false)

    // 折叠/视口外静默面板直接确认，防止后续展开时补发陈旧 nocache=1
    manualGen = 4
    const sectionOpen = false
    if (!sectionOpen) {
      tracker.acknowledge(manualGen)
    }
    assert.equal(tracker.acknowledgedGen, 4)
    assert.equal(manualGen > tracker.acknowledgedGen, false)
  })
})

describe('Grafana periodic refresh priority', () => {
  const due = {
    elapsedMs: 15_000,
    intervalMs: 15_000,
    visible: true,
    dashboardEnabled: true,
    manualGen: 2,
    settledDashboardManualGen: 1,
    awaitingDashboard: true,
    manualVarsPending: false,
  }

  it('defers any number of ticks while a manual dashboard fetch or variable evaluation is pending', () => {
    let lastTickAt = 0
    const firedAt: number[] = []
    const pulse = (now: number, status: Partial<typeof due> = {}) => {
      if (shouldRunGrafanaAutoRefresh({ ...due, ...status, elapsedMs: now - lastTickAt })) {
        lastTickAt = now
        firedAt.push(now)
      }
    }
    pulse(15_000)
    pulse(30_000)
    const dashboardSettled = { settledDashboardManualGen: 2, awaitingDashboard: false }
    pulse(45_000, { ...dashboardSettled, manualVarsPending: true })
    pulse(60_000, { ...dashboardSettled, visible: false })
    assert.deepEqual(firedAt, [])

    pulse(61_000, dashboardSettled) // foreground catch-up
    pulse(61_000, dashboardSettled) // another visibility event cannot duplicate it
    pulse(76_000, { ...dashboardSettled, awaitingDashboard: true }) // ordinary fetch does not block
    assert.deepEqual(firedAt, [61_000, 76_000])
  })

  it('defers while current manual panels are in flight or queued and releases on settle or collapse', async () => {
    const work = createGrafanaManualPanelWork()
    const pool = createConcurrencyPool(1)
    const releaseStale = work.begin(1)
    const releaseFirst = work.begin(2)
    const releaseQueued = work.begin(2)
    let finishFirst!: () => void
    let finishSecond!: () => void
    const first = new Promise<void>((resolve) => { finishFirst = resolve })
    const second = new Promise<void>((resolve) => { finishSecond = resolve })
    const active = pool.run(() => first).finally(releaseFirst)
    const queued = pool.run(() => second).finally(releaseQueued)
    const canRefresh = () => shouldRunGrafanaAutoRefresh({
      ...due,
      settledDashboardManualGen: 2,
      manualPanelsPending: work.hasPending(2),
    })

    assert.equal(pool.pendingCount(), 1)
    assert.equal(canRefresh(), false)
    finishFirst()
    await active
    assert.equal(pool.activeCount(), 1)
    assert.equal(pool.pendingCount(), 0)
    assert.equal(canRefresh(), false)

    releaseQueued() // row collapse removes the ticket even if transport has not settled
    assert.equal(canRefresh(), true)
    const releaseReplacement = work.begin(2)
    finishSecond()
    await queued
    assert.equal(canRefresh(), false, 'the late result must not release its replacement')
    releaseReplacement()
    assert.equal(canRefresh(), true, 'older generation work does not block the timer')
    releaseStale()
  })

  it('allows recovery after terminal errors and retains nocache for the unresolved generation', () => {
    assert.equal(shouldRunGrafanaAutoRefresh(due), false, 'backoff has priority')
    assert.equal(shouldRunGrafanaAutoRefresh({ ...due, awaitingDashboard: false }), true)
    assert.deepEqual(toNoCacheOption(due.manualGen > due.settledDashboardManualGen), { nocache: true })
  })

  it('resumes when the dashboard is disabled or its abandoned generation is settled on scope change', () => {
    assert.equal(shouldRunGrafanaAutoRefresh({ ...due, dashboardEnabled: false }), true)
    assert.equal(shouldRunGrafanaAutoRefresh({ ...due, intervalMs: 0 }), false)
    const replacementScope = { ...due, settledDashboardManualGen: due.manualGen }
    assert.equal(shouldRunGrafanaAutoRefresh({ ...replacementScope, elapsedMs: 0 }), false)
    assert.equal(shouldRunGrafanaAutoRefresh(replacementScope), true, 'the replacement scope gets its next tick')
  })
})

describe('observability API nocache & view decoupling contracts', () => {
  it('monitor.ts passes nocache=1 only when opts.nocache is true across all SLA endpoints', () => {
    const src = readWebFile('src/api/monitor.ts')
    assert.match(src, /export interface MonitorQueryOptions \{\s*nocache\?: boolean\s*\}/)
    for (const endpoint of [
      '/monitor/domains',
      '/monitor/domains/summary',
      '/monitor/paths',
      '/monitor/overview',
      '/monitor/trend',
      '/monitor/top',
      '/monitor/interfaces',
      '/monitor/services',
      '/monitor/alert-eval',
    ]) {
      assert.ok(src.includes(`'${endpoint}'`), `expected endpoint ${endpoint} in monitor.ts`)
    }
    const noCacheOccurrences = src.match(/nocache: noCacheParam\(opts\)/g) ?? []
    assert.equal(noCacheOccurrences.length, 9)
  })

  it('nginxAnalytics.ts supports nocache?: boolean on NginxAnalyticsFilterQuery for all 5 endpoints', () => {
    const src = readWebFile('src/api/nginxAnalytics.ts')
    assert.match(src, /nocache\?: boolean/)
    assert.match(src, /nocache: q\.nocache \? 1 : undefined/)
    for (const endpoint of [
      '/monitor/nginx-analytics/options',
      '/monitor/nginx-analytics/overview',
      '/monitor/nginx-analytics/upstreams',
      '/monitor/nginx-analytics/uris',
      '/monitor/nginx-analytics/clients',
    ]) {
      assert.ok(src.includes(`'${endpoint}'`), `expected endpoint ${endpoint} in nginxAnalytics.ts`)
    }
  })

  it('grafana.ts supports optional nocache on var-values, panel-query, status, dashboards, and dashboard', () => {
    const src = readWebFile('src/api/grafana.ts')
    assert.match(src, /nocache: noCacheParam\(params\.nocache\)/)
    const panelAndVarMatches = src.match(/nocache: noCacheParam\(params\.nocache\)/g) ?? []
    assert.equal(panelAndVarMatches.length, 2)
  })

  it('NginxAnalytics.tsx decouples optionsApi from autoTick and refreshTick while supporting reconnectTick', () => {
    const src = readWebFile('src/views/NginxAnalytics.tsx')
    const optionsMatch = src.match(
      /const optionsApi = useApi\([\s\S]*?\[([^\]]+)\],\s*\{\s*resetKey: cluster\s*\}/,
    )
    assert.ok(optionsMatch, 'expected optionsApi useApi declaration')
    assert.equal(optionsMatch[1].trim(), 'cluster, timeKey, manualTick, reconnectTick')
    assert.ok(!optionsMatch[1].includes('autoTick'))
    assert.ok(!optionsMatch[1].includes('refreshTick'))
  })

  it('Grafana.tsx separates autoTick from manualTick and GrafanaPanelCard defers manualGen acknowledgement', () => {
    const src = readWebFile('src/views/Grafana.tsx')
    assert.match(src, /const \[autoTick, setAutoTick\] = useState\(0\)/)
    assert.match(src, /refreshTick=\{refreshTick\}/)
    assert.match(src, /manualGen=\{manualTick\}/)

    const panelSrc = readWebFile('src/views/grafana/useGrafanaPanelRequest.ts')
    assert.match(panelSrc, /createManualRefreshTracker\(manualGen\)/)
    assert.match(panelSrc, /manualGen > tracker\.acknowledgedGen/)
    assert.match(panelSrc, /nocache: isManualRefresh \|\| undefined/)
    assert.match(panelSrc, /if \(abortCtrl\.signal\.aborted\) return\s+tracker\.acknowledge\(manualGen\)/)

    assert.match(src, /const panelVarsReady = isGrafanaPanelVarsReady\(\s*varsReady,\s*dashboardApi\.loading,\s*manualTick,\s*dashboardManualGenSettled,?\s*\)/)
    assert.match(src, /setDashboardManualGenSettled\(\(prev\) => Math\.max\(prev, capturedManualGen\)\)/)
    assert.match(src, /varsReady=\{panelVarsReady\}/)
  })

  it('routes interval and foreground refresh through the pending manual refresh guard', () => {
    const src = readWebFile('src/views/Grafana.tsx')
    assert.match(src, /const tryAutoRefresh = useEffectEvent\(/)
    assert.match(src, /if \(!shouldRunGrafanaAutoRefresh\(/)
    assert.match(src, /manualPanelsPending:\s*manualPanelWork\.hasPending\(manualTick\)/)
    assert.match(src, /if \(timerScope !== autoRefreshScope\) return false/)
    assert.match(src, /window\.setTimeout\(\(\) => \{\s*tryAutoRefresh\(autoRefreshScope,\s*true\)/)
    assert.match(src, /const onVisibilityChange = \(\) => \{\s*if \(tryAutoRefresh\(autoRefreshScope,\s*false\)\)/)

    const reqSrc = readWebFile('src/views/grafana/useGrafanaPanelRequest.ts')
    assert.match(reqSrc, /useLayoutEffect\(/)
    assert.match(reqSrc, /manualPanelWork\.begin\(manualGen\)/)
  })

  it('invalidates in-flight variable updates when switching dashboards and handles mid-sweep re-evaluation', () => {
    const src = readWebFile('src/views/Grafana.tsx')
    assert.match(src, /const seqId = \+\+varEvalSeqRef\.current\s+if \(!dashData\)/)
    assert.match(src, /if \(queryVars\.length === 0\) \{\s*return \(\) => \{\s*varEvalSeqRef\.current \+= 1\s*\}/)

    const dash = { uid: 'dash-1' }
    const sweep = createOrReuseVarSweep(null, dash, ['env', 'cluster', 'pod', 'independent'])
    recordSweepVarResolved(sweep, 'env', ['prod'])
    recordSweepVarResolved(sweep, 'independent', ['keep-me'])

    // Leaf variable without downstream query variables should NOT restart sweep
    const leafRes = applyUserChangeDuringVarSweep(sweep, 'independent', ['user-picked'], [])
    assert.equal(leafRes.shouldRestartSweep, false)
    assert.equal(sweep.remaining.has('cluster'), true)
    assert.equal(sweep.remaining.has('pod'), true)

    // Changing upstream variable during sweep preserves user choice and re-queues downstream only
    recordSweepVarResolved(sweep, 'cluster', ['stale-cluster'])
    const upRes = applyUserChangeDuringVarSweep(sweep, 'env', ['staging'], ['cluster', 'pod'])
    assert.equal(upRes.shouldRestartSweep, true)
    assert.deepEqual(sweep.selections.get('env'), ['staging'])
    assert.equal(sweep.remaining.has('cluster'), true)
    assert.equal(sweep.remaining.has('pod'), true)
    assert.equal(sweep.resolved.has('cluster'), false)

    const working = buildSweepWorkingVars({ env: ['prod'], cluster: ['c0'], pod: ['p0'] }, sweep)
    assert.deepEqual(working, {
      env: ['staging'],
      cluster: ['c0'],
      pod: ['p0'],
      independent: ['user-picked'],
    })
  })

  it('keeps existing panels queryable after an ordinary dashboard refresh fails', () => {
    assert.equal(isGrafanaPanelVarsReady(true, false, 1, 1), true)
    const src = readWebFile('src/views/Grafana.tsx')
    assert.match(src, /dashboardApi\.error && \(\s*<ErrorState[\s\S]*?retry=\{dashboardApi\.retry\}[\s\S]*?\{\(dashData\.sections/)
  })

  it('manual refresh holds panels and retains nocache=1 across dashboard failure and auto-retry recovery', () => {
    let manualGen = 1
    let settledDashboardGen = 1
    const panelTracker = createManualRefreshTracker(manualGen)

    // Phase 1: user clicks manual refresh -> manualGen=2, dashboardApi starts loading (old varsReady=true)
    manualGen = 2
    assert.equal(isGrafanaPanelVarsReady(true, true, manualGen, settledDashboardGen), false)
    assert.equal(manualGen > settledDashboardGen, true)

    // Phase 2: dashboard fetch transiently fails (loading=false, error="503 Service Unavailable", old varsReady=true)
    // Panel must remain gated so old-var query does NOT acknowledge manualGen=2
    assert.equal(isGrafanaPanelVarsReady(true, false, manualGen, settledDashboardGen), false)
    assert.equal(panelTracker.acknowledgedGen, 1)
    // Dashboard auto-retry still sees manualGen (2) > settledDashboardGen (1) and carries nocache=true
    assert.deepEqual(toNoCacheOption(manualGen > settledDashboardGen), { nocache: true })

    // Phase 3: dashboard auto-retry succeeds (settledDashboardGen=2, error=null), new query vars evaluating (varsReady=false)
    settledDashboardGen = 2
    assert.equal(isGrafanaPanelVarsReady(false, false, manualGen, settledDashboardGen), false)
    assert.equal(panelTracker.acknowledgedGen, 1)

    // Phase 4: new query vars finish -> panel queries with final vars + nocache=true, then acknowledges manualGen=2
    assert.equal(isGrafanaPanelVarsReady(true, false, manualGen, settledDashboardGen), true)
    assert.deepEqual(toNoCacheOption(manualGen > panelTracker.acknowledgedGen), { nocache: true })
    panelTracker.acknowledge(manualGen)
    assert.equal(panelTracker.acknowledgedGen, 2)
    assert.equal(manualGen > panelTracker.acknowledgedGen, false)
  })

  it('4-phase manual refresh keeps nocache=1 until dashboard reload and variable evaluation settle', () => {
    let manualGen = 1
    const tracker = createManualRefreshTracker(manualGen)

    // Phase 1: user clicks manual refresh -> manualGen=2, dashboardApi.loading=true while old varsReady=true
    manualGen = 2
    assert.equal(isGrafanaPanelVarsReady(true, true), false)
    // Panel sees !varsReady and returns early WITHOUT acknowledging manualGen=2
    assert.equal(tracker.acknowledgedGen, 1)

    // Phase 2: new dashboard returns -> dashboardApi.loading=false, dashData reset sets varsReady=false
    assert.equal(isGrafanaPanelVarsReady(false, false), false)
    assert.equal(tracker.acknowledgedGen, 1)

    // Phase 3: query variables finish evaluating -> panelVarsReady=true, panel queries with nocache=1
    assert.equal(isGrafanaPanelVarsReady(true, false), true)
    const isManual = manualGen > tracker.acknowledgedGen
    assert.equal(isManual, true)
    assert.deepEqual(toNoCacheOption(isManual), { nocache: true })

    // Phase 4: final query settles -> ack manualGen=2, subsequent autoTick uses cache
    tracker.acknowledge(manualGen)
    assert.equal(tracker.acknowledgedGen, 2)
    assert.equal(manualGen > tracker.acknowledgedGen, false)
  })
})
