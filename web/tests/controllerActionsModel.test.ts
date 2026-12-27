import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { CronJob, DaemonSet, Deployment, Job, StatefulSet } from '../src/api/types.ts'
import { canAccess, isReadOnlyPermission } from '../src/lib/rbac.ts'
import type { AuthMeResponse } from '../src/lib/rbac.ts'
import {
  buildControllerAiDiagnoseUrl,
  buildControllerHistoryLogsUrl,
  buildControllerKubectlDescribeCmd,
  buildControllerKubectlRestartCmd,
  buildControllerMenuDescriptor,
  buildJobKubectlLogsCmd,
  matchResourceEvent,
  shortContainerImage,
} from '../src/views/workloads/controllerActionsModel.ts'

function makeDeployment(overrides?: Partial<Deployment>): Deployment {
  return {
    metadata: { name: 'orders-api', namespace: 'prod', generation: 2, ...overrides?.metadata },
    spec: {
      replicas: 3,
      template: {
        spec: { containers: [{ name: 'app', image: 'harbor.example.com/team/orders-api:v2.4.1' }] },
      },
      ...overrides?.spec,
    },
    status: {
      observedGeneration: 2,
      replicas: 3,
      readyReplicas: 3,
      updatedReplicas: 3,
      availableReplicas: 3,
      unavailableReplicas: 0,
      ...overrides?.status,
    },
  }
}

function makeStatefulSet(overrides?: Partial<StatefulSet>): StatefulSet {
  return {
    metadata: { name: 'mysql', namespace: 'db', generation: 1, ...overrides?.metadata },
    spec: {
      replicas: 3,
      serviceName: 'mysql-headless',
      template: {
        spec: { containers: [{ name: 'mysql', image: 'registry/mysql:8.0.36' }] },
      },
      ...overrides?.spec,
    },
    status: {
      observedGeneration: 1,
      replicas: 3,
      readyReplicas: 2,
      updatedReplicas: 3,
      ...overrides?.status,
    },
  }
}

function makeDaemonSet(overrides?: Partial<DaemonSet>): DaemonSet {
  return {
    metadata: { name: 'node-exporter', namespace: 'monitoring', generation: 1, ...overrides?.metadata },
    spec: {
      template: {
        spec: { containers: [{ name: 'exporter', image: 'quay.io/prometheus/node-exporter@sha256:abcdef1234567890' }] },
      },
      ...overrides?.spec,
    },
    status: {
      observedGeneration: 1,
      desiredNumberScheduled: 4,
      currentNumberScheduled: 4,
      numberReady: 4,
      updatedNumberScheduled: 4,
      numberUnavailable: 0,
      ...overrides?.status,
    },
  }
}

function makeJob(overrides?: Partial<Job>): Job {
  return {
    metadata: {
      name: 'nightly-sync-28901234',
      namespace: 'batch',
      ownerReferences: [{ kind: 'CronJob', name: 'nightly-sync', controller: true }],
      ...overrides?.metadata,
    },
    spec: {
      completions: 1,
      template: { spec: { containers: [{ name: 'sync', image: 'registry/sync:1.0' }] } },
      ...overrides?.spec,
    },
    status: {
      active: 1,
      succeeded: 0,
      failed: 0,
      startTime: new Date(Date.now() - 45_000).toISOString(),
      ...overrides?.status,
    },
  }
}

function makeCronJob(overrides?: Partial<CronJob>): CronJob {
  return {
    metadata: { name: 'nightly-sync', namespace: 'batch', ...overrides?.metadata },
    spec: {
      schedule: '0 2 * * *',
      suspend: false,
      jobTemplate: {
        spec: {
          template: { spec: { containers: [{ name: 'sync', image: 'registry/sync:1.0' }] } },
        },
      },
      ...overrides?.spec,
    },
    status: { active: [{ name: 'nightly-sync-28901234' }], ...overrides?.status },
  }
}

describe('controllerActionsModel', () => {
  it('builds Deployment menu descriptor with URLs, copy commands, and RBAC perms', () => {
    const desc = buildControllerMenuDescriptor('deployment', makeDeployment(), {
      cluster: 'c1',
      busy: true,
    })

    assert.equal(desc.header.statusLabel, 'Active')
    assert.equal(desc.header.dotKind, 'ready')
    assert.equal(desc.header.metricLabel, '就绪')
    assert.equal(desc.header.metricValue, '3/3')
    assert.equal(desc.header.metricWarn, false)
    assert.equal(desc.header.secondaryText, 'orders-api:v2.4.1')

    const byKey = new Map(desc.items.map((it) => [it.key, it]))
    assert.equal(byKey.get('restart')?.disabled, true)
    assert.equal(byKey.get('logs')?.url, '/workloads/deployment/prod/orders-api?tab=logs')
    assert.equal(byKey.get('scaling')?.url, '/workloads/deployment/prod/orders-api?tab=scaling')
    assert.equal(byKey.get('revisions')?.url, '/workloads/deployment/prod/orders-api?tab=revisions')
    assert.equal(byKey.get('copy-describe')?.copyValue, 'kubectl describe deploy -n prod orders-api')
    assert.equal(byKey.get('copy-restart')?.copyValue, 'kubectl rollout restart deploy -n prod orders-api')

    assert.deepEqual(byKey.get('detail')?.perm, 'workload.read')
    assert.deepEqual(byKey.get('logs')?.perm, 'pod.log.read')
    assert.deepEqual(byKey.get('history-logs')?.perm, 'log.read')
    assert.deepEqual(byKey.get('events')?.perm, 'event.read')
    assert.deepEqual(byKey.get('yaml')?.perm, ['workload.read', 'workload.write'])
    assert.deepEqual(byKey.get('scale')?.perm, 'workload.write')
    assert.deepEqual(byKey.get('ai-diagnose')?.perm, 'agent.chat')
    assert.equal(byKey.get('ai-diagnose')?.scopeLevel, undefined)
    assert.equal(byKey.get('delete')?.label, '删除 Deployment')
    assert.equal(byKey.get('delete')?.danger, true)

    const scaledZero = buildControllerMenuDescriptor(
      'deployment',
      makeDeployment({ spec: { replicas: 0 }, status: { observedGeneration: 2, replicas: 0, readyReplicas: 0 } }),
      { cluster: 'c1' },
    )
    assert.equal(scaledZero.header.statusLabel, 'Scaled to 0')
    assert.equal(scaledZero.header.dotKind, 'muted')
  })

  it('builds StatefulSet and DaemonSet descriptors with storage/coverage tabs and muted/warning states', () => {
    const stsDesc = buildControllerMenuDescriptor('statefulset', makeStatefulSet(), {
      cluster: 'c1',
    })
    assert.equal(stsDesc.header.statusLabel, 'Updating')
    assert.equal(stsDesc.header.dotKind, 'warning')
    assert.equal(stsDesc.header.metricValue, '2/3')
    assert.equal(stsDesc.header.metricWarn, true)
    const stsKeys = new Map(stsDesc.items.map((it) => [it.key, it]))
    assert.equal(stsKeys.get('storage')?.url, '/workloads/statefulset/db/mysql?tab=storage')
    assert.equal(stsKeys.get('copy-restart')?.copyValue, 'kubectl rollout restart sts -n db mysql')
    assert.equal(stsKeys.get('delete')?.label, '删除 StatefulSet')

    const dsDesc = buildControllerMenuDescriptor('daemonset', makeDaemonSet(), {
      cluster: 'c1',
    })
    assert.equal(dsDesc.header.statusLabel, 'Active')
    assert.equal(dsDesc.header.dotKind, 'ready')
    assert.equal(dsDesc.header.metricLabel, '节点')
    assert.equal(dsDesc.header.secondaryText, 'node-exporter@sha256:abcdef1…')
    const dsKeys = new Map(dsDesc.items.map((it) => [it.key, it]))
    assert.equal(dsKeys.get('coverage')?.url, '/workloads/daemonset/monitoring/node-exporter?tab=coverage')
    assert.equal(dsKeys.get('copy-describe')?.copyValue, 'kubectl describe ds -n monitoring node-exporter')
    assert.equal(dsKeys.get('delete')?.label, '删除 DaemonSet')

    const emptyDs = buildControllerMenuDescriptor(
      'daemonset',
      makeDaemonSet({ status: { observedGeneration: 1, desiredNumberScheduled: 0, currentNumberScheduled: 0, numberReady: 0 } }),
      { cluster: 'c1' },
    )
    assert.equal(emptyDs.header.dotKind, 'muted')
  })

  it('builds Job and CronJob descriptors with conditional owner, suspend toggle, apply.yaml perm, and missing image guard', () => {
    const jobDesc = buildControllerMenuDescriptor('job', makeJob(), {
      cluster: 'c1',
    })
    assert.equal(jobDesc.header.statusLabel, 'Running')
    assert.equal(jobDesc.header.statusColor, 'info')
    assert.equal(jobDesc.header.dotKind, 'running')
    assert.equal(jobDesc.header.metricLabel, '完成')
    assert.equal(jobDesc.header.metricValue, '0/1')
    assert.equal(jobDesc.ownerCronJob, 'nightly-sync')
    const jobKeys = new Map(jobDesc.items.map((it) => [it.key, it]))
    assert.ok(jobKeys.has('owner-cronjob'))
    assert.deepEqual(jobKeys.get('yaml')?.perm, ['workload.read', 'apply.yaml'])
    assert.equal(jobKeys.get('copy-kubectl-logs')?.copyValue, 'kubectl logs -n batch nightly-sync-28901234'.replace('nightly-sync-28901234', 'job/nightly-sync-28901234'))
    assert.equal(jobKeys.get('trigger')?.label, '立即重跑')

    const failedStandaloneJob = buildControllerMenuDescriptor(
      'job',
      makeJob({
        metadata: { name: 'adhoc', namespace: 'batch', ownerReferences: [] },
        spec: { completions: 1, template: { spec: { containers: [] } } },
        status: { active: 0, succeeded: 0, failed: 1 },
      }),
      { cluster: 'c1' },
    )
    assert.equal(failedStandaloneJob.header.dotKind, 'error')
    assert.ok(!failedStandaloneJob.items.some((it) => it.key === 'owner-cronjob'))
    assert.ok(!failedStandaloneJob.items.some((it) => it.key === 'copy-image'))

    const cjActive = buildControllerMenuDescriptor('cronjob', makeCronJob(), { cluster: 'c1' })
    assert.equal(cjActive.header.statusLabel, '活跃')
    assert.equal(cjActive.header.dotKind, 'ready')
    assert.equal(cjActive.header.metricValue, '1')
    assert.equal(cjActive.header.secondaryText, '0 2 * * *')
    assert.equal(cjActive.items.find((it) => it.key === 'suspend')?.label, '暂停调度')
    assert.equal(cjActive.items.find((it) => it.key === 'copy-schedule')?.copyValue, '0 2 * * *')
    assert.deepEqual(cjActive.items.find((it) => it.key === 'yaml')?.perm, ['workload.read', 'apply.yaml'])

    const cjSuspended = buildControllerMenuDescriptor(
      'cronjob',
      makeCronJob({ spec: { schedule: '0 2 * * *', suspend: true } }),
      { cluster: 'c1' },
    )
    assert.equal(cjSuspended.header.statusLabel, '已暂停')
    assert.equal(cjSuspended.header.dotKind, 'warning')
    assert.equal(cjSuspended.items.find((it) => it.key === 'suspend')?.label, '恢复调度')
  })

  it('enforces RBAC readonly & cross-namespace boundaries on controller menus', () => {
    const devReader: AuthMeResponse = {
      user: { id: 'u2', username: 'reader', display_name: 'Reader', status: 'active' },
      is_super_admin: false,
      platform_permissions: [],
      cluster_grants: {
        c1: {
          cluster_permissions: [],
          all_namespaces: false,
          all_namespace_permissions: [],
          namespace_permissions: {
            prod: ['workload.read', 'event.read', 'log.read'],
          },
        },
      },
      roles: [],
      breakglass: false,
    }
    const desc = buildControllerMenuDescriptor('deployment', makeDeployment(), {
      cluster: 'c1',
    })
    const visibleProd = desc.items.filter((it) =>
      canAccess(devReader, it.perm, { cluster: 'c1', namespace: 'prod', scopeLevel: it.scopeLevel }),
    )
    const keys = visibleProd.map((it) => it.key)
    assert.ok(keys.includes('detail'))
    assert.ok(keys.includes('yaml')) // workload.read allows read-only YAML inspect
    assert.ok(keys.includes('events'))
    assert.ok(!keys.includes('logs')) // lacks pod.log.read
    assert.ok(!keys.includes('scale')) // lacks workload.write
    assert.ok(!keys.includes('delete'))
    assert.ok(!keys.includes('ai-diagnose')) // lacks agent.chat

    for (const ro of ['workload.read', 'pod.log.read', 'log.read', 'event.read', 'agent.chat']) {
      assert.equal(isReadOnlyPermission(ro), true)
    }
    for (const rw of ['workload.write', 'apply.yaml']) {
      assert.equal(isReadOnlyPermission(rw), false)
    }

    // Namespace-scoped agent.chat unlocks ai-diagnose on controller menu
    const nsChatReader: AuthMeResponse = {
      ...devReader,
      cluster_grants: {
        c1: {
          cluster_permissions: [],
          all_namespaces: false,
          all_namespace_permissions: [],
          namespace_permissions: { prod: ['workload.read', 'agent.chat'] },
        },
      },
    }
    const aiSpec = desc.items.find((it) => it.key === 'ai-diagnose')!
    assert.equal(canAccess(nsChatReader, aiSpec.perm, { cluster: 'c1', namespace: 'prod', scopeLevel: aiSpec.scopeLevel }), true)
  })

  it('matchResourceEvent matches own and child objects while blocking prefix collisions', () => {
    assert.equal(matchResourceEvent({ object: 'Deployment/api' }, 'deployment', 'api'), true)
    assert.equal(matchResourceEvent({ object: 'ReplicaSet/api-7f8d9b' }, 'deployment', 'api'), true)
    assert.equal(matchResourceEvent({ object: 'Pod/api-7f8d9b-abc12' }, 'deployment', 'api'), true)
    assert.equal(matchResourceEvent({ object: 'Pod/api-gateway-7f8d9b-abc12' }, 'deployment', 'api'), false)
    assert.equal(matchResourceEvent({ object: 'Pod/api.v1-7f8d9b-abc12' }, 'deployment', 'api.v1'), true)

    assert.equal(matchResourceEvent({ object: 'Pod/mysql-0' }, 'statefulset', 'mysql'), true)
    assert.equal(matchResourceEvent({ object: 'Pod/mysql-ro-0' }, 'statefulset', 'mysql'), false)

    assert.equal(matchResourceEvent({ object: 'Pod/fluent-bit-9xk2p' }, 'daemonset', 'fluent-bit'), true)
    assert.equal(matchResourceEvent({ object: 'Pod/fluent-bit-v2-9xk2p' }, 'daemonset', 'fluent-bit'), false)

    assert.equal(matchResourceEvent({ object: 'Job/nightly-sync-28901234' }, 'cronjob', 'nightly-sync'), true)
    assert.equal(matchResourceEvent({ object: 'Job/nightly-sync-manual-abc12' }, 'cronjob', 'nightly-sync'), true)
    assert.equal(matchResourceEvent({ object: 'Job/nightly-sync-v2-28901234' }, 'cronjob', 'nightly-sync'), false)
  })

  it('builds controller history logs URL, AI diagnose URL, and kubectl helpers cleanly', () => {
    const dep = makeDeployment({
      spec: {
        replicas: 2,
        template: {
          metadata: { labels: { app: 'orders-svc' } },
          spec: { containers: [{ name: 'app', image: 'reg/orders:v1' }] },
        } as NonNullable<Deployment['spec']>['template'],
      },
    })
    assert.equal(buildControllerHistoryLogsUrl('deployment', dep), '/logs?tab=k8s&namespace=prod&app=orders-svc')
    const aiUrl = buildControllerAiDiagnoseUrl('deployment', dep, 'c1')
    assert.ok(aiUrl.startsWith('/ai-assistant?new=1&prompt='))
    const prompt = new URL(aiUrl, 'http://local').searchParams.get('prompt') ?? ''
    assert.ok(prompt.includes('Deployment orders-api'))
    assert.ok(prompt.includes('reg/orders:v1'))
    assert.equal(shortContainerImage('harbor.io/ns/img:v1'), 'img:v1')
    assert.equal(buildControllerKubectlDescribeCmd('cronjob', 'batch', 'cj'), 'kubectl describe cronjob -n batch cj')
    assert.equal(buildControllerKubectlRestartCmd('statefulset', 'db', 'pg'), 'kubectl rollout restart sts -n db pg')
    assert.equal(buildJobKubectlLogsCmd('batch', 'j1'), 'kubectl logs -n batch job/j1')
  })
})
