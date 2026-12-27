import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { CorootMapEdge, CorootMapNode } from '../src/api/coroot.ts'
import {
  computeFocusSubgraph,
  computeTopologicalColumns,
  detectBackEdges,
  evaluateEdgeFlow,
} from '../src/views/apm/serviceMapColumns.ts'
import { filterAndSortApplications } from '../src/views/apm/apmModel.ts'

function mkNode(
  id: string,
  partial: Partial<CorootMapNode> = {},
): CorootMapNode {
  return {
    id,
    name: partial.name ?? id,
    namespace: partial.namespace ?? 'prod',
    kind: partial.kind ?? 'Deployment',
    cluster: 'TST-1',
    category: partial.category ?? 'application',
    status: partial.status ?? 'ok',
    icon: partial.icon ?? 'go',
    external: partial.external ?? false,
    custom: false,
    tierHint: partial.tierHint ?? 'application',
    labels: {},
    indicators: [],
    ...partial,
  }
}

describe('serviceMapColumns topological layout & cycle safety', () => {
  it('orders multi-tier call chain left-to-right and isolates disconnected nodes', () => {
    const nodes: CorootMapNode[] = [
      mkNode('mysql', { tierHint: 'datastore', icon: 'mysql' }),
      mkNode('stripe', { tierHint: 'external', external: true, namespace: '' }),
      mkNode('ingress', { tierHint: 'ingress', category: 'control-plane' }),
      mkNode('order', { tierHint: 'application' }),
      mkNode('gateway', { tierHint: 'application' }),
      mkNode('lonely', { tierHint: 'application' }),
    ]
    const edges: CorootMapEdge[] = [
      { id: 'e1', source: 'ingress', target: 'gateway', status: 'ok', weight: 10 },
      { id: 'e2', source: 'gateway', target: 'order', status: 'ok', weight: 8 },
      { id: 'e3', source: 'order', target: 'mysql', status: 'ok', weight: 20 },
      { id: 'e4', source: 'order', target: 'stripe', status: 'warning', weight: 2 },
    ]

    const res = computeTopologicalColumns(nodes, edges)
    assert.equal(res.isolatedNodes.length, 1)
    assert.equal(res.isolatedNodes[0].id, 'lonely')

    const pos = res.nodePosition
    assert.ok(pos.get('ingress')!.col < pos.get('gateway')!.col)
    assert.ok(pos.get('gateway')!.col < pos.get('order')!.col)
    assert.ok(pos.get('order')!.col < pos.get('mysql')!.col)
    assert.ok(pos.get('mysql')!.col <= pos.get('stripe')!.col)
  })

  it('breaks mutual cycles deterministically without infinite loops', () => {
    const nodes: CorootMapNode[] = [
      mkNode('entry', { tierHint: 'ingress' }),
      mkNode('svc-a'),
      mkNode('svc-b'),
      mkNode('svc-c'),
    ]
    const edges: CorootMapEdge[] = [
      { id: 'entry->a', source: 'entry', target: 'svc-a', status: 'ok', weight: 5 },
      { id: 'a->b', source: 'svc-a', target: 'svc-b', status: 'ok', weight: 5 },
      { id: 'b->c', source: 'svc-b', target: 'svc-c', status: 'ok', weight: 5 },
      { id: 'c->a', source: 'svc-c', target: 'svc-a', status: 'ok', weight: 1 },
    ]

    const back = detectBackEdges(nodes, edges)
    assert.equal(back.has('c->a'), true)

    const res = computeTopologicalColumns(nodes, edges)
    assert.equal(res.columns.length, 4)
    assert.equal(res.nodePosition.get('entry')!.col, 0)
    assert.equal(res.nodePosition.get('svc-a')!.col, 1)
    assert.equal(res.nodePosition.get('svc-b')!.col, 2)
    assert.equal(res.nodePosition.get('svc-c')!.col, 3)
  })

  it('lays out 1,000 nodes and 3,000 edges in milliseconds without blocking', () => {
    const nodes: CorootMapNode[] = []
    const edges: CorootMapEdge[] = []
    for (let i = 0; i < 1000; i++) {
      nodes.push(
        mkNode(`svc-${i}`, {
          tierHint: i < 50 ? 'ingress' : i >= 900 ? 'datastore' : 'application',
        }),
      )
    }
    for (let i = 0; i < 3000; i++) {
      const src = `svc-${i % 900}`
      const dst = `svc-${(i * 7 + 53) % 1000}`
      if (src !== dst) {
        edges.push({ id: `e-${i}`, source: src, target: dst, status: 'ok', weight: 1 })
      }
    }

    // 预热 V8 JIT 后再测墙钟上界，消除 33 套件并发剥离 TS 时的冷启动抖动（仅守卫 O(N^2) 算法退化）
    computeTopologicalColumns(nodes, edges)
    const t0 = performance.now()
    const res = computeTopologicalColumns(nodes, edges)
    const elapsedMs = performance.now() - t0

    assert.ok(res.columns.length >= 2)
    assert.ok(elapsedMs < 500, `Expected <500ms for 1,000 nodes, took ${elapsedMs.toFixed(2)}ms`)
  })

  it('focuses business subgraph while retaining 1-hop ingress/infra dependencies', () => {
    const nodes: CorootMapNode[] = [
      mkNode('nginx-ingress', { category: 'control-plane', tierHint: 'ingress' }),
      mkNode('coredns', { category: 'control-plane', tierHint: 'infra' }),
      mkNode('checkout', { category: 'application' }),
      mkNode('redis', { category: 'application', tierHint: 'datastore' }),
    ]
    const edges: CorootMapEdge[] = [
      { id: '1', source: 'nginx-ingress', target: 'checkout', status: 'ok', weight: 10 },
      { id: '2', source: 'checkout', target: 'redis', status: 'ok', weight: 10 },
    ]

    const focused = computeFocusSubgraph(nodes, edges, {
      scope: 'business',
      namespaceFilter: '',
      onlyIssues: false,
      hideExternal: false,
      search: '',
    })

    const ids = new Set(focused.nodes.map((n) => n.id))
    assert.equal(ids.has('checkout'), true)
    assert.equal(ids.has('redis'), true)
    assert.equal(ids.has('nginx-ingress'), true)
    assert.equal(ids.has('coredns'), false)

    // Deep-linking ?focus=coredns must retain coredns even under business scope
    const deepLinked = computeFocusSubgraph(nodes, edges, {
      scope: 'business',
      namespaceFilter: '',
      onlyIssues: false,
      hideExternal: false,
      search: '',
      focusNodeId: 'coredns',
    })
    assert.equal(
      deepLinked.nodes.some((n) => n.id === 'coredns'),
      true,
    )
  })

  it('blocks monitoring/infra 1-hop scraper penetration in business scope and supports IP/port search', () => {
    const nodes: CorootMapNode[] = [
      mkNode('vmagent', { category: 'monitoring', tierHint: 'infra' }),
      mkNode('coroot-node-agent', { category: 'monitoring', tierHint: 'infra' }),
      mkNode('order-svc', {
        category: 'application',
        primaryEndpoint: '10.96.10.20:8080',
        serviceVips: ['10.96.10.20'],
        listenPorts: ['8080'],
      }),
      mkNode('redis-6379', {
        category: 'application',
        tierHint: 'datastore',
        icon: 'redis',
        primaryEndpoint: '10.0.0.11:6379',
        ips: ['10.0.0.11'],
        listenPorts: ['6379', '16379'],
      }),
    ]
    const edges: CorootMapEdge[] = [
      { id: 'scrape-1', source: 'vmagent', target: 'order-svc', status: 'ok', weight: 1 },
      { id: 'scrape-2', source: 'coroot-node-agent', target: 'redis-6379', status: 'ok', weight: 1 },
      { id: 'biz-1', source: 'order-svc', target: 'redis-6379', status: 'ok', weight: 15, rps: 15 },
    ]

    const biz = computeFocusSubgraph(nodes, edges, {
      scope: 'business',
      namespaceFilter: '',
      onlyIssues: false,
      hideExternal: false,
      search: '',
    })
    const bizIds = new Set(biz.nodes.map((n) => n.id))
    assert.equal(bizIds.has('order-svc'), true)
    assert.equal(bizIds.has('redis-6379'), true)
    assert.equal(bizIds.has('vmagent'), false, 'vmagent must not penetrate business scope via scrape edge')
    assert.equal(bizIds.has('coroot-node-agent'), false)

    const byIp = computeFocusSubgraph(nodes, edges, {
      scope: 'business',
      namespaceFilter: '',
      onlyIssues: false,
      hideExternal: false,
      search: '10.0.0.11',
    })
    const byIpIds = new Set(byIp.nodes.map((n) => n.id))
    assert.equal(byIpIds.has('redis-6379'), true)
    assert.equal(byIpIds.has('order-svc'), true, '1-hop business caller of Redis should remain visible')
    assert.equal(byIpIds.has('coroot-node-agent'), false, 'searching Redis IP in business scope must not pull monitoring scrapers')

    const focusedBizClick = computeFocusSubgraph(nodes, edges, {
      scope: 'business',
      namespaceFilter: '',
      onlyIssues: false,
      hideExternal: false,
      search: '',
      focusNodeId: 'order-svc',
    })
    assert.equal(
      focusedBizClick.nodes.some((n) => n.id === 'vmagent'),
      false,
      'clicking a business node must not inject vmagent scraper or jump visible node count',
    )

    const explicitInfraSearch = computeFocusSubgraph(nodes, edges, {
      scope: 'business',
      namespaceFilter: '',
      onlyIssues: false,
      hideExternal: false,
      search: 'vmagent',
    })
    assert.equal(explicitInfraSearch.nodes.some((n) => n.id === 'vmagent'), true)
    assert.equal(explicitInfraSearch.nodes.some((n) => n.id === 'order-svc'), true)

    const byPort = computeFocusSubgraph(nodes, edges, {
      scope: 'business',
      namespaceFilter: '',
      onlyIssues: false,
      hideExternal: false,
      search: ':6379',
    })
    assert.equal(byPort.nodes.some((n) => n.id === 'redis-6379'), true)

    const filteredApps = filterAndSortApplications({
      items: [
        {
          id: 'TST-1:_:HostService:redis-6379',
          name: 'redis-6379',
          namespace: '_',
          kind: 'HostService',
          cluster: 'TST-1',
          category: 'application',
          status: 'ok',
          external: false,
          techType: { name: 'Redis', icon: 'redis', report: 'Instances', status: 'ok' },
          labels: {},
          ips: ['10.0.0.11'],
          listenPorts: ['6379'],
          primaryEndpoint: '10.0.0.11:6379',
          metrics: {
            instances: { value: '1/1', status: 'ok', chart: [] },
            latency: { value: '—', status: 'unknown', chart: [] },
            errors: { value: '—', status: 'unknown', chart: [] },
            upstreams: { value: '—', status: 'unknown', chart: [] },
            restarts: { value: '0', status: 'ok', chart: [] },
            cpu: { value: '10m', status: 'ok', chart: [] },
            memory: { value: '64 MiB', status: 'ok', chart: [] },
            diskIoLoad: { value: '—', status: 'unknown', chart: [] },
            diskUsage: { value: '—', status: 'unknown', chart: [] },
            network: { value: '—', status: 'unknown', chart: [] },
            dns: { value: '—', status: 'unknown', chart: [] },
            logs: { value: '—', status: 'unknown', chart: [] },
          },
          hasLogErrors: false,
          needsIntegration: false,
        },
      ],
      search: '10.0.0.11',
      statusFilter: 'all',
      categoryFilter: 'all',
      namespaceFilter: '',
    })
    assert.equal(filteredApps.length, 1)
  })

  it('evaluates active traffic flow vs idle pools and Redis Gossip heartbeats', () => {
    const appNode = mkNode('order', { tierHint: 'application' })
    const redisA = mkNode('redis-0', { tierHint: 'datastore', icon: 'redis' })
    const redisB = mkNode('redis-1', { tierHint: 'datastore', icon: 'redis' })

    const lowBiz = evaluateEdgeFlow(
      { id: 'e1', source: 'order', target: 'redis-0', status: 'ok', weight: 0.04, rps: 0.04, protocols: ['redis'] },
      appNode,
      redisA,
    )
    assert.equal(lowBiz.flowing, true)
    assert.equal(lowBiz.particleCount, 1)
    assert.ok(lowBiz.speedPxPerSec >= 48)

    const idlePool = evaluateEdgeFlow(
      { id: 'e2', source: 'order', target: 'redis-0', status: 'ok', weight: 0.1, txBytesPerSec: 120, rxBytesPerSec: 80 },
      appNode,
      redisA,
    )
    assert.equal(idlePool.flowing, false)
    assert.equal(idlePool.particleCount, 0)

    const gossip = evaluateEdgeFlow(
      {
        id: 'e3',
        source: 'redis-0',
        target: 'redis-1',
        status: 'ok',
        weight: 0.2,
        protocols: ['tcp'],
        txBytesPerSec: 700,
        rxBytesPerSec: 700,
      },
      redisA,
      redisB,
    )
    assert.equal(gossip.flowing, false)
    assert.equal(gossip.particleCount, 0)

    const repl = evaluateEdgeFlow(
      {
        id: 'e4',
        source: 'redis-0',
        target: 'redis-1',
        status: 'ok',
        weight: 1,
        protocols: ['tcp'],
        txBytesPerSec: 32 * 1024,
        rxBytesPerSec: 1024,
      },
      redisA,
      redisB,
    )
    assert.equal(repl.flowing, true)
    assert.ok(repl.particleCount >= 1)
  })
})
