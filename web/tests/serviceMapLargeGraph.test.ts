import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { CorootMapEdge, CorootMapNode } from '../src/api/coroot.ts'
import {
  buildCanvas2DLayout,
  computeCanvasEdgeCurve,
  computeFlyToViewport,
  computeNodeDegrees,
  computeWorldViewportBounds,
  isEdgeBoundsInViewport,
  isNodeInViewport,
  selectLodLabels,
} from '../src/views/apm/serviceMapCanvasLayout.ts'
import {
  buildFilteredServiceMapGraph,
  buildServiceGroupGraph,
  extractEgoSubgraph,
  L1_AUTO_GROUP_NODE_THRESHOLD,
  partitionIsolatedNodes,
} from '../src/views/apm/serviceMapGrouping.ts'

function mkNode(id: string, partial: Partial<CorootMapNode> = {}): CorootMapNode {
  return {
    id,
    name: partial.name ?? id,
    namespace: partial.namespace ?? 'prod-biz',
    kind: partial.kind ?? 'Deployment',
    cluster: 'prod-cluster',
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

describe('serviceMapLargeGraph grouping, ego focus, noise suppression & 220-node LOD/culling', () => {
  it('suppresses external, isolated 0-edge, and monitoring/control-plane noise by default', () => {
    const nodes: CorootMapNode[] = [
      mkNode('ingress-gw', { namespace: 'ingress-nginx', category: 'control-plane', tierHint: 'ingress', inboundRps: 200 }),
      mkNode('order-api', { namespace: 'prod-order', inboundRps: 120 }),
      mkNode('mysql-main', { namespace: 'prod-db', tierHint: 'datastore', icon: 'mysql', inboundRps: 80 }),
      mkNode('ext-alipay', { namespace: '', external: true, tierHint: 'external', category: 'external' }),
      mkNode('vmagent', { namespace: 'vmks', category: 'monitoring', tierHint: 'infra' }),
      mkNode('coredns', { namespace: 'kube-system', category: 'control-plane', tierHint: 'infra' }),
      mkNode('orphan-job', { namespace: 'prod-order', status: 'warning' }),
      mkNode('orphan-cron', { namespace: 'prod-order', status: 'ok' }),
    ]
    const edges: CorootMapEdge[] = [
      { id: 'e1', source: 'ingress-gw', target: 'order-api', status: 'ok', weight: 10, rps: 120 },
      { id: 'e2', source: 'order-api', target: 'mysql-main', status: 'ok', weight: 10, rps: 80 },
      { id: 'e3', source: 'order-api', target: 'ext-alipay', status: 'ok', weight: 5, rps: 10 },
      { id: 'e4', source: 'vmagent', target: 'order-api', status: 'ok', weight: 1, rps: 1 },
      { id: 'e5', source: 'order-api', target: 'coredns', status: 'ok', weight: 1, rps: 2 },
    ]

    const defaultRes = buildFilteredServiceMapGraph(nodes, edges, {
      scope: 'business',
      namespaceFilter: '',
      onlyIssues: false,
      hideExternal: true,
      hideInfraNoise: true,
      hideIsolated: true,
      minRps: 0,
      errorOnlyPaths: false,
      search: '',
    })

    const visibleIds = new Set(defaultRes.nodes.map((n) => n.id))
    assert.deepEqual(Array.from(visibleIds).toSorted(), ['ingress-gw', 'mysql-main', 'order-api'])
    assert.equal(defaultRes.isolatedNodes.length, 2)
    assert.equal(defaultRes.isolatedNodes[0].id, 'orphan-job', 'isolated nodes must sort critical/warning first')
    assert.equal(defaultRes.isolatedNodes[1].id, 'orphan-cron')
    assert.equal(visibleIds.has('ext-alipay'), false)
    assert.equal(visibleIds.has('vmagent'), false)
    assert.equal(visibleIds.has('coredns'), false)

    // Toggling hideInfraNoise off and hideExternal off reveals full topology
    const fullRes = buildFilteredServiceMapGraph(nodes, edges, {
      scope: 'business',
      namespaceFilter: '',
      onlyIssues: false,
      hideExternal: false,
      hideInfraNoise: false,
      hideIsolated: false,
      minRps: 0,
      errorOnlyPaths: false,
      search: '',
    })
    assert.equal(fullRes.nodes.length, 8)
  })

  it('filters by minimum RPS and error-only paths cleanly', () => {
    const nodes: CorootMapNode[] = [
      mkNode('gw', { tierHint: 'ingress', inboundRps: 100 }),
      mkNode('svc-fast', { inboundRps: 50 }),
      mkNode('svc-slow', { inboundRps: 0.2, status: 'critical' }),
      mkNode('db-ok', { tierHint: 'datastore', inboundRps: 50 }),
      mkNode('db-err', { tierHint: 'datastore', status: 'critical', inboundRps: 0.2 }),
    ]
    const edges: CorootMapEdge[] = [
      { id: 'e-fast-1', source: 'gw', target: 'svc-fast', status: 'ok', weight: 50, rps: 50 },
      { id: 'e-fast-2', source: 'svc-fast', target: 'db-ok', status: 'ok', weight: 50, rps: 50 },
      { id: 'e-err-1', source: 'gw', target: 'svc-slow', status: 'critical', weight: 1, rps: 0.2, errorRatePct: 25 },
      { id: 'e-err-2', source: 'svc-slow', target: 'db-err', status: 'warning', weight: 1, rps: 0.2, latencyMs: 1200 },
    ]

    const highTraffic = buildFilteredServiceMapGraph(nodes, edges, {
      scope: 'business',
      namespaceFilter: '',
      onlyIssues: false,
      hideExternal: true,
      hideInfraNoise: true,
      hideIsolated: true,
      minRps: 10,
      errorOnlyPaths: false,
      search: '',
    })
    assert.deepEqual(
      highTraffic.nodes.map((n) => n.id).toSorted(),
      ['db-ok', 'gw', 'svc-fast'],
    )
    assert.equal(highTraffic.edges.length, 2)

    const errorOnly = buildFilteredServiceMapGraph(nodes, edges, {
      scope: 'business',
      namespaceFilter: '',
      onlyIssues: false,
      hideExternal: true,
      hideInfraNoise: true,
      hideIsolated: true,
      minRps: 0,
      errorOnlyPaths: true,
      search: '',
    })
    assert.deepEqual(
      errorOnly.nodes.map((n) => n.id).toSorted(),
      ['db-err', 'gw', 'svc-slow'],
    )
    assert.deepEqual(
      errorOnly.edges.map((e) => e.id).toSorted(),
      ['e-err-1', 'e-err-2'],
    )
  })

  it('collapses services into L1 Namespace and Tier super-nodes with health counts, RPS, and aggregated edges', () => {
    const nodes: CorootMapNode[] = [
      mkNode('gw-1', { namespace: 'ns-edge', tierHint: 'ingress', status: 'ok', inboundRps: 100 }),
      mkNode('ord-1', { namespace: 'ns-order', tierHint: 'application', status: 'ok', inboundRps: 60 }),
      mkNode('ord-2', { namespace: 'ns-order', tierHint: 'application', status: 'critical', inboundRps: 40 }),
      mkNode('ord-3', { namespace: 'ns-order', tierHint: 'application', status: 'warning', inboundRps: 10 }),
      mkNode('pg-1', { namespace: 'ns-data', tierHint: 'datastore', status: 'ok', inboundRps: 90 }),
    ]
    const edges: CorootMapEdge[] = [
      { id: 'e1', source: 'gw-1', target: 'ord-1', status: 'ok', weight: 60, rps: 60 },
      { id: 'e2', source: 'gw-1', target: 'ord-2', status: 'critical', weight: 40, rps: 40, errorRatePct: 12 },
      { id: 'e3', source: 'ord-1', target: 'ord-3', status: 'warning', weight: 10, rps: 10 },
      { id: 'e4', source: 'ord-2', target: 'pg-1', status: 'ok', weight: 90, rps: 90 },
    ]

    const nsGrouped = buildServiceGroupGraph(nodes, edges, 'namespace')
    assert.equal(nsGrouped.groups.length, 3)

    const orderGroup = nsGrouped.groups.find((g) => g.key === 'ns-order')!
    assert.equal(orderGroup.serviceCount, 3)
    assert.equal(orderGroup.status, 'critical')
    assert.deepEqual(orderGroup.healthCounts, { normal: 1, warning: 1, critical: 1, unknown: 0 })
    assert.equal(orderGroup.totalInboundRps, 110)
    assert.equal(orderGroup.internalEdgeCount, 1, 'intra-namespace edge ord-1 -> ord-3 counted internally')

    assert.equal(nsGrouped.edges.length, 2, 'only inter-group aggregated edges appear')
    const gwToOrder = nsGrouped.edges.find((e) => e.source === 'group:namespace:ns-edge')!
    assert.equal(gwToOrder.edgeCount, 2)
    assert.equal(gwToOrder.totalRps, 100)
    assert.equal(gwToOrder.status, 'critical')

    const tierGrouped = buildServiceGroupGraph(nodes, edges, 'tier')
    assert.equal(tierGrouped.groups.length, 3)
    const appTier = tierGrouped.groups.find((g) => g.key === 'application')!
    assert.equal(appTier.serviceCount, 3)
    assert.equal(appTier.internalEdgeCount, 1)
  })

  it('extracts directed L2 1-hop and 2-hop Ego subgraphs without sibling explosion', () => {
    const nodes: CorootMapNode[] = [
      mkNode('client-a'),
      mkNode('gw'),
      mkNode('sibling-svc'),
      mkNode('order'),
      mkNode('inventory'),
      mkNode('redis'),
      mkNode('mysql'),
      mkNode('deep-3hop'),
    ]
    const edges: CorootMapEdge[] = [
      { id: '1', source: 'client-a', target: 'gw', status: 'ok', weight: 1 },
      { id: '2', source: 'gw', target: 'order', status: 'ok', weight: 1 },
      // sibling-svc shares gw, must NOT be pulled into order's 2-hop directed ego graph
      { id: '3', source: 'gw', target: 'sibling-svc', status: 'ok', weight: 1 },
      { id: '4', source: 'order', target: 'inventory', status: 'ok', weight: 1 },
      { id: '5', source: 'order', target: 'redis', status: 'ok', weight: 1 },
      { id: '6', source: 'inventory', target: 'mysql', status: 'ok', weight: 1 },
      { id: '7', source: 'mysql', target: 'deep-3hop', status: 'ok', weight: 1 },
    ]

    const ego1 = extractEgoSubgraph(nodes, edges, 'order', 1)
    assert.deepEqual(
      ego1.nodes.map((n) => n.id).toSorted(),
      ['gw', 'inventory', 'order', 'redis'],
    )
    assert.equal(ego1.upstreamIds.has('gw'), true)
    assert.equal(ego1.downstreamIds.has('inventory'), true)
    assert.equal(ego1.downstreamIds.has('redis'), true)

    const ego2 = extractEgoSubgraph(nodes, edges, 'order', 2)
    assert.deepEqual(
      ego2.nodes.map((n) => n.id).toSorted(),
      ['client-a', 'gw', 'inventory', 'mysql', 'order', 'redis'],
    )
    assert.equal(ego2.nodes.some((n) => n.id === 'sibling-svc'), false)
    assert.equal(ego2.nodes.some((n) => n.id === 'deep-3hop'), false)
  })

  it('partitions isolated nodes cleanly and supports 220-node layout, culling, Bezier arcs, LOD labels & flyTo', () => {
    const nodes: CorootMapNode[] = []
    const edges: CorootMapEdge[] = []
    for (let i = 0; i < 220; i++) {
      const ns = `ns-${i % 8}`
      const tier = i < 12 ? 'ingress' : i >= 190 ? 'datastore' : 'application'
      const status = i === 15 ? 'critical' : i === 42 ? 'warning' : 'ok'
      nodes.push(mkNode(`svc-${i}`, { namespace: ns, tierHint: tier, status, inboundRps: 220 - i }))
    }
    for (let i = 0; i < 12; i++) {
      for (let k = 0; k < 5; k++) {
        const targetIdx = 12 + ((i * 13 + k * 7) % 178)
        edges.push({
          id: `e-in-${i}-${k}`,
          source: `svc-${i}`,
          target: `svc-${targetIdx}`,
          status: 'ok',
          weight: 5,
          rps: 20,
        })
      }
    }
    for (let i = 12; i < 190; i++) {
      const dbIdx = 190 + (i % 30)
      edges.push({
        id: `e-db-${i}`,
        source: `svc-${i}`,
        target: `svc-${dbIdx}`,
        status: i === 15 ? 'critical' : 'ok',
        weight: 4,
        rps: 10,
      })
    }
    // Cross-layer skip edge ingress -> datastore
    edges.push({
      id: 'e-skip',
      source: 'svc-0',
      target: 'svc-190',
      status: 'ok',
      weight: 3,
      rps: 5,
    })

    const part = partitionIsolatedNodes(nodes, edges)
    assert.ok(part.connectedNodes.length > L1_AUTO_GROUP_NODE_THRESHOLD)

    const grouped = buildServiceGroupGraph(part.connectedNodes, part.edges, 'namespace')
    assert.equal(grouped.groups.length, 8)

    const layout = buildCanvas2DLayout(part.connectedNodes, part.edges)
    assert.equal(layout.length, part.connectedNodes.length)

    // Multi-column skip edge must arch via cubic Bezier instead of a degenerate straight line
    const srcLayout = layout.find((s) => s.node.id === 'svc-0')!
    const dstLayout = layout.find((s) => s.node.id === 'svc-190')!
    const skipCurve = computeCanvasEdgeCurve(srcLayout, dstLayout, 0.35)
    assert.equal(skipCurve.kind, 'cubic')
    if (skipCurve.kind === 'cubic') {
      const linearMidY = (skipCurve.y1 + skipCurve.y2) / 2
      const avgCtrlY = (skipCurve.cy1 + skipCurve.cy2) / 2
      assert.ok(Math.abs(avgCtrlY - linearMidY) >= 25, 'skip edge must curve away from intermediate nodes')
    }

    // Even at scale = 0.25 (< 0.45), LOD must keep critical/warning/selected/hub labels instead of blank dots
    const degrees = computeNodeDegrees(part.connectedNodes, part.edges)
    const lod = selectLodLabels(layout, degrees, {
      selectedNodeId: 'svc-100',
      viewport: { x: 40, y: 280, scale: 0.25 },
    })
    assert.equal(lod.has('svc-100'), true, 'selected node label must always show')
    assert.equal(lod.has('svc-15'), true, 'critical node label must show at low zoom')
    assert.ok(lod.size >= 15, `expected >= 15 LOD labels at low zoom for 220 nodes, got ${lod.size}`)

    // Viewport culling filters off-screen nodes and edges
    const zoomedBounds = computeWorldViewportBounds(800, 500, { x: 400, y: 250, scale: 1.5 }, 50)
    const visibleCount = layout.filter((n) => isNodeInViewport(n, zoomedBounds)).length
    assert.ok(visibleCount < layout.length, 'zoomed viewport culling must skip off-screen nodes')
    assert.equal(isEdgeBoundsInViewport(skipCurve, computeWorldViewportBounds(800, 500, { x: -50000, y: -50000, scale: 1 }, 0)), false)

    // flyTo centers target node at zoomed scale
    const flyVp = computeFlyToViewport(dstLayout, 1000, 600, 0.28)
    assert.ok(flyVp.scale >= 0.85)
    const screenX = dstLayout.x * flyVp.scale + flyVp.x
    const screenY = dstLayout.y * flyVp.scale + flyVp.y
    assert.ok(Math.abs(screenX - 500) < 0.01)
    assert.ok(Math.abs(screenY - 300) < 0.01)
  })

  it('filters backend is_infra_noise edges when hideInfraNoise is enabled', () => {
    const nodes: CorootMapNode[] = [
      mkNode('api', { category: 'application' }),
      mkNode('db', { category: 'application', tierHint: 'datastore' }),
      mkNode('prom', { category: 'monitoring', namespace: 'monitoring', tierHint: 'infra' }),
    ]
    const edges: CorootMapEdge[] = [
      { id: 'e-biz', source: 'api', target: 'db', status: 'ok', weight: 1, rps: 10 },
      { id: 'e-noise', source: 'api', target: 'db', status: 'ok', weight: 1, rps: 1, is_infra_noise: true },
      { id: 'e-mon', source: 'prom', target: 'api', status: 'ok', weight: 1, rps: 1, is_infra_noise: true },
    ]
    const filtered = buildFilteredServiceMapGraph(nodes, edges, {
      scope: 'all',
      namespaceFilter: '',
      onlyIssues: false,
      hideExternal: false,
      hideInfraNoise: true,
      hideIsolated: false,
      minRps: 0,
      errorOnlyPaths: false,
      search: '',
    })
    assert.deepEqual(filtered.nodes.map((n) => n.id), ['api', 'db'])
    assert.deepEqual(filtered.edges.map((e) => e.id), ['e-biz'])
  })
})
