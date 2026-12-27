import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import type { GrafanaDashboardSummary, NormalizedVariable } from '../src/api/grafana.ts'
import {
  ALL_VAR_SENTINEL,
  applyValueMappings,
  buildExternalUrlWithContext,
  buildNodeGrafanaHref,
  buildWorkloadGrafanaHref,
  computeGrafanaStep,
  computeInitialVariables,
  createConcurrencyPool,
  formatGrafanaValue,
  getDownstreamVariables,
  interpolateTextVariables,
  parseGrafanaUrlState,
  readFavoriteUids,
  readLastDashboardUid,
  reconcileVariableSelection,
  reduceSeriesValue,
  resolveInitialDashboard,
  resolveThresholdColor,
  toggleFavoriteUid,
  topologicalSortVariables,
  writeLastDashboardUid,
  type StorageLike,
} from '../src/views/grafana/grafanaModel.ts'

function createMemStorage(): StorageLike {
  const map = new Map<string, string>()
  return {
    getItem: (k) => map.get(k) ?? null,
    setItem: (k, v) => {
      map.set(k, v)
    },
  }
}

describe('formatGrafanaValue: K8s high-frequency unit formatting', () => {
  it('formats percent, bytes, throughput, duration, rates, cores and fallbacks cleanly', () => {
    assert.equal(formatGrafanaValue(null, 'percent'), '—')
    assert.equal(formatGrafanaValue(Number.NaN, 'bytes'), '—')

    assert.equal(formatGrafanaValue(73.456, 'percent'), '73.5%')
    assert.equal(formatGrafanaValue(0.842, 'percentunit'), '84.2%')
    assert.equal(formatGrafanaValue(0.842, 'percentunit', 2), '84.20%')

    assert.equal(formatGrafanaValue(512, 'bytes'), '512 B')
    assert.equal(formatGrafanaValue(2 * 1024 * 1024, 'bytes'), '2 MiB')
    assert.equal(formatGrafanaValue(1.5 * 1024 * 1024 * 1024, 'iecbytes'), '1.5 GiB')
    assert.equal(formatGrafanaValue(2_500_000_000, 'decbytes'), '2.5 GB')
    assert.equal(formatGrafanaValue(256, 'mbytes'), '256.0 MiB')

    assert.equal(formatGrafanaValue(1024 * 1024, 'binBps'), '1 MiB/s')
    assert.equal(formatGrafanaValue(1_500_000, 'Bps'), '1.5 MB/s')
    assert.equal(formatGrafanaValue(12_500, 'pps'), '12.50 Kpps')

    assert.equal(formatGrafanaValue(0.045, 's'), '45.0 ms')
    assert.equal(formatGrafanaValue(250, 'ms'), '250.0 ms')
    assert.equal(formatGrafanaValue(90_061, 'dtdurations'), '1d 1h')
    assert.equal(formatGrafanaValue(125, 'dtdurations'), '2m 5s')

    assert.equal(formatGrafanaValue(1250, 'reqps'), '1.25 K req/s')
    assert.equal(formatGrafanaValue(320, 'iops'), '320 iops')
    assert.equal(formatGrafanaValue(0.042, 'cores'), '42m')
    assert.equal(formatGrafanaValue(2.5, 'cores'), '2.5 cores')
    assert.equal(formatGrafanaValue(15_400, 'short'), '15.40 K')
    assert.equal(formatGrafanaValue(1, 'bool_yes_no'), 'Yes')
    assert.equal(formatGrafanaValue(0, 'bool_yes_no'), 'No')
    assert.equal(formatGrafanaValue(12.34, 'connections'), '12.34 connections')
  })

  it('evaluates thresholds, value mappings and series reducers', () => {
    const thresholds = [
      { value: null, color: 'green' },
      { value: 70, color: 'yellow' },
      { value: 85, color: 'red' },
    ]
    assert.equal(resolveThresholdColor(42, thresholds), '#3fb950')
    assert.equal(resolveThresholdColor(75, thresholds), '#e39e36')
    assert.equal(resolveThresholdColor(91, thresholds), '#f87171')

    const mappings = [
      { type: 'value', match: '1', text: 'UP', color: 'green' },
      { type: 'range', match: '2..5', text: 'WARN', color: 'orange' },
    ]
    assert.deepEqual(applyValueMappings(1, mappings), {
      matched: true,
      text: 'UP',
      color: '#3fb950',
    })
    assert.deepEqual(applyValueMappings(3, mappings), {
      matched: true,
      text: 'WARN',
      color: '#d97757',
    })

    const series = {
      name: 'pod-a',
      refId: 'A',
      points: [
        [1000, 10],
        [1060, 30],
        [1120, null],
      ] as [number, number | null][],
    }
    assert.equal(reduceSeriesValue(series, 'lastNotNull'), 30)
    assert.equal(reduceSeriesValue(series, 'last'), null)
    assert.equal(reduceSeriesValue(series, 'mean'), 20)
    assert.equal(reduceSeriesValue(series, 'max'), 30)
  })
})

describe('resolveInitialDashboard: 3-cluster heterogeneous catalog selection', () => {
  const cluster101Dashboards: GrafanaDashboardSummary[] = [
    {
      uid: 'alertmanager-overview',
      title: 'Alertmanager / Overview',
      folderUid: 'mixin',
      folderTitle: 'Mixin',
      tags: [],
      url: '/d/alertmanager-overview',
    },
    {
      uid: 'efa86fd1d0c121a26444b636a3f509a8',
      title: 'Kubernetes / Compute Resources / Cluster',
      folderUid: 'mixin',
      folderTitle: 'Mixin',
      tags: ['kubernetes-mixin'],
      url: '/d/efa86fd1d0c121a26444b636a3f509a8',
      sceneHints: ['cluster'],
    },
    {
      uid: 'AYA42jeNk',
      title: 'Node Exporter / Nodes',
      folderUid: 'mixin',
      folderTitle: 'Mixin',
      tags: [],
      url: '/d/AYA42jeNk',
      sceneHints: ['node'],
    },
    {
      uid: '6581e46e4e5c7ba40a07646395ef7b23',
      title: 'Kubernetes / Compute Resources / Pod',
      folderUid: 'mixin',
      folderTitle: 'Mixin',
      tags: [],
      url: '/d/6581e46e4e5c7ba40a07646395ef7b23',
      sceneHints: ['pod'],
    },
  ]

  const vmksDashboards: GrafanaDashboardSummary[] = [
    {
      uid: '6be0s85Mk',
      title: 'Grafana Overview',
      folderUid: '__general__',
      folderTitle: 'General',
      tags: [],
      url: '/d/6be0s85Mk',
    },
    {
      uid: 'k8s_views_global',
      title: 'Kubernetes / Views / Global',
      folderUid: 'k8s',
      folderTitle: 'Kubernetes',
      tags: [],
      url: '/d/k8s_views_global',
      sceneHints: ['cluster'],
    },
    {
      uid: 'rYdddlPWk',
      title: 'Node Exporter Full',
      folderUid: 'k8s',
      folderTitle: 'Kubernetes',
      tags: [],
      url: '/d/rYdddlPWk',
      sceneHints: ['node'],
    },
    {
      uid: 'k8s_views_pods',
      title: 'Kubernetes / Views / Pods',
      folderUid: 'k8s',
      folderTitle: 'Kubernetes',
      tags: [],
      url: '/d/k8s_views_pods',
      sceneHints: ['pod'],
    },
  ]

  it('selects canonical cluster overview on first visit across devtest and qatest/ms', () => {
    assert.equal(
      resolveInitialDashboard({ dashboards: cluster101Dashboards }),
      'efa86fd1d0c121a26444b636a3f509a8',
    )
    assert.equal(
      resolveInitialDashboard({ dashboards: vmksDashboards }),
      'k8s_views_global',
    )
  })

  it('honors priority chain: urlUid > scene > lastVisitedUid > favoriteUids > default', () => {
    assert.equal(
      resolveInitialDashboard({
        dashboards: vmksDashboards,
        urlUid: '6be0s85Mk',
        scene: 'node',
        lastVisitedUid: 'k8s_views_pods',
        favoriteUids: ['k8s_views_global'],
      }),
      '6be0s85Mk',
    )

    assert.equal(
      resolveInitialDashboard({
        dashboards: cluster101Dashboards,
        scene: 'node',
        lastVisitedUid: 'efa86fd1d0c121a26444b636a3f509a8',
      }),
      'AYA42jeNk',
    )

    assert.equal(
      resolveInitialDashboard({
        dashboards: vmksDashboards,
        scene: 'pod',
      }),
      'k8s_views_pods',
    )

    assert.equal(
      resolveInitialDashboard({
        dashboards: vmksDashboards,
        lastVisitedUid: 'rYdddlPWk',
        favoriteUids: ['k8s_views_pods'],
      }),
      'rYdddlPWk',
    )

    assert.equal(
      resolveInitialDashboard({
        dashboards: vmksDashboards,
        lastVisitedUid: 'stale-nonexistent-uid',
        favoriteUids: ['k8s_views_pods'],
      }),
      'k8s_views_pods',
    )
  })
})

describe('Variables: one-way global namespace seeding, deep-link hints & DAG cascade', () => {
  const sampleVars: NormalizedVariable[] = [
    {
      name: 'cluster_const',
      label: '',
      type: 'constant',
      hide: 2,
      multi: false,
      includeAll: false,
      allValue: '',
      current: ['.*'],
      options: [{ text: '.*', value: '.*' }],
      dependsOn: [],
    },
    {
      name: 'datasource',
      label: 'Datasource',
      type: 'datasource',
      hide: 0,
      multi: false,
      includeAll: false,
      allValue: '',
      current: ['prometheus'],
      options: [{ text: 'Prometheus', value: 'prometheus' }],
      dependsOn: [],
    },
    {
      name: 'namespace',
      label: 'Namespace',
      type: 'query',
      hide: 0,
      multi: false,
      includeAll: true,
      allValue: '.*',
      current: [ALL_VAR_SENTINEL],
      options: [],
      dependsOn: ['datasource'],
    },
    {
      name: 'pod',
      label: 'Pod',
      type: 'query',
      hide: 0,
      multi: true,
      includeAll: true,
      allValue: '.*',
      current: [ALL_VAR_SENTINEL],
      options: [],
      dependsOn: ['datasource', 'namespace'],
    },
  ]

  it('pre-fills $namespace from AppContext.namespace only when URL has no var-namespace', () => {
    const seeded = computeInitialVariables({
      variables: sampleVars,
      globalNamespace: 'default',
    })
    assert.deepEqual(seeded.namespace, ['default'])
    assert.deepEqual(seeded.cluster_const, ['.*'])

    // URL 显式指定 var-namespace 时以 URL 为准
    const overridden = computeInitialVariables({
      variables: sampleVars,
      urlVars: { namespace: ['kube-system'] },
      globalNamespace: 'default',
    })
    assert.deepEqual(overridden.namespace, ['kube-system'])

    // 全局处于「全部命名空间」('') 时保持看板自身默认值
    const allNs = computeInitialVariables({
      variables: sampleVars,
      globalNamespace: '',
    })
    assert.deepEqual(allNs.namespace, [ALL_VAR_SENTINEL])
  })

  it('matches Node IP:Port and Deployment pod prefixes during option reconciliation', () => {
    const nodeHref = buildNodeGrafanaHref({ nodeName: 'k8s-node-01', internalIp: '10.20.12.101' })
    const parsedNode = parseGrafanaUrlState(nodeHref.split('?')[1])
    assert.equal(parsedNode.scene, 'node')
    assert.equal(parsedNode.hintNode, 'k8s-node-01')
    assert.equal(parsedNode.hintIp, '10.20.12.101')

    const instanceVar: NormalizedVariable = {
      name: 'instance',
      label: 'Instance',
      type: 'query',
      hide: 0,
      multi: false,
      includeAll: false,
      allValue: '',
      current: ['10.20.12.102:9100'],
      options: [],
      dependsOn: [],
    }
    const matchedNode = reconcileVariableSelection({
      variable: instanceVar,
      options: [
        { text: '10.20.12.102:9100', value: '10.20.12.102:9100' },
        { text: '10.20.12.101:9100', value: '10.20.12.101:9100' },
      ],
      currentSelected: ['10.20.12.102:9100'],
      hintNode: parsedNode.hintNode,
      hintIp: parsedNode.hintIp,
      applyHints: true,
    })
    assert.deepEqual(matchedNode, ['10.20.12.101:9100'])

    const wlHref = buildWorkloadGrafanaHref({
      kind: 'deployment',
      name: 'kubea-server',
      namespace: 'default',
    })
    const parsedWl = parseGrafanaUrlState(wlHref.split('?')[1])
    assert.equal(parsedWl.scene, 'pod')
    assert.deepEqual(parsedWl.urlVars.namespace, ['default'])
    assert.equal(parsedWl.hintPod, 'kubea-server')

    const matchedPods = reconcileVariableSelection({
      variable: sampleVars[3],
      options: [
        { text: 'All', value: ALL_VAR_SENTINEL },
        { text: 'kubea-server-6b7f8-abc', value: 'kubea-server-6b7f8-abc' },
        { text: 'kubea-server-6b7f8-xyz', value: 'kubea-server-6b7f8-xyz' },
        { text: 'redis-0', value: 'redis-0' },
      ],
      currentSelected: [ALL_VAR_SENTINEL],
      hintPod: parsedWl.hintPod,
      hintKind: parsedWl.hintKind,
      applyHints: true,
    })
    assert.deepEqual(matchedPods, ['kubea-server-6b7f8-abc', 'kubea-server-6b7f8-xyz'])
  })

  it('orders dependent variables topologically and computes downstream cascade', () => {
    const reversed = sampleVars.toReversed()
    const sortedNames = topologicalSortVariables(reversed).map((v) => v.name)
    assert.ok(sortedNames.indexOf('datasource') < sortedNames.indexOf('namespace'))
    assert.ok(sortedNames.indexOf('namespace') < sortedNames.indexOf('pod'))

    const downstreamOfDs = getDownstreamVariables(sampleVars, 'datasource').map((v) => v.name)
    assert.deepEqual(downstreamOfDs, ['namespace', 'pod'])

    const downstreamOfNs = getDownstreamVariables(sampleVars, 'namespace').map((v) => v.name)
    assert.deepEqual(downstreamOfNs, ['pod'])
  })

  it('interpolates variables, builds external :30090 links and isolates per-cluster storage', () => {
    assert.equal(
      interpolateTextVariables('CPU of $namespace / ${pod:raw}', {
        namespace: ['vmks'],
        pod: [ALL_VAR_SENTINEL],
      }),
      'CPU of vmks / All',
    )

    const ext = buildExternalUrlWithContext('http://10.44.3.43:30090/d/k8s_views_global?orgId=1', {
      startSec: 1762820000,
      endSec: 1762823600,
      vars: { namespace: ['vmks'] },
    })
    assert.ok(ext.includes('from=1762820000000'))
    assert.ok(ext.includes('to=1762823600000'))
    assert.ok(ext.includes('var-namespace=vmks'))

    const store = createMemStorage()
    toggleFavoriteUid('uid-a', 'devtest', store)
    toggleFavoriteUid('uid-b', 'ms', store)
    writeLastDashboardUid('uid-last-101', 'devtest', store)
    assert.deepEqual(readFavoriteUids('devtest', store), ['uid-a'])
    assert.deepEqual(readFavoriteUids('ms', store), ['uid-b'])
    assert.equal(readLastDashboardUid('devtest', store), 'uid-last-101')
    assert.equal(computeGrafanaStep(1000, 4600), 30)

    const customUrl = parseGrafanaUrlState('uid=k8s_views_global&view=catalog&from=1762820000000&to=1762823600000')
    assert.equal(customUrl.viewMode, 'catalog')
    assert.equal(customUrl.rangePreset, 'custom')
    assert.deepEqual(customUrl.customRangeMs, [1762820000000, 1762823600000])

    const presetUrl = parseGrafanaUrlState('uid=k8s_views_global&range=6h')
    assert.equal(presetUrl.viewMode, 'dashboard')
    assert.equal(presetUrl.rangePreset, '6h')
    assert.equal(presetUrl.customRangeMs, null)
  })

  it('enforces max concurrency and removes aborted tasks from queue immediately', async () => {
    const pool = createConcurrencyPool(2)
    let peak = 0
    let running = 0
    const gates: Array<() => void> = []

    const makeTask = (id: number) => () =>
      new Promise<number>((resolve) => {
        running++
        peak = Math.max(peak, running)
        gates.push(() => {
          running--
          resolve(id)
        })
      })

    const p1 = pool.run(makeTask(1))
    const p2 = pool.run(makeTask(2))
    const abortCtrl = new AbortController()
    const p3 = pool.run(makeTask(3), abortCtrl.signal)
    const p4 = pool.run(makeTask(4))

    assert.equal(pool.activeCount(), 2)
    assert.equal(pool.pendingCount(), 2)

    abortCtrl.abort()
    await assert.rejects(p3, { name: 'AbortError' })
    assert.equal(pool.pendingCount(), 1)

    while (gates.length > 0) {
      const release = gates.shift()!
      release()
      await new Promise((r) => setTimeout(r, 5))
    }

    const [r1, r2, r4] = await Promise.all([p1, p2, p4])
    assert.deepEqual([r1, r2, r4], [1, 2, 4])
    assert.equal(peak, 2)
  })
})
