import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import * as yaml from 'js-yaml'
import { buildYaml, initForm } from '../src/views/workload-config/model.ts'
import { syncPortsOnEnableHostNetwork, togglePortHostPort } from '../src/lib/workloadPorts.ts'
import {
  diagnoseUnscheduledNode,
  matchPodToWorkload,
  parseK8sCpuCores,
  parseK8sMemMiB,
} from '../src/views/workload-detail/workloadDetailModel.ts'
import type { WL } from '../src/views/workload-detail/workloadDetailModel.ts'
import type { NodeDetail, Pod } from '../src/api/types.ts'

describe('WorkloadConfig model: initForm & buildYaml round-trip invariants', () => {
  it('preserves untouched advanced K8s fields, keeps app containers before initContainers, and enforces selector.matchLabels', () => {
    const rawDeployment = {
      apiVersion: 'apps/v1',
      kind: 'Deployment',
      metadata: {
        name: 'order-svc',
        namespace: 'prod',
        labels: { app: 'order-svc', tier: 'backend' },
      },
      spec: {
        replicas: 3,
        selector: {
          matchLabels: { app: 'order-svc' },
        },
        strategy: {
          type: 'RollingUpdate',
          rollingUpdate: { maxSurge: '25%', maxUnavailable: 0 },
        },
        template: {
          metadata: {
            labels: { app: 'order-svc', version: 'v1' },
          },
          spec: {
            securityContext: { runAsNonRoot: true, fsGroup: 2000 },
            affinity: {
              podAntiAffinity: {
                preferredDuringSchedulingIgnoredDuringExecution: [
                  {
                    weight: 100,
                    podAffinityTerm: {
                      topologyKey: 'kubernetes.io/hostname',
                    },
                  },
                ],
              },
              nodeAffinity: {
                requiredDuringSchedulingIgnoredDuringExecution: {
                  nodeSelectorTerms: [
                    {
                      matchFields: [{ key: 'metadata.name', operator: 'In', values: ['node-a'] }],
                    },
                  ],
                },
              },
            },
            initContainers: [
              {
                name: 'db-migrate',
                image: 'busybox:1.36',
                securityContext: { allowPrivilegeEscalation: false },
              },
            ],
            containers: [
              {
                name: 'order-svc',
                image: 'registry.local/order-svc:1.0.0',
                securityContext: { readOnlyRootFilesystem: true },
                ports: [{ name: 'http', containerPort: 8080, protocol: 'TCP' }],
              },
            ],
          },
        },
      },
    }

    const form = initForm(rawDeployment, 'deployment')
    // App containers MUST precede initContainers in form.containers
    assert.equal(form.containers.length, 2)
    assert.equal(form.containers[0].name, 'order-svc')
    assert.equal(form.containers[0].isInit, false)
    assert.equal(form.containers[1].name, 'db-migrate')
    assert.equal(form.containers[1].isInit, true)

    // Locked selector label is flagged in form.podLabels
    const appPodLabel = form.podLabels.find((kv) => kv.key === 'app')
    assert.equal(appPodLabel?.locked, true)

    // Attempt to tamper with podLabels by dropping 'app' and editing 'version'
    form.podLabels = [{ key: 'version', val: 'v2' }]
    form.containers[0].image = 'registry.local/order-svc:1.1.0'

    const outYaml = buildYaml(rawDeployment, 'deployment', form)
    const parsed = yaml.load(outYaml) as typeof rawDeployment

    // Untouched pod/container securityContext and podAntiAffinity + matchFields remain intact
    assert.deepEqual(parsed.spec.template.spec.securityContext, { runAsNonRoot: true, fsGroup: 2000 })
    assert.deepEqual(parsed.spec.template.spec.containers[0].securityContext, { readOnlyRootFilesystem: true })
    assert.deepEqual(parsed.spec.template.spec.initContainers[0].securityContext, { allowPrivilegeEscalation: false })
    assert.deepEqual(parsed.spec.template.spec.affinity, rawDeployment.spec.template.spec.affinity)

    // Containers & initContainers written back to their respective arrays
    assert.equal(parsed.spec.template.spec.containers[0].image, 'registry.local/order-svc:1.1.0')
    assert.equal(parsed.spec.template.spec.initContainers[0].name, 'db-migrate')

    // selector.matchLabels is forcibly preserved on template.metadata.labels
    assert.deepEqual(parsed.spec.template.metadata.labels, {
      app: 'order-svc',
      version: 'v2',
    })
  })

  it('serializes hostNetwork and container hostPort cleanly through buildYaml', () => {
    const rawDs = {
      apiVersion: 'apps/v1',
      kind: 'DaemonSet',
      metadata: { name: 'edge-agent', namespace: 'kube-system' },
      spec: {
        selector: { matchLabels: { app: 'edge-agent' } },
        template: {
          metadata: { labels: { app: 'edge-agent' } },
          spec: {
            containers: [
              {
                name: 'agent',
                image: 'edge-agent:2.0',
                ports: [{ name: 'metrics', containerPort: 9100, protocol: 'TCP' }],
              },
            ],
          },
        },
      },
    }

    const form = initForm(rawDs, 'daemonset')
    form.hostNetwork = true
    form.dnsPolicy = 'ClusterFirstWithHostNet'
    form.containers[0].ports[0] = togglePortHostPort(form.containers[0].ports[0], true)
    form.containers = syncPortsOnEnableHostNetwork(form.containers)

    const out = yaml.load(buildYaml(rawDs, 'daemonset', form)) as {
      spec: {
        replicas?: number
        template: {
          spec: {
            hostNetwork?: boolean
            dnsPolicy?: string
            containers: { ports: { name?: string; containerPort: number; hostPort?: number; protocol: string }[] }[]
          }
        }
      }
    }

    assert.equal(out.spec.replicas, undefined)
    assert.equal(out.spec.template.spec.hostNetwork, true)
    assert.equal(out.spec.template.spec.dnsPolicy, 'ClusterFirstWithHostNet')
    assert.deepEqual(out.spec.template.spec.containers[0].ports, [
      { name: 'metrics', containerPort: 9100, hostPort: 9100, protocol: 'TCP' },
    ])
  })
})

describe('WorkloadDetail model: matchPodToWorkload & diagnoseUnscheduledNode', () => {
  it('matches Deployment pods via ReplicaSet ownerReferences + selector and rejects short-prefix false positives', () => {
    const deploy: WL = {
      metadata: { name: 'api', namespace: 'default' },
      spec: {
        selector: { matchLabels: { app: 'api' } },
      },
    }

    const ownedPod: Pod = {
      metadata: {
        name: 'api-6d8f7b9c5-abc12',
        labels: { app: 'api', 'pod-template-hash': '6d8f7b9c5' },
        ownerReferences: [{ kind: 'ReplicaSet', name: 'api-6d8f7b9c5' }],
      },
    }
    const otherPrefixPod: Pod = {
      metadata: {
        name: 'api-gateway-5f7b8c9d4-xyz99',
        labels: { app: 'api-gateway', 'pod-template-hash': '5f7b8c9d4' },
        ownerReferences: [{ kind: 'ReplicaSet', name: 'api-gateway-5f7b8c9d4' }],
      },
    }
    const hashCollisionWrongLabelPod: Pod = {
      metadata: {
        name: 'api-abcde-12345',
        labels: { app: 'api-other', 'pod-template-hash': 'abcde' },
        ownerReferences: [{ kind: 'ReplicaSet', name: 'api-abcde' }],
      },
    }

    assert.equal(matchPodToWorkload(ownedPod, 'deployment', deploy, 'api'), true)
    assert.equal(matchPodToWorkload(otherPrefixPod, 'deployment', deploy, 'api'), false)
    assert.equal(matchPodToWorkload(hashCollisionWrongLabelPod, 'deployment', deploy, 'api'), false)
  })

  it('evaluates matchExpressions (In, NotIn, Exists, DoesNotExist) when ownerReferences do not match directly', () => {
    const wl: WL = {
      spec: {
        selector: {
          matchLabels: { app: 'worker' },
          matchExpressions: [
            { key: 'tier', operator: 'In', values: ['batch', 'async'] },
            { key: 'canary', operator: 'NotIn', values: ['true'] },
            { key: 'region', operator: 'Exists' },
            { key: 'quarantine', operator: 'DoesNotExist' },
          ],
        },
      },
    }

    const goodPod: Pod = {
      metadata: { name: 'worker-1', labels: { app: 'worker', tier: 'batch', region: 'cn-east' } },
    }
    const quarantinedPod: Pod = {
      metadata: { name: 'worker-2', labels: { app: 'worker', tier: 'batch', region: 'cn-east', quarantine: '1' } },
    }

    assert.equal(matchPodToWorkload(goodPod, 'deployment', wl, 'worker'), true)
    assert.equal(matchPodToWorkload(quarantinedPod, 'deployment', wl, 'worker'), false)
  })

  it('diagnoses DaemonSet unscheduled nodes across nodeSelector, nodeAffinity, taints, and cordon', () => {
    const ds: WL = {
      spec: {
        template: {
          spec: {
            nodeSelector: { 'kubernetes.io/os': 'linux' },
            affinity: {
              nodeAffinity: {
                requiredDuringSchedulingIgnoredDuringExecution: {
                  nodeSelectorTerms: [
                    {
                      matchExpressions: [{ key: 'node-role', operator: 'In', values: ['worker'] }],
                    },
                  ],
                },
              },
            },
            tolerations: [{ key: 'dedicated', operator: 'Equal', value: 'gpu', effect: 'NoSchedule' }],
          },
        },
      },
    }

    const winNode: NodeDetail = { metadata: { name: 'n1', labels: { 'kubernetes.io/os': 'windows' } } }
    assert.equal(diagnoseUnscheduledNode(winNode, ds).reason, 'nodeSelector 不匹配')

    const masterNode: NodeDetail = {
      metadata: { name: 'n2', labels: { 'kubernetes.io/os': 'linux', 'node-role': 'control-plane' } },
    }
    assert.equal(diagnoseUnscheduledNode(masterNode, ds).reason, '节点硬亲和 (nodeAffinity) 不满足')

    const retiredNode: NodeDetail = {
      metadata: { name: 'n3', labels: { 'kubernetes.io/os': 'linux', 'node-role': 'worker' } },
      spec: { taints: [{ key: 'kubea.io/retired', value: 'true', effect: 'NoSchedule' }] },
    }
    const taintDiag = diagnoseUnscheduledNode(retiredNode, ds)
    assert.equal(taintDiag.reason, '污点未容忍 (Untolerated Taint)')
    assert.equal(taintDiag.detail, 'kubea.io/retired=true:NoSchedule')

    // DaemonSet automatically tolerates node.kubernetes.io/unschedulable taint and reports Cordoned
    const cordonedNode: NodeDetail = {
      metadata: { name: 'n4', labels: { 'kubernetes.io/os': 'linux', 'node-role': 'worker' } },
      spec: {
        unschedulable: true,
        taints: [
          { key: 'node.kubernetes.io/unschedulable', effect: 'NoSchedule' },
          { key: 'dedicated', value: 'gpu', effect: 'NoSchedule' },
        ],
      },
    }
    assert.equal(diagnoseUnscheduledNode(cordonedNode, ds).reason, '节点已隔离 (Cordoned)')
  })

  it('parses K8s CPU cores and Memory MiB quantities for chart markLines', () => {
    assert.equal(parseK8sCpuCores('500m'), 0.5)
    assert.equal(parseK8sCpuCores('2'), 2)
    assert.equal(parseK8sMemMiB('512Mi'), 512)
    assert.equal(parseK8sMemMiB('2Gi'), 2048)
    assert.equal(parseK8sMemMiB('1024Ki'), 1)
  })

  it('preserves K8s 1.28+ native sidecar restartPolicy and probes in buildYaml, and strips probes when switched back to one-shot init', () => {
    const rawWithSidecar = {
      apiVersion: 'apps/v1',
      kind: 'Deployment',
      metadata: { name: 'mesh-app', namespace: 'prod' },
      spec: {
        replicas: 1,
        selector: { matchLabels: { app: 'mesh-app' } },
        template: {
          metadata: { labels: { app: 'mesh-app' } },
          spec: {
            initContainers: [
              {
                name: 'otc-sidecar',
                image: 'otel/collector:0.100',
                restartPolicy: 'Always',
                startupProbe: { httpGet: { path: '/health', port: 13133 }, periodSeconds: 5 },
                readinessProbe: { httpGet: { path: '/ready', port: 13133 }, periodSeconds: 10 },
              },
            ],
            containers: [{ name: 'app', image: 'biz/app:1.0' }],
          },
        },
      },
    }

    const form = initForm(rawWithSidecar, 'deployment')
    const sidecarForm = form.containers.find((c) => c.name === 'otc-sidecar')
    assert.ok(sidecarForm)
    assert.equal(sidecarForm.isInit, true)
    assert.equal(sidecarForm.restartPolicy, 'Always')
    assert.equal(sidecarForm.startup.mode, 'httpGet')
    assert.equal(sidecarForm.readiness.mode, 'httpGet')

    const outYaml = buildYaml(rawWithSidecar, 'deployment', form)
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    const parsed: any = yaml.load(outYaml)
    const outInit = parsed.spec.template.spec.initContainers[0]
    assert.equal(outInit.restartPolicy, 'Always')
    assert.equal(outInit.startupProbe?.httpGet?.port, 13133)
    assert.equal(outInit.readinessProbe?.httpGet?.port, 13133)

    // Switching back to one-shot init container removes restartPolicy and forbidden probes
    sidecarForm.restartPolicy = undefined
    const downgradedYaml = buildYaml(rawWithSidecar, 'deployment', form)
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    const downgraded: any = yaml.load(downgradedYaml)
    const downInit = downgraded.spec.template.spec.initContainers[0]
    assert.equal(downInit.restartPolicy, undefined)
    assert.equal(downInit.startupProbe, undefined)
    assert.equal(downInit.readinessProbe, undefined)
  })
})
