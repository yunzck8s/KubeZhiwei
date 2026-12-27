import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { Pod } from '../src/api/types.ts'
import { canAccess, isReadOnlyPermission } from '../src/lib/rbac.ts'
import type { AuthMeResponse } from '../src/lib/rbac.ts'
import {
  buildPodAiDiagnoseUrl,
  buildPodHistoryLogsUrl,
  buildPodKubectlLogsCmd,
  buildPodMenuDescriptor,
  doesDeleteTargetMatchRightPane,
  getPodExecDisabledReason,
  normalizeResourceForYaml,
  resolveDefaultExecContainer,
  resolveDefaultLogContainer,
} from '../src/views/workloads/podActionsModel.ts'

function makePod(overrides?: Partial<Pod>): Pod {
  return {
    metadata: {
      name: 'orders-api-7f8d9b-abcde',
      namespace: 'prod',
      labels: { app: 'orders-api', 'pod-template-hash': '7f8d9b' },
      ownerReferences: [{ kind: 'ReplicaSet', name: 'orders-api-7f8d9b', controller: true }],
      ...overrides?.metadata,
    },
    spec: {
      nodeName: 'node-worker-01',
      containers: [{ name: 'app', image: 'registry/orders:v1' }],
      ...overrides?.spec,
    },
    status: {
      phase: 'Running',
      podIP: '10.244.1.18',
      containerStatuses: [{ name: 'app', ready: true, restartCount: 0, state: { running: { startedAt: '2026-12-07T00:00:00Z' } } }],
      ...overrides?.status,
    },
  }
}

describe('podActionsModel', () => {
  it('doesDeleteTargetMatchRightPane matches targeted pod drawers and ignores others', () => {
    assert.equal(
      doesDeleteTargetMatchRightPane(
        { kind: 'logs', name: 'p1', namespace: 'ns1', containers: [] },
        'pod',
        'p1',
        'ns1',
      ),
      true,
    )
    assert.equal(
      doesDeleteTargetMatchRightPane(
        { kind: 'terminal', name: 'p1', namespace: 'ns1', containers: [] },
        'pod',
        'p1',
        'ns1',
      ),
      true,
    )
    assert.equal(
      doesDeleteTargetMatchRightPane(
        { kind: 'yaml', resourceKind: 'pod', name: 'p1', namespace: 'ns1', raw: {} },
        'pod',
        'p1',
        'ns1',
      ),
      true,
    )
    assert.equal(
      doesDeleteTargetMatchRightPane(
        { kind: 'logs', name: 'p2', namespace: 'ns1', containers: [] },
        'pod',
        'p1',
        'ns1',
      ),
      false,
    )
    assert.equal(
      doesDeleteTargetMatchRightPane(null, 'pod', 'p1', 'ns1'),
      false,
    )
    assert.equal(
      doesDeleteTargetMatchRightPane({ kind: 'events', resourceKind: 'deployment', name: 'web', namespace: 'prod' }, 'deployment', 'web', 'prod'),
      true,
    )
    assert.equal(
      doesDeleteTargetMatchRightPane({ kind: 'events', resourceKind: 'deployment', name: 'web', namespace: 'prod' }, 'pod', 'web', 'prod'),
      false,
    )
    assert.equal(
      doesDeleteTargetMatchRightPane({ kind: 'yaml', resourceKind: 'job', name: 'j1', namespace: 'batch', raw: {} }, 'job', 'j1', 'batch'),
      true,
    )
    assert.equal(
      doesDeleteTargetMatchRightPane({ kind: 'yaml', resourceKind: 'cronjob', name: 'cj1', namespace: 'batch', raw: {} }, 'cronjob', 'cj1', 'batch'),
      true,
    )
    assert.equal(
      doesDeleteTargetMatchRightPane({ kind: 'events', resourceKind: 'statefulset', name: 'db', namespace: 'prod' }, 'statefulset', 'db', 'prod'),
      true,
    )
  })

  it('resolveDefaultLogContainer validates containerSel and prioritizes failing/running init container', () => {
    const initFailingPod = makePod({
      spec: {
        initContainers: [{ name: 'init-db', image: 'busybox' }],
        containers: [{ name: 'app', image: 'app:v1' }],
      },
      status: {
        phase: 'Pending',
        initContainerStatuses: [
          { name: 'init-db', ready: false, restartCount: 3, state: { waiting: { reason: 'CrashLoopBackOff' } } },
        ],
        containerStatuses: [],
      },
    })
    const opts = [
      { value: 'app', label: 'app' },
      { value: 'init-db', label: '[Init] init-db' },
    ]
    // Stale containerSel from previous pod is rejected in favor of failing init container
    assert.equal(resolveDefaultLogContainer(initFailingPod, opts, 'stale-container'), 'init-db')
    // Explicit valid containerSel wins
    assert.equal(resolveDefaultLogContainer(initFailingPod, opts, 'app'), 'app')

    // Native sidecar that is already started should not preempt app container
    const sidecarPod = makePod({
      spec: {
        initContainers: [{ name: 'envoy', image: 'envoy:v1', restartPolicy: 'Always' }],
        containers: [{ name: 'app', image: 'app:v1' }],
      },
      status: {
        phase: 'Running',
        initContainerStatuses: [
          { name: 'envoy', ready: true, started: true, restartCount: 0, state: { running: {} } },
        ],
      },
    })
    const sidecarOpts = [
      { value: 'app', label: 'app' },
      { value: 'envoy', label: '[Sidecar] envoy' },
    ]
    assert.equal(resolveDefaultLogContainer(sidecarPod, sidecarOpts, ''), 'app')
    assert.equal(resolveDefaultExecContainer(sidecarOpts, 'nonexistent'), 'app')
    assert.equal(resolveDefaultExecContainer(sidecarOpts, 'envoy'), 'envoy')
  })

  it('getPodExecDisabledReason disables non-Running or waiting/terminating pods with reason', () => {
    assert.equal(getPodExecDisabledReason(makePod()), null)

    const initReason = getPodExecDisabledReason(
      makePod({
        status: {
          phase: 'Pending',
          initContainerStatuses: [{ name: 'init', state: { waiting: { reason: 'CrashLoopBackOff' } } }],
        },
      }),
    )
    assert.ok(initReason && initReason.includes('Init:CrashLoopBackOff'))

    const terminatingReason = getPodExecDisabledReason(
      makePod({
        metadata: { name: 'p', namespace: 'prod', deletionTimestamp: '2026-12-07T01:00:00Z' },
      }),
    )
    assert.ok(terminatingReason && terminatingReason.includes('Terminating'))

    const crashRunningPhaseReason = getPodExecDisabledReason(
      makePod({
        status: {
          phase: 'Running',
          containerStatuses: [{ name: 'app', ready: false, state: { waiting: { reason: 'CrashLoopBackOff' } } }],
        },
      }),
    )
    assert.ok(crashRunningPhaseReason && crashRunningPhaseReason.includes('CrashLoopBackOff'))
  })

  it('normalizeResourceForYaml injects apiVersion v1 and kind Pod when missing', () => {
    const rawPod = { metadata: { name: 'demo', namespace: 'default' }, spec: { containers: [] } }
    const normalized = normalizeResourceForYaml(rawPod, { apiVersion: 'v1', kind: 'Pod' }) as Record<string, unknown>
    assert.equal(normalized.apiVersion, 'v1')
    assert.equal(normalized.kind, 'Pod')
    assert.deepEqual(Object.keys(normalized).slice(0, 2), ['apiVersion', 'kind'])

    const existing = normalizeResourceForYaml(
      { apiVersion: 'apps/v1', kind: 'StatefulSet', metadata: { name: 'sts' } },
      { apiVersion: 'v1', kind: 'Pod' },
    ) as Record<string, unknown>
    assert.equal(existing.apiVersion, 'apps/v1')
    assert.equal(existing.kind, 'StatefulSet')
  })

  it('builds accurate history logs URL, AI diagnose URL, and kubectl logs command', () => {
    const pod = makePod({
      spec: {
        nodeName: 'n1',
        containers: [
          { name: 'api', image: 'api:1' },
          { name: 'sidecar', image: 'sidecar:1' },
        ],
      },
    })
    assert.equal(
      buildPodHistoryLogsUrl(pod),
      '/logs?tab=k8s&namespace=prod&pod=orders-api-7f8d9b-abcde',
    )
    const aiUrl = buildPodAiDiagnoseUrl(pod, 'prod-cluster')
    assert.ok(aiUrl.startsWith('/ai-assistant?new=1&prompt='))
    assert.ok(decodeURIComponent(aiUrl).includes('orders-api-7f8d9b-abcde'))
    assert.equal(buildPodKubectlLogsCmd(pod, 'api'), 'kubectl logs -n prod orders-api-7f8d9b-abcde -c api')
  })

  it('buildPodMenuDescriptor binds exact granular RBAC perms and conditional shortcuts', () => {
    const podWithRestarts = makePod({
      status: {
        phase: 'Running',
        podIP: '10.244.1.18',
        containerStatuses: [{ name: 'app', ready: true, restartCount: 4, state: { running: {} } }],
      },
    })
    const desc = buildPodMenuDescriptor(podWithRestarts, { cluster: 'c1' })

    assert.equal(desc.deleteLabel, '删除并重建 Pod')
    assert.equal(desc.header.restarts, 4)
    assert.ok(desc.items.some((it) => it.key === 'prev-logs'))

    const permMap = new Map(desc.items.map((it) => [it.key, { perm: it.perm, scopeLevel: it.scopeLevel }]))
    assert.deepEqual(permMap.get('detail'), { perm: 'pod.read', scopeLevel: 'namespace' })
    assert.deepEqual(permMap.get('logs'), { perm: 'pod.log.read', scopeLevel: 'namespace' })
    assert.deepEqual(permMap.get('prev-logs'), { perm: 'pod.log.read', scopeLevel: 'namespace' })
    assert.deepEqual(permMap.get('history-logs'), { perm: 'log.read', scopeLevel: 'namespace' })
    assert.deepEqual(permMap.get('terminal'), { perm: 'pod.exec', scopeLevel: 'namespace' })
    assert.deepEqual(permMap.get('events'), { perm: 'event.read', scopeLevel: 'namespace' })
    assert.deepEqual(permMap.get('yaml'), { perm: ['pod.read', 'apply.yaml'], scopeLevel: 'namespace' })
    assert.deepEqual(permMap.get('ai-diagnose'), { perm: 'agent.chat', scopeLevel: undefined })
    assert.deepEqual(permMap.get('dump'), { perm: 'oom.manage', scopeLevel: 'namespace' })
    assert.deepEqual(permMap.get('owner'), { perm: 'workload.read', scopeLevel: 'namespace' })
    assert.deepEqual(permMap.get('node'), { perm: 'cluster.node.read', scopeLevel: 'cluster' })
    assert.deepEqual(permMap.get('delete'), { perm: 'pod.write', scopeLevel: 'namespace' })

    // Verify cross-NS RBAC isolation with canAccess
    const devOnlyUser: AuthMeResponse = {
      user: { id: 'u1', username: 'dev', display_name: 'Dev', status: 'active' },
      is_super_admin: false,
      platform_permissions: [],
      cluster_grants: {
        c1: {
          cluster_permissions: [],
          all_namespaces: false,
          all_namespace_permissions: [],
          namespace_permissions: {
            dev: ['pod.read', 'pod.exec', 'pod.write'],
            prod: ['pod.read'],
          },
        },
      },
      roles: [],
      breakglass: false,
    }
    assert.equal(canAccess(devOnlyUser, 'pod.read', { cluster: 'c1', namespace: 'prod', scopeLevel: 'namespace' }), true)
    assert.equal(canAccess(devOnlyUser, 'pod.exec', { cluster: 'c1', namespace: 'prod', scopeLevel: 'namespace' }), false)
    assert.equal(canAccess(devOnlyUser, 'pod.write', { cluster: 'c1', namespace: 'prod', scopeLevel: 'namespace' }), false)
    assert.equal(canAccess(devOnlyUser, 'pod.exec', { cluster: 'c1', namespace: 'dev', scopeLevel: 'namespace' }), true)

    for (const roPerm of ['pod.read', 'pod.log.read', 'event.read', 'log.read', 'workload.read', 'cluster.node.read', 'agent.chat']) {
      assert.equal(isReadOnlyPermission(roPerm), true, `expected ${roPerm} to be readonly`)
    }
    for (const rwPerm of ['pod.write', 'pod.exec', 'oom.manage', 'apply.yaml']) {
      assert.equal(isReadOnlyPermission(rwPerm), false, `expected ${rwPerm} to be blocked for readonly`)
    }

    // Namespace-scoped agent.chat must unlock ai-diagnose on Pod actions
    const nsViewerWithChat: AuthMeResponse = {
      user: { id: 'u2', username: 'nsv', display_name: 'NS Viewer', status: 'active' },
      is_super_admin: false,
      platform_permissions: [],
      cluster_grants: {
        c1: {
          cluster_permissions: [],
          all_namespaces: false,
          all_namespace_permissions: [],
          namespace_permissions: { prod: ['pod.read', 'agent.chat'] },
        },
      },
      roles: [],
      breakglass: false,
    }
    const aiSpec = desc.items.find((it) => it.key === 'ai-diagnose')!
    assert.equal(canAccess(nsViewerWithChat, aiSpec.perm, { cluster: 'c1', namespace: 'prod', scopeLevel: aiSpec.scopeLevel }), true)
  })

  it('buildPodMenuDescriptor supports hideOwner/hideDelete/hideDump and namespaceFallback for sub-tables', () => {
    const podWithoutNs = makePod({
      metadata: {
        name: 'orders-api-7f8d9b-abcde',
        namespace: undefined,
        labels: { app: 'orders-api' },
        ownerReferences: [{ kind: 'ReplicaSet', name: 'orders-api-7f8d9b', controller: true }],
      },
    })
    const desc = buildPodMenuDescriptor(podWithoutNs, {
      cluster: 'c1',
      namespaceFallback: 'prod',
      hideOwner: true,
      hideDump: true,
      hideDelete: true,
    })
    assert.equal(desc.header.namespace, 'prod')
    assert.equal(desc.historyLogsUrl, '/logs?tab=k8s&namespace=prod&pod=orders-api-7f8d9b-abcde')
    assert.equal(desc.kubectlLogsCmd, 'kubectl logs -n prod orders-api-7f8d9b-abcde')
    const keys = desc.items.map((it) => it.key)
    assert.ok(!keys.includes('owner'))
    assert.ok(!keys.includes('dump'))
    assert.ok(!keys.includes('delete'))
    assert.ok(keys.includes('node'))

    const nodeSubDesc = buildPodMenuDescriptor(podWithoutNs, {
      cluster: 'c1',
      namespaceFallback: 'prod',
      hideNode: true,
    })
    const nodeSubKeys = nodeSubDesc.items.map((it) => it.key)
    assert.ok(!nodeSubKeys.includes('node'))
    assert.ok(nodeSubKeys.includes('owner'))
  })
})
