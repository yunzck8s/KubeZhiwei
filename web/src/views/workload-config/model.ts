import * as yaml from 'js-yaml'
import {
  parseContainerPortRow,
  serializeContainerPortRows,
  type PortRow,
} from '../../lib/workloadPorts.ts'
import type {
  AffHard,
  AffSoft,
  Any,
  ContainerForm,
  DnsOptionRow,
  DnsPolicyType,
  EnvFromRow,
  EnvRow,
  Form,
  HostAliasRow,
  Kind,
  KV,
  LifecycleHookRow,
  MountRow,
  ProbeMode,
  ProbeRow,
  TolRow,
  VctRow,
  VolView,
} from './types.ts'

export function podSpecOf(wl: Any): Any {
  return wl?.spec?.template?.spec ?? {}
}

export function obj2kv(o: Record<string, string> | undefined): KV[] {
  return Object.entries(o ?? {}).map(([key, val]) => ({ key, val: String(val) }))
}

export function kv2obj(rows: KV[]): Record<string, string> {
  const o: Record<string, string> = {}
  for (const r of rows) if (r.key.trim()) o[r.key.trim()] = r.val
  return o
}

export function emptyProbe(): ProbeRow {
  return {
    mode: 'none',
    scheme: 'HTTP',
    path: '',
    port: '',
    command: '',
    service: '',
    delay: '',
    period: '',
    timeout: '',
    threshold: '',
    successThreshold: '',
    touched: false,
  }
}

export function parseProbe(p: Any): ProbeRow {
  if (!p) return emptyProbe()
  let mode: ProbeMode = 'none'
  let scheme: 'HTTP' | 'HTTPS' = 'HTTP'
  let path = ''
  let port = ''
  let command = ''
  let service = ''
  if (p.httpGet) {
    mode = 'httpGet'
    scheme = String(p.httpGet.scheme ?? 'HTTP').toUpperCase() === 'HTTPS' ? 'HTTPS' : 'HTTP'
    path = p.httpGet.path ?? '/'
    port = p.httpGet.port != null ? String(p.httpGet.port) : ''
  } else if (p.tcpSocket) {
    mode = 'tcpSocket'
    port = p.tcpSocket.port != null ? String(p.tcpSocket.port) : ''
  } else if (p.exec) {
    mode = 'exec'
    command = (p.exec.command ?? []).join('\n')
  } else if (p.grpc) {
    mode = 'grpc'
    port = p.grpc.port != null ? String(p.grpc.port) : ''
    service = p.grpc.service ?? ''
  }
  return {
    mode,
    scheme,
    path,
    port,
    command,
    service,
    delay: p.initialDelaySeconds != null ? String(p.initialDelaySeconds) : '',
    period: p.periodSeconds != null ? String(p.periodSeconds) : '',
    timeout: p.timeoutSeconds != null ? String(p.timeoutSeconds) : '',
    threshold: p.failureThreshold != null ? String(p.failureThreshold) : '',
    successThreshold: p.successThreshold != null ? String(p.successThreshold) : '',
    touched: false,
    raw: p,
  }
}

export function buildProbe(p: ProbeRow): Any {
  if (p.mode === 'none') return null
  if (!p.touched && p.raw) return structuredClone(p.raw)

  const base: Any = p.raw ? structuredClone(p.raw) : {}
  delete base.httpGet
  delete base.tcpSocket
  delete base.exec
  delete base.grpc

  if (p.mode === 'httpGet') {
    const prevHttp = p.raw?.httpGet ? structuredClone(p.raw.httpGet) : {}
    base.httpGet = {
      ...prevHttp,
      path: p.path.trim() || '/',
      port: Number(p.port) || p.port.trim() || 80,
      ...(p.scheme === 'HTTPS' || prevHttp.scheme ? { scheme: p.scheme } : {}),
    }
  } else if (p.mode === 'tcpSocket') {
    const prevTcp = p.raw?.tcpSocket ? structuredClone(p.raw.tcpSocket) : {}
    base.tcpSocket = {
      ...prevTcp,
      port: Number(p.port) || p.port.trim() || 80,
    }
  } else if (p.mode === 'exec') {
    const cmd = p.command
      .split('\n')
      .map((s) => s.trimEnd())
      .filter((s) => s.length > 0)
    if (cmd.length === 0) return null
    base.exec = { command: cmd }
  } else if (p.mode === 'grpc') {
    base.grpc = {
      port: Number(p.port) || 9090,
      ...(p.service.trim() ? { service: p.service.trim() } : {}),
    }
  }

  if (p.delay.trim()) base.initialDelaySeconds = Number(p.delay)
  else delete base.initialDelaySeconds
  if (p.period.trim()) base.periodSeconds = Number(p.period)
  else delete base.periodSeconds
  if (p.timeout.trim()) base.timeoutSeconds = Number(p.timeout)
  else delete base.timeoutSeconds
  if (p.threshold.trim()) base.failureThreshold = Number(p.threshold)
  else delete base.failureThreshold
  if (p.successThreshold.trim()) base.successThreshold = Number(p.successThreshold)
  else delete base.successThreshold

  return base
}

export function parseLifecycleHook(h: Any): LifecycleHookRow {
  if (!h) return { mode: 'none', command: '', path: '', port: '', scheme: 'HTTP' }
  if (h.exec) {
    return {
      mode: 'exec',
      command: (h.exec.command ?? []).join('\n'),
      path: '',
      port: '',
      scheme: 'HTTP',
      raw: h,
    }
  }
  if (h.httpGet) {
    return {
      mode: 'httpGet',
      command: '',
      path: h.httpGet.path ?? '/',
      port: h.httpGet.port != null ? String(h.httpGet.port) : '',
      scheme: String(h.httpGet.scheme ?? 'HTTP').toUpperCase() === 'HTTPS' ? 'HTTPS' : 'HTTP',
      raw: h,
    }
  }
  if (h.tcpSocket) {
    return {
      mode: 'tcpSocket',
      command: '',
      path: '',
      port: h.tcpSocket.port != null ? String(h.tcpSocket.port) : '',
      scheme: 'HTTP',
      raw: h,
    }
  }
  return { mode: 'none', command: '', path: '', port: '', scheme: 'HTTP', raw: h }
}

export function buildLifecycleHook(h: LifecycleHookRow): Any {
  if (h.mode === 'none') return null
  if (h.mode === 'exec') {
    const cmd = h.command
      .split('\n')
      .map((s) => s.trimEnd())
      .filter((s) => s.length > 0)
    if (cmd.length === 0) return null
    return { exec: { command: cmd } }
  }
  if (h.mode === 'httpGet') {
    const prevHttp = h.raw?.httpGet ? structuredClone(h.raw.httpGet) : {}
    return {
      httpGet: {
        ...prevHttp,
        path: h.path.trim() || '/',
        port: Number(h.port) || h.port.trim() || 80,
        ...(h.scheme === 'HTTPS' || prevHttp.scheme ? { scheme: h.scheme } : {}),
      },
    }
  }
  if (h.mode === 'tcpSocket') {
    return {
      tcpSocket: {
        port: Number(h.port) || h.port.trim() || 80,
      },
    }
  }
  return null
}

export function parseContainer(c: Any, isInit: boolean, idx: number): ContainerForm {
  const env: EnvRow[] = (c.env ?? []).map((e: Any): EnvRow => {
    if (e.valueFrom?.fieldRef) {
      return { name: e.name ?? '', type: 'fieldRef', value: e.valueFrom.fieldRef.fieldPath ?? '', refName: '', refKey: '', raw: e }
    }
    if (e.valueFrom?.configMapKeyRef) {
      return {
        name: e.name ?? '',
        type: 'configMapKeyRef',
        value: '',
        refName: e.valueFrom.configMapKeyRef.name ?? '',
        refKey: e.valueFrom.configMapKeyRef.key ?? '',
        raw: e,
      }
    }
    if (e.valueFrom?.secretKeyRef) {
      return {
        name: e.name ?? '',
        type: 'secretKeyRef',
        value: '',
        refName: e.valueFrom.secretKeyRef.name ?? '',
        refKey: e.valueFrom.secretKeyRef.key ?? '',
        raw: e,
      }
    }
    return { name: e.name ?? '', type: 'value', value: e.value ?? '', refName: '', refKey: '', raw: e }
  })
  const envFrom: EnvFromRow[] = (c.envFrom ?? []).map((f: Any): EnvFromRow =>
    f.secretRef
      ? { kind: 'Secret', name: f.secretRef.name ?? '', prefix: f.prefix ?? '', raw: f }
      : { kind: 'ConfigMap', name: f.configMapRef?.name ?? '', prefix: f.prefix ?? '', raw: f },
  )
  const ports: PortRow[] = (c.ports ?? []).map(parseContainerPortRow)
  const mounts: MountRow[] = (c.volumeMounts ?? []).map((m: Any): MountRow => ({
    name: m.name ?? '',
    path: m.mountPath ?? '',
    subPath: m.subPath ?? '',
    readOnly: !!m.readOnly,
    raw: m,
  }))
  const rawCmd = Array.isArray(c.command) ? c.command.map(String) : undefined
  const rawArgs = Array.isArray(c.args) ? c.args.map(String) : undefined

  return {
    name: c.name ?? (isInit ? `init-${idx}` : `container-${idx}`),
    isInit,
    restartPolicy: typeof c.restartPolicy === 'string' ? c.restartPolicy : undefined,
    image: c.image ?? '',
    pullPolicy: c.imagePullPolicy ?? 'IfNotPresent',
    rawPullPolicy: c.imagePullPolicy,
    command: (rawCmd ?? []).join('\n'),
    rawCommand: rawCmd,
    args: (rawArgs ?? []).join('\n'),
    rawArgs,
    ports,
    reqCpu: c.resources?.requests?.cpu != null ? String(c.resources.requests.cpu) : '',
    reqMem: c.resources?.requests?.memory != null ? String(c.resources.requests.memory) : '',
    limCpu: c.resources?.limits?.cpu != null ? String(c.resources.limits.cpu) : '',
    limMem: c.resources?.limits?.memory != null ? String(c.resources.limits.memory) : '',
    env,
    envFrom,
    startup: parseProbe(c.startupProbe),
    liveness: parseProbe(c.livenessProbe),
    readiness: parseProbe(c.readinessProbe),
    postStart: parseLifecycleHook(c.lifecycle?.postStart),
    preStop: parseLifecycleHook(c.lifecycle?.preStop),
    lifecycleTouched: false,
    mounts,
  }
}

export function applyContainerToRaw(c: Any, cf: ContainerForm) {
  c.name = cf.name
  c.image = cf.image
  if (cf.isInit && cf.restartPolicy) {
    c.restartPolicy = cf.restartPolicy
  } else {
    delete c.restartPolicy
  }
  if (cf.rawPullPolicy !== undefined || cf.pullPolicy !== 'IfNotPresent') {
    c.imagePullPolicy = cf.pullPolicy
  }

  if (cf.rawCommand && cf.command === cf.rawCommand.join('\n')) {
    c.command = [...cf.rawCommand]
  } else {
    const cmdLines = cf.command
      .split('\n')
      .map((s) => s.trimEnd())
      .filter((s) => s.length > 0)
    if (cmdLines.length) c.command = cmdLines
    else delete c.command
  }
  if (cf.rawArgs && cf.args === cf.rawArgs.join('\n')) {
    c.args = [...cf.rawArgs]
  } else {
    const args = cf.args
      .split('\n')
      .map((s) => s.trimEnd())
      .filter((s) => s.length > 0)
    if (args.length) c.args = args
    else delete c.args
  }

  const ports = serializeContainerPortRows(cf.ports)
  if (ports.length) c.ports = ports
  else delete c.ports

  const req: Any = { ...(c.resources?.requests ?? {}) }
  if (cf.reqCpu.trim()) req.cpu = cf.reqCpu.trim()
  else delete req.cpu
  if (cf.reqMem.trim()) req.memory = cf.reqMem.trim()
  else delete req.memory

  const lim: Any = { ...(c.resources?.limits ?? {}) }
  if (cf.limCpu.trim()) lim.cpu = cf.limCpu.trim()
  else delete lim.cpu
  if (cf.limMem.trim()) lim.memory = cf.limMem.trim()
  else delete lim.memory

  const res: Any = { ...(c.resources ?? {}) }
  if (Object.keys(req).length) res.requests = req
  else delete res.requests
  if (Object.keys(lim).length) res.limits = lim
  else delete res.limits
  if (Object.keys(res).length) c.resources = res
  else delete c.resources

  const env = cf.env
    .filter((e) => e.name.trim())
    .map((e) => {
      // 若原始为 resourceFieldRef 等特殊 valueFrom 且用户未改动类型与值，保留原对象
      if (e.raw?.valueFrom && !e.raw.valueFrom.fieldRef && !e.raw.valueFrom.configMapKeyRef && !e.raw.valueFrom.secretKeyRef && e.type === 'value' && !e.value) {
        return { ...structuredClone(e.raw), name: e.name.trim() }
      }
      if (e.type === 'fieldRef') {
        const prevFieldRef = e.raw?.valueFrom?.fieldRef ? structuredClone(e.raw.valueFrom.fieldRef) : {}
        return { name: e.name.trim(), valueFrom: { fieldRef: { ...prevFieldRef, fieldPath: e.value.trim() || 'status.podIP' } } }
      }
      if (e.type === 'configMapKeyRef') {
        const prevCmRef = e.raw?.valueFrom?.configMapKeyRef ? structuredClone(e.raw.valueFrom.configMapKeyRef) : {}
        return {
          name: e.name.trim(),
          valueFrom: { configMapKeyRef: { ...prevCmRef, name: e.refName.trim(), key: e.refKey.trim() } },
        }
      }
      if (e.type === 'secretKeyRef') {
        const prevSecRef = e.raw?.valueFrom?.secretKeyRef ? structuredClone(e.raw.valueFrom.secretKeyRef) : {}
        return {
          name: e.name.trim(),
          valueFrom: { secretKeyRef: { ...prevSecRef, name: e.refName.trim(), key: e.refKey.trim() } },
        }
      }
      return { name: e.name.trim(), value: e.value }
    })
  if (env.length) c.env = env
  else delete c.env

  const envFrom = cf.envFrom
    .filter((x) => x.name.trim())
    .map((x) => {
      const base = x.raw ? structuredClone(x.raw) : {}
      if (x.kind === 'Secret') {
        const prevSec = base.secretRef ? structuredClone(base.secretRef) : {}
        delete base.configMapRef
        base.secretRef = { ...prevSec, name: x.name.trim() }
      } else {
        const prevCm = base.configMapRef ? structuredClone(base.configMapRef) : {}
        delete base.secretRef
        base.configMapRef = { ...prevCm, name: x.name.trim() }
      }
      if (x.prefix.trim()) base.prefix = x.prefix.trim()
      else delete base.prefix
      return base
    })
  if (envFrom.length) c.envFrom = envFrom
  else delete c.envFrom

  const allowRuntimeFeatures = !cf.isInit || cf.restartPolicy === 'Always'
  if (allowRuntimeFeatures) {
    const sp = buildProbe(cf.startup)
    if (sp) c.startupProbe = sp
    else delete c.startupProbe
    const lp = buildProbe(cf.liveness)
    if (lp) c.livenessProbe = lp
    else delete c.livenessProbe
    const rp = buildProbe(cf.readiness)
    if (rp) c.readinessProbe = rp
    else delete c.readinessProbe

    if (cf.lifecycleTouched) {
      const post = buildLifecycleHook(cf.postStart)
      const pre = buildLifecycleHook(cf.preStop)
      const lc: Any = {}
      if (post) lc.postStart = post
      if (pre) lc.preStop = pre
      if (Object.keys(lc).length) c.lifecycle = lc
      else delete c.lifecycle
    }
  } else {
    delete c.startupProbe
    delete c.livenessProbe
    delete c.readinessProbe
    delete c.lifecycle
  }

  const mounts = cf.mounts
    .filter((m) => m.name.trim() && m.path.trim())
    .map((m) => {
      const base = m.raw ? structuredClone(m.raw) : {}
      base.name = m.name.trim()
      base.mountPath = m.path.trim()
      if (m.subPath.trim()) base.subPath = m.subPath.trim()
      else delete base.subPath
      if (m.readOnly) base.readOnly = true
      else delete base.readOnly
      return base
    })
  if (mounts.length) c.volumeMounts = mounts
  else delete c.volumeMounts
}

export function volType(v: Any): { type: string; source: string } {
  if (v.configMap) return { type: 'configMap', source: v.configMap.name ?? '' }
  if (v.secret) return { type: 'secret', source: v.secret.secretName ?? '' }
  if (v.persistentVolumeClaim) return { type: 'pvc', source: v.persistentVolumeClaim.claimName ?? '' }
  if (v.emptyDir) return { type: 'emptyDir', source: v.emptyDir.medium ? `${v.emptyDir.medium}${v.emptyDir.sizeLimit ? ' · ' + v.emptyDir.sizeLimit : ''}` : '默认' }
  if (v.hostPath) return { type: 'hostPath', source: v.hostPath.path ?? '' }
  if (v.projected) return { type: 'projected', source: '投射卷' }
  if (v.downwardAPI) return { type: 'downwardAPI', source: 'downwardAPI' }
  return { type: '其他', source: '' }
}

/**
 * 将原始工作负载对象解析为配置表单状态。
 * 注意：`form.containers` 始终将业务容器 (`spec.containers`) 排在前、Init 容器 (`spec.initContainers`) 排在后，
 * 使进入「容器配置」页签时默认聚焦首个业务容器；`buildYaml` 通过 `isInit` 标志拆回各自数组。
 */
export function initForm(wl: Any, kind: Kind): Form {
  const ps = podSpecOf(wl)
  const mainList: Any[] = Array.isArray(ps.containers) && ps.containers.length > 0 ? ps.containers : [{}]
  const initList: Any[] = Array.isArray(ps.initContainers) ? ps.initContainers : []
  const containers: ContainerForm[] = [
    ...mainList.map((c, idx) => parseContainer(c, false, idx)),
    ...initList.map((c, idx) => parseContainer(c, true, idx)),
  ]

  const volumes: VolView[] = (ps.volumes ?? []).map((v: Any): VolView => {
    const t = volType(v)
    return { name: v.name ?? '', type: t.type, source: t.source, raw: v }
  })
  const vct: VctRow[] =
    kind === 'statefulset'
      ? (wl?.spec?.volumeClaimTemplates ?? []).map((t: Any, idx: number): VctRow => ({
          name: t.metadata?.name ?? '',
          access: (t.spec?.accessModes ?? []).join(', '),
          size: t.spec?.resources?.requests?.storage != null ? String(t.spec.resources.requests.storage) : '',
          sc: t.spec?.storageClassName ?? '',
          idx,
        }))
      : []

  const stratObj = kind === 'deployment' ? wl?.spec?.strategy : wl?.spec?.updateStrategy
  const strategyType = stratObj?.type ?? 'RollingUpdate'
  const ru = stratObj?.rollingUpdate ?? {}

  const required = ps.affinity?.nodeAffinity?.requiredDuringSchedulingIgnoredDuringExecution
  const affHard: AffHard[] = []
  ;(required?.nodeSelectorTerms ?? []).forEach((term: Any, termIdx: number) => {
    for (const m of term.matchExpressions ?? []) {
      affHard.push({
        termIdx,
        key: m.key ?? '',
        op: m.operator ?? 'In',
        values: (m.values ?? []).join(', '),
      })
    }
  })
  const affSoft: AffSoft[] = []
  ;(ps.affinity?.nodeAffinity?.preferredDuringSchedulingIgnoredDuringExecution ?? []).forEach((p: Any, termIdx: number) => {
    const weight = p.weight != null ? String(p.weight) : '10'
    for (const m of p.preference?.matchExpressions ?? []) {
      affSoft.push({
        termIdx,
        weight,
        key: m.key ?? '',
        op: m.operator ?? 'In',
        values: (m.values ?? []).join(', '),
      })
    }
  })
  const tolerations: TolRow[] = (ps.tolerations ?? []).map((t: Any): TolRow => ({
    key: t.key ?? '',
    op: t.operator ?? 'Equal',
    value: t.value ?? '',
    effect: t.effect ?? '',
    tolerationSeconds: t.tolerationSeconds != null ? String(t.tolerationSeconds) : '',
    raw: t,
  }))

  const rawDnsPolicy = ps.dnsPolicy as DnsPolicyType | undefined
  const dnsPolicy: DnsPolicyType =
    rawDnsPolicy && ['ClusterFirst', 'ClusterFirstWithHostNet', 'Default', 'None'].includes(rawDnsPolicy)
      ? rawDnsPolicy
      : 'ClusterFirst'

  const dnsCfg = ps.dnsConfig ?? {}
  const dnsNameservers: string[] = Array.isArray(dnsCfg.nameservers) ? dnsCfg.nameservers.map(String) : []
  const dnsSearches: string[] = Array.isArray(dnsCfg.searches) ? dnsCfg.searches.map(String) : []
  const dnsOptions: DnsOptionRow[] = Array.isArray(dnsCfg.options)
    ? dnsCfg.options.map((o: Any) => ({ name: o.name ?? '', value: o.value != null ? String(o.value) : '' }))
    : []
  const hasDnsConfig = dnsNameservers.length > 0 || dnsSearches.length > 0 || dnsOptions.length > 0

  const hostAliases: HostAliasRow[] = Array.isArray(ps.hostAliases)
    ? ps.hostAliases.map((h: Any) => ({
        ip: h.ip ?? '',
        hostnames: Array.isArray(h.hostnames) ? h.hostnames.join(', ') : '',
      }))
    : []

  const matchLabelsObj: Record<string, string> = wl?.spec?.selector?.matchLabels ?? {}
  const selectorKeySet = new Set(Object.keys(matchLabelsObj))
  const rawPodLabelsObj: Record<string, string> = {
    ...(wl?.spec?.template?.metadata?.labels ?? {}),
    ...matchLabelsObj,
  }
  const podLabels: KV[] = obj2kv(rawPodLabelsObj).map((kv) =>
    selectorKeySet.has(kv.key) ? { ...kv, locked: true } : kv,
  )

  return {
    replicas: wl?.spec?.replicas ?? 0,
    strategyType,
    maxSurge: ru.maxSurge != null ? String(ru.maxSurge) : '',
    maxUnavailable: ru.maxUnavailable != null ? String(ru.maxUnavailable) : '',
    partition: ru.partition != null ? String(ru.partition) : '',
    minReadySeconds: wl?.spec?.minReadySeconds != null ? String(wl.spec.minReadySeconds) : '',
    revisionHistoryLimit: wl?.spec?.revisionHistoryLimit != null ? String(wl.spec.revisionHistoryLimit) : '',
    progressDeadlineSeconds: wl?.spec?.progressDeadlineSeconds != null ? String(wl.spec.progressDeadlineSeconds) : '',
    vct,
    hostNetwork: Boolean(ps.hostNetwork),
    dnsPolicy,
    dnsPolicyAutoHint: '',
    dnsConfigExpanded: dnsPolicy === 'None' || hasDnsConfig,
    dnsNameservers,
    dnsSearches,
    dnsOptions,
    hostAliases,
    nodeName: ps.nodeName ?? '',
    terminationGracePeriodSeconds: ps.terminationGracePeriodSeconds != null ? String(ps.terminationGracePeriodSeconds) : '',
    pullSecrets: (ps.imagePullSecrets ?? []).map((s: Any) => s.name).filter(Boolean),
    nodeSelector: obj2kv(ps.nodeSelector),
    affHard,
    affSoft,
    affinityTouched: false,
    tolerations,
    tolerationsTouched: false,
    containers,
    volumes,
    labels: obj2kv(wl?.metadata?.labels),
    annotations: obj2kv(wl?.metadata?.annotations),
    podLabels,
    podAnnotations: obj2kv(wl?.spec?.template?.metadata?.annotations),
  }
}

// 把 form 合并进原始对象的深拷贝，保持未修改高级字段原样不丢失，返回 YAML 文本
export function buildYaml(wl: Any, kind: Kind, f: Form): string {
  const d: Any = structuredClone(wl)
  d.spec = d.spec ?? {}
  d.spec.template = d.spec.template ?? {}
  d.spec.template.spec = d.spec.template.spec ?? {}
  const ps: Any = d.spec.template.spec

  // 1. 控制器策略
  if (kind !== 'daemonset') d.spec.replicas = f.replicas
  if (f.minReadySeconds.trim()) d.spec.minReadySeconds = Number(f.minReadySeconds)
  else delete d.spec.minReadySeconds
  if (f.revisionHistoryLimit.trim()) d.spec.revisionHistoryLimit = Number(f.revisionHistoryLimit)
  else delete d.spec.revisionHistoryLimit
  if (kind === 'deployment') {
    if (f.progressDeadlineSeconds.trim()) d.spec.progressDeadlineSeconds = Number(f.progressDeadlineSeconds)
    else delete d.spec.progressDeadlineSeconds
  }

  const stratKey = kind === 'deployment' ? 'strategy' : 'updateStrategy'
  const prevStrat = d.spec[stratKey] ? structuredClone(d.spec[stratKey]) : {}
  const ru: Any = prevStrat.rollingUpdate ? structuredClone(prevStrat.rollingUpdate) : {}
  if (kind === 'statefulset') {
    if (f.partition.trim()) ru.partition = Number(f.partition)
    else delete ru.partition
  } else {
    if (f.maxSurge.trim()) ru.maxSurge = numOrPct(f.maxSurge)
    else delete ru.maxSurge
    if (f.maxUnavailable.trim()) ru.maxUnavailable = numOrPct(f.maxUnavailable)
    else delete ru.maxUnavailable
  }
  const strat: Any = { ...prevStrat, type: f.strategyType }
  if (f.strategyType === 'RollingUpdate' && Object.keys(ru).length) strat.rollingUpdate = ru
  else delete strat.rollingUpdate
  d.spec[stratKey] = strat

  if (kind === 'statefulset' && Array.isArray(d.spec.volumeClaimTemplates)) {
    for (const row of f.vct) {
      const t = d.spec.volumeClaimTemplates[row.idx]
      if (!t) continue
      t.spec = t.spec ?? {}
      t.spec.resources = t.spec.resources ?? {}
      t.spec.resources.requests = t.spec.resources.requests ?? {}
      if (row.size.trim()) t.spec.resources.requests.storage = row.size.trim()
      if (row.sc.trim()) t.spec.storageClassName = row.sc.trim()
    }
  }

  // 2. 网络与 DNS
  if (f.hostNetwork) ps.hostNetwork = true
  else delete ps.hostNetwork

  if (ps.dnsPolicy !== undefined || f.dnsPolicy !== 'ClusterFirst') {
    ps.dnsPolicy = f.dnsPolicy
  }

  const nsClean = f.dnsNameservers.map((s) => s.trim()).filter(Boolean)
  const srchClean = f.dnsSearches.map((s) => s.trim()).filter(Boolean)
  const optClean = f.dnsOptions
    .filter((o) => o.name.trim())
    .map((o) => ({
      name: o.name.trim(),
      ...(o.value.trim() ? { value: o.value.trim() } : {}),
    }))
  if (nsClean.length > 0 || srchClean.length > 0 || optClean.length > 0) {
    const dnsConfig: Any = {}
    if (nsClean.length > 0) dnsConfig.nameservers = nsClean
    if (srchClean.length > 0) dnsConfig.searches = srchClean
    if (optClean.length > 0) dnsConfig.options = optClean
    ps.dnsConfig = dnsConfig
  } else {
    delete ps.dnsConfig
  }

  const aliasesClean = f.hostAliases
    .map((a) => ({
      ip: a.ip.trim(),
      hostnames: a.hostnames
        .split(/[\s,]+/)
        .map((h) => h.trim())
        .filter(Boolean),
    }))
    .filter((a) => a.ip && a.hostnames.length > 0)
  if (aliasesClean.length > 0) {
    ps.hostAliases = aliasesClean
  } else {
    delete ps.hostAliases
  }

  // 3. 调度与运行时
  if (f.nodeName.trim()) ps.nodeName = f.nodeName.trim()
  else delete ps.nodeName

  if (f.terminationGracePeriodSeconds.trim()) {
    ps.terminationGracePeriodSeconds = Number(f.terminationGracePeriodSeconds)
  } else {
    delete ps.terminationGracePeriodSeconds
  }

  const pullSecretsClean = f.pullSecrets.map((s) => s.trim()).filter(Boolean)
  if (pullSecretsClean.length > 0) {
    ps.imagePullSecrets = pullSecretsClean.map((name) => ({ name }))
  } else {
    delete ps.imagePullSecrets
  }

  const nsel = kv2obj(f.nodeSelector)
  if (Object.keys(nsel).length) ps.nodeSelector = nsel
  else delete ps.nodeSelector

  // 仅当用户修改过亲和性时才重写 nodeAffinity，保护原始多条件/matchFields 不丢失
  if (f.affinityTouched) {
    const affinity: Any = ps.affinity ? structuredClone(ps.affinity) : {}
    const origRequiredTerms: Any[] =
      ps.affinity?.nodeAffinity?.requiredDuringSchedulingIgnoredDuringExecution?.nodeSelectorTerms ?? []
    const origPreferredTerms: Any[] =
      ps.affinity?.nodeAffinity?.preferredDuringSchedulingIgnoredDuringExecution ?? []
    const na: Any = {}

    const hard = f.affHard.filter((r) => r.key.trim())
    const groupedHard = new Map<number, AffHard[]>()
    for (const r of hard) {
      const idx = r.termIdx ?? 0
      const list = groupedHard.get(idx) ?? []
      list.push(r)
      groupedHard.set(idx, list)
    }
    const hardTerms: Any[] = []
    for (const [tIdx, rows] of groupedHard.entries()) {
      const origTerm = origRequiredTerms[tIdx]
      const termObj: Any = {}
      if (origTerm?.matchFields) termObj.matchFields = structuredClone(origTerm.matchFields)
      termObj.matchExpressions = rows.map((r) => buildExpr(r.key, r.op, r.values))
      hardTerms.push(termObj)
    }
    // 保留仅包含 matchFields（无 matchExpressions）的原始硬亲和 term
    origRequiredTerms.forEach((origTerm: Any, tIdx: number) => {
      if (!groupedHard.has(tIdx) && (!origTerm?.matchExpressions || origTerm.matchExpressions.length === 0) && origTerm?.matchFields?.length) {
        hardTerms.push({ matchFields: structuredClone(origTerm.matchFields) })
      }
    })
    if (hardTerms.length > 0) {
      na.requiredDuringSchedulingIgnoredDuringExecution = { nodeSelectorTerms: hardTerms }
    }

    const soft = f.affSoft.filter((r) => r.key.trim())
    const groupedSoft = new Map<number, AffSoft[]>()
    soft.forEach((r, idx) => {
      const tIdx = r.termIdx ?? idx
      const list = groupedSoft.get(tIdx) ?? []
      list.push(r)
      groupedSoft.set(tIdx, list)
    })
    const softTerms: Any[] = []
    for (const [tIdx, rows] of groupedSoft.entries()) {
      const origPref = origPreferredTerms[tIdx]
      const preference: Any = {}
      if (origPref?.preference?.matchFields) {
        preference.matchFields = structuredClone(origPref.preference.matchFields)
      }
      preference.matchExpressions = rows.map((r) => buildExpr(r.key, r.op, r.values))
      softTerms.push({
        weight: Math.min(100, Math.max(1, Number(rows[0].weight) || 10)),
        preference,
      })
    }
    // 保留仅包含 preference.matchFields（无 matchExpressions）的原始软亲和项
    origPreferredTerms.forEach((origPref: Any, tIdx: number) => {
      if (
        !groupedSoft.has(tIdx) &&
        (!origPref?.preference?.matchExpressions || origPref.preference.matchExpressions.length === 0) &&
        origPref?.preference?.matchFields?.length
      ) {
        softTerms.push(structuredClone(origPref))
      }
    })
    if (softTerms.length > 0) {
      na.preferredDuringSchedulingIgnoredDuringExecution = softTerms
    }

    if (Object.keys(na).length > 0) {
      affinity.nodeAffinity = na
      ps.affinity = affinity
    } else if (affinity.nodeAffinity) {
      delete affinity.nodeAffinity
      if (Object.keys(affinity).length > 0) ps.affinity = affinity
      else delete ps.affinity
    }
  }

  if (f.tolerationsTouched) {
    const tols = f.tolerations
      .filter((t) => t.key.trim() || t.op === 'Exists')
      .map((t) => {
        const base = t.raw ? structuredClone(t.raw) : {}
        if (t.key.trim()) base.key = t.key.trim()
        else delete base.key
        base.operator = t.op
        if (t.op === 'Equal' && t.value.trim()) base.value = t.value.trim()
        else delete base.value
        if (t.effect) base.effect = t.effect
        else delete base.effect
        if (t.tolerationSeconds.trim()) base.tolerationSeconds = Number(t.tolerationSeconds)
        else delete base.tolerationSeconds
        return base
      })
    if (tols.length) ps.tolerations = tols
    else delete ps.tolerations
  }

  // 4. 容器与卷
  const mainForms = f.containers.filter((c) => !c.isInit)
  const initForms = f.containers.filter((c) => c.isInit)

  ps.containers = mainForms.map((cf, i) => {
    const rawC = ps.containers?.[i] ?? {}
    applyContainerToRaw(rawC, cf)
    return rawC
  })
  if (initForms.length > 0) {
    ps.initContainers = initForms.map((cf, i) => {
      const rawC = ps.initContainers?.[i] ?? {}
      applyContainerToRaw(rawC, cf)
      return rawC
    })
  }

  const keptVolNames = new Set(f.volumes.map((v) => v.name))
  const vols = (ps.volumes ?? []).filter((v: Any) => keptVolNames.has(v.name))
  if (vols.length) ps.volumes = vols
  else delete ps.volumes

  // 5. 标签与注解（控制器级 + Pod 模板级，强制保护 selector.matchLabels）
  d.metadata = d.metadata ?? {}
  const labels = kv2obj(f.labels)
  if (Object.keys(labels).length) d.metadata.labels = labels
  else delete d.metadata.labels

  const annotations = kv2obj(f.annotations)
  if (Object.keys(annotations).length) d.metadata.annotations = annotations
  else delete d.metadata.annotations

  d.spec.template.metadata = d.spec.template.metadata ?? {}
  const matchLabels: Record<string, string> = d.spec?.selector?.matchLabels ?? {}
  const podLabels = { ...kv2obj(f.podLabels), ...matchLabels }
  if (Object.keys(podLabels).length) d.spec.template.metadata.labels = podLabels
  else delete d.spec.template.metadata.labels

  const podAnnotations = kv2obj(f.podAnnotations)
  if (Object.keys(podAnnotations).length) d.spec.template.metadata.annotations = podAnnotations
  else delete d.spec.template.metadata.annotations

  return yaml.dump(d, { noRefs: true, lineWidth: -1 })
}

function numOrPct(s: string): number | string {
  if (s.includes('%')) return s
  const n = Number(s)
  return Number.isNaN(n) ? s : n
}

function buildExpr(key: string, op: string, values: string): Any {
  const e: Any = { key: key.trim(), operator: op }
  if (op === 'In' || op === 'NotIn' || op === 'Gt' || op === 'Lt') {
    const vals = values
      .split(',')
      .map((v) => v.trim())
      .filter(Boolean)
    if (vals.length) e.values = vals
  }
  return e
}
