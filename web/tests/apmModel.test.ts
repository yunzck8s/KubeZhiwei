import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  ALL_NAMESPACES_SENTINEL,
  buildCorootExternalHref,
  buildIcicleFlameCells,
  buildPodLogsContextHref,
  buildTraceLogsContextHref,
  buildWorkloadLogsHref,
  computeBlastRadius,
  filterAndSortApplications,
  filterServiceMapGraph,
  flattenVisibleWaterfallSpans,
  formatDurationMs,
  formatTraceServiceOptionLabel,
  matchesNodeEndpoint,
  parseApmTimePreset,
  presetToCorootFrom,
  resolveEffectiveApmNamespace,
  sliceMicroTopologyPeers,
  summarizeApplications,
} from '../src/views/apm/apmModel.ts'
import { corootStatusDotKind } from '../src/views/apm/apmStatus.ts'
import type { CorootApplicationItem, CorootMapEdge, CorootTraceSpan } from '../src/api/coroot.ts'

describe('apmModel time presets & external deep-links', () => {
  it('parses Coroot time presets cleanly', () => {
    assert.equal(parseApmTimePreset('now-3h'), '3h')
    assert.equal(parseApmTimePreset('24h'), '24h')
    assert.equal(parseApmTimePreset('unknown'), '1h')
    assert.equal(presetToCorootFrom('15m'), 'now-15m')
    assert.equal(presetToCorootFrom('7d'), 'now-1w')
  })

  it('builds Coroot external URLs for apps, map, and single trace', () => {
    assert.equal(
      buildCorootExternalHref('http://10.0.0.11:30808/', '8e40m1yv', {
        kind: 'app',
        appId: '8e40m1yv:default:Deployment:pf',
        reportName: 'JVM',
        from: 'now-1h',
      }),
      'http://10.0.0.11:30808/p/8e40m1yv/applications/8e40m1yv%3Adefault%3ADeployment%3Apf/JVM?from=now-1h',
    )

    const traceHref = buildCorootExternalHref('http://10.0.0.11:30808', '8e40m1yv', {
      kind: 'traces',
      traceId: 'd034b918',
      from: 'now-1h',
    })
    assert.ok(traceHref?.includes('trace_id'))
    assert.ok(traceHref?.includes('d034b918'))
  })

  it('resolves namespace prefill without mutating global namespace', () => {
    assert.equal(resolveEffectiveApmNamespace(null, 'default', ['default', 'default']), 'default')
    assert.equal(resolveEffectiveApmNamespace(ALL_NAMESPACES_SENTINEL, 'default', ['default']), '')
    assert.equal(resolveEffectiveApmNamespace(null, 'non-existent', ['default']), '')
  })
})

describe('apmModel application filtering & blast radius', () => {
  const emptyCell = { value: '', status: 'unknown' as const, chart: [] }
  const baseMetrics = {
    instances: emptyCell,
    latency: emptyCell,
    errors: emptyCell,
    upstreams: emptyCell,
    restarts: emptyCell,
    cpu: emptyCell,
    memory: emptyCell,
    diskIoLoad: emptyCell,
    diskUsage: emptyCell,
    network: emptyCell,
    dns: emptyCell,
    logs: emptyCell,
  }

  it('sorts critical before warning and ok, and filters log_errors', () => {
    const items: CorootApplicationItem[] = [
      {
        id: '1',
        name: 'app-ok',
        namespace: 'ns1',
        kind: 'Deployment',
        cluster: 'default',
        category: 'application',
        status: 'ok',
        external: false,
        techType: { name: 'go', icon: 'go', report: '', status: 'ok' },
        labels: {},
        metrics: baseMetrics,
        hasLogErrors: false,
        needsIntegration: false,
      },
      {
        id: '2',
        name: 'app-crit',
        namespace: 'ns1',
        kind: 'Deployment',
        cluster: 'default',
        category: 'application',
        status: 'critical',
        external: false,
        techType: { name: 'java', icon: 'java', report: 'JVM', status: 'ok' },
        labels: {},
        metrics: baseMetrics,
        hasLogErrors: true,
        needsIntegration: false,
      },
    ]

    const sorted = filterAndSortApplications({
      items,
      search: '',
      statusFilter: 'all',
      categoryFilter: 'all',
      namespaceFilter: '',
    })
    assert.equal(sorted[0].name, 'app-crit')

    const logOnly = filterAndSortApplications({
      items,
      search: '',
      statusFilter: 'log_errors',
      categoryFilter: 'all',
      namespaceFilter: '',
    })
    assert.equal(logOnly.length, 1)
    assert.equal(logOnly[0].id, '2')

    const scopedSummary = summarizeApplications(sorted)
    assert.equal(scopedSummary.total, 2)
    assert.equal(scopedSummary.critical, 1)
    assert.equal(scopedSummary.ok, 1)
    assert.equal(scopedSummary.logErrors, 1)
  })

  it('computes 1-hop vs full-chain blast radius accurately (cycle-safe)', () => {
    const edges: CorootMapEdge[] = [
      { id: 'gw->svcA', source: 'gw', target: 'svcA', status: 'ok', weight: 1 },
      { id: 'svcA->svcB', source: 'svcA', target: 'svcB', status: 'ok', weight: 1 },
      { id: 'svcB->redis', source: 'svcB', target: 'redis', status: 'critical', weight: 1 },
      { id: 'svcB->svcA', source: 'svcB', target: 'svcA', status: 'ok', weight: 0.1 },
    ]

    const hop1 = computeBlastRadius(edges, 'svcA', '1hop')
    assert.equal(hop1.upstreamNodeIds.has('gw'), true)
    assert.equal(hop1.downstreamNodeIds.has('redis'), false)

    const chain = computeBlastRadius(edges, 'svcA', 'chain')
    assert.equal(chain.upstreamNodeIds.has('gw'), true)
    assert.equal(chain.downstreamNodeIds.has('redis'), true)
  })
})

describe('apmModel waterfall & icicle flamegraph geometry', () => {
  const spans: CorootTraceSpan[] = [
    {
      id: 'root',
      traceId: 't1',
      parentId: '',
      name: 'POST /checkout',
      service: 'gateway',
      cluster: 'default',
      depth: 0,
      childIds: ['c1'],
      timestampMs: 1_700_000_000_000,
      startOffsetMs: 0,
      durationMs: 100,
      selfDurationMs: 20,
      onCriticalPath: true,
      error: false,
      serviceColorIndex: 0,
      k8sNamespace: 'prod',
      k8sPod: 'gateway-xyz',
      attributes: {},
      events: [],
    },
    {
      id: 'c1',
      traceId: 't1',
      parentId: 'root',
      name: 'SELECT inventory',
      service: 'order-svc',
      cluster: 'default',
      depth: 1,
      childIds: [],
      timestampMs: 1_700_000_000_010,
      startOffsetMs: 10,
      durationMs: 80,
      selfDurationMs: 80,
      onCriticalPath: true,
      error: true,
      codeLang: 'sql',
      codeStatement: 'SELECT * FROM inventory',
      serviceColorIndex: 1,
      attributes: {},
      events: [],
    },
  ]

  it('collapses child spans and counts hidden descendants', () => {
    const openRows = flattenVisibleWaterfallSpans(spans, new Set(), 100, [0, 100], 'inventory')
    assert.equal(openRows.length, 2)
    assert.equal(openRows[1].searchMatched, true)

    const collapsedRows = flattenVisibleWaterfallSpans(spans, new Set(['root']), 100)
    assert.equal(collapsedRows.length, 1)
    assert.equal(collapsedRows[0].hiddenDescendantCount, 1)
  })

  it('builds icicle flamegraph cells and ±30s pod log context href', () => {
    const icicle = buildIcicleFlameCells(spans, 100, [0, 100])
    assert.equal(icicle.cells.length, 2)
    assert.equal(icicle.maxDepth, 1)

    const href = buildPodLogsContextHref({
      namespace: 'prod',
      app: 'gateway',
      pod: 'gateway-xyz',
      keyword: 't1',
      timestampMs: 1_700_000_000_000,
      durationMs: 100,
    })
    assert.ok(href?.startsWith('/logs?'))
    assert.ok(href?.includes('namespace=prod'))
    assert.ok(href?.includes('app=gateway'))
    assert.ok(href?.includes('pod=gateway-xyz'))
    assert.ok(href?.includes('keyword=t1'))
    assert.ok(!href?.includes('q='))
    assert.ok(href?.includes('range=custom'))
    assert.equal(formatDurationMs(0.45), '450µs')

    // keyword-only context href works without namespace/pod
    const kwOnlyHref = buildPodLogsContextHref({
      namespace: '_',
      keyword: 'trace-abc-123',
      timestampMs: 1_700_000_000_000,
    })
    assert.ok(kwOnlyHref?.startsWith('/logs?'))
    assert.ok(!kwOnlyHref?.includes('namespace='))
    assert.ok(kwOnlyHref?.includes('keyword=trace-abc-123'))
    assert.equal(buildPodLogsContextHref({ timestampMs: 1_700_000_000_000 }), null)
    assert.equal(buildPodLogsContextHref({ keyword: 'x', timestampMs: Number.NaN }), null)
  })

  it('builds workload logs deep-links using ?app= (never ?q=) and strips sentinel namespace', () => {
    assert.equal(
      buildWorkloadLogsHref({ namespace: 'default', app: 'pf' }),
      '/logs?namespace=default&app=pf',
    )
    assert.equal(
      buildWorkloadLogsHref({ namespace: '_', app: 'node-exporter', keyword: 'error' }),
      '/logs?app=node-exporter&keyword=error',
    )
    assert.equal(buildWorkloadLogsHref({ namespace: '_', app: '   ' }), null)
  })

  it('builds trace-wide container log deep-links with ±30s window and single-namespace auto-scoping', () => {
    const singleNsHref = buildTraceLogsContextHref({
      traceId: '4bf92f3577b34da6a3ce929d0e0e4736',
      startedAtMs: 1_700_000_000_000,
      totalDurationMs: 250,
      spans: [{ k8sNamespace: 'prod' }, { k8sNamespace: '' }, { k8sNamespace: 'prod' }],
    })
    assert.ok(singleNsHref?.startsWith('/logs?'))
    const singleParams = new URLSearchParams(singleNsHref!.slice('/logs?'.length))
    assert.equal(singleParams.get('namespace'), 'prod')
    assert.equal(singleParams.get('keyword'), '4bf92f3577b34da6a3ce929d0e0e4736')
    assert.equal(singleParams.get('range'), 'custom')
    assert.equal(singleParams.get('start'), new Date(1_700_000_000_000 - 30_000).toISOString())
    assert.equal(singleParams.get('end'), new Date(1_700_000_000_250 + 30_000).toISOString())

    // Cross-namespace trace omits namespace parameter so all involved namespaces are searched
    const multiNsHref = buildTraceLogsContextHref({
      traceId: 'trace-cross-ns',
      startedAtMs: 1_700_000_000_000,
      totalDurationMs: 500,
      spans: [{ k8sNamespace: 'ingress-nginx' }, { k8sNamespace: 'default' }],
    })
    const multiParams = new URLSearchParams(multiNsHref!.slice('/logs?'.length))
    assert.equal(multiParams.get('namespace'), null)
    assert.equal(multiParams.get('keyword'), 'trace-cross-ns')

    assert.equal(buildTraceLogsContextHref({ traceId: '', startedAtMs: 1_700_000_000_000 }), null)
    assert.equal(buildTraceLogsContextHref({ traceId: 't1', startedAtMs: 0 }), null)
  })

  it('formats eBPF cgroup ServiceName labels for dropdown readability while preserving OTel names', () => {
    assert.equal(
      formatTraceServiceOptionLabel('/k8s/default/pf', 'ebpf'),
      'default/pf',
    )
    assert.equal(
      formatTraceServiceOptionLabel('/k8s-cronjob/ops/cleanup-job', 'ebpf'),
      'ops/cleanup-job',
    )
    assert.equal(formatTraceServiceOptionLabel('/k8s/_/host-proc', 'ebpf'), 'host-proc')
    assert.equal(
      formatTraceServiceOptionLabel('/system.slice/kubelet.service', 'ebpf'),
      'kubelet',
    )
    assert.equal(
      formatTraceServiceOptionLabel('/k8s/default/pf', 'otel'),
      '/k8s/default/pf',
    )
    assert.equal(formatTraceServiceOptionLabel('order-service', 'ebpf'), 'order-service')
  })

  it('marks out-of-window spans without phantom Gantt bars when zoomed into a timeline sub-range', () => {
    const zoomSpans: CorootTraceSpan[] = [
      {
        ...spans[0],
        id: 'early',
        childIds: [],
        startOffsetMs: 0,
        durationMs: 100,
        selfDurationMs: 100,
      },
      {
        ...spans[1],
        id: 'mid',
        parentId: '',
        depth: 0,
        childIds: [],
        startOffsetMs: 450,
        durationMs: 100,
        selfDurationMs: 50,
      },
      {
        ...spans[1],
        id: 'late',
        parentId: '',
        depth: 0,
        childIds: [],
        startOffsetMs: 800,
        durationMs: 100,
        selfDurationMs: 100,
      },
    ]

    // Zoom into [40%, 60%] of a 1000ms trace -> [400ms, 600ms] (200ms span)
    const zoomed = flattenVisibleWaterfallSpans(zoomSpans, new Set(), 1000, [40, 60])
    assert.equal(zoomed.length, 3)

    // Early [0..100ms] is before [400..600ms]: must NOT draw a fake 0.35% bar at 400ms
    assert.equal(zoomed[0].outOfWindow, 'before')
    assert.equal(zoomed[0].barWidthPct, 0)
    assert.equal(zoomed[0].selfWidthPct, 0)

    // Mid [450..550ms] occupies 25%..75% of [400..600ms]
    assert.equal(zoomed[1].outOfWindow, undefined)
    assert.equal(zoomed[1].barLeftPct, 25)
    assert.equal(zoomed[1].barWidthPct, 50)
    assert.equal(zoomed[1].selfWidthPct, 25)

    // Late [800..900ms] is after [400..600ms]: must NOT draw an overflowing bar past 100%
    assert.equal(zoomed[2].outOfWindow, 'after')
    assert.equal(zoomed[2].barLeftPct, 100)
    assert.equal(zoomed[2].barWidthPct, 0)
    assert.equal(zoomed[2].selfWidthPct, 0)
  })
})

describe('apmModel endpoint search matching (IP, VIP, listenPort, ip:port)', () => {
  it('matches primaryEndpoint, ips, serviceVips, listenPorts, and ip:port combinations', () => {
    const redisNode = {
      primaryEndpoint: '10.0.0.11:6379',
      ips: ['10.0.0.11', '192.168.1.156'],
      serviceVips: ['10.96.12.34'],
      listenPorts: ['6379', '16379'],
    }

    assert.equal(matchesNodeEndpoint(redisNode, '10.0.0.11'), true)
    assert.equal(matchesNodeEndpoint(redisNode, '192.168.1.156:6379'), true)
    assert.equal(matchesNodeEndpoint(redisNode, ':6379'), true)
    assert.equal(matchesNodeEndpoint(redisNode, '16379'), true)
    assert.equal(matchesNodeEndpoint(redisNode, '10.96.12.34:6379'), true)
    assert.equal(matchesNodeEndpoint(redisNode, '192.168.1.99'), false)
    assert.equal(matchesNodeEndpoint(redisNode, ''), false)
  })

  it('filters applications and service map graph by instance IP and port', () => {
    const emptyCell = { value: '', status: 'unknown' as const, chart: [] }
    const baseMetrics = {
      instances: emptyCell,
      latency: emptyCell,
      errors: emptyCell,
      upstreams: emptyCell,
      restarts: emptyCell,
      cpu: emptyCell,
      memory: emptyCell,
      diskIoLoad: emptyCell,
      diskUsage: emptyCell,
      network: emptyCell,
      dns: emptyCell,
      logs: emptyCell,
    }
    const apps: CorootApplicationItem[] = [
      {
        id: '_:HostService:redis-6379',
        name: 'redis-6379',
        namespace: '',
        kind: 'HostService',
        cluster: 'TST-1',
        category: 'application',
        status: 'ok',
        external: false,
        techType: { name: 'redis', icon: 'redis', report: 'Redis', status: 'ok' },
        labels: {},
        metrics: baseMetrics,
        hasLogErrors: false,
        needsIntegration: false,
        ips: ['10.0.0.11'],
        listenPorts: ['6379', '16379'],
        primaryEndpoint: '10.0.0.11:6379',
      },
    ]

    const matchedApps = filterAndSortApplications({
      items: apps,
      search: '10.0.0.11:6379',
      statusFilter: 'all',
      categoryFilter: 'all',
      namespaceFilter: '',
    })
    assert.equal(matchedApps.length, 1)

    const matchedGraph = filterServiceMapGraph({
      nodes: [
        {
          id: '_:HostService:redis-6379',
          name: 'redis-6379',
          namespace: '',
          kind: 'HostService',
          cluster: 'TST-1',
          category: 'application',
          tierHint: 'datastore',
          status: 'ok',
          external: false,
          custom: false,
          icon: 'redis',
          labels: {},
          indicators: [],
          ips: ['10.0.0.11'],
          listenPorts: ['6379'],
          primaryEndpoint: '10.0.0.11:6379',
        },
      ],
      edges: [],
      namespaceFilter: '',
      categoryFilter: 'all',
      onlyIssues: false,
      hideExternal: false,
      search: '10.0.0.11',
    })
    assert.equal(matchedGraph.nodes.length, 1)
  })

  it('expands micro-topology extra peers inline when extra <= 8 and refuses inline expansion when extra > 8', () => {
    const makeItems = (n: number) => Array.from({ length: n }, (_, i) => `dep-${i + 1}`)

    // <= 8 total: no extra peers
    const few = sliceMicroTopologyPeers(makeItems(5), false)
    assert.equal(few.visibleItems.length, 5)
    assert.equal(few.extraCount, 0)
    assert.equal(few.canExpandInline, false)
    assert.equal(few.isExpanded, false)

    // 12 total (+4 extra <= 8): inline expandable & collapsible
    const collapsed4 = sliceMicroTopologyPeers(makeItems(12), false)
    assert.equal(collapsed4.visibleItems.length, 8)
    assert.equal(collapsed4.extraCount, 4)
    assert.equal(collapsed4.canExpandInline, true)
    assert.equal(collapsed4.isExpanded, false)

    const expanded4 = sliceMicroTopologyPeers(makeItems(12), true)
    assert.equal(expanded4.visibleItems.length, 12)
    assert.equal(expanded4.extraCount, 4)
    assert.equal(expanded4.canExpandInline, true)
    assert.equal(expanded4.isExpanded, true)

    // 16 total (+8 boundary <= 8): still inline expandable
    const boundary8 = sliceMicroTopologyPeers(makeItems(16), true)
    assert.equal(boundary8.visibleItems.length, 16)
    assert.equal(boundary8.extraCount, 8)
    assert.equal(boundary8.canExpandInline, true)
    assert.equal(boundary8.isExpanded, true)

    // 17 (+9) and 28 (+20): extra > 8 must NOT expand inline even if expanded=true
    for (const total of [17, 28]) {
      const tooMany = sliceMicroTopologyPeers(makeItems(total), true)
      assert.equal(tooMany.visibleItems.length, 8)
      assert.equal(tooMany.extraCount, total - 8)
      assert.equal(tooMany.canExpandInline, false)
      assert.equal(tooMany.isExpanded, false)
    }
  })
})

describe('apmStatus corootStatusDotKind mapping', () => {
  it('maps critical, warning, ok, info, unknown and undefined to exact StatusDotKind values', () => {
    assert.equal(corootStatusDotKind('critical'), 'error')
    assert.equal(corootStatusDotKind('warning'), 'warning')
    assert.equal(corootStatusDotKind('ok'), 'ready')
    assert.equal(corootStatusDotKind('info'), 'running')
    assert.equal(corootStatusDotKind('unknown'), 'unknown')
    assert.equal(corootStatusDotKind(undefined), 'unknown')
  })
})
