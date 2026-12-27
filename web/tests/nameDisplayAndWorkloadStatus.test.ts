import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { splitMiddleIdentifier } from '../src/lib/nameDisplay.ts'
import {
  aggregateContainerStatusFromPods,
  extractContainerDiag,
  podContainerSelectOptions,
  podExecContainerNames,
  podReadyCounts,
  podRestartCount,
  podStatus,
} from '../src/lib/pod.ts'
import { isPodTransitioning, isWorkloadTransitioning, statusTagColor, workloadStatus } from '../src/lib/status.ts'

describe('splitMiddleIdentifier (K8s adaptive middle-ellipsis splitter)', () => {
  it('keeps empty and short identifiers intact without splitting', () => {
    assert.deepEqual(splitMiddleIdentifier(''), { head: '', tail: '' })
    assert.deepEqual(splitMiddleIdentifier(null), { head: '', tail: '' })
    assert.deepEqual(splitMiddleIdentifier(undefined), { head: '', tail: '' })
    assert.deepEqual(splitMiddleIdentifier('nginx-pod'), { head: 'nginx-pod', tail: '' })
    // Exact boundary length (16 chars) stays unsplit
    assert.deepEqual(splitMiddleIdentifier('warehouse-web-01'), { head: 'warehouse-web-01', tail: '' })
  })

  it('preserves trailing 5-char pod template/random suffix on Deployment and CronJob pods', () => {
    const depPod = 'warehouse-system-pf-7d8f9c6b4-bdcg5'
    const parts = splitMiddleIdentifier(depPod)
    assert.equal(parts.head, 'warehouse-system-pf-7d8f9c6b4')
    assert.equal(parts.tail, '-bdcg5')
    assert.equal(parts.head + parts.tail, depPod)

    const cronPod = 'nightly-report-sync-28910400-k8p2z'
    const cronParts = splitMiddleIdentifier(cronPod)
    assert.equal(cronParts.tail, '-k8p2z')
    assert.equal(cronParts.head + cronParts.tail, cronPod)
  })

  it('preserves ordinal and role suffixes on StatefulSet pods and hyphenated workload names', () => {
    const stsPod = 'warehouse-redis-master-0'
    const stsParts = splitMiddleIdentifier(stsPod)
    assert.equal(stsParts.head, 'warehouse-redis')
    assert.equal(stsParts.tail, '-master-0')
    assert.equal(stsParts.head + stsParts.tail, stsPod)

    const stsPod12 = 'warehouse-postgresql-ha-12'
    const stsParts12 = splitMiddleIdentifier(stsPod12)
    assert.equal(stsParts12.tail, '-ha-12')
    assert.equal(stsParts12.head + stsParts12.tail, stsPod12)

    const longRoleSts = 'warehouse-elasticsearch-coordinating-0'
    const longRoleParts = splitMiddleIdentifier(longRoleSts)
    assert.ok(longRoleParts.tail.endsWith('-0'))
    assert.ok(longRoleParts.tail.length >= 6)
    assert.equal(longRoleParts.head + longRoleParts.tail, longRoleSts)

    const deployName = 'warehouse-system-pf'
    const deployParts = splitMiddleIdentifier(deployName)
    assert.equal(deployParts.tail, '-system-pf')
    assert.equal(deployParts.head + deployParts.tail, deployName)
  })

  it('falls back to code-point-safe 6-character tail for hyphenless strings and surrogate pairs', () => {
    const digest = 'abcdefghijklmnopqrstuvwxyz0123456789'
    const digestParts = splitMiddleIdentifier(digest)
    assert.equal(digestParts.tail, '456789')
    assert.equal(digestParts.head + digestParts.tail, digest)

    // Ensure astral-plane code points (surrogate pairs) are never split mid-pair (both hyphenless and hyphenated)
    const withAstral = 'abcdefghijklmnop🚀🔥✨🎉🎯🧩'
    const astralParts = splitMiddleIdentifier(withAstral)
    assert.equal(astralParts.tail, '🚀🔥✨🎉🎯🧩')
    assert.equal(astralParts.head, 'abcdefghijklmnop')
    assert.equal(astralParts.head + astralParts.tail, withAstral)

    const hyphenatedAstral = 'abcdefghijk-🚀🔥✨🎉🎯'
    const hyphAstralParts = splitMiddleIdentifier(hyphenatedAstral)
    assert.equal(hyphAstralParts.head, 'abcdefghijk')
    assert.equal(hyphAstralParts.tail, '-🚀🔥✨🎉🎯')

    // CronJob historical Job run timestamp suffix (-28910400, 9 code points)
    const cronHistJob = 'warehouse-nightly-report-sync-extremely-long-cron-28910400'
    const cronHistParts = splitMiddleIdentifier(cronHistJob)
    assert.equal(cronHistParts.head, 'warehouse-nightly-report-sync-extremely-long-cron')
    assert.equal(cronHistParts.tail, '-28910400')
  })
})

describe('workloadStatus, isPodTransitioning, and isWorkloadTransitioning', () => {
  it('accurately tracks all phases of a 1-replica Deployment rolling restart (maxUnavailable=0, maxSurge=1)', () => {
    // Phase 1: kubectl/UI patched template, controller observedGeneration lags behind metadata.generation
    const lagDeploy = {
      metadata: { generation: 5 },
      spec: { replicas: 1 },
      status: {
        observedGeneration: 4,
        replicas: 1,
        updatedReplicas: 1,
        readyReplicas: 1,
        availableReplicas: 1,
      },
    }
    assert.equal(workloadStatus('deployment', lagDeploy).label, 'Updating')
    assert.equal(isWorkloadTransitioning('deployment', lagDeploy), true)

    // Phase 2: surge replica created (replicas=2 > desired=1), new pod not ready yet (unavailableReplicas=1)
    const surgeStarting = {
      metadata: { generation: 5 },
      spec: { replicas: 1 },
      status: {
        observedGeneration: 5,
        replicas: 2,
        updatedReplicas: 1,
        readyReplicas: 1,
        availableReplicas: 1,
        unavailableReplicas: 1,
      },
    }
    assert.equal(workloadStatus('deployment', surgeStarting).label, 'Updating')
    assert.equal(isWorkloadTransitioning('deployment', surgeStarting), true)

    // Phase 3: Go omitempty omits updatedReplicas when 0 during initial rollout of multi-replica deployment
    const zeroUpdatedOmitted = {
      metadata: { generation: 2 },
      spec: { replicas: 3 },
      status: {
        observedGeneration: 2,
        replicas: 3,
        readyReplicas: 3,
        availableReplicas: 3,
      },
    }
    assert.equal(workloadStatus('deployment', zeroUpdatedOmitted).label, 'Updating')
    assert.equal(isWorkloadTransitioning('deployment', zeroUpdatedOmitted), true)

    // Phase 4: new pod ready, old pod still terminating (replicas=2 > desired=1, unavailableReplicas=0)
    const surgeDraining = {
      metadata: { generation: 5 },
      spec: { replicas: 1 },
      status: {
        observedGeneration: 5,
        replicas: 2,
        updatedReplicas: 1,
        readyReplicas: 1,
        availableReplicas: 1,
      },
    }
    assert.equal(workloadStatus('deployment', surgeDraining).label, 'Updating')
    assert.equal(isWorkloadTransitioning('deployment', surgeDraining), true)

    // Phase 5: converged steady state
    const converged = {
      metadata: { generation: 5 },
      spec: { replicas: 1 },
      status: {
        observedGeneration: 5,
        replicas: 1,
        updatedReplicas: 1,
        readyReplicas: 1,
        availableReplicas: 1,
      },
    }
    assert.deepEqual(workloadStatus('deployment', converged), { label: 'Active', color: 'success' })
    assert.equal(isWorkloadTransitioning('deployment', converged), false)
  })

  it('distinguishes scale-to-0 teardown, paused rollouts, degraded deadline failures, and 0-ready states', () => {
    const scalingToZero = {
      spec: { replicas: 0 },
      status: { replicas: 2, readyReplicas: 1 },
    }
    assert.equal(workloadStatus('deployment', scalingToZero).label, 'Updating')
    assert.equal(isWorkloadTransitioning('deployment', scalingToZero), true)

    const scaledZero = {
      spec: { replicas: 0 },
      status: {},
    }
    assert.equal(workloadStatus('deployment', scaledZero).label, 'Scaled to 0')
    assert.equal(isWorkloadTransitioning('deployment', scaledZero), false)

    // Omitted spec.replicas (undefined -> K8s defaults to 1 replica, NOT Scaled to 0 / scale-down)
    const omittedReplicasDeploy = {
      metadata: { generation: 1 },
      spec: {},
      status: {
        observedGeneration: 1,
        replicas: 1,
        updatedReplicas: 1,
        readyReplicas: 1,
        availableReplicas: 1,
      },
    }
    assert.deepEqual(workloadStatus('deployment', omittedReplicasDeploy), { label: 'Active', color: 'success' })
    assert.equal(isWorkloadTransitioning('deployment', omittedReplicasDeploy), false)

    const omittedReplicasSts = {
      metadata: { generation: 1 },
      spec: {},
      status: {
        observedGeneration: 1,
        replicas: 1,
        updatedReplicas: 1,
        readyReplicas: 1,
        currentRevision: 'web-aaa',
        updateRevision: 'web-aaa',
      },
    }
    assert.deepEqual(workloadStatus('statefulset', omittedReplicasSts), { label: 'Active', color: 'success' })
    assert.equal(isWorkloadTransitioning('statefulset', omittedReplicasSts), false)

    const pausedDeploy = {
      spec: { replicas: 3, paused: true },
      status: { replicas: 3, updatedReplicas: 1, readyReplicas: 3, availableReplicas: 3 },
    }
    assert.equal(workloadStatus('deployment', pausedDeploy).label, 'Paused')
    assert.equal(isWorkloadTransitioning('deployment', pausedDeploy), false)

    const degradedDeploy = {
      spec: { replicas: 2 },
      status: {
        replicas: 2,
        updatedReplicas: 1,
        readyReplicas: 1,
        availableReplicas: 1,
        conditions: [{ type: 'Progressing', status: 'False', reason: 'ProgressDeadlineExceeded' }],
      },
    }
    const degSt = workloadStatus('deployment', degradedDeploy)
    assert.equal(degSt.label, 'Degraded')
    assert.equal(degSt.color, 'error')
    assert.equal(isWorkloadTransitioning('deployment', degradedDeploy), false)

    const initialRolloutZeroReady = {
      spec: { replicas: 1 },
      status: {
        replicas: 1,
        updatedReplicas: 1,
        readyReplicas: 0,
        conditions: [{ type: 'Progressing', status: 'True', reason: 'ReplicaSetUpdated' }],
      },
    }
    assert.equal(workloadStatus('deployment', initialRolloutZeroReady).label, 'Updating')

    const hardDownZeroReady = {
      spec: { replicas: 1 },
      status: {
        replicas: 1,
        updatedReplicas: 1,
        readyReplicas: 0,
        conditions: [{ type: 'Available', status: 'False', reason: 'MinimumReplicasUnavailable' }],
      },
    }
    assert.equal(workloadStatus('deployment', hardDownZeroReady).label, 'Unavailable')
  })

  it('tracks StatefulSet revision mismatches and DaemonSet updatedNumberScheduled / teardown', () => {
    const stsRolling = {
      metadata: { generation: 3 },
      spec: { replicas: 2 },
      status: {
        observedGeneration: 3,
        replicas: 2,
        readyReplicas: 2,
        updatedReplicas: 1,
        currentRevision: 'redis-68f9b7c4d',
        updateRevision: 'redis-7c4d89f12',
      },
    }
    assert.equal(workloadStatus('statefulset', stsRolling).label, 'Updating')
    assert.equal(isWorkloadTransitioning('statefulset', stsRolling), true)

    const stsConverged = {
      metadata: { generation: 3 },
      spec: { replicas: 2 },
      status: {
        observedGeneration: 3,
        replicas: 2,
        readyReplicas: 2,
        updatedReplicas: 2,
        currentRevision: 'redis-7c4d89f12',
        updateRevision: 'redis-7c4d89f12',
      },
    }
    assert.equal(workloadStatus('statefulset', stsConverged).label, 'Active')
    assert.equal(isWorkloadTransitioning('statefulset', stsConverged), false)

    const dsUpdating = {
      metadata: { generation: 4 },
      status: {
        observedGeneration: 4,
        desiredNumberScheduled: 3,
        currentNumberScheduled: 3,
        numberReady: 3,
        updatedNumberScheduled: 2,
      },
    }
    assert.equal(workloadStatus('daemonset', dsUpdating).label, 'Updating')
    assert.equal(isWorkloadTransitioning('daemonset', dsUpdating), true)

    const dsDraining = {
      status: {
        desiredNumberScheduled: 0,
        currentNumberScheduled: 1,
      },
    }
    assert.equal(workloadStatus('daemonset', dsDraining).label, 'Updating')
    assert.equal(isWorkloadTransitioning('daemonset', dsDraining), true)

    const dsIdle = {
      status: {
        desiredNumberScheduled: 0,
        currentNumberScheduled: 0,
      },
    }
    assert.equal(workloadStatus('daemonset', dsIdle).label, 'No Matching Nodes')
    assert.equal(isWorkloadTransitioning('daemonset', dsIdle), false)
  })

  it('distinguishes transient pod states from steady or terminal/crashloop pod states', () => {
    const runningReady = {
      status: {
        phase: 'Running',
        containerStatuses: [{ name: 'app', ready: true, state: { running: { startedAt: '2026-01-01T00:00:00Z' } } }],
      },
    }
    const runningNotReady = {
      status: {
        phase: 'Running',
        containerStatuses: [{ name: 'app', ready: false, state: { running: { startedAt: '2026-01-01T00:00:00Z' } } }],
      },
    }
    const containerCreating = {
      status: {
        phase: 'Pending',
        containerStatuses: [{ name: 'app', ready: false, state: { waiting: { reason: 'ContainerCreating' } } }],
      },
    }
    const initProgress = {
      status: {
        phase: 'Pending',
        initContainerStatuses: [{ name: 'init-db', ready: false, state: { running: { startedAt: '2026-01-01T00:00:00Z' } } }],
      },
    }
    const terminating = {
      metadata: { deletionTimestamp: '2026-01-01T00:05:00Z' },
      status: { phase: 'Running' },
    }
    const crashLoop = {
      status: {
        phase: 'Running',
        containerStatuses: [{ name: 'app', ready: false, state: { waiting: { reason: 'CrashLoopBackOff' } } }],
      },
    }
    const imagePullErr = {
      status: {
        phase: 'Pending',
        containerStatuses: [{ name: 'app', ready: false, state: { waiting: { reason: 'ImagePullBackOff' } } }],
      },
    }
    const initCrash = {
      status: {
        phase: 'Pending',
        initContainerStatuses: [{ name: 'init-db', ready: false, state: { waiting: { reason: 'CrashLoopBackOff' } } }],
      },
    }

    const sidecarPod = {
      spec: { initContainers: [{ name: 'otc', restartPolicy: 'Always' }, { name: 'inject' }] },
      status: {
        phase: 'Running',
        initContainerStatuses: [
          { name: 'otc', ready: true, started: true, state: { running: { startedAt: '2026-01-01T00:00:00Z' } } },
          { name: 'inject', ready: true, started: false, state: { terminated: { exitCode: 0, reason: 'Completed' } } },
        ],
        containerStatuses: [{ name: 'app', ready: true, state: { running: { startedAt: '2026-01-01T00:00:00Z' } } }],
      },
    }
    assert.deepEqual(podStatus(sidecarPod), { label: 'Running', ok: true })
    assert.equal(isPodTransitioning(sidecarPod), false)

    assert.equal(isPodTransitioning(null), false)
    assert.equal(isPodTransitioning(undefined), false)
    assert.equal(isPodTransitioning(runningReady), false)
    assert.equal(isPodTransitioning(runningNotReady), true)
    assert.equal(isPodTransitioning(containerCreating), true)
    assert.equal(isPodTransitioning(initProgress), true)
    assert.equal(isPodTransitioning(terminating), true)
    assert.equal(isPodTransitioning(crashLoop), false)
    assert.equal(isPodTransitioning(imagePullErr), false)
    assert.equal(isPodTransitioning(initCrash), false)

    // Even if controller metadata looks Active, a transitioning child pod triggers fast-gear refresh
    const activeDeploy = {
      metadata: { generation: 1 },
      spec: { replicas: 1 },
      status: {
        observedGeneration: 1,
        replicas: 1,
        updatedReplicas: 1,
        readyReplicas: 1,
        availableReplicas: 1,
      },
    }
    assert.equal(isWorkloadTransitioning('deployment', activeDeploy, [runningReady]), false)
    assert.equal(isWorkloadTransitioning('deployment', activeDeploy, [runningReady, terminating]), true)
    assert.equal(statusTagColor('Updating'), 'warning')
  })

  it('handles K8s 1.28+ native sidecar readiness, counts, restarts, exec/log options, controller aggregation, and Job SIGTERM completion', () => {
    const sidecarSpec = {
      initContainers: [{ name: 'otc', restartPolicy: 'Always' }, { name: 'db-migrate' }],
      containers: [{ name: 'app' }],
    }

    // 1. Sidecar still starting (started: false) -> Init:0/2, ready 1/2, transitioning=true
    const startingSidecarPod = {
      spec: sidecarSpec,
      status: {
        phase: 'Pending',
        initContainerStatuses: [
          { name: 'otc', ready: false, started: false, restartCount: 1, state: { running: { startedAt: '2026-01-01T00:00:00Z' } } },
          { name: 'db-migrate', ready: false, started: false, restartCount: 0, state: { waiting: { reason: 'PodInitializing' } } },
        ],
        containerStatuses: [{ name: 'app', ready: false, restartCount: 0, state: { waiting: { reason: 'PodInitializing' } } }],
      },
    }
    assert.deepEqual(podStatus(startingSidecarPod), { label: 'Init:0/2', ok: false })
    assert.deepEqual(podReadyCounts(startingSidecarPod), { ready: 0, total: 2 })
    assert.equal(isPodTransitioning(startingSidecarPod), true)

    // 2. Sidecar started=true, but readinessProbe failed (ready=false) -> NotReady, ready 1/2, transitioning=true
    const unreadySidecarPod = {
      spec: sidecarSpec,
      status: {
        phase: 'Running',
        initContainerStatuses: [
          { name: 'otc', ready: false, started: true, restartCount: 2, state: { running: { startedAt: '2026-01-01T00:00:00Z' } } },
          { name: 'db-migrate', ready: false, started: false, restartCount: 1, state: { terminated: { exitCode: 0, reason: 'Completed' } } },
        ],
        containerStatuses: [{ name: 'app', ready: true, restartCount: 3, state: { running: { startedAt: '2026-01-01T00:00:10Z' } } }],
      },
    }
    assert.deepEqual(podStatus(unreadySidecarPod), { label: 'NotReady', ok: false })
    assert.deepEqual(podReadyCounts(unreadySidecarPod), { ready: 1, total: 2 })
    assert.equal(podRestartCount(unreadySidecarPod), 6)
    assert.equal(isPodTransitioning(unreadySidecarPod), true)

    // 3. Healthy sidecar + healthy app -> Running, ready 2/2, controller aggregation green Running
    const healthySidecarPod = {
      metadata: { name: 'pod-1' },
      spec: sidecarSpec,
      status: {
        phase: 'Running',
        initContainerStatuses: [
          { name: 'otc', ready: true, started: true, restartCount: 2, state: { running: { startedAt: '2026-01-01T00:00:00Z' } } },
          { name: 'db-migrate', ready: false, started: false, restartCount: 0, state: { terminated: { exitCode: 0, reason: 'Completed' } } },
        ],
        containerStatuses: [{ name: 'app', ready: true, restartCount: 0, state: { running: { startedAt: '2026-01-01T00:00:10Z' } } }],
      },
    }
    assert.deepEqual(podReadyCounts(healthySidecarPod), { ready: 2, total: 2 })
    const aggSidecar = aggregateContainerStatusFromPods([healthySidecarPod], 'otc', 'sidecar')
    const sidecarDiag = extractContainerDiag({ name: 'otc', image: 'otel:1', restartPolicy: 'Always' }, aggSidecar.status, true)
    assert.equal(sidecarDiag.isSidecar, true)
    assert.equal(sidecarDiag.stateLabel, 'Running')
    assert.equal(sidecarDiag.stateTone, 'success')

    const aggOneShot = aggregateContainerStatusFromPods([healthySidecarPod], 'db-migrate', 'init')
    const oneShotDiag = extractContainerDiag({ name: 'db-migrate', image: 'flyway:1' }, aggOneShot.status, true)
    assert.equal(oneShotDiag.isSidecar, false)
    assert.equal(oneShotDiag.stateLabel, 'Completed')
    assert.equal(oneShotDiag.stateTone, 'success')

    // 4. Exec & Log container option helpers
    assert.deepEqual(podExecContainerNames(sidecarSpec), ['app', 'otc'])
    assert.deepEqual(podContainerSelectOptions(sidecarSpec, { includeOneShotInit: false }), [
      { value: 'app', label: 'app' },
      { value: 'otc', label: '[Sidecar] otc' },
    ])
    assert.deepEqual(podContainerSelectOptions(sidecarSpec, { includeOneShotInit: true }), [
      { value: 'app', label: 'app' },
      { value: 'otc', label: '[Sidecar] otc' },
      { value: 'db-migrate', label: '[Init] db-migrate' },
    ])

    // 5. Job pod where app container Completed and native sidecar received SIGTERM (exitCode 143 / signal 15)
    const completedJobWithSidecar = {
      spec: sidecarSpec,
      status: {
        phase: 'Succeeded',
        initContainerStatuses: [
          { name: 'otc', ready: false, started: false, state: { terminated: { exitCode: 143, signal: 15 } } },
          { name: 'db-migrate', ready: false, started: false, state: { terminated: { exitCode: 0, reason: 'Completed' } } },
        ],
        containerStatuses: [{ name: 'app', ready: false, state: { terminated: { exitCode: 0, reason: 'Completed' } } }],
      },
    }
    assert.deepEqual(podStatus(completedJobWithSidecar), { label: 'Succeeded', ok: true })
    // 6. 原生 Sidecar 在主容器仍 Running 时以 ExitCode 0 退出 = 正在重启，不可视为初始化完成
    const sidecarExited0Pod = {
      spec: sidecarSpec,
      status: {
        phase: 'Running',
        initContainerStatuses: [
          { name: 'otc', ready: false, started: false, state: { terminated: { exitCode: 0, reason: 'Completed' } } },
          { name: 'db-migrate', ready: false, started: false, state: { terminated: { exitCode: 0, reason: 'Completed' } } },
        ],
        containerStatuses: [{ name: 'app', ready: true, state: { running: { startedAt: '2026-01-01T00:00:10Z' } } }],
      },
    }
    assert.deepEqual(podStatus(sidecarExited0Pod), { label: 'Init:ExitCode:0', ok: false })

    // 7. started 缺省 (undefined) 的运行中 Sidecar 视为 Starting
    const startingDiag = extractContainerDiag(
      { name: 'otc', restartPolicy: 'Always' },
      { name: 'otc', state: { running: { startedAt: '2026-01-01T00:00:00Z' } } },
      true,
    )
    assert.equal(startingDiag.stateLabel, 'Running (Starting)')

    // 8. Job 完成后被 SIGTERM 的 Sidecar 展示为 Completed 而非红色崩溃
    const shutdownDiag = extractContainerDiag(
      { name: 'otc', restartPolicy: 'Always' },
      { name: 'otc', started: false, state: { terminated: { exitCode: 143, signal: 15 } } },
      true,
      { podSucceeded: true },
    )
    assert.equal(shutdownDiag.stateLabel, 'Completed')
    assert.equal(shutdownDiag.stateTone, 'success')
    assert.equal(shutdownDiag.lastTerminated, undefined)

    const kubeletErrorShutdownDiag = extractContainerDiag(
      { name: 'otc', restartPolicy: 'Always' },
      { name: 'otc', started: false, state: { terminated: { exitCode: 143, signal: 15, reason: 'Error' } } },
      true,
      { podSucceeded: true },
    )
    assert.equal(kubeletErrorShutdownDiag.stateLabel, 'Completed')
    assert.equal(kubeletErrorShutdownDiag.stateTone, 'success')
    assert.equal(kubeletErrorShutdownDiag.lastTerminated, undefined)
  })

  it('does not hide abnormal native sidecar termination behind pod Succeeded', () => {
    const spec = {
      initContainers: [{ name: 'otc', restartPolicy: 'Always' }],
      containers: [{ name: 'app' }],
    }
    const failedPod = {
      spec,
      status: {
        phase: 'Succeeded',
        initContainerStatuses: [
          { name: 'otc', ready: false, started: false, state: { terminated: { exitCode: 1, reason: 'Error' } } },
        ],
        containerStatuses: [{ name: 'app', ready: false, state: { terminated: { exitCode: 0, reason: 'Completed' } } }],
      },
    }
    assert.deepEqual(podStatus(failedPod), { label: 'Init:Error', ok: false })

    const failedDiag = extractContainerDiag(
      { name: 'otc', restartPolicy: 'Always' },
      { name: 'otc', started: false, state: { terminated: { exitCode: 1, reason: 'Error' } } },
      true,
      { podSucceeded: true },
    )
    assert.equal(failedDiag.stateLabel, 'Error')
    assert.equal(failedDiag.stateTone, 'error')
    assert.equal(failedDiag.lastTerminated?.exitCode, 1)

    const misleadingReasonPod = {
      ...failedPod,
      status: {
        ...failedPod.status,
        initContainerStatuses: [
          { name: 'otc', ready: false, started: false, state: { terminated: { exitCode: 1, reason: 'Completed' } } },
        ],
      },
    }
    assert.deepEqual(podStatus(misleadingReasonPod), { label: 'Init:Completed', ok: false })
  })

  it('retains zero-exit native sidecar termination in controller aggregation', () => {
    const exitedPod = {
      metadata: { name: 'pod-1' },
      spec: {
        initContainers: [{ name: 'otc', restartPolicy: 'Always' }],
        containers: [{ name: 'app' }],
      },
      status: {
        phase: 'Running',
        initContainerStatuses: [
          { name: 'otc', ready: false, started: false, restartCount: 1, state: { terminated: { exitCode: 0, reason: 'Completed' } } },
        ],
        containerStatuses: [{ name: 'app', ready: true, state: { running: { startedAt: '2026-01-01T00:00:10Z' } } }],
      },
    }
    const aggregated = aggregateContainerStatusFromPods([exitedPod], 'otc', 'sidecar')
    assert.equal(aggregated.status?.state?.terminated?.exitCode, 0)
    const diag = extractContainerDiag({ name: 'otc', restartPolicy: 'Always' }, aggregated.status, true)
    assert.equal(diag.stateLabel, 'ExitCode:0')
    assert.equal(diag.stateTone, 'warning')
    assert.match(diag.stateDetail ?? '', /等待重启/)

    const runningPod = {
      metadata: { name: 'pod-2' },
      spec: exitedPod.spec,
      status: {
        phase: 'Running',
        initContainerStatuses: [
          { name: 'otc', ready: true, started: true, state: { running: { startedAt: '2026-01-01T00:01:00Z' } } },
        ],
        containerStatuses: [{ name: 'app', ready: true, state: { running: { startedAt: '2026-01-01T00:01:00Z' } } }],
      },
    }
    const mixed = aggregateContainerStatusFromPods([runningPod, exitedPod], 'otc', 'sidecar')
    assert.equal(mixed.status?.started, true)
    const mixedDiag = extractContainerDiag({ name: 'otc', restartPolicy: 'Always' }, mixed.status, true)
    assert.equal(mixedDiag.stateLabel, 'Running (NotReady)')
    assert.equal(mixedDiag.stateTone, 'warning')
  })
})
