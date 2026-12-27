import type { PortRow } from '../../lib/workloadPorts.ts'

export type Kind = 'deployment' | 'statefulset' | 'daemonset'
export type SectionKey = 'controller' | 'network' | 'scheduling' | 'containers' | 'metadata'

/* eslint-disable @typescript-eslint/no-explicit-any */
export type Any = any
/* eslint-enable @typescript-eslint/no-explicit-any */

export interface WorkloadConfigProps {
  wl: Any
  kind: Kind
  cluster: string
  busy: boolean
  onApplyYaml: (yamlText: string) => Promise<boolean> | void
  onNavigateTab?: (tab: string) => void
  onOpenScale?: () => void
}

// ---- 表单行类型 ----
export type EnvType = 'value' | 'fieldRef' | 'configMapKeyRef' | 'secretKeyRef'
export interface EnvRow {
  name: string
  type: EnvType
  value: string
  refName: string
  refKey: string
  raw?: Any
}
export interface EnvFromRow {
  kind: 'ConfigMap' | 'Secret'
  name: string
  prefix: string
  raw?: Any
}
export interface KV {
  key: string
  val: string
  locked?: boolean
}

export type ProbeMode = 'none' | 'httpGet' | 'tcpSocket' | 'exec' | 'grpc'
export interface ProbeRow {
  mode: ProbeMode
  scheme: 'HTTP' | 'HTTPS'
  path: string
  port: string
  command: string
  service: string
  delay: string
  period: string
  timeout: string
  threshold: string
  successThreshold: string
  touched?: boolean
  raw?: Any
}

export type LifecycleMode = 'none' | 'exec' | 'httpGet' | 'tcpSocket'
export interface LifecycleHookRow {
  mode: LifecycleMode
  command: string
  path: string
  port: string
  scheme: 'HTTP' | 'HTTPS'
  raw?: Any
}

export interface MountRow {
  name: string
  path: string
  subPath: string
  readOnly: boolean
  raw?: Any
}
export interface VolView {
  name: string
  type: string
  source: string
  raw: Any
}
export interface VctRow {
  name: string
  access: string
  size: string
  sc: string
  idx: number
}
export interface AffHard {
  termIdx: number
  key: string
  op: string
  values: string
}
export interface AffSoft {
  termIdx: number
  weight: string
  key: string
  values: string
  op: string
}
export interface TolRow {
  key: string
  op: string
  value: string
  effect: string
  tolerationSeconds: string
  raw?: Any
}
export interface DnsOptionRow {
  name: string
  value: string
}
export interface HostAliasRow {
  ip: string
  hostnames: string
}

export interface ContainerForm {
  name: string
  isInit: boolean
  restartPolicy?: string
  image: string
  pullPolicy: string
  rawPullPolicy?: string
  command: string
  rawCommand?: string[]
  args: string
  rawArgs?: string[]
  ports: PortRow[]
  reqCpu: string
  reqMem: string
  limCpu: string
  limMem: string
  env: EnvRow[]
  envFrom: EnvFromRow[]
  startup: ProbeRow
  liveness: ProbeRow
  readiness: ProbeRow
  postStart: LifecycleHookRow
  preStop: LifecycleHookRow
  lifecycleTouched: boolean
  mounts: MountRow[]
}

export type DnsPolicyType = 'ClusterFirst' | 'ClusterFirstWithHostNet' | 'Default' | 'None'

export interface Form {
  // 1. 控制器策略
  replicas: number
  strategyType: string
  maxSurge: string
  maxUnavailable: string
  partition: string
  minReadySeconds: string
  revisionHistoryLimit: string
  progressDeadlineSeconds: string
  vct: VctRow[]
  // 2. 网络与 DNS
  hostNetwork: boolean
  dnsPolicy: DnsPolicyType
  dnsPolicyAutoHint: string
  dnsConfigExpanded: boolean
  dnsNameservers: string[]
  dnsSearches: string[]
  dnsOptions: DnsOptionRow[]
  hostAliases: HostAliasRow[]
  // 3. 调度与运行时
  nodeName: string
  terminationGracePeriodSeconds: string
  pullSecrets: string[]
  nodeSelector: KV[]
  affHard: AffHard[]
  affSoft: AffSoft[]
  affinityTouched: boolean
  tolerations: TolRow[]
  tolerationsTouched: boolean
  // 4. 容器与卷
  containers: ContainerForm[]
  volumes: VolView[]
  // 5. 标签与注解（控制器级 + Pod 模板级）
  labels: KV[]
  annotations: KV[]
  podLabels: KV[]
  podAnnotations: KV[]
}

export type NodeStatus = 'Ready' | 'SchedDisabled' | 'NotReady'
export type ContainerListKey = 'ports' | 'env' | 'envFrom' | 'mounts'
