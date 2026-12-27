// 后端返回的 K8s 对象为标准 client-go JSON 序列化（camelCase），仅声明前端用到的轻量字段。

export interface ObjectMeta {
  name?: string
  namespace?: string
  generation?: number
  creationTimestamp?: string
  deletionTimestamp?: string
  labels?: Record<string, string>
  annotations?: Record<string, string>
  uid?: string
  ownerReferences?: { kind?: string; name?: string; controller?: boolean }[]
}

export interface Container {
  name?: string
  image?: string
  restartPolicy?: string
  ports?: { name?: string; containerPort?: number; hostPort?: number; protocol?: string }[]
  /** K8s 原生 resources：cpu 形如 "500m"/"1"，memory 形如 "512Mi"/"2Gi" */
  resources?: {
    requests?: { cpu?: string; memory?: string }
    limits?: { cpu?: string; memory?: string }
  }
}

export interface PodToleration {
  key?: string
  operator?: 'Exists' | 'Equal' | string
  value?: string
  effect?: 'NoSchedule' | 'PreferNoSchedule' | 'NoExecute' | string
}

export interface PodSpec {
  nodeName?: string
  initContainers?: Container[]
  containers?: Container[]
  tolerations?: PodToleration[]
}

export interface Deployment {
  metadata?: ObjectMeta
  spec?: { replicas?: number; paused?: boolean; template?: { spec?: PodSpec } }
  status?: {
    observedGeneration?: number
    replicas?: number
    readyReplicas?: number
    availableReplicas?: number
    updatedReplicas?: number
    unavailableReplicas?: number
    conditions?: { type?: string; status?: string; reason?: string; message?: string }[]
  }
}

export interface StatefulSet {
  metadata?: ObjectMeta
  spec?: { replicas?: number; serviceName?: string; template?: { spec?: PodSpec } }
  status?: {
    observedGeneration?: number
    replicas?: number
    readyReplicas?: number
    currentReplicas?: number
    updatedReplicas?: number
    currentRevision?: string
    updateRevision?: string
  }
}

export interface DaemonSet {
  metadata?: ObjectMeta
  status?: {
    observedGeneration?: number
    desiredNumberScheduled?: number
    numberReady?: number
    numberAvailable?: number
    numberUnavailable?: number
    currentNumberScheduled?: number
    updatedNumberScheduled?: number
  }
  spec?: { template?: { spec?: PodSpec } }
}

export interface PodContainerStatus {
  name?: string
  ready?: boolean
  started?: boolean
  restartCount?: number
  state?: {
    waiting?: { reason?: string; message?: string }
    running?: { startedAt?: string }
    terminated?: { exitCode?: number; signal?: number; reason?: string; message?: string; startedAt?: string; finishedAt?: string }
  }
  lastState?: {
    terminated?: { exitCode?: number; signal?: number; reason?: string; message?: string; startedAt?: string; finishedAt?: string }
  }
}

export interface Pod {
  metadata?: ObjectMeta
  spec?: PodSpec
  status?: {
    phase?: string
    reason?: string
    qosClass?: 'Guaranteed' | 'Burstable' | 'BestEffort' | string
    podIP?: string
    hostIP?: string
    startTime?: string
    initContainerStatuses?: PodContainerStatus[]
    containerStatuses?: PodContainerStatus[]
  }
}

export interface PodMetric {
  name: string
  namespace: string
  cpuUsageMilli: number
  memUsageBytes: number
}

export interface Job {
  metadata?: ObjectMeta
  spec?: { completions?: number; parallelism?: number; backoffLimit?: number; template?: { spec?: PodSpec } }
  status?: {
    active?: number
    succeeded?: number
    failed?: number
    startTime?: string
    completionTime?: string
  }
}

export interface CronJob {
  metadata?: ObjectMeta
  spec?: {
    schedule?: string
    suspend?: boolean
    concurrencyPolicy?: string
    startingDeadlineSeconds?: number
    successfulJobsHistoryLimit?: number
    failedJobsHistoryLimit?: number
    jobTemplate?: {
      spec?: {
        completions?: number
        parallelism?: number
        backoffLimit?: number
        activeDeadlineSeconds?: number
        template?: { spec?: PodSpec }
      }
    }
  }
  status?: { lastScheduleTime?: string; lastSuccessfulTime?: string; active?: { name?: string }[] }
}

// GET /api/k8s/job/detail 返回的原始 batch/v1 Job 对象（宽松声明，仅列前端用到的字段）
export interface JobDetail {
  metadata?: ObjectMeta
  spec?: {
    completions?: number
    parallelism?: number
    backoffLimit?: number
    activeDeadlineSeconds?: number
    template?: { spec?: PodSpec }
  }
  status?: {
    active?: number
    succeeded?: number
    failed?: number
    startTime?: string
    completionTime?: string
    conditions?: { type?: string; status?: string; reason?: string; message?: string; lastTransitionTime?: string }[]
  }
}

export interface HpaView {
  exists: boolean
  name: string
  minReplicas: number
  maxReplicas: number
  targetCpu: number
  targetMemory: number
  currentCpu: number
}

export interface RevisionInfo {
  revision: number
  name: string
  images: string[]
  replicas: number
  readyReplicas: number
  creationTimestamp: string
  current: boolean
}

export interface ConfigMap {
  metadata?: ObjectMeta
  data?: Record<string, string>
  binaryData?: Record<string, string>
  immutable?: boolean
}

export interface Taint {
  key?: string
  value?: string
  effect?: string
}

export interface StorageClassInfo {
  name: string
  reclaim_policy: string
  provisioner: string
  is_default: boolean
}

export interface ListResp<T> {
  items: T[]
  total: number
}

// allres 返回的资源计数（键来自后端 allres_cache.go）
export interface ResourceCounts {
  Nodes?: number
  Namespaces?: number
  Pods?: number
  Deployments?: number
  StatefulSets?: number
  DaemonSets?: number
  Services?: number
  ConfigMaps?: number
  Secrets?: number
  PVs?: number
  Jobs?: number
  Ingresses?: number
}

// ---- 以下为后端新增只读接口对应的类型 ----

export interface Service {
  metadata?: ObjectMeta
  spec?: {
    type?: string
    clusterIP?: string
    externalIPs?: string[]
    ports?: { name?: string; port?: number; targetPort?: number | string; nodePort?: number; protocol?: string }[]
    selector?: Record<string, string>
  }
  status?: { loadBalancer?: { ingress?: { ip?: string; hostname?: string }[] } }
}

// 原始 Endpoints 对象（Service 详情抽屉展示后端地址用）
export interface Endpoints {
  metadata?: ObjectMeta
  subsets?: {
    addresses?: { ip?: string; nodeName?: string; targetRef?: { kind?: string; name?: string; namespace?: string } }[]
    notReadyAddresses?: { ip?: string; nodeName?: string; targetRef?: { kind?: string; name?: string; namespace?: string } }[]
    ports?: { name?: string; port?: number; protocol?: string }[]
  }[]
}

// GET /api/k8s/service/detail 响应：原始 Service + 关联 Endpoints（无匹配后端时为 null）
export interface ServiceDetail {
  service: Service
  endpoints: Endpoints | null
}

export interface IngressPath {
  path?: string
  pathType?: string
  backend?: { service?: { name?: string; port?: { number?: number; name?: string } } }
}

export interface IngressRule {
  host?: string
  http?: { paths?: IngressPath[] }
}

export interface IngressTLS {
  hosts?: string[]
  secretName?: string
}

export interface Ingress {
  metadata?: ObjectMeta
  spec?: { ingressClassName?: string; rules?: IngressRule[]; tls?: IngressTLS[] }
}

// 后端脱敏的 Secret 信息（只含键名，不含 value）
export interface SecretInfo {
  name: string
  namespace: string
  type: string
  keys: string[]
  creationTimestamp: string
  labels?: Record<string, string>
  annotations?: Record<string, string>
}

export interface PersistentVolume {
  metadata?: ObjectMeta
  spec?: {
    capacity?: { storage?: string }
    accessModes?: string[]
    persistentVolumeReclaimPolicy?: string
    storageClassName?: string
    volumeMode?: string
    claimRef?: { namespace?: string; name?: string }
    hostPath?: { path?: string; type?: string }
    nfs?: { server?: string; path?: string }
    csi?: { driver?: string; volumeHandle?: string }
    local?: { path?: string }
  }
  status?: { phase?: string }
}

export interface PersistentVolumeClaim {
  metadata?: ObjectMeta
  spec?: {
    accessModes?: string[]
    storageClassName?: string
    volumeName?: string
    volumeMode?: string
    resources?: { requests?: { storage?: string } }
  }
  status?: { phase?: string; capacity?: { storage?: string } }
}

export interface PVCDetail {
  pvc: PersistentVolumeClaim
  mountedPods: string[]
}

export interface EventItem {
  type: string
  reason: string
  message: string
  namespace: string
  object: string
  count: number
  lastTimestamp: string
}

export interface NodeMetric {
  name: string
  cpuUsageMilli: number
  cpuCapMilli: number
  cpuPercent: number
  memUsageBytes: number
  memCapBytes: number
  memPercent: number
}

// 完整 Node 对象（节点详情用，取需要字段）
export interface NodeDetail {
  metadata?: ObjectMeta
  spec?: { taints?: Taint[]; podCIDR?: string; unschedulable?: boolean }
  status?: {
    capacity?: Record<string, string>
    allocatable?: Record<string, string>
    conditions?: { type?: string; status?: string; reason?: string; message?: string }[]
    nodeInfo?: {
      osImage?: string
      kernelVersion?: string
      containerRuntimeVersion?: string
      kubeletVersion?: string
      architecture?: string
      operatingSystem?: string
    }
    addresses?: { type?: string; address?: string }[]
  }
}

export interface Namespace {
  metadata?: ObjectMeta
  status?: { phase?: string }
}

// 「Pod 终端上传 Arthas」相关
export interface ArthasVersion {
  version: string
  size: number // 压缩包字节数
  recommended: boolean
}

export interface ArthasUploadProgress {
  percent: number
  speed: number // MB/s
  eta: number // 秒
  sent: number
  total: number
}

export interface ArthasUploadDone {
  dir: string
  command: string
}

// ===== 稳定性保障：OOM Dump（内存诊断）=====
export type DumpStatus = 'pending' | 'dumping' | 'uploading' | 'completed' | 'failed'

// DumpRecord —— dump/status 与 dump/records 返回（内存中的任务记录）
export interface DumpRecord {
  id: string
  namespace: string
  pod_name: string
  container_name: string
  service_name: string
  node_name: string
  dump_type: 'auto' | 'manual' | string
  status: DumpStatus | string
  file_name: string
  object_name: string
  file_size: number
  download_url: string
  error_message: string
  failure_stage?: string
  failure_code?: string
  created_at: string
  completed_at?: string | null
  cluster: string
}

// dump/trigger 响应
export interface TriggerDumpResponse {
  dump_id: string
  status: string
  message: string
  download_url: string
}

// dump/config 响应（DumpConfigResponse）
export interface DumpConfig {
  minio_endpoint: string
  minio_external_endpoint?: string
  bucket_name: string
  dump_path: string
  enable_auto_upload: boolean
  enable_notification: boolean
  retention_days: number
  is_configured: boolean
  presigned_download_enabled?: boolean
}

// dump/autodump/status —— 后端为 map 结构，字段可选
export interface AutoDumpStatus {
  status?: string // running | stopped
  enabled?: boolean
  running?: boolean // 仅服务未初始化时返回
  poll_interval?: string
  namespaces?: string[] | string
  loki_endpoint?: string
  vlog_endpoint?: string
  backend?: string
  start_time?: string
  uptime?: string
  init_error?: string
}

// dump/autodump/stats
export interface AutoDumpStats {
  total_checks: number
  total_oom_found: number
  total_triggered: number
  total_skipped: number
  last_check_time?: string
  last_oom_time?: string
  last_trigger_time?: string
}

// ===== 日志布尔关键词语法树与精确上下文 =====
export type KeywordMatchMode = 'contains' | 'phrase' | 'regex'

export type KeywordExprNode =
  | {
      type: 'term'
      id?: string
      value: string
      matchMode?: KeywordMatchMode
      caseSensitive?: boolean
      enabled?: boolean
    }
  | {
      type: 'and' | 'or'
      id?: string
      children: KeywordExprNode[]
    }

export type LogContextCursorDir = '' | 'before' | 'after'

// ===== 日志查询（Loki / VictoriaLogs，后端按集群自动选择）=====
// GET /api/k8s/logs/query 返回的单条日志
export interface LogEntry {
  timestamp: string // RFC3339Nano
  namespace: string
  pod: string
  app: string
  container: string
  node: string
  stream: string // stdout | stderr
  message: string
}

export interface LogContextResponse {
  entries: LogEntry[]
  anchor_index: number
  has_more_before: boolean
  has_more_after: boolean
  next_skip_before: number
  next_skip_after: number
}

// vm/node_range 返回的单个采样点：t 为 unix 秒，四个水位值为 0-100 百分比（可缺省）
export interface VmNodeRangePoint {
  t: number
  cpuAvg?: number
  cpuMax?: number
  memAvg?: number
  memMax?: number
}

// vm/workload_range 返回的单个采样点
export interface VmWorkloadRangePoint {
  t: number
  cpuCores?: number
  memBytes?: number
  netRxBps?: number
  netTxBps?: number
  cpuThrottlePct?: number
}

// ===== Velero 备份管理（CR 位于 KUBEA_VELERO_NAMESPACE，默认 middle）=====
// velero/locations 返回的备份存储位置（BSL）摘要
export interface VeleroLocationSummary {
  name: string
  phase: string // Available | Unavailable
  provider: string
  bucket: string
  is_default: boolean
  last_validated: string
}

// velero/schedules 返回的备份策略摘要
export interface VeleroScheduleSummary {
  name: string
  schedule: string // 5段cron表达式
  paused: boolean
  phase: string
  last_backup: string
  included_namespaces: string[]
  ttl: string // 形如 "720h0m0s"
  storage_location: string
  fs_backup: boolean
  created_at: string
}

// velero/backups 返回的备份记录摘要
export interface VeleroBackupSummary {
  name: string
  schedule_name: string // 来源策略，手动备份为空
  phase: string // Completed | PartiallyFailed | Failed | InProgress | New
  errors: number
  warnings: number
  started_at: string
  completed_at: string
  expires_at: string
  included_namespaces: string[]
  created_at: string
}

// velero/restores 返回的恢复记录摘要
export interface VeleroRestoreSummary {
  name: string
  backup_name: string
  phase: string
  warnings: number
  errors: number
  included_namespaces: string[]
  namespace_mapping: Record<string, string>
  created_at: string
}

// ===== 总览大盘态势带（GET /api/k8s/overview/summary）=====
// 六个分项各自独立取数与 TTL 缓存，任一分项失败不影响其余：
// data 为 null 表示从未取到过（渲染成「—」），stale 表示拿的是上一次成功值。

export interface SectionEnvelope<T> {
  data: T | null
  at: string
  stale?: boolean
  error?: string
}

export interface OverviewMeta {
  cluster: string
  k8s_version: string
}

export interface OverviewAlertsStat {
  firing: number
  critical: number
  silenced: number
}

export interface OverviewSlaStat {
  availability: number
  error_budget_remaining: number
  burn_rate: number
  latency_p95: number
  total_requests: number
}

export interface OverviewBackupStat {
  last_success_at?: string
  /** 最近 24h 内失败 / 部分失败的备份数 */
  failed_recent: number
  paused_schedules: number
  total_schedules: number
}

export interface OverviewOomStat {
  running: boolean
  /** 累计计数器，非窗口值 */
  oom_found: number
  triggered: number
  last_oom_at?: string
}

export interface OverviewSummary {
  meta: SectionEnvelope<OverviewMeta>
  alerts: SectionEnvelope<OverviewAlertsStat>
  oom: SectionEnvelope<OverviewOomStat>
  sla: SectionEnvelope<OverviewSlaStat>
  backup: SectionEnvelope<OverviewBackupStat>
}

// ===== 节点当前水位（GET /api/k8s/vm/node_usage，数据源 VictoriaMetrics node-exporter）=====
// 与 node_range 同源，用于让总览页仪表盘、趋势图、节点行三处口径一致。
// ip 取自 instance 标签去掉端口，按节点 InternalIP 关联到 K8s 节点。
export interface VmNodeUsage {
  ip: string
  cpuPercent: number
  memPercent: number
}

// ===== 自定义资源（CRD / CR）=====

export interface CrdPrinterColumn {
  name: string
  type: string
  json_path: string
  description?: string
  priority: number
}

export interface CrdSummary {
  name: string
  group: string
  kind: string
  list_kind: string
  plural: string
  singular: string
  short_names: string[]
  categories: string[]
  scope: 'Namespaced' | 'Cluster'
  storage_version: string
  served_versions: string[]
  printer_columns: CrdPrinterColumn[]
  has_status_subresource: boolean
  ecosystem: string
  brand_key: string
  instance_count: number
  authorized: boolean
  creation_timestamp: string
}

export interface CrdDetail extends CrdSummary {
  open_api_v3_schema: Record<string, unknown>
  sample_yaml: string
}

export interface CrStatusSummary {
  label: string
  tone: 'ok' | 'warn' | 'err' | 'info' | 'muted'
  reason?: string
  message?: string
}

export interface CrStatusCounts {
  all: number
  ok: number
  warn: number
  err: number
  other: number
}

export interface CrItemSummary {
  name: string
  namespace: string
  api_version: string
  kind: string
  creation_timestamp: string
  generation: number
  resource_version: string
  labels: Record<string, string>
  columns: Record<string, string>
  status: CrStatusSummary
}

export interface CrItemListResp {
  crd: CrdSummary
  items: CrItemSummary[]
  total: number
  status_counts: CrStatusCounts
}

export interface CrConditionItem {
  type: string
  status: string
  reason?: string
  message?: string
  last_transition_time?: string
}

export interface CrItemDetail {
  crd: CrdSummary
  name: string
  namespace: string
  api_version: string
  kind: string
  uid: string
  creation_timestamp: string
  generation: number
  resource_version: string
  labels: Record<string, string>
  annotations: Record<string, string>
  columns: Record<string, string>
  status: CrStatusSummary
  conditions: CrConditionItem[]
  clean_yaml: string
  raw_yaml: string
}
