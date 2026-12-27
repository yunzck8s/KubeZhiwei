// Pod 展示状态与容器/卷/控制器溯源诊断共享库：对齐 kubectl STATUS 列与 Lens/Headlamp 排障语义。

export interface ContainerStateTerminated {
  exitCode?: number
  signal?: number
  reason?: string
  message?: string
  startedAt?: string
  finishedAt?: string
}

export interface ContainerStateWaiting {
  reason?: string
  message?: string
}

export interface ContainerStateRunning {
  startedAt?: string
}

export interface ContainerStatusLike {
  name?: string
  ready?: boolean
  started?: boolean
  restartCount?: number
  state?: {
    waiting?: ContainerStateWaiting
    running?: ContainerStateRunning
    terminated?: ContainerStateTerminated
  }
  lastState?: {
    terminated?: ContainerStateTerminated
  }
}

export interface PodContainerSpecLike {
  name?: string
  restartPolicy?: string
}

export interface PodSpecContainersLike {
  initContainers?: PodContainerSpecLike[]
  containers?: PodContainerSpecLike[]
}

export interface PodStatusLike {
  metadata?: {
    name?: string
    namespace?: string
    deletionTimestamp?: string
    labels?: Record<string, string>
    ownerReferences?: { kind?: string; name?: string; controller?: boolean }[]
  }
  spec?: PodSpecContainersLike
  status?: {
    phase?: string
    reason?: string
    initContainerStatuses?: ContainerStatusLike[]
    containerStatuses?: ContainerStatusLike[]
  }
}

export type ContainerRole = 'app' | 'init' | 'sidecar'

/** K8s 1.28+ (KEP-753) 原生 Sidecar 判定：声明于 spec.initContainers 且 restartPolicy === 'Always' */
export function isNativeSidecar(c?: { restartPolicy?: string } | null): boolean {
  return c?.restartPolicy === 'Always'
}

/** 主容器全部正常完成后，原生 Sidecar 的优雅退出仅限成功退出或 SIGTERM。 */
function isGracefulNativeSidecarTermination(term: ContainerStateTerminated, allAppCompleted: boolean): boolean {
  if (!allAppCompleted) return false
  const exitCode = term.exitCode ?? 0
  return (
    (exitCode === 0 && (!term.reason || term.reason === 'Completed')) ||
    exitCode === 143 ||
    term.signal === 15
  )
}

export function nativeSidecarNames(podSpec?: PodSpecContainersLike | null): Set<string> {
  const names = new Set<string>()
  for (const c of podSpec?.initContainers ?? []) {
    if (isNativeSidecar(c) && c.name) {
      names.add(c.name)
    }
  }
  return names
}

/** 提取 Pod 稳态运行容器规格列表：原生常驻 Sidecar + 业务主容器（排除一次性 Init 容器） */
export function podSteadyStateContainers<T extends { restartPolicy?: string }>(
  podSpec?: { initContainers?: T[]; containers?: T[] } | null,
): T[] {
  const sidecars = (podSpec?.initContainers ?? []).filter((c) => isNativeSidecar(c))
  return [...sidecars, ...(podSpec?.containers ?? [])]
}

/**
 * 对齐 kubectl READY x/y 口径：
 * - 分母 = 业务主容器总数 + 原生常驻 Sidecar 总数（一次性 Init 容器不计入）
 * - 分子 = 业务主容器 ready 数 + 原生 Sidecar 已 started 且 ready 数
 */
export function podReadyCounts(p?: PodStatusLike | null): { ready: number; total: number } {
  if (!p) return { ready: 0, total: 0 }
  const sidecars = nativeSidecarNames(p.spec)
  const cs = p.status?.containerStatuses ?? []
  const ics = p.status?.initContainerStatuses ?? []
  const appTotal = p.spec?.containers ? p.spec.containers.length : cs.length
  const total = appTotal + sidecars.size
  const appReady = cs.filter((c) => Boolean(c.ready)).length
  const sidecarReady = ics.filter((ic) => sidecars.has(ic.name ?? '') && Boolean(ic.started) && Boolean(ic.ready)).length
  return { ready: appReady + sidecarReady, total }
}

/** 汇总 Pod 所有容器（含 initContainers / 原生 Sidecar 与业务主容器）的累计重启次数 */
export function podRestartCount(p?: PodStatusLike | null): number {
  if (!p) return 0
  let restarts = 0
  for (const cs of p.status?.initContainerStatuses ?? []) {
    restarts += cs.restartCount ?? 0
  }
  for (const cs of p.status?.containerStatuses ?? []) {
    restarts += cs.restartCount ?? 0
  }
  return restarts
}

/** 提取支持交互式 Exec 终端连接的常驻容器名列表（业务主容器 + 原生 Sidecar） */
export function podExecContainerNames(podSpec?: PodSpecContainersLike | null): string[] {
  return podExecContainerOptions(podSpec).map((option) => option.value)
}

/** 构建容器下拉选项（区分主容器、[Sidecar]、[Init] 前缀） */
export function podContainerSelectOptions(
  podSpec?: PodSpecContainersLike | null,
  opts?: { includeOneShotInit?: boolean },
): { value: string; label: string }[] {
  const includeOneShot = opts?.includeOneShotInit ?? false
  const apps = (podSpec?.containers ?? [])
    .filter((c) => Boolean(c.name))
    .map((c) => ({ value: c.name!, label: c.name! }))
  const inits = (podSpec?.initContainers ?? [])
    .filter((c) => Boolean(c.name) && (includeOneShot || isNativeSidecar(c)))
    .map((c) => ({
      value: c.name!,
      label: isNativeSidecar(c) ? `[Sidecar] ${c.name!}` : `[Init] ${c.name!}`,
    }))
  return [...apps, ...inits]
}

/** 日志容器下拉选项（业务主容器 + [Sidecar] + [Init]） */
export function podLogContainerOptions(podSpec?: PodSpecContainersLike | null): { value: string; label: string }[] {
  return podContainerSelectOptions(podSpec, { includeOneShotInit: true })
}

/** 常驻可交互容器下拉选项（业务主容器 + [Sidecar]，用于 Exec 终端与手动 Dump） */
export function podExecContainerOptions(podSpec?: PodSpecContainersLike | null): { value: string; label: string }[] {
  return podContainerSelectOptions(podSpec, { includeOneShotInit: false })
}

/**
 * 计算 Pod 真实状态标签与健康布尔值（对齐 kubectl get pods STATUS 列优先级）：
 * 1. metadata.deletionTimestamp 存在 → Terminating
 * 2. status.reason（如 Evicted / NodeAffinity / NodeLost）→ 直接展示该原因
 * 3. initContainerStatuses 异常退出 / 等待原因 / 初始化进度 Init:done/total
 * 4. containerStatuses waiting.reason / 非正常 terminated.reason（如 OOMKilled / Error / ExitCode）
 * 5. phase === 'Running' 但主容器或原生 Sidecar 未全部 ready → NotReady
 * 6. 兜底返回 status.phase
 */
export function podStatus(p: PodStatusLike): { label: string; ok: boolean } {
  if (p.metadata?.deletionTimestamp) {
    return { label: 'Terminating', ok: false }
  }
  if (p.status?.reason) {
    return { label: p.status.reason, ok: false }
  }

  const phase = p.status?.phase ?? 'Unknown'
  const ics = p.status?.initContainerStatuses ?? []
  const cs = p.status?.containerStatuses ?? []
  const sidecars = nativeSidecarNames(p.spec)
  const allAppCompleted =
    phase === 'Succeeded' ||
    (cs.length > 0 &&
      cs.every((c) => {
        const t = c.state?.terminated
        return Boolean(t && (t.exitCode ?? 0) === 0 && (!t.reason || t.reason === 'Completed'))
      }))

  if (ics.length > 0) {
    let doneCount = 0
    for (const ic of ics) {
      const term = ic.state?.terminated
      const wait = ic.state?.waiting
      const isSidecar = sidecars.has(ic.name ?? '')
      if (term) {
        const normalInitDone =
          !isSidecar && term.exitCode === 0 && (!term.reason || term.reason === 'Completed')
        const isGracefulSidecarStop = isSidecar && isGracefulNativeSidecarTermination(term, allAppCompleted)
        if (normalInitDone || isGracefulSidecarStop) {
          doneCount++
          continue
        }
        const hasAbnormalReason = Boolean(
          term.reason && (term.reason !== 'Completed' || (term.exitCode ?? 0) !== 0),
        )
        const reason = hasAbnormalReason
          ? term.reason!
          : term.signal
            ? `Signal:${term.signal}`
            : `ExitCode:${term.exitCode ?? 1}`
        return { label: `Init:${reason}`, ok: false }
      }
      if (wait) {
        if (wait.reason && wait.reason !== 'PodInitializing') {
          return { label: `Init:${wait.reason}`, ok: false }
        }
        return { label: `Init:${doneCount}/${ics.length}`, ok: false }
      }
      if (ic.state?.running) {
        // 原生 sidecar（restartPolicy: Always）常驻运行，已 started 即视为初始化完成，对齐 kubectl
        if (isSidecar && ic.started) {
          doneCount++
          continue
        }
        return { label: `Init:${doneCount}/${ics.length}`, ok: false }
      }
    }
  }

  let completedCount = 0
  for (const c of cs) {
    const waitReason = c.state?.waiting?.reason
    if (waitReason) return { label: waitReason, ok: false }
    const term = c.state?.terminated
    if (term) {
      const exitCode = term.exitCode ?? 0
      if (exitCode !== 0) {
        const label =
          term.reason || (term.signal ? `Signal:${term.signal}` : `ExitCode:${exitCode}`)
        return { label, ok: false }
      }
      if (term.reason && term.reason !== 'Completed') {
        return { label: term.reason, ok: false }
      }
      completedCount++
    }
  }

  if (cs.length > 0 && completedCount === cs.length) {
    return { label: phase === 'Succeeded' ? 'Succeeded' : 'Completed', ok: true }
  }

  const sidecarNotReady = ics.some(
    (ic) => sidecars.has(ic.name ?? '') && !(Boolean(ic.started) && Boolean(ic.ready)),
  )
  if (phase === 'Running' && ((cs.length > 0 && cs.some((c) => !c.ready)) || sidecarNotReady)) {
    return { label: 'NotReady', ok: false }
  }
  return { label: phase, ok: phase === 'Running' || phase === 'Succeeded' }
}

// ===== Pod 所属控制器溯源解析 =====
export interface PodOwnerRef {
  kind: string
  name: string
  /** 可跳转的路由（如 Deployment / StatefulSet / DaemonSet / Node 详情页或 Jobs 列表） */
  route?: string
  /** 当 Pod 由 ReplicaSet 创建并反推回上级 Deployment 时，保留中间 ReplicaSet 名称供排障参考 */
  viaReplicaSet?: string
}

export function resolvePodOwner(pod?: PodStatusLike | null): PodOwnerRef | null {
  const owners = pod?.metadata?.ownerReferences ?? []
  if (owners.length === 0) return null
  const ctrl = owners.find((o) => o.controller) ?? owners[0]
  const kind = ctrl.kind ?? ''
  const name = ctrl.name ?? ''
  const ns = pod?.metadata?.namespace ?? ''
  if (!kind || !name) return null

  if (kind === 'ReplicaSet') {
    const hash = pod?.metadata?.labels?.['pod-template-hash']
    let deployName: string | undefined
    if (hash && name.endsWith(`-${hash}`) && name.length > hash.length + 1) {
      deployName = name.slice(0, -(hash.length + 1))
    } else {
      const m = /^(.+)-[a-z0-9]{5,10}$/.exec(name)
      if (m && m[1]) deployName = m[1]
    }
    if (deployName) {
      return {
        kind: 'Deployment',
        name: deployName,
        route: ns ? `/workloads/deployment/${encodeURIComponent(ns)}/${encodeURIComponent(deployName)}` : undefined,
        viaReplicaSet: name,
      }
    }
    return { kind: 'ReplicaSet', name }
  }
  if (kind === 'StatefulSet') {
    return {
      kind: 'StatefulSet',
      name,
      route: ns ? `/workloads/statefulset/${encodeURIComponent(ns)}/${encodeURIComponent(name)}` : undefined,
    }
  }
  if (kind === 'DaemonSet') {
    return {
      kind: 'DaemonSet',
      name,
      route: ns ? `/workloads/daemonset/${encodeURIComponent(ns)}/${encodeURIComponent(name)}` : undefined,
    }
  }
  if (kind === 'Job') {
    return { kind: 'Job', name, route: '/workloads/jobs' }
  }
  if (kind === 'Node') {
    return { kind: 'Node', name, route: `/nodes/${encodeURIComponent(name)}` }
  }
  return { kind, name }
}

// ===== 全息容器诊断信息结构与提取 =====
export interface ContainerEnvDiag {
  name: string
  kind: 'value' | 'configMapKeyRef' | 'secretKeyRef' | 'fieldRef' | 'resourceFieldRef'
  value?: string
  refName?: string
  refKey?: string
  optional?: boolean
}

export interface ContainerEnvFromDiag {
  kind: 'ConfigMap' | 'Secret'
  name: string
  prefix?: string
  optional?: boolean
}

export interface ContainerMountDiag {
  name: string
  mountPath: string
  subPath?: string
  readOnly: boolean
}

export interface ContainerProbeDiag {
  kind: 'Liveness' | 'Readiness' | 'Startup'
  mode: 'HTTP GET' | 'TCP Socket' | 'Exec' | 'gRPC'
  target: string
  params: string
}

export interface ContainerLastTerminated {
  reason: string
  exitCode: number
  signal?: number
  startedAt?: string
  finishedAt?: string
  message?: string
  /** true 表示来自 lastState.terminated（容器已重启，查看崩溃日志需开启 previous=true） */
  isPrevious?: boolean
  /** 控制器视图聚合时记录发生崩溃的 Pod 名称 */
  podName?: string
}

export interface ContainerDiag {
  name: string
  isInit: boolean
  isSidecar?: boolean
  image: string
  imagePullPolicy: string
  stateLabel: string
  stateTone: 'success' | 'warning' | 'error' | 'default'
  ready?: boolean
  restartCount: number
  startedAt?: string
  stateDetail?: string
  lastTerminated?: ContainerLastTerminated
  ports: { name?: string; containerPort: number; hostPort?: number; protocol: string }[]
  resources: {
    reqCpu?: string
    reqMem?: string
    limCpu?: string
    limMem?: string
  }
  command: string[]
  args: string[]
  probes: ContainerProbeDiag[]
  env: ContainerEnvDiag[]
  envFrom: ContainerEnvFromDiag[]
  mounts: ContainerMountDiag[]
}

/* eslint-disable @typescript-eslint/no-explicit-any */
function formatProbe(kind: ContainerProbeDiag['kind'], raw: any): ContainerProbeDiag | null {
  if (!raw) return null
  let mode: ContainerProbeDiag['mode']
  let target: string
  if (raw.httpGet) {
    mode = 'HTTP GET'
    const scheme = raw.httpGet.scheme ? `${String(raw.httpGet.scheme).toLowerCase()}://` : ''
    const port = raw.httpGet.port != null ? `:${raw.httpGet.port}` : ''
    const path = raw.httpGet.path || '/'
    target = `${scheme}${port}${path}`
  } else if (raw.tcpSocket) {
    mode = 'TCP Socket'
    target = `:${raw.tcpSocket.port ?? ''}`
  } else if (raw.exec) {
    mode = 'Exec'
    target = Array.isArray(raw.exec.command) ? raw.exec.command.join(' ') : ''
  } else if (raw.grpc) {
    mode = 'gRPC'
    target = `:${raw.grpc.port ?? ''}${raw.grpc.service ? ` (${raw.grpc.service})` : ''}`
  } else {
    return null
  }

  const parts: string[] = []
  if (raw.initialDelaySeconds != null) parts.push(`delay=${raw.initialDelaySeconds}s`)
  if (raw.periodSeconds != null) parts.push(`period=${raw.periodSeconds}s`)
  if (raw.timeoutSeconds != null) parts.push(`timeout=${raw.timeoutSeconds}s`)
  if (raw.failureThreshold != null) parts.push(`fail=${raw.failureThreshold}`)
  if (raw.successThreshold != null && raw.successThreshold > 1) parts.push(`ok=${raw.successThreshold}`)
  return { kind, mode, target, params: parts.join(' · ') }
}

export function extractContainerDiag(
  cSpec: any,
  cStatus?: ContainerStatusLike,
  isInit = false,
  opts?: { podSucceeded?: boolean },
): ContainerDiag {
  const isSidecar = Boolean(isInit && isNativeSidecar(cSpec))
  const name = cSpec?.name ?? cStatus?.name ?? (isInit ? 'init' : 'container')
  const image = cSpec?.image ?? '—'
  const imagePullPolicy = cSpec?.imagePullPolicy ?? 'IfNotPresent'
  const restartCount = cStatus?.restartCount ?? 0

  let stateLabel = isSidecar ? 'Sidecar 模板' : isInit ? 'Init 模板' : '容器规格'
  let stateTone: ContainerDiag['stateTone'] = 'default'
  let startedAt: string | undefined
  let stateDetail: string | undefined

  const terminated = cStatus?.state?.terminated
  const gracefulSidecarShutdown = Boolean(
    isSidecar &&
      opts?.podSucceeded &&
      terminated &&
      isGracefulNativeSidecarTermination(terminated, true),
  )

  if (cStatus?.state) {
    const st = cStatus.state
    if (st.running) {
      startedAt = st.running.startedAt
      if (isSidecar) {
        if (!cStatus.started) {
          stateLabel = 'Running (Starting)'
          stateTone = 'warning'
        } else if (cStatus.ready === false) {
          stateLabel = 'Running (NotReady)'
          stateTone = 'warning'
        } else {
          stateLabel = 'Running'
          stateTone = 'success'
        }
      } else if (isInit) {
        stateLabel = 'Running (Init)'
        stateTone = 'warning'
      } else if (cStatus.ready === false) {
        stateLabel = 'Running (NotReady)'
        stateTone = 'warning'
      } else {
        stateLabel = 'Running'
        stateTone = 'success'
      }
    } else if (st.waiting) {
      stateLabel = st.waiting.reason || 'Waiting'
      stateTone = /CrashLoopBackOff|ImagePullBackOff|ErrImagePull|CreateContainerConfigError|InvalidImageName/i.test(
        stateLabel,
      )
        ? 'error'
        : 'warning'
      stateDetail = st.waiting.message
    } else if (st.terminated) {
      const code = st.terminated.exitCode ?? 0
      startedAt = st.terminated.startedAt
      if (gracefulSidecarShutdown) {
        stateLabel = 'Completed'
        stateTone = 'success'
      } else if (isSidecar && code === 0) {
        stateLabel = 'ExitCode:0'
        stateTone = 'warning'
        stateDetail = '常驻 Sidecar 已退出 (ExitCode 0)，等待重启'
      } else {
        stateLabel = st.terminated.reason || (code === 0 ? 'Completed' : `ExitCode:${code}`)
        stateTone = code === 0 ? 'success' : 'error'
        stateDetail =
          code !== 0
            ? `ExitCode ${code}${st.terminated.signal ? ` · Signal ${st.terminated.signal}` : ''}${st.terminated.message ? ` · ${st.terminated.message}` : ''}`
            : undefined
      }
    }
  }

  let lastTerminated: ContainerLastTerminated | undefined
  const lt = cStatus?.lastState?.terminated
  if (lt) {
    lastTerminated = {
      reason: lt.reason || (lt.exitCode === 137 ? 'OOMKilled / SIGKILL' : 'Terminated'),
      exitCode: lt.exitCode ?? 0,
      signal: lt.signal,
      startedAt: lt.startedAt,
      finishedAt: lt.finishedAt,
      message: lt.message,
      isPrevious: true,
    }
  } else if (
    cStatus?.state?.terminated &&
    (cStatus.state.terminated.exitCode ?? 0) !== 0 &&
    !gracefulSidecarShutdown
  ) {
    const ct = cStatus.state.terminated
    lastTerminated = {
      reason: ct.reason || (ct.exitCode === 137 ? 'OOMKilled / SIGKILL' : 'Terminated'),
      exitCode: ct.exitCode ?? 1,
      signal: ct.signal,
      startedAt: ct.startedAt,
      finishedAt: ct.finishedAt,
      message: ct.message,
      isPrevious: false,
    }
  }

  const ports = (Array.isArray(cSpec?.ports) ? cSpec.ports : []).map((p: any) => {
    const hp = Number(p.hostPort)
    return {
      name: p.name,
      containerPort: Number(p.containerPort) || 0,
      ...(Number.isInteger(hp) && hp > 0 ? { hostPort: hp } : {}),
      protocol: p.protocol || 'TCP',
    }
  })

  const resources = {
    reqCpu: cSpec?.resources?.requests?.cpu,
    reqMem: cSpec?.resources?.requests?.memory,
    limCpu: cSpec?.resources?.limits?.cpu,
    limMem: cSpec?.resources?.limits?.memory,
  }

  const command = Array.isArray(cSpec?.command) ? cSpec.command.map(String) : []
  const args = Array.isArray(cSpec?.args) ? cSpec.args.map(String) : []

  const probes: ContainerProbeDiag[] = []
  const lp = formatProbe('Liveness', cSpec?.livenessProbe)
  if (lp) probes.push(lp)
  const rp = formatProbe('Readiness', cSpec?.readinessProbe)
  if (rp) probes.push(rp)
  const sp = formatProbe('Startup', cSpec?.startupProbe)
  if (sp) probes.push(sp)

  const env: ContainerEnvDiag[] = (Array.isArray(cSpec?.env) ? cSpec.env : []).map((e: any): ContainerEnvDiag => {
    const vf = e.valueFrom
    if (vf?.configMapKeyRef) {
      return {
        name: e.name ?? '',
        kind: 'configMapKeyRef',
        refName: vf.configMapKeyRef.name ?? '',
        refKey: vf.configMapKeyRef.key ?? '',
        optional: vf.configMapKeyRef.optional,
      }
    }
    if (vf?.secretKeyRef) {
      return {
        name: e.name ?? '',
        kind: 'secretKeyRef',
        refName: vf.secretKeyRef.name ?? '',
        refKey: vf.secretKeyRef.key ?? '',
        optional: vf.secretKeyRef.optional,
      }
    }
    if (vf?.fieldRef) {
      return {
        name: e.name ?? '',
        kind: 'fieldRef',
        value: vf.fieldRef.fieldPath ?? '',
      }
    }
    if (vf?.resourceFieldRef) {
      return {
        name: e.name ?? '',
        kind: 'resourceFieldRef',
        value: vf.resourceFieldRef.resource ?? '',
      }
    }
    return {
      name: e.name ?? '',
      kind: 'value',
      value: e.value != null ? String(e.value) : '',
    }
  })

  const envFrom: ContainerEnvFromDiag[] = (Array.isArray(cSpec?.envFrom) ? cSpec.envFrom : []).map(
    (ef: any): ContainerEnvFromDiag => {
      if (ef.secretRef) {
        return {
          kind: 'Secret',
          name: ef.secretRef.name ?? '',
          prefix: ef.prefix,
          optional: ef.secretRef.optional,
        }
      }
      return {
        kind: 'ConfigMap',
        name: ef.configMapRef?.name ?? '',
        prefix: ef.prefix,
        optional: ef.configMapRef?.optional,
      }
    },
  )

  const mounts: ContainerMountDiag[] = (Array.isArray(cSpec?.volumeMounts) ? cSpec.volumeMounts : []).map(
    (m: any): ContainerMountDiag => ({
      name: m.name ?? '',
      mountPath: m.mountPath ?? '',
      subPath: m.subPath,
      readOnly: Boolean(m.readOnly),
    }),
  )

  return {
    name,
    isInit,
    isSidecar,
    image,
    imagePullPolicy,
    stateLabel,
    stateTone,
    ready: cStatus?.ready,
    restartCount,
    startedAt,
    stateDetail,
    lastTerminated,
    ports,
    resources,
    command,
    args,
    probes,
    env,
    envFrom,
    mounts,
  }
}

export function extractPodSpecContainers(podSpec?: any): ContainerDiag[] {
  if (!podSpec) return []
  const initList: any[] = Array.isArray(podSpec.initContainers) ? podSpec.initContainers : []
  const appList: any[] = Array.isArray(podSpec.containers) ? podSpec.containers : []
  return [
    ...initList.map((c) => extractContainerDiag(c, undefined, true)),
    ...appList.map((c) => extractContainerDiag(c, undefined, false)),
  ]
}

/**
 * 聚合控制器（Deployment / StatefulSet / DaemonSet）下属全部 Pod 的同名容器运行状态：
 * - 汇总 restartCount
 * - 若任意 Pod 的该容器处于 waiting 异常或非 0 退出码 terminated，优先上报该异常状态与对应 Pod 名
 * - 提取最近一次 lastState.terminated（含发生崩溃的 Pod 名），让控制器概览页也能直接定位单实例 OOM/CrashLoop
 */
export function aggregateContainerStatusFromPods(
  pods: PodStatusLike[],
  containerName: string,
  role: ContainerRole = 'app',
): { status?: ContainerStatusLike; targetPodName?: string } {
  if (!pods || pods.length === 0) return {}
  const isInit = role !== 'app'
  const isSidecar = role === 'sidecar'
  let totalRestarts = 0
  let matchedCount = 0
  let allReady = true
  let allStarted = true
  let runningCount = 0
  let completedInitCount = 0
  let zeroExitSidecarTermination: ContainerStateTerminated | undefined
  let latestStartedAt: string | undefined
  let abnormalState: ContainerStatusLike['state']
  let abnormalPodName: string | undefined
  let latestCrash: ContainerStateTerminated | undefined
  let crashPodName: string | undefined
  let latestCrashTs = -1

  for (const p of pods) {
    const pName = p.metadata?.name
    const list = isInit ? (p.status?.initContainerStatuses ?? []) : (p.status?.containerStatuses ?? [])
    const cs = list.find((s) => s.name === containerName)
    if (!cs) continue
    matchedCount++
    totalRestarts += cs.restartCount ?? 0
    if ((!isInit || isSidecar) && !cs.ready) allReady = false

    const st = cs.state
    if (st?.waiting) {
      if (!abnormalState && (!isInit || st.waiting.reason !== 'PodInitializing')) {
        abnormalState = { waiting: st.waiting }
        abnormalPodName = pName
      }
    } else if (st?.terminated) {
      const code = st.terminated.exitCode ?? 0
      if (code !== 0) {
        if (!abnormalState) {
          abnormalState = { terminated: st.terminated }
          abnormalPodName = pName
        }
      } else if (isSidecar) {
        zeroExitSidecarTermination = st.terminated
      } else if (isInit) {
        completedInitCount++
      }
    } else if (st?.running) {
      if (isSidecar && !cs.started) allStarted = false
      runningCount++
      if (st.running.startedAt && (!latestStartedAt || st.running.startedAt > latestStartedAt)) {
        latestStartedAt = st.running.startedAt
      }
    }

    const lt = cs.lastState?.terminated
    if (lt) {
      const t = lt.finishedAt ? new Date(lt.finishedAt).getTime() : 0
      if (t >= latestCrashTs) {
        latestCrashTs = t
        latestCrash = lt
        crashPodName = pName
      }
    }
  }

  if (matchedCount === 0) return {}

  let state: ContainerStatusLike['state']
  if (abnormalState) {
    state = abnormalState
  } else if (isInit && !isSidecar && completedInitCount === matchedCount) {
    state = { terminated: { exitCode: 0, reason: 'Completed' } }
  } else if (runningCount > 0) {
    state = { running: { startedAt: latestStartedAt } }
  } else if (zeroExitSidecarTermination) {
    state = { terminated: zeroExitSidecarTermination }
  }

  return {
    status: {
      name: containerName,
      ready: isInit && !isSidecar ? completedInitCount === matchedCount : allReady,
      ...(isSidecar ? { started: allStarted } : {}),
      restartCount: totalRestarts,
      state,
      lastState: latestCrash ? { terminated: latestCrash } : undefined,
    },
    targetPodName: abnormalPodName ?? crashPodName,
  }
}

// ===== 存储卷与容器挂载拓扑解析 =====
export interface VolumeMountRef {
  container: string
  isInit: boolean
  mountPath: string
  subPath?: string
  readOnly: boolean
}

export interface VolumeDiag {
  name: string
  type: 'PVC' | 'ConfigMap' | 'Secret' | 'emptyDir' | 'hostPath' | 'projected' | 'downwardAPI' | 'CSI' | 'volumeClaimTemplate' | '其他'
  source: string
  detail?: string
  linkTo?: string
  mounts: VolumeMountRef[]
}

export function extractVolumesDiag(podSpec: any, namespace: string, stsVct?: any[]): VolumeDiag[] {
  const byName = new Map<string, VolumeDiag>()
  const nsEnc = encodeURIComponent(namespace)

  for (const v of Array.isArray(podSpec?.volumes) ? podSpec.volumes : []) {
    const name = v.name ?? '—'
    let type: VolumeDiag['type'] = '其他'
    let source = '—'
    let detail: string | undefined
    let linkTo: string | undefined

    if (v.persistentVolumeClaim) {
      type = 'PVC'
      source = v.persistentVolumeClaim.claimName ?? '—'
      detail = v.persistentVolumeClaim.readOnly ? 'readOnly' : undefined
      linkTo = '/storage/persistentvolumeclaims'
    } else if (v.configMap) {
      type = 'ConfigMap'
      source = v.configMap.name ?? '—'
      const itemsCount = Array.isArray(v.configMap.items) ? v.configMap.items.length : 0
      detail = [
        v.configMap.defaultMode != null ? `mode=${v.configMap.defaultMode.toString(8)}` : '',
        itemsCount > 0 ? `${itemsCount} 项键映射` : '',
        v.configMap.optional ? 'optional' : '',
      ]
        .filter(Boolean)
        .join(' · ') || undefined
      if (v.configMap.name && namespace) {
        linkTo = `/config/configmap/${nsEnc}/${encodeURIComponent(v.configMap.name)}`
      }
    } else if (v.secret) {
      type = 'Secret'
      source = v.secret.secretName ?? '—'
      const itemsCount = Array.isArray(v.secret.items) ? v.secret.items.length : 0
      detail = [
        v.secret.defaultMode != null ? `mode=${v.secret.defaultMode.toString(8)}` : '',
        itemsCount > 0 ? `${itemsCount} 项键映射` : '',
        v.secret.optional ? 'optional' : '',
      ]
        .filter(Boolean)
        .join(' · ') || undefined
      if (v.secret.secretName && namespace) {
        linkTo = `/config/secret/${nsEnc}/${encodeURIComponent(v.secret.secretName)}`
      }
    } else if (v.emptyDir) {
      type = 'emptyDir'
      source = v.emptyDir.medium || '节点临时目录 (Disk)'
      detail = v.emptyDir.sizeLimit ? `上限 ${v.emptyDir.sizeLimit}` : undefined
    } else if (v.hostPath) {
      type = 'hostPath'
      source = v.hostPath.path ?? '—'
      detail = v.hostPath.type ? `type=${v.hostPath.type}` : undefined
    } else if (v.projected) {
      type = 'projected'
      const srcs = Array.isArray(v.projected.sources) ? v.projected.sources : []
      const kinds = srcs
        .map((s: any) =>
          s.serviceAccountToken
            ? 'serviceAccountToken'
            : s.configMap
              ? `configMap:${s.configMap.name}`
              : s.secret
                ? `secret:${s.secret.name}`
                : s.downwardAPI
                  ? 'downwardAPI'
                  : 'source',
        )
        .join(', ')
      source = kinds || '投射卷'
    } else if (v.downwardAPI) {
      type = 'downwardAPI'
      source = 'Pod 元数据向下投射'
    } else if (v.csi) {
      type = 'CSI'
      source = v.csi.driver ?? 'CSI'
    }

    byName.set(name, { name, type, source, detail, linkTo, mounts: [] })
  }

  for (const t of Array.isArray(stsVct) ? stsVct : []) {
    const name = t.metadata?.name ?? ''
    if (!name || byName.has(name)) continue
    const storage = t.spec?.resources?.requests?.storage ?? ''
    const sc = t.spec?.storageClassName ?? ''
    const access = Array.isArray(t.spec?.accessModes) ? t.spec.accessModes.join(', ') : ''
    byName.set(name, {
      name,
      type: 'volumeClaimTemplate',
      source: `${name}-<pod-ordinal>`,
      detail: [storage, sc ? `SC:${sc}` : '', access].filter(Boolean).join(' · ') || undefined,
      linkTo: '/storage/persistentvolumeclaims',
      mounts: [],
    })
  }

  const allContainers: { c: any; isInit: boolean }[] = [
    ...(Array.isArray(podSpec?.initContainers) ? podSpec.initContainers.map((c: any) => ({ c, isInit: true })) : []),
    ...(Array.isArray(podSpec?.containers) ? podSpec.containers.map((c: any) => ({ c, isInit: false })) : []),
  ]

  for (const { c, isInit } of allContainers) {
    const cName = c.name ?? 'container'
    for (const m of Array.isArray(c.volumeMounts) ? c.volumeMounts : []) {
      const vName = m.name ?? ''
      if (!vName) continue
      let entry = byName.get(vName)
      if (!entry) {
        entry = {
          name: vName,
          type: '其他',
          source: '隐式挂载卷',
          mounts: [],
        }
        byName.set(vName, entry)
      }
      entry.mounts.push({
        container: cName,
        isInit,
        mountPath: m.mountPath ?? '',
        subPath: m.subPath,
        readOnly: Boolean(m.readOnly),
      })
    }
  }

  return Array.from(byName.values())
}
/* eslint-enable @typescript-eslint/no-explicit-any */

