import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { NodeDetail, NodeMetric } from '../src/api/types.ts'
import { canAccess, isReadOnlyPermission } from '../src/lib/rbac.ts'
import type { AuthMeResponse } from '../src/lib/rbac.ts'
import {
  buildNodeAiDiagnoseUrl,
  buildNodeKubectlCordonCmd,
  buildNodeKubectlDescribeCmd,
  buildNodeKubectlDrainCmd,
  buildNodeMenuDescriptor,
  extractNodeInternalIp,
  isNodeRetired,
  matchNodeEvent,
  resolveNodeTabParam,
} from '../src/views/nodes/nodeActionsModel.ts'

function makeNode(overrides?: Partial<NodeDetail>): NodeDetail {
  return {
    metadata: {
      name: 'worker1',
      labels: { 'kubernetes.io/hostname': 'worker1' },
      ...overrides?.metadata,
    },
    spec: {
      unschedulable: false,
      taints: [],
      ...overrides?.spec,
    },
    status: {
      capacity: { pods: '110', cpu: '16', memory: '48Gi' },
      conditions: [{ type: 'Ready', status: 'True' }],
      addresses: [{ type: 'InternalIP', address: '10.1.8.154' }],
      ...overrides?.status,
    },
  }
}

const SAMPLE_METRIC: NodeMetric = {
  name: 'worker1',
  cpuUsageMilli: 4000,
  cpuCapMilli: 16000,
  cpuPercent: 25,
  memUsageBytes: 30 * 1024 ** 3,
  memCapBytes: 48 * 1024 ** 3,
  memPercent: 65,
}

describe('nodeActionsModel', () => {
  it('summarizes Ready, Isolated, Retired, and NotReady node headers and conditional copy-ip', () => {
    const readyDesc = buildNodeMenuDescriptor(makeNode(), {
      cluster: 'prod-cluster',
      metric: SAMPLE_METRIC,
      podCount: 6,
    })
    assert.equal(readyDesc.header.name, 'worker1')
    assert.equal(readyDesc.header.statusLabel, 'Ready')
    assert.equal(readyDesc.header.statusColor, 'success')
    assert.equal(readyDesc.header.dotKind, 'ready')
    assert.equal(readyDesc.header.metricLabel, 'Pods')
    assert.equal(readyDesc.header.metricValue, '6/110')
    assert.equal(readyDesc.header.metricWarn, false)
    assert.equal(readyDesc.header.secondaryText, '10.1.8.154')
    assert.equal(readyDesc.header.secondaryTitle, '10.1.8.154 · worker')
    assert.ok(readyDesc.items.some((it) => it.key === 'copy-ip' && it.copyValue === '10.1.8.154'))

    const highPodWarn = buildNodeMenuDescriptor(makeNode(), {
      cluster: 'prod-cluster',
      podCount: 95,
    })
    assert.equal(highPodWarn.header.metricWarn, true)

    const cordonedNoPodCount = buildNodeMenuDescriptor(
      makeNode({
        metadata: { name: 'master3', labels: { 'node-role.kubernetes.io/control-plane': '' } },
        spec: { unschedulable: true, taints: [{ key: 'node-role.kubernetes.io/control-plane', effect: 'NoSchedule' }] },
        status: {
          capacity: { pods: '110' },
          conditions: [{ type: 'Ready', status: 'True' }],
          addresses: [],
        },
      }),
      { cluster: 'prod-cluster', busy: true },
    )
    assert.equal(cordonedNoPodCount.header.statusLabel, '已隔离')
    assert.equal(cordonedNoPodCount.header.statusColor, 'default')
    assert.equal(cordonedNoPodCount.header.dotKind, 'muted')
    assert.equal(cordonedNoPodCount.header.metricLabel, '角色')
    assert.equal(cordonedNoPodCount.header.metricValue, 'control-plane')
    assert.equal(cordonedNoPodCount.header.secondaryText, 'control-plane')
    assert.equal(extractNodeInternalIp(makeNode({ status: { addresses: [] } })), '')
    assert.ok(!cordonedNoPodCount.items.some((it) => it.key === 'copy-ip'))
    assert.equal(cordonedNoPodCount.items.find((it) => it.key === 'cordon')?.label, '恢复调度')
    assert.equal(cordonedNoPodCount.items.find((it) => it.key === 'cordon')?.disabled, true)
    assert.equal(cordonedNoPodCount.items.find((it) => it.key === 'drain')?.disabled, true)
    assert.equal(cordonedNoPodCount.items.find((it) => it.key === 'retire')?.disabled, true)
    assert.equal(cordonedNoPodCount.items.find((it) => it.key === 'copy-cordon')?.label, '复制 kubectl uncordon')

    const retiredNode = makeNode({
      spec: { unschedulable: true, taints: [{ key: 'kubea.io/retired', value: 'true', effect: 'NoSchedule' }] },
    })
    assert.equal(isNodeRetired(retiredNode), true)
    const retiredDesc = buildNodeMenuDescriptor(retiredNode, { cluster: 'prod-cluster' })
    assert.equal(retiredDesc.header.statusLabel, '退役中')
    assert.equal(retiredDesc.header.statusColor, 'warning')
    assert.equal(retiredDesc.header.dotKind, 'warning')
    assert.equal(retiredDesc.items.find((it) => it.key === 'retire')?.label, '节点退役（退役中）')

    const notReadyDesc = buildNodeMenuDescriptor(
      makeNode({ status: { conditions: [{ type: 'Ready', status: 'False' }] } }),
      { cluster: 'prod-cluster', podCount: 1 },
    )
    assert.equal(notReadyDesc.header.statusLabel, 'NotReady')
    assert.equal(notReadyDesc.header.statusColor, 'error')
    assert.equal(notReadyDesc.header.dotKind, 'error')
    assert.equal(notReadyDesc.header.metricWarn, true)
  })

  it('builds deep-link URLs, AI prompt with metrics, and kubectl commands', () => {
    const node = makeNode()
    const desc = buildNodeMenuDescriptor(node, {
      cluster: 'prod-cluster',
      metric: SAMPLE_METRIC,
      podCount: 6,
    })
    const byKey = new Map(desc.items.map((it) => [it.key, it]))

    assert.equal(byKey.get('detail')?.url, '/nodes/worker1')
    assert.equal(byKey.get('pods')?.url, '/nodes/worker1?tab=pods')
    assert.equal(byKey.get('grafana')?.url, '/grafana?scene=node&hint_node=worker1&hint_ip=10.1.8.154')
    assert.equal(byKey.get('copy-name')?.copyValue, 'worker1')
    assert.equal(byKey.get('copy-describe')?.copyValue, 'kubectl describe node worker1')
    assert.equal(byKey.get('copy-cordon')?.copyValue, 'kubectl cordon worker1')
    assert.equal(byKey.get('copy-drain')?.copyValue, 'kubectl drain worker1 --ignore-daemonsets --delete-emptydir-data')

    const aiUrl = buildNodeAiDiagnoseUrl(node, { cluster: 'prod-cluster', metric: SAMPLE_METRIC, podCount: 6 })
    assert.ok(aiUrl.startsWith('/ai-assistant?new=1&prompt='))
    const prompt = new URL(aiUrl, 'http://local').searchParams.get('prompt') ?? ''
    assert.ok(prompt.includes('prod-cluster'))
    assert.ok(prompt.includes('worker1'))
    assert.ok(prompt.includes('10.1.8.154'))
    assert.ok(prompt.includes('CPU 25%'))
    assert.ok(prompt.includes('内存 65%'))
    assert.ok(prompt.includes('Pod 6/110'))

    assert.equal(buildNodeKubectlDescribeCmd('n-1'), 'kubectl describe node n-1')
    assert.equal(buildNodeKubectlCordonCmd('n-1', false), 'kubectl cordon n-1')
    assert.equal(buildNodeKubectlCordonCmd('n-1', true), 'kubectl uncordon n-1')
    assert.equal(buildNodeKubectlDrainCmd('n-1'), 'kubectl drain n-1 --ignore-daemonsets --delete-emptydir-data')
  })

  it('matchNodeEvent matches exact Node object names and rejects prefix or non-Node collisions', () => {
    assert.equal(matchNodeEvent({ object: 'Node/worker1' }, 'worker1'), true)
    assert.equal(matchNodeEvent({ object: 'node/worker1' }, 'worker1'), true)
    assert.equal(matchNodeEvent({ object: 'worker1' }, 'worker1'), true)
    assert.equal(matchNodeEvent({ object: 'Node/worker12' }, 'worker1'), false)
    assert.equal(matchNodeEvent({ object: 'Pod/worker1' }, 'worker1'), false)
    assert.equal(matchNodeEvent({ object: 'Node/worker1' }, ''), false)
  })

  it('resolveNodeTabParam validates allowed tabs and falls back to overview', () => {
    for (const tab of ['overview', 'labels', 'pods', 'events', 'yaml'] as const) {
      assert.equal(resolveNodeTabParam(tab), tab)
    }
    assert.equal(resolveNodeTabParam(null), 'overview')
    assert.equal(resolveNodeTabParam('unknown'), 'overview')
  })

  it('enforces RBAC cluster/namespace boundaries and readonly fallback compatibility', () => {
    const clusterViewer: AuthMeResponse = {
      user: { id: 'u1', username: 'viewer', display_name: 'Viewer', status: 'active' },
      is_super_admin: false,
      platform_permissions: [],
      cluster_grants: {
        'prod-cluster': {
          cluster_permissions: ['cluster.node.read', 'monitor.observability.read'],
          all_namespaces: false,
          all_namespace_permissions: [],
          namespace_permissions: {
            default: ['event.read'],
          },
        },
      },
      roles: [],
      breakglass: false,
    }

    const nodeOperatorNoEvents: AuthMeResponse = {
      user: { id: 'u2', username: 'nodeop', display_name: 'NodeOp', status: 'active' },
      is_super_admin: false,
      platform_permissions: [],
      cluster_grants: {
        'prod-cluster': {
          cluster_permissions: ['cluster.node.read', 'cluster.node.write'],
          all_namespaces: false,
          all_namespace_permissions: [],
          namespace_permissions: {},
        },
      },
      roles: [],
      breakglass: false,
    }

    const desc = buildNodeMenuDescriptor(makeNode(), { cluster: 'prod-cluster' })

    const viewerKeys = desc.items
      .filter((it) => canAccess(clusterViewer, it.perm, { cluster: 'prod-cluster', namespace: '', scopeLevel: it.scopeLevel }))
      .map((it) => it.key)
    assert.deepEqual(viewerKeys, [
      'detail',
      'pods',
      'events',
      'grafana',
      'yaml',
      'copy-name',
      'copy-ip',
      'copy-describe',
      'copy-cordon',
      'copy-drain',
    ])

    const opKeys = desc.items
      .filter((it) => canAccess(nodeOperatorNoEvents, it.perm, { cluster: 'prod-cluster', namespace: '', scopeLevel: it.scopeLevel }))
      .map((it) => it.key)
    assert.ok(opKeys.includes('cordon'))
    assert.ok(opKeys.includes('labels'))
    assert.ok(opKeys.includes('taints'))
    assert.ok(opKeys.includes('drain'))
    assert.ok(opKeys.includes('retire'))
    assert.ok(!opKeys.includes('events'))
    assert.ok(!opKeys.includes('grafana'))
    assert.ok(!opKeys.includes('ai-diagnose'))

    const otherClusterKeys = desc.items.filter((it) =>
      canAccess(clusterViewer, it.perm, { cluster: 'c1', namespace: '', scopeLevel: it.scopeLevel }),
    )
    assert.equal(otherClusterKeys.length, 0)

    for (const ro of ['cluster.node.read', 'monitor.observability.read', 'event.read', 'agent.chat']) {
      assert.equal(isReadOnlyPermission(ro), true)
    }
    for (const rw of ['cluster.node.write']) {
      assert.equal(isReadOnlyPermission(rw), false)
    }

    // Platform-scoped agent.chat must also unlock ai-diagnose on Node menu
    const platformViewerWithChat: AuthMeResponse = {
      user: { id: 'u3', username: 'pv', display_name: 'Platform Viewer', status: 'active' },
      is_super_admin: false,
      platform_permissions: ['agent.chat'],
      cluster_grants: {},
      roles: [],
      breakglass: false,
    }
    const aiNodeSpec = desc.items.find((it) => it.key === 'ai-diagnose')!
    assert.equal(aiNodeSpec.scopeLevel, undefined)
    assert.equal(canAccess(platformViewerWithChat, aiNodeSpec.perm, { cluster: 'prod-cluster', scopeLevel: aiNodeSpec.scopeLevel }), true)
  })
})
