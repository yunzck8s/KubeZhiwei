import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { CorootMapEdge, CorootMapNode } from '../src/api/coroot.ts'
import {
  buildCanvas2DLayout,
  hitTestCanvasNode,
  mergeManualPositions,
} from '../src/views/apm/serviceMapCanvasLayout.ts'

function mkNode(id: string, partial: Partial<CorootMapNode> = {}): CorootMapNode {
  return {
    id,
    name: partial.name ?? id,
    namespace: partial.namespace ?? 'prod',
    kind: partial.kind ?? 'Deployment',
    cluster: 'TST-1',
    category: partial.category ?? 'application',
    status: partial.status ?? 'ok',
    icon: partial.icon ?? 'service',
    external: partial.external ?? false,
    custom: false,
    tierHint: partial.tierHint ?? 'application',
    labels: {},
    indicators: [],
    ...partial,
  }
}

describe('serviceMapCanvasLayout sub-column wrapping, capsule AABB & manual positions', () => {
  it('wraps a 35-node column into 4 sub-columns and guarantees zero capsule overlap', () => {
    const gw = mkNode('api-gateway', { tierHint: 'ingress' })
    const fanoutNodes: CorootMapNode[] = [gw]
    const edges: CorootMapEdge[] = []

    for (let i = 0; i < 35; i++) {
      const id = `biz-service-${String(i).padStart(2, '0')}`
      fanoutNodes.push(mkNode(id))
      edges.push({
        id: `gw->${id}`,
        source: 'api-gateway',
        target: id,
        status: 'ok',
        weight: 5,
      })
    }
    const db = mkNode('redis-master', { tierHint: 'datastore', icon: 'redis' })
    fanoutNodes.push(db)
    edges.push({
      id: 'svc0->redis',
      source: 'biz-service-00',
      target: 'redis-master',
      status: 'ok',
      weight: 10,
    })

    const laidOut = buildCanvas2DLayout(fanoutNodes, edges)
    assert.equal(laidOut.length, 37)

    const bizLaidOut = laidOut.filter((item) => item.node.id.startsWith('biz-service-'))
    const uniqueSubColXs = new Set(bizLaidOut.map((item) => Math.round(item.x)))
    assert.equal(uniqueSubColXs.size, 4, '35 nodes in one layer must wrap into 4 sub-columns')

    // Downstream layer must stay strictly to the right of all 4 sub-columns
    const maxBizX = Math.max(...bizLaidOut.map((item) => item.x))
    const redisItem = laidOut.find((item) => item.node.id === 'redis-master')!
    assert.ok(redisItem.x >= maxBizX + 220, 'Downstream layer must clear all wrapped sub-columns')

    // Strict Capsule AABB non-overlap invariant across all pairs
    for (let i = 0; i < laidOut.length; i++) {
      for (let j = i + 1; j < laidOut.length; j++) {
        const dx = Math.abs(laidOut[j].x - laidOut[i].x)
        const dy = Math.abs(laidOut[j].y - laidOut[i].y)
        assert.ok(
          dx >= 215 || dy >= 72,
          `Capsule overlap between ${laidOut[i].node.id} and ${laidOut[j].node.id}: dx=${dx}, dy=${dy}`,
        )
      }
    }
  })

  it('merges persisted manual coordinates and supports hit-testing both circle and label capsule', () => {
    const nodes = [
      mkNode('svc-alpha', { name: 'demo-gateway-service' }),
      mkNode('svc-beta', { name: 'redis-6379' }),
    ]
    const edges: CorootMapEdge[] = [
      { id: 'e1', source: 'svc-alpha', target: 'svc-beta', status: 'ok', weight: 1 },
    ]
    const auto = buildCanvas2DLayout(nodes, edges)
    const merged = mergeManualPositions(auto, {
      'svc-beta': { x: 888, y: -120 },
    })

    const beta = merged.find((item) => item.node.id === 'svc-beta')!
    assert.equal(beta.x, 888)
    assert.equal(beta.y, -120)

    // Hit-test directly on node circle center
    const hitCircle = hitTestCanvasNode(merged, 888, -120, 1, true, '')
    assert.equal(hitCircle?.id, 'svc-beta')

    // Hit-test on right-side text label capsule (x + radius + 35, y)
    const hitLabel = hitTestCanvasNode(merged, 888 + beta.radius + 35, -120, 1, true, '')
    assert.equal(hitLabel?.id, 'svc-beta')

    // Hit-test far right end (> 200px) of a long K8s service name label
    const alpha = merged.find((item) => item.node.id === 'svc-alpha')!
    const longNodes = [
      {
        ...alpha,
        node: mkNode('svc-long', { name: 'vlc-victoria-logs-cluster-vlselect-headless' }),
      },
    ]
    const hitLongTail = hitTestCanvasNode(longNodes, alpha.x + alpha.radius + 240, alpha.y, 1, true, '')
    assert.equal(hitLongTail?.id, 'svc-long')

    // Hit-test empty space returns null
    const hitEmpty = hitTestCanvasNode(merged, 888, -220, 1, true, '')
    assert.equal(hitEmpty, null)
  })
})
