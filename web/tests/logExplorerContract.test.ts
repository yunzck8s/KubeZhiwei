import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { legacyParamsToUnifiedQuery, parseLogQueryDsl } from '../src/lib/logQueryDsl.ts'
import {
  buildPodLogsContextHref,
  buildTraceLogsContextHref,
  buildWorkloadLogsHref,
} from '../src/views/apm/apmModel.ts'

const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')

function readSrc(relPath: string): string {
  return readFileSync(join(srcRoot, relPath), 'utf8')
}

function countLines(text: string): number {
  const norm = text.replace(/\r\n/g, '\n')
  return norm.endsWith('\n') ? norm.slice(0, -1).split('\n').length : norm.split('\n').length
}

function extractWriteOnlyBlocks(source: string): string[] {
  const blocks: string[] = []
  const openTag = '<WriteOnly>'
  const closeTag = '</WriteOnly>'
  let cursor = 0
  while (cursor < source.length) {
    const start = source.indexOf(openTag, cursor)
    if (start === -1) break
    let depth = 1
    let pos = start + openTag.length
    while (pos < source.length && depth > 0) {
      const nextOpen = source.indexOf(openTag, pos)
      const nextClose = source.indexOf(closeTag, pos)
      if (nextClose === -1) {
        pos = source.length
        break
      }
      if (nextOpen !== -1 && nextOpen < nextClose) {
        depth += 1
        pos = nextOpen + openTag.length
      } else {
        depth -= 1
        pos = nextClose + closeTag.length
      }
    }
    blocks.push(source.slice(start, pos))
    cursor = pos
  }
  return blocks
}

test('Logs.tsx is cleanly refactored under 700 lines onto unified explorer modules without legacy tabs', () => {
  const logsTsx = readSrc('views/Logs.tsx')
  const lineCount = countLines(logsTsx)
  assert.ok(lineCount < 700, `expected Logs.tsx < 700 lines, got ${lineCount}`)
  assert.ok(lineCount <= 650, `expected Logs.tsx <= 650 lines, got ${lineCount}`)

  assert.match(logsTsx, /\bcds-page-enter\b/, 'Logs.tsx root must include cds-page-enter')
  assert.match(logsTsx, /\blogs-explorer-shell\b/, 'Logs.tsx root must include logs-explorer-shell')
  assert.match(logsTsx, /prevCluster\s*!==\s*cluster/, 'Logs.tsx must perform synchronous cluster render-phase reset')
  assert.match(logsTsx, /<SplitWorkbench\b/, 'Logs.tsx must wrap side inspector in <SplitWorkbench>')
  assert.match(logsTsx, /storageKey="kubea_logs_context_split_ratio"/, 'SplitWorkbench must persist kubea_logs_context_split_ratio')
  assert.match(logsTsx, /useInlineContextMap\b/, 'Logs.tsx must wire useInlineContextMap')
  assert.match(logsTsx, /buildLogsTailWsUrl\b/, 'Logs.tsx must wire buildLogsTailWsUrl for streaming Live Tail')
  assert.match(logsTsx, /legacyParamsToUnifiedQuery\b/, 'Logs.tsx must parse deep links via legacyParamsToUnifiedQuery')
  assert.match(logsTsx, /fieldValuesCache:\s*\{\}/, 'Logs.tsx must clear fieldValuesCache on fresh query')
  assert.match(logsTsx, /mergeFieldValueHits\b/, 'Logs.tsx must merge autocomplete field values with mergeFieldValueHits')
  assert.match(logsTsx, /fieldCacheScopeKey=\{facetScopeKey\}/, 'Logs.tsx must pass fieldCacheScopeKey to LogTopBar')
  assert.match(logsTsx, /resetKey=\{facetScopeKey\}/, 'Logs.tsx must pass resetKey to LogFacetsSidebar')
  assert.match(logsTsx, /onSearchFacetValues=\{handleSearchFacetValues\}/, 'Logs.tsx must wire onSearchFacetValues')
  assert.match(logsTsx, /onLoadMoreFacet=\{handleLoadMoreFacet\}/, 'Logs.tsx must wire onLoadMoreFacet')

  assert.doesNotMatch(logsTsx, /K8s 容器日志/, 'Logs.tsx must not render legacy dual-tab label K8s 容器日志')
  assert.doesNotMatch(logsTsx, /二进制中间件日志/, 'Logs.tsx must not render legacy dual-tab label 二进制中间件日志')
  assert.doesNotMatch(logsTsx, /中间件日志/, 'Logs.tsx must not render legacy Middleware tab')
  assert.doesNotMatch(logsTsx, /\bKeywordComposer\b/, 'Logs.tsx must not import legacy KeywordComposer')
  assert.doesNotMatch(logsTsx, /useApi\([^)]*Promise\.resolve/, 'Logs.tsx must not pass Promise.resolve inside useApi')
})

test('every AI and Saved View mutation trigger is gated by <WriteOnly>', () => {
  const topBarTsx = readSrc('views/logs/LogTopBar.tsx')
  const topBarWriteBlocks = extractWriteOnlyBlocks(topBarTsx)
  assert.ok(
    topBarWriteBlocks.some((b) => b.includes('Ask AI')),
    'LogTopBar.tsx Ask AI trigger must be gated inside <WriteOnly>',
  )

  const nlqBannerTsx = readSrc('views/logs/LogNlqBanner.tsx')
  const nlqWriteBlocks = extractWriteOnlyBlocks(nlqBannerTsx)
  assert.ok(
    nlqWriteBlocks.some((b) => b.includes('追问微调')),
    'LogNlqBanner.tsx NLQ refine action must be gated inside <WriteOnly>',
  )
  assert.ok(
    nlqWriteBlocks.some((b) => b.includes('AI 摘要')),
    'LogNlqBanner.tsx AI 摘要 button must be gated inside <WriteOnly>',
  )
  assert.ok(
    nlqWriteBlocks.some((b) => b.includes('转入知微工作台深入诊断') && b.includes('onOpenAiAssistant')),
    'LogNlqBanner.tsx AI deep-dive trigger must be gated inside <WriteOnly>',
  )

  const sideInspectorTsx = readSrc('views/logs/LogSideInspector.tsx')
  const inspectorWriteBlocks = extractWriteOnlyBlocks(sideInspectorTsx)
  assert.ok(
    inspectorWriteBlocks.some((b) => b.includes('AI 诊断')),
    'LogSideInspector.tsx AI 诊断 trigger must be gated inside <WriteOnly>',
  )

  const savedViewsTsx = readSrc('views/logs/LogSavedViewsMenu.tsx')
  const viewWriteBlocks = extractWriteOnlyBlocks(savedViewsTsx)
  assert.ok(
    viewWriteBlocks.some((b) => b.includes('openEditModal') && b.includes('handleDeleteTarget')),
    'LogSavedViewsMenu.tsx per-row edit/delete buttons must be gated inside <WriteOnly>',
  )
  assert.ok(
    viewWriteBlocks.some(
      (b) => b.includes('保存为新视图') && b.includes('更新当前视图') && b.includes('删除'),
    ),
    'LogSavedViewsMenu.tsx footer create/update/delete actions must be gated inside <WriteOnly>',
  )
  assert.ok(
    viewWriteBlocks.some((b) => b.includes('handleModalSubmit')),
    'LogSavedViewsMenu.tsx modal submit button must be gated inside <WriteOnly>',
  )
  assert.match(savedViewsTsx, /<ReadonlyDisabled>/, 'LogSavedViewsMenu.tsx modal form must wrap inputs in <ReadonlyDisabled>')
})

test('LogSideInspector links Trace IDs to /apm/traces?trace_id= and Pods to /workloads/pod/', () => {
  const sideInspectorTsx = readSrc('views/logs/LogSideInspector.tsx')
  assert.match(
    sideInspectorTsx,
    /navigate\(`\/apm\/traces\?trace_id=\$\{encodeURIComponent\(entry\.trace_id!\)\}`\)/,
    'LogSideInspector.tsx must link Trace IDs to /apm/traces?trace_id=...',
  )
  assert.doesNotMatch(
    sideInspectorTsx,
    /(?<!\/apm)\/traces\?trace_id=/,
    'LogSideInspector.tsx must NOT link Trace IDs to legacy /traces?trace_id=',
  )
  assert.match(
    sideInspectorTsx,
    /navigate\(`\/workloads\/pod\/\$\{encodeURIComponent\(entry\.namespace\)\}\/\$\{encodeURIComponent\(entry\.pod\)\}`\)/,
    'LogSideInspector.tsx must link Pods to /workloads/pod/:namespace/:pod',
  )
})

test('legacyParamsToUnifiedQuery converts every caller URL pattern cleanly', () => {
  // 1. AlertInspector.tsx: tab=k8s, namespace, pod, container, app
  const alertConverted = legacyParamsToUnifiedQuery(
    new URLSearchParams('tab=k8s&namespace=prod&pod=checkout-7f9d-abcde&container=server&app=checkout'),
  )
  assert.equal(alertConverted.hasDeepLink, true)
  assert.equal(
    alertConverted.query,
    'source:kubernetes ns:prod service:checkout pod:checkout-7f9d-abcde container:server',
  )
  assert.equal(alertConverted.range, '15m')
  assert.deepEqual(parseLogQueryDsl(alertConverted.query).errors, [])

  // 2. Sla.tsx: tab=k8s&keyword=<path> and tab=k8s&keyword=<deployment|service>
  const slaPath = legacyParamsToUnifiedQuery(
    new URLSearchParams('tab=k8s&keyword=%2Fapi%2Fv2%2Fcheckout'),
  )
  assert.equal(slaPath.hasDeepLink, true)
  assert.equal(slaPath.query, 'source:kubernetes "/api/v2/checkout"')
  assert.deepEqual(parseLogQueryDsl(slaPath.query).errors, [])

  const slaSvc = legacyParamsToUnifiedQuery(
    new URLSearchParams('tab=k8s&keyword=payment-worker'),
  )
  assert.equal(slaSvc.query, 'source:kubernetes payment-worker')

  // 3. GrafanaPanelCard.tsx: ?namespace=<nsVal> and bare /logs
  const grafanaNs = legacyParamsToUnifiedQuery(new URLSearchParams('namespace=default'))
  assert.equal(grafanaNs.hasDeepLink, true)
  assert.equal(grafanaNs.query, 'ns:default')

  const grafanaBare = legacyParamsToUnifiedQuery(new URLSearchParams())
  assert.equal(grafanaBare.hasDeepLink, false)
  assert.equal(grafanaBare.query, '')
  assert.equal(grafanaBare.range, '15m')

  // 4. apmModel.ts: buildWorkloadLogsHref, buildPodLogsContextHref, buildTraceLogsContextHref
  const wlHref = buildWorkloadLogsHref({ namespace: 'orders', app: 'order-api', keyword: 'timeout' })
  assert.ok(wlHref)
  const wlParams = new URLSearchParams(wlHref.split('?')[1] ?? '')
  const wlConverted = legacyParamsToUnifiedQuery(wlParams)
  assert.equal(wlConverted.query, 'ns:orders service:order-api timeout')

  const podHref = buildPodLogsContextHref({
    namespace: 'orders',
    app: 'order-api',
    pod: 'order-api-0',
    keyword: 'OOM',
    timestampMs: Date.parse('2026-11-20T08:00:00Z'),
    durationMs: 5000,
    paddingMs: 30_000,
  })
  assert.ok(podHref)
  const podConverted = legacyParamsToUnifiedQuery(new URLSearchParams(podHref.split('?')[1] ?? ''))
  assert.equal(podConverted.query, 'ns:orders service:order-api pod:order-api-0 OOM')
  assert.equal(podConverted.range, 'custom')
  assert.equal(podConverted.start, '2026-11-20T07:59:30.000Z')
  assert.equal(podConverted.end, '2026-11-20T08:00:35.000Z')

  const traceHref = buildTraceLogsContextHref({
    traceId: 'trace-abc123',
    startedAtMs: Date.parse('2026-11-20T08:10:00Z'),
    spans: [{ k8sNamespace: 'gateway' }],
  })
  assert.ok(traceHref)
  const traceConverted = legacyParamsToUnifiedQuery(new URLSearchParams(traceHref.split('?')[1] ?? ''))
  assert.equal(traceConverted.query, 'ns:gateway trace-abc123')
  assert.equal(traceConverted.range, 'custom')
})
